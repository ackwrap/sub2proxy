package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
)

// mockBackend implements Backend for end-to-end HTTP/JSON round-trip testing.
type mockBackend struct {
	mu sync.Mutex

	status         model.DaemonStatus
	settings       model.Settings
	reloaded       bool
	stopped        bool
	lastBackupDest string
	logs           []model.LogEntry
	lastLogLevel   string
	lastLogKeyword string
	lastLogLimit   int
	logsCleared    bool
	conns          []model.ConnectionInfo
	closedConnID   string
	closedAllConns bool

	subs          []model.Subscription
	lastSubReq    model.SubscriptionRequest
	lastSubID     int64
	syncedSubID   int64
	syncedAll     bool
	syncHistory   []model.SyncHistory
	lastHistSubID int64
	lastHistLimit int
	uaOptions     []model.UserAgentOption

	nodes           []model.Node
	lastNodeFilter  model.NodeFilter
	lastNodeUID     string
	lastNodeUpdate  model.NodeUpdateRequest
	deletedNodeUID  string
	encodedNodeURIs map[string]string

	groups              []model.NodeGroup
	lastGroupReq        model.NodeGroupRequest
	lastGroupID         int64
	selectedGroupID     int64
	selectedGroupNodeID string
	lastAutoGroupReq    model.AutoGroupRequest

	pools             []model.ProxyPool
	lastPoolReq       model.ProxyPoolRequest
	lastPoolID        int64
	bindings          []model.PortBinding
	lastBindingsPool  int64
	lastBindingID     int64
	lastBindingUpdate model.PortBindingUpdateRequest
	deletedBindingID  int64

	lastProbeReq model.ProbeRequest
	probeHook    func(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error)

	lastExportReq model.ExportRequest
	exportTargets []model.ExportTarget
	lastTargetID  int64
	runTargetID   int64

	// Error injection for testing HTTP status classification.
	getNodeErr    error
	createPoolErr error
	reloadErr     error
}

var _ Backend = (*mockBackend)(nil)

func newMockBackend() *mockBackend {
	return &mockBackend{
		status: model.DaemonStatus{
			PID:               4242,
			Version:           "0.1.0-test",
			DataDir:           "/tmp/sub2proxy",
			UptimeSec:         123,
			CoreRunning:       true,
			CoreMode:          "embedded",
			CoreVersion:       "1.14.7",
			SubscriptionCount: 2,
			NodeCount:         15,
			AliveNodeCount:    12,
			GroupCount:        3,
			PoolCount:         2,
			BindingCount:      10,
			AliveBindingCount: 9,
			UploadRate:        1024,
			DownloadRate:      4096,
			ActiveConnections: 4,
			FeedAPIEnabled:    true,
			FeedAPIListen:     "127.0.0.1:38470",
		},
		settings: model.DefaultSettings(),
		logs: []model.LogEntry{
			{ID: 1, Time: 1700000001, Source: "app", Level: "info", Module: "daemon", Message: "started"},
			{ID: 2, Time: 1700000002, Source: "core", Level: "warn", Module: "sing-box", Message: "slow node"},
		},
		conns: []model.ConnectionInfo{
			{ID: "conn-1", Source: "127.0.0.1:50000", Destination: "example.com:443", Network: "tcp", Inbound: "mixed-10808", Chains: []string{"jp-1"}, Upload: 100, Download: 200, Start: "2026-01-01T00:00:00Z"},
		},
		subs: []model.Subscription{
			{ID: 1, Name: "main", URL: "https://example.com/sub", SourceType: "http", Enabled: true, NodeCount: 10},
		},
		syncHistory: []model.SyncHistory{
			{ID: 10, SubscriptionID: 1, StartedAt: 1700000000, FinishedAt: 1700000005, Status: "ok", ParsedCount: 10, FilteredCount: 10, AddedCount: 2},
		},
		uaOptions: []model.UserAgentOption{
			{Label: "Clash Meta", Value: "clash-meta/2.4.0", Description: "Mihomo compatible"},
		},
		nodes: []model.Node{
			{UID: "node-jp-1", SubscriptionID: 1, Name: "JP-01", Type: "vless", Server: "jp.example.com", ServerPort: 443, Enabled: true, Favorite: true, Status: "alive", LatencyMS: 42},
		},
		encodedNodeURIs: map[string]string{
			"node-jp-1": "vless://uuid@jp.example.com:443#JP-01",
		},
		groups: []model.NodeGroup{
			{ID: 1, Name: "Japan", Type: "urltest", FilterInclude: "JP", Enabled: true, MatchedCount: 1, AliveCount: 1},
		},
		pools: []model.ProxyPool{
			{ID: 1, Name: "jp-batch", Kind: "batch", SourceType: "group", SourceID: 1, Protocol: "mixed", Listen: "127.0.0.1", StartPort: 20000, Enabled: true},
		},
		bindings: []model.PortBinding{
			{ID: 101, PoolID: 1, PoolName: "jp-batch", Port: 20000, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "node-jp-1", Enabled: true},
		},
		exportTargets: []model.ExportTarget{
			{ID: 7, Name: "auto-csv", FilePath: "/tmp/proxies.csv", Format: "csv", Template: "standard", AutoSync: true, UTF8BOM: true},
		},
	}
}

