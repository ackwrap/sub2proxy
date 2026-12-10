package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"
)

const (
	repository   = "ackwrap/sub2proxy"
	latestURL    = "https://api.github.com/repos/" + repository + "/releases/latest"
	downloadRoot = "https://github.com/" + repository + "/releases/download/"
	checksums    = "SHA256SUMS.txt"
	maxMetadata  = 2 << 20
	maxChecksums = 64 << 10
	maxArchive   = 128 << 20
	maxBinary    = 256 << 20
)

type Release struct {
	Tag         string
	Available   bool
	asset       string
	binaryEntry string
}

type Client struct {
	http *http.Client
}

func NewClient() *Client {
	return &Client{http: &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" {
				return errors.New("unexpected release download redirect")
			}
			switch req.URL.Hostname() {
			case "api.github.com", "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
				return nil
			default:
				return errors.New("release download redirected outside GitHub")
			}
		},
	}}
}

// Check selects the newest stable release advertised by the official repository.
func (c *Client) Check(ctx context.Context, current string) (Release, error) {
	current = normalizeVersion(current)
	if !semver.IsValid(current) {
		return Release{}, errors.New("installed version is not a semantic version")
	}

	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	payload, err := c.readSmall(ctx, latestURL, "application/vnd.github+json", maxMetadata)
	if err != nil {
		return Release{}, err
	}
	var metadata struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(payload, &metadata); err != nil {
		return Release{}, fmt.Errorf("decode release metadata: %w", err)
	}
	tag := metadata.Tag
	if !semver.IsValid(tag) || semver.Canonical(tag)+semver.Build(tag) != tag ||
		metadata.Draft || metadata.Prerelease || semver.Prerelease(tag) != "" {
		return Release{}, errors.New("latest release does not have a stable version tag")
	}
	release := Release{Tag: tag}
	if semver.Compare(tag, current) <= 0 {
		return release, nil
	}

	release.asset, release.binaryEntry, err = platformArchive(tag, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return release, err
	}
	var archiveFound, checksumsFound bool
	for _, asset := range metadata.Assets {
		archiveFound = archiveFound || asset.Name == release.asset
		checksumsFound = checksumsFound || asset.Name == checksums
	}
	if !archiveFound || !checksumsFound {
		return release, fmt.Errorf("release %s is missing %s or %s", tag, release.asset, checksums)
	}
	release.Available = true
	return release, nil
}

func platformArchive(tag, goos, goarch string) (asset, binaryEntry string, err error) {
	if goarch != "amd64" && goarch != "arm64" {
		return "", "", fmt.Errorf("unsupported update platform %s/%s", goos, goarch)
	}
	dir := "sub2proxy-" + tag + "-" + goos + "-" + goarch
	switch goos {
	case "windows":
		return dir + ".zip", dir + "/sub2proxy.exe", nil
	case "linux", "darwin":
		return dir + ".tar.gz", dir + "/sub2proxy", nil
	default:
		return "", "", fmt.Errorf("unsupported update platform %s/%s", goos, goarch)
	}
}

// SameVersion compares a version reported by a binary with its published tag.
func SameVersion(version, tag string) bool {
	tag = normalizeVersion(tag)
	return semver.IsValid(tag) && normalizeVersion(version) == tag
}

func normalizeVersion(version string) string {
	return "v" + strings.TrimPrefix(strings.TrimSpace(version), "v")
}

// Stage downloads and verifies the official archive before writing its executable
// to a new file inside the caller's private staging directory.
func (c *Client) Stage(ctx context.Context, release Release, dst string, mode fs.FileMode) error {
	if !release.Available {
		return errors.New("no newer installable release")
	}
	base := downloadRoot + url.PathEscape(release.Tag) + "/"
	manifest, err := c.readSmall(ctx, base+checksums, "", maxChecksums)
	if err != nil {
		return err
	}
	want, err := archiveChecksum(manifest, release.asset)
	if err != nil {
		return err
	}

	res, err := c.get(ctx, base+release.asset, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	archive, err := os.CreateTemp(filepath.Dir(dst), "archive-*")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()

	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(archive, hash), io.LimitReader(res.Body, maxArchive+1))
	if err != nil {
		return fmt.Errorf("download release archive: %w", err)
	}
	if size > maxArchive || !bytes.Equal(want, hash.Sum(nil)) {
		return fmt.Errorf("release archive exceeds size limit or failed SHA-256 verification: %s", release.asset)
	}

	output, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	err = extractBinary(archive, size, release, output)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = output.Chmod(mode.Perm()) // preserve the executable's permissions despite umask
	}
	if err == nil {
		err = output.Sync()
	}
	err = errors.Join(err, output.Close())
	if err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("stage release executable: %w", err)
	}
	return nil
}

func archiveChecksum(manifest []byte, name string) ([]byte, error) {
	var sum []byte
	for line := range strings.SplitSeq(string(manifest), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != name {
			continue
		}
		decoded, err := hex.DecodeString(fields[0])
		if err != nil || len(decoded) != sha256.Size || sum != nil {
			return nil, fmt.Errorf("invalid or duplicate SHA-256 for %s", name)
		}
		sum = decoded
	}
	if sum == nil {
		return nil, fmt.Errorf("no SHA-256 published for %s", name)
	}
	return sum, nil
}

func extractBinary(archive *os.File, archiveSize int64, release Release, output io.Writer) error {
	if strings.HasSuffix(release.asset, ".zip") {
		reader, err := zip.NewReader(archive, archiveSize)
		if err != nil {
			return err
		}
		for _, entry := range reader.File {
			if entry.Name != release.binaryEntry {
				continue
			}
			if !entry.Mode().IsRegular() || entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > maxBinary {
				return errors.New("invalid executable in zip archive")
			}
			rc, err := entry.Open()
			if err != nil {
				return err
			}
			defer rc.Close()
			return copyBinary(output, rc, int64(entry.UncompressedSize64))
		}
		return errors.New("executable missing from zip archive")
	}

	gz, err := gzip.NewReader(io.NewSectionReader(archive, 0, archiveSize))
	if err != nil {
		return err
	}
	defer gz.Close()
	reader := tar.NewReader(io.LimitReader(gz, maxBinary+(2<<20)))
	for {
		entry, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return errors.New("executable missing from tar archive")
		}
		if err != nil {
			return err
		}
		if entry.Name == release.binaryEntry {
			if entry.Typeflag != tar.TypeReg || entry.Size <= 0 || entry.Size > maxBinary {
				return errors.New("invalid executable in tar archive")
			}
			return copyBinary(output, reader, entry.Size)
		}
	}
}

func copyBinary(dst io.Writer, src io.Reader, size int64) error {
	n, err := io.Copy(dst, io.LimitReader(src, size+1))
	if err != nil {
		return err
	}
	if n != size {
		return errors.New("unexpected executable size")
	}
	return nil
}

func (c *Client) readSmall(ctx context.Context, uri, accept string, limit int64) ([]byte, error) {
	response, err := c.get(ctx, uri, accept)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if int64(len(data)) > limit {
		return nil, errors.New("release response exceeds size limit")
	}
	return data, err
}

func (c *Client) get(ctx context.Context, uri, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sub2proxy-updater")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := c.http.Do(req)
	if err != nil {
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			err = requestErr.Err // omit potentially signed redirect URLs from logs
		}
		return nil, fmt.Errorf("request GitHub release: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("GitHub release request returned HTTP %d", res.StatusCode)
	}
	return res, nil
}
