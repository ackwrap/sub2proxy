package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"sub2proxy/internal/model"
)

// UpdateMode is stored separately from full settings writes, so an older or
// concurrently open settings screen cannot overwrite the update policy.
func (s *Store) UpdateMode() (string, error) {
	var mode string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = 'update_mode'`).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return model.UpdateCheck, nil
	}
	if err != nil {
		return "", fmt.Errorf("store: load update mode: %w", err)
	}
	switch mode {
	case model.UpdateCheck, model.UpdateInstall:
		return mode, nil
	default:
		return model.UpdateOff, nil
	}
}

func (s *Store) SaveUpdateMode(mode string) error {
	_, err := s.db.Exec(`
		INSERT INTO settings (key, value, updated_at) VALUES ('update_mode', ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
	`, mode, nowUnix())
	if err != nil {
		return fmt.Errorf("store: save update mode: %w", err)
	}
	return nil
}

// GetSettings loads persisted key/value settings merged over model.DefaultSettings().
func (s *Store) GetSettings() (model.Settings, error) {
	cfg := model.DefaultSettings()

	rows, err := s.db.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return cfg, fmt.Errorf("store: get settings: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			return cfg, fmt.Errorf("store: scan setting: %w", err)
		}
		switch key {
		case "engine_mode":
			cfg.EngineMode = val
		case "external_singbox_bin":
			cfg.ExternalSingboxBin = val
		case "log_level":
			cfg.LogLevel = val
		case "default_listen":
			cfg.DefaultListen = val
		case "export_host":
			cfg.ExportHost = val
		case "default_protocol":
			cfg.DefaultProtocol = val
		case "default_auth_mode":
			cfg.DefaultAuthMode = val
		case "default_auth_username":
			cfg.DefaultAuthUsername = val
		case "default_auth_password":
			cfg.DefaultAuthPassword = val
		case "probe_test_url":
			cfg.ProbeTestURL = val
		case "probe_fallback_urls":
			cfg.ProbeFallbackURLs = val
		case "probe_timeout_ms":
			if n, err := strconv.Atoi(val); err == nil {
				cfg.ProbeTimeoutMS = n
			}
		case "probe_concurrency":
			if n, err := strconv.Atoi(val); err == nil {
				cfg.ProbeConcurrency = n
			}
		case "exit_ip_url":
			cfg.ExitIPURL = val
		case "health_check_interval_sec":
			if n, err := strconv.Atoi(val); err == nil {
				cfg.HealthCheckIntervalSec = n
			}
		case "auto_disable_dead_ports":
			if b, err := strconv.ParseBool(val); err == nil {
				cfg.AutoDisableDeadPorts = b
			}
		case "dead_port_fail_threshold":
			if n, err := strconv.Atoi(val); err == nil && n > 0 {
				cfg.DeadPortFailThreshold = n
			}
		case "auto_recover_ports":
			if b, err := strconv.ParseBool(val); err == nil {
				cfg.AutoRecoverPorts = b
			}
		case "feed_api_enabled":
			if b, err := strconv.ParseBool(val); err == nil {
				cfg.FeedAPIEnabled = b
			}
		case "feed_api_listen":
			cfg.FeedAPIListen = val
		case "tui_quit_behavior":
			cfg.TUIQuitBehavior = val
		case "language":
			if val == "zh" || val == "en" {
				cfg.Language = val
			}
		case "bypass_lan":
			if b, err := strconv.ParseBool(val); err == nil {
				cfg.BypassLAN = b
			}
		case "builtin_junk_filter":
			if b, err := strconv.ParseBool(val); err == nil {
				cfg.BuiltinJunkFilter = b
			}
		case "builtin_junk_regex":
			cfg.BuiltinJunkRegex = val
		case "auto_group_on_sync":
			if b, err := strconv.ParseBool(val); err == nil {
				cfg.AutoGroupOnSync = b
			}
		}
	}
	if err := rows.Err(); err != nil {
		return cfg, fmt.Errorf("store: get settings rows: %w", err)
	}
	return cfg, nil
}

// SaveSettings persists all fields of model.Settings atomically in a transaction.
func (s *Store) SaveSettings(cfg model.Settings) error {
	pairs := [][2]string{
		{"engine_mode", cfg.EngineMode},
		{"external_singbox_bin", cfg.ExternalSingboxBin},
		{"log_level", cfg.LogLevel},
		{"default_listen", cfg.DefaultListen},
		{"export_host", cfg.ExportHost},
		{"default_protocol", cfg.DefaultProtocol},
		{"default_auth_mode", cfg.DefaultAuthMode},
		{"default_auth_username", cfg.DefaultAuthUsername},
		{"default_auth_password", cfg.DefaultAuthPassword},
		{"probe_test_url", cfg.ProbeTestURL},
		{"probe_fallback_urls", cfg.ProbeFallbackURLs},
		{"probe_timeout_ms", strconv.Itoa(cfg.ProbeTimeoutMS)},
		{"probe_concurrency", strconv.Itoa(cfg.ProbeConcurrency)},
		{"exit_ip_url", cfg.ExitIPURL},
		{"health_check_interval_sec", strconv.Itoa(cfg.HealthCheckIntervalSec)},
		{"auto_disable_dead_ports", strconv.FormatBool(cfg.AutoDisableDeadPorts)},
		{"dead_port_fail_threshold", strconv.Itoa(cfg.DeadPortFailThreshold)},
		{"auto_recover_ports", strconv.FormatBool(cfg.AutoRecoverPorts)},
		{"feed_api_enabled", strconv.FormatBool(cfg.FeedAPIEnabled)},
		{"feed_api_listen", cfg.FeedAPIListen},
		{"tui_quit_behavior", cfg.TUIQuitBehavior},
		{"language", cfg.Language},
		{"bypass_lan", strconv.FormatBool(cfg.BypassLAN)},
		{"builtin_junk_filter", strconv.FormatBool(cfg.BuiltinJunkFilter)},
		{"builtin_junk_regex", cfg.BuiltinJunkRegex},
		{"auto_group_on_sync", strconv.FormatBool(cfg.AutoGroupOnSync)},
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin save settings: %w", err)
	}
	defer rollbackQuietly(tx)

	stmt, err := tx.Prepare(`
		INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value      = excluded.value,
			updated_at = excluded.updated_at
	`)
	if err != nil {
		return fmt.Errorf("store: prepare save settings: %w", err)
	}
	defer stmt.Close()

	now := nowUnix()
	for _, kv := range pairs {
		if _, err := stmt.Exec(kv[0], kv[1], now); err != nil {
			return fmt.Errorf("store: save setting %q: %w", kv[0], err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit save settings: %w", err)
	}
	return nil
}
