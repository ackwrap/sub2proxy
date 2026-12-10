package update

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCheckStableRelease(t *testing.T) {
	asset, _, err := platformArchive("v1.10.0", runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	for _, tc := range []struct {
		name, current, tag string
		available, bad     bool
	}{
		{name: "newer", current: "1.9.0", tag: "v1.10.0", available: true},
		{name: "same", current: "1.10.0", tag: "v1.10.0"},
		{name: "no downgrade", current: "v2.0.0", tag: "v1.10.0"},
		{name: "no prerelease", current: "1.9.0", tag: "v1.10.0-rc.1", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Client{http: &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != latestURL {
					t.Fatalf("unexpected release URL: %s", r.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(
					`{"tag_name":%q,"assets":[{"name":%q},{"name":%q}]}`, tc.tag, asset, checksums)))}, nil
			})}}
			release, err := c.Check(t.Context(), tc.current)
			if (err != nil) != tc.bad || release.Available != tc.available {
				t.Fatalf("Check returned %+v, %v", release, err)
			}
		})
	}
}

func TestStageVerifiesAndExtractsOnlyExecutable(t *testing.T) {
	for _, goos := range []string{"windows", "linux"} {
		t.Run(goos, func(t *testing.T) {
			tag := "v1.10.0"
			asset, entry, err := platformArchive(tag, goos, "amd64")
			if err != nil {
				t.Fatal(err)
			}
			content := []byte("release executable")
			archive := makeTestArchive(t, goos, entry, content)
			published := sha256.Sum256(archive)
			manifest := fmt.Sprintf("%x  %s\n", published, asset)
			c := &Client{http: &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case downloadRoot + tag + "/" + checksums:
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(manifest))}, nil
				case downloadRoot + tag + "/" + asset:
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive))}, nil
				default:
					t.Fatalf("unexpected asset URL: %s", r.URL)
					return nil, nil
				}
			})}}
			dir := t.TempDir()
			dst := filepath.Join(dir, "replacement")
			release := Release{Tag: tag, Available: true, asset: asset, binaryEntry: entry}
			if err := c.Stage(t.Context(), release, dst, 0o755); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(dst)
			if err != nil || !bytes.Equal(content, data) {
				t.Fatalf("unexpected staged executable: %q (%v)", data, err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("expected only staged executable, got %v (%v)", entries, err)
			}
			archive = append(archive, '!')
			rejected := filepath.Join(dir, "rejected")
			if err := c.Stage(t.Context(), release, rejected, 0o755); err == nil {
				t.Fatal("tampered archive was accepted")
			}
			if _, err := os.Stat(rejected); !os.IsNotExist(err) {
				t.Fatalf("tampered archive produced an executable: %v", err)
			}
		})
	}
}

func makeTestArchive(t *testing.T, goos, entry string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if goos == "windows" {
		z := zip.NewWriter(&buf)
		for _, name := range []string{"unrelated.txt", entry} {
			w, err := z.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		gz := gzip.NewWriter(&buf)
		tarWriter := tar.NewWriter(gz)
		for _, name := range []string{"unrelated.txt", entry} {
			if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tarWriter.Write(content); err != nil {
				t.Fatal(err)
			}
		}
		if err := tarWriter.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}
