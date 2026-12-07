package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"sub2proxy/internal/model"
)

const nodeSelectSQL = `
SELECT
	n.uid,
	sn.subscription_id,
	s.name,
	sn.name,
	n.custom_name,
	n.name_overridden,
	n.type,
	n.server,
	n.server_port,
	n.raw,
	n.raw_json,
	n.unsupported_reason,
	n.enabled,
	n.favorite,
	n.status,
	n.latency_ms,
	n.last_tested_at,
	n.exit_ip,
	n.exit_country,
	n.exit_asn,
	n.exit_probed_at,
	n.created_at,
	n.updated_at,
	(SELECT json_group_array(json_object('id', src.id, 'name', src.name, 'node_name', member.name)
	                         ORDER BY member.subscription_id)
	 FROM subscription_nodes member
	 JOIN subscriptions src ON src.id = member.subscription_id
	 WHERE member.node_uid = n.uid)
FROM nodes n
JOIN subscription_nodes sn ON sn.node_uid = n.uid
JOIN subscriptions s ON s.id = sn.subscription_id
`

const firstNodeSubscriptionSQL = `sn.subscription_id = (
	SELECT MIN(member.subscription_id) FROM subscription_nodes member WHERE member.node_uid = n.uid)`

const nodeUpsertSQL = `
INSERT INTO nodes (
	uid, type, server, server_port,
	raw, raw_json, unsupported_reason, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(uid) DO UPDATE SET
	type               = excluded.type,
	server             = excluded.server,
	server_port        = excluded.server_port,
	raw                = excluded.raw,
	raw_json           = excluded.raw_json,
	unsupported_reason = excluded.unsupported_reason,
	updated_at         = excluded.updated_at
`

func scanNode(scanner interface{ Scan(dest ...any) error }) (model.Node, error) {
	var (
		n              model.Node
		nameOverridden int
		enabled        int
		favorite       int
		subscriptions  []byte
	)
	err := scanner.Scan(
		&n.UID,
		&n.SubscriptionID,
		&n.SubscriptionName,
		&n.Name,
		&n.CustomName,
		&nameOverridden,
		&n.Type,
		&n.Server,
		&n.ServerPort,
		&n.Raw,
		&n.RawJSON,
		&n.UnsupportedReason,
		&enabled,
		&favorite,
		&n.Status,
		&n.LatencyMS,
		&n.LastTestedAt,
		&n.ExitIP,
		&n.ExitCountry,
		&n.ExitASN,
		&n.ExitProbedAt,
		&n.CreatedAt,
		&n.UpdatedAt,
		&subscriptions,
	)
	if err != nil {
		return model.Node{}, err
	}
	n.NameOverridden = intToBool(nameOverridden)
	n.Enabled = intToBool(enabled)
	n.Favorite = intToBool(favorite)
	if err := json.Unmarshal(subscriptions, &n.Subscriptions); err != nil {
		return model.Node{}, fmt.Errorf("decode node subscriptions: %w", err)
	}
	return n, nil
}

func scopedCollisionUID(subID int64, baseUID string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("sub:%d:%s", subID, baseUID)))
	return hex.EncodeToString(sum[:])[:16]
}

func dedupeParsedNodes(parsed []model.ParsedNode) []model.ParsedNode {
	seen := make(map[string]struct{}, len(parsed))
	deduped := make([]model.ParsedNode, 0, len(parsed))
	for _, p := range parsed {
		uid := strings.TrimSpace(p.UID)
		if uid == "" {
			continue
		}
		if _, dup := seen[uid]; dup {
			continue
		}
		seen[uid] = struct{}{}
		p.UID = uid
		deduped = append(deduped, p)
	}
	return deduped
}

// ReplaceSubscriptionNodes replaces the node set for subID with parsed nodes while
// preserving user customizations and probe/exit-IP metadata for any existing UID.
// Duplicate UIDs within parsed are deduplicated by keeping the first occurrence.
func (s *Store) ReplaceSubscriptionNodes(subID int64, parsed []model.ParsedNode) (added, removed int, err error) {
	return s.saveSubscriptionNodes(subID, parsed, true)
}

// UpsertManualNodes appends or updates parsed nodes under subID without deleting other nodes.
func (s *Store) UpsertManualNodes(subID int64, parsed []model.ParsedNode) (int, error) {
	imported, _, err := s.saveSubscriptionNodes(subID, parsed, false)
	return imported, err
}

