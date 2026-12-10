package control

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"sub2proxy/internal/model"
)

const maxRequestBodyBytes = 16 << 20 // 16 MiB

type okResponse struct {
	OK bool `json:"ok"`
}

type backupRequest struct {
	DestPath string `json:"dest_path"`
}

type backupResponse struct {
	Path string `json:"path"`
}

type uriResponse struct {
	URI string `json:"uri"`
}

type selectNodeRequest struct {
	NodeUID string `json:"node_uid"`
}

// Server serves the daemon control plane HTTP/JSON REST API and WebSocket
// event hub exclusively on a loopback address with Bearer token auth.
type Server struct {
	backend   Backend
	hub       *EventHub
	token     string
	handler   http.Handler
	errLogger func(level, module, msg string)

	mu         sync.Mutex
	httpServer *http.Server
	listener   net.Listener
	addr       string
}

// NewServer constructs a control plane Server backed by backend and secured by token.
// If hub is nil, a new EventHub is created automatically.
func NewServer(backend Backend, token string, hub *EventHub) *Server {
	if hub == nil {
		hub = NewEventHub()
	}
	s := &Server{
		backend: backend,
		hub:     hub,
		token:   token,
	}
	s.handler = s.buildHandler()
	return s
}

// Hub returns the EventHub associated with this server.
func (s *Server) Hub() *EventHub {
	return s.hub
}

// SetErrorLogger registers an optional callback invoked whenever an API request returns HTTP >= 400.
func (s *Server) SetErrorLogger(fn func(level, module, msg string)) {
	s.mu.Lock()
	s.errLogger = fn
	s.mu.Unlock()
}

// Handler returns the authenticated HTTP handler (useful for testing).
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Addr returns the bound listener address after Start succeeds.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addr
}

// Start binds a loopback TCP listener and starts serving control plane traffic.
// If listenAddr is empty, "127.0.0.1:0" is used.
func (s *Server) Start(listenAddr string) (string, error) {
	if s.backend == nil {
		return "", errors.New("control: backend must not be nil")
	}
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	if err := validateLoopbackAddr(addr); err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.httpServer != nil {
		return "", errors.New("control: server already started")
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", fmt.Errorf("control: listen %s: %w", addr, err)
	}

	httpSrv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	s.listener = ln
	s.httpServer = httpSrv
	s.addr = ln.Addr().String()

	go func() {
		_ = httpSrv.Serve(ln)
	}()

	return s.addr, nil
}

