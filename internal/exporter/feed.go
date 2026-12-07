package exporter

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"sub2proxy/internal/model"
)

const defaultFeedListenAddr = "127.0.0.1:38470"

// FeedProvider supplies live proxy bindings, settings, and daemon status to FeedServer.
type FeedProvider interface {
	ListBindingsForFeed() ([]model.PortBinding, error)
	GetSettingsForFeed() (model.Settings, error)
	GetHealthForFeed() (model.DaemonStatus, error)
}

// FeedServer serves an optional local read-only HTTP feed for external consumers.
type FeedServer struct {
	provider FeedProvider

	changeMu   sync.Mutex
	mu         sync.Mutex
	server     *http.Server
	listener   net.Listener
	configAddr string
	authToken  string
}

// NewFeedServer constructs a new FeedServer backed by provider.
func NewFeedServer(provider FeedProvider) *FeedServer {
	return &FeedServer{
		provider: provider,
	}
}

// SetAuthToken configures a Bearer / X-API-Key token required for credential-bearing
// feed endpoints (/proxies.csv, /proxies.json, /proxies.txt). /health remains accessible.
func (s *FeedServer) SetAuthToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.authToken = strings.TrimSpace(token)
}

func (s *FeedServer) authorizeFeedRequest(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	expected := s.authToken
	s.mu.Unlock()
	if expected == "" || isDirectLoopbackRequest(r) {
		return true
	}
	provided := ""
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		provided = strings.TrimSpace(auth[7:])
	} else if apiKey := strings.TrimSpace(r.Header.Get("X-API-Key")); apiKey != "" {
		provided = apiKey
	}
	if len(provided) == len(expected) && subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="sub2proxy-feed"`)
	writeFeedError(w, http.StatusUnauthorized, "unauthorized", "feed requires Authorization: Bearer <token>")
	return false
}

func isDirectLoopbackRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != "" ||
		strings.TrimSpace(r.Header.Get("Forwarded")) != "" ||
		strings.TrimSpace(r.Header.Get("X-Real-IP")) != "" {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !isLoopbackHost(u.Hostname()) {
			return false
		}
	}
	remoteHost, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		remoteHost = strings.Trim(strings.TrimSpace(r.RemoteAddr), "[]")
	}
	return isLoopbackHost(remoteHost)
}

// Handler returns the read-only HTTP handler serving all feed endpoints.
func (s *FeedServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/proxies.csv", s.requireAuth(s.handleCSV))
	mux.HandleFunc("/proxies.json", s.requireAuth(s.handleJSON))
	mux.HandleFunc("/proxies.txt", s.requireAuth(s.handleTXT))
	mux.HandleFunc("/health", s.handleHealth)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = strings.Trim(r.Host, "[]")
		}
		if !isLoopbackHost(host) {
			writeFeedError(w, http.StatusForbidden, "invalid_host", "feed requests must use a loopback host")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *FeedServer) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authorizeFeedRequest(w, r) {
			return
		}
		next(w, r)
	}
}

// Start starts the HTTP feed server on listenAddr (defaulting to 127.0.0.1:38470).
func (s *FeedServer) Start(listenAddr string) error {
	return s.Reconfigure(true, listenAddr)
}

// Stop gracefully shuts down the feed server if it is running.
func (s *FeedServer) Stop(ctx context.Context) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	old, listener := s.swap(nil, nil, "")
	return stopFeed(ctx, old, listener)
}

// Reconfigure toggles the feed server on/off or restarts it on a new listen address.
func (s *FeedServer) Reconfigure(enabled bool, listenAddr string) error {
	return s.ReconfigureAndCommit(enabled, listenAddr, nil)
}

// ReconfigureAndCommit prepares a new listener before committing settings. A failed
// bind or commit leaves the existing listener in place.
func (s *FeedServer) ReconfigureAndCommit(enabled bool, listenAddr string, commit func() error) error {
	s.changeMu.Lock()
	defer s.changeMu.Unlock()
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = defaultFeedListenAddr
	}

	var listener net.Listener
	var srv *http.Server
	if enabled {
		host, port, err := net.SplitHostPort(addr)
		if err != nil || !isLoopbackHost(host) {
			return fmt.Errorf("feed listen address %q must be a loopback host and port", addr)
		}
		if strings.EqualFold(host, "localhost") {
			host = "127.0.0.1"
		}
		bindAddr := net.JoinHostPort(host, port)
		s.mu.Lock()
		same := s.listener != nil && (s.configAddr == addr || s.listener.Addr().String() == bindAddr)
		s.mu.Unlock()
		if !same {
			listener, err = net.Listen("tcp", bindAddr)
			if err != nil {
				return fmt.Errorf("listen feed server on %q: %w", addr, err)
			}
			srv = &http.Server{
				Handler:           s.Handler(),
				ReadHeaderTimeout: 5 * time.Second,
				WriteTimeout:      15 * time.Second,
				IdleTimeout:       60 * time.Second,
			}
		}
	}
	if commit != nil {
		if err := commit(); err != nil {
			if listener != nil {
				_ = listener.Close()
			}
			return err
		}
	}
	if enabled && listener == nil {
		return nil
	}

	old, oldListener := s.swap(srv, listener, addr)
	if srv != nil {
		go s.serve(srv, listener)
	}
	// The change is already committed. Force-close the retired server if it
	// cannot finish its in-flight requests within the shutdown timeout.
	_ = stopFeed(nil, old, oldListener)
	return nil
}

func (s *FeedServer) swap(srv *http.Server, listener net.Listener, addr string) (*http.Server, net.Listener) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, oldListener := s.server, s.listener
	s.server, s.listener, s.configAddr = srv, listener, addr
	return old, oldListener
}

func (s *FeedServer) serve(srv *http.Server, listener net.Listener) {
	_ = srv.Serve(listener)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server == srv {
		s.server, s.listener, s.configAddr = nil, nil, ""
	}
}

func stopFeed(ctx context.Context, srv *http.Server, listener net.Listener) error {
	if srv == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	err := srv.Shutdown(ctx)
	_ = listener.Close() // Serve may not have been scheduled yet.
	if err != nil {
		return errors.Join(err, srv.Close())
	}
	return nil
}

func isLoopbackHost(host string) bool {
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

// ListenAddr returns the active bound network address, or empty string if stopped.
func (s *FeedServer) ListenAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// IsRunning reports whether the feed server is currently accepting connections.
func (s *FeedServer) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listener != nil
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