func (s *Store) saveSubscriptionNodes(subID int64, parsed []model.ParsedNode, replace bool) (added, removed int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("store: begin replace subscription nodes: %w", err)
	}
	defer rollbackQuietly(tx)

	var subExists int
	if err := tx.QueryRow(`SELECT COUNT(1) FROM subscriptions WHERE id = ?`, subID).Scan(&subExists); err != nil {
		return 0, 0, fmt.Errorf("store: check subscription %d: %w", subID, err)
	}
	if subExists == 0 {
		return 0, 0, ErrNotFound
	}

	existingUIDs := make(map[string]struct{})
	if replace {
		rows, err := tx.Query(`SELECT node_uid FROM subscription_nodes WHERE subscription_id = ?`, subID)
		if err != nil {
			return 0, 0, fmt.Errorf("store: query existing nodes for sub %d: %w", subID, err)
		}
		for rows.Next() {
			var uid string
			if err := rows.Scan(&uid); err != nil {
				_ = rows.Close()
				return 0, 0, fmt.Errorf("store: scan existing node uid: %w", err)
			}
			existingUIDs[uid] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, 0, fmt.Errorf("store: iterate existing node uids: %w", err)
		}
		_ = rows.Close()
	}

	deduped := dedupeParsedNodes(parsed)
	now := nowUnix()

	stmt, err := tx.Prepare(nodeUpsertSQL)
	if err != nil {
		return 0, 0, fmt.Errorf("store: prepare node upsert: %w", err)
	}
	defer stmt.Close()
	memberStmt, err := tx.Prepare(`
		INSERT INTO subscription_nodes (subscription_id, node_uid, name) VALUES (?, ?, ?)
		ON CONFLICT(subscription_id, node_uid) DO UPDATE SET name = excluded.name`)
	if err != nil {
		return 0, 0, fmt.Errorf("store: prepare subscription membership upsert: %w", err)
	}
	defer memberStmt.Close()

	for _, p := range deduped {
		targetUID := p.UID
		skipNodeWrite := false

		var (
			existingRawJSON string
			ownedByOther    int
		)
		rowErr := tx.QueryRow(`
			SELECT n.raw_json,
			       EXISTS(SELECT 1 FROM subscription_nodes sn WHERE sn.node_uid = n.uid AND sn.subscription_id != ?)
			FROM nodes n
			WHERE n.uid = ?`, subID, targetUID,
		).Scan(&existingRawJSON, &ownedByOther)
		if rowErr != nil && rowErr != sql.ErrNoRows {
			return 0, 0, fmt.Errorf("store: check node ownership %q: %w", targetUID, rowErr)
		}
		if rowErr == nil && ownedByOther == 1 {
			if existingRawJSON == p.RawJSON {
				// Exact same configuration shared across subscriptions: preserve existing node row.
				skipNodeWrite = true
			} else {
				// Divergent configuration colliding with another subscription's UID:
				// isolate under a subscription-scoped UID so the other subscription is never overwritten.
				targetUID = scopedCollisionUID(subID, p.UID)
			}
		}

		if _, existed := existingUIDs[targetUID]; !existed {
			added++
		}
		delete(existingUIDs, targetUID)
		if !skipNodeWrite {
			if _, err := stmt.Exec(
				targetUID,
				p.Type,
				p.Server,
				p.ServerPort,
				p.Raw,
				p.RawJSON,
				p.UnsupportedReason,
				now,
				now,
			); err != nil {
				return 0, 0, fmt.Errorf("store: upsert node %q: %w", targetUID, err)
			}
		}
		if _, err := memberStmt.Exec(subID, targetUID, p.Name); err != nil {
			return 0, 0, fmt.Errorf("store: upsert membership for node %q: %w", targetUID, err)
		}
	}

	for uid := range existingUIDs {
		if _, err := tx.Exec(`DELETE FROM subscription_nodes WHERE subscription_id = ? AND node_uid = ?`, subID, uid); err != nil {
			return 0, 0, fmt.Errorf("store: remove node %q from subscription: %w", uid, err)
		}
		if _, err := tx.Exec(`DELETE FROM nodes WHERE uid = ? AND NOT EXISTS (
			SELECT 1 FROM subscription_nodes WHERE node_uid = nodes.uid)`, uid); err != nil {
			return 0, 0, fmt.Errorf("store: delete unshared node %q: %w", uid, err)
		}
		removed++
	}

	if _, err := tx.Exec(
		`UPDATE subscriptions SET node_count = (SELECT COUNT(*) FROM subscription_nodes WHERE subscription_id = ?), updated_at = ? WHERE id = ?`,
		subID, now, subID,
	); err != nil {
		return 0, 0, fmt.Errorf("store: update subscription node_count: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("store: commit replace subscription nodes: %w", err)
	}
	return added, removed, nil
}

