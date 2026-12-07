package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a requested record does not exist.
// Aliasing sql.ErrNoRows ensures both errors.Is(err, store.ErrNotFound) and
// errors.Is(err, sql.ErrNoRows) match.
var ErrNotFound = sql.ErrNoRows

// Store wraps the SQLite database connection and provides domain repositories.
type Store struct {
	db     *sql.DB
	dbPath string
}

// Open opens (or creates) the SQLite database at dbPath, enables WAL mode,
// foreign keys, busy timeout, single-writer serialization, and runs migrations.
func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("store: dbPath must not be empty")
	}

	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("store: create db dir: %w", err)
			}
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}

	// Serialize writes through a single connection to eliminate SQLITE_BUSY under WAL.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: ping sqlite: %w", err)
	}

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("store: exec %q: %w", p, err)
		}
	}

	s := &Store{
		db:     db,
		dbPath: dbPath,
	}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: migrate: %w", err)
	}
	return s, nil
}

// Close closes the underlying SQLite database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DBPath returns the path passed to Open.
func (s *Store) DBPath() string {
	if s == nil {
		return ""
	}
	return s.dbPath
}

// Backup writes a consistent, standalone SQLite backup to destPath using VACUUM INTO.
func (s *Store) Backup(destPath string) error {
	if strings.TrimSpace(destPath) == "" {
		return errors.New("store: backup destPath must not be empty")
	}

	absDest, err := filepath.Abs(destPath)
	if err != nil {
		return fmt.Errorf("store: resolve backup path: %w", err)
	}
	if s.dbPath != ":memory:" && !strings.HasPrefix(s.dbPath, "file:") {
		if absSrc, err := filepath.Abs(s.dbPath); err == nil && strings.EqualFold(absSrc, absDest) {
			return errors.New("store: backup destination cannot be the active database file")
		}
	}

	destDir := filepath.Dir(absDest)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("store: create backup dir: %w", err)
	}

	tmpPath := fmt.Sprintf("%s.tmp-%d", absDest, time.Now().UnixNano())
	_ = os.Remove(tmpPath)

	if _, err := s.db.Exec("VACUUM INTO ?", tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("store: vacuum into backup: %w", err)
	}

	// On Windows os.Rename fails if target exists; remove existing destination after temp backup succeeds.
	if err := os.Remove(absDest); err != nil && !os.IsNotExist(err) {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("store: replace existing backup: %w", err)
	}
	if err := os.Rename(tmpPath, absDest); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("store: finalize backup file: %w", err)
	}
	return nil
}

// SummaryCounts returns high-level entity counts for daemon status reporting.
func (s *Store) SummaryCounts() (subs, nodes, aliveNodes, groups, pools, bindings, aliveBindings int, err error) {
	err = s.db.QueryRow(`
		SELECT
			(SELECT COUNT(*) FROM subscriptions),
			(SELECT COUNT(*) FROM nodes),
			(SELECT COUNT(*) FROM nodes WHERE status = 'alive'),
			(SELECT COUNT(*) FROM node_groups),
			(SELECT COUNT(*) FROM proxy_pools),
			(SELECT COUNT(*) FROM port_bindings),
			(SELECT COUNT(*) FROM port_bindings pb
				LEFT JOIN nodes n ON pb.target_type = 'node' AND pb.target_ref = n.uid
				WHERE pb.enabled = 1
				  AND (pb.verify_status = 'ok' OR (pb.verify_status = 'unknown' AND pb.target_type = 'node' AND n.status = 'alive')))
	`).Scan(&subs, &nodes, &aliveNodes, &groups, &pools, &bindings, &aliveBindings)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, fmt.Errorf("store: summary counts: %w", err)
	}
	return subs, nodes, aliveNodes, groups, pools, bindings, aliveBindings, nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func intToBool(v int) bool {
	return v != 0
}

func marshalStringSlice(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalStringSlice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func nowUnix() int64 {
	return time.Now().Unix()
}
