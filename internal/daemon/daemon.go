package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sub2proxy/internal/control"
	"sub2proxy/internal/core"
	"sub2proxy/internal/exporter"
	"sub2proxy/internal/group"
	"sub2proxy/internal/model"
	"sub2proxy/internal/parser"
	"sub2proxy/internal/paths"
	"sub2proxy/internal/pool"
	"sub2proxy/internal/probe"
	"sub2proxy/internal/store"
	"sub2proxy/internal/sub"
	"sub2proxy/internal/update"
)

// Version is the default daemon version reported in RuntimeInfo and DaemonStatus.
const Version = "1.0.1"

// Compile-time interface assertions.
var (
	_ control.Backend       = (*Daemon)(nil)
	_ exporter.FeedProvider = (*Daemon)(nil)
)

// Options configures a Daemon instance.
type Options struct {
	DataDir       string
	ControlAddr   string
	Version       string
	EnableUpdates bool

	background       bool
	deferUpdateCheck bool
}

// Daemon orchestrates all sub2proxy subsystems (SQLite store, embedded/external sing-box core,
// subscriptions, groups, proxy pools, probes, exports, HTTP feed, and control plane API).
type Daemon struct {
	paths       *paths.Paths
	controlAddr string
	version     string

	mu          sync.Mutex
	started     bool
	stopping    bool
	startedAt   time.Time
	runtimeInfo model.RuntimeInfo
	ctx         context.Context
	cancel      context.CancelFunc

	lock       *fileLock
	store      *store.Store
	hub        *control.EventHub
	logs       *LogStore
	coreMgr    *core.Manager
	subSvc     *sub.Service
	groupSvc   *group.Service
	poolSvc    *pool.Service
	probeSvc   *probe.Service
	feedServer *exporter.FeedServer
	ctrlServer *control.Server

	reconcileMu        sync.Mutex
	regionalLaunches   chan struct{}
	debounceMu         sync.Mutex
	debounceTimer      *time.Timer
	reconcileStopped   bool
	inDynamicReconcile atomic.Bool

	bindingMu        sync.RWMutex
	activeBindings   map[int64]model.PortBinding
	warnMu           sync.Mutex
	prevCoreWarnings map[string]struct{}

	selectMu             sync.Mutex
	suppressGroupTrigger atomic.Bool
	suppressPoolTrigger  atomic.Int32

	exportMu       sync.RWMutex
	lastExportPath string
	lastExportAt   int64

	uploadRate   atomic.Int64
	downloadRate atomic.Int64
	activeConns  atomic.Int64
	trafficWake  chan struct{}

	ready            atomic.Bool
	updateMu         sync.Mutex
	updateStateMu    sync.RWMutex
	updateState      model.UpdateStatus
	updateClient     *update.Client
	updateTarget     string
	updateOriginal   os.FileInfo
	updateWake       chan struct{}
	updateRestart    chan *installedUpdate
	deferUpdateCheck bool

	bgWG            sync.WaitGroup
	stopOnce        sync.Once
	stopTriggerOnce sync.Once
	doneCh          chan struct{}
	stopErr         error
}

// New constructs a Daemon configured with opts without acquiring locks or opening sockets yet.
func New(opts Options) (*Daemon, error) {
	p, err := paths.Resolve(opts.DataDir)
	if err != nil {
		return nil, fmt.Errorf("daemon: resolve paths: %w", err)
	}
	if err := p.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("daemon: ensure dirs: %w", err)
	}

	ver := strings.TrimSpace(opts.Version)
	if ver == "" {
		ver = Version
	}
	ctrlAddr := strings.TrimSpace(opts.ControlAddr)
	if ctrlAddr == "" {
		ctrlAddr = "127.0.0.1:0"
	}

	d := &Daemon{
		paths:            p,
		controlAddr:      ctrlAddr,
		version:          ver,
		trafficWake:      make(chan struct{}, 1),
		regionalLaunches: make(chan struct{}, 1),
		doneCh:           make(chan struct{}),
		updateClient:     update.NewClient(),
		deferUpdateCheck: opts.deferUpdateCheck,
	}
	if opts.EnableUpdates {
		d.updateWake = make(chan struct{}, 1)
		if exe, err := os.Executable(); err == nil {
			d.updateTarget, _ = filepath.EvalSymlinks(exe)
			d.updateOriginal, _ = os.Stat(d.updateTarget)
		}
	}
	if opts.background {
		d.updateRestart = make(chan *installedUpdate, 1)
	}
	return d, nil
}

