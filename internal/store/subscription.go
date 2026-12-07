package store

import (
	"database/sql"
	"fmt"
	"strings"

	"sub2proxy/internal/model"
)

const subscriptionSelectSQL = `
SELECT
	s.id,
	s.name,
	s.url,
	s.source_type,
	s.user_agent,
	s.use_proxy,
	s.cron_expr,
	s.sync_mode,
	s.include_regex,
	s.exclude_regex,
	s.enabled,
	COUNT(n.uid) AS node_count,
	COALESCE(SUM(CASE WHEN n.status = 'alive' THEN 1 ELSE 0 END), 0) AS alive_count,
	s.traffic_used_bytes,
	s.traffic_total_bytes,
	s.expire_at,
	s.last_sync_at,
	s.last_sync_status,
	s.last_sync_error,
	s.created_at,
	s.updated_at
FROM subscriptions s
LEFT JOIN subscription_nodes sn ON sn.subscription_id = s.id
LEFT JOIN nodes n ON n.uid = sn.node_uid
`

func scanSubscription(scanner interface{ Scan(dest ...any) error }) (model.Subscription, error) {
	var (
		sub      model.Subscription
		useProxy int
		enabled  int
	)
	err := scanner.Scan(
		&sub.ID,
		&sub.Name,
		&sub.URL,
		&sub.SourceType,
		&sub.UserAgent,
		&useProxy,
		&sub.CronExpr,
		&sub.SyncMode,
		&sub.IncludeRegex,
		&sub.ExcludeRegex,
		&enabled,
		&sub.NodeCount,
		&sub.AliveCount,
		&sub.TrafficUsedBytes,
		&sub.TrafficTotalBytes,
		&sub.ExpireAt,
		&sub.LastSyncAt,
		&sub.LastSyncStatus,
		&sub.LastSyncError,
		&sub.CreatedAt,
		&sub.UpdatedAt,
	)
	if err != nil {
		return model.Subscription{}, err
	}
	sub.UseProxy = intToBool(useProxy)
	sub.Enabled = intToBool(enabled)
	return sub, nil
}