// ListNodes returns nodes matching filter, enriched with SubscriptionName and BoundPorts.
func (s *Store) ListNodes(filter model.NodeFilter) ([]model.Node, error) {
	var (
		where []string
		args  []any
	)

	if filter.SubscriptionID > 0 {
		where = append(where, "sn.subscription_id = ?")
		args = append(args, filter.SubscriptionID)
	} else {
		where = append(where, firstNodeSubscriptionSQL)
	}
	if proto := strings.TrimSpace(filter.Protocol); proto != "" {
		parts := strings.Split(proto, ",")
		if len(parts) == 1 {
			where = append(where, "LOWER(n.type) = LOWER(?)")
			args = append(args, strings.TrimSpace(parts[0]))
		} else {
			placeholders := make([]string, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				placeholders = append(placeholders, "LOWER(?)")
				args = append(args, p)
			}
			if len(placeholders) > 0 {
				where = append(where, fmt.Sprintf("LOWER(n.type) IN (%s)", strings.Join(placeholders, ", ")))
			}
		}
	}
	if status := strings.TrimSpace(filter.Status); status != "" {
		where = append(where, "n.status = ?")
		args = append(args, status)
	}
	if filter.EnabledOnly {
		where = append(where, "n.enabled = 1")
	}
	if filter.FavoriteOnly {
		where = append(where, "n.favorite = 1")
	}
	if kw := strings.TrimSpace(filter.Keyword); kw != "" {
		like := "%" + strings.ToLower(kw) + "%"
		where = append(where, `(
			LOWER(sn.name) LIKE ? OR
			LOWER(n.custom_name) LIKE ? OR
			LOWER(n.server) LIKE ? OR
			LOWER(n.type) LIKE ? OR
			LOWER(n.exit_country) LIKE ? OR
			LOWER(n.exit_ip) LIKE ? OR
			LOWER(n.uid) LIKE ?
		)`)
		args = append(args, like, like, like, like, like, like, like)
	}

	query := nodeSelectSQL
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}

	switch strings.ToLower(strings.TrimSpace(filter.SortBy)) {
	case "latency":
		query += ` ORDER BY
			CASE
				WHEN n.latency_ms > 0 AND n.status = 'alive' THEN 0
				WHEN n.latency_ms > 0 THEN 1
				ELSE 2
			END ASC,
			n.latency_ms ASC,
			n.favorite DESC,
			LOWER(sn.name) ASC,
			n.uid ASC`
	case "name":
		query += ` ORDER BY
			LOWER(CASE WHEN n.name_overridden = 1 AND n.custom_name != '' THEN n.custom_name ELSE sn.name END) ASC,
			n.uid ASC`
	case "type":
		query += ` ORDER BY LOWER(n.type) ASC, LOWER(sn.name) ASC, n.uid ASC`
	default:
		query += ` ORDER BY n.favorite DESC, sn.subscription_id ASC, n.created_at ASC, sn.name ASC, n.uid ASC`
	}

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list nodes: %w", err)
	}
	defer rows.Close()

	nodes := make([]model.Node, 0)
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan node: %w", err)
		}
		nodes = append(nodes, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list nodes rows: %w", err)
	}

	if len(nodes) == 0 {
		return nodes, nil
	}

	boundPortsMap, err := s.loadNodeBoundPorts()
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		if ports, ok := boundPortsMap[nodes[i].UID]; ok {
			nodes[i].BoundPorts = ports
		}
	}
	return nodes, nil
}

