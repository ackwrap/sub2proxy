package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	"sub2proxy/internal/model"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "sub2proxy.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

func boolPtr(v bool) *bool    { return &v }
func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }
func strPtr(v string) *string { return &v }

func TestUpgradePreservesNodesAndSupportsSharedMembership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v1.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT, applied_at INTEGER)`); err != nil {
		t.Fatal(err)
	}
	legacy := &Store{db: db}
	if err := legacy.applyMigration(migrations[0]); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`INSERT INTO subscriptions (id, name, created_at, updated_at) VALUES (1, 'first', 1, 1), (2, 'second', 1, 1)`,
		`INSERT INTO nodes (uid, subscription_id, name, custom_name, name_overridden, favorite, status,
			latency_ms, created_at, updated_at)
		 VALUES ('same', 1, 'Original', 'Renamed', 1, 1, 'alive', 42, 1, 1)`,
		`INSERT INTO proxy_pools (id, name, source_type, source_id, created_at, updated_at)
		 VALUES (1, 'old pool', 'subscription', 1, 1, 1)`,
		`INSERT INTO port_bindings (id, pool_id, port, target_ref, created_at, updated_at)
		 VALUES (1, 1, 28800, 'same', 1, 1)`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	node, err := st.GetNode("same")
	if err != nil || node.SubscriptionID != 1 || node.DisplayName() != "Renamed" || !node.Favorite ||
		node.LatencyMS != 42 || len(node.BoundPorts) != 1 || node.BoundPorts[0] != 28800 {
		t.Fatalf("legacy node or binding was not preserved: %+v, %v", node, err)
	}
	binding, err := st.GetPortBinding(1)
	if err != nil || binding.SlotProtocol != "mixed" || binding.SubscriptionName != "first" {
		t.Fatalf("legacy binding was not migrated: %+v, %v", binding, err)
	}
	if _, _, err := st.ReplaceSubscriptionNodes(2, []model.ParsedNode{{UID: "same", Name: "Second alias"}}); err != nil {
		t.Fatal(err)
	}
	for id, wantName := range map[int64]string{1: "Original", 2: "Second alias"} {
		nodes, err := st.ListNodesBySubscription(id)
		if err != nil || len(nodes) != 1 || nodes[0].Name != wantName || len(nodes[0].Subscriptions) != 2 {
			t.Fatalf("subscription %d lost its membership or alias: %+v, %v", id, nodes, err)
		}
	}
	if _, _, err := st.ReplaceSubscriptionNodes(2, nil); err != nil {
		t.Fatal(err)
	}
	if node, err := st.GetNode("same"); err != nil || node.SubscriptionID != 1 {
		t.Fatalf("removing a membership removed the shared node: %+v, %v", node, err)
	}
	if _, _, err := st.ReplaceSubscriptionNodes(2, []model.ParsedNode{{UID: "same", Name: "Second alias"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSubscription(1); err != nil {
		t.Fatal(err)
	}
	if node, err := st.GetNode("same"); err != nil || node.SubscriptionID != 2 || !node.Favorite {
		t.Fatalf("deleting a subscription removed the shared node state: %+v, %v", node, err)
	}
}

func TestOpenCloseAndIdempotentMigrations(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "nested", "sub2proxy.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("first Open failed: %v", err)
	}
	if st.DBPath() != dbPath {
		t.Fatalf("DBPath() = %q, want %q", st.DBPath(), dbPath)
	}

	var journalMode string
	if err := st.db.QueryRow(`PRAGMA journal_mode;`).Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	var fk int
	if err := st.db.QueryRow(`PRAGMA foreign_keys;`).Scan(&fk); err != nil {
		t.Fatalf("query foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fk)
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Re-open should be completely idempotent.
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("second Open failed: %v", err)
	}
	defer st2.Close()

	var migCount int
	if err := st2.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&migCount); err != nil {
		t.Fatalf("count schema_migrations: %v", err)
	}
	if migCount != len(migrations) {
		t.Fatalf("schema_migrations count = %d, want %d", migCount, len(migrations))
	}
}

func TestUpgradeRegionalLaunchMigratesOnlyTheOldDefaultJunkRegex(t *testing.T) {
	const oldDefault = `(?i)(剩余流量|剩余|套餐到期|到期|过期|距离下次|重置|流量|官网|网址|域名|防失联|失联|公告|通知|客服|续费|充值|邀请|返利|群组|电报|频道|教程|更新订阅|订阅更新|禁止|说明|欢迎|试用|测试节点|维护中|故障|暂不可用|已下线|\b(traffic|expire|expired|remaining|reset\s*day|website|official|notice|announcement|support|telegram|tg\s*group|channel|renew|recharge|invite|tutorial|update\s*sub|maintenance|offline|invalid)\b)`
	const customPattern = `^Do not import:`
	for _, tc := range []struct{ name, old, want string }{
		{"old default", oldDefault, ""},
		{"custom pattern", customPattern, customPattern},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "v3.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT, applied_at INTEGER)`); err != nil {
				t.Fatal(err)
			}
			legacy := &Store{db: db}
			for _, m := range migrations {
				if m.version > 3 {
					break
				}
				if err := legacy.applyMigration(m); err != nil {
					t.Fatal(err)
				}
			}
			if err := legacy.SaveSettings(model.Settings{BuiltinJunkFilter: true, BuiltinJunkRegex: tc.old}); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			st, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			settings, err := st.GetSettings()
			if err != nil || !settings.BuiltinJunkFilter || settings.BuiltinJunkRegex != tc.want {
				t.Fatalf("migrated regex = %q, filter = %v, error = %v; want %q with filter enabled",
					settings.BuiltinJunkRegex, settings.BuiltinJunkFilter, err, tc.want)
			}
		})
	}
}