// Start acquires the data directory lock, opens the store, starts all services and the
// control server, writes daemon.runtime.json atomically, and runs initial reconciliation.
func (d *Daemon) Start(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	d.mu.Lock()
	if d.started {
		d.mu.Unlock()
		return errors.New("daemon: already started")
	}
	if d.stopping {
		d.mu.Unlock()
		return errors.New("daemon: already stopped")
	}
	d.mu.Unlock()

	if err := d.paths.EnsureDirs(); err != nil {
		return fmt.Errorf("daemon: ensure dirs: %w", err)
	}

	// Single-instance lock on data directory.
	fl, err := acquireFileLock(d.paths.LockPath())
	if err != nil {
		return err
	}

	cleanupOnError := func() {
		if d.probeSvc != nil {
			d.probeSvc.StopWatchdog()
		}
		if d.subSvc != nil {
			d.subSvc.StopScheduler()
		}
		_ = os.Remove(d.paths.RuntimePath())
		if d.ctrlServer != nil {
			sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = d.ctrlServer.Shutdown(sCtx)
			cancel()
		}
		if d.feedServer != nil {
			sCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = d.feedServer.Stop(sCtx)
			cancel()
		}
		if d.coreMgr != nil {
			_ = d.coreMgr.Stop()
		}
		if d.cancel != nil {
			d.cancel()
		}
		d.bgWG.Wait()
		if d.store != nil {
			_ = d.store.Close()
		}
		if d.logs != nil {
			d.logs.CloseErrorLog()
		}
		_ = fl.Release()
	}

	st, err := store.Open(d.paths.DBPath())
	if err != nil {
		_ = fl.Release()
		return fmt.Errorf("daemon: open store: %w", err)
	}

	settings, err := st.GetSettings()
	if err != nil {
		_ = st.Close()
		_ = fl.Release()
		return fmt.Errorf("daemon: load settings: %w", err)
	}

	token, err := generateHexToken(32)
	if err != nil {
		_ = st.Close()
		_ = fl.Release()
		return fmt.Errorf("daemon: generate control token: %w", err)
	}

	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	hub := control.NewEventHub()
	logs := NewLogStore(defaultLogCapacity, hub, token)
	logs.SetErrorLogFile(d.paths.ExeErrorLogPath(), d.paths.ErrorLogPath())

	d.mu.Lock()
	d.lock = fl
	d.store = st
	d.hub = hub
	d.logs = logs
	d.ctx = lifeCtx
	d.cancel = lifeCancel
	d.startedAt = time.Now()
	d.mu.Unlock()

	// Core engine & manager.
	engine := d.newEngine(settings)
	d.coreMgr = core.NewManager(engine, d.onCoreLog)

	// Domain services.
	d.groupSvc = group.New(st, group.WithOnChanged(d.onGroupChanged))
	d.poolSvc = pool.NewService(st, d.groupSvc, d.onPoolChanged)
	d.subSvc = sub.New(
		st,
		sub.WithProxyURLProvider(d.localProxyURL),
		sub.WithEventHandler(hub.Broadcast),
		sub.WithOnNodesChanged(d.onSubNodesChanged),
	)
	d.probeSvc = probe.NewService(st, d.coreMgr, d.groupSvc, hub.Broadcast, d.onProbeStateChanged)
	d.probeSvc.SetLogger(func(level, module, msg string) {
		d.logs.Add("app", level, module, msg)
	})
	d.feedServer = exporter.NewFeedServer(d)
	d.feedServer.SetAuthToken(token)

	// Control plane HTTP + WebSocket server.
	d.ctrlServer = control.NewServer(d, token, hub)
	d.ctrlServer.SetErrorLogger(func(level, module, msg string) {
		d.logs.Add("app", level, module, msg)
	})
	actualAddr, err := d.ctrlServer.Start(d.controlAddr)
	if err != nil {
		cleanupOnError()
		return fmt.Errorf("daemon: start control server: %w", err)
	}

	info := model.RuntimeInfo{
		PID:         os.Getpid(),
		ControlAddr: actualAddr,
		Token:       token,
		DataDir:     d.paths.DataDir,
		StartedAt:   d.startedAt.Unix(),
		Version:     d.version,
	}
	infoBytes, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		cleanupOnError()
		return fmt.Errorf("daemon: marshal runtime info: %w", err)
	}
	if err := writeFileAtomic(d.paths.RuntimePath(), infoBytes, 0o600); err != nil {
		cleanupOnError()
		return fmt.Errorf("daemon: write runtime discovery file: %w", err)
	}

	d.mu.Lock()
	d.runtimeInfo = info
	d.started = true
	d.mu.Unlock()

	// Start background schedulers and optional HTTP feed.
	if err := d.subSvc.StartScheduler(); err != nil {
		d.logf("app", "warn", "sub", "start subscription scheduler failed: %v", err)
	}
	d.probeSvc.StartWatchdog(lifeCtx)

	if settings.FeedAPIEnabled {
		if err := d.feedServer.Reconfigure(true, settings.FeedAPIListen); err != nil {
			d.logf("app", "error", "feed", "start feed api failed: %v", err)
		} else {
			d.logf("app", "info", "feed", "feed api listening on %s", d.feedServer.ListenAddr())
		}
	}

	// Start traffic monitor and run initial core + auto-export reconciliation.
	d.startTrafficMonitor()

	if err := d.ReconcileNow(); err != nil {
		// Keep daemon running so CLI/TUI can inspect status/logs or fix settings.
		d.logf("app", "warn", "daemon", "initial reconcile completed with error: %v", err)
	}

	d.logf("app", "info", "daemon", "daemon started (pid=%d, control=%s, data=%s)", info.PID, info.ControlAddr, info.DataDir)
	d.ready.Store(true)
	d.startUpdateChecks(lifeCtx)
	return nil
}

