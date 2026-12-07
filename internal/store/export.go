package store

import (
	"database/sql"
	"fmt"
	"strings"

	"sub2proxy/internal/model"
)

const exportTargetSelectSQL = `
SELECT
	id,
	name,
	file_path,
	format,
	template,
	scheme,
	scope_pool_id,
	scope_group_id,
	alive_only,
	utf8_bom,
	auto_sync,
	last_exported_at,
	last_row_count,
	last_error,
	created_at,
	updated_at
FROM export_targets
`

func scanExportTarget(scanner interface{ Scan(dest ...any) error }) (model.ExportTarget, error) {
	var (
		t         model.ExportTarget
		aliveOnly int
		utf8BOM   int
		autoSync  int
	)
	err := scanner.Scan(
		&t.ID,
		&t.Name,
		&t.FilePath,
		&t.Format,
		&t.Template,
		&t.Scheme,
		&t.ScopePoolID,
		&t.ScopeGroupID,
		&aliveOnly,
		&utf8BOM,
		&autoSync,
		&t.LastExportedAt,
		&t.LastRowCount,
		&t.LastError,
		&t.CreatedAt,
		&t.UpdatedAt,
	)
	if err != nil {
		return model.ExportTarget{}, err
	}
	t.AliveOnly = intToBool(aliveOnly)
	t.UTF8BOM = intToBool(utf8BOM)
	t.AutoSync = intToBool(autoSync)
	return t, nil
}

// ListExportTargets returns all configured export targets ordered by ID.
func (s *Store) ListExportTargets() ([]model.ExportTarget, error) {
	rows, err := s.db.Query(exportTargetSelectSQL + ` ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list export targets: %w", err)
	}
	defer rows.Close()

	out := make([]model.ExportTarget, 0)
	for rows.Next() {
		t, err := scanExportTarget(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan export target: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list export targets rows: %w", err)
	}
	return out, nil
}

// GetExportTarget fetches an export target by ID.
func (s *Store) GetExportTarget(id int64) (*model.ExportTarget, error) {
	row := s.db.QueryRow(exportTargetSelectSQL+` WHERE id = ?`, id)
	t, err := scanExportTarget(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get export target %d: %w", id, err)
	}
	return &t, nil
}

// CreateExportTarget inserts a new export target record.
func (s *Store) CreateExportTarget(t model.ExportTarget) (*model.ExportTarget, error) {
	format := strings.TrimSpace(t.Format)
	if format == "" {
		format = "csv"
	}
	template := strings.TrimSpace(t.Template)
	if template == "" {
		template = "standard"
	}
	scheme := strings.TrimSpace(t.Scheme)
	if scheme == "" {
		scheme = "socks5"
	}

	now := nowUnix()
	res, err := s.db.Exec(`
		INSERT INTO export_targets (
			name, file_path, format, template, scheme,
			scope_pool_id, scope_group_id, alive_only, utf8_bom, auto_sync,
			last_exported_at, last_row_count, last_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		strings.TrimSpace(t.Name),
		strings.TrimSpace(t.FilePath),
		format,
		template,
		scheme,
		t.ScopePoolID,
		t.ScopeGroupID,
		boolToInt(t.AliveOnly),
		boolToInt(t.UTF8BOM),
		boolToInt(t.AutoSync),
		t.LastExportedAt,
		t.LastRowCount,
		t.LastError,
		now,
		now,
	)
	if err != nil {
		return nil, fmt.Errorf("store: create export target: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("store: create export target last insert id: %w", err)
	}
	return s.GetExportTarget(id)
}

// UpdateExportTarget updates an existing export target's configuration.
func (s *Store) UpdateExportTarget(id int64, t model.ExportTarget) (*model.ExportTarget, error) {
	existing, err := s.GetExportTarget(id)
	if err != nil {
		return nil, err
	}

	format := strings.TrimSpace(t.Format)
	if format == "" {
		format = existing.Format
	}
	template := strings.TrimSpace(t.Template)
	if template == "" {
		template = existing.Template
	}
	scheme := strings.TrimSpace(t.Scheme)
	if scheme == "" {
		scheme = existing.Scheme
	}

	_, err = s.db.Exec(`
		UPDATE export_targets
		SET name = ?, file_path = ?, format = ?, template = ?, scheme = ?,
		    scope_pool_id = ?, scope_group_id = ?, alive_only = ?, utf8_bom = ?, auto_sync = ?,
		    updated_at = ?
		WHERE id = ?`,
		strings.TrimSpace(t.Name),
		strings.TrimSpace(t.FilePath),
		format,
		template,
		scheme,
		t.ScopePoolID,
		t.ScopeGroupID,
		boolToInt(t.AliveOnly),
		boolToInt(t.UTF8BOM),
		boolToInt(t.AutoSync),
		nowUnix(),
		id,
	)
	if err != nil {
		return nil, fmt.Errorf("store: update export target %d: %w", id, err)
	}
	return s.GetExportTarget(id)
}

// DeleteExportTarget removes an export target by ID.
func (s *Store) DeleteExportTarget(id int64) error {
	res, err := s.db.Exec(`DELETE FROM export_targets WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete export target %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete export target rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateExportTargetStatus records the outcome of the latest export run.
func (s *Store) UpdateExportTargetStatus(id int64, exportedAt int64, rowCount int, errMsg string) error {
	res, err := s.db.Exec(`
		UPDATE export_targets
		SET last_exported_at = ?, last_row_count = ?, last_error = ?, updated_at = ?
		WHERE id = ?`,
		exportedAt, rowCount, errMsg, nowUnix(), id,
	)
	if err != nil {
		return fmt.Errorf("store: update export target status %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update export target status rows affected: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}