func (m *mockBackend) Status() (model.DaemonStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status, nil
}

func (m *mockBackend) Reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reloadErr != nil {
		return m.reloadErr
	}
	m.reloaded = true
	return nil
}

func (m *mockBackend) RunUpdate(_ context.Context, req model.UpdateRequest) (model.UpdateStatus, error) {
	return model.UpdateStatus{Mode: req.Mode}, nil
}

func (m *mockBackend) StopDaemon() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = true
	return nil
}

func (m *mockBackend) GetSettings() (model.Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.settings, nil
}

func (m *mockBackend) SaveSettings(s model.Settings) (model.Settings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settings = s
	return m.settings, nil
}

func (m *mockBackend) BackupDB(destPath string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastBackupDest = destPath
	if destPath == "" {
		return "/tmp/backups/auto.db", nil
	}
	return destPath, nil
}

func (m *mockBackend) ListLogs(level, keyword string, limit int) ([]model.LogEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastLogLevel = level
	m.lastLogKeyword = keyword
	m.lastLogLimit = limit
	return m.logs, nil
}

func (m *mockBackend) ClearLogs() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logsCleared = true
	m.logs = nil
	return nil
}

func (m *mockBackend) ListConnections() ([]model.ConnectionInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.conns, nil
}

func (m *mockBackend) CloseConnection(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closedConnID = id
	return nil
}

func (m *mockBackend) CloseAllConnections() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closedAllConns = true
	return nil
}

func (m *mockBackend) ListSubscriptions() ([]model.Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.subs, nil
}

func (m *mockBackend) CreateSubscription(req model.SubscriptionRequest) (*model.Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastSubReq = req
	sub := model.Subscription{ID: 2, Name: req.Name, URL: req.URL, SourceType: req.SourceType, UserAgent: req.UserAgent, Enabled: true}
	return &sub, nil
}

func (m *mockBackend) UpdateSubscription(id int64, req model.SubscriptionRequest) (*model.Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastSubID = id
	m.lastSubReq = req
	sub := model.Subscription{ID: id, Name: req.Name, URL: req.URL, IncludeRegex: req.IncludeRegex, Enabled: true}
	return &sub, nil
}

func (m *mockBackend) DeleteSubscription(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastSubID = id
	return nil
}

func (m *mockBackend) SyncSubscription(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncedSubID = id
	return nil
}

func (m *mockBackend) SyncAllSubscriptions() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.syncedAll = true
	return nil
}

func (m *mockBackend) ImportManual(req model.ManualImportRequest) (*model.ManualImportResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &model.ManualImportResponse{SubscriptionID: 3, Imported: 4, Skipped: 1, Warning: "1 duplicate"}, nil
}

func (m *mockBackend) PreviewFilter(req model.FilterPreviewRequest) (*model.FilterPreviewResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return &model.FilterPreviewResponse{
		Total:    5,
		Matched:  2,
		Excluded: 3,
		Items:    []model.ParsedNode{{UID: "u1", Name: "JP-A", Type: "vless", Server: "1.2.3.4", ServerPort: 443}},
	}, nil
}

func (m *mockBackend) ListSyncHistory(subID int64, limit int) ([]model.SyncHistory, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastHistSubID = subID
	m.lastHistLimit = limit
	return m.syncHistory, nil
}

func (m *mockBackend) UserAgentOptions() []model.UserAgentOption {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.uaOptions
}

func (m *mockBackend) ListNodes(filter model.NodeFilter) ([]model.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastNodeFilter = filter
	return m.nodes, nil
}

func (m *mockBackend) GetNode(uid string) (*model.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastNodeUID = uid
	if m.getNodeErr != nil {
		return nil, m.getNodeErr
	}
	for i := range m.nodes {
		if m.nodes[i].UID == uid {
			n := m.nodes[i]
			return &n, nil
		}
	}
	return nil, sql.ErrNoRows
}

func (m *mockBackend) UpdateNode(uid string, req model.NodeUpdateRequest) (*model.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastNodeUID = uid
	m.lastNodeUpdate = req
	n := m.nodes[0]
	n.UID = uid
	if req.CustomName != nil {
		n.CustomName = *req.CustomName
		n.NameOverridden = true
	}
	if req.Enabled != nil {
		n.Enabled = *req.Enabled
	}
	if req.Favorite != nil {
		n.Favorite = *req.Favorite
	}
	return &n, nil
}

func (m *mockBackend) DeleteNode(uid string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedNodeUID = uid
	return nil
}

