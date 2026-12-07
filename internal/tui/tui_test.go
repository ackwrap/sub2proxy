package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
)

// mockBackend implements control.Backend in memory for realistic TUI integration tests.
type mockBackend struct {
	mu            sync.Mutex
	status        model.DaemonStatus
	settings      model.Settings
	subs          []model.Subscription
	uaOptions     []model.UserAgentOption
	groups        []model.NodeGroup
	nodes         []model.Node
	pools         []model.ProxyPool
	bindings      []model.PortBinding
	logs          []model.LogEntry
	conns         []model.ConnectionInfo
	exportTargets []model.ExportTarget
	syncHistory   []model.SyncHistory

	reloaded            bool
	stopped             bool
	lastExport          model.ExportRequest
	regionalLaunchCalls int
	lastRegionalLaunch  model.RegionalLaunchRequest
}

func newMockBackend() *mockBackend {
	now := time.Now().Unix()
	return &mockBackend{
		status: model.DaemonStatus{
			PID:               12345,
			Version:           "0.1.0-test",
			CoreRunning:       true,
			CoreMode:          "embedded",
			CoreVersion:       "1.14.7",
			SubscriptionCount: 1,
			NodeCount:         3,
			AliveNodeCount:    2,
			GroupCount:        2,
			PoolCount:         1,
			BindingCount:      2,
			AliveBindingCount: 2,
			UploadRate:        10240,
			DownloadRate:      51200,
			ActiveConnections: 3,
			FeedAPIEnabled:    true,
			FeedAPIListen:     "127.0.0.1:38470",
		},
		settings: model.DefaultSettings(),
		uaOptions: []model.UserAgentOption{
			{Label: "Clash Meta", Value: "clash-meta/2.4.0"},
			{Label: "sing-box", Value: "sing-box/1.14.7"},
		},
		subs: []model.Subscription{
			{
				ID:                1,
				Name:              "机场主订阅 🇭🇰",
				URL:               "https://example.com/sub?token=secret123",
				SourceType:        "http",
				UserAgent:         "clash-meta/2.4.0",
				SyncMode:          "interval",
				CronExpr:          "6h",
				Enabled:           true,
				NodeCount:         3,
				AliveCount:        2,
				TrafficUsedBytes:  50 * 1024 * 1024 * 1024,
				TrafficTotalBytes: 200 * 1024 * 1024 * 1024,
				ExpireAt:          now + 86400*30,
				LastSyncAt:        now - 120,
				LastSyncStatus:    "ok",
			},
		},
		groups: []model.NodeGroup{
			{
				ID:             1,
				Name:           "🇭🇰 香港节点",
				Type:           "urltest",
				FilterInclude:  "HK|香港",
				Enabled:        true,
				MatchedCount:   1,
				AliveCount:     1,
				BoundPoolCount: 1,
			},
			{
				ID:            2,
				Name:          "🇯🇵 日本节点",
				Type:          "selector",
				FilterInclude: "JP|日本",
				Enabled:       true,
				MatchedCount:  1,
				AliveCount:    1,
			},
		},
		nodes: []model.Node{
			{
				UID:              "uid-hk-01",
				SubscriptionID:   1,
				SubscriptionName: "机场主订阅 🇭🇰",
				Name:             "🇭🇰 香港 01 IPLC",
				Type:             "vless",
				Server:           "hk1.example.com",
				ServerPort:       443,
				Enabled:          true,
				Favorite:         true,
				Status:           "alive",
				LatencyMS:        42,
				ExitIP:           "203.0.113.10",
				ExitCountry:      "HK",
				ExitASN:          "AS13335",
				BoundPorts:       []int{20000},
			},
			{
				UID:              "uid-jp-01",
				SubscriptionID:   1,
				SubscriptionName: "机场主订阅 🇭🇰",
				Name:             "🇯🇵 日本东京 01",
				Type:             "hysteria2",
				Server:           "jp1.example.com",
				ServerPort:       443,
				Enabled:          true,
				Status:           "alive",
				LatencyMS:        145,
				ExitIP:           "198.51.100.20",
				ExitCountry:      "JP",
				BoundPorts:       []int{20001},
			},
			{
				UID:              "uid-us-01",
				SubscriptionID:   1,
				SubscriptionName: "机场主订阅 🇭🇰",
				Name:             "🇺🇸 美国洛杉矶 01",
				Type:             "trojan",
				Server:           "us1.example.com",
				ServerPort:       443,
				Enabled:          true,
				Status:           "dead",
				LatencyMS:        0,
			},
		},
		pools: []model.ProxyPool{
			{
				ID:            1,
				Name:          "pool-asia",
				Kind:          "batch",
				SourceType:    "group",
				SourceID:      1,
				Protocol:      "mixed",
				Listen:        "127.0.0.1",
				StartPort:     20000,
				MaxCount:      10,
				AuthMode:      "random",
				SyncMode:      "dynamic",
				Enabled:       true,
				BindingCount:  2,
				AliveBindings: 2,
			},
		},
		bindings: []model.PortBinding{
			{
				ID:            1,
				PoolID:        1,
				PoolName:      "pool-asia",
				PoolKind:      "batch",
				Port:          20000,
				Protocol:      "mixed",
				Listen:        "127.0.0.1",
				TargetType:    "node",
				TargetRef:     "uid-hk-01",
				TargetName:    "🇭🇰 香港 01 IPLC",
				NodeLatencyMS: 42,
				NodeStatus:    "alive",
				Username:      "u1",
				Password:      "secretpass1",
				VerifyStatus:  "ok",
				ExitIP:        "203.0.113.10",
				ExitCountry:   "HK",
				Enabled:       true,
			},
			{
				ID:            2,
				PoolID:        1,
				PoolName:      "pool-asia",
				PoolKind:      "batch",
				Port:          20001,
				Protocol:      "socks",
				Listen:        "127.0.0.1",
				TargetType:    "node",
				TargetRef:     "uid-jp-01",
				TargetName:    "🇯🇵 日本东京 01",
				NodeLatencyMS: 145,
				NodeStatus:    "alive",
				Username:      "u2",
				Password:      "secretpass2",
				VerifyStatus:  "ok",
				ExitIP:        "198.51.100.20",
				ExitCountry:   "JP",
				Enabled:       true,
			},
		},
		logs: []model.LogEntry{
			{ID: 1, Time: now - 30, Source: "app", Level: "info", Module: "daemon", Message: "Daemon started"},
			{ID: 2, Time: now - 10, Source: "core", Level: "warn", Module: "sing-box", Message: "Outbound timeout on us1"},
		},
		conns: []model.ConnectionInfo{
			{ID: "conn-1", Inbound: "mixed-20000", Network: "tcp", Source: "127.0.0.1:54321", Destination: "api.ip.sb:443", Chains: []string{"uid-hk-01"}, Upload: 1024, Download: 4096},
		},
		exportTargets: []model.ExportTarget{
			{ID: 1, Name: "default-csv", FilePath: "proxies.csv", Format: "csv", Template: "standard", AliveOnly: true, UTF8BOM: true, AutoSync: true, LastRowCount: 2, LastExportedAt: now - 60},
		},
		syncHistory: []model.SyncHistory{
			{ID: 1, SubscriptionID: 1, StartedAt: now - 125, FinishedAt: now - 120, Status: "ok", ParsedCount: 5, FilteredCount: 3, AddedCount: 3, RemovedCount: 0},
		},
	}
}