func TestSubscriptionsCRUDAndSyncHistory(t *testing.T) {
	st := openTestStore(t)

	sub, err := st.CreateSubscription(model.SubscriptionRequest{
		Name:         "Main Sub",
		URL:          "https://example.com/sub",
		SourceType:   "http",
		UserAgent:    "clash-meta/2.4.0",
		UseProxy:     true,
		CronExpr:     "0 0 */6 * * *",
		SyncMode:     "cron",
		IncludeRegex: "JP|HK",
		ExcludeRegex: "Expired",
	})
	if err != nil {
		t.Fatalf("CreateSubscription: %v", err)
	}
	if !sub.Enabled || sub.LastSyncStatus != "idle" || sub.SourceType != "http" {
		t.Fatalf("unexpected created subscription: %+v", sub)
	}

	// Update
	updated, err := st.UpdateSubscription(sub.ID, model.SubscriptionRequest{
		Name:       "Main Sub V2",
		URL:        "https://example.com/sub2",
		UserAgent:  "sing-box/1.14",
		UseProxy:   false,
		Enabled:    boolPtr(false),
		SyncMode:   "off",
		SourceType: "http",
	})
	if err != nil {
		t.Fatalf("UpdateSubscription: %v", err)
	}
	if updated.Name != "Main Sub V2" || updated.Enabled || updated.UseProxy {
		t.Fatalf("unexpected updated subscription: %+v", updated)
	}

	// Add nodes and mark one alive to verify node_count & alive_count on List/Get
	added, removed, err := st.ReplaceSubscriptionNodes(sub.ID, []model.ParsedNode{
		{UID: "u1", Name: "JP-1", Type: "vless", Server: "1.1.1.1", ServerPort: 443},
		{UID: "u2", Name: "HK-1", Type: "trojan", Server: "2.2.2.2", ServerPort: 443},
	})
	if err != nil || added != 2 || removed != 0 {
		t.Fatalf("ReplaceSubscriptionNodes = (%d, %d, %v), want (2, 0, nil)", added, removed, err)
	}
	if err := st.UpdateNodeProbe("u1", "alive", 45, 1700000100); err != nil {
		t.Fatalf("UpdateNodeProbe: %v", err)
	}

	// Sync state with quota pointers
	if err := st.UpdateSubscriptionSyncState(sub.ID, "ok", "", 1700000200, int64Ptr(1024), int64Ptr(4096), int64Ptr(1800000000)); err != nil {
		t.Fatalf("UpdateSubscriptionSyncState: %v", err)
	}
	// Partial update without clobbering quotas or last_sync_at
	if err := st.UpdateSubscriptionSyncState(sub.ID, "error", "timeout", 0, nil, nil, nil); err != nil {
		t.Fatalf("UpdateSubscriptionSyncState partial: %v", err)
	}

	got, err := st.GetSubscription(sub.ID)
	if err != nil {
		t.Fatalf("GetSubscription: %v", err)
	}
	if got.NodeCount != 2 || got.AliveCount != 1 {
		t.Fatalf("counts = (%d, %d), want (2, 1)", got.NodeCount, got.AliveCount)
	}
	if got.TrafficUsedBytes != 1024 || got.TrafficTotalBytes != 4096 || got.ExpireAt != 1800000000 || got.LastSyncAt != 1700000200 {
		t.Fatalf("quotas/syncAt clobbered: %+v", got)
	}
	if got.LastSyncStatus != "error" || got.LastSyncError != "timeout" {
		t.Fatalf("sync status/error = (%q, %q), want (error, timeout)", got.LastSyncStatus, got.LastSyncError)
	}

	// Manual subscription idempotency
	m1, err := st.GetOrCreateManualSubscription("Local Paste")
	if err != nil {
		t.Fatalf("GetOrCreateManualSubscription #1: %v", err)
	}
	m2, err := st.GetOrCreateManualSubscription("Local Paste")
	if err != nil {
		t.Fatalf("GetOrCreateManualSubscription #2: %v", err)
	}
	if m1.ID != m2.ID || m1.SourceType != "manual" {
		t.Fatalf("manual sub mismatch: m1=%+v m2=%+v", m1, m2)
	}

	subs, err := st.ListSubscriptions()
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(subs) != 2 {
		t.Fatalf("ListSubscriptions len = %d, want 2", len(subs))
	}

	// Sync history pruning (insert 60 -> keep latest 50)
	for i := 1; i <= 60; i++ {
		if err := st.AddSyncHistory(model.SyncHistory{
			SubscriptionID: sub.ID,
			StartedAt:      int64(1700000000 + i),
			FinishedAt:     int64(1700000000 + i + 1),
			Status:         "ok",
			ParsedCount:    i,
		}); err != nil {
			t.Fatalf("AddSyncHistory #%d: %v", i, err)
		}
	}
	hist, err := st.ListSyncHistory(sub.ID, 100)
	if err != nil {
		t.Fatalf("ListSyncHistory: %v", err)
	}
	if len(hist) != 50 {
		t.Fatalf("sync history count = %d, want 50", len(hist))
	}
	if hist[0].ParsedCount != 60 || hist[49].ParsedCount != 11 {
		t.Fatalf("unexpected sync history retention bounds: first=%d last=%d", hist[0].ParsedCount, hist[49].ParsedCount)
	}

	// Delete subscription cascades to nodes and sync_history
	if err := st.DeleteSubscription(sub.ID); err != nil {
		t.Fatalf("DeleteSubscription: %v", err)
	}
	if _, err := st.GetNode("u1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected node u1 to be cascade-deleted, got err=%v", err)
	}
	histAfter, err := st.ListSyncHistory(sub.ID, 10)
	if err != nil {
		t.Fatalf("ListSyncHistory after delete: %v", err)
	}
	if len(histAfter) != 0 {
		t.Fatalf("expected sync_history cascade delete, got %d rows", len(histAfter))
	}
}