func (m *mockBackend) EncodeNodeURI(uid string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if uri, ok := m.encodedNodeURIs[uid]; ok {
		return uri, nil
	}
	return "", ErrNotFound
}

func (m *mockBackend) ListGroups() ([]model.NodeGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.groups, nil
}

func (m *mockBackend) CreateGroup(req model.NodeGroupRequest) (*model.NodeGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastGroupReq = req
	g := model.NodeGroup{ID: 2, Name: req.Name, Type: req.Type, FilterInclude: req.FilterInclude, Enabled: true}
	return &g, nil
}

func (m *mockBackend) UpdateGroup(id int64, req model.NodeGroupRequest) (*model.NodeGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastGroupID = id
	m.lastGroupReq = req
	g := model.NodeGroup{ID: id, Name: req.Name, Type: req.Type, FilterExclude: req.FilterExclude, Enabled: true}
	return &g, nil
}

func (m *mockBackend) DeleteGroup(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastGroupID = id
	return nil
}

func (m *mockBackend) PreviewGroup(req model.NodeGroupRequest) ([]model.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastGroupReq = req
	return m.nodes, nil
}

func (m *mockBackend) AutoGroup(req model.AutoGroupRequest) (*model.AutoGroupResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastAutoGroupReq = req
	return &model.AutoGroupResult{Created: 2, Skipped: 1, Groups: m.groups}, nil
}

func (m *mockBackend) SelectGroupNode(groupID int64, nodeUID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.selectedGroupID = groupID
	m.selectedGroupNodeID = nodeUID
	return nil
}

func (m *mockBackend) ListPools() ([]model.ProxyPool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pools, nil
}

func (m *mockBackend) CreatePool(req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.createPoolErr != nil {
		return nil, m.createPoolErr
	}
	m.lastPoolReq = req
	p := model.ProxyPool{ID: 5, Name: req.Name, Kind: req.Kind, Protocol: req.Protocol, StartPort: req.StartPort, Enabled: true}
	return &p, nil
}

func (m *mockBackend) UpdatePool(id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastPoolID = id
	m.lastPoolReq = req
	p := model.ProxyPool{ID: id, Name: req.Name, Kind: req.Kind, Protocol: req.Protocol, MaxCount: req.MaxCount}
	return &p, nil
}

func (m *mockBackend) DeletePool(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastPoolID = id
	return nil
}

func (m *mockBackend) RebuildPool(id int64) ([]model.PortBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastPoolID = id
	return m.bindings, nil
}

func (m *mockBackend) PreviewPool(req model.ProxyPoolRequest) (*model.PoolPreviewResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastPoolReq = req
	return &model.PoolPreviewResult{
		PlannedCount: 1,
		SkippedPorts: []int{20001},
		Warnings:     []string{"port 20001 busy"},
		Bindings:     m.bindings,
	}, nil
}

func (m *mockBackend) StartRegionalProxies(ctx context.Context, req model.RegionalLaunchRequest) (*model.RegionalLaunchResult, error) {
	return &model.RegionalLaunchResult{
		GroupsMatched: 2,
		PoolsCreated:  2,
		TotalBindings: 2,
		Bindings:      m.bindings,
	}, nil
}

func (m *mockBackend) ListBindings(poolID int64) ([]model.PortBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastBindingsPool = poolID
	return m.bindings, nil
}

func (m *mockBackend) UpdateBinding(id int64, req model.PortBindingUpdateRequest) (*model.PortBinding, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastBindingID = id
	m.lastBindingUpdate = req
	b := m.bindings[0]
	b.ID = id
	if req.Port != nil {
		b.Port = *req.Port
	}
	if req.Protocol != nil {
		b.Protocol = *req.Protocol
	}
	if req.Enabled != nil {
		b.Enabled = *req.Enabled
	}
	return &b, nil
}

func (m *mockBackend) DeleteBinding(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedBindingID = id
	return nil
}

func (m *mockBackend) RunProbe(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error) {
	m.mu.Lock()
	m.lastProbeReq = req
	hook := m.probeHook
	m.mu.Unlock()
	if hook != nil {
		return hook(ctx, req)
	}
	return &model.ProbeSummary{
		Mode:      req.Mode,
		Total:     2,
		Succeeded: 1,
		Failed:    1,
		Results: []model.ProbeItemResult{
			{Target: "node-jp-1", Name: "JP-01", Success: true, LatencyMS: 38, ExitIP: "1.1.1.1", ExitCountry: "JP", ExitASN: "AS13335"},
			{Target: "node-us-2", Name: "US-02", Success: false, Error: "timeout"},
		},
	}, nil
}

func (m *mockBackend) Export(req model.ExportRequest) (*model.ExportResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastExportReq = req
	return &model.ExportResponse{
		Content:   "port,protocol\n20000,mixed\n",
		FilePath:  req.FilePath,
		RowCount:  1,
		Format:    req.Format,
		Template:  req.Template,
		Generated: 1700000100,
	}, nil
}