func (s *Store) loadNodeBoundPorts() (map[string][]int, error) {
	rows, err := s.db.Query(`
		SELECT target_ref, port
		FROM port_bindings
		WHERE target_type = 'node'
		ORDER BY port ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: load node bound ports: %w", err)
	}
	defer rows.Close()

	result := make(map[string][]int)
	for rows.Next() {
		var (
			uid  string
			port int
		)
		if err := rows.Scan(&uid, &port); err != nil {
			return nil, fmt.Errorf("store: scan node bound port: %w", err)
		}
		result[uid] = append(result[uid], port)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: load node bound ports rows: %w", err)
	}
	return result, nil
}

// ListNodesBySubscription returns all nodes belonging to subID.
func (s *Store) ListNodesBySubscription(subID int64) ([]model.Node, error) {
	return s.ListNodes(model.NodeFilter{SubscriptionID: subID})
}

// GetNode fetches a single node by UID, including SubscriptionName and BoundPorts.
func (s *Store) GetNode(uid string) (*model.Node, error) {
	row := s.db.QueryRow(nodeSelectSQL+` WHERE n.uid = ? AND `+firstNodeSubscriptionSQL, uid)
	n, err := scanNode(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get node %q: %w", uid, err)
	}

	portRows, err := s.db.Query(`
		SELECT port FROM port_bindings
		WHERE target_type = 'node' AND target_ref = ?
		ORDER BY port ASC, id ASC`, uid)
	if err != nil {
		return nil, fmt.Errorf("store: get node bound ports %q: %w", uid, err)
	}
	defer portRows.Close()

	for portRows.Next() {
		var port int
		if err := portRows.Scan(&port); err != nil {
			return nil, fmt.Errorf("store: scan node bound port: %w", err)
		}
		n.BoundPorts = append(n.BoundPorts, port)
	}
	if err := portRows.Err(); err != nil {
		return nil, fmt.Errorf("store: get node bound ports rows: %w", err)
	}
	return &n, nil
}

// UpdateNode updates user-editable node fields (CustomName, Enabled, Favorite).
func (s *Store) UpdateNode(uid string, req model.NodeUpdateRequest) (*model.Node, error) {
	existing, err := s.GetNode(uid)
	if err != nil {
		return nil, err
	}

	customName := existing.CustomName
	nameOverridden := existing.NameOverridden
	if req.CustomName != nil {
		trimmed := strings.TrimSpace(*req.CustomName)
		customName = trimmed
		nameOverridden = trimmed != ""
	}
	enabled := existing.Enabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	favorite := existing.Favorite
	if req.Favorite != nil {
		favorite = *req.Favorite
	}

	_, err = s.db.Exec(`
		UPDATE nodes
		SET custom_name = ?, name_overridden = ?, enabled = ?, favorite = ?, updated_at = ?
		WHERE uid = ?`,
		customName,
		boolToInt(nameOverridden),
		boolToInt(enabled),
		boolToInt(favorite),
		nowUnix(),
		uid,
	)
	if err != nil {
		return nil, fmt.Errorf("store: update node %q: %w", uid, err)
	}
	return s.GetNode(uid)
}

// UpdateNodeProbe persists delay/liveness probe results for a node.
func (s *Store) UpdateNodeProbe(uid string, status string, latencyMS int, testedAt int64) error {
	res, err := s.db.Exec(`
		UPDATE nodes
		SET status = ?, latency_ms = ?, last_tested_at = ?, updated_at = ?
		WHERE uid = ?`,
		status, latencyMS, testedAt, nowUnix(), uid,
	)
	if err != nil {
		return fmt.Errorf("store: update node probe %q: %w", uid, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update node probe rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateNodeExitIP persists exit IP / GeoIP / ASN probe results for a node.
func (s *Store) UpdateNodeExitIP(uid string, ip, country, asn string, probedAt int64) error {
	res, err := s.db.Exec(`
		UPDATE nodes
		SET exit_ip = ?, exit_country = ?, exit_asn = ?, exit_probed_at = ?, updated_at = ?
		WHERE uid = ?`,
		ip, country, asn, probedAt, nowUnix(), uid,
	)
	if err != nil {
		return fmt.Errorf("store: update node exit ip %q: %w", uid, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update node exit ip rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteNode deletes the node and removes it from all of its subscriptions.
func (s *Store) DeleteNode(uid string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin delete node: %w", err)
	}
	defer rollbackQuietly(tx)

	if _, err := tx.Exec(
		`UPDATE subscriptions SET node_count = (SELECT COUNT(*) FROM subscription_nodes
		 WHERE subscription_id = subscriptions.id AND node_uid <> ?), updated_at = ?
		 WHERE id IN (SELECT subscription_id FROM subscription_nodes WHERE node_uid = ?)`,
		uid, nowUnix(), uid,
	); err != nil {
		return fmt.Errorf("store: update subscription node_count: %w", err)
	}
	res, err := tx.Exec(`DELETE FROM nodes WHERE uid = ?`, uid)
	if err != nil {
		return fmt.Errorf("store: delete node %q: %w", uid, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete node rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit delete node: %w", err)
	}
	return nil
}