// ListSubscriptions returns all subscriptions enriched with live node_count and alive_count.
func (s *Store) ListSubscriptions() ([]model.Subscription, error) {
	rows, err := s.db.Query(subscriptionSelectSQL + ` GROUP BY s.id ORDER BY s.id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list subscriptions: %w", err)
	}
	defer rows.Close()

	out := make([]model.Subscription, 0)
	for rows.Next() {
		sub, err := scanSubscription(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan subscription: %w", err)
		}
		out = append(out, sub)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list subscriptions rows: %w", err)
	}
	return out, nil
}

// GetSubscription fetches a single subscription by ID.
func (s *Store) GetSubscription(id int64) (*model.Subscription, error) {
	row := s.db.QueryRow(subscriptionSelectSQL+` WHERE s.id = ? GROUP BY s.id`, id)
	sub, err := scanSubscription(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get subscription %d: %w", id, err)
	}
	return &sub, nil
}

// CreateSubscription inserts a new subscription record.
func (s *Store) CreateSubscription(req model.SubscriptionRequest) (*model.Subscription, error) {
	sourceType := strings.TrimSpace(req.SourceType)
	if sourceType == "" {
		sourceType = "http"
	}
	syncMode := strings.TrimSpace(req.SyncMode)
	if syncMode == "" {
		syncMode = "off"
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	now := nowUnix()
	res, err := s.db.Exec(`
		INSERT INTO subscriptions (
			name, url, source_type, user_agent, use_proxy,
			cron_expr, sync_mode, include_regex, exclude_regex,
			enabled, last_sync_status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'idle', ?, ?)`,
		strings.TrimSpace(req.Name),
		strings.TrimSpace(req.URL),
		sourceType,
		req.UserAgent,
		boolToInt(req.UseProxy),
		strings.TrimSpace(req.CronExpr),
		syncMode,
		req.IncludeRegex,
		req.ExcludeRegex,
		boolToInt(enabled),
		now,
		now,
	)
	if err != nil {
		return nil, fmt.Errorf("store: create subscription: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("store: create subscription last insert id: %w", err)
	}
	return s.GetSubscription(id)
}

// UpdateSubscription updates an existing subscription's editable fields.
func (s *Store) UpdateSubscription(id int64, req model.SubscriptionRequest) (*model.Subscription, error) {
	existing, err := s.GetSubscription(id)
	if err != nil {
		return nil, err
	}

	sourceType := strings.TrimSpace(req.SourceType)
	if sourceType == "" {
		sourceType = existing.SourceType
	}
	syncMode := strings.TrimSpace(req.SyncMode)
	if syncMode == "" {
		syncMode = existing.SyncMode
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	now := nowUnix()
	_, err = s.db.Exec(`
		UPDATE subscriptions
		SET name = ?, url = ?, source_type = ?, user_agent = ?, use_proxy = ?,
		    cron_expr = ?, sync_mode = ?, include_regex = ?, exclude_regex = ?,
		    enabled = ?, updated_at = ?
		WHERE id = ?`,
		strings.TrimSpace(req.Name),
		strings.TrimSpace(req.URL),
		sourceType,
		req.UserAgent,
		boolToInt(req.UseProxy),
		strings.TrimSpace(req.CronExpr),
		syncMode,
		req.IncludeRegex,
		req.ExcludeRegex,
		boolToInt(enabled),
		now,
		id,
	)
	if err != nil {
		return nil, fmt.Errorf("store: update subscription %d: %w", id, err)
	}
	return s.GetSubscription(id)
}

// DeleteSubscription removes its memberships and history, keeping nodes shared by other subscriptions.
func (s *Store) DeleteSubscription(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin delete subscription: %w", err)
	}
	defer rollbackQuietly(tx)

	if _, err := tx.Exec(`DELETE FROM proxy_pools WHERE regional_managed = 1 AND source_type = 'group' AND source_id IN (
		SELECT id FROM node_groups WHERE regional_subscription_id = ? AND regional_template <> '')`, id); err != nil {
		return fmt.Errorf("store: delete subscription regional pools: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM node_groups WHERE regional_subscription_id = ? AND regional_template <> ''`, id); err != nil {
		return fmt.Errorf("store: delete subscription regional groups: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM subscriptions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete subscription %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete subscription rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM nodes WHERE NOT EXISTS (
		SELECT 1 FROM subscription_nodes WHERE node_uid = nodes.uid)`); err != nil {
		return fmt.Errorf("store: delete unshared subscription nodes: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete subscription: %w", err)
	}
	return nil
}

// UpdateSubscriptionSyncState updates sync status, error, timestamp, and optional traffic/expire quotas.
func (s *Store) UpdateSubscriptionSyncState(id int64, status, errMsg string, syncAt int64, usedBytes, totalBytes, expireAt *int64) error {
	setClauses := []string{
		"last_sync_status = ?",
		"last_sync_error = ?",
		"node_count = (SELECT COUNT(*) FROM subscription_nodes WHERE subscription_id = ?)",
		"updated_at = ?",
	}
	args := []any{status, errMsg, id, nowUnix()}

	if syncAt > 0 {
		setClauses = append(setClauses, "last_sync_at = ?")
		args = append(args, syncAt)
	}
	if usedBytes != nil {
		setClauses = append(setClauses, "traffic_used_bytes = ?")
		args = append(args, *usedBytes)
	}
	if totalBytes != nil {
		setClauses = append(setClauses, "traffic_total_bytes = ?")
		args = append(args, *totalBytes)
	}
	if expireAt != nil {
		setClauses = append(setClauses, "expire_at = ?")
		args = append(args, *expireAt)
	}
	args = append(args, id)

	query := fmt.Sprintf("UPDATE subscriptions SET %s WHERE id = ?", strings.Join(setClauses, ", "))
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return fmt.Errorf("store: update subscription sync state %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update subscription sync state rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// GetOrCreateManualSubscription returns an existing manual subscription with the given name,
// or creates a new one if none exists.
func (s *Store) GetOrCreateManualSubscription(name string) (*model.Subscription, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		trimmed = "Manual"
	}

	var id int64
	err := s.db.QueryRow(
		`SELECT id FROM subscriptions WHERE source_type = 'manual' AND name = ? ORDER BY id ASC LIMIT 1`,
		trimmed,
	).Scan(&id)
	if err == nil {
		return s.GetSubscription(id)
	}
	if err != sql.ErrNoRows {
		return nil, fmt.Errorf("store: lookup manual subscription %q: %w", trimmed, err)
	}

	enabled := true
	return s.CreateSubscription(model.SubscriptionRequest{
		Name:       trimmed,
		URL:        "manual://local",
		SourceType: "manual",
		SyncMode:   "off",
		Enabled:    &enabled,
	})
}

// AddSyncHistory appends a sync history record and retains only the latest 50 records per subscription.
func (s *Store) AddSyncHistory(h model.SyncHistory) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin add sync history: %w", err)
	}
	defer rollbackQuietly(tx)

	if h.StartedAt == 0 {
		h.StartedAt = nowUnix()
	}
	if h.Status == "" {
		h.Status = "ok"
	}

	_, err = tx.Exec(`
		INSERT INTO sync_history (
			subscription_id, started_at, finished_at, status,
			parsed_count, filtered_count, added_count, removed_count, error_message
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		h.SubscriptionID,
		h.StartedAt,
		h.FinishedAt,
		h.Status,
		h.ParsedCount,
		h.FilteredCount,
		h.AddedCount,
		h.RemovedCount,
		h.ErrorMessage,
	)
	if err != nil {
		return fmt.Errorf("store: insert sync history: %w", err)
	}

	_, err = tx.Exec(`
		DELETE FROM sync_history
		WHERE subscription_id = ?
		  AND id NOT IN (
			SELECT id FROM sync_history
			WHERE subscription_id = ?
			ORDER BY started_at DESC, id DESC
			LIMIT 50
		  )`,
		h.SubscriptionID, h.SubscriptionID,
	)
	if err != nil {
		return fmt.Errorf("store: prune sync history: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit sync history: %w", err)
	}
	return nil
}

// ListSyncHistory returns recent sync history entries for subID (or all subscriptions when subID <= 0).
func (s *Store) ListSyncHistory(subID int64, limit int) ([]model.SyncHistory, error) {
	if limit <= 0 {
		limit = 50
	}

	var (
		rows *sql.Rows
		err  error
	)
	if subID > 0 {
		rows, err = s.db.Query(`
			SELECT id, subscription_id, started_at, finished_at, status,
			       parsed_count, filtered_count, added_count, removed_count, error_message
			FROM sync_history
			WHERE subscription_id = ?
			ORDER BY started_at DESC, id DESC
			LIMIT ?`, subID, limit)
	} else {
		rows, err = s.db.Query(`
			SELECT id, subscription_id, started_at, finished_at, status,
			       parsed_count, filtered_count, added_count, removed_count, error_message
			FROM sync_history
			ORDER BY started_at DESC, id DESC
			LIMIT ?`, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list sync history: %w", err)
	}
	defer rows.Close()

	out := make([]model.SyncHistory, 0)
	for rows.Next() {
		var h model.SyncHistory
		if err := rows.Scan(
			&h.ID,
			&h.SubscriptionID,
			&h.StartedAt,
			&h.FinishedAt,
			&h.Status,
			&h.ParsedCount,
			&h.FilteredCount,
			&h.AddedCount,
			&h.RemovedCount,
			&h.ErrorMessage,
		); err != nil {
			return nil, fmt.Errorf("store: scan sync history: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list sync history rows: %w", err)
	}
	return out, nil
}