// Shutdown closes the WebSocket event hub and gracefully shuts down the HTTP server.
func (s *Server) Shutdown(ctx context.Context) error {
	if s.hub != nil {
		s.hub.Close()
	}

	s.mu.Lock()
	httpSrv := s.httpServer
	s.httpServer = nil
	s.listener = nil
	s.mu.Unlock()

	if httpSrv == nil {
		return nil
	}
	return httpSrv.Shutdown(ctx)
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("control: invalid listen address %q: %w", addr, err)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("control: refusing to bind non-loopback address %q", addr)
	}
	return nil
}

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()

	// WebSocket event stream
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)

	// System / Daemon
	mux.HandleFunc("GET /api/v1/status", s.handleStatus)
	mux.HandleFunc("GET /api/v1/update", s.handleUpdate)
	mux.HandleFunc("POST /api/v1/update", s.handleUpdate)
	mux.HandleFunc("POST /api/v1/reload", s.handleReload)
	mux.HandleFunc("POST /api/v1/stop", s.handleStopDaemon)
	mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	mux.HandleFunc("PUT /api/v1/settings", s.handleSaveSettings)
	mux.HandleFunc("POST /api/v1/backup", s.handleBackupDB)
	mux.HandleFunc("GET /api/v1/logs", s.handleListLogs)
	mux.HandleFunc("DELETE /api/v1/logs", s.handleClearLogs)
	mux.HandleFunc("GET /api/v1/connections", s.handleListConnections)
	mux.HandleFunc("DELETE /api/v1/connections/{id}", s.handleCloseConnection)
	mux.HandleFunc("DELETE /api/v1/connections", s.handleCloseAllConnections)

	// Subscriptions
	mux.HandleFunc("GET /api/v1/subscriptions", s.handleListSubscriptions)
	mux.HandleFunc("POST /api/v1/subscriptions", s.handleCreateSubscription)
	mux.HandleFunc("PUT /api/v1/subscriptions/{id}", s.handleUpdateSubscription)
	mux.HandleFunc("DELETE /api/v1/subscriptions/{id}", s.handleDeleteSubscription)
	mux.HandleFunc("POST /api/v1/subscriptions/{id}/sync", s.handleSyncSubscription)
	mux.HandleFunc("POST /api/v1/subscriptions/sync-all", s.handleSyncAllSubscriptions)
	mux.HandleFunc("POST /api/v1/subscriptions/import", s.handleImportManual)
	mux.HandleFunc("POST /api/v1/subscriptions/preview-filter", s.handlePreviewFilter)
	mux.HandleFunc("GET /api/v1/subscriptions/{id}/history", s.handleListSubscriptionHistory)
	mux.HandleFunc("GET /api/v1/sync-history", s.handleListSyncHistory)
	mux.HandleFunc("GET /api/v1/subscriptions/user-agents", s.handleUserAgentOptions)

	// Nodes
	mux.HandleFunc("GET /api/v1/nodes", s.handleListNodes)
	mux.HandleFunc("GET /api/v1/nodes/{uid}", s.handleGetNode)
	mux.HandleFunc("PATCH /api/v1/nodes/{uid}", s.handleUpdateNode)
	mux.HandleFunc("PUT /api/v1/nodes/{uid}", s.handleUpdateNode)
	mux.HandleFunc("DELETE /api/v1/nodes/{uid}", s.handleDeleteNode)
	mux.HandleFunc("GET /api/v1/nodes/{uid}/uri", s.handleEncodeNodeURI)

	// Groups
	mux.HandleFunc("GET /api/v1/groups", s.handleListGroups)
	mux.HandleFunc("POST /api/v1/groups", s.handleCreateGroup)
	mux.HandleFunc("PUT /api/v1/groups/{id}", s.handleUpdateGroup)
	mux.HandleFunc("DELETE /api/v1/groups/{id}", s.handleDeleteGroup)
	mux.HandleFunc("POST /api/v1/groups/preview", s.handlePreviewGroup)
	mux.HandleFunc("POST /api/v1/groups/auto", s.handleAutoGroup)
	mux.HandleFunc("POST /api/v1/groups/{id}/select", s.handleSelectGroupNode)

	// Pools & Bindings
	mux.HandleFunc("GET /api/v1/pools", s.handleListPools)
	mux.HandleFunc("POST /api/v1/pools", s.handleCreatePool)
	mux.HandleFunc("PUT /api/v1/pools/{id}", s.handleUpdatePool)
	mux.HandleFunc("DELETE /api/v1/pools/{id}", s.handleDeletePool)
	mux.HandleFunc("POST /api/v1/pools/{id}/rebuild", s.handleRebuildPool)
	mux.HandleFunc("POST /api/v1/pools/preview", s.handlePreviewPool)
	mux.HandleFunc("POST /api/v1/pools/start-regions", s.handleStartRegionalProxies)
	mux.HandleFunc("GET /api/v1/pools/{id}/bindings", s.handleListPoolBindings)
	mux.HandleFunc("GET /api/v1/bindings", s.handleListBindings)
	mux.HandleFunc("PATCH /api/v1/bindings/{id}", s.handleUpdateBinding)
	mux.HandleFunc("PUT /api/v1/bindings/{id}", s.handleUpdateBinding)
	mux.HandleFunc("DELETE /api/v1/bindings/{id}", s.handleDeleteBinding)

	// Probes
	mux.HandleFunc("POST /api/v1/probes/run", s.handleRunProbe)

	// Exports
	mux.HandleFunc("POST /api/v1/exports", s.handleExport)
	mux.HandleFunc("GET /api/v1/export-targets", s.handleListExportTargets)
	mux.HandleFunc("POST /api/v1/export-targets", s.handleCreateExportTarget)
	mux.HandleFunc("PUT /api/v1/export-targets/{id}", s.handleUpdateExportTarget)
	mux.HandleFunc("DELETE /api/v1/export-targets/{id}", s.handleDeleteExportTarget)
	mux.HandleFunc("POST /api/v1/export-targets/{id}/run", s.handleRunExportTarget)

	// Fallback JSON 404 for unknown routes.
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, NewAPIError(http.StatusNotFound, "not_found", fmt.Sprintf("route not found: %s %s", r.Method, r.URL.Path)))
	})

	return s.authMiddleware(mux)
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.isAuthorized(r) {
			s.logAPIError(r, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
			writeError(w, NewAPIError(http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token"))
			return
		}
		if r.URL.Path == "/api/v1/events" {
			next.ServeHTTP(w, r)
			return
		}
		rec := &apiErrorRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if rec.status >= http.StatusBadRequest {
			code, msg := parseRecordedAPIError(rec.errBuf)
			s.logAPIError(r, rec.status, code, msg)
		}
	})
}