func TestNodesReplaceUIDInheritanceAndFilters(t *testing.T) {
	st := openTestStore(t)

	sub, err := st.CreateSubscription(model.SubscriptionRequest{Name: "Airport A", URL: "https://a.test/sub"})
	if err != nil {
		t.Fatalf("CreateSubscription: %v", err)
	}

	// First sync includes a duplicate UID; first occurrence should win.
	added, removed, err := st.ReplaceSubscriptionNodes(sub.ID, []model.ParsedNode{
		{UID: "uid-jp", Name: "JP-Original", Type: "vless", Server: "jp1.example.com", ServerPort: 443, Raw: "vless://1", RawJSON: `{"tag":"jp1"}`},
		{UID: "uid-jp", Name: "JP-Duplicate-Ignored", Type: "vless", Server: "jp1-dup.example.com", ServerPort: 443},
		{UID: "uid-hk", Name: "HK-01", Type: "hysteria2", Server: "hk1.example.com", ServerPort: 8443},
		{UID: "uid-us", Name: "US-Old", Type: "vmess", Server: "us1.example.com", ServerPort: 443},
	})
	if err != nil {
		t.Fatalf("ReplaceSubscriptionNodes #1: %v", err)
	}
	if added != 3 || removed != 0 {
		t.Fatalf("sync #1 added=%d removed=%d, want 3, 0", added, removed)
	}

	nJP, err := st.GetNode("uid-jp")
	if err != nil {
		t.Fatalf("GetNode uid-jp: %v", err)
	}
	if nJP.Name != "JP-Original" {
		t.Fatalf("duplicate UID did not keep first occurrence: got name=%q", nJP.Name)
	}

	// Customize uid-jp metadata, probe latency, and exit IP
	if _, err := st.UpdateNode("uid-jp", model.NodeUpdateRequest{
		CustomName: strPtr("My Tokyo"),
		Enabled:    boolPtr(false),
		Favorite:   boolPtr(true),
	}); err != nil {
		t.Fatalf("UpdateNode: %v", err)
	}
	if err := st.UpdateNodeProbe("uid-jp", "alive", 32, 1700001000); err != nil {
		t.Fatalf("UpdateNodeProbe uid-jp: %v", err)
	}
	if err := st.UpdateNodeExitIP("uid-jp", "203.0.113.10", "JP", "AS2516", 1700001100); err != nil {
		t.Fatalf("UpdateNodeExitIP uid-jp: %v", err)
	}
	if err := st.UpdateNodeProbe("uid-hk", "alive", 18, 1700001001); err != nil {
		t.Fatalf("UpdateNodeProbe uid-hk: %v", err)
	}

	// Second sync: uid-jp updated name/raw_json, uid-hk kept, uid-us removed, uid-sg added
	added, removed, err = st.ReplaceSubscriptionNodes(sub.ID, []model.ParsedNode{
		{UID: "uid-jp", Name: "JP-Renamed-Upstream", Type: "vless", Server: "jp1.example.com", ServerPort: 443, RawJSON: `{"tag":"jp1-v2"}`},
		{UID: "uid-hk", Name: "HK-01", Type: "hysteria2", Server: "hk1.example.com", ServerPort: 8443},
		{UID: "uid-sg", Name: "SG-New", Type: "trojan", Server: "sg1.example.com", ServerPort: 443},
	})
	if err != nil {
		t.Fatalf("ReplaceSubscriptionNodes #2: %v", err)
	}
	if added != 1 || removed != 1 {
		t.Fatalf("sync #2 added=%d removed=%d, want 1, 1", added, removed)
	}

	// Verify ALL user & probe metadata survived on uid-jp
	nJP, err = st.GetNode("uid-jp")
	if err != nil {
		t.Fatalf("GetNode uid-jp after sync #2: %v", err)
	}
	if nJP.Name != "JP-Renamed-Upstream" || nJP.RawJSON != `{"tag":"jp1-v2"}` {
		t.Fatalf("upstream fields did not update: %+v", nJP)
	}
	if nJP.CustomName != "My Tokyo" || !nJP.NameOverridden || nJP.Enabled || !nJP.Favorite {
		t.Fatalf("user fields were not preserved: %+v", nJP)
	}
	if nJP.Status != "alive" || nJP.LatencyMS != 32 || nJP.LastTestedAt != 1700001000 {
		t.Fatalf("probe fields were not preserved: %+v", nJP)
	}
	if nJP.ExitIP != "203.0.113.10" || nJP.ExitCountry != "JP" || nJP.ExitASN != "AS2516" || nJP.ExitProbedAt != 1700001100 {
		t.Fatalf("exit IP fields were not preserved: %+v", nJP)
	}

	// Manual upsert appends without deleting existing manual nodes
	manualSub, err := st.GetOrCreateManualSubscription("Manual")
	if err != nil {
		t.Fatalf("GetOrCreateManualSubscription: %v", err)
	}
	imp1, err := st.UpsertManualNodes(manualSub.ID, []model.ParsedNode{
		{UID: "m1", Name: "Manual-1", Type: "socks", Server: "10.0.0.1", ServerPort: 1080},
	})
	if err != nil || imp1 != 1 {
		t.Fatalf("UpsertManualNodes #1 = (%d, %v), want (1, nil)", imp1, err)
	}
	imp2, err := st.UpsertManualNodes(manualSub.ID, []model.ParsedNode{
		{UID: "m2", Name: "Manual-2", Type: "http", Server: "10.0.0.2", ServerPort: 8080},
	})
	if err != nil || imp2 != 1 {
		t.Fatalf("UpsertManualNodes #2 = (%d, %v), want (1, nil)", imp2, err)
	}
	manualNodes, err := st.ListNodesBySubscription(manualSub.ID)
	if err != nil || len(manualNodes) != 2 {
		t.Fatalf("ListNodesBySubscription(manual) len=%d err=%v, want 2", len(manualNodes), err)
	}

	// Filters & Sorting
	favs, err := st.ListNodes(model.NodeFilter{FavoriteOnly: true})
	if err != nil || len(favs) != 1 || favs[0].UID != "uid-jp" {
		t.Fatalf("FavoriteOnly filter failed: %+v err=%v", favs, err)
	}
	if favs[0].SubscriptionName != "Airport A" {
		t.Fatalf("SubscriptionName = %q, want Airport A", favs[0].SubscriptionName)
	}

	enabledSubNodes, err := st.ListNodes(model.NodeFilter{SubscriptionID: sub.ID, EnabledOnly: true})
	if err != nil || len(enabledSubNodes) != 2 {
		t.Fatalf("EnabledOnly filter len=%d err=%v, want 2", len(enabledSubNodes), err)
	}

	byLatency, err := st.ListNodes(model.NodeFilter{SubscriptionID: sub.ID, SortBy: "latency"})
	if err != nil || len(byLatency) != 3 {
		t.Fatalf("SortBy latency failed: len=%d err=%v", len(byLatency), err)
	}
	if byLatency[0].UID != "uid-hk" || byLatency[1].UID != "uid-jp" || byLatency[2].UID != "uid-sg" {
		t.Fatalf("latency order = [%s, %s, %s], want [uid-hk, uid-jp, uid-sg]", byLatency[0].UID, byLatency[1].UID, byLatency[2].UID)
	}

	byType, err := st.ListNodes(model.NodeFilter{SubscriptionID: sub.ID, Protocol: "trojan"})
	if err != nil || len(byType) != 1 || byType[0].UID != "uid-sg" {
		t.Fatalf("Protocol filter failed: %+v err=%v", byType, err)
	}

	byKeyword, err := st.ListNodes(model.NodeFilter{Keyword: "tokyo"})
	if err != nil || len(byKeyword) != 1 || byKeyword[0].UID != "uid-jp" {
		t.Fatalf("Keyword filter on custom_name failed: %+v err=%v", byKeyword, err)
	}

	// Clear custom name resets name_overridden
	cleared, err := st.UpdateNode("uid-jp", model.NodeUpdateRequest{CustomName: strPtr("")})
	if err != nil {
		t.Fatalf("clear CustomName: %v", err)
	}
	if cleared.NameOverridden || cleared.CustomName != "" {
		t.Fatalf("expected name_overridden=false after clearing, got %+v", cleared)
	}

	// DeleteNode updates subscription count
	if err := st.DeleteNode("uid-sg"); err != nil {
		t.Fatalf("DeleteNode: %v", err)
	}
	subAfter, err := st.GetSubscription(sub.ID)
	if err != nil || subAfter.NodeCount != 2 {
		t.Fatalf("sub node_count after DeleteNode = %d err=%v, want 2", subAfter.NodeCount, err)
	}
}

