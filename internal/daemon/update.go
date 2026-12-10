package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
	"sub2proxy/internal/update"
)

const updateInterval = 12 * time.Hour

type installedUpdate struct {
	tag        string
	executable string
	backup     string
	hadCore    bool
	lock       *fileLock
}

func (d *Daemon) RunUpdate(ctx context.Context, req model.UpdateRequest) (model.UpdateStatus, error) {
	switch req.Action {
	case "status":
		mode, err := d.store.UpdateMode()
		return d.getUpdateStatus(mode), err
	case "mode":
		return d.setUpdateMode(req.Mode)
	case model.UpdateCheck, model.UpdateInstall:
		return d.checkForUpdate(ctx, req.Action == model.UpdateInstall, false)
	default:
		return model.UpdateStatus{}, fmt.Errorf("%w: unsupported update action %q", control.ErrBadRequest, req.Action)
	}
}

func (d *Daemon) setUpdateMode(mode string) (model.UpdateStatus, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case model.UpdateOff, model.UpdateCheck, model.UpdateInstall:
	default:
		return model.UpdateStatus{}, fmt.Errorf("%w: update mode must be off, check, or install", control.ErrBadRequest)
	}
	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()
	if d.isStopping() {
		return model.UpdateStatus{}, errors.New("daemon is stopping")
	}
	previous, err := d.store.UpdateMode()
	if err != nil {
		return model.UpdateStatus{}, err
	}
	if previous != mode {
		if err := d.store.SaveUpdateMode(mode); err != nil {
			return model.UpdateStatus{}, err
		}
		select {
		case d.updateWake <- struct{}{}:
		default:
		}
		d.hub.Broadcast("update.state", nil)
	}
	return d.getUpdateStatus(mode), nil
}

func (d *Daemon) getUpdateStatus(mode string) model.UpdateStatus {
	d.updateStateMu.RLock()
	state := d.updateState
	d.updateStateMu.RUnlock()
	state.Mode = mode
	state.CurrentVersion = d.version
	return state
}

func (d *Daemon) recordUpdateStatus(state model.UpdateStatus) {
	d.updateStateMu.Lock()
	d.updateState = state
	d.updateStateMu.Unlock()
	d.hub.Broadcast("update.state", nil)
}

func (d *Daemon) startUpdateChecks(ctx context.Context) {
	if d.updateWake == nil {
		return
	}
	initialDelay := time.Duration(0)
	if d.deferUpdateCheck {
		initialDelay = updateInterval
	}
	d.bgWG.Add(1)
	go func() {
		defer d.bgWG.Done()
		timer := time.NewTimer(initialDelay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-d.updateWake:
			}
			_, err := d.checkForUpdate(ctx, false, true)
			if errors.Is(err, control.ErrConflict) {
				timer.Reset(2 * time.Second)
				continue
			}
			if err != nil && ctx.Err() == nil {
				d.logf("app", "warn", "update", "%v", err)
			}
			timer.Reset(updateInterval)
		}
	}()
}

func (d *Daemon) checkForUpdate(ctx context.Context, install, automatic bool) (state model.UpdateStatus, err error) {
	if !d.updateMu.TryLock() {
		return state, fmt.Errorf("%w: an update check or install is already running", control.ErrConflict)
	}
	defer d.updateMu.Unlock()

	mode, err := d.store.UpdateMode()
	if err != nil {
		return state, err
	}
	state = d.getUpdateStatus(mode)
	if d.isStopping() {
		return state, errors.New("daemon is stopping")
	}
	if state.InstalledVersion != "" || (automatic && mode == model.UpdateOff) {
		return state, nil
	}
	install = install || (automatic && mode == model.UpdateInstall)
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	unlink := context.AfterFunc(d.baseCtx(), cancel)
	defer unlink()

	state.CheckedAt = time.Now().Unix()
	defer func() {
		state.Error = ""
		if err != nil {
			state.Error = err.Error()
		}
		d.recordUpdateStatus(state)
	}()
	release, err := d.updateClient.Check(ctx, d.version)
	state.LatestVersion = release.Tag
	state.Available = release.Available
	if err != nil || !release.Available {
		return state, err
	}
	d.logf("app", "info", "update", "new version available: %s (running %s)", release.Tag, d.version)
	if !install {
		return state, nil
	}

	tx, err := d.installRelease(ctx, release, automatic)
	if err != nil || tx == nil {
		return state, err
	}
	state.InstalledVersion = release.Tag
	state.Available = false
	state.Restarting = d.updateRestart != nil
	d.logf("app", "info", "update", "installed %s; previous executable: %s", release.Tag, tx.backup)
	if state.Restarting {
		d.updateRestart <- tx
	} else {
		_ = tx.lock.Release()
	}
	return state, nil
}

