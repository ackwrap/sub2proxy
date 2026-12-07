package store

import (
	"database/sql"
	"fmt"
	"strings"

	"sub2proxy/internal/model"
)

const nodeGroupSelectSQL = `
SELECT
	g.id,
	g.name,
	g.type,
	g.filter_subscriptions,
	g.filter_protocols,
	g.filter_include,
	g.filter_exclude,
	g.pinned_node_uids,
	g.excluded_node_uids,
	g.test_url,
	g.test_interval_sec,
	g.tolerance_ms,
	g.priority,
	g.enabled,
	g.is_template,
	(SELECT COUNT(*) FROM proxy_pools pp WHERE pp.source_type = 'group' AND pp.source_id = g.id) AS bound_pool_count,
	g.selected_node_uid,
	g.created_at,
	g.updated_at,
	COALESCE(g.regional_subscription_id, 0),
	g.regional_template
FROM node_groups g
`

func scanNodeGroup(scanner interface{ Scan(dest ...any) error }) (model.NodeGroup, error) {
	var (
		g            model.NodeGroup
		pinnedJSON   string
		excludedJSON string
		enabled      int
		isTemplate   int
	)
	err := scanner.Scan(
		&g.ID,
		&g.Name,
		&g.Type,
		&g.FilterSubscriptions,
		&g.FilterProtocols,
		&g.FilterInclude,
		&g.FilterExclude,
		&pinnedJSON,
		&excludedJSON,
		&g.TestURL,
		&g.TestIntervalSec,
		&g.ToleranceMS,
		&g.Priority,
		&enabled,
		&isTemplate,
		&g.BoundPoolCount,
		&g.SelectedNodeUID,
		&g.CreatedAt,
		&g.UpdatedAt,
		&g.RegionalSubscriptionID,
		&g.RegionalTemplate,
	)
	if err != nil {
		return model.NodeGroup{}, err
	}
	g.PinnedNodeUIDs = unmarshalStringSlice(pinnedJSON)
	g.ExcludedNodeUIDs = unmarshalStringSlice(excludedJSON)
	g.Enabled = intToBool(enabled)
	g.IsTemplate = intToBool(isTemplate)
	return g, nil
}