func (m *mockBackend) ListExportTargets() ([]model.ExportTarget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.exportTargets, nil
}

func (m *mockBackend) CreateExportTarget(t model.ExportTarget) (*model.ExportTarget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t.ID = 8
	return &t, nil
}

func (m *mockBackend) UpdateExportTarget(id int64, t model.ExportTarget) (*model.ExportTarget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastTargetID = id
	t.ID = id
	return &t, nil
}

func (m *mockBackend) DeleteExportTarget(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastTargetID = id
	return nil
}

func (m *mockBackend) RunExportTarget(id int64) (*model.ExportResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runTargetID = id
	return &model.ExportResponse{
		FilePath:  "/tmp/proxies.csv",
		RowCount:  5,
		Format:    "csv",
		Template:  "standard",
		Generated: 1700000200,
	}, nil
}

func startTestServer(t *testing.T, backend Backend, token string) (*Server, *EventHub, string) {
	t.Helper()
	hub := NewEventHub()
	srv := NewServer(backend, token, hub)
	addr, err := srv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Start server failed: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, hub, addr
}

func TestServerRejectsNonLoopback(t *testing.T) {
	srv := NewServer(newMockBackend(), "secret", nil)
	for _, bad := range []string{"0.0.0.0:0", "192.168.1.10:8080", "example.com:8080"} {
		if _, err := srv.Start(bad); err == nil {
			t.Errorf("expected Start(%q) to fail for non-loopback address", bad)
		}
	}
}

func TestUnauthorizedRequests(t *testing.T) {
	mock := newMockBackend()
	_, _, addr := startTestServer(t, mock, "super-secret-token")

	t.Run("missing token returns 401", func(t *testing.T) {
		c := NewClient(addr, "")
		_, err := c.Status()
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized, got %v", err)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || apiErr.Code != "unauthorized" {
			t.Fatalf("unexpected APIError: %#v", apiErr)
		}
	})

	t.Run("wrong token returns 401", func(t *testing.T) {
		c := NewClient(addr, "wrong-token")
		if err := c.Reload(); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized, got %v", err)
		}
	})

	t.Run("query token rejected on REST endpoint", func(t *testing.T) {
		resp, err := http.Get("http://" + addr + "/api/v1/status?token=super-secret-token")
		if err != nil {
			t.Fatalf("http get failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", resp.StatusCode)
		}
		var env model.ErrorEnvelope
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			t.Fatalf("decode error envelope: %v", err)
		}
		if env.Error.Code != "unauthorized" {
			t.Fatalf("expected code unauthorized, got %q", env.Error.Code)
		}
	})

	t.Run("websocket without token rejected with 401", func(t *testing.T) {
		c := NewClient(addr, "bad-token")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, errs := c.SubscribeEvents(ctx)
		err := <-errs
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("expected ErrUnauthorized for WS, got %v", err)
		}
	})
}

func TestErrorStatusMapping(t *testing.T) {
	mock := newMockBackend()
	_, _, addr := startTestServer(t, mock, "tok")
	client := NewClient(addr, "tok")

	// 404 via sql.ErrNoRows
	if _, err := client.GetNode("non-existent"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// 409 via ErrConflict
	mock.createPoolErr = errors.Join(ErrConflict, errors.New("port 20000 already bound"))
	if _, err := client.CreatePool(model.ProxyPoolRequest{Name: "dup"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict, got %v", err)
	}
	mock.createPoolErr = nil

	// 400 via bad path id
	req, _ := http.NewRequest(http.MethodDelete, "http://"+addr+"/api/v1/subscriptions/not-a-number", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("http do failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad id, got %d", resp.StatusCode)
	}

	// 500 via generic error
	mock.reloadErr = errors.New("unexpected disk failure")
	err = client.Reload()
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected 500 APIError, got %v", err)
	}
}

func TestDiscoverClient(t *testing.T) {
	mock := newMockBackend()
	_, _, addr := startTestServer(t, mock, "discover-token")

	dir := t.TempDir()
	p, err := paths.Resolve(dir)
	if err != nil {
		t.Fatalf("paths.Resolve: %v", err)
	}
	if err := p.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}

	info := model.RuntimeInfo{
		PID:         4242,
		ControlAddr: addr,
		Token:       "discover-token",
		DataDir:     dir,
		StartedAt:   time.Now().Unix(),
		Version:     "0.1.0-test",
	}
	raw, _ := json.Marshal(info)
	if err := os.WriteFile(p.RuntimePath(), raw, 0o600); err != nil {
		t.Fatalf("write runtime info: %v", err)
	}

	client, gotInfo, err := DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient failed: %v", err)
	}
	if gotInfo.PID != 4242 || gotInfo.ControlAddr != addr {
		t.Fatalf("unexpected runtime info: %#v", gotInfo)
	}
	st, err := client.Status()
	if err != nil {
		t.Fatalf("Status via discovered client: %v", err)
	}
	if st.PID != 4242 {
		t.Fatalf("expected PID 4242, got %d", st.PID)
	}

	// Wrong token in runtime file should fail verification.
	info.Token = "stale-token"
	raw, _ = json.Marshal(info)
	_ = os.WriteFile(p.RuntimePath(), raw, 0o600)
	if _, _, err := DiscoverClient(p); err == nil {
		t.Fatal("expected DiscoverClient to fail with invalid token")
	}
}

