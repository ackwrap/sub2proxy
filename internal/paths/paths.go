package paths

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	EnvDataDir = "SUB2PROXY_DATA_DIR"
)

// Paths resolves all persistent and runtime filesystem locations for a data directory.
type Paths struct {
	DataDir string
}

// Resolve returns a Paths instance using explicitDir, env SUB2PROXY_DATA_DIR, or ~/.sub2proxy.
func Resolve(explicitDir string) (*Paths, error) {
	dir := strings.TrimSpace(explicitDir)
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv(EnvDataDir))
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			dir = ".sub2proxy"
		} else {
			dir = filepath.Join(home, ".sub2proxy")
		}
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return &Paths{DataDir: abs}, nil
}

func (p *Paths) EnsureDirs() error {
	for _, dir := range []string{p.DataDir, p.BackupDir(), p.ExportDir(), p.RuntimeDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

func (p *Paths) DBPath() string {
	return filepath.Join(p.DataDir, "sub2proxy.db")
}

func (p *Paths) LockPath() string {
	return filepath.Join(p.DataDir, "daemon.lock")
}

func (p *Paths) RuntimePath() string {
	return filepath.Join(p.DataDir, "daemon.runtime.json")
}

func (p *Paths) RuntimeDir() string {
	return filepath.Join(p.DataDir, "runtime")
}

func (p *Paths) CoreConfigPath() string {
	return filepath.Join(p.RuntimeDir(), "singbox.active.json")
}

func (p *Paths) CandidateConfigPath() string {
	return filepath.Join(p.RuntimeDir(), "singbox.candidate.json")
}

func (p *Paths) BackupDir() string {
	return filepath.Join(p.DataDir, "backups")
}

func (p *Paths) ExportDir() string {
	return filepath.Join(p.DataDir, "exports")
}

// ErrorLogPath returns the fallback error log path inside the data directory.
func (p *Paths) ErrorLogPath() string {
	return filepath.Join(p.DataDir, "sub2proxy-error.log")
}

// ExeErrorLogPath returns <executable_dir>/sub2proxy-error.log for normal binaries.
// Under `go test` binaries (*.test / *.test.exe), it returns "" so callers fall back
// cleanly to the isolated test data directory.
func (p *Paths) ExeErrorLogPath() string {
	return ExeErrorLogPath()
}

// ExeErrorLogPath resolves <executable_dir>/sub2proxy-error.log without requiring Paths.
func ExeErrorLogPath() string {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return ""
	}
	base := strings.ToLower(filepath.Base(exe))
	if strings.HasSuffix(base, ".test") || strings.HasSuffix(base, ".test.exe") {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	return filepath.Join(filepath.Dir(exe), "sub2proxy-error.log")
}
