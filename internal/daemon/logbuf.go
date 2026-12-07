package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sub2proxy/internal/control"
	"sub2proxy/internal/core"
	"sub2proxy/internal/model"
)

const (
	defaultLogCapacity   = 2000
	defaultMaxErrorBytes = 5 << 20 // 5 MiB before rotating to .1
)

// LogStore is a bounded, thread-safe ring buffer of redacted runtime log entries
// that also broadcasts every appended entry over the daemon EventHub and optionally
// persists warn/error entries to a rolling error log file.
type LogStore struct {
	mu           sync.RWMutex
	entries      []model.LogEntry
	cap          int
	head         int
	count        int
	nextID       int64
	hub          *control.EventHub
	secrets      []string
	errorFile    *os.File
	errorLogPath string
	maxFileBytes int64
}

// NewLogStore constructs a LogStore with the given ring buffer capacity (default 2000).
func NewLogStore(capacity int, hub *control.EventHub, secrets ...string) *LogStore {
	if capacity <= 0 {
		capacity = defaultLogCapacity
	}
	filteredSecrets := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if strings.TrimSpace(s) != "" {
			filteredSecrets = append(filteredSecrets, s)
		}
	}
	return &LogStore{
		entries:      make([]model.LogEntry, capacity),
		cap:          capacity,
		hub:          hub,
		secrets:      filteredSecrets,
		maxFileBytes: defaultMaxErrorBytes,
	}
}

// SetErrorLogFile attaches a rolling file sink for warn/error log entries.
// It tries primaryPath first (typically <exe_dir>/sub2proxy-error.log) and
// falls back to fallbackPath (typically <data_dir>/sub2proxy-error.log) if unwritable.
func (l *LogStore) SetErrorLogFile(primaryPath, fallbackPath string) string {
	if l == nil {
		return ""
	}
	f, activePath := openErrorLogFile(primaryPath, fallbackPath)
	l.mu.Lock()
	if l.errorFile != nil {
		_ = l.errorFile.Close()
	}
	l.errorFile = f
	l.errorLogPath = activePath
	l.mu.Unlock()
	return activePath
}

// ErrorLogPath returns the active file path where warn/error logs are persisted.
func (l *LogStore) ErrorLogPath() string {
	if l == nil {
		return ""
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.errorLogPath
}

// CloseErrorLog closes the underlying error log file handle if open.
func (l *LogStore) CloseErrorLog() {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.errorFile != nil {
		_ = l.errorFile.Close()
		l.errorFile = nil
	}
	l.mu.Unlock()
}

// AppendErrorLog writes a single redacted error line directly to primaryPath
// (falling back to fallbackPath). Useful for CLI/TUI startup errors and panics.
func AppendErrorLog(primaryPath, fallbackPath, source, module, msg string) string {
	f, activePath := openErrorLogFile(primaryPath, fallbackPath)
	if f == nil {
		return ""
	}
	defer f.Close()
	redacted := core.RedactMessage(strings.TrimSpace(msg))
	line := formatErrorLogLine(time.Now(), source, "error", module, redacted)
	_, _ = f.WriteString(line)
	return activePath
}

func openErrorLogFile(primaryPath, fallbackPath string) (*os.File, string) {
	for _, candidate := range []string{strings.TrimSpace(primaryPath), strings.TrimSpace(fallbackPath)} {
		if candidate == "" {
			continue
		}
		if dir := filepath.Dir(candidate); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				continue
			}
		}
		f, err := os.OpenFile(candidate, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err == nil {
			return f, candidate
		}
	}
	return nil, ""
}

func formatErrorLogLine(ts time.Time, source, level, module, msg string) string {
	tag := strings.TrimSpace(source)
	if tag == "" {
		tag = "app"
	}
	if mod := strings.TrimSpace(module); mod != "" {
		tag += "/" + mod
	}
	cleanMsg := strings.ReplaceAll(strings.ReplaceAll(msg, "\r\n", "\n"), "\n", " | ")
	return fmt.Sprintf("%s [%s] [%s] %s\n", ts.Format("2006-01-02 15:04:05"), strings.ToUpper(level), tag, cleanMsg)
}

