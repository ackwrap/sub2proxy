package daemon

import (
	"strings"
	"sync"
	"time"

	"sub2proxy/internal/control"
	"sub2proxy/internal/core"
	"sub2proxy/internal/model"
)

const defaultLogCapacity = 2000

// LogStore is a bounded, thread-safe ring buffer of redacted runtime log entries
// that also broadcasts every appended entry over the daemon EventHub.
type LogStore struct {
	mu      sync.RWMutex
	entries []model.LogEntry
	cap     int
	head    int
	count   int
	nextID  int64
	hub     *control.EventHub
	secrets []string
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
		entries: make([]model.LogEntry, capacity),
		cap:     capacity,
		hub:     hub,
		secrets: filteredSecrets,
	}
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
