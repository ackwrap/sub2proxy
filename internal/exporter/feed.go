package exporter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"sub2proxy/internal/model"
)

const defaultFeedListenAddr = "127.0.0.1:18080"

// FeedProvider supplies live proxy bindings, settings, and daemon status to FeedServer.
type FeedProvider interface {
	ListBindingsForFeed() ([]model.PortBinding, error)
	GetSettingsForFeed() (model.Settings, error)
	GetHealthForFeed() (model.DaemonStatus, error)
}

// FeedServer serves an optional local read-only HTTP feed for external consumers.
type FeedServer struct {
	provider FeedProvider

	mu         sync.Mutex
	server     *http.Server
	listener   net.Listener
	done       chan struct{}
	configAddr string
	listenAddr string
	running    bool
}

// NewFeedServer constructs a new FeedServer backed by provider.
func NewFeedServer(provider FeedProvider) *FeedServer {
	return &FeedServer{
		provider: provider,
	}
}

// Handler returns the read-only HTTP handler serving all feed endpoints.
func (s *FeedServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/proxies.csv", s.handleCSV)
	mux.HandleFunc("/proxies.json", s.handleJSON)
	mux.HandleFunc("/proxies.txt", s.handleTXT)
	mux.HandleFunc("/health", s.handleHealth)
	return mux
}

// Start starts the HTTP feed server on listenAddr (defaulting to 127.0.0.1:18080).
func (s *FeedServer) Start(listenAddr string) error {
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = defaultFeedListenAddr
	}

	s.mu.Lock()
	if s.running {
		if s.configAddr == addr || s.listenAddr == addr {
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := s.Stop(ctx)
		cancel()
		if err != nil {
			return err
		}
		s.mu.Lock()
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("listen feed server on %q: %w", addr, err)
	}

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	done := make(chan struct{})

	s.server = srv
	s.listener = ln
	s.done = done
	s.configAddr = addr
	s.listenAddr = ln.Addr().String()
	s.running = true
	s.mu.Unlock()

	go func() {
		defer close(done)
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.mu.Lock()
			if s.server == srv {
				s.running = false
				s.server = nil
				s.listener = nil
				s.listenAddr = ""
				s.configAddr = ""
			}
			s.mu.Unlock()
		}
	}()

	return nil
}

// Stop gracefully shuts down the feed server if it is running.
func (s *FeedServer) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.running || s.server == nil {
		s.running = false
		s.server = nil
		s.listener = nil
		s.listenAddr = ""
		s.configAddr = ""
		s.mu.Unlock()
		return nil
	}
	srv := s.server
	done := s.done
	s.running = false
	s.server = nil
	s.listener = nil
	s.listenAddr = ""
	s.configAddr = ""
	s.mu.Unlock()

	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}

	err := srv.Shutdown(ctx)
	if done != nil {
		<-done
	}
	return err
}

// Reconfigure toggles the feed server on/off or restarts it on a new listen address.
func (s *FeedServer) Reconfigure(enabled bool, listenAddr string) error {
	if !enabled {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return s.Stop(ctx)
	}

	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = defaultFeedListenAddr
	}

	s.mu.Lock()
	sameRunning := s.running && (s.configAddr == addr || s.listenAddr == addr)
	s.mu.Unlock()
	if sameRunning {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	stopErr := s.Stop(ctx)
	cancel()
	if stopErr != nil {
		return stopErr
	}
	return s.Start(addr)
}

// ListenAddr returns the active bound network address, or empty string if stopped.
func (s *FeedServer) ListenAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running {
		return ""
	}
	return s.listenAddr
}

// IsRunning reports whether the feed server is currently accepting connections.
func (s *FeedServer) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

func (s *FeedServer) handleCSV(w http.ResponseWriter, r *http.Request) {
	if !allowReadOnly(w, r) {
		return
	}
	q := r.URL.Query()
	req := model.ExportRequest{
		Format:     "csv",
		Template:   q.Get("template"),
		GroupName:  q.Get("group"),
		PoolName:   q.Get("pool"),
		AliveOnly:  parseQueryBool(q.Get("alive")),
		UTF8BOM:    parseQueryBool(q.Get("bom")),
		ExportHost: q.Get("host"),
		Scheme:     q.Get("scheme"),
	}
	s.serveExport(w, req, "text/csv; charset=utf-8")
}

func (s *FeedServer) handleJSON(w http.ResponseWriter, r *http.Request) {
	if !allowReadOnly(w, r) {
		return
	}
	q := r.URL.Query()
	req := model.ExportRequest{
		Format:     "json",
		GroupName:  q.Get("group"),
		PoolName:   q.Get("pool"),
		AliveOnly:  parseQueryBool(q.Get("alive")),
		ExportHost: q.Get("host"),
	}
	s.serveExport(w, req, "application/json; charset=utf-8")
}

func (s *FeedServer) handleTXT(w http.ResponseWriter, r *http.Request) {
	if !allowReadOnly(w, r) {
		return
	}
	q := r.URL.Query()
	req := model.ExportRequest{
		Format:     "txt",
		Template:   q.Get("template"),
		Scheme:     q.Get("scheme"),
		GroupName:  q.Get("group"),
		PoolName:   q.Get("pool"),
		AliveOnly:  parseQueryBool(q.Get("alive")),
		ExportHost: q.Get("host"),
	}
	s.serveExport(w, req, "text/plain; charset=utf-8")
}

func (s *FeedServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !allowReadOnly(w, r) {
		return
	}
	if s.provider == nil {
		writeFeedError(w, http.StatusInternalServerError, "provider_missing", "feed provider is not configured")
		return
	}
	status, err := s.provider.GetHealthForFeed()
	if err != nil {
		writeFeedError(w, http.StatusInternalServerError, "health_error", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(status)
}

func (s *FeedServer) serveExport(w http.ResponseWriter, req model.ExportRequest, contentType string) {
	if s.provider == nil {
		writeFeedError(w, http.StatusInternalServerError, "provider_missing", "feed provider is not configured")
		return
	}

	bindings, err := s.provider.ListBindingsForFeed()
	if err != nil {
		writeFeedError(w, http.StatusInternalServerError, "bindings_error", err.Error())
		return
	}
	settings, err := s.provider.GetSettingsForFeed()
	if err != nil {
		writeFeedError(w, http.StatusInternalServerError, "settings_error", err.Error())
		return
	}

	// Never allow HTTP feed requests to write files to disk.
	req.FilePath = ""
	resp, err := Render(bindings, req, settings)
	if err != nil {
		writeFeedError(w, http.StatusBadRequest, "export_error", err.Error())
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(resp.Content))
}

func allowReadOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	writeFeedError(w, http.StatusMethodNotAllowed, "method_not_allowed", "feed endpoints are read-only")
	return false
}

func writeFeedError(w http.ResponseWriter, statusCode int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(model.ErrorEnvelope{
		Error: model.APIError{
			Code:    code,
			Message: message,
		},
	})
}

func parseQueryBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