func (b *mockBackend) Status() (model.DaemonStatus, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.status, nil
}
func (b *mockBackend) Reload() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reloaded = true
	return nil
}
func (b *mockBackend) StopDaemon() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped = true
	return nil
}
func (b *mockBackend) GetSettings() (model.Settings, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.settings, nil
}
func (b *mockBackend) SaveSettings(s model.Settings) (model.Settings, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settings = s
	b.status.FeedAPIEnabled = s.FeedAPIEnabled
	b.status.FeedAPIListen = s.FeedAPIListen
	return b.settings, nil
}
func (b *mockBackend) BackupDB(destPath string) (string, error) {
	if destPath == "" {
		return "backup-default.db", nil
	}
	return destPath, nil
}
func (b *mockBackend) ListLogs(level, keyword string, limit int) ([]model.LogEntry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []model.LogEntry
	for _, l := range b.logs {
		if level != "" && !strings.EqualFold(l.Level, level) {
			continue
		}
		if keyword != "" && !strings.Contains(strings.ToLower(l.Message), strings.ToLower(keyword)) {
			continue
		}
		out = append(out, l)
	}
	return out, nil
}
func (b *mockBackend) ClearLogs() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = nil
	return nil
}
func (b *mockBackend) ListConnections() ([]model.ConnectionInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.ConnectionInfo(nil), b.conns...), nil
}
func (b *mockBackend) CloseConnection(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []model.ConnectionInfo
	for _, c := range b.conns {
		if c.ID != id {
			out = append(out, c)
		}
	}
	b.conns = out
	return nil
}
func (b *mockBackend) CloseAllConnections() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.conns = nil
	return nil
}
func (b *mockBackend) ListSubscriptions() ([]model.Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.Subscription(nil), b.subs...), nil
}
func (b *mockBackend) CreateSubscription(req model.SubscriptionRequest) (*model.Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sub := model.Subscription{
		ID:           int64(len(b.subs) + 1),
		Name:         req.Name,
		URL:          req.URL,
		SourceType:   req.SourceType,
		UserAgent:    req.UserAgent,
		SyncMode:     req.SyncMode,
		CronExpr:     req.CronExpr,
		IncludeRegex: req.IncludeRegex,
		ExcludeRegex: req.ExcludeRegex,
		Enabled:      true,
	}
	b.subs = append(b.subs, sub)
	return &sub, nil
}
func (b *mockBackend) UpdateSubscription(id int64, req model.SubscriptionRequest) (*model.Subscription, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.subs {
		if b.subs[i].ID == id {
			b.subs[i].Name = req.Name
			b.subs[i].IncludeRegex = req.IncludeRegex
			b.subs[i].ExcludeRegex = req.ExcludeRegex
			if req.Enabled != nil {
				b.subs[i].Enabled = *req.Enabled
			}
			cp := b.subs[i]
			return &cp, nil
		}
	}
	return nil, control.ErrNotFound
}
func (b *mockBackend) DeleteSubscription(id int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []model.Subscription
	for _, s := range b.subs {
		if s.ID != id {
			out = append(out, s)
		}
	}
	b.subs = out
	return nil
}
func (b *mockBackend) SyncSubscription(id int64) error { return nil }
func (b *mockBackend) SyncAllSubscriptions() error     { return nil }
func (b *mockBackend) ImportManual(req model.ManualImportRequest) (*model.ManualImportResponse, error) {
	return &model.ManualImportResponse{SubscriptionID: 99, Imported: 2, Skipped: 0}, nil
}
func (b *mockBackend) PreviewFilter(req model.FilterPreviewRequest) (*model.FilterPreviewResponse, error) {
	return &model.FilterPreviewResponse{
		Total:    3,
		Matched:  2,
		Excluded: 1,
		Items: []model.ParsedNode{
			{Name: "🇭🇰 香港 01", Type: "vless", Server: "hk1.example.com", ServerPort: 443},
			{Name: "🇯🇵 日本 01", Type: "hysteria2", Server: "jp1.example.com", ServerPort: 443},
		},
	}, nil
}
func (b *mockBackend) ListSyncHistory(subID int64, limit int) ([]model.SyncHistory, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.SyncHistory(nil), b.syncHistory...), nil
}
func (b *mockBackend) UserAgentOptions() []model.UserAgentOption {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.UserAgentOption(nil), b.uaOptions...)
}
func (b *mockBackend) ListNodes(filter model.NodeFilter) ([]model.Node, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []model.Node
	for _, n := range b.nodes {
		if filter.Keyword != "" && !strings.Contains(strings.ToLower(n.DisplayName()), strings.ToLower(filter.Keyword)) {
			continue
		}
		if filter.Status != "" && n.Status != filter.Status {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}
func (b *mockBackend) GetNode(uid string) (*model.Node, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range b.nodes {
		if n.UID == uid {
			cp := n
			return &cp, nil
		}
	}
	return nil, control.ErrNotFound
}
func (b *mockBackend) UpdateNode(uid string, req model.NodeUpdateRequest) (*model.Node, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.nodes {
		if b.nodes[i].UID == uid {
			if req.CustomName != nil {
				b.nodes[i].CustomName = *req.CustomName
				b.nodes[i].NameOverridden = *req.CustomName != ""
			}
			if req.Enabled != nil {
				b.nodes[i].Enabled = *req.Enabled
			}
			if req.Favorite != nil {
				b.nodes[i].Favorite = *req.Favorite
			}
			cp := b.nodes[i]
			return &cp, nil
		}
	}
	return nil, control.ErrNotFound
}
func (b *mockBackend) DeleteNode(uid string) error { return nil }
func (b *mockBackend) EncodeNodeURI(uid string) (string, error) {
	return "vless://uuid@hk1.example.com:443#HK01", nil
}
func (b *mockBackend) ListGroups() ([]model.NodeGroup, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.NodeGroup(nil), b.groups...), nil
}
func (b *mockBackend) CreateGroup(req model.NodeGroupRequest) (*model.NodeGroup, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	g := model.NodeGroup{ID: int64(len(b.groups) + 1), Name: req.Name, Type: req.Type, Enabled: true, MatchedCount: 2}
	b.groups = append(b.groups, g)
	return &g, nil
}
func (b *mockBackend) UpdateGroup(id int64, req model.NodeGroupRequest) (*model.NodeGroup, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.groups {
		if b.groups[i].ID == id {
			b.groups[i].Name = req.Name
			cp := b.groups[i]
			return &cp, nil
		}
	}
	return nil, control.ErrNotFound
}
func (b *mockBackend) DeleteGroup(id int64) error { return nil }
func (b *mockBackend) PreviewGroup(req model.NodeGroupRequest) ([]model.Node, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.Node(nil), b.nodes[:2]...), nil
}
func (b *mockBackend) AutoGroup(req model.AutoGroupRequest) (*model.AutoGroupResult, error) {
	return &model.AutoGroupResult{
		Created: 2,
		Skipped: 1,
		Groups: []model.NodeGroup{
			{Name: "🇸🇬 新加坡节点", Type: "urltest", MatchedCount: 3},
			{Name: "🇺🇸 美国节点", Type: "urltest", MatchedCount: 4},
		},
	}, nil
}
func (b *mockBackend) SelectGroupNode(groupID int64, nodeUID string) error { return nil }
func (b *mockBackend) ListPools() ([]model.ProxyPool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.ProxyPool(nil), b.pools...), nil
}
func (b *mockBackend) CreatePool(req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := model.ProxyPool{ID: int64(len(b.pools) + 1), Name: req.Name, Kind: req.Kind, Protocol: req.Protocol, Listen: req.Listen, Enabled: true, BindingCount: 2}
	b.pools = append(b.pools, p)
	return &p, nil
}
func (b *mockBackend) UpdatePool(id int64, req model.ProxyPoolRequest) (*model.ProxyPool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.pools {
		if b.pools[i].ID == id {
			b.pools[i].Name = req.Name
			cp := b.pools[i]
			return &cp, nil
		}
	}
	return nil, control.ErrNotFound
}
func (b *mockBackend) DeletePool(id int64) error { return nil }
func (b *mockBackend) RebuildPool(id int64) ([]model.PortBinding, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.PortBinding(nil), b.bindings...), nil
}
func (b *mockBackend) PreviewPool(req model.ProxyPoolRequest) (*model.PoolPreviewResult, error) {
	return &model.PoolPreviewResult{
		PlannedCount: 2,
		SkippedPorts: []int{20000},
		Warnings:     []string{"Port 20000 busy, shifted to 20001"},
		Bindings: []model.PortBinding{
			{Listen: "127.0.0.1", Port: 20001, Protocol: req.Protocol, TargetName: "🇭🇰 香港 01"},
		},
	}, nil
}
func (b *mockBackend) StartRegionalProxies(ctx context.Context, req model.RegionalLaunchRequest) (*model.RegionalLaunchResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.regionalLaunchCalls++
	b.lastRegionalLaunch = req
	proto := req.Protocol
	if proto == "" {
		proto = "mixed"
	}
	listen := req.Listen
	if listen == "" {
		listen = "127.0.0.1"
	}
	startPort := req.StartPort
	if startPort <= 0 {
		startPort = 20000
	}
	return &model.RegionalLaunchResult{
		SyncedSubscriptions: 1,
		GroupsCreated:       2,
		GroupsMatched:       3,
		PoolsCreated:        2,
		PoolsUpdated:        1,
		TotalBindings:       3,
		ExportedPath:        req.ExportCSVPath,
		Bindings: []model.PortBinding{
			{ID: 101, Port: startPort, Protocol: proto, Listen: listen, TargetType: "group", TargetName: "🇭🇰 香港节点", Enabled: true},
			{ID: 102, Port: startPort + 1, Protocol: proto, Listen: listen, TargetType: "group", TargetName: "🇯🇵 日本节点", Enabled: true},
			{ID: 103, Port: startPort + 2, Protocol: proto, Listen: listen, TargetType: "group", TargetName: "自动选择", Enabled: true},
		},
	}, nil
}
func (b *mockBackend) ListBindings(poolID int64) ([]model.PortBinding, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.PortBinding(nil), b.bindings...), nil
}
func (b *mockBackend) UpdateBinding(id int64, req model.PortBindingUpdateRequest) (*model.PortBinding, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.bindings {
		if b.bindings[i].ID == id {
			if req.Port != nil {
				b.bindings[i].Port = *req.Port
			}
			cp := b.bindings[i]
			return &cp, nil
		}
	}
	return nil, control.ErrNotFound
}
func (b *mockBackend) DeleteBinding(id int64) error { return nil }
func (b *mockBackend) RunProbe(ctx context.Context, req model.ProbeRequest) (*model.ProbeSummary, error) {
	return &model.ProbeSummary{Mode: req.Mode, Total: 2, Succeeded: 2, Failed: 0}, nil
}
func (b *mockBackend) Export(req model.ExportRequest) (*model.ExportResponse, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastExport = req
	return &model.ExportResponse{
		FilePath:  req.FilePath,
		RowCount:  2,
		Format:    req.Format,
		Template:  req.Template,
		Generated: time.Now().Unix(),
	}, nil
}
func (b *mockBackend) ListExportTargets() ([]model.ExportTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]model.ExportTarget(nil), b.exportTargets...), nil
}
func (b *mockBackend) CreateExportTarget(t model.ExportTarget) (*model.ExportTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t.ID = int64(len(b.exportTargets) + 1)
	b.exportTargets = append(b.exportTargets, t)
	return &t, nil
}
func (b *mockBackend) UpdateExportTarget(id int64, t model.ExportTarget) (*model.ExportTarget, error) {
	return &t, nil
}
func (b *mockBackend) DeleteExportTarget(id int64) error { return nil }
func (b *mockBackend) RunExportTarget(id int64) (*model.ExportResponse, error) {
	return &model.ExportResponse{FilePath: "proxies.csv", RowCount: 2, Format: "csv", Template: "standard"}, nil
}

