package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
	"sub2proxy/internal/update"
)

const (
	backgroundStartTimeout = 10 * time.Second
	backgroundPollInterval = 100 * time.Millisecond
	backgroundEnv          = "SUB2PROXY_INTERNAL_BACKGROUND"
	deferUpdateEnv         = "SUB2PROXY_INTERNAL_DEFER_UPDATE_CHECK"
)

// RunForeground starts the daemon in the current process and blocks until ctx is
// cancelled, SIGINT/SIGTERM is received, or StopDaemon() is called via the control API.
func RunForeground(ctx context.Context, opts Options) error {
	if ctx == nil {
		ctx = context.Background()
	}

	sigCtx, stopSignals := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	opts.EnableUpdates = true
	opts.background = os.Getenv(backgroundEnv) == "1"
	opts.deferUpdateCheck = os.Getenv(deferUpdateEnv) == "1"
	d, err := New(opts)
	if err != nil {
		return err
	}
	if err := d.Start(sigCtx); err != nil {
		return err
	}
	// A simultaneous explicit stop can win over an already committed update.
	// In that case leave the installed executable for the next regular start.
	defer func() {
		select {
		case tx := <-d.updateRestart:
			_ = tx.lock.Release()
		default:
		}
	}()

	select {
	case <-sigCtx.Done():
		return d.Stop()
	case <-d.doneCh:
		return d.Wait()
	case tx := <-d.updateRestart:
		return d.restartAfterUpdate(sigCtx, tx)
	}
}

func backgroundCommand(exe string, p *paths.Paths, addr string, deferCheck bool) *exec.Cmd {
	args := []string{"daemon", "start", "--data-dir", p.DataDir}
	if addr != "" {
		args = append(args, "--control-addr", addr)
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), backgroundEnv+"=1")
	if deferCheck {
		cmd.Env = append(cmd.Env, deferUpdateEnv+"=1")
	} else {
		cmd.Env = append(cmd.Env, deferUpdateEnv+"=0")
	}
	configureDetachedCmd(cmd)
	return cmd
}

func (d *Daemon) restartAfterUpdate(ctx context.Context, tx *installedUpdate) error {
	defer tx.lock.Release()
	err := d.Stop()
	if err == nil {
		err = startUpdatedDaemon(ctx, d.paths, d.controlAddr, tx.executable, tx.tag, tx.hadCore, false)
	}
	if err == nil {
		return nil
	}

	failure := fmt.Errorf("start installed update %s: %w", tx.tag, err)
	if restoreErr := os.Rename(tx.backup, tx.executable); restoreErr != nil {
		failure = errors.Join(failure, fmt.Errorf("restore previous executable %q: %w", tx.backup, restoreErr))
	} else if ctx.Err() == nil {
		if startErr := startUpdatedDaemon(ctx, d.paths, d.controlAddr, tx.executable, d.version, tx.hadCore, true); startErr != nil {
			failure = errors.Join(failure, fmt.Errorf("restart previous daemon: %w", startErr))
		} else {
			failure = fmt.Errorf("%w; restored previous version %s", failure, d.version)
		}
	}
	AppendErrorLog(filepath.Join(filepath.Dir(tx.executable), "sub2proxy-error.log"), d.paths.ErrorLogPath(), "app", "update", failure.Error())
	return failure
}

func startUpdatedDaemon(ctx context.Context, p *paths.Paths, addr, exe, version string, requireCore, deferCheck bool) error {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := backgroundCommand(exe, p, addr, deferCheck)
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	ticker := time.NewTicker(backgroundPollInterval)
	defer ticker.Stop()

	for {
		select {
		case err := <-exited:
			return fmt.Errorf("daemon exited before becoming ready (%v)", err)
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-exited
			return ctx.Err()
		case <-ticker.C:
			client, info, err := control.DiscoverClient(p)
			if err != nil || info.PID != cmd.Process.Pid {
				continue
			}
			status, err := client.StatusContext(ctx)
			if err != nil || !status.Ready {
				continue
			}
			if !update.SameVersion(status.Version, version) || (requireCore && (!status.CoreRunning || status.CoreError != "")) {
				_ = cmd.Process.Kill()
				<-exited
				return fmt.Errorf("daemon did not start with a working core and expected version %s (reported %s, core error: %s)", version, status.Version, status.CoreError)
			}
			return nil
		}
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

	cmd := backgroundCommand(exe, p, "", false)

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