func TestNodeGroupsCRUDAndSelectedNode(t *testing.T) {
	st := openTestStore(t)

	g1, err := st.CreateNodeGroup(model.NodeGroupRequest{
		Name:                "日本节点",
		Type:                "urltest",
		FilterSubscriptions: "1,2",
		FilterProtocols:     "vless,hysteria2",
		FilterInclude:       "JP|日本",
		FilterExclude:       "过期",
		PinnedNodeUIDs:      []string{"uid-1"},
		ExcludedNodeUIDs:    []string{"uid-bad"},
		TestURL:             "https://www.gstatic.com/generate_204",
		TestIntervalSec:     180,
		ToleranceMS:         60,
		Priority:            20,
	}, true)
	if err != nil {
		t.Fatalf("CreateNodeGroup g1: %v", err)
	}
	if !g1.IsTemplate || !g1.Enabled || len(g1.PinnedNodeUIDs) != 1 || len(g1.ExcludedNodeUIDs) != 1 {
		t.Fatalf("unexpected g1: %+v", g1)
	}

	g2, err := st.CreateNodeGroup(model.NodeGroupRequest{
		Name:     "手动选择",
		Type:     "selector",
		Priority: 10,
	}, false)
	if err != nil {
		t.Fatalf("CreateNodeGroup g2: %v", err)
	}

	byName, err := st.GetNodeGroupByName("日本节点")
	if err != nil || byName.ID != g1.ID {
		t.Fatalf("GetNodeGroupByName failed: %+v err=%v", byName, err)
	}

	if err := st.SetGroupSelectedNode(g2.ID, "uid-1"); err != nil {
		t.Fatalf("SetGroupSelectedNode: %v", err)
	}

	updated, err := st.UpdateNodeGroup(g2.ID, model.NodeGroupRequest{
		Name:     "手动选择-更新",
		Type:     "selector",
		Priority: 5,
		Enabled:  boolPtr(false),
	})
	if err != nil {
		t.Fatalf("UpdateNodeGroup: %v", err)
	}
	if updated.Name != "手动选择-更新" || updated.Enabled || updated.SelectedNodeUID != "uid-1" {
		t.Fatalf("UpdateNodeGroup unexpected result: %+v", updated)
	}

	// Create a pool referencing g1 to verify BoundPoolCount
	if _, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name:       "jp-gw",
		Kind:       "group_gateway",
		SourceType: "group",
		SourceID:   g1.ID,
		FixedPort:  10810,
	}); err != nil {
		t.Fatalf("CreateProxyPool: %v", err)
	}

	groups, err := st.ListNodeGroups()
	if err != nil {
		t.Fatalf("ListNodeGroups: %v", err)
	}
	if len(groups) != 2 || groups[0].ID != g2.ID || groups[1].ID != g1.ID {
		t.Fatalf("groups priority order mismatch: %+v", groups)
	}
	if groups[1].BoundPoolCount != 1 {
		t.Fatalf("BoundPoolCount = %d, want 1", groups[1].BoundPoolCount)
	}

	if err := st.DeleteNodeGroup(g2.ID); err != nil {
		t.Fatalf("DeleteNodeGroup: %v", err)
	}
	if _, err := st.GetNodeGroup(g2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteNodeGroup, got %v", err)
	}
}