func (l *LogStore) writeErrorLocked(entry model.LogEntry) {
	if l.errorFile == nil {
		return
	}
	if entry.Level != "error" && entry.Level != "warn" && entry.Module != "probe.guardian" {
		return
	}
	if l.maxFileBytes > 0 && l.errorLogPath != "" {
		if info, err := l.errorFile.Stat(); err == nil && info.Size() >= l.maxFileBytes {
			_ = l.errorFile.Close()
			backup := l.errorLogPath + ".1"
			_ = os.Remove(backup)
			_ = os.Rename(l.errorLogPath, backup)
			f, err := os.OpenFile(l.errorLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				l.errorFile = nil
				return
			}
			l.errorFile = f
		}
	}
	line := formatErrorLogLine(time.Unix(entry.Time, 0), entry.Source, entry.Level, entry.Module, entry.Message)
	_, _ = l.errorFile.WriteString(line)
}

// Add redacts msg, appends the log entry to the ring buffer, and broadcasts "log.entry".
func (l *LogStore) Add(source, level, module, msg string) {
	if l == nil {
		return
	}
	src := strings.ToLower(strings.TrimSpace(source))
	if src == "" {
		src = "app"
	}
	lvl := normalizeLogLevel(level)
	mod := strings.TrimSpace(module)

	l.mu.Lock()
	redacted := core.RedactMessage(strings.TrimSpace(msg), l.secrets...)
	l.nextID++
	entry := model.LogEntry{
		ID:      l.nextID,
		Time:    time.Now().Unix(),
		Source:  src,
		Level:   lvl,
		Module:  mod,
		Message: redacted,
	}

	if l.count < l.cap {
		idx := (l.head + l.count) % l.cap
		l.entries[idx] = entry
		l.count++
	} else {
		l.entries[l.head] = entry
		l.head = (l.head + 1) % l.cap
	}
	l.writeErrorLocked(entry)
	hub := l.hub
	l.mu.Unlock()

	if hub != nil {
		hub.Broadcast("log.entry", entry)
	}
}

// List returns matching log entries in chronological order. If limit > 0, at most
// the most recent limit matching entries are returned.
func (l *LogStore) List(level, keyword string, limit int) []model.LogEntry {
	if l == nil {
		return []model.LogEntry{}
	}
	lvlFilter := strings.ToLower(strings.TrimSpace(level))
	if lvlFilter == "all" {
		lvlFilter = ""
	}
	kwFilter := strings.ToLower(strings.TrimSpace(keyword))

	l.mu.RLock()
	matched := make([]model.LogEntry, 0, l.count)
	for i := 0; i < l.count; i++ {
		e := l.entries[(l.head+i)%l.cap]
		if lvlFilter != "" && !strings.EqualFold(e.Level, lvlFilter) {
			continue
		}
		if kwFilter != "" && !logEntryMatchesKeyword(e, kwFilter) {
			continue
		}
		matched = append(matched, e)
	}
	l.mu.RUnlock()

	if limit > 0 && len(matched) > limit {
		matched = matched[len(matched)-limit:]
	}
	return matched
}

// Clear removes all buffered log entries.
func (l *LogStore) Clear() {
	if l == nil {
		return
	}
	l.mu.Lock()
	clear(l.entries)
	l.head = 0
	l.count = 0
	l.mu.Unlock()
}

func normalizeLogLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "trace", "debug":
		return "debug"
	case "warn", "warning":
		return "warn"
	case "error", "fatal", "panic":
		return "error"
	default:
		return "info"
	}
}

func logEntryMatchesKeyword(e model.LogEntry, kwLower string) bool {
	return strings.Contains(strings.ToLower(e.Message), kwLower) ||
		strings.Contains(strings.ToLower(e.Module), kwLower) ||
		strings.Contains(strings.ToLower(e.Source), kwLower) ||
		strings.Contains(strings.ToLower(e.Level), kwLower)
}