// startTestServer spins up a real loopback control.Server + Client pair.
func startTestServer(t *testing.T) (*mockBackend, *control.Server, *control.Client) {
	t.Helper()
	mb := newMockBackend()
	hub := control.NewEventHub()
	srv := control.NewServer(mb, "test-token-123", hub)
	addr, err := srv.Start("127.0.0.1:0")
	if err != nil {
		t.Fatalf("start control server: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	cli := control.NewClient(addr, "test-token-123")
	return mb, srv, cli
}

// execCmd recursively executes a tea.Cmd (unwrapping tea.BatchMsg), ignoring ws wait loops.
func execCmd(m *AppModel, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if msg == nil {
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			execCmd(m, sub)
		}
		return
	}
	// Do not block inside waitForEventCmd during synchronous tests
	if _, ok := msg.(wsConnectedMsg); ok {
		m.Update(msg)
		return
	}
	_, next := m.Update(msg)
	if next != nil {
		// Prevent infinite recursion on timers/WS loops
		switch msg.(type) {
		case toastTickMsg:
			return
		}
		// Run one hop for non-timer actions
		_ = next
	}
}

func sendKey(m *AppModel, key string) tea.Cmd {
	var msg tea.KeyMsg
	switch key {
	case "enter":
		msg = tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	case "tab":
		msg = tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		msg = tea.KeyMsg{Type: tea.KeyShiftTab}
	case "ctrl+p":
		msg = tea.KeyMsg{Type: tea.KeyCtrlP}
	case "ctrl+s":
		msg = tea.KeyMsg{Type: tea.KeyCtrlS}
	case "ctrl+a":
		msg = tea.KeyMsg{Type: tea.KeyCtrlA}
	case "ctrl+c":
		msg = tea.KeyMsg{Type: tea.KeyCtrlC}
	case "f2":
		msg = tea.KeyMsg{Type: tea.KeyF2}
	case "up":
		msg = tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		msg = tea.KeyMsg{Type: tea.KeyDown}
	case "left":
		msg = tea.KeyMsg{Type: tea.KeyLeft}
	case "right":
		msg = tea.KeyMsg{Type: tea.KeyRight}
	case " ":
		msg = tea.KeyMsg{Type: tea.KeySpace}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	}
	_, cmd := m.Update(msg)
	return cmd
}

func TestInitLoadAndRenderAllTabsAtMultipleSizes(t *testing.T) {
	_, _, cli := startTestServer(t)
	m := NewModel(Options{Client: cli, DataDir: t.TempDir()})
	defer m.Close()

	// Execute Init batch to load all data from the live mock control server
	execCmd(m, m.Init())

	if !m.status.CoreRunning || m.status.CoreVersion != "1.14.7" {
		t.Fatalf("expected core status loaded, got %+v", m.status)
	}
	if len(m.subs) != 1 || len(m.groups) != 2 || len(m.nodes) != 3 || len(m.pools) != 1 || len(m.bindings) != 2 {
		t.Fatalf("expected all resources loaded: subs=%d groups=%d nodes=%d pools=%d bindings=%d",
			len(m.subs), len(m.groups), len(m.nodes), len(m.pools), len(m.bindings))
	}

	sizes := []struct{ w, h int }{
		{80, 24},
		{140, 40},
	}
	tabKeys := []struct {
		key string
		id  TabID
		sub string
	}{
		{"1", TabSubs, "Subs"},
		{"2", TabGroups, "Groups"},
		{"3", TabNodes, "Nodes"},
		{"4", TabProxies, "Proxies"},
		{"5", TabSystem, "Logs"},
	}

	for _, sz := range sizes {
		m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		for _, tk := range tabKeys {
			cmd := sendKey(m, tk.key)
			execCmd(m, cmd)
			if m.ActiveTab() != tk.id {
				t.Fatalf("size %dx%d: expected active tab %d, got %d", sz.w, sz.h, tk.id, m.ActiveTab())
			}
			view := m.View()
			if strings.TrimSpace(view) == "" {
				t.Fatalf("size %dx%d tab %s rendered empty view", sz.w, sz.h, tk.sub)
			}
			if !strings.Contains(view, "sub2proxy") {
				t.Fatalf("size %dx%d tab %s missing header brand", sz.w, sz.h, tk.sub)
			}
		}

		// Also verify System sub-tabs (Logs, Connections, Settings) and Nodes Detail Drawer render cleanly
		sendKey(m, "5")
		for subIdx := 0; subIdx < 3; subIdx++ {
			v := m.View()
			if strings.TrimSpace(v) == "" {
				t.Fatalf("size %dx%d system subtab %d empty", sz.w, sz.h, subIdx)
			}
			sendKey(m, "]")
		}
		sendKey(m, "3")
		sendKey(m, "enter") // open detail drawer
		if v := m.View(); !strings.Contains(v, "Node Detail") && sz.w >= 78 {
			t.Fatalf("size %dx%d expected Node Detail drawer", sz.w, sz.h)
		}
		sendKey(m, "enter") // close detail drawer
	}

	// Verify mouse click switches tabs accurately
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	_ = m.View() // populates tabRegions
	if len(m.tabRegions) != 5 {
		t.Fatalf("expected 5 tabRegions, got %d", len(m.tabRegions))
	}
	target := m.tabRegions[TabProxies]
	m.Update(tea.MouseMsg{X: target.start + 1, Y: 2, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
	if m.ActiveTab() != TabProxies {
		t.Fatalf("expected mouse click to switch to TabProxies, got %v", m.ActiveTab())
	}
}

func TestModalsWorkflowsAndPreviews(t *testing.T) {
	mb, _, cli := startTestServer(t)
	m := NewModel(Options{Client: cli, DataDir: t.TempDir()})
	defer m.Close()
	execCmd(m, m.Init())
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})

	// 1. Add Subscription modal
	sendKey(m, "1")
	sendKey(m, "a")
	if m.formModal == nil || m.formModal.ID != "sub.add" {
		t.Fatalf("expected sub.add modal open")
	}
	if !strings.Contains(m.View(), "Add Subscription") {
		t.Fatalf("expected Add Subscription modal in View")
	}
	sendKey(m, "esc")
	if m.HasActiveModal() {
		t.Fatalf("expected modal closed after Esc")
	}

	// 2. Filter Preview modal + F2 live preview
	sendKey(m, "f")
	if m.formModal == nil || m.formModal.ID != "sub.filter" {
		t.Fatalf("expected sub.filter modal open")
	}
	execCmd(m, sendKey(m, "f2"))
	if len(m.formModal.PreviewLines) == 0 || !strings.Contains(m.formModal.PreviewLines[0], "Matched: 2") {
		t.Fatalf("expected filter preview populated, got %+v", m.formModal.PreviewLines)
	}
	sendKey(m, "esc")

	// 3. Sync History modal
	execCmd(m, sendKey(m, "h"))
	if m.viewerModal == nil || !strings.Contains(m.View(), "Sync History") {
		t.Fatalf("expected Sync History viewer modal")
	}
	sendKey(m, "esc")

	// 4. Groups: AutoGroup Wizard + F2 dry-run preview
	sendKey(m, "2")
	sendKey(m, "A")
	if m.formModal == nil || m.formModal.ID != "group.auto" {
		t.Fatalf("expected group.auto modal open")
	}
	execCmd(m, sendKey(m, "f2"))
	if len(m.formModal.PreviewLines) == 0 || !strings.Contains(m.formModal.PreviewLines[0], "would create 2") {
		t.Fatalf("expected AutoGroup dry-run preview, got %+v", m.formModal.PreviewLines)
	}
	sendKey(m, "esc")

	// 5. Proxies: Batch Pool Wizard + F2 live PreviewPool
	sendKey(m, "4")
	sendKey(m, "b")
	if m.formModal == nil || m.formModal.ID != "pool.batch" {
		t.Fatalf("expected pool.batch modal open")
	}
	execCmd(m, sendKey(m, "f2"))
	if len(m.formModal.PreviewLines) == 0 || !strings.Contains(m.formModal.PreviewLines[0], "Planned Bindings: 2") {
		t.Fatalf("expected PoolPreviewResult in preview pane, got %+v", m.formModal.PreviewLines)
	}
	if !strings.Contains(m.View(), "Skipped busy ports") {
		t.Fatalf("expected skipped busy ports warning rendered in modal")
	}
	sendKey(m, "esc")

	// 6. Visual Export modal + submit with Save Auto-Export
	sendKey(m, "x")
	if m.formModal == nil || m.formModal.ID != "export.visual" {
		t.Fatalf("expected export.visual modal open")
	}
	m.formModal.Field("save_auto").BoolValue = true
	execCmd(m, sendKey(m, "ctrl+s"))
	if m.formModal != nil {
		t.Fatalf("expected export modal closed after submit, err=%s", m.formModal.ErrorMsg)
	}
	mb.mu.Lock()
	exportedFmt := mb.lastExport.Format
	targetCount := len(mb.exportTargets)
	mb.mu.Unlock()
	if exportedFmt != "csv" || targetCount != 2 {
		t.Fatalf("expected csv export and saved auto-export target, got fmt=%q targets=%d", exportedFmt, targetCount)
	}

	// 7. Command Palette (Ctrl+P) + fuzzy filter + execute
	sendKey(m, "ctrl+p")
	if m.paletteModal == nil {
		t.Fatalf("expected Command Palette open")
	}
	if !strings.Contains(m.View(), "Command Palette") {
		t.Fatalf("expected Command Palette rendered")
	}
	for _, ch := range "reload" {
		sendKey(m, string(ch))
	}
	execCmd(m, sendKey(m, "enter"))
	if m.paletteModal != nil {
		t.Fatalf("expected palette closed after Enter")
	}
	mb.mu.Lock()
	reloaded := mb.reloaded
	mb.mu.Unlock()
	if !reloaded {
		t.Fatalf("expected Command Palette 'reload' to call Backend.Reload()")
	}

	// 8. Help Overlay (?)
	sendKey(m, "?")
	if m.viewerModal == nil || !strings.Contains(m.View(), "Keyboard Shortcuts") {
		t.Fatalf("expected Help overlay rendered")
	}
	sendKey(m, "esc")

	// 9. Settings security warning when setting 0.0.0.0 with auth=none
	sendKey(m, "5")
	sendKey(m, "]")
	sendKey(m, "]") // Settings sub-tab
	sendKey(m, "e")
	if m.formModal == nil || m.formModal.ID != "settings.edit" {
		t.Fatalf("expected settings.edit modal open")
	}
	m.formModal.Field("default_listen").Value = "0.0.0.0"
	m.formModal.Field("default_auth_mode").Value = "none"
	m.formModal.Field("default_auth_mode").OptionIndex = 0
	sendKey(m, "ctrl+s")
	if m.confirmModal == nil || m.confirmModal.ID != "settings.listen_warn" {
		t.Fatalf("expected 0.0.0.0 without auth security warning confirm modal")
	}
	sendKey(m, "esc")

	// 10. Quit Confirmation modal (q) -> [d] Detach vs [s] Stop Daemon
	sendKey(m, "q")
	if m.choiceModal == nil || m.choiceModal.ID != "app.quit" {
		t.Fatalf("expected Quit confirmation choice modal")
	}
	if !strings.Contains(m.View(), "Detach") || !strings.Contains(m.View(), "Stop Daemon") {
		t.Fatalf("expected Detach & Stop Daemon options in Quit modal")
	}
	sendKey(m, "esc")
	if m.choiceModal != nil {
		t.Fatalf("expected Quit modal closed on Esc")
	}
	sendKey(m, "q")
	execCmd(m, sendKey(m, "s"))
	mb.mu.Lock()
	stopped := mb.stopped
	mb.mu.Unlock()
	if !stopped {
		t.Fatalf("expected Stop Daemon option [s] to invoke Backend.StopDaemon()")
	}
}

func TestWebSocketLiveEventUpdates(t *testing.T) {
	_, srv, cli := startTestServer(t)
	m := NewModel(Options{Client: cli, DataDir: t.TempDir()})
	defer m.Close()

	// Connect real WebSocket stream to control.Server's EventHub
	wsMsg := m.connectWSCmd()()
	m.Update(wsMsg)
	if !m.wsConnected {
		t.Fatalf("expected wsConnected=true")
	}

	// Wait briefly until server registers the WebSocket subscriber
	deadline := time.Now().Add(2 * time.Second)
	for srv.Hub().ClientCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if srv.Hub().ClientCount() == 0 {
		t.Fatalf("expected EventHub to have at least 1 connected WebSocket client")
	}

	// Broadcast live events
	srv.Hub().Broadcast("traffic.tick", map[string]any{
		"upload_rate":        98765,
		"download_rate":      543210,
		"active_connections": 7,
	})
	srv.Hub().Broadcast("probe.progress", map[string]any{
		"mode":      "delay",
		"completed": 4,
		"total":     10,
		"succeeded": 3,
		"failed":    1,
		"current":   "🇭🇰 香港 01",
	})
	srv.Hub().Broadcast("export.done", map[string]any{
		"file_path": "/tmp/live-proxies.csv",
	})
	srv.Hub().Broadcast("log.entry", model.LogEntry{
		ID:      100,
		Level:   "info",
		Source:  "core",
		Module:  "inbound",
		Message: "Live WS log test",
	})

	// Pump 4 events from the live WebSocket channel into AppModel.Update
	for i := 0; i < 4; i++ {
		select {
		case evt, ok := <-m.wsEvents:
			if !ok {
				t.Fatalf("wsEvents channel closed unexpectedly at event %d", i)
			}
			m.Update(wsEventMsg{event: evt})
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for WebSocket event %d", i)
		}
	}

	if m.status.UploadRate != 98765 || m.status.DownloadRate != 543210 || m.status.ActiveConnections != 7 {
		t.Fatalf("expected traffic.tick applied, got up=%d down=%d conns=%d",
			m.status.UploadRate, m.status.DownloadRate, m.status.ActiveConnections)
	}
	if !m.progress.Active || m.progress.Completed != 4 || m.progress.Total != 10 {
		t.Fatalf("expected probe.progress applied, got %+v", m.progress)
	}
	if m.status.LastExportPath != "/tmp/live-proxies.csv" {
		t.Fatalf("expected export.done applied, got %q", m.status.LastExportPath)
	}
	foundLog := false
	for _, l := range m.logs {
		if l.Message == "Live WS log test" {
			foundLog = true
			break
		}
	}
	if !foundLog {
		t.Fatalf("expected live log.entry appended to AppModel.logs")
	}
}

func TestRunewidthSafeAlignment(t *testing.T) {
	samples := []string{
		"🇭🇰 香港高速节点 IPLC-01",
		"🇯🇵 日本东京 10Gbps 专线",
		"🇺🇸 美国洛杉矶 GIA",
		"plain-ascii-node-name",
	}
	for _, s := range samples {
		padded := PadRight(s, 14)
		w := DisplayWidth(padded)
		if w > 14 {
			t.Fatalf("PadRight(%q, 14) exceeded cell width: got %d (%q)", s, w, padded)
		}
		trunc := Truncate(s, 10)
		if DisplayWidth(trunc) > 10 {
			t.Fatalf("Truncate(%q, 10) exceeded cell width: got %d (%q)", s, DisplayWidth(trunc), trunc)
		}
	}
	if got := RedactURL("https://user:pass@sub.example.com/api/v1/subscribe?token=abc"); strings.Contains(got, "abc") || strings.Contains(got, "pass") {
		t.Fatalf("RedactURL leaked secrets: %s", got)
	}
	if got := FormatBoundPorts([]int{20000, 20001, 20002, 20003}); got != ":20000,:20001,:20002,+1" {
		t.Fatalf("unexpected FormatBoundPorts: %s", got)
	}
	_ = fmt.Sprintf("ok")
}

func TestDefaultEnglishAndChineseLanguageToggle(t *testing.T) {
	mb, _, cli := startTestServer(t)
	m := NewModel(Options{Client: cli, DataDir: t.TempDir()})
	defer m.Close()

	execCmd(m, m.Init())
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	// 1. Default language must be English ("en")
	if m.isZH() {
		t.Fatalf("expected default language to be English, got %q", m.settings.Language)
	}
	enView := m.View()
	for _, want := range []string{"CORE:", "RUNNING", "PORTS:", "CONNS:", "AUTO-EXPORT:", "FEED:", "Subs", "Groups", "Nodes", "Proxies", "Logs & Settings"} {
		if !strings.Contains(enView, want) {
			t.Fatalf("expected default English view to contain %q", want)
		}
	}

	// 2. Navigate to [5] Logs & Settings -> Settings sub-tab and verify Language is row 0
	execCmd(m, sendKey(m, "5"))
	sendKey(m, "]")
	sendKey(m, "]")
	rows := m.settingsRows()
	if len(rows) == 0 || rows[0].key != "language" {
		t.Fatalf("expected first Settings row to be 'language', got %+v", rows)
	}

	// Press Enter on Language row to toggle en -> zh and persist via SaveSettings
	execCmd(m, sendKey(m, "enter"))
	if !m.isZH() {
		t.Fatalf("expected language switched to zh immediately, got %q", m.settings.Language)
	}
	mb.mu.Lock()
	savedLang := mb.settings.Language
	mb.mu.Unlock()
	if savedLang != "zh" {
		t.Fatalf("expected SaveSettings persisted language='zh', got %q", savedLang)
	}

	// 3. Verify Chinese tabs, headers, Settings, Help overlay, and Quit modal render cleanly at 80x24 and 140x40
	sizes := []struct{ w, h int }{
		{80, 24},
		{140, 40},
	}
	for _, sz := range sizes {
		m.Update(tea.WindowSizeMsg{Width: sz.w, Height: sz.h})
		for _, k := range []string{"1", "2", "3", "4", "5"} {
			execCmd(m, sendKey(m, k))
			v := m.View()
			if strings.TrimSpace(v) == "" {
				t.Fatalf("zh size %dx%d tab %s rendered empty", sz.w, sz.h, k)
			}
			for _, want := range []string{"核心:", "运行中", "订阅", "分组", "节点", "代理池", "日志与设置"} {
				if !strings.Contains(v, want) {
					t.Fatalf("zh size %dx%d tab %s missing %q", sz.w, sz.h, k, want)
				}
			}
		}

		// Settings view in Chinese
		sendKey(m, "5")
		m.systemSubTab = 2
		sv := m.View()
		if !strings.Contains(sv, "界面语言") || !strings.Contains(sv, "设置与自动导出") {
			t.Fatalf("zh size %dx%d Settings view missing Chinese labels", sz.w, sz.h)
		}

		// Help overlay in Chinese
		sendKey(m, "?")
		hv := m.View()
		if m.viewerModal == nil || !strings.Contains(hv, "快捷键与使用指南") {
			t.Fatalf("zh size %dx%d Help overlay missing Chinese title", sz.w, sz.h)
		}
		sendKey(m, "esc")

		// Quit confirmation modal in Chinese
		sendKey(m, "q")
		qv := m.View()
		if m.choiceModal == nil || !strings.Contains(qv, "分离退出") || !strings.Contains(qv, "停止守护进程并退出") {
			t.Fatalf("zh size %dx%d Quit modal missing Chinese options", sz.w, sz.h)
		}
		sendKey(m, "esc")
	}

	// 4. Toggle back to English via Command Palette (Ctrl+P)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})
	sendKey(m, "ctrl+p")
	if m.paletteModal == nil {
		t.Fatalf("expected Command Palette open")
	}
	if !strings.Contains(m.View(), "命令面板") || !strings.Contains(m.View(), "Switch Language (EN / 中文)") {
		t.Fatalf("expected Chinese Command Palette with Switch Language action")
	}
	// First item is Switch Language -> Enter toggles zh -> en
	execCmd(m, sendKey(m, "enter"))
	if m.isZH() {
		t.Fatalf("expected Command Palette toggle back to English, got %q", m.settings.Language)
	}
	mb.mu.Lock()
	savedLang = mb.settings.Language
	mb.mu.Unlock()
	if savedLang != "en" {
		t.Fatalf("expected SaveSettings persisted language='en', got %q", savedLang)
	}
	if !strings.Contains(m.View(), "Logs & Settings") {
		t.Fatalf("expected English tab bar restored immediately")
	}
}

func TestMultiPoolNextFreePortAndScopeToggle(t *testing.T) {
	mb, _, cli := startTestServer(t)

	// Populate multiple simultaneous pools & bindings:
	// Pool #1 (batch): ports 20000..20004
	// Pool #2 (group_gateway): port 10808
	// Pool #3 (pinned): port 10888
	mb.mu.Lock()
	mb.pools = []model.ProxyPool{
		{ID: 1, Name: "pool-asia", Kind: "batch", SourceType: "group", SourceID: 1, Protocol: "mixed", Listen: "127.0.0.1", StartPort: 20000, MaxCount: 10, SyncMode: "dynamic", Enabled: true, BindingCount: 5, AliveBindings: 5},
		{ID: 2, Name: "gw-hk", Kind: "group_gateway", SourceType: "group", SourceID: 1, Protocol: "mixed", Listen: "127.0.0.1", FixedPort: 10808, SyncMode: "dynamic", Enabled: true, BindingCount: 1, AliveBindings: 1},
		{ID: 3, Name: "pin-jp", Kind: "pinned", SourceType: "manual", NodeUID: "uid-jp-01", Protocol: "mixed", Listen: "127.0.0.1", FixedPort: 10888, SyncMode: "snapshot", Enabled: true, BindingCount: 1, AliveBindings: 1},
	}
	mb.bindings = []model.PortBinding{
		{ID: 1, PoolID: 1, PoolName: "pool-asia", PoolKind: "batch", Port: 20000, Protocol: "mixed", Listen: "127.0.0.1", TargetName: "HK-01", Enabled: true},
		{ID: 2, PoolID: 1, PoolName: "pool-asia", PoolKind: "batch", Port: 20001, Protocol: "mixed", Listen: "127.0.0.1", TargetName: "HK-02", Enabled: true},
		{ID: 3, PoolID: 1, PoolName: "pool-asia", PoolKind: "batch", Port: 20002, Protocol: "mixed", Listen: "127.0.0.1", TargetName: "JP-01", Enabled: true},
		{ID: 4, PoolID: 1, PoolName: "pool-asia", PoolKind: "batch", Port: 20003, Protocol: "mixed", Listen: "127.0.0.1", TargetName: "SG-01", Enabled: true},
		{ID: 5, PoolID: 1, PoolName: "pool-asia", PoolKind: "batch", Port: 20004, Protocol: "mixed", Listen: "127.0.0.1", TargetName: "US-01", Enabled: true},
		{ID: 6, PoolID: 2, PoolName: "gw-hk", PoolKind: "group_gateway", Port: 10808, Protocol: "mixed", Listen: "127.0.0.1", TargetName: "🇭🇰 香港节点", Enabled: true},
		{ID: 7, PoolID: 3, PoolName: "pin-jp", PoolKind: "pinned", Port: 10888, Protocol: "mixed", Listen: "127.0.0.1", TargetName: "🇯🇵 日本东京 01", Enabled: true},
	}
	mb.mu.Unlock()

	m := NewModel(Options{Client: cli, DataDir: t.TempDir()})
	defer m.Close()
	execCmd(m, m.Init())
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	// 1. Verify nextFreePort skips all already-bound ports
	if got := m.nextFreePort(20000); got != 20005 {
		t.Fatalf("expected nextFreePort(20000)=20005, got %d", got)
	}
	if got := m.nextFreePort(10808); got != 10809 {
		t.Fatalf("expected nextFreePort(10808)=10809, got %d", got)
	}
	if got := m.nextFreePort(10888); got != 10889 {
		t.Fatalf("expected nextFreePort(10888)=10889, got %d", got)
	}

	// 2. Verify uniquePoolName avoids collisions
	if got := m.uniquePoolName("pool-asia"); got != "pool-asia-2" {
		t.Fatalf("expected uniquePoolName('pool-asia')='pool-asia-2', got %q", got)
	}
	if got := m.uniquePoolName("fresh-pool"); got != "fresh-pool" {
		t.Fatalf("expected uniquePoolName('fresh-pool')='fresh-pool', got %q", got)
	}

	// 3. Verify [b] Batch Pool Wizard, [g] Group Gateway, [a] Pinned Port auto-fill free ports & mixed protocol
	execCmd(m, sendKey(m, "4"))

	sendKey(m, "b")
	if m.formModal == nil || m.formModal.ID != "pool.batch" {
		t.Fatalf("expected pool.batch modal open")
	}
	if got := m.formModal.String("start_port"); got != "20005" {
		t.Fatalf("expected Batch Pool Wizard start_port='20005', got %q", got)
	}
	if got := m.formModal.String("protocol"); got != "mixed" {
		t.Fatalf("expected Batch Pool Wizard protocol='mixed', got %q", got)
	}
	sendKey(m, "esc")

	sendKey(m, "g")
	if m.formModal == nil || m.formModal.ID != "pool.gateway" {
		t.Fatalf("expected pool.gateway modal open")
	}
	if got := m.formModal.String("fixed_port"); got != "10809" {
		t.Fatalf("expected Group Gateway fixed_port='10809', got %q", got)
	}
	if got := m.formModal.String("protocol"); got != "mixed" {
		t.Fatalf("expected Group Gateway protocol='mixed', got %q", got)
	}
	sendKey(m, "esc")

	sendKey(m, "a")
	if m.formModal == nil || m.formModal.ID != "pool.pin" {
		t.Fatalf("expected pool.pin modal open")
	}
	if got := m.formModal.String("fixed_port"); got != "10889" {
		t.Fatalf("expected Pinned Port fixed_port='10889', got %q", got)
	}
	if got := m.formModal.String("protocol"); got != "mixed" {
		t.Fatalf("expected Pinned Port protocol='mixed', got %q", got)
	}
	sendKey(m, "esc")

	// 4. Verify [4] Proxies Bindings scope toggle (`f`): default is All Pools (7 bindings)
	if m.proxyScopeSelected {
		t.Fatalf("expected default proxyScopeSelected=false (All Pools)")
	}
	if len(m.visibleBindings()) != 7 {
		t.Fatalf("expected 7 visible bindings in All Pools mode, got %d", len(m.visibleBindings()))
	}
	allView := m.View()
	if !strings.Contains(allView, "Scope:All Pools") || !strings.Contains(allView, "10808") || !strings.Contains(allView, "10888") {
		t.Fatalf("expected All Pools view to show Scope:All Pools and concurrent pool ports")
	}

	// Press `f` -> Selected Pool Only (Pool #1: 5 bindings)
	sendKey(m, "f")
	if !m.proxyScopeSelected {
		t.Fatalf("expected proxyScopeSelected=true after pressing 'f'")
	}
	if len(m.visibleBindings()) != 5 {
		t.Fatalf("expected 5 visible bindings for pool #1, got %d", len(m.visibleBindings()))
	}
	selView := m.View()
	if !strings.Contains(selView, "Scope:pool-asia") || !strings.Contains(selView, "5/7") {
		t.Fatalf("expected Selected Pool scope indicator in Bindings title")
	}

	// Move pool cursor down to Pool #2 (gw-hk) -> 1 binding (:10808)
	sendKey(m, "j")
	vis := m.visibleBindings()
	if len(vis) != 1 || vis[0].Port != 10808 {
		t.Fatalf("expected 1 binding (:10808) for pool #2, got %+v", vis)
	}

	// Press `f` again -> back to All Pools (7 bindings)
	sendKey(m, "f")
	if m.proxyScopeSelected || len(m.visibleBindings()) != 7 {
		t.Fatalf("expected back to All Pools (7 bindings), scope=%v len=%d", m.proxyScopeSelected, len(m.visibleBindings()))
	}
}

func TestStartRegionalProxiesModalENAndZH(t *testing.T) {
	mb, _, cli := startTestServer(t)
	m := NewModel(Options{Client: cli, DataDir: t.TempDir()})
	defer m.Close()
	execCmd(m, m.Init())
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	// 1. Open from [1] Subs via 'S': pre-selects subscription #1 & sync_first=true
	execCmd(m, sendKey(m, "1"))
	if !strings.Contains(m.View(), "[S]Start Regions") {
		t.Fatalf("expected Subs footer to advertise [S]Start Regions")
	}
	sendKey(m, "S")
	if m.formModal == nil || m.formModal.ID != "pool.start_regions" {
		t.Fatalf("expected pool.start_regions modal open from Subs, got %v", m.formModal)
	}
	if !strings.Contains(m.View(), "Start Regional Mixed Proxies") {
		t.Fatalf("expected English modal title rendered")
	}
	if got := m.formModal.String("sub_scope"); got != "1" {
		t.Fatalf("expected sub_scope='1' pre-selected from Subs, got %q", got)
	}
	if !m.formModal.Bool("sync_first") {
		t.Fatalf("expected sync_first=true when opened from Subs")
	}
	if got := m.formModal.String("mode"); got != "gateway" {
		t.Fatalf("expected default mode='gateway', got %q", got)
	}
	if got := m.formModal.String("protocol"); got != "mixed" {
		t.Fatalf("expected default protocol='mixed', got %q", got)
	}
	if !m.formModal.Bool("include_global") {
		t.Fatalf("expected default include_global=true")
	}
	m.formModal.Field("export_csv").Value = "regional.csv"

	// Submit via Ctrl+S -> calls StartRegionalProxies and switches to [4] Proxies with toast
	execCmd(m, sendKey(m, "ctrl+s"))
	if m.formModal != nil {
		t.Fatalf("expected modal closed after submit, err=%s", m.formModal.ErrorMsg)
	}
	if m.ActiveTab() != TabProxies {
		t.Fatalf("expected active tab switched to TabProxies, got %v", m.ActiveTab())
	}
	mb.mu.Lock()
	calls := mb.regionalLaunchCalls
	lastReq := mb.lastRegionalLaunch
	mb.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected StartRegionalProxies called once, got %d", calls)
	}
	if lastReq.SubscriptionID != 1 || !lastReq.SyncFirst || lastReq.Mode != "gateway" || lastReq.Protocol != "mixed" || lastReq.ExportCSVPath != "regional.csv" {
		t.Fatalf("unexpected RegionalLaunchRequest: %+v", lastReq)
	}
	if !strings.Contains(m.toast.Message, "3 group(s) matched") || !strings.Contains(m.toast.Message, "3 active mixed port(s)") || !strings.Contains(m.toast.Message, "regional.csv") {
		t.Fatalf("unexpected EN launch toast: %q", m.toast.Message)
	}

	// 2. Open from [2] Groups via 'S': sub_scope=0, sync_first=false
	execCmd(m, sendKey(m, "2"))
	if !strings.Contains(m.View(), "[S]Start Regions") {
		t.Fatalf("expected Groups footer to advertise [S]Start Regions")
	}
	sendKey(m, "S")
	if m.formModal == nil || m.formModal.ID != "pool.start_regions" {
		t.Fatalf("expected pool.start_regions modal open from Groups")
	}
	if got := m.formModal.String("sub_scope"); got != "0" {
		t.Fatalf("expected sub_scope='0' from Groups, got %q", got)
	}
	if m.formModal.Bool("sync_first") {
		t.Fatalf("expected sync_first=false from Groups")
	}
	sendKey(m, "esc")

	// 3. Open from [4] Proxies via 'S'
	execCmd(m, sendKey(m, "4"))
	if !strings.Contains(m.View(), "[S]Start Regions") {
		t.Fatalf("expected Proxies footer to advertise [S]Start Regions")
	}
	sendKey(m, "S")
	if m.formModal == nil || m.formModal.ID != "pool.start_regions" {
		t.Fatalf("expected pool.start_regions modal open from Proxies")
	}
	sendKey(m, "esc")

	// 4. Open via Ctrl+P Command Palette
	sendKey(m, "ctrl+p")
	for _, ch := range "Regional" {
		sendKey(m, string(ch))
	}
	sendKey(m, "enter")
	if m.formModal == nil || m.formModal.ID != "pool.start_regions" {
		t.Fatalf("expected Command Palette pools.start_regions to open modal")
	}
	sendKey(m, "esc")

	// 5. Filter Preview modal subtitle on [1] Subs shows Built-in Junk Filter ON/OFF
	execCmd(m, sendKey(m, "1"))
	sendKey(m, "f")
	if m.formModal == nil || !strings.Contains(m.formModal.Subtitle, "Built-in Junk Filter: ON") {
		t.Fatalf("expected Filter Preview subtitle to show Built-in Junk Filter: ON, got %q", m.formModal.Subtitle)
	}
	sendKey(m, "esc")

	// 6. Switch to Chinese (zh) and test full Start Regional Proxies flow
	m.settings.Language = "zh"
	execCmd(m, sendKey(m, "2"))
	if !strings.Contains(m.View(), "[S]按地区启动") {
		t.Fatalf("expected Chinese Groups footer to advertise [S]按地区启动")
	}
	sendKey(m, "S")
	if m.formModal == nil || m.formModal.ID != "pool.start_regions" {
		t.Fatalf("expected pool.start_regions modal open in ZH")
	}
	if !strings.Contains(m.View(), "一键按地区启动混合代理") {
		t.Fatalf("expected Chinese modal title rendered")
	}
	execCmd(m, sendKey(m, "ctrl+s"))
	if m.formModal != nil {
		t.Fatalf("expected ZH modal closed after submit, err=%s", m.formModal.ErrorMsg)
	}
	if m.ActiveTab() != TabProxies {
		t.Fatalf("expected active tab switched to TabProxies in ZH, got %v", m.ActiveTab())
	}
	if !strings.Contains(m.toast.Message, "按地区") || !strings.Contains(m.toast.Message, "3 个活跃 mixed 端口") {
		t.Fatalf("unexpected ZH launch toast: %q", m.toast.Message)
	}
	mb.mu.Lock()
	calls = mb.regionalLaunchCalls
	mb.mu.Unlock()
	if calls != 2 {
		t.Fatalf("expected StartRegionalProxies called twice total, got %d", calls)
	}
}

