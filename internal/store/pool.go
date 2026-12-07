package store

import (
	"database/sql"
	"fmt"
	"strings"

	"sub2proxy/internal/model"
)

const proxyPoolSelectSQL = `
SELECT
	p.id,
	p.name,
	p.kind,
	p.source_type,
	p.source_id,
	p.node_uid,
	p.manual_uids,
	p.protocol,
	p.listen,
	p.start_port,
	p.fixed_port,
	p.max_count,
	p.alive_only,
	p.max_latency_ms,
	p.dedup_exit_ip,
	p.auth_mode,
	p.auth_username,
	p.auth_password,
	p.sync_mode,
	p.enabled,
	p.regional_managed,
	COUNT(pb.id) AS binding_count,
	COALESCE(SUM(CASE
		WHEN pb.id IS NOT NULL AND pb.enabled = 1
		 AND (pb.verify_status = 'ok' OR (pb.verify_status = 'unknown' AND pb.target_type = 'node' AND n.status = 'alive'))
		THEN 1 ELSE 0 END), 0) AS alive_bindings,
	p.created_at,
	p.updated_at
FROM proxy_pools p
LEFT JOIN port_bindings pb ON pb.pool_id = p.id
LEFT JOIN nodes n ON pb.target_type = 'node' AND pb.target_ref = n.uid
`

const portBindingSelectSQL = `
SELECT
	pb.id,
	pb.pool_id,
	pp.name AS pool_name,
	pp.kind AS pool_kind,
	pb.port,
	pb.protocol,
	pb.slot_protocol,
	pb.listen,
	pb.target_type,
	pb.target_ref,
	CASE
		WHEN pb.target_type = 'group' THEN COALESCE(g.name, pb.target_ref)
		WHEN n.name_overridden = 1 AND n.custom_name != '' THEN n.custom_name
		ELSE COALESCE(sn.name, pb.target_ref)
	END AS target_name,
	CASE
		WHEN pb.target_type = 'group' THEN COALESCE(g.name, '')
		ELSE COALESCE(pg.name, '')
	END AS group_name,
	COALESCE(s.name, '') AS subscription_name,
	COALESCE(n.type, '') AS node_type,
	COALESCE(n.latency_ms, 0) AS node_latency_ms,
	COALESCE(n.status, '') AS node_status,
	COALESCE(n.exit_ip, '') AS exit_ip,
	COALESCE(n.exit_country, '') AS exit_country,
	COALESCE(n.exit_asn, '') AS exit_asn,
	pb.username,
	pb.password,
	pb.verify_status,
	pb.verify_latency_ms,
	pb.last_verified_at,
	pb.consecutive_failures,
	pb.auto_disabled,
	pb.enabled,
	pb.created_at,
	pb.updated_at
FROM port_bindings pb
JOIN proxy_pools pp ON pp.id = pb.pool_id
LEFT JOIN nodes n ON pb.target_type = 'node' AND pb.target_ref = n.uid
LEFT JOIN subscription_nodes sn ON sn.node_uid = n.uid AND sn.subscription_id = COALESCE(
	(SELECT member.subscription_id FROM subscription_nodes member
	 WHERE member.node_uid = n.uid AND pp.source_type = 'subscription' AND member.subscription_id = pp.source_id),
	(SELECT MIN(member.subscription_id) FROM subscription_nodes member WHERE member.node_uid = n.uid)
)
LEFT JOIN subscriptions s ON s.id = sn.subscription_id
LEFT JOIN node_groups g ON pb.target_type = 'group' AND CAST(g.id AS TEXT) = pb.target_ref
LEFT JOIN node_groups pg ON pp.source_type = 'group' AND pg.id = pp.source_id
`