// Stop gracefully shuts down all daemon subsystems, removes daemon.runtime.json,
// closes the SQLite database, and releases the data directory lock. Safe to call multiple times.
func (d *Daemon) Stop() error {
	d.stopOnce.Do(func() {
		d.mu.Lock()
		wasStarted := d.started
		d.stopping = true
		d.mu.Unlock()

		if !wasStarted {
			close(d.doneCh)
			return
		}

		d.stopReconciler()

		if d.cancel != nil {
			d.cancel()
		}

		var errs []error

		if d.probeSvc != nil {
			d.probeSvc.StopWatchdog()
		}
		if d.subSvc != nil {
			d.subSvc.StopScheduler()
		}

		// Remove runtime discovery file early so new clients do not connect during shutdown.
		if err := os.Remove(d.paths.RuntimePath()); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("remove runtime file: %w", err))
		}

		if d.ctrlServer != nil {
			sCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := d.ctrlServer.Shutdown(sCtx); err != nil {
				errs = append(errs, fmt.Errorf("shutdown control server: %w", err))
			}
			cancel()
		}

		if d.feedServer != nil {
			sCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := d.feedServer.Stop(sCtx); err != nil {
				errs = append(errs, fmt.Errorf("stop feed server: %w", err))
			}
			cancel()
		}

		// Wait for any in-flight reconcile to complete before stopping core and closing store.
		d.reconcileMu.Lock()
		if d.coreMgr != nil {
			if err := d.coreMgr.Stop(); err != nil {
				errs = append(errs, fmt.Errorf("stop core: %w", err))
			}
		}
		d.reconcileMu.Unlock()

		d.bgWG.Wait()

		if d.store != nil {
			if err := d.store.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close store: %w", err))
			}
		}

		if d.logs != nil {
			d.logs.CloseErrorLog()
		}

		if d.lock != nil {
			if err := d.lock.Release(); err != nil {
				errs = append(errs, fmt.Errorf("release file lock: %w", err))
			}
		}

		d.stopErr = errors.Join(errs...)
		close(d.doneCh)
	})
	return d.stopErr
}

// Wait blocks until the daemon has finished shutting down and returns any shutdown error.
func (d *Daemon) Wait() error {
	<-d.doneCh
	return d.stopErr
}

// RuntimeInfo returns the active runtime discovery metadata for this daemon.
func (d *Daemon) RuntimeInfo() model.RuntimeInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.runtimeInfo
}

func (d *Daemon) isStopping() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopping
}