func TestSettingsBuiltinJunkFilterAndAutoGroupToggle(t *testing.T) {
	mb, _, cli := startTestServer(t)
	m := NewModel(Options{Client: cli, DataDir: t.TempDir()})
	defer m.Close()
	execCmd(m, m.Init())
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 40})

	// Navigate to [5] Logs & Settings -> Settings sub-tab
	execCmd(m, sendKey(m, "5"))
	sendKey(m, "]")
	sendKey(m, "]")
	if m.systemSubTab != 2 {
		t.Fatalf("expected systemSubTab=2 (Settings), got %d", m.systemSubTab)
	}

	findRow := func(key string) int {
		for i, r := range m.settingsRows() {
			if r.key == key {
				return i
			}
		}
		return -1
	}

	junkIdx := findRow("builtin_junk_filter")
	regexIdx := findRow("builtin_junk_regex")
	autoIdx := findRow("auto_group_on_sync")
	if junkIdx < 0 || regexIdx < 0 || autoIdx < 0 {
		t.Fatalf("expected builtin_junk_filter, builtin_junk_regex, auto_group_on_sync rows; got idx=%d,%d,%d", junkIdx, regexIdx, autoIdx)
	}

	// Default settings have both toggles ON
	if !m.settings.BuiltinJunkFilter || !m.settings.AutoGroupOnSync {
		t.Fatalf("expected default BuiltinJunkFilter=true and AutoGroupOnSync=true")
	}

	// Toggle builtin_junk_filter via Enter -> false, persisted via SaveSettings
	m.settingCursor = junkIdx
	execCmd(m, sendKey(m, "enter"))
	mb.mu.Lock()
	savedJunk := mb.settings.BuiltinJunkFilter
	mb.mu.Unlock()
	if savedJunk || m.settings.BuiltinJunkFilter {
		t.Fatalf("expected builtin_junk_filter toggled to false and saved, got model=%v backend=%v", m.settings.BuiltinJunkFilter, savedJunk)
	}

	// Toggle auto_group_on_sync via Space -> false, persisted via SaveSettings
	m.settingCursor = autoIdx
	execCmd(m, sendKey(m, " "))
	mb.mu.Lock()
	savedAuto := mb.settings.AutoGroupOnSync
	mb.mu.Unlock()
	if savedAuto || m.settings.AutoGroupOnSync {
		t.Fatalf("expected auto_group_on_sync toggled to false and saved, got model=%v backend=%v", m.settings.AutoGroupOnSync, savedAuto)
	}

	// Press Enter on builtin_junk_regex -> opens focused editor, save custom regex, then empty resets to default
	m.settingCursor = regexIdx
	sendKey(m, "enter")
	if m.formModal == nil || m.formModal.ID != "settings.single" {
		t.Fatalf("expected settings.single modal open for builtin_junk_regex")
	}
	m.formModal.Field("value").Value = "(?i)custom-ad|expire"
	execCmd(m, sendKey(m, "ctrl+s"))
	if m.formModal != nil {
		t.Fatalf("expected single setting modal closed after submit")
	}
	mb.mu.Lock()
	savedRegex := mb.settings.BuiltinJunkRegex
	mb.mu.Unlock()
	if savedRegex != "(?i)custom-ad|expire" {
		t.Fatalf("expected custom BuiltinJunkRegex saved, got %q", savedRegex)
	}

	// Clear regex -> resets to model.DefaultBuiltinJunkRegex
	sendKey(m, "enter")
	m.formModal.Field("value").Value = ""
	execCmd(m, sendKey(m, "ctrl+s"))
	mb.mu.Lock()
	savedRegex = mb.settings.BuiltinJunkRegex
	mb.mu.Unlock()
	if savedRegex != model.DefaultBuiltinJunkRegex {
		t.Fatalf("expected empty regex to reset to DefaultBuiltinJunkRegex, got %q", savedRegex)
	}

	// Full Settings Editor ('e'): verify all 3 fields exist and persist when submitted
	sendKey(m, "e")
	if m.formModal == nil || m.formModal.ID != "settings.edit" {
		t.Fatalf("expected settings.edit modal open")
	}
	if m.formModal.Field("builtin_junk_filter") == nil || m.formModal.Field("builtin_junk_regex") == nil || m.formModal.Field("auto_group_on_sync") == nil {
		t.Fatalf("expected full settings modal to contain builtin_junk_filter, builtin_junk_regex, auto_group_on_sync")
	}
	m.formModal.Field("builtin_junk_filter").BoolValue = true
	m.formModal.Field("auto_group_on_sync").BoolValue = true
	m.formModal.Field("builtin_junk_regex").Value = "(?i)promo|notice"
	execCmd(m, sendKey(m, "ctrl+s"))
	if m.formModal != nil {
		t.Fatalf("expected settings.edit closed after submit, err=%s", m.formModal.ErrorMsg)
	}
	mb.mu.Lock()
	finalSettings := mb.settings
	mb.mu.Unlock()
	if !finalSettings.BuiltinJunkFilter || !finalSettings.AutoGroupOnSync || finalSettings.BuiltinJunkRegex != "(?i)promo|notice" {
		t.Fatalf("expected full settings modal to persist all 3 fields, got %+v", finalSettings)
	}

	// Verify Chinese labels in Settings view
	m.settings.Language = "zh"
	m.settingCursor = autoIdx
	zhView := m.View()
	if !strings.Contains(zhView, "内置垃圾节点过滤") || !strings.Contains(zhView, "同步自动按地区分组") {
		t.Fatalf("expected Chinese labels for new settings rows in Settings view")
	}
}