func (d *Daemon) installRelease(ctx context.Context, release update.Release, automatic bool) (*installedUpdate, error) {
	target := d.updateTarget
	if d.updateOriginal == nil || !d.updateOriginal.Mode().IsRegular() {
		return nil, errors.New("cannot locate the running executable for update")
	}
	lock, err := acquireFileLock(target + ".update-lock")
	if err != nil {
		return nil, fmt.Errorf("lock installed executable: %w", err)
	}
	var installed bool
	defer func() {
		if !installed {
			_ = lock.Release()
		}
	}()
	current, err := os.Lstat(target)
	if err != nil || !os.SameFile(d.updateOriginal, current) {
		return nil, errors.New("installed executable changed; restart sub2proxy before updating")
	}
	dir, err := os.MkdirTemp(filepath.Dir(target), ".sub2proxy-update-*")
	if err != nil {
		return nil, fmt.Errorf("create update staging directory: %w", err)
	}
	defer os.RemoveAll(dir)
	staged := filepath.Join(dir, filepath.Base(target))
	if err := d.updateClient.Stage(ctx, release, staged, current.Mode()); err != nil {
		return nil, err
	}
	if err := verifyReleaseBinary(ctx, staged, release.Tag); err != nil {
		return nil, err
	}

	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()
	if automatic {
		mode, err := d.store.UpdateMode()
		if err != nil || mode != model.UpdateInstall {
			return nil, err // policy changed while the download was in flight
		}
	}
	if d.isStopping() {
		return nil, errors.New("daemon is stopping")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dbBackup := filepath.Join(d.paths.BackupDir(), fmt.Sprintf("pre-update-%d.db", time.Now().UnixNano()))
	if _, err := d.BackupDB(dbBackup); err != nil {
		return nil, fmt.Errorf("back up database before update: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx := &installedUpdate{
		tag:        release.Tag,
		executable: target,
		backup:     target + ".update-backup",
		hadCore:    d.coreMgr.IsRunning(),
		lock:       lock,
	}
	if err := replaceExecutable(target, staged, tx.backup); err != nil {
		return nil, fmt.Errorf("install executable: %w", err)
	}
	installed = true
	return tx, nil
}

func verifyReleaseBinary(ctx context.Context, exe, tag string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "version", "--json")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("run staged executable: %w", err)
	}
	var info struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return fmt.Errorf("read staged executable version: %w", err)
	}
	if !update.SameVersion(info.Version, tag) {
		return fmt.Errorf("staged executable reports %q, expected %s", info.Version, tag)
	}
	return nil
}

// Unix keeps the executable path continuously available. Windows must move the
// running image out of the way before taking its pathname.
func replaceExecutable(target, staged, backup string) error {
	if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove previous executable backup: %w", err)
	}
	if runtime.GOOS == "windows" {
		if err := os.Rename(target, backup); err != nil {
			return err
		}
		if err := os.Rename(staged, target); err != nil {
			return errors.Join(err, os.Rename(backup, target))
		}
		return nil
	}
	if err := os.Link(target, backup); err != nil {
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		_ = os.Remove(backup)
		return err
	}
	return nil
}
