package core

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
)

// LogCallback receives redacted log lines emitted by the active sing-box core.
type LogCallback func(level, message string)

// Engine abstracts an embedded or external sing-box core runtime.
type Engine interface {
	Start(ctx context.Context, configJSON []byte) error
	Reload(ctx context.Context, configJSON []byte) error
	Stop() error
	Validate(configJSON []byte) error
	IsRunning() bool
	Mode() string
	Version() string
	ClashAPIAddr() string
	ClashAPISecret() string
}

// Manager coordinates Engine lifecycle safely with mutex serialization,
// atomic active config tracking, pre-validation before reload, redacted errors,
// and automatic Clash API client provisioning.
type Manager struct {
	mu           sync.Mutex
	engine       Engine
	logCB        LogCallback
	activeConfig atomic.Pointer[[]byte]
	lastError    string

	clashClient *ClashClient
	clashAddr   string
	clashSecret string
}

// NewManager creates a lifecycle manager around engine.
func NewManager(engine Engine, logCB LogCallback) *Manager {
	return &Manager{
		engine: engine,
		logCB:  logCB,
	}
}

// SetLogCallback updates the log callback used by Manager.
func (m *Manager) SetLogCallback(cb LogCallback) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logCB = cb
}

// SetEngine swaps the underlying engine. If an existing engine is running, it is stopped first.
func (m *Manager) SetEngine(engine Engine) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.engine != nil && m.engine.IsRunning() {
		if err := m.engine.Stop(); err != nil {
			return err
		}
	}
	m.engine = engine
	m.activeConfig.Store(nil)
	m.clashClient = nil
	m.clashAddr = ""
	m.clashSecret = ""
	return nil
}

// Validate pre-validates configJSON against the underlying engine without modifying running state.
func (m *Manager) Validate(configJSON []byte) error {
	m.mu.Lock()
	eng := m.engine
	m.mu.Unlock()

	if eng == nil {
		return errors.New("core engine not configured")
	}
	if err := eng.Validate(configJSON); err != nil {
		return errors.New(RedactConfigError(err.Error(), configJSON))
	}
	return nil
}

// Start pre-validates and starts the core with configJSON.
func (m *Manager) Start(ctx context.Context, configJSON []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.engine == nil {
		return errors.New("core engine not configured")
	}
	if err := m.engine.Validate(configJSON); err != nil {
		redacted := RedactConfigError(err.Error(), configJSON)
		m.lastError = redacted
		m.emitLog("error", "config validation failed: "+redacted)
		return fmt.Errorf("validate config: %s", redacted)
	}
	if err := m.engine.Start(ctx, configJSON); err != nil {
		redacted := RedactConfigError(err.Error(), configJSON)
		m.lastError = redacted
		m.emitLog("error", "core start failed: "+redacted)
		return fmt.Errorf("start core: %s", redacted)
	}

	m.storeActiveConfig(configJSON)
	m.lastError = ""
	m.refreshClashClientLocked()
	m.emitLog("info", fmt.Sprintf("core started (%s %s)", m.engine.Mode(), m.engine.Version()))
	return nil
}

// Reload pre-validates configJSON before touching the running core.
// If validation fails, the previous running instance remains completely intact.
// If applying the new config fails after stopping the previous instance, Manager
// attempts to restore the previous config so service interruption is minimized.
func (m *Manager) Reload(ctx context.Context, configJSON []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.engine == nil {
		return errors.New("core engine not configured")
	}

	// Pre-validate before disrupting the active instance.
	if err := m.engine.Validate(configJSON); err != nil {
		redacted := RedactConfigError(err.Error(), configJSON)
		m.lastError = redacted
		m.emitLog("error", "reload validation failed (keeping current instance): "+redacted)
		return fmt.Errorf("validate config: %s", redacted)
	}

	prevCfg := m.loadActiveConfig()
	wasRunning := m.engine.IsRunning()

	var err error
	if wasRunning {
		err = m.engine.Reload(ctx, configJSON)
	} else {
		err = m.engine.Start(ctx, configJSON)
	}
	if err != nil {
		redacted := RedactConfigError(err.Error(), configJSON)
		m.lastError = redacted
		m.emitLog("error", "core reload failed: "+redacted)

		// Best-effort rollback if reload stopped the old instance and failed to start the new one.
		if wasRunning && !m.engine.IsRunning() && len(prevCfg) > 0 {
			m.emitLog("warn", "attempting rollback to previous working core config")
			if rbErr := m.engine.Start(context.Background(), prevCfg); rbErr == nil {
				m.refreshClashClientLocked()
				m.emitLog("info", "rolled back to previous working core config")
			} else {
				m.emitLog("error", "rollback failed: "+RedactConfigError(rbErr.Error(), prevCfg))
			}
		}
		return fmt.Errorf("reload core: %s", redacted)
	}

	m.storeActiveConfig(configJSON)
	m.lastError = ""
	m.refreshClashClientLocked()
	m.emitLog("info", fmt.Sprintf("core reloaded (%s %s)", m.engine.Mode(), m.engine.Version()))
	return nil
}