func TestFullClientRoundTrip(t *testing.T) {
	mock := newMockBackend()
	_, _, addr := startTestServer(t, mock, "roundtrip-token")
	c := NewClient(addr, "roundtrip-token")

	// --- System / Daemon ---
	st, err := c.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !reflect.DeepEqual(st, mock.status) {
		t.Fatalf("Status mismatch: got %+v want %+v", st, mock.status)
	}

	if err := c.Reload(); err != nil || !mock.reloaded {
		t.Fatalf("Reload failed: err=%v reloaded=%v", err, mock.reloaded)
	}
	if err := c.StopDaemon(); err != nil || !mock.stopped {
		t.Fatalf("StopDaemon failed: err=%v stopped=%v", err, mock.stopped)
	}

	gotSettings, err := c.GetSettings()
	if err != nil || gotSettings.EngineMode != "embedded" {
		t.Fatalf("GetSettings: %+v, err=%v", gotSettings, err)
	}
	gotSettings.LogLevel = "debug"
	gotSettings.ExportHost = "192.168.1.50"
	savedSettings, err := c.SaveSettings(gotSettings)
	if err != nil || savedSettings.LogLevel != "debug" || savedSettings.ExportHost != "192.168.1.50" {
		t.Fatalf("SaveSettings: %+v, err=%v", savedSettings, err)
	}

	backupPath, err := c.BackupDB("/tmp/custom-backup.db")
	if err != nil || backupPath != "/tmp/custom-backup.db" {
		t.Fatalf("BackupDB: %q, err=%v", backupPath, err)
	}

	logs, err := c.ListLogs("warn", "slow", 50)
	if err != nil || len(logs) != 2 || mock.lastLogLevel != "warn" || mock.lastLogKeyword != "slow" || mock.lastLogLimit != 50 {
		t.Fatalf("ListLogs: len=%d err=%v level=%q kw=%q limit=%d", len(logs), err, mock.lastLogLevel, mock.lastLogKeyword, mock.lastLogLimit)
	}
	if err := c.ClearLogs(); err != nil || !mock.logsCleared {
		t.Fatalf("ClearLogs: err=%v cleared=%v", err, mock.logsCleared)
	}

	conns, err := c.ListConnections()
	if err != nil || len(conns) != 1 || conns[0].ID != "conn-1" {
		t.Fatalf("ListConnections: %+v, err=%v", conns, err)
	}
	if err := c.CloseConnection("conn-1"); err != nil || mock.closedConnID != "conn-1" {
		t.Fatalf("CloseConnection: err=%v id=%q", err, mock.closedConnID)
	}
	if err := c.CloseAllConnections(); err != nil || !mock.closedAllConns {
		t.Fatalf("CloseAllConnections: err=%v closedAll=%v", err, mock.closedAllConns)
	}

	// --- Subscriptions ---
	subs, err := c.ListSubscriptions()
	if err != nil || len(subs) != 1 || subs[0].Name != "main" {
		t.Fatalf("ListSubscriptions: %+v, err=%v", subs, err)
	}
	createdSub, err := c.CreateSubscription(model.SubscriptionRequest{Name: "sub2", URL: "https://sub.test", SourceType: "http", UserAgent: "clash-meta/2.4.0"})
	if err != nil || createdSub.ID != 2 || createdSub.Name != "sub2" {
		t.Fatalf("CreateSubscription: %+v, err=%v", createdSub, err)
	}
	updatedSub, err := c.UpdateSubscription(2, model.SubscriptionRequest{Name: "sub2-edited", IncludeRegex: "JP"})
	if err != nil || updatedSub.ID != 2 || updatedSub.IncludeRegex != "JP" {
		t.Fatalf("UpdateSubscription: %+v, err=%v", updatedSub, err)
	}
	if err := c.SyncSubscription(2); err != nil || mock.syncedSubID != 2 {
		t.Fatalf("SyncSubscription: err=%v synced=%d", err, mock.syncedSubID)
	}
	if err := c.SyncAllSubscriptions(); err != nil || !mock.syncedAll {
		t.Fatalf("SyncAllSubscriptions: err=%v", err)
	}
	impResp, err := c.ImportManual(model.ManualImportRequest{Name: "manual", Content: "vless://..."})
	if err != nil || impResp.Imported != 4 || impResp.SubscriptionID != 3 {
		t.Fatalf("ImportManual: %+v, err=%v", impResp, err)
	}
	prevFilter, err := c.PreviewFilter(model.FilterPreviewRequest{SubscriptionID: 1, IncludeRegex: "JP"})
	if err != nil || prevFilter.Matched != 2 || len(prevFilter.Items) != 1 {
		t.Fatalf("PreviewFilter: %+v, err=%v", prevFilter, err)
	}
	histBySub, err := c.ListSyncHistory(1, 20)
	if err != nil || len(histBySub) != 1 || mock.lastHistSubID != 1 || mock.lastHistLimit != 20 {
		t.Fatalf("ListSyncHistory(1,20): %+v err=%v sub=%d limit=%d", histBySub, err, mock.lastHistSubID, mock.lastHistLimit)
	}
	histAll, err := c.ListSyncHistory(0, 15)
	if err != nil || len(histAll) != 1 || mock.lastHistSubID != 0 || mock.lastHistLimit != 15 {
		t.Fatalf("ListSyncHistory(0,15): %+v err=%v sub=%d limit=%d", histAll, err, mock.lastHistSubID, mock.lastHistLimit)
	}
	uaOpts := c.UserAgentOptions()
	if len(uaOpts) != 1 || uaOpts[0].Value != "clash-meta/2.4.0" {
		t.Fatalf("UserAgentOptions: %+v", uaOpts)
	}
	if err := c.DeleteSubscription(2); err != nil || mock.lastSubID != 2 {
		t.Fatalf("DeleteSubscription: err=%v", err)
	}

	// --- Nodes ---
	wantFilter := model.NodeFilter{
		SubscriptionID: 1,
		GroupID:        2,
		Protocol:       "vless",
		Status:         "alive",
		Keyword:        "JP",
		EnabledOnly:    true,
		FavoriteOnly:   true,
		SortBy:         "latency",
	}
	nodes, err := c.ListNodes(wantFilter)
	if err != nil || len(nodes) != 1 || !reflect.DeepEqual(mock.lastNodeFilter, wantFilter) {
		t.Fatalf("ListNodes: len=%d err=%v gotFilter=%+v want=%+v", len(nodes), err, mock.lastNodeFilter, wantFilter)
	}
	node, err := c.GetNode("node-jp-1")
	if err != nil || node.UID != "node-jp-1" {
		t.Fatalf("GetNode: %+v, err=%v", node, err)
	}
	newName := "Tokyo-Fast"
	fav := false
	updNode, err := c.UpdateNode("node-jp-1", model.NodeUpdateRequest{CustomName: &newName, Favorite: &fav})
	if err != nil || updNode.CustomName != "Tokyo-Fast" || updNode.Favorite != false {
		t.Fatalf("UpdateNode: %+v, err=%v", updNode, err)
	}
	uri, err := c.EncodeNodeURI("node-jp-1")
	if err != nil || uri != "vless://uuid@jp.example.com:443#JP-01" {
		t.Fatalf("EncodeNodeURI: %q, err=%v", uri, err)
	}
	if err := c.DeleteNode("node-jp-1"); err != nil || mock.deletedNodeUID != "node-jp-1" {
		t.Fatalf("DeleteNode: err=%v", err)
	}

	// --- Groups ---
	groups, err := c.ListGroups()
	if err != nil || len(groups) != 1 || groups[0].Name != "Japan" {
		t.Fatalf("ListGroups: %+v, err=%v", groups, err)
	}
	createdGroup, err := c.CreateGroup(model.NodeGroupRequest{Name: "HK", Type: "urltest", FilterInclude: "HK"})
	if err != nil || createdGroup.ID != 2 || createdGroup.Name != "HK" {
		t.Fatalf("CreateGroup: %+v, err=%v", createdGroup, err)
	}
	updatedGroup, err := c.UpdateGroup(2, model.NodeGroupRequest{Name: "HK-Fast", Type: "selector", FilterExclude: "expire"})
	if err != nil || updatedGroup.ID != 2 || updatedGroup.FilterExclude != "expire" {
		t.Fatalf("UpdateGroup: %+v, err=%v", updatedGroup, err)
	}
	prevGroupNodes, err := c.PreviewGroup(model.NodeGroupRequest{FilterInclude: "JP"})
	if err != nil || len(prevGroupNodes) != 1 {
		t.Fatalf("PreviewGroup: %+v, err=%v", prevGroupNodes, err)
	}
	autoRes, err := c.AutoGroup(model.AutoGroupRequest{FilterProtocols: "vless,hy2", DryRun: true})
	if err != nil || autoRes.Created != 2 || !mock.lastAutoGroupReq.DryRun {
		t.Fatalf("AutoGroup: %+v, err=%v", autoRes, err)
	}
	if err := c.SelectGroupNode(2, "node-jp-1"); err != nil || mock.selectedGroupID != 2 || mock.selectedGroupNodeID != "node-jp-1" {
		t.Fatalf("SelectGroupNode: err=%v gid=%d uid=%q", err, mock.selectedGroupID, mock.selectedGroupNodeID)
	}
	if err := c.DeleteGroup(2); err != nil || mock.lastGroupID != 2 {
		t.Fatalf("DeleteGroup: err=%v", err)
	}

	// --- Pools & Bindings ---
	pools, err := c.ListPools()
	if err != nil || len(pools) != 1 || pools[0].Name != "jp-batch" {
		t.Fatalf("ListPools: %+v, err=%v", pools, err)
	}
	createdPool, err := c.CreatePool(model.ProxyPoolRequest{Name: "us-batch", Kind: "batch", Protocol: "socks", StartPort: 21000})
	if err != nil || createdPool.ID != 5 || createdPool.StartPort != 21000 {
		t.Fatalf("CreatePool: %+v, err=%v", createdPool, err)
	}
	updatedPool, err := c.UpdatePool(5, model.ProxyPoolRequest{Name: "us-batch", Kind: "batch", Protocol: "mixed", MaxCount: 25})
	if err != nil || updatedPool.ID != 5 || updatedPool.MaxCount != 25 {
		t.Fatalf("UpdatePool: %+v, err=%v", updatedPool, err)
	}
	rebuilt, err := c.RebuildPool(5)
	if err != nil || len(rebuilt) != 1 || mock.lastPoolID != 5 {
		t.Fatalf("RebuildPool: %+v, err=%v", rebuilt, err)
	}
	prevPool, err := c.PreviewPool(model.ProxyPoolRequest{Name: "prev", StartPort: 20000})
	if err != nil || prevPool.PlannedCount != 1 || len(prevPool.SkippedPorts) != 1 {
		t.Fatalf("PreviewPool: %+v, err=%v", prevPool, err)
	}
	allBindings, err := c.ListBindings(0)
	if err != nil || len(allBindings) != 1 || mock.lastBindingsPool != 0 {
		t.Fatalf("ListBindings(0): %+v, err=%v", allBindings, err)
	}
	poolBindings, err := c.ListBindings(1)
	if err != nil || len(poolBindings) != 1 || mock.lastBindingsPool != 1 {
		t.Fatalf("ListBindings(1): %+v, err=%v", poolBindings, err)
	}
	newPort := 20099
	newProto := "http"
	updBinding, err := c.UpdateBinding(101, model.PortBindingUpdateRequest{Port: &newPort, Protocol: &newProto})
	if err != nil || updBinding.Port != 20099 || updBinding.Protocol != "http" {
		t.Fatalf("UpdateBinding: %+v, err=%v", updBinding, err)
	}
	if err := c.DeleteBinding(101); err != nil || mock.deletedBindingID != 101 {
		t.Fatalf("DeleteBinding: err=%v", err)
	}
	if err := c.DeletePool(5); err != nil || mock.lastPoolID != 5 {
		t.Fatalf("DeletePool: err=%v", err)
	}

	// --- Probes ---
	probeSum, err := c.RunProbe(context.Background(), model.ProbeRequest{Mode: "exit_ip", PoolID: 1})
	if err != nil || probeSum.Mode != "exit_ip" || probeSum.Succeeded != 1 || len(probeSum.Results) != 2 {
		t.Fatalf("RunProbe: %+v, err=%v", probeSum, err)
	}

	// --- Exports ---
	expResp, err := c.Export(model.ExportRequest{Format: "csv", Template: "standard", AliveOnly: true, UTF8BOM: true})
	if err != nil || expResp.RowCount != 1 || expResp.Format != "csv" {
		t.Fatalf("Export: %+v, err=%v", expResp, err)
	}
	targets, err := c.ListExportTargets()
	if err != nil || len(targets) != 1 || targets[0].ID != 7 {
		t.Fatalf("ListExportTargets: %+v, err=%v", targets, err)
	}
	createdTarget, err := c.CreateExportTarget(model.ExportTarget{Name: "json-sink", FilePath: "/tmp/p.json", Format: "json"})
	if err != nil || createdTarget.ID != 8 || createdTarget.Name != "json-sink" {
		t.Fatalf("CreateExportTarget: %+v, err=%v", createdTarget, err)
	}
	updatedTarget, err := c.UpdateExportTarget(8, model.ExportTarget{Name: "json-sink-v2", FilePath: "/tmp/p2.json", Format: "json"})
	if err != nil || updatedTarget.ID != 8 || updatedTarget.Name != "json-sink-v2" {
		t.Fatalf("UpdateExportTarget: %+v, err=%v", updatedTarget, err)
	}
	runResp, err := c.RunExportTarget(8)
	if err != nil || runResp.RowCount != 5 || mock.runTargetID != 8 {
		t.Fatalf("RunExportTarget: %+v, err=%v", runResp, err)
	}
	if err := c.DeleteExportTarget(8); err != nil || mock.lastTargetID != 8 {
		t.Fatalf("DeleteExportTarget: err=%v", err)
	}
}