func (d *Daemon) baseCtx() context.Context {
	d.mu.Lock()
	ctx := d.ctx
	d.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (d *Daemon) newEngine(settings model.Settings) core.Engine {
	if strings.EqualFold(strings.TrimSpace(settings.EngineMode), "external") {
		return core.NewExternalEngine(settings.ExternalSingboxBin, d.paths.RuntimeDir(), d.onCoreLog)
	}
	return core.NewEmbeddedEngine(d.onCoreLog)
}

func (d *Daemon) onCoreLog(level, message string) {
	if d.logs != nil {
		d.logs.Add("core", level, "sing-box", message)
	}
}

func (d *Daemon) logf(source, level, module, format string, args ...any) {
	if d.logs != nil {
		d.logs.Add(source, level, module, fmt.Sprintf(format, args...))
	}
}

func (d *Daemon) onSubNodesChanged() {
	if d.hub != nil {
		d.hub.Broadcast("node.updated", map[string]any{"changed": true})
	}
	d.autoGroupIfEnabled()
	d.ScheduleReconcile()
}

func (d *Daemon) autoGroupIfEnabled() {
	if d.store == nil || d.groupSvc == nil || d.isStopping() {
		return
	}
	settings, err := d.store.GetSettings()
	if err != nil || !settings.AutoGroupOnSync {
		return
	}
	nodes, err := d.store.ListNodes(model.NodeFilter{EnabledOnly: true})
	if err != nil || len(nodes) == 0 {
		return
	}
	res, err := d.groupSvc.AutoGroup(model.AutoGroupRequest{})
	if err != nil {
		d.logf("app", "warn", "group", "auto-group on sync failed: %v", err)
		return
	}
	if res != nil && res.Created > 0 {
		d.logf("app", "info", "group", "auto-grouped %d group(s) on sync", res.Created)
	}
}

func (d *Daemon) onNodesChanged() {
	if d.hub != nil {
		d.hub.Broadcast("node.updated", map[string]any{"changed": true})
	}
	d.ScheduleReconcile()
}

func (d *Daemon) onGroupChanged() {
	if d.hub != nil {
		d.hub.Broadcast("group.updated", map[string]any{"changed": true})
	}
	if d.suppressGroupTrigger.Load() {
		return
	}
	d.ScheduleReconcile()
}

func (d *Daemon) onPoolChanged() {
	if d.inDynamicReconcile.Load() || d.suppressPoolTrigger.Load() > 0 {
		return
	}
	d.ScheduleReconcile()
}

func (d *Daemon) onProbeStateChanged() {
	d.RunAutoExports()

	// If the health guardian auto-disabled or auto-recovered any port binding,
	// reconcile sing-box immediately so dead ports close and recovered ports reopen.
	if d.bindingsEnabledStateChanged() {
		d.ScheduleReconcile()
		return
	}

	pools, err := d.store.ListProxyPools()
	if err != nil {
		return
	}
	for _, p := range pools {
		if !p.Enabled || !strings.EqualFold(strings.TrimSpace(p.SyncMode), "dynamic") {
			continue
		}
		if p.AliveOnly || p.MaxLatencyMS > 0 || p.DedupExitIP || p.MaxCount > 0 {
			d.ScheduleReconcile()
			return
		}
	}
}

func (d *Daemon) bindingsEnabledStateChanged() bool {
	bindings, err := d.store.ListPortBindings(0)
	if err != nil {
		return false
	}
	enabledNow := make(map[int64]model.PortBinding, len(bindings))
	for _, b := range bindings {
		if b.Enabled {
			enabledNow[b.ID] = b
		}
	}
	d.bindingMu.RLock()
	defer d.bindingMu.RUnlock()
	if len(enabledNow) != len(d.activeBindings) {
		return true
	}
	for id, cur := range enabledNow {
		prev, ok := d.activeBindings[id]
		if !ok || !cur.SameListener(prev) {
			return true
		}
	}
	return false
}

func (d *Daemon) localProxyURL() string {
	bindings, err := d.listExportBindings(true)
	if err != nil {
		return ""
	}
	for _, b := range bindings {
		if !b.Enabled || b.Port < 1 || b.Port > 65535 {
			continue
		}
		host := exporter.ResolveHost(b.Listen, "", "")
		proto := strings.ToLower(strings.TrimSpace(b.Protocol))
		scheme := "http"
		if proto == "socks" || proto == "socks5" {
			scheme = "socks5"
		}
		return exporter.ProxyURL(scheme, host, b.Port, b.Username, b.Password)
	}
	return ""
}

// --- exporter.FeedProvider implementation ---

func (d *Daemon) ListBindingsForFeed() ([]model.PortBinding, error) {
	return d.listExportBindings(true)
}

func (d *Daemon) listExportBindings(onlyLoaded bool) ([]model.PortBinding, error) {
	d.bindingMu.RLock()
	defer d.bindingMu.RUnlock()
	running := d.activeBindings != nil && d.coreMgr.IsRunning()
	if onlyLoaded && !running {
		return nil, nil
	}
	bindings, err := d.store.ListPortBindings(0)
	if err != nil {
		return nil, err
	}
	result := bindings[:0]
	for _, b := range bindings {
		applied, exists := d.activeBindings[b.ID]
		if !running || !exists || !b.SameListener(applied) {
			if onlyLoaded {
				continue
			}
			b.VerifyStatus, b.NodeStatus, b.VerifyLatencyMS = "unknown", "", 0
		}
		result = append(result, b)
	}
	return result, nil
}

func (d *Daemon) GetSettingsForFeed() (model.Settings, error) {
	return d.store.GetSettings()
}

func (d *Daemon) GetHealthForFeed() (model.DaemonStatus, error) {
	return d.Status()
}

// --- control.Backend: System / Daemon ---

func (d *Daemon) Status() (model.DaemonStatus, error) {
	subs, nodes, aliveNodes, groups, pools, bindings, aliveBindings, err := d.store.SummaryCounts()
	if err != nil {
		return model.DaemonStatus{}, err
	}
	settings, err := d.store.GetSettings()
	if err != nil {
		return model.DaemonStatus{}, err
	}

	coreMode := d.coreMgr.Mode()
	if coreMode == "" {
		coreMode = settings.EngineMode
	}

	feedRunning := d.feedServer != nil && d.feedServer.IsRunning()
	feedListen := ""
	if feedRunning {
		feedListen = d.feedServer.ListenAddr()
	} else if settings.FeedAPIEnabled {
		feedListen = settings.FeedAPIListen
	}

	d.exportMu.RLock()
	lastExportPath := d.lastExportPath
	lastExportAt := d.lastExportAt
	d.exportMu.RUnlock()

	if lastExportAt == 0 {
		if targets, err := d.store.ListExportTargets(); err == nil {
			for _, t := range targets {
				if t.LastExportedAt > lastExportAt && t.LastError == "" {
					lastExportAt = t.LastExportedAt
					lastExportPath = t.FilePath
				}
			}
		}
	}

	d.mu.Lock()
	startedAt := d.startedAt
	d.mu.Unlock()
	uptime := int64(0)
	if !startedAt.IsZero() {
		uptime = int64(time.Since(startedAt).Seconds())
		if uptime < 0 {
			uptime = 0
		}
	}

	return model.DaemonStatus{
		Ready:             d.ready.Load(),
		PID:               os.Getpid(),
		Version:           d.version,
		DataDir:           d.paths.DataDir,
		UptimeSec:         uptime,
		CoreRunning:       d.coreMgr.IsRunning(),
		CoreMode:          coreMode,
		CoreVersion:       d.coreMgr.Version(),
		CoreError:         d.coreMgr.LastError(),
		SubscriptionCount: subs,
		NodeCount:         nodes,
		AliveNodeCount:    aliveNodes,
		GroupCount:        groups,
		PoolCount:         pools,
		BindingCount:      bindings,
		AliveBindingCount: aliveBindings,
		UploadRate:        d.uploadRate.Load(),
		DownloadRate:      d.downloadRate.Load(),
		ActiveConnections: int(d.activeConns.Load()),
		FeedAPIEnabled:    feedRunning,
		FeedAPIListen:     feedListen,
		LastExportPath:    lastExportPath,
		LastExportAt:      lastExportAt,
	}, nil
}

func (d *Daemon) Reload() error {
	return d.ReconcileNow()
}

func (d *Daemon) StopDaemon() error {
	d.stopTriggerOnce.Do(func() {
		time.AfterFunc(50*time.Millisecond, func() {
			_ = d.Stop()
		})
	})
	return nil
}

func (d *Daemon) GetSettings() (model.Settings, error) {
	return d.store.GetSettings()
}

func (d *Daemon) SaveSettings(s model.Settings) (model.Settings, error) {
	d.reconcileMu.Lock()
	defer d.reconcileMu.Unlock()
	if d.isStopping() {
		return model.Settings{}, errors.New("daemon is stopping")
	}
	prev, err := d.store.GetSettings()
	if err != nil {
		return model.Settings{}, err
	}

	s.EngineMode = strings.ToLower(strings.TrimSpace(s.EngineMode))
	if s.EngineMode == "" {
		s.EngineMode = "embedded"
	}
	if s.EngineMode != "embedded" && s.EngineMode != "external" {
		return model.Settings{}, fmt.Errorf("%w: unsupported engine_mode %q", control.ErrBadRequest, s.EngineMode)
	}
	if strings.TrimSpace(s.LogLevel) == "" {
		s.LogLevel = "info"
	}
	if strings.TrimSpace(s.DefaultListen) == "" {
		s.DefaultListen = "127.0.0.1"
	}
	if strings.TrimSpace(s.DefaultProtocol) == "" {
		s.DefaultProtocol = "mixed"
	}
	if strings.TrimSpace(s.DefaultAuthMode) == "" {
		s.DefaultAuthMode = "none"
	}
	if strings.TrimSpace(s.TUIQuitBehavior) == "" {
		s.TUIQuitBehavior = "ask"
	}
	s.BuiltinJunkRegex = strings.TrimSpace(s.BuiltinJunkRegex)
	if _, err := regexp.Compile(s.BuiltinJunkRegex); err != nil &&
		(s.BuiltinJunkFilter || s.BuiltinJunkRegex != prev.BuiltinJunkRegex) {
		return model.Settings{}, fmt.Errorf("%w: invalid builtin_junk_regex: %v", control.ErrBadRequest, err)
	}

	engineChanged := !strings.EqualFold(prev.EngineMode, s.EngineMode) ||
		(s.EngineMode == "external" && strings.TrimSpace(prev.ExternalSingboxBin) != strings.TrimSpace(s.ExternalSingboxBin))
	configChanged := engineChanged || prev.LogLevel != s.LogLevel || prev.BypassLAN != s.BypassLAN ||
		prev.DefaultListen != s.DefaultListen || prev.ProbeTestURL != s.ProbeTestURL
	var replacement core.Engine
	if engineChanged {
		replacement = d.newEngine(s)
	}

	err = d.feedServer.ReconfigureAndCommit(s.FeedAPIEnabled, s.FeedAPIListen, func() error {
		persist := func() error { return d.store.SaveSettings(s) }
		if !configChanged {
			return persist()
		}
		candidate, err := d.buildCoreCandidate(s)
		if err != nil {
			return err
		}
		return d.applyCoreCandidate(d.baseCtx(), candidate, replacement, persist)
	})
	if err != nil {
		d.logf("app", "error", "settings", "apply settings failed: %v", err)
		return model.Settings{}, err
	}

	if d.probeSvc != nil && prev.HealthCheckIntervalSec != s.HealthCheckIntervalSec {
		d.probeSvc.UpdateWatchdogInterval(s.HealthCheckIntervalSec)
	}

	if engineChanged {
		d.ScheduleReconcile()
	}
	if configChanged {
		d.broadcastCoreState()
	}
	if configChanged || prev.ExportHost != s.ExportHost {
		d.RunAutoExports()
	}
	return d.store.GetSettings()
}

func (d *Daemon) BackupDB(destPath string) (string, error) {
	dest := strings.TrimSpace(destPath)
	if dest == "" {
		dest = filepath.Join(d.paths.BackupDir(), "sub2proxy-"+time.Now().Format("20060102-150405")+".db")
	}
	if err := d.store.Backup(dest); err != nil {
		return "", err
	}
	return dest, nil
}

func (d *Daemon) ListLogs(level, keyword string, limit int) ([]model.LogEntry, error) {
	return d.logs.List(level, keyword, limit), nil
}

func (d *Daemon) ClearLogs() error {
	d.logs.Clear()
	return nil
}

func (d *Daemon) ListConnections() ([]model.ConnectionInfo, error) {
	cc := d.coreMgr.ClashClient()
	if cc == nil {
		return []model.ConnectionInfo{}, nil
	}
	ctx, cancel := context.WithTimeout(d.baseCtx(), 5*time.Second)
	defer cancel()
	return cc.GetConnections(ctx)
}

func (d *Daemon) CloseConnection(id string) error {
	cc := d.coreMgr.ClashClient()
	if cc == nil {
		return errors.New("core is not running")
	}
	ctx, cancel := context.WithTimeout(d.baseCtx(), 5*time.Second)
	defer cancel()
	return cc.CloseConnection(ctx, id)
}

func (d *Daemon) CloseAllConnections() error {
	cc := d.coreMgr.ClashClient()
	if cc == nil {
		return errors.New("core is not running")
	}
	ctx, cancel := context.WithTimeout(d.baseCtx(), 5*time.Second)
	defer cancel()
	return cc.CloseAllConnections(ctx)
}

// --- control.Backend: Subscriptions ---

func (d *Daemon) ListSubscriptions() ([]model.Subscription, error) {
	return d.subSvc.List()
}

func (d *Daemon) CreateSubscription(req model.SubscriptionRequest) (*model.Subscription, error) {
	return d.subSvc.Create(req)
}

func (d *Daemon) UpdateSubscription(id int64, req model.SubscriptionRequest) (*model.Subscription, error) {
	return d.subSvc.Update(id, req)
}

func (d *Daemon) DeleteSubscription(id int64) error {
	return d.subSvc.Delete(id)
}

func (d *Daemon) SyncSubscription(id int64) error {
	return d.subSvc.Sync(d.baseCtx(), id)
}

func (d *Daemon) SyncAllSubscriptions() error {
	return d.subSvc.SyncAll(d.baseCtx())
}

func (d *Daemon) ImportManual(req model.ManualImportRequest) (*model.ManualImportResponse, error) {
	return d.subSvc.ImportManual(req)
}

func (d *Daemon) PreviewFilter(req model.FilterPreviewRequest) (*model.FilterPreviewResponse, error) {
	return d.subSvc.PreviewFilter(req)
}

func (d *Daemon) ListSyncHistory(subID int64, limit int) ([]model.SyncHistory, error) {
	return d.subSvc.ListSyncHistory(subID, limit)
}

func (d *Daemon) UserAgentOptions() []model.UserAgentOption {
	return d.subSvc.UserAgentOptions()
}

// --- control.Backend: Nodes ---

func (d *Daemon) ListNodes(filter model.NodeFilter) ([]model.Node, error) {
	nodes, err := d.store.ListNodes(filter)
	if err != nil {
		return nil, err
	}
	if filter.GroupID <= 0 {
		return nodes, nil
	}

	groupNodes, err := d.groupSvc.ResolveGroupNodes(filter.GroupID)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(groupNodes))
	for _, n := range groupNodes {
		allowed[n.UID] = struct{}{}
	}
	filtered := make([]model.Node, 0, len(groupNodes))
	for _, n := range nodes {
		if _, ok := allowed[n.UID]; ok {
			filtered = append(filtered, n)
		}
	}
	return filtered, nil
}