// ListNodeGroups returns all node groups ordered by priority then ID.
func (s *Store) ListNodeGroups() ([]model.NodeGroup, error) {
	rows, err := s.db.Query(nodeGroupSelectSQL + ` ORDER BY g.priority ASC, g.id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list node groups: %w", err)
	}
	defer rows.Close()

	out := make([]model.NodeGroup, 0)
	for rows.Next() {
		g, err := scanNodeGroup(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan node group: %w", err)
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list node groups rows: %w", err)
	}
	return out, nil
}

// GetNodeGroup fetches a node group by ID.
func (s *Store) GetNodeGroup(id int64) (*model.NodeGroup, error) {
	row := s.db.QueryRow(nodeGroupSelectSQL+` WHERE g.id = ?`, id)
	g, err := scanNodeGroup(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get node group %d: %w", id, err)
	}
	return &g, nil
}

// GetNodeGroupByName fetches a node group by its unique name.
func (s *Store) GetNodeGroupByName(name string) (*model.NodeGroup, error) {
	row := s.db.QueryRow(nodeGroupSelectSQL+` WHERE g.name = ?`, strings.TrimSpace(name))
	g, err := scanNodeGroup(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get node group by name %q: %w", name, err)
	}
	return &g, nil
}

// CreateNodeGroup inserts a new node group definition.
func (s *Store) CreateNodeGroup(req model.NodeGroupRequest, isTemplate bool) (*model.NodeGroup, error) {
	groupType := strings.TrimSpace(req.Type)
	if groupType == "" {
		groupType = "urltest"
	}
	testInterval := req.TestIntervalSec
	if testInterval <= 0 {
		testInterval = 300
	}
	tolerance := req.ToleranceMS
	if tolerance < 0 {
		tolerance = 0
	}
	if tolerance == 0 && groupType == "urltest" {
		tolerance = 50
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	now := nowUnix()
	res, err := s.db.Exec(`
		INSERT INTO node_groups (
			name, type, filter_subscriptions, filter_protocols,
			filter_include, filter_exclude, pinned_node_uids, excluded_node_uids,
			test_url, test_interval_sec, tolerance_ms, priority,
			enabled, is_template, created_at, updated_at, regional_subscription_id, regional_template
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, 0), ?)`,
		strings.TrimSpace(req.Name),
		groupType,
		strings.TrimSpace(req.FilterSubscriptions),
		strings.TrimSpace(req.FilterProtocols),
		req.FilterInclude,
		req.FilterExclude,
		marshalStringSlice(req.PinnedNodeUIDs),
		marshalStringSlice(req.ExcludedNodeUIDs),
		strings.TrimSpace(req.TestURL),
		testInterval,
		tolerance,
		req.Priority,
		boolToInt(enabled),
		boolToInt(isTemplate),
		now,
		now,
		req.RegionalSubscriptionID,
		req.RegionalTemplate,
	)
	if err != nil {
		return nil, fmt.Errorf("store: create node group: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("store: create node group last insert id: %w", err)
	}
	return s.GetNodeGroup(id)
}

// UpdateNodeGroup updates an existing node group definition.
func (s *Store) UpdateNodeGroup(id int64, req model.NodeGroupRequest) (*model.NodeGroup, error) {
	existing, err := s.GetNodeGroup(id)
	if err != nil {
		return nil, err
	}

	groupType := strings.TrimSpace(req.Type)
	if groupType == "" {
		groupType = existing.Type
	}
	testInterval := req.TestIntervalSec
	if testInterval <= 0 {
		testInterval = existing.TestIntervalSec
	}
	tolerance := req.ToleranceMS
	if tolerance < 0 {
		tolerance = 0
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	_, err = s.db.Exec(`
		UPDATE node_groups
		SET name = ?, type = ?, filter_subscriptions = ?, filter_protocols = ?,
		    filter_include = ?, filter_exclude = ?, pinned_node_uids = ?, excluded_node_uids = ?,
		    test_url = ?, test_interval_sec = ?, tolerance_ms = ?, priority = ?,
		    enabled = ?, updated_at = ?
		WHERE id = ?`,
		strings.TrimSpace(req.Name),
		groupType,
		strings.TrimSpace(req.FilterSubscriptions),
		strings.TrimSpace(req.FilterProtocols),
		req.FilterInclude,
		req.FilterExclude,
		marshalStringSlice(req.PinnedNodeUIDs),
		marshalStringSlice(req.ExcludedNodeUIDs),
		strings.TrimSpace(req.TestURL),
		testInterval,
		tolerance,
		req.Priority,
		boolToInt(enabled),
		nowUnix(),
		id,
	)
	if err != nil {
		return nil, fmt.Errorf("store: update node group %d: %w", id, err)
	}
	return s.GetNodeGroup(id)
}

// DeleteNodeGroup removes a node group by ID.
func (s *Store) DeleteNodeGroup(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin delete node group: %w", err)
	}
	defer rollbackQuietly(tx)
	if _, err := tx.Exec(`DELETE FROM proxy_pools WHERE source_type = 'group' AND source_id = ?
		AND regional_managed = 1`, id); err != nil {
		return fmt.Errorf("store: delete managed regional pools: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM node_groups WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete node group %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete node group rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// SetGroupSelectedNode persists the active selected node UID for a selector group.
func (s *Store) SetGroupSelectedNode(groupID int64, uid string) error {
	res, err := s.db.Exec(
		`UPDATE node_groups SET selected_node_uid = ?, updated_at = ? WHERE id = ?`,
		strings.TrimSpace(uid), nowUnix(), groupID,
	)
	if err != nil {
		return fmt.Errorf("store: set group %d selected node: %w", groupID, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set group selected node rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}
