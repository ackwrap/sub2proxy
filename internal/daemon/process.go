package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
)

const (
	backgroundStartTimeout = 10 * time.Second
	backgroundPollInterval = 100 * time.Millisecond
)

// RunForeground starts the daemon in the current process and blocks until ctx is
// cancelled, SIGINT/SIGTERM is received, or StopDaemon() is called via the control API.
func RunForeground(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}

	sigCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	d, err := New(opts)
	if err != nil {
		return err
	}
	if err := d.Start(sigCtx); err != nil {
		return err
	}

	select {
	case <-sigCtx.Done():
		return d.Stop()
	case <-d.doneCh:
		return d.Wait()
	}
}

// StartBackground spawns a detached daemon process (`<exe> daemon start --data-dir <dir>`)
// and polls control.DiscoverClient every 100ms for up to 10s until it is ready.
func StartBackground(p *paths.Paths) (*model.RuntimeInfo, error) {
	if p == nil {
		resolved, err := paths.Resolve("")
		if err != nil {
			return nil, fmt.Errorf("daemon: resolve data dir: %w", err)
		}
		p = resolved
	}
	if err := p.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("daemon: ensure dirs: %w", err)
	}

	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("daemon: locate current executable: %w", err)
	}

	cmd := exec.Command(exe, "daemon", "start", "--data-dir", p.DataDir)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	configureDetachedCmd(cmd)

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("daemon: start background process: %w", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()

	deadline := time.Now().Add(backgroundStartTimeout)
	var lastErr error
	for {
		_, info, err := control.DiscoverClient(p)
		if err == nil {
			return info, nil
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("daemon: background process (pid=%d) did not become ready within %s: %w", pid, backgroundStartTimeout, lastErr)
		}
		time.Sleep(backgroundPollInterval)
	}
}

// EnsureRunning connects to an already-running daemon for p, or starts one in the
// background if none is reachable. startedNow is true when this call launched it.
func EnsureRunning(p *paths.Paths) (*control.Client, *model.RuntimeInfo, bool, error) {
	if p == nil {
		resolved, err := paths.Resolve("")
		if err != nil {
			return nil, nil, false, fmt.Errorf("daemon: resolve data dir: %w", err)
		}
		p = resolved
	}

	if client, info, err := control.DiscoverClient(p); err == nil {
		return client, info, false, nil
	}

	if _, err := StartBackground(p); err != nil {
		return nil, nil, false, err
	}

	client, info, err := control.DiscoverClient(p)
	if err != nil {
		return nil, nil, true, fmt.Errorf("daemon: discover newly started daemon: %w", err)
	}
	return client, info, true, nil
}