func (d *Daemon) GetNode(uid string) (*model.Node, error) {
	return d.store.GetNode(uid)
}

func (d *Daemon) UpdateNode(uid string, req model.NodeUpdateRequest) (*model.Node, error) {
	node, err := d.store.UpdateNode(uid, req)
	if err != nil {
		return nil, err
	}
	d.onNodesChanged()
	return node, nil
}

func (d *Daemon) DeleteNode(uid string) error {
	if err := d.store.DeleteNode(uid); err != nil {
		return err
	}
	d.onNodesChanged()
	return nil
}

func (d *Daemon) EncodeNodeURI(uid string) (string, error) {
	node, err := d.store.GetNode(uid)
	if err != nil {
		return "", err
	}
	return parser.EncodeProxyURI(*node)
}

// --- control.Backend: Groups ---

func (d *Daemon) ListGroups() ([]model.NodeGroup, error) {
	return d.groupSvc.List()
}

func (d *Daemon) CreateGroup(req model.NodeGroupRequest) (*model.NodeGroup, error) {
	return d.groupSvc.Create(req)
}

func (d *Daemon) UpdateGroup(id int64, req model.NodeGroupRequest) (*model.NodeGroup, error) {
	return d.groupSvc.Update(id, req)
}

func (d *Daemon) DeleteGroup(id int64) error {
	return d.groupSvc.Delete(id)
}