func scanProxyPool(scanner interface{ Scan(dest ...any) error }) (model.ProxyPool, error) {
	var (
		p           model.ProxyPool
		manualJSON  string
		aliveOnly   int
		dedupExitIP int
		enabled     int
	)
	err := scanner.Scan(
		&p.ID,
		&p.Name,
		&p.Kind,
		&p.SourceType,
		&p.SourceID,
		&p.NodeUID,
		&manualJSON,
		&p.Protocol,
		&p.Listen,
		&p.StartPort,
		&p.FixedPort,
		&p.MaxCount,
		&aliveOnly,
		&p.MaxLatencyMS,
		&dedupExitIP,
		&p.AuthMode,
		&p.AuthUsername,
		&p.AuthPassword,
		&p.SyncMode,
		&enabled,
		&p.RegionalManaged,
		&p.BindingCount,
		&p.AliveBindings,
		&p.CreatedAt,
		&p.UpdatedAt,
	)
	if err != nil {
		return model.ProxyPool{}, err
	}
	p.ManualUIDs = unmarshalStringSlice(manualJSON)
	p.AliveOnly = intToBool(aliveOnly)
	p.DedupExitIP = intToBool(dedupExitIP)
	p.Enabled = intToBool(enabled)
	return p, nil
}

func scanPortBinding(scanner interface{ Scan(dest ...any) error }) (model.PortBinding, error) {
	var (
		b            model.PortBinding
		autoDisabled int
		enabled      int
	)
	err := scanner.Scan(
		&b.ID,
		&b.PoolID,
		&b.PoolName,
		&b.PoolKind,
		&b.Port,
		&b.Protocol,
		&b.SlotProtocol,
		&b.Listen,
		&b.TargetType,
		&b.TargetRef,
		&b.TargetName,
		&b.GroupName,
		&b.SubscriptionName,
		&b.NodeType,
		&b.NodeLatencyMS,
		&b.NodeStatus,
		&b.ExitIP,
		&b.ExitCountry,
		&b.ExitASN,
		&b.Username,
		&b.Password,
		&b.VerifyStatus,
		&b.VerifyLatencyMS,
		&b.LastVerifiedAt,
		&b.ConsecutiveFailures,
		&autoDisabled,
		&enabled,
		&b.CreatedAt,
		&b.UpdatedAt,
	)
	if err != nil {
		return model.PortBinding{}, err
	}
	b.AutoDisabled = intToBool(autoDisabled)
	b.Enabled = intToBool(enabled)
	return b, nil
}