func TestProxyPoolsAndPortBindingsSticky(t *testing.T) {
	st := openTestStore(t)

	sub, _ := st.CreateSubscription(model.SubscriptionRequest{Name: "Sub1", URL: "https://sub1.test"})
	_, _, err := st.ReplaceSubscriptionNodes(sub.ID, []model.ParsedNode{
		{UID: "n1", Name: "Node-JP-1", Type: "vless", Server: "1.1.1.1", ServerPort: 443},
		{UID: "n2", Name: "Node-JP-2", Type: "trojan", Server: "2.2.2.2", ServerPort: 443},
	})
	if err != nil {
		t.Fatalf("ReplaceSubscriptionNodes: %v", err)
	}
	_, _ = st.UpdateNode("n1", model.NodeUpdateRequest{CustomName: strPtr("Tokyo-Fast")})
	_ = st.UpdateNodeProbe("n1", "alive", 25, 1700002000)
	_ = st.UpdateNodeExitIP("n1", "198.51.100.1", "JP", "AS1234", 1700002001)
	_ = st.UpdateNodeProbe("n2", "dead", 0, 1700002002)

	grp, err := st.CreateNodeGroup(model.NodeGroupRequest{Name: "JP-Group", Type: "urltest"}, false)
	if err != nil {
		t.Fatalf("CreateNodeGroup: %v", err)
	}

	pool1, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name:       "jp-batch",
		Kind:       "batch",
		SourceType: "group",
		SourceID:   grp.ID,
		Protocol:   "mixed",
		Listen:     "127.0.0.1",
		StartPort:  20000,
		MaxCount:   10,
		AuthMode:   "random",
		SyncMode:   "dynamic",
	})
	if err != nil {
		t.Fatalf("CreateProxyPool pool1: %v", err)
	}

	pool2, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name:       "jp-gw",
		Kind:       "group_gateway",
		SourceType: "group",
		SourceID:   grp.ID,
		Protocol:   "socks",
		Listen:     "127.0.0.1",
		FixedPort:  10810,
	})
	if err != nil {
		t.Fatalf("CreateProxyPool pool2: %v", err)
	}

	// Populate bindings for pool1 and pool2
	err = st.ReplacePoolBindings(pool1.ID, []model.PortBinding{
		{Port: 20000, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "n1", Username: "u1", Password: "p1", Enabled: true},
		{Port: 20001, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "n2", Username: "u2", Password: "p2", Enabled: true},
	})
	if err != nil {
		t.Fatalf("ReplacePoolBindings pool1: %v", err)
	}

	err = st.ReplacePoolBindings(pool2.ID, []model.PortBinding{
		{Port: 10810, Protocol: "socks", Listen: "127.0.0.1", TargetType: "group", TargetRef: strconv.FormatInt(grp.ID, 10), Enabled: true},
	})
	if err != nil {
		t.Fatalf("ReplacePoolBindings pool2: %v", err)
	}

	// Verify enrichment on ListPortBindings
	bAll, err := st.ListPortBindings(0)
	if err != nil || len(bAll) != 3 {
		t.Fatalf("ListPortBindings(0) len=%d err=%v, want 3", len(bAll), err)
	}
	// Ordered by port ASC: 10810 (group), 20000 (n1), 20001 (n2)
	gw := bAll[0]
	if gw.PoolName != "jp-gw" || gw.PoolKind != "group_gateway" || gw.TargetName != "JP-Group" || gw.GroupName != "JP-Group" {
		t.Fatalf("group binding enrichment mismatch: %+v", gw)
	}
	nb1 := bAll[1]
	if nb1.PoolName != "jp-batch" || nb1.TargetName != "Tokyo-Fast" || nb1.GroupName != "JP-Group" ||
		nb1.SubscriptionName != "Sub1" || nb1.NodeType != "vless" || nb1.NodeLatencyMS != 25 ||
		nb1.NodeStatus != "alive" || nb1.ExitIP != "198.51.100.1" || nb1.ExitCountry != "JP" || nb1.ExitASN != "AS1234" {
		t.Fatalf("node binding enrichment mismatch: %+v", nb1)
	}

	// Node BoundPorts should include 20000
	n1Got, err := st.GetNode("n1")
	if err != nil || len(n1Got.BoundPorts) != 1 || n1Got.BoundPorts[0] != 20000 {
		t.Fatalf("n1 BoundPorts = %v err=%v, want [20000]", n1Got.BoundPorts, err)
	}

	// Verify status update on group binding
	if err := st.UpdatePortBindingVerify(gw.ID, "ok", 40, 1700003000); err != nil {
		t.Fatalf("UpdatePortBindingVerify: %v", err)
	}

	// Check pool BindingCount & AliveBindings
	p1Got, err := st.GetProxyPoolByName("jp-batch")
	if err != nil {
		t.Fatalf("GetProxyPoolByName: %v", err)
	}
	if p1Got.BindingCount != 2 || p1Got.AliveBindings != 1 {
		t.Fatalf("pool1 counts = (%d, %d), want (2, 1)", p1Got.BindingCount, p1Got.AliveBindings)
	}
	p2Got, err := st.GetProxyPool(pool2.ID)
	if err != nil {
		t.Fatalf("GetProxyPool pool2: %v", err)
	}
	if p2Got.BindingCount != 1 || p2Got.AliveBindings != 1 {
		t.Fatalf("pool2 counts = (%d, %d), want (1, 1)", p2Got.BindingCount, p2Got.AliveBindings)
	}

	// Sticky replacement on pool1: re-use port 20000 with same credentials, drop 20001
	err = st.ReplacePoolBindings(pool1.ID, []model.PortBinding{
		{Port: 20000, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "n1", Username: "u1", Password: "p1", VerifyStatus: "ok", VerifyLatencyMS: 28, LastVerifiedAt: 1700003100, Enabled: true},
	})
	if err != nil {
		t.Fatalf("sticky ReplacePoolBindings failed: %v", err)
	}

	// Cross-pool port conflict on (listen, port) must fail and roll back cleanly
	err = st.ReplacePoolBindings(pool1.ID, []model.PortBinding{
		{Port: 10810, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "n1", Enabled: true},
	})
	if err == nil {
		t.Fatalf("expected UNIQUE(listen, port) violation error, got nil")
	}
	p1Bindings, err := st.ListPortBindings(pool1.ID)
	if err != nil || len(p1Bindings) != 1 || p1Bindings[0].Port != 20000 {
		t.Fatalf("rollback failed after UNIQUE conflict: %+v err=%v", p1Bindings, err)
	}

	// ListUsedPorts
	usedAll, err := st.ListUsedPorts(0)
	if err != nil || len(usedAll) != 2 || !usedAll[20000] || !usedAll[10810] {
		t.Fatalf("ListUsedPorts(0) = %v err=%v", usedAll, err)
	}
	usedExcl, err := st.ListUsedPorts(pool1.ID)
	if err != nil || len(usedExcl) != 1 || !usedExcl[10810] || usedExcl[20000] {
		t.Fatalf("ListUsedPorts(pool1) = %v err=%v", usedExcl, err)
	}

	// UpdatePortBinding
	updB, err := st.UpdatePortBinding(p1Bindings[0].ID, model.PortBindingUpdateRequest{
		Port:     intPtr(20050),
		Protocol: strPtr("http"),
		Username: strPtr("newuser"),
		Enabled:  boolPtr(false),
	})
	if err != nil {
		t.Fatalf("UpdatePortBinding: %v", err)
	}
	if updB.Port != 20050 || updB.Protocol != "http" || updB.Username != "newuser" || updB.Enabled {
		t.Fatalf("unexpected UpdatePortBinding result: %+v", updB)
	}

	// DeleteProxyPool cascades to port_bindings
	if err := st.DeleteProxyPool(pool1.ID); err != nil {
		t.Fatalf("DeleteProxyPool: %v", err)
	}
	if _, err := st.GetPortBinding(updB.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected binding cascade-deleted with pool, got err=%v", err)
	}
}