// Stop stops the active core instance.
func (m *Manager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.engine == nil {
		return nil
	}
	err := m.engine.Stop()
	m.clashClient = nil
	m.clashAddr = ""
	m.clashSecret = ""
	if err != nil {
		m.lastError = RedactMessage(err.Error())
		return err
	}
	m.emitLog("info", "core stopped")
	return nil
}

// IsRunning reports whether the managed engine is currently running.
func (m *Manager) IsRunning() bool {
	m.mu.Lock()
	eng := m.engine
	m.mu.Unlock()
	if eng == nil {
		return false
	}
	return eng.IsRunning()
}

// Mode returns the underlying engine mode ("embedded" or "external").
func (m *Manager) Mode() string {
	m.mu.Lock()
	eng := m.engine
	m.mu.Unlock()
	if eng == nil {
		return ""
	}
	return eng.Mode()
}

// Version returns the underlying sing-box core version.
func (m *Manager) Version() string {
	m.mu.Lock()
	eng := m.engine
	m.mu.Unlock()
	if eng == nil {
		return ""
	}
	return eng.Version()
}

// ClashAPIAddr returns the active Clash API address.
func (m *Manager) ClashAPIAddr() string {
	m.mu.Lock()
	eng := m.engine
	m.mu.Unlock()
	if eng == nil {
		return ""
	}
	return eng.ClashAPIAddr()
}

// ClashAPISecret returns the active Clash API secret.
func (m *Manager) ClashAPISecret() string {
	m.mu.Lock()
	eng := m.engine
	m.mu.Unlock()
	if eng == nil {
		return ""
	}
	return eng.ClashAPISecret()
}

// ActiveConfig returns a defensive copy of the currently active config JSON.
func (m *Manager) ActiveConfig() []byte {
	return m.loadActiveConfig()
}

// LastError returns the most recent redacted error encountered during Start/Reload/Stop.
func (m *Manager) LastError() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastError
}

// ClashClient returns an automatically provisioned ClashClient targeting the running engine,
// or nil if the engine is not running or has no Clash API address.
func (m *Manager) ClashClient() *ClashClient {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.engine == nil || !m.engine.IsRunning() {
		return nil
	}
	m.refreshClashClientLocked()
	return m.clashClient
}

func (m *Manager) refreshClashClientLocked() {
	if m.engine == nil {
		m.clashClient = nil
		m.clashAddr = ""
		m.clashSecret = ""
		return
	}
	addr := m.engine.ClashAPIAddr()
	secret := m.engine.ClashAPISecret()
	if addr == "" {
		m.clashClient = nil
		m.clashAddr = ""
		m.clashSecret = ""
		return
	}
	if m.clashClient == nil || m.clashAddr != addr || m.clashSecret != secret {
		m.clashClient = NewClashClient(addr, secret)
		m.clashAddr = addr
		m.clashSecret = secret
	}
}

func (m *Manager) storeActiveConfig(cfg []byte) {
	cp := make([]byte, len(cfg))
	copy(cp, cfg)
	m.activeConfig.Store(&cp)
}

func (m *Manager) loadActiveConfig() []byte {
	ptr := m.activeConfig.Load()
	if ptr == nil || len(*ptr) == 0 {
		return nil
	}
	cp := make([]byte, len(*ptr))
	copy(cp, *ptr)
	return cp
}

func (m *Manager) emitLog(level, msg string) {
	if m.logCB != nil {
		m.logCB(level, RedactMessage(msg))
	}
}