// ListProxyPools returns all proxy pools enriched with BindingCount and AliveBindings.
func (s *Store) ListProxyPools() ([]model.ProxyPool, error) {
	rows, err := s.db.Query(proxyPoolSelectSQL + ` GROUP BY p.id ORDER BY p.id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list proxy pools: %w", err)
	}
	defer rows.Close()

	out := make([]model.ProxyPool, 0)
	for rows.Next() {
		p, err := scanProxyPool(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan proxy pool: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list proxy pools rows: %w", err)
	}
	return out, nil
}

// GetProxyPool fetches a single proxy pool by ID.
func (s *Store) GetProxyPool(id int64) (*model.ProxyPool, error) {
	row := s.db.QueryRow(proxyPoolSelectSQL+` WHERE p.id = ? GROUP BY p.id`, id)
	p, err := scanProxyPool(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get proxy pool %d: %w", id, err)
	}
	return &p, nil
}

// GetProxyPoolByName fetches a single proxy pool by its unique name.
func (s *Store) GetProxyPoolByName(name string) (*model.ProxyPool, error) {
	row := s.db.QueryRow(proxyPoolSelectSQL+` WHERE p.name = ? GROUP BY p.id`, strings.TrimSpace(name))
	p, err := scanProxyPool(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get proxy pool by name %q: %w", name, err)
	}
	return &p, nil
}

// CreateProxyPool inserts a new proxy pool definition.
func (s *Store) CreateProxyPool(req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "batch"
	}
	sourceType := strings.TrimSpace(req.SourceType)
	if sourceType == "" {
		sourceType = "all"
	}
	protocol := strings.TrimSpace(req.Protocol)
	if protocol == "" {
		protocol = "mixed"
	}
	listen := strings.TrimSpace(req.Listen)
	if listen == "" {
		listen = "127.0.0.1"
	}
	authMode := strings.TrimSpace(req.AuthMode)
	if authMode == "" {
		authMode = "none"
	}
	syncMode := strings.TrimSpace(req.SyncMode)
	if syncMode == "" {
		syncMode = "dynamic"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	now := nowUnix()
	res, err := s.db.Exec(`
		INSERT INTO proxy_pools (
			name, kind, source_type, source_id, node_uid, manual_uids,
			protocol, listen, start_port, fixed_port, max_count,
			alive_only, max_latency_ms, dedup_exit_ip,
			auth_mode, auth_username, auth_password, sync_mode,
			enabled, created_at, updated_at, regional_managed
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(req.Name),
		kind,
		sourceType,
		req.SourceID,
		strings.TrimSpace(req.NodeUID),
		marshalStringSlice(req.ManualUIDs),
		protocol,
		listen,
		req.StartPort,
		req.FixedPort,
		req.MaxCount,
		boolToInt(req.AliveOnly),
		req.MaxLatencyMS,
		boolToInt(req.DedupExitIP),
		authMode,
		req.AuthUsername,
		req.AuthPassword,
		syncMode,
		boolToInt(enabled),
		now,
		now,
		boolToInt(req.RegionalManaged),
	)
	if err != nil {
		return nil, fmt.Errorf("store: create proxy pool: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("store: create proxy pool last insert id: %w", err)
	}
	return s.GetProxyPool(id)
}

// UpdateProxyPool updates an existing proxy pool definition.
func (s *Store) UpdateProxyPool(id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	existing, err := s.GetProxyPool(id)
	if err != nil {
		return nil, err
	}

	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = existing.Kind
	}
	sourceType := strings.TrimSpace(req.SourceType)
	if sourceType == "" {
		sourceType = existing.SourceType
	}
	protocol := strings.TrimSpace(req.Protocol)
	if protocol == "" {
		protocol = existing.Protocol
	}
	listen := strings.TrimSpace(req.Listen)
	if listen == "" {
		listen = existing.Listen
	}
	authMode := strings.TrimSpace(req.AuthMode)
	if authMode == "" {
		authMode = existing.AuthMode
	}
	syncMode := strings.TrimSpace(req.SyncMode)
	if syncMode == "" {
		syncMode = existing.SyncMode
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	_, err = s.db.Exec(`
		UPDATE proxy_pools
		SET name = ?, kind = ?, source_type = ?, source_id = ?, node_uid = ?, manual_uids = ?,
		    protocol = ?, listen = ?, start_port = ?, fixed_port = ?, max_count = ?,
		    alive_only = ?, max_latency_ms = ?, dedup_exit_ip = ?,
		    auth_mode = ?, auth_username = ?, auth_password = ?, sync_mode = ?,
		    enabled = ?, updated_at = ?
		WHERE id = ?`,
		strings.TrimSpace(req.Name),
		kind,
		sourceType,
		req.SourceID,
		strings.TrimSpace(req.NodeUID),
		marshalStringSlice(req.ManualUIDs),
		protocol,
		listen,
		req.StartPort,
		req.FixedPort,
		req.MaxCount,
		boolToInt(req.AliveOnly),
		req.MaxLatencyMS,
		boolToInt(req.DedupExitIP),
		authMode,
		req.AuthUsername,
		req.AuthPassword,
		syncMode,
		boolToInt(enabled),
		nowUnix(),
		id,
	)
	if err != nil {
		return nil, fmt.Errorf("store: update proxy pool %d: %w", id, err)
	}
	return s.GetProxyPool(id)
}

// DeleteProxyPool deletes a proxy pool (cascading its port_bindings).
func (s *Store) DeleteProxyPool(id int64) error {
	res, err := s.db.Exec(`DELETE FROM proxy_pools WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete proxy pool %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete proxy pool rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ListPortBindings returns enriched port bindings for poolID, or all bindings when poolID <= 0.
func (s *Store) ListPortBindings(poolID int64) ([]model.PortBinding, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if poolID > 0 {
		rows, err = s.db.Query(portBindingSelectSQL+` WHERE pb.pool_id = ? ORDER BY pb.port ASC, pb.id ASC`, poolID)
	} else {
		rows, err = s.db.Query(portBindingSelectSQL + ` ORDER BY pb.port ASC, pb.id ASC`)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list port bindings: %w", err)
	}
	defer rows.Close()

	out := make([]model.PortBinding, 0)
	for rows.Next() {
		b, err := scanPortBinding(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan port binding: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list port bindings rows: %w", err)
	}
	return out, nil
}

// GetPortBinding fetches a single enriched port binding by ID.
func (s *Store) GetPortBinding(id int64) (*model.PortBinding, error) {
	return getPortBinding(s.db, id)
}

func getPortBinding(db interface{ QueryRow(string, ...any) *sql.Row }, id int64) (*model.PortBinding, error) {
	b, err := scanPortBinding(db.QueryRow(portBindingSelectSQL+` WHERE pb.id = ?`, id))
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get port binding %d: %w", id, err)
	}
	return &b, nil
}

// ReplacePoolBindings atomically replaces all port bindings belonging to poolID.
// Sticky ports and credentials passed in bindings are preserved seamlessly within one transaction.
func (s *Store) ReplacePoolBindings(poolID int64, bindings []model.PortBinding) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin replace pool bindings: %w", err)
	}
	defer rollbackQuietly(tx)

	var poolExists int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM proxy_pools WHERE id = ?`, poolID).Scan(&poolExists); err != nil {
		return fmt.Errorf("store: check proxy pool %d: %w", poolID, err)
	}
	if poolExists == 0 {
		return ErrNotFound
	}

	if _, err := tx.Exec(`DELETE FROM port_bindings WHERE pool_id = ?`, poolID); err != nil {
		return fmt.Errorf("store: clear pool %d bindings: %w", poolID, err)
	}

	if len(bindings) > 0 {
		stmt, err := tx.Prepare(`
			INSERT INTO port_bindings (
				id, pool_id, port, protocol, slot_protocol, listen, target_type, target_ref,
				username, password, verify_status, verify_latency_ms, last_verified_at,
				consecutive_failures, auto_disabled, enabled, created_at, updated_at
			) VALUES (NULLIF(?, 0), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("store: prepare insert port binding: %w", err)
		}
		defer stmt.Close()

		now := nowUnix()
		for _, b := range bindings {
			protocol := strings.TrimSpace(b.Protocol)
			if protocol == "" {
				protocol = "mixed"
			}
			slotProtocol := b.Slot().Protocol
			if slotProtocol == "" {
				slotProtocol = protocol
			}
			listen := strings.TrimSpace(b.Listen)
			if listen == "" {
				listen = "127.0.0.1"
			}
			targetType := strings.TrimSpace(b.TargetType)
			if targetType == "" {
				targetType = "node"
			}
			verifyStatus := strings.TrimSpace(b.VerifyStatus)
			if verifyStatus == "" {
				verifyStatus = "unknown"
			}
			createdAt := b.CreatedAt
			if createdAt <= 0 {
				createdAt = now
			}

			if _, err := stmt.Exec(
				b.ID,
				poolID,
				b.Port,
				protocol,
				slotProtocol,
				listen,
				targetType,
				strings.TrimSpace(b.TargetRef),
				b.Username,
				b.Password,
				verifyStatus,
				b.VerifyLatencyMS,
				b.LastVerifiedAt,
				b.ConsecutiveFailures,
				boolToInt(b.AutoDisabled),
				boolToInt(b.Enabled),
				createdAt,
				now,
			); err != nil {
				return fmt.Errorf("store: insert port binding (%s:%d): %w", listen, b.Port, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit replace pool bindings: %w", err)
	}
	return nil
}

// UpdatePortBinding persists explicit edits with the row, so rebuilding its pool honors them.
func (s *Store) UpdatePortBinding(id int64, req model.PortBindingUpdateRequest) (*model.PortBinding, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("store: begin edit port binding: %w", err)
	}
	defer rollbackQuietly(tx)
	existing, err := getPortBinding(tx, id)
	if err != nil {
		return nil, err
	}

	port := existing.Port
	if req.Port != nil && *req.Port != port {
		port = *req.Port
	} else {
		req.Port = nil
	}
	protocol := existing.Protocol
	if req.Protocol != nil && strings.TrimSpace(*req.Protocol) != "" && strings.TrimSpace(*req.Protocol) != protocol {
		value := strings.TrimSpace(*req.Protocol)
		protocol, req.Protocol = value, &value
	} else {
		req.Protocol = nil
	}
	listen := existing.Listen
	if req.Listen != nil && strings.TrimSpace(*req.Listen) != "" && strings.TrimSpace(*req.Listen) != listen {
		value := strings.TrimSpace(*req.Listen)
		listen, req.Listen = value, &value
	} else {
		req.Listen = nil
	}
	username := existing.Username
	if req.Username != nil && *req.Username != username {
		username = *req.Username
	} else {
		req.Username = nil
	}
	password := existing.Password
	if req.Password != nil && *req.Password != password {
		password = *req.Password
	} else {
		req.Password = nil
	}
	enabled := existing.Enabled
	if req.Enabled != nil && *req.Enabled != enabled {
		enabled = *req.Enabled
	} else {
		req.Enabled = nil
	}
	if req == (model.PortBindingUpdateRequest{}) {
		return existing, nil
	}

	if _, err := tx.Exec(`
		UPDATE port_bindings
		SET port = ?, protocol = ?, listen = ?, username = ?, password = ?, enabled = ?, updated_at = ?,
		    verify_status = 'unknown', verify_latency_ms = 0, last_verified_at = 0,
		    consecutive_failures = 0, auto_disabled = 0
		WHERE id = ?`,
		port, protocol, listen, username, password, boolToInt(enabled), nowUnix(), id,
	); err != nil {
		return nil, fmt.Errorf("store: update port binding %d: %w", id, err)
	}
	slot := existing.Slot()
	if _, err := tx.Exec(`
		INSERT INTO port_binding_overrides (pool_id, target_type, target_ref, slot_protocol,
			port, protocol, listen, username, password, enabled)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(pool_id, target_type, target_ref, slot_protocol) DO UPDATE SET
			port = COALESCE(excluded.port, port_binding_overrides.port),
			protocol = COALESCE(excluded.protocol, port_binding_overrides.protocol),
			listen = COALESCE(excluded.listen, port_binding_overrides.listen),
			username = COALESCE(excluded.username, port_binding_overrides.username),
			password = COALESCE(excluded.password, port_binding_overrides.password),
			enabled = COALESCE(excluded.enabled, port_binding_overrides.enabled),
			removed = 0`,
		existing.PoolID, slot.TargetType, slot.TargetRef, slot.Protocol,
		req.Port, req.Protocol, req.Listen, req.Username, req.Password, req.Enabled,
	); err != nil {
		return nil, fmt.Errorf("store: save port binding overrides %d: %w", id, err)
	}
	updated, err := getPortBinding(tx, id)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit port binding edit %d: %w", id, err)
	}
	return updated, nil
}

func (s *Store) ListPortBindingOverrides(poolID int64) (map[model.PortBindingSlot]model.PortBindingOverride, error) {
	rows, err := s.db.Query(`
		SELECT target_type, target_ref, slot_protocol, port, protocol, listen, username, password, enabled, removed
		FROM port_binding_overrides WHERE pool_id = ?`, poolID)
	if err != nil {
		return nil, fmt.Errorf("store: list port binding overrides: %w", err)
	}
	defer rows.Close()
	overrides := make(map[model.PortBindingSlot]model.PortBindingOverride)
	for rows.Next() {
		var slot model.PortBindingSlot
		var override model.PortBindingOverride
		if err := rows.Scan(&slot.TargetType, &slot.TargetRef, &slot.Protocol, &override.Port,
			&override.Protocol, &override.Listen, &override.Username, &override.Password,
			&override.Enabled, &override.Excluded); err != nil {
			return nil, fmt.Errorf("store: scan port binding override: %w", err)
		}
		overrides[slot] = override
	}
	return overrides, rows.Err()
}

func (s *Store) HasOtherPortOverride(b model.PortBinding, port int) (bool, error) {
	slot := b.Slot()
	var exists bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM port_binding_overrides
		WHERE port = ? AND removed = 0 AND NOT (pool_id = ? AND target_type = ? AND target_ref = ? AND slot_protocol = ?))`,
		port, b.PoolID, slot.TargetType, slot.TargetRef, slot.Protocol).Scan(&exists)
	return exists, err
}

// UpdatePortBindingVerify persists end-to-end local proxy verification results.
func (s *Store) UpdatePortBindingVerify(id int64, status string, latencyMS int, verifiedAt int64) error {
	res, err := s.db.Exec(`
		UPDATE port_bindings
		SET verify_status = ?, verify_latency_ms = ?, last_verified_at = ?, updated_at = ?
		WHERE id = ?`,
		status, latencyMS, verifiedAt, nowUnix(), id,
	)
	if err != nil {
		return fmt.Errorf("store: update port binding verify %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update port binding verify rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdatePortBindingHealth atomically updates verification metrics, consecutive failure counter,
// auto-disabled marker, and enabled state for the health guardian without touching user overrides.
func (s *Store) UpdatePortBindingHealth(
	id int64,
	status string,
	latencyMS int,
	verifiedAt int64,
	consecutiveFailures int,
	autoDisabled bool,
	enabled bool,
) error {
	res, err := s.db.Exec(`
		UPDATE port_bindings
		SET verify_status = ?, verify_latency_ms = ?, last_verified_at = ?,
		    consecutive_failures = ?, auto_disabled = ?, enabled = ?, updated_at = ?
		WHERE id = ?`,
		status, latencyMS, verifiedAt, consecutiveFailures, boolToInt(autoDisabled), boolToInt(enabled), nowUnix(), id,
	)
	if err != nil {
		return fmt.Errorf("store: update port binding health %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update port binding health rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePortBinding deletes a binding and excludes its slot from future rebuilds.
func (s *Store) DeletePortBinding(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin delete port binding: %w", err)
	}
	defer rollbackQuietly(tx)
	binding, err := getPortBinding(tx, id)
	if err != nil {
		return err
	}
	slot := binding.Slot()
	if _, err := tx.Exec(`
		INSERT INTO port_binding_overrides (pool_id, target_type, target_ref, slot_protocol, removed)
		VALUES (?, ?, ?, ?, 1)
		ON CONFLICT(pool_id, target_type, target_ref, slot_protocol) DO UPDATE SET
			removed = 1, port = NULL, protocol = NULL, listen = NULL, username = NULL, password = NULL, enabled = NULL`,
		binding.PoolID, slot.TargetType, slot.TargetRef, slot.Protocol); err != nil {
		return fmt.Errorf("store: exclude port binding %d: %w", id, err)
	}
	if _, err := tx.Exec(`DELETE FROM port_bindings WHERE id = ?`, id); err != nil {
		return fmt.Errorf("store: delete port binding %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit port binding deletion %d: %w", id, err)
	}
	return nil
}

// ListUsedPorts returns a set of ports currently allocated by port_bindings,
// optionally excluding bindings owned by excludePoolID (when > 0).
func (s *Store) ListUsedPorts(excludePoolID int64) (map[int]bool, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if excludePoolID > 0 {
		rows, err = s.db.Query(`
			SELECT port FROM port_bindings WHERE pool_id != ?
			UNION SELECT port FROM port_binding_overrides WHERE pool_id != ? AND port IS NOT NULL AND removed = 0`,
			excludePoolID, excludePoolID)
	} else {
		rows, err = s.db.Query(`
			SELECT port FROM port_bindings
			UNION SELECT port FROM port_binding_overrides WHERE port IS NOT NULL AND removed = 0`)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list used ports: %w", err)
	}
	defer rows.Close()

	used := make(map[int]bool)
	for rows.Next() {
		var port int
		if err := rows.Scan(&port); err != nil {
			return nil, fmt.Errorf("store: scan used port: %w", err)
		}
		used[port] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list used ports rows: %w", err)
	}
	return used, nil
}
