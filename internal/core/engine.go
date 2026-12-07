package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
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
	return m.ApplyConfig(ctx, configJSON, nil, nil)
}

// ApplyConfig validates a candidate before disrupting the running core. If
// replacement is provided it is swapped in only on success. commit runs after
// startup and may reject the change, in which case the old core is restored.
func (m *Manager) ApplyConfig(ctx context.Context, configJSON []byte, replacement Engine, commit func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	previous := m.engine
	next := previous
	if replacement != nil {
		next = replacement
	}
	if next == nil {
		return errors.New("core engine not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	prevCfg := m.loadActiveConfig()
	wasRunning := previous != nil && previous.IsRunning()
	if replacement == nil && wasRunning && bytes.Equal(prevCfg, configJSON) {
		if commit != nil {
			if err := commit(); err != nil {
				return err
			}
		}
		m.lastError = ""
		return nil
	}

	// Pre-validate before disrupting the active instance.
	if err := next.Validate(configJSON); err != nil {
		redacted := RedactConfigError(err.Error(), configJSON)
		m.lastError = redacted
		m.emitLog("error", "reload validation failed (keeping current instance): "+redacted)
		return fmt.Errorf("validate config: %s", redacted)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	var err error
	if wasRunning {
		err = previous.Stop()
	}
	if err == nil {
		err = next.Start(ctx, configJSON)
	}
	if err == nil && ctx.Err() != nil {
		err = errors.Join(ctx.Err(), next.Stop())
	}
	if err == nil && commit != nil {
		if commitErr := commit(); commitErr != nil {
			err = errors.Join(commitErr, next.Stop())
		}
	}
	if err != nil {
		redacted := RedactConfigError(err.Error(), configJSON)
		m.emitLog("error", "core reload failed: "+redacted)

		if wasRunning && !previous.IsRunning() && len(prevCfg) > 0 {
			m.emitLog("warn", "attempting rollback to previous working core config")
			rbCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			rbErr := previous.Start(rbCtx, prevCfg)
			cancel()
			if rbErr == nil {
				m.emitLog("info", "rolled back to previous working core config")
			} else {
				message := "core rollback failed: " + RedactConfigError(rbErr.Error(), prevCfg)
				redacted += "; " + message
				m.emitLog("error", message)
			}
		}
		m.lastError = redacted
		m.refreshClashClientLocked()
		return fmt.Errorf("reload core: %s", redacted)
	}

	m.engine = next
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