func (d *Daemon) PreviewGroup(req model.NodeGroupRequest) ([]model.Node, error) {
	return d.groupSvc.Preview(req)
}

func (d *Daemon) AutoGroup(req model.AutoGroupRequest) (*model.AutoGroupResult, error) {
	return d.groupSvc.AutoGroup(req)
}

func (d *Daemon) SelectGroupNode(groupID int64, nodeUID string) error {
	nodeUID = strings.TrimSpace(nodeUID)
	if nodeUID == "" {
		return fmt.Errorf("%w: node_uid is required", control.ErrBadRequest)
	}

	// Persist selection without triggering a core restart.
	d.selectMu.Lock()
	d.suppressGroupTrigger.Store(true)
	err := d.groupSvc.SetSelectedNode(groupID, nodeUID)
	d.suppressGroupTrigger.Store(false)
	d.selectMu.Unlock()
	if err != nil {
		return err
	}

	// Hot-switch via Clash API if core is running.
	if cc := d.coreMgr.ClashClient(); cc != nil {
		ctx, cancel := context.WithTimeout(d.baseCtx(), 5*time.Second)
		defer cancel()
		if err := cc.SelectProxy(ctx, core.GroupTag(groupID), core.OutboundTag(nodeUID)); err != nil {
			return fmt.Errorf("hot-switch group %d to node %s: %w", groupID, nodeUID, err)
		}
	}
	return nil
}

