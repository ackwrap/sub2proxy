package store

import (
	"database/sql"
	"fmt"
)

type migration struct {
	version int
	name    string
	stmts   []string
}

var migrations = []migration{
	{
		version: 1,
		name:    "initial_schema",
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS subscriptions (
				id                  INTEGER PRIMARY KEY AUTOINCREMENT,
				name                TEXT NOT NULL,
				url                 TEXT NOT NULL DEFAULT '',
				source_type         TEXT NOT NULL DEFAULT 'http',
				user_agent          TEXT NOT NULL DEFAULT '',
				use_proxy           INTEGER NOT NULL DEFAULT 0,
				cron_expr           TEXT NOT NULL DEFAULT '',
				sync_mode           TEXT NOT NULL DEFAULT 'off',
				include_regex       TEXT NOT NULL DEFAULT '',
				exclude_regex       TEXT NOT NULL DEFAULT '',
				enabled             INTEGER NOT NULL DEFAULT 1,
				node_count          INTEGER NOT NULL DEFAULT 0,
				traffic_used_bytes  INTEGER NOT NULL DEFAULT 0,
				traffic_total_bytes INTEGER NOT NULL DEFAULT 0,
				expire_at           INTEGER NOT NULL DEFAULT 0,
				last_sync_at        INTEGER NOT NULL DEFAULT 0,
				last_sync_status    TEXT NOT NULL DEFAULT 'idle',
				last_sync_error     TEXT NOT NULL DEFAULT '',
				created_at          INTEGER NOT NULL,
				updated_at          INTEGER NOT NULL
			);`,
			`CREATE TABLE IF NOT EXISTS nodes (
				uid                TEXT PRIMARY KEY,
				subscription_id    INTEGER NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
				name               TEXT NOT NULL DEFAULT '',
				custom_name        TEXT NOT NULL DEFAULT '',
				name_overridden    INTEGER NOT NULL DEFAULT 0,
				type               TEXT NOT NULL DEFAULT '',
				server             TEXT NOT NULL DEFAULT '',
				server_port        INTEGER NOT NULL DEFAULT 0,
				raw                TEXT NOT NULL DEFAULT '',
				raw_json           TEXT NOT NULL DEFAULT '',
				unsupported_reason TEXT NOT NULL DEFAULT '',
				enabled            INTEGER NOT NULL DEFAULT 1,
				favorite           INTEGER NOT NULL DEFAULT 0,
				status             TEXT NOT NULL DEFAULT 'unknown',
				latency_ms         INTEGER NOT NULL DEFAULT 0,
				last_tested_at     INTEGER NOT NULL DEFAULT 0,
				exit_ip            TEXT NOT NULL DEFAULT '',
				exit_country       TEXT NOT NULL DEFAULT '',
				exit_asn           TEXT NOT NULL DEFAULT '',
				exit_probed_at     INTEGER NOT NULL DEFAULT 0,
				created_at         INTEGER NOT NULL,
				updated_at         INTEGER NOT NULL
			);`,
			`CREATE INDEX IF NOT EXISTS idx_nodes_subscription_id ON nodes(subscription_id);`,
			`CREATE TABLE IF NOT EXISTS node_groups (
				id                   INTEGER PRIMARY KEY AUTOINCREMENT,
				name                 TEXT NOT NULL UNIQUE,
				type                 TEXT NOT NULL DEFAULT 'urltest',
				filter_subscriptions TEXT NOT NULL DEFAULT '',
				filter_protocols     TEXT NOT NULL DEFAULT '',
				filter_include       TEXT NOT NULL DEFAULT '',
				filter_exclude       TEXT NOT NULL DEFAULT '',
				pinned_node_uids     TEXT NOT NULL DEFAULT '[]',
				excluded_node_uids   TEXT NOT NULL DEFAULT '[]',
				test_url             TEXT NOT NULL DEFAULT '',
				test_interval_sec    INTEGER NOT NULL DEFAULT 300,
				tolerance_ms         INTEGER NOT NULL DEFAULT 50,
				priority             INTEGER NOT NULL DEFAULT 0,
				enabled              INTEGER NOT NULL DEFAULT 1,
				is_template          INTEGER NOT NULL DEFAULT 0,
				selected_node_uid    TEXT NOT NULL DEFAULT '',
				created_at           INTEGER NOT NULL,
				updated_at           INTEGER NOT NULL
			);`,
			`CREATE TABLE IF NOT EXISTS proxy_pools (
				id             INTEGER PRIMARY KEY AUTOINCREMENT,
				name           TEXT NOT NULL UNIQUE,
				kind           TEXT NOT NULL DEFAULT 'batch',
				source_type    TEXT NOT NULL DEFAULT 'all',
				source_id      INTEGER NOT NULL DEFAULT 0,
				node_uid       TEXT NOT NULL DEFAULT '',
				manual_uids    TEXT NOT NULL DEFAULT '[]',
				protocol       TEXT NOT NULL DEFAULT 'mixed',
				listen         TEXT NOT NULL DEFAULT '127.0.0.1',
				start_port     INTEGER NOT NULL DEFAULT 0,
				fixed_port     INTEGER NOT NULL DEFAULT 0,
				max_count      INTEGER NOT NULL DEFAULT 0,
				alive_only     INTEGER NOT NULL DEFAULT 0,
				max_latency_ms INTEGER NOT NULL DEFAULT 0,
				dedup_exit_ip  INTEGER NOT NULL DEFAULT 0,
				auth_mode      TEXT NOT NULL DEFAULT 'none',
				auth_username  TEXT NOT NULL DEFAULT '',
				auth_password  TEXT NOT NULL DEFAULT '',
				sync_mode      TEXT NOT NULL DEFAULT 'dynamic',
				enabled        INTEGER NOT NULL DEFAULT 1,
				created_at     INTEGER NOT NULL,
				updated_at     INTEGER NOT NULL
			);`,
			`CREATE TABLE IF NOT EXISTS port_bindings (
				id                INTEGER PRIMARY KEY AUTOINCREMENT,
				pool_id           INTEGER NOT NULL REFERENCES proxy_pools(id) ON DELETE CASCADE,
				port              INTEGER NOT NULL,
				protocol          TEXT NOT NULL DEFAULT 'mixed',
				listen            TEXT NOT NULL DEFAULT '127.0.0.1',
				target_type       TEXT NOT NULL DEFAULT 'node',
				target_ref        TEXT NOT NULL DEFAULT '',
				username          TEXT NOT NULL DEFAULT '',
				password          TEXT NOT NULL DEFAULT '',
				verify_status     TEXT NOT NULL DEFAULT 'unknown',
				verify_latency_ms INTEGER NOT NULL DEFAULT 0,
				last_verified_at  INTEGER NOT NULL DEFAULT 0,
				enabled           INTEGER NOT NULL DEFAULT 1,
				created_at        INTEGER NOT NULL,
				updated_at        INTEGER NOT NULL,
				UNIQUE(listen, port)
			);`,
			`CREATE INDEX IF NOT EXISTS idx_port_bindings_pool_id ON port_bindings(pool_id);`,
			`CREATE TABLE IF NOT EXISTS export_targets (
				id               INTEGER PRIMARY KEY AUTOINCREMENT,
				name             TEXT NOT NULL,
				file_path        TEXT NOT NULL,
				format           TEXT NOT NULL DEFAULT 'csv',
				template         TEXT NOT NULL DEFAULT 'standard',
				scheme           TEXT NOT NULL DEFAULT 'socks5',
				scope_pool_id    INTEGER NOT NULL DEFAULT 0,
				scope_group_id   INTEGER NOT NULL DEFAULT 0,
				alive_only       INTEGER NOT NULL DEFAULT 0,
				utf8_bom         INTEGER NOT NULL DEFAULT 1,
				auto_sync        INTEGER NOT NULL DEFAULT 1,
				last_exported_at INTEGER NOT NULL DEFAULT 0,
				last_row_count   INTEGER NOT NULL DEFAULT 0,
				last_error       TEXT NOT NULL DEFAULT '',
				created_at       INTEGER NOT NULL,
				updated_at       INTEGER NOT NULL
			);`,
			`CREATE TABLE IF NOT EXISTS settings (
				key        TEXT PRIMARY KEY,
				value      TEXT NOT NULL DEFAULT '',
				updated_at INTEGER NOT NULL
			);`,
			`CREATE TABLE IF NOT EXISTS sync_history (
				id              INTEGER PRIMARY KEY AUTOINCREMENT,
				subscription_id INTEGER NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
				started_at      INTEGER NOT NULL,
				finished_at     INTEGER NOT NULL DEFAULT 0,
				status          TEXT NOT NULL DEFAULT 'ok',
				parsed_count    INTEGER NOT NULL DEFAULT 0,
				filtered_count  INTEGER NOT NULL DEFAULT 0,
				added_count     INTEGER NOT NULL DEFAULT 0,
				removed_count   INTEGER NOT NULL DEFAULT 0,
				error_message   TEXT NOT NULL DEFAULT ''
			);`,
			`CREATE INDEX IF NOT EXISTS idx_sync_history_sub_started ON sync_history(subscription_id, started_at DESC);`,
		},
	},
	{
		version: 2,
		name:    "subscription node membership",
		stmts: []string{
			`ALTER TABLE nodes RENAME TO nodes_v1;`,
			`CREATE TABLE nodes (
				uid                TEXT PRIMARY KEY,
				custom_name        TEXT NOT NULL DEFAULT '',
				name_overridden    INTEGER NOT NULL DEFAULT 0,
				type               TEXT NOT NULL DEFAULT '',
				server             TEXT NOT NULL DEFAULT '',
				server_port        INTEGER NOT NULL DEFAULT 0,
				raw                TEXT NOT NULL DEFAULT '',
				raw_json           TEXT NOT NULL DEFAULT '',
				unsupported_reason TEXT NOT NULL DEFAULT '',
				enabled            INTEGER NOT NULL DEFAULT 1,
				favorite           INTEGER NOT NULL DEFAULT 0,
				status             TEXT NOT NULL DEFAULT 'unknown',
				latency_ms         INTEGER NOT NULL DEFAULT 0,
				last_tested_at     INTEGER NOT NULL DEFAULT 0,
				exit_ip            TEXT NOT NULL DEFAULT '',
				exit_country       TEXT NOT NULL DEFAULT '',
				exit_asn           TEXT NOT NULL DEFAULT '',
				exit_probed_at     INTEGER NOT NULL DEFAULT 0,
				created_at         INTEGER NOT NULL DEFAULT 0,
				updated_at         INTEGER NOT NULL DEFAULT 0
			);`,
			`INSERT INTO nodes (
				uid, custom_name, name_overridden, type, server, server_port, raw, raw_json, unsupported_reason,
				enabled, favorite, status, latency_ms, last_tested_at, exit_ip, exit_country, exit_asn,
				exit_probed_at, created_at, updated_at
			) SELECT uid, custom_name, name_overridden, type, server, server_port, raw, raw_json, unsupported_reason,
				enabled, favorite, status, latency_ms, last_tested_at, exit_ip, exit_country, exit_asn,
				exit_probed_at, created_at, updated_at FROM nodes_v1;`,
			`CREATE TABLE subscription_nodes (
				subscription_id INTEGER NOT NULL REFERENCES subscriptions(id) ON DELETE CASCADE,
				node_uid        TEXT NOT NULL REFERENCES nodes(uid) ON DELETE CASCADE,
				name            TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (subscription_id, node_uid)
			);`,
			`INSERT INTO subscription_nodes (subscription_id, node_uid, name)
			 SELECT subscription_id, uid, name FROM nodes_v1;`,
			`CREATE INDEX idx_subscription_nodes_uid ON subscription_nodes(node_uid, subscription_id);`,
			`DROP TABLE nodes_v1;`,
			`UPDATE subscriptions SET node_count = (SELECT COUNT(*) FROM subscription_nodes WHERE subscription_id = subscriptions.id);`,
		},
	},
	{
		version: 3,
		name:    "port binding overrides",
		stmts: []string{
			`ALTER TABLE port_bindings ADD COLUMN slot_protocol TEXT NOT NULL DEFAULT '';`,
			`UPDATE port_bindings SET slot_protocol = COALESCE(
				(SELECT NULLIF(pp.protocol, 'dual') FROM proxy_pools pp WHERE pp.id = pool_id), protocol);`,
			`CREATE TABLE port_binding_overrides (
				pool_id       INTEGER NOT NULL REFERENCES proxy_pools(id) ON DELETE CASCADE,
				target_type   TEXT NOT NULL,
				target_ref    TEXT NOT NULL,
				slot_protocol TEXT NOT NULL,
				port          INTEGER,
				protocol      TEXT,
				listen        TEXT,
				username      TEXT,
				password      TEXT,
				enabled       INTEGER,
				removed       INTEGER NOT NULL DEFAULT 0,
				PRIMARY KEY (pool_id, target_type, target_ref, slot_protocol)
			);`,
			`INSERT INTO port_binding_overrides (pool_id, target_type, target_ref, slot_protocol,
				protocol, listen, enabled)
			SELECT pb.pool_id, pb.target_type, pb.target_ref, pb.slot_protocol,
				CASE WHEN pb.protocol <> pb.slot_protocol THEN pb.protocol END,
				CASE WHEN pb.listen <> pp.listen THEN pb.listen END,
				CASE WHEN pb.enabled <> pp.enabled THEN pb.enabled END
			FROM port_bindings pb JOIN proxy_pools pp ON pp.id = pb.pool_id
			WHERE pb.protocol <> pb.slot_protocol OR pb.listen <> pp.listen OR pb.enabled <> pp.enabled
			ON CONFLICT DO NOTHING;`,
		},
	},
	{
		version: 4,
		name:    "regional launch ownership and safer notice filter",
		stmts: []string{
			`ALTER TABLE node_groups ADD COLUMN regional_subscription_id INTEGER REFERENCES subscriptions(id);`,
			`ALTER TABLE node_groups ADD COLUMN regional_template TEXT NOT NULL DEFAULT '';`,
			`CREATE UNIQUE INDEX idx_regional_group ON node_groups(COALESCE(regional_subscription_id, 0), regional_template)
			 WHERE regional_template <> '';`,
			`ALTER TABLE proxy_pools ADD COLUMN regional_managed INTEGER NOT NULL DEFAULT 0;`,
			`CREATE UNIQUE INDEX idx_regional_pool ON proxy_pools(source_id, kind)
			 WHERE regional_managed = 1 AND source_type = 'group';`,
			// An empty value selects the current built-in default; user patterns are kept.
			`UPDATE settings SET value = '' WHERE key = 'builtin_junk_regex' AND value =
			'(?i)(剩余流量|剩余|套餐到期|到期|过期|距离下次|重置|流量|官网|网址|域名|防失联|失联|公告|通知|客服|续费|充值|邀请|返利|群组|电报|频道|教程|更新订阅|订阅更新|禁止|说明|欢迎|试用|测试节点|维护中|故障|暂不可用|已下线|\b(traffic|expire|expired|remaining|reset\s*day|website|official|notice|announcement|support|telegram|tg\s*group|channel|renew|recharge|invite|tutorial|update\s*sub|maintenance|offline|invalid)\b)';`,
		},
	},
	{
		version: 5,
		name:    "port binding health guardian state",
		stmts: []string{
			`ALTER TABLE port_bindings ADD COLUMN consecutive_failures INTEGER NOT NULL DEFAULT 0;`,
			`ALTER TABLE port_bindings ADD COLUMN auto_disabled INTEGER NOT NULL DEFAULT 0;`,
		},
	},
}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			applied_at INTEGER NOT NULL
		);
	`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	for _, m := range migrations {
		var exists int
		err := s.db.QueryRow(`SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, m.version).Scan(&exists)
		if err != nil {
			return fmt.Errorf("check migration %d: %w", m.version, err)
		}
		if exists > 0 {
			continue
		}

		if err := s.applyMigration(m); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigration(m migration) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin migration %d (%s): %w", m.version, m.name, err)
	}
	defer rollbackQuietly(tx)

	for i, stmt := range m.stmts {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("migration %d (%s) stmt %d: %w", m.version, m.name, i, err)
		}
	}

	if _, err := tx.Exec(
		`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
		m.version, m.name, nowUnix(),
	); err != nil {
		return fmt.Errorf("record migration %d (%s): %w", m.version, m.name, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %d (%s): %w", m.version, m.name, err)
	}
	return nil
}

func rollbackQuietly(tx *sql.Tx) {
	if tx != nil {
		_ = tx.Rollback()
	}
}