func TestExportTargetsCRUDAndStatus(t *testing.T) {
	st := openTestStore(t)

	et, err := st.CreateExportTarget(model.ExportTarget{
		Name:        "All CSV",
		FilePath:    "/tmp/proxies.csv",
		Format:      "csv",
		Template:    "standard",
		Scheme:      "socks5",
		ScopePoolID: 1,
		AliveOnly:   true,
		UTF8BOM:     true,
		AutoSync:    true,
	})
	if err != nil {
		t.Fatalf("CreateExportTarget: %v", err)
	}

	if err := st.UpdateExportTargetStatus(et.ID, 1700005000, 12, ""); err != nil {
		t.Fatalf("UpdateExportTargetStatus: %v", err)
	}

	updated, err := st.UpdateExportTarget(et.ID, model.ExportTarget{
		Name:      "All Simple CSV",
		FilePath:  "/tmp/simple.csv",
		Format:    "csv",
		Template:  "simple",
		AliveOnly: false,
		UTF8BOM:   false,
		AutoSync:  true,
	})
	if err != nil {
		t.Fatalf("UpdateExportTarget: %v", err)
	}
	if updated.Name != "All Simple CSV" || updated.Template != "simple" || updated.LastRowCount != 12 || updated.UTF8BOM {
		t.Fatalf("unexpected updated export target: %+v", updated)
	}

	list, err := st.ListExportTargets()
	if err != nil || len(list) != 1 {
		t.Fatalf("ListExportTargets len=%d err=%v, want 1", len(list), err)
	}

	if err := st.DeleteExportTarget(et.ID); err != nil {
		t.Fatalf("DeleteExportTarget: %v", err)
	}
	if _, err := st.GetExportTarget(et.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteExportTarget, got %v", err)
	}
}