// --- control.Backend: Pools & Bindings ---

func (d *Daemon) ListPools() ([]model.ProxyPool, error) {
	return d.poolSvc.ListPools()
}

func (d *Daemon) CreatePool(req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	d.suppressPoolTrigger.Add(1)
	poolItem, err := d.poolSvc.CreatePool(req)
	d.suppressPoolTrigger.Add(-1)
	if err != nil {
		return nil, err
	}
	if err := d.reconcilePoolMutation(false); err != nil {
		return nil, err
	}
	return poolItem, nil
}

func (d *Daemon) UpdatePool(id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	d.suppressPoolTrigger.Add(1)
	poolItem, err := d.poolSvc.UpdatePool(id, req)
	d.suppressPoolTrigger.Add(-1)
	if err != nil {
		return nil, err
	}
	if err := d.reconcilePoolMutation(true); err != nil {
		return nil, err
	}
	return poolItem, nil
}

func (d *Daemon) DeletePool(id int64) error {
	d.suppressPoolTrigger.Add(1)
	err := d.poolSvc.DeletePool(id)
	d.suppressPoolTrigger.Add(-1)
	if err != nil {
		return err
	}
	return d.reconcilePoolMutation(true)
}

func (d *Daemon) RebuildPool(id int64) ([]model.PortBinding, error) {
	d.suppressPoolTrigger.Add(1)
	_, err := d.poolSvc.RebuildPool(id)
	d.suppressPoolTrigger.Add(-1)
	if err != nil {
		return nil, err
	}
	if err := d.reconcilePoolMutation(true); err != nil {
		return nil, err
	}
	return d.poolSvc.ListBindings(id)
}

func (d *Daemon) PreviewPool(req model.ProxyPoolRequest) (*model.PoolPreviewResult, error) {
	return d.poolSvc.PreviewPool(req)
}

func (d *Daemon) ListBindings(poolID int64) ([]model.PortBinding, error) {
	return d.poolSvc.ListBindings(poolID)
}

func (d *Daemon) UpdateBinding(id int64, req model.PortBindingUpdateRequest) (*model.PortBinding, error) {
	d.suppressPoolTrigger.Add(1)
	updated, err := d.poolSvc.UpdateBinding(id, req)
	d.suppressPoolTrigger.Add(-1)
	if err != nil {
		return nil, err
	}
	revokesAccess := (req.Enabled != nil && !*req.Enabled) ||
		req.Username != nil ||
		req.Password != nil ||
		req.Listen != nil ||
		req.Port != nil
	if err := d.reconcilePoolMutation(revokesAccess); err != nil {
		return nil, err
	}
	return updated, nil
}

func (d *Daemon) DeleteBinding(id int64) error {
	d.suppressPoolTrigger.Add(1)
	err := d.poolSvc.DeleteBinding(id)
	d.suppressPoolTrigger.Add(-1)
	if err != nil {
		return err
	}
	return d.reconcilePoolMutation(true)
}

// reconcilePoolMutation synchronously applies pool/binding changes to sing-box.
// When revokesAccess is true (e.g. disabling/deleting ports or rotating credentials)
// and core reload fails, the stale core is stopped fail-closed so revoked listeners
// or old passwords cannot keep accepting traffic.
func (d *Daemon) reconcilePoolMutation(revokesAccess bool) error {
	if !d.coreMgr.IsRunning() && d.isStopping() {
		return nil
	}
	err := d.ReconcileNow()
	if err == nil {
		return nil
	}
	if revokesAccess && d.coreMgr.IsRunning() {
		d.logf("app", "error", "reconcile", "stopping stale core fail-closed after access-revoking reload error: %s", core.RedactMessage(err.Error()))
		_ = d.coreMgr.Stop()
		d.bindingMu.Lock()
		d.activeBindings = nil
		d.bindingMu.Unlock()
		d.broadcastCoreState()
	}
	return err
}

// --- control.Backend: Probes ---

func (d *Daemon) RunProbe(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error) {
	return d.probeSvc.Run(ctx, req)
}

// --- control.Backend: Exports ---

func (d *Daemon) Export(req model.ExportRequest) (*model.ExportResponse, error) {
	return d.export(d.baseCtx(), req)
}