func TestWebSocketEventHubBroadcastAndSubscribe(t *testing.T) {
	mock := newMockBackend()
	_, hub, addr := startTestServer(t, mock, "ws-token")
	client := NewClient(addr, "ws-token")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	events1, errs1 := client.SubscribeEvents(ctx)
	events2, errs2 := client.SubscribeEvents(ctx)

	// Wait briefly until both subscribers are registered in hub.
	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := hub.ClientCount(); got != 2 {
		t.Fatalf("expected 2 WS clients, got %d", got)
	}

	hub.Broadcast("pool.updated", map[string]any{"pool_id": 1, "bindings": 12})
	hub.Broadcast("probe.progress", map[string]any{"done": 5, "total": 10})

	for idx, ch := range []<-chan model.Event{events1, events2} {
		select {
		case evt := <-ch:
			if evt.Type != "pool.updated" || evt.Time == 0 {
				t.Fatalf("client %d: unexpected first event: %+v", idx+1, evt)
			}
			m, ok := evt.Data.(map[string]any)
			if !ok || m["pool_id"] != float64(1) {
				t.Fatalf("client %d: unexpected event data: %#v", idx+1, evt.Data)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("client %d: timed out waiting for pool.updated", idx+1)
		}

		select {
		case evt := <-ch:
			if evt.Type != "probe.progress" {
				t.Fatalf("client %d: unexpected second event: %+v", idx+1, evt)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("client %d: timed out waiting for probe.progress", idx+1)
		}
	}

	// Also verify query-param token authentication works for WebSocket clients.
	qConn, _, err := websocket.DefaultDialer.Dial("ws://"+addr+"/api/v1/events?token=ws-token", nil)
	if err != nil {
		t.Fatalf("WS dial with query token failed: %v", err)
	}
	defer func() { _ = qConn.Close() }()

	// Verify slow/non-reading client does not block Broadcast even when buffer overflows.
	start := time.Now()
	for i := 0; i < wsClientBufferSize*3; i++ {
		hub.Broadcast("traffic.tick", map[string]any{"seq": i})
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Broadcast blocked on slow clients: took %v", elapsed)
	}

	// Cancel context and verify channels close cleanly without error.
	cancel()
	for {
		if _, ok := <-events1; !ok {
			break
		}
	}
	for {
		if _, ok := <-events2; !ok {
			break
		}
	}
	if err := <-errs1; err != nil {
		t.Fatalf("expected nil error on ctx cancel for client 1, got %v", err)
	}
	if err := <-errs2; err != nil {
		t.Fatalf("expected nil error on ctx cancel for client 2, got %v", err)
	}
}

func TestProbeContextCancelAndShutdown(t *testing.T) {
	mock := newMockBackend()
	canceledCh := make(chan struct{}, 1)
	mock.probeHook = func(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error) {
		<-ctx.Done()
		select {
		case canceledCh <- struct{}{}:
		default:
		}
		return nil, ctx.Err()
	}

	hub := NewEventHub()
	srv := NewServer(mock, "edge-token", hub)
	addr, err := srv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	client := NewClient(addr, "edge-token")

	// 1. Unknown route returns JSON 404 ErrorEnvelope.
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/api/v1/does-not-exist", nil)
	req.Header.Set("Authorization", "Bearer edge-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("unknown route request: %v", err)
	}
	var env model.ErrorEnvelope
	_ = json.NewDecoder(resp.Body).Decode(&env)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || env.Error.Code != "not_found" {
		t.Fatalf("expected JSON 404, got status=%d env=%+v", resp.StatusCode, env)
	}

	// 2. RunProbe propagates client context cancellation to backend.
	probeCtx, probeCancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer probeCancel()
	if _, err := client.RunProbe(probeCtx, model.ProbeRequest{Mode: "delay", All: true}); err == nil {
		t.Fatal("expected error when probe context is canceled")
	}
	select {
	case <-canceledCh:
	case <-time.After(2 * time.Second):
		t.Fatal("backend RunProbe did not observe context cancellation")
	}

	// 3. Server.Shutdown cleanly closes active WebSocket subscribers.
	wsCtx, wsCancel := context.WithCancel(context.Background())
	defer wsCancel()
	events, _ := client.SubscribeEvents(wsCtx)
	deadline := time.Now().Add(2 * time.Second)
	for hub.ClientCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}

	select {
	case _, ok := <-events:
		if ok {
			t.Fatal("expected events channel to close after server shutdown")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for WebSocket subscriber to close on Shutdown")
	}
}