func TestSettingsRoundTripAndDefaults(t *testing.T) {
	st := openTestStore(t)

	// Fresh DB returns DefaultSettings() with Language defaulting to "en"
	def, err := st.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings default: %v", err)
	}
	wantDef := model.DefaultSettings()
	if wantDef.Language != "en" {
		t.Fatalf("DefaultSettings().Language = %q, want %q", wantDef.Language, "en")
	}
	if def != wantDef {
		t.Fatalf("default settings mismatch:\ngot:  %+v\nwant: %+v", def, wantDef)
	}

	// Save customized settings (including Language = "zh") and round-trip
	custom := model.Settings{
		EngineMode:             "external",
		ExternalSingboxBin:     `C:\bin\sing-box.exe`,
		LogLevel:               "debug",
		DefaultListen:          "0.0.0.0",
		ExportHost:             "192.168.1.50",
		DefaultProtocol:        "dual",
		DefaultAuthMode:        "shared",
		DefaultAuthUsername:    "admin",
		DefaultAuthPassword:    "secret123",
		ProbeTestURL:           "https://cp.cloudflare.com/generate_204",
		ProbeFallbackURLs:      "https://www.apple.com/library/test/success.html",
		ProbeTimeoutMS:         3500,
		ProbeConcurrency:       24,
		ExitIPURL:              "https://ifconfig.co/json",
		HealthCheckIntervalSec: 120,
		AutoDisableDeadPorts:   true,
		DeadPortFailThreshold:  5,
		AutoRecoverPorts:       true,
		FeedAPIEnabled:         true,
		FeedAPIListen:          "127.0.0.1:19090",
		TUIQuitBehavior:        "detach",
		Language:               "zh",
		BypassLAN:              false,
	}
	if err := st.SaveSettings(custom); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	loaded, err := st.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings loaded: %v", err)
	}
	if loaded != custom {
		t.Fatalf("settings round-trip mismatch:\ngot:  %+v\nwant: %+v", loaded, custom)
	}
	if loaded.Language != "zh" {
		t.Fatalf("loaded.Language = %q, want %q", loaded.Language, "zh")
	}

	// Invalid language values fall back cleanly to "en"
	for _, invalidLang := range []string{"", "fr", "ZH", "zh-CN", "invalid"} {
		invalid := custom
		invalid.Language = invalidLang
		if err := st.SaveSettings(invalid); err != nil {
			t.Fatalf("SaveSettings(language=%q): %v", invalidLang, err)
		}
		got, err := st.GetSettings()
		if err != nil {
			t.Fatalf("GetSettings(language=%q): %v", invalidLang, err)
		}
		if got.Language != "en" {
			t.Fatalf("GetSettings with invalid language %q = %q, want %q", invalidLang, got.Language, "en")
		}
	}
}