type apiErrorRecorder struct {
	http.ResponseWriter
	status int
	errBuf []byte
}

func (r *apiErrorRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *apiErrorRecorder) Write(p []byte) (int, error) {
	if r.status >= http.StatusBadRequest && len(r.errBuf) < 2048 {
		rem := 2048 - len(r.errBuf)
		if len(p) < rem {
			rem = len(p)
		}
		r.errBuf = append(r.errBuf, p[:rem]...)
	}
	return r.ResponseWriter.Write(p)
}

func parseRecordedAPIError(body []byte) (string, string) {
	var env model.ErrorEnvelope
	if err := json.Unmarshal(body, &env); err == nil && env.Error.Message != "" {
		return env.Error.Code, env.Error.Message
	}
	return "", strings.TrimSpace(string(body))
}

func (s *Server) logAPIError(r *http.Request, status int, code, msg string) {
	s.mu.Lock()
	fn := s.errLogger
	s.mu.Unlock()
	if fn == nil {
		return
	}
	level := "warn"
	if status >= http.StatusInternalServerError {
		level = "error"
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	if code != "" {
		fn(level, "control.api", fmt.Sprintf("%s %s -> %d %s: %s", r.Method, r.URL.Path, status, code, msg))
	} else {
		fn(level, "control.api", fmt.Sprintf("%s %s -> %d: %s", r.Method, r.URL.Path, status, msg))
	}
}

func (s *Server) isAuthorized(r *http.Request) bool {
	if s.token == "" {
		return false
	}
	provided := extractBearerToken(r.Header.Get("Authorization"))
	if provided == "" && r.URL.Path == "/api/v1/events" {
		provided = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(s.token)) == 1
}

func extractBearerToken(header string) string {
	header = strings.TrimSpace(header)
	if len(header) < 7 {
		return ""
	}
	if !strings.EqualFold(header[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(header[7:])
}

// --- WebSocket handler ---

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	s.hub.ServeWS(w, r)
}

// --- System / Daemon handlers ---

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.backend.Status()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleUpdate(w http.ResponseWriter, r *http.Request) {
	req := model.UpdateRequest{Action: "status"}
	if r.Method == http.MethodPost {
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, err)
			return
		}
	}
	status, err := s.backend.RunUpdate(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.Reload(); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleStopDaemon(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.StopDaemon(); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := s.backend.GetSettings()
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var req model.Settings
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	saved, err := s.backend.SaveSettings(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleBackupDB(w http.ResponseWriter, r *http.Request) {
	var req backupRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	dest, err := s.backend.BackupDB(req.DestPath)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, backupResponse{Path: dest})
}

func (s *Server) handleListLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := parseOptionalInt(q.Get("limit"), "limit")
	if err != nil {
		writeError(w, err)
		return
	}
	logs, err := s.backend.ListLogs(q.Get("level"), q.Get("keyword"), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if logs == nil {
		logs = []model.LogEntry{}
	}
	writeJSON(w, http.StatusOK, logs)
}

func (s *Server) handleClearLogs(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.ClearLogs(); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleListConnections(w http.ResponseWriter, r *http.Request) {
	conns, err := s.backend.ListConnections()
	if err != nil {
		writeError(w, err)
		return
	}
	if conns == nil {
		conns = []model.ConnectionInfo{}
	}
	writeJSON(w, http.StatusOK, conns)
}

func (s *Server) handleCloseConnection(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, NewAPIError(http.StatusBadRequest, "bad_request", "missing connection id"))
		return
	}
	if err := s.backend.CloseConnection(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleCloseAllConnections(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.CloseAllConnections(); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// --- Subscription handlers ---

func (s *Server) handleListSubscriptions(w http.ResponseWriter, r *http.Request) {
	subs, err := s.backend.ListSubscriptions()
	if err != nil {
		writeError(w, err)
		return
	}
	if subs == nil {
		subs = []model.Subscription{}
	}
	writeJSON(w, http.StatusOK, subs)
}

func (s *Server) handleCreateSubscription(w http.ResponseWriter, r *http.Request) {
	var req model.SubscriptionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	sub, err := s.backend.CreateSubscription(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sub)
}

func (s *Server) handleUpdateSubscription(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	var req model.SubscriptionRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	sub, err := s.backend.UpdateSubscription(id, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sub)
}

func (s *Server) handleDeleteSubscription(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.backend.DeleteSubscription(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleSyncSubscription(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.backend.SyncSubscription(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleSyncAllSubscriptions(w http.ResponseWriter, r *http.Request) {
	if err := s.backend.SyncAllSubscriptions(); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleImportManual(w http.ResponseWriter, r *http.Request) {
	var req model.ManualImportRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	resp, err := s.backend.ImportManual(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handlePreviewFilter(w http.ResponseWriter, r *http.Request) {
	var req model.FilterPreviewRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	resp, err := s.backend.PreviewFilter(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListSubscriptionHistory(w http.ResponseWriter, r *http.Request) {
	subID, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	limit, err := parseOptionalInt(r.URL.Query().Get("limit"), "limit")
	if err != nil {
		writeError(w, err)
		return
	}
	items, err := s.backend.ListSyncHistory(subID, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if items == nil {
		items = []model.SyncHistory{}
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleListSyncHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subID, err := parseOptionalInt64(q.Get("subscription_id"), "subscription_id")
	if err != nil {
		writeError(w, err)
		return
	}
	limit, err := parseOptionalInt(q.Get("limit"), "limit")
	if err != nil {
		writeError(w, err)
		return
	}
	items, err := s.backend.ListSyncHistory(subID, limit)
	if err != nil {
		writeError(w, err)
		return
	}
	if items == nil {
		items = []model.SyncHistory{}
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleUserAgentOptions(w http.ResponseWriter, r *http.Request) {
	opts := s.backend.UserAgentOptions()
	if opts == nil {
		opts = []model.UserAgentOption{}
	}
	writeJSON(w, http.StatusOK, opts)
}

// --- Node handlers ---

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subID, err := parseOptionalInt64(q.Get("subscription_id"), "subscription_id")
	if err != nil {
		writeError(w, err)
		return
	}
	groupID, err := parseOptionalInt64(q.Get("group_id"), "group_id")
	if err != nil {
		writeError(w, err)
		return
	}
	enabledOnly, err := parseOptionalBool(q.Get("enabled_only"), "enabled_only")
	if err != nil {
		writeError(w, err)
		return
	}
	favoriteOnly, err := parseOptionalBool(q.Get("favorite_only"), "favorite_only")
	if err != nil {
		writeError(w, err)
		return
	}

	filter := model.NodeFilter{
		SubscriptionID: subID,
		GroupID:        groupID,
		Protocol:       q.Get("protocol"),
		Status:         q.Get("status"),
		Keyword:        q.Get("keyword"),
		EnabledOnly:    enabledOnly,
		FavoriteOnly:   favoriteOnly,
		SortBy:         q.Get("sort_by"),
	}
	nodes, err := s.backend.ListNodes(filter)
	if err != nil {
		writeError(w, err)
		return
	}
	if nodes == nil {
		nodes = []model.Node{}
	}
	writeJSON(w, http.StatusOK, nodes)
}

func (s *Server) handleGetNode(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.PathValue("uid"))
	if uid == "" {
		writeError(w, NewAPIError(http.StatusBadRequest, "bad_request", "missing node uid"))
		return
	}
	node, err := s.backend.GetNode(uid)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.PathValue("uid"))
	if uid == "" {
		writeError(w, NewAPIError(http.StatusBadRequest, "bad_request", "missing node uid"))
		return
	}
	var req model.NodeUpdateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	node, err := s.backend.UpdateNode(uid, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, node)
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.PathValue("uid"))
	if uid == "" {
		writeError(w, NewAPIError(http.StatusBadRequest, "bad_request", "missing node uid"))
		return
	}
	if err := s.backend.DeleteNode(uid); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleEncodeNodeURI(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(r.PathValue("uid"))
	if uid == "" {
		writeError(w, NewAPIError(http.StatusBadRequest, "bad_request", "missing node uid"))
		return
	}
	uri, err := s.backend.EncodeNodeURI(uid)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, uriResponse{URI: uri})
}

// --- Group handlers ---

func (s *Server) handleListGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := s.backend.ListGroups()
	if err != nil {
		writeError(w, err)
		return
	}
	if groups == nil {
		groups = []model.NodeGroup{}
	}
	writeJSON(w, http.StatusOK, groups)
}

func (s *Server) handleCreateGroup(w http.ResponseWriter, r *http.Request) {
	var req model.NodeGroupRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	group, err := s.backend.CreateGroup(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, group)
}

func (s *Server) handleUpdateGroup(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	var req model.NodeGroupRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	group, err := s.backend.UpdateGroup(id, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, group)
}

func (s *Server) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.backend.DeleteGroup(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handlePreviewGroup(w http.ResponseWriter, r *http.Request) {
	var req model.NodeGroupRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	nodes, err := s.backend.PreviewGroup(req)
	if err != nil {
		writeError(w, err)
		return
	}
	if nodes == nil {
		nodes = []model.Node{}
	}
	writeJSON(w, http.StatusOK, nodes)
}

func (s *Server) handleAutoGroup(w http.ResponseWriter, r *http.Request) {
	var req model.AutoGroupRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.backend.AutoGroup(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSelectGroupNode(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	var req selectNodeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	if err := s.backend.SelectGroupNode(id, req.NodeUID); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// --- Pool & Binding handlers ---

func (s *Server) handleListPools(w http.ResponseWriter, r *http.Request) {
	pools, err := s.backend.ListPools()
	if err != nil {
		writeError(w, err)
		return
	}
	if pools == nil {
		pools = []model.ProxyPool{}
	}
	writeJSON(w, http.StatusOK, pools)
}

func (s *Server) handleCreatePool(w http.ResponseWriter, r *http.Request) {
	var req model.ProxyPoolRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	pool, err := s.backend.CreatePool(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pool)
}

func (s *Server) handleUpdatePool(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	var req model.ProxyPoolRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	pool, err := s.backend.UpdatePool(id, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pool)
}

func (s *Server) handleDeletePool(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.backend.DeletePool(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleRebuildPool(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	bindings, err := s.backend.RebuildPool(id)
	if err != nil {
		writeError(w, err)
		return
	}
	if bindings == nil {
		bindings = []model.PortBinding{}
	}
	writeJSON(w, http.StatusOK, bindings)
}

func (s *Server) handlePreviewPool(w http.ResponseWriter, r *http.Request) {
	var req model.ProxyPoolRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.backend.PreviewPool(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStartRegionalProxies(w http.ResponseWriter, r *http.Request) {
	var req model.RegionalLaunchRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	res, err := s.backend.StartRegionalProxies(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleListPoolBindings(w http.ResponseWriter, r *http.Request) {
	poolID, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	bindings, err := s.backend.ListBindings(poolID)
	if err != nil {
		writeError(w, err)
		return
	}
	if bindings == nil {
		bindings = []model.PortBinding{}
	}
	writeJSON(w, http.StatusOK, bindings)
}

func (s *Server) handleListBindings(w http.ResponseWriter, r *http.Request) {
	poolID, err := parseOptionalInt64(r.URL.Query().Get("pool_id"), "pool_id")
	if err != nil {
		writeError(w, err)
		return
	}
	bindings, err := s.backend.ListBindings(poolID)
	if err != nil {
		writeError(w, err)
		return
	}
	if bindings == nil {
		bindings = []model.PortBinding{}
	}
	writeJSON(w, http.StatusOK, bindings)
}

func (s *Server) handleUpdateBinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	var req model.PortBindingUpdateRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	binding, err := s.backend.UpdateBinding(id, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, binding)
}

func (s *Server) handleDeleteBinding(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.backend.DeleteBinding(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

// --- Probe handler ---

func (s *Server) handleRunProbe(w http.ResponseWriter, r *http.Request) {
	var req model.ProbeRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	summary, err := s.backend.RunProbe(r.Context(), req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

// --- Export handlers ---

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	var req model.ExportRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	resp, err := s.backend.Export(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListExportTargets(w http.ResponseWriter, r *http.Request) {
	targets, err := s.backend.ListExportTargets()
	if err != nil {
		writeError(w, err)
		return
	}
	if targets == nil {
		targets = []model.ExportTarget{}
	}
	writeJSON(w, http.StatusOK, targets)
}

func (s *Server) handleCreateExportTarget(w http.ResponseWriter, r *http.Request) {
	var req model.ExportTarget
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	target, err := s.backend.CreateExportTarget(req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, target)
}

func (s *Server) handleUpdateExportTarget(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	var req model.ExportTarget
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, err)
		return
	}
	target, err := s.backend.UpdateExportTarget(id, req)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, target)
}

func (s *Server) handleDeleteExportTarget(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	if err := s.backend.DeleteExportTarget(id); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (s *Server) handleRunExportTarget(w http.ResponseWriter, r *http.Request) {
	id, err := parsePathID(r, "id")
	if err != nil {
		writeError(w, err)
		return
	}
	resp, err := s.backend.RunExportTarget(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// --- Request / Response helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	status, code, msg := classifyError(err)
	writeJSON(w, status, model.ErrorEnvelope{
		Error: model.APIError{
			Code:    code,
			Message: msg,
		},
	})
}

func decodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return NewAPIError(http.StatusBadRequest, "bad_request", "request body is required")
	}
	limited := io.LimitReader(r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(limited)
	if err := dec.Decode(dst); err != nil {
		return NewAPIError(http.StatusBadRequest, "bad_request", fmt.Sprintf("invalid JSON body: %v", err))
	}
	return nil
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	limited := io.LimitReader(r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(limited)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return NewAPIError(http.StatusBadRequest, "bad_request", fmt.Sprintf("invalid JSON body: %v", err))
	}
	return nil
}

func parsePathID(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.PathValue(name))
	if raw == "" {
		return 0, NewAPIError(http.StatusBadRequest, "bad_request", fmt.Sprintf("missing path parameter %q", name))
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, NewAPIError(http.StatusBadRequest, "bad_request", fmt.Sprintf("invalid %s %q", name, raw))
	}
	return id, nil
}

func parseOptionalInt(raw, name string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, NewAPIError(http.StatusBadRequest, "bad_request", fmt.Sprintf("invalid %s %q", name, raw))
	}
	return v, nil
}

func parseOptionalInt64(raw, name string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, NewAPIError(http.StatusBadRequest, "bad_request", fmt.Sprintf("invalid %s %q", name, raw))
	}
	return v, nil
}

func parseOptionalBool(raw, name string) (bool, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	switch raw {
	case "", "0", "false", "no":
		return false, nil
	case "1", "true", "yes":
		return true, nil
	default:
		return false, NewAPIError(http.StatusBadRequest, "bad_request", fmt.Sprintf("invalid boolean %s %q", name, raw))
	}
}