func (d *Daemon) export(ctx context.Context, req model.ExportRequest) (*model.ExportResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bindings, err := d.listExportBindings(req.AliveOnly)
	if err != nil {
		return nil, err
	}
	settings, err := d.store.GetSettings()
	if err != nil {
		return nil, err
	}

	resolved := d.resolveExportRequest(req)
	resp, err := exporter.RenderContext(ctx, bindings, resolved, settings)
	if err != nil {
		return nil, err
	}
	if resp.FilePath != "" {
		d.recordLastExport(resp.FilePath, resp.Generated)
	}
	return resp, nil
}

func (d *Daemon) ListExportTargets() ([]model.ExportTarget, error) {
	return d.store.ListExportTargets()
}

func (d *Daemon) CreateExportTarget(t model.ExportTarget) (*model.ExportTarget, error) {
	if strings.TrimSpace(t.FilePath) == "" {
		return nil, fmt.Errorf("%w: export target file_path is required", control.ErrBadRequest)
	}
	created, err := d.store.CreateExportTarget(t)
	if err != nil {
		return nil, err
	}
	if created.AutoSync {
		_, _ = d.runSingleExportTarget(d.baseCtx(), *created)
		if refreshed, err := d.store.GetExportTarget(created.ID); err == nil {
			created = refreshed
		}
	}
	return created, nil
}

func (d *Daemon) UpdateExportTarget(id int64, t model.ExportTarget) (*model.ExportTarget, error) {
	if strings.TrimSpace(t.FilePath) == "" {
		return nil, fmt.Errorf("%w: export target file_path is required", control.ErrBadRequest)
	}
	updated, err := d.store.UpdateExportTarget(id, t)
	if err != nil {
		return nil, err
	}
	if updated.AutoSync {
		_, _ = d.runSingleExportTarget(d.baseCtx(), *updated)
		if refreshed, err := d.store.GetExportTarget(updated.ID); err == nil {
			updated = refreshed
		}
	}
	return updated, nil
}

func (d *Daemon) DeleteExportTarget(id int64) error {
	return d.store.DeleteExportTarget(id)
}

func (d *Daemon) RunExportTarget(id int64) (*model.ExportResponse, error) {
	target, err := d.store.GetExportTarget(id)
	if err != nil {
		return nil, err
	}
	return d.runSingleExportTarget(d.baseCtx(), *target)
}

func (d *Daemon) runSingleExportTarget(ctx context.Context, t model.ExportTarget) (*model.ExportResponse, error) {
	req := model.ExportRequest{
		Format:       t.Format,
		Template:     t.Template,
		Scheme:       t.Scheme,
		ScopePoolID:  t.ScopePoolID,
		ScopeGroupID: t.ScopeGroupID,
		AliveOnly:    t.AliveOnly,
		UTF8BOM:      t.UTF8BOM,
		FilePath:     t.FilePath,
	}

	resp, err := d.export(ctx, req)
	now := time.Now().Unix()
	if err != nil {
		redactedErr := core.RedactMessage(err.Error())
		_ = d.store.UpdateExportTargetStatus(t.ID, now, 0, redactedErr)
		if d.hub != nil {
			d.hub.Broadcast("export.done", map[string]any{
				"target_id": t.ID,
				"name":      t.Name,
				"file_path": t.FilePath,
				"format":    t.Format,
				"row_count": 0,
				"error":     redactedErr,
			})
		}
		return nil, err
	}

	_ = d.store.UpdateExportTargetStatus(t.ID, resp.Generated, resp.RowCount, "")
	if d.hub != nil {
		d.hub.Broadcast("export.done", map[string]any{
			"target_id":    t.ID,
			"name":         t.Name,
			"file_path":    resp.FilePath,
			"format":       resp.Format,
			"row_count":    resp.RowCount,
			"generated_at": resp.Generated,
		})
	}
	return resp, nil
}

func (d *Daemon) resolveExportRequest(req model.ExportRequest) model.ExportRequest {
	out := req
	if out.ScopeGroupID > 0 && strings.TrimSpace(out.GroupName) == "" {
		if g, err := d.store.GetNodeGroup(out.ScopeGroupID); err == nil {
			out.GroupName = g.Name
		}
	} else if out.ScopeGroupID == 0 && strings.TrimSpace(out.GroupName) != "" {
		if g, err := d.store.GetNodeGroupByName(out.GroupName); err == nil {
			out.ScopeGroupID = g.ID
			out.GroupName = g.Name
		}
	}

	if out.ScopePoolID == 0 && strings.TrimSpace(out.PoolName) != "" {
		if p, err := d.store.GetProxyPoolByName(out.PoolName); err == nil {
			out.ScopePoolID = p.ID
			out.PoolName = p.Name
		}
	}
	return out
}

func (d *Daemon) recordLastExport(path string, ts int64) {
	if strings.TrimSpace(path) == "" {
		return
	}
	d.exportMu.Lock()
	d.lastExportPath = path
	d.lastExportAt = ts
	d.exportMu.Unlock()
}

// --- Helpers ---

func generateHexToken(numBytes int) (string, error) {
	if numBytes <= 0 {
		numBytes = 32
	}
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".sub2proxy-tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	_ = tmp.Chmod(perm)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