func TestBackupAndSummaryCounts(t *testing.T) {
	st := openTestStore(t)

	sub, _ := st.CreateSubscription(model.SubscriptionRequest{Name: "SubBackup", URL: "https://backup.test"})
	_, _, _ = st.ReplaceSubscriptionNodes(sub.ID, []model.ParsedNode{
		{UID: "b1", Name: "B1", Type: "vless", Server: "1.1.1.1", ServerPort: 443},
		{UID: "b2", Name: "B2", Type: "vmess", Server: "2.2.2.2", ServerPort: 443},
	})
	_ = st.UpdateNodeProbe("b1", "alive", 50, 1700009000)

	grp, _ := st.CreateNodeGroup(model.NodeGroupRequest{Name: "G1", Type: "urltest"}, false)
	pool, _ := st.CreateProxyPool(model.ProxyPoolRequest{Name: "P1", Kind: "batch", SourceType: "group", SourceID: grp.ID, StartPort: 21000})
	_ = st.ReplacePoolBindings(pool.ID, []model.PortBinding{
		{Port: 21000, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "b1", Enabled: true},
		{Port: 21001, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "b2", Enabled: true},
	})

	subs, nodes, aliveNodes, groups, pools, bindings, aliveBindings, err := st.SummaryCounts()
	if err != nil {
		t.Fatalf("SummaryCounts: %v", err)
	}
	if subs != 1 || nodes != 2 || aliveNodes != 1 || groups != 1 || pools != 1 || bindings != 2 || aliveBindings != 1 {
		t.Fatalf("SummaryCounts = (%d,%d,%d,%d,%d,%d,%d), want (1,2,1,1,1,2,1)",
			subs, nodes, aliveNodes, groups, pools, bindings, aliveBindings)
	}

	// Reject backing up onto active DB file
	if err := st.Backup(st.DBPath()); err == nil {
		t.Fatalf("expected error when backing up onto active DB file")
	}

	// Perform backup (twice to verify overwriting an existing backup file works)
	backupPath := filepath.Join(t.TempDir(), "backups", "snapshot.db")
	for i := 1; i <= 2; i++ {
		if err := st.Backup(backupPath); err != nil {
			t.Fatalf("Backup #%d failed: %v", i, err)
		}
	}

	// Open backed-up database and confirm data integrity
	restored, err := Open(backupPath)
	if err != nil {
		t.Fatalf("Open backup DB failed: %v", err)
	}
	defer restored.Close()

	rs, rn, ran, rg, rp, rb, rab, err := restored.SummaryCounts()
	if err != nil {
		t.Fatalf("restored SummaryCounts: %v", err)
	}
	if fmt.Sprintf("%d,%d,%d,%d,%d,%d,%d", rs, rn, ran, rg, rp, rb, rab) != "1,2,1,1,1,2,1" {
		t.Fatalf("restored counts mismatch: (%d,%d,%d,%d,%d,%d,%d)", rs, rn, ran, rg, rp, rb, rab)
	}
}
