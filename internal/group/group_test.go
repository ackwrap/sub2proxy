package group

import (
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"

	"sub2proxy/internal/model"
	"sub2proxy/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "sub2proxy_group_test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

func seedTestNodes(t *testing.T, st *store.Store) (sub1ID, sub2ID int64) {
	t.Helper()

	s1, err := st.CreateSubscription(model.SubscriptionRequest{
		Name:       "AlphaSub",
		URL:        "https://alpha.example.com/sub",
		SourceType: "http",
	})
	if err != nil {
		t.Fatalf("CreateSubscription AlphaSub: %v", err)
	}
	s2, err := st.CreateSubscription(model.SubscriptionRequest{
		Name:       "BetaSub",
		URL:        "https://beta.example.com/sub",
		SourceType: "http",
	})
	if err != nil {
		t.Fatalf("CreateSubscription BetaSub: %v", err)
	}

	if _, _, err := st.ReplaceSubscriptionNodes(s1.ID, []model.ParsedNode{
		{UID: "hk-1", Name: "🇭🇰 HK-01", Type: "vless", Server: "hk1.edge.net", ServerPort: 443},
		{UID: "hk-2", Name: "香港-免费测试", Type: "vmess", Server: "hk2.edge.net", ServerPort: 443},
		{UID: "jp-1", Name: "🇯🇵 JP-Tokyo-01", Type: "trojan", Server: "jp1.edge.net", ServerPort: 443},
		{UID: "us-1", Name: "🇺🇸 US-LA-01", Type: "shadowsocks", Server: "us1.edge.net", ServerPort: 8388},
		{UID: "disabled-1", Name: "🇭🇰 HK-Disabled", Type: "vless", Server: "hk3.edge.net", ServerPort: 443},
	}); err != nil {
		t.Fatalf("ReplaceSubscriptionNodes s1: %v", err)
	}

	if _, _, err := st.ReplaceSubscriptionNodes(s2.ID, []model.ParsedNode{
		{UID: "sg-1", Name: "🇸🇬 SG-01", Type: "vless", Server: "sg1.beta.net", ServerPort: 443},
		{UID: "uk-1", Name: "🇬🇧 UK-London", Type: "hysteria2", Server: "uk1.beta.net", ServerPort: 443},
	}); err != nil {
		t.Fatalf("ReplaceSubscriptionNodes s2: %v", err)
	}

	// Mark hk-1, jp-1, sg-1 alive; disable disabled-1; override custom name on us-1.
	_ = st.UpdateNodeProbe("hk-1", "alive", 45, 1700000000)
	_ = st.UpdateNodeProbe("jp-1", "alive", 80, 1700000000)
	_ = st.UpdateNodeProbe("sg-1", "alive", 60, 1700000000)
	_ = st.UpdateNodeProbe("uk-1", "dead", 0, 1700000000)

	disabled := false
	if _, err := st.UpdateNode("disabled-1", model.NodeUpdateRequest{Enabled: &disabled}); err != nil {
		t.Fatalf("disable node failed: %v", err)
	}
	customName := "USA-Premium-Custom"
	if _, err := st.UpdateNode("us-1", model.NodeUpdateRequest{CustomName: &customName}); err != nil {
		t.Fatalf("rename us-1 failed: %v", err)
	}

	return s1.ID, s2.ID
}

func TestMatchNodes4DAndManualOverrides(t *testing.T) {
	allNodes := []model.Node{
		{UID: "n1", SubscriptionID: 1, SubscriptionName: "Alpha", Name: "HK-01", Type: "vless", Server: "hk1.net", Enabled: true},
		{UID: "n2", SubscriptionID: 1, SubscriptionName: "Alpha", Name: "HK-Free", Type: "vmess", Server: "hk2.net", Enabled: true},
		{UID: "n3", SubscriptionID: 1, SubscriptionName: "Alpha", Name: "JP-01", Type: "trojan", Server: "jp1.net", Enabled: true},
		{UID: "n4", SubscriptionID: 2, SubscriptionName: "Beta", Name: "US-01", CustomName: "VIP-US", NameOverridden: true, Type: "vless", Server: "us1.beta.io", Enabled: true},
		{UID: "n5", SubscriptionID: 2, SubscriptionName: "Beta", Name: "SG-Disabled", Type: "vless", Server: "sg1.beta.io", Enabled: false},
	}

	// 1. Filter by subscription ID + protocol + include + exclude.
	g1 := model.NodeGroup{
		FilterSubscriptions: "1",
		FilterProtocols:     "vless,vmess",
		FilterInclude:       "HK",
		FilterExclude:       "Free",
	}
	res := MatchNodes(g1, allNodes)
	if len(res) != 1 || res[0].UID != "n1" {
		t.Fatalf("expected [n1], got %+v", res)
	}

	// 2. Filter by SubscriptionName (case-insensitive) + DisplayName (CustomName) regex.
	g2 := model.NodeGroup{
		FilterSubscriptions: "beta",
		FilterInclude:       "VIP-US",
	}
	res = MatchNodes(g2, allNodes)
	if len(res) != 1 || res[0].UID != "n4" {
		t.Fatalf("expected [n4] via SubscriptionName & CustomName, got %+v", res)
	}

	// 3. FilterInclude matching Server and Type.
	g3 := model.NodeGroup{
		FilterInclude: "jp1\\.net|beta\\.io",
	}
	res = MatchNodes(g3, allNodes)
	if len(res) != 2 {
		t.Fatalf("expected 2 enabled nodes (n3, n4), got %d", len(res))
	}

	// 4. Manual overrides: PinnedNodeUIDs adds enabled node outside filters;
	//    ExcludedNodeUIDs removes matched nodes; disabled pinned node stays excluded;
	//    already-matched pinned node is not duplicated.
	g4 := model.NodeGroup{
		FilterSubscriptions: "1",
		FilterInclude:       "HK",
		PinnedNodeUIDs:      []string{"n1", "n4", "n5", "nonexistent"},
		ExcludedNodeUIDs:    []string{"n2"},
	}
	res = MatchNodes(g4, allNodes)
	gotUIDs := make([]string, 0, len(res))
	for _, n := range res {
		gotUIDs = append(gotUIDs, n.UID)
	}
	// n1 matched & pinned (deduped), n2 excluded, n4 pinned & enabled, n5 disabled -> [n1, n4]
	if len(gotUIDs) != 2 || gotUIDs[0] != "n1" || gotUIDs[1] != "n4" {
		t.Fatalf("expected [n1 n4], got %v", gotUIDs)
	}

	// ExcludedNodeUIDs wins even if also in PinnedNodeUIDs.
	g5 := model.NodeGroup{
		FilterInclude:    "HK-01",
		PinnedNodeUIDs:   []string{"n1"},
		ExcludedNodeUIDs: []string{"n1"},
	}
	res = MatchNodes(g5, allNodes)
	if len(res) != 0 {
		t.Fatalf("expected ExcludedNodeUIDs to win over PinnedNodeUIDs, got %+v", res)
	}
}

func TestCRUDValidationLiveStatsPreviewAndResolve(t *testing.T) {
	st := openTestStore(t)
	sub1ID, _ := seedTestNodes(t, st)

	var changed atomic.Int32
	svc := New(st, WithOnChanged(func() { changed.Add(1) }))

	// Invalid type rejected.
	if _, err := svc.Create(model.NodeGroupRequest{
		Name: "BadType",
		Type: "loadbalance",
	}); err == nil {
		t.Fatal("expected error for invalid group type")
	}

	// Invalid regex rejected.
	if _, err := svc.Create(model.NodeGroupRequest{
		Name:          "BadRegex",
		Type:          "selector",
		FilterInclude: "[bad",
	}); err == nil {
		t.Fatal("expected error for invalid filter_include regex")
	}

	// Preview works without saving anything.
	previewNodes, err := svc.Preview(model.NodeGroupRequest{
		Type:            "urltest",
		FilterProtocols: "vless,trojan",
		FilterExclude:   "SG",
	})
	if err != nil {
		t.Fatalf("Preview failed: %v", err)
	}
	// Enabled vless/trojan excluding SG: hk-1 (vless), jp-1 (trojan). disabled-1 is disabled.
	if len(previewNodes) != 2 {
		t.Fatalf("expected 2 preview nodes (hk-1, jp-1), got %d", len(previewNodes))
	}
	listBefore, _ := svc.List()
	if len(listBefore) != 0 {
		t.Fatalf("Preview should not persist groups; found %d", len(listBefore))
	}

	// Create persisted group.
	g, err := svc.Create(model.NodeGroupRequest{
		Name:                "Asia Fast",
		Type:                "selector",
		FilterSubscriptions: "AlphaSub",
		FilterProtocols:     "vless,trojan,vmess",
		FilterExclude:       "免费",
		PinnedNodeUIDs:      []string{"sg-1"},
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	// Matches: hk-1 (alive), jp-1 (alive), plus pinned sg-1 (alive). hk-2 excluded ("免费"), disabled-1 disabled.
	if g.MatchedCount != 3 || g.AliveCount != 3 {
		t.Fatalf("Create live stats: matched=%d alive=%d, want 3/3", g.MatchedCount, g.AliveCount)
	}
	if changed.Load() != 1 {
		t.Fatalf("expected onChanged=1, got %d", changed.Load())
	}

	// ResolveGroupNodes matches live stats.
	resolved, err := svc.ResolveGroupNodes(g.ID)
	if err != nil {
		t.Fatalf("ResolveGroupNodes failed: %v", err)
	}
	if len(resolved) != 3 {
		t.Fatalf("ResolveGroupNodes len=%d, want 3", len(resolved))
	}

	// SetSelectedNode persists selection.
	if err := svc.SetSelectedNode(g.ID, "jp-1"); err != nil {
		t.Fatalf("SetSelectedNode failed: %v", err)
	}
	fetched, err := svc.Get(g.ID)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if fetched.SelectedNodeUID != "jp-1" || fetched.MatchedCount != 3 || fetched.AliveCount != 3 {
		t.Fatalf("unexpected Get result: %+v", fetched)
	}

	// Update group to filter by numeric subscription ID and include uk-1 via pin (dead node).
	updated, err := svc.Update(g.ID, model.NodeGroupRequest{
		Name:                "Asia Fast V2",
		Type:                "fallback",
		FilterSubscriptions: "BetaSub",
		PinnedNodeUIDs:      []string{"hk-1"},
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	// BetaSub has sg-1 (alive) + uk-1 (dead), plus pinned hk-1 (alive) -> 3 matched, 2 alive.
	if updated.MatchedCount != 3 || updated.AliveCount != 2 || updated.Type != "fallback" {
		t.Fatalf("unexpected Update result: %+v", updated)
	}

	// List enriches live stats.
	groups, err := svc.List()
	if err != nil || len(groups) != 1 {
		t.Fatalf("List failed: len=%d err=%v", len(groups), err)
	}
	if groups[0].MatchedCount != 3 || groups[0].AliveCount != 2 {
		t.Fatalf("List live stats mismatch: %+v", groups[0])
	}

	// Delete group.
	_ = sub1ID
	if err := svc.Delete(g.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if changed.Load() != 4 { // Create + SetSelectedNode + Update + Delete
		t.Fatalf("expected onChanged=4, got %d", changed.Load())
	}
}

func TestAutoGroupTemplatesCompile(t *testing.T) {
	templates := AutoGroupTemplates()
	if len(templates) != 36 {
		t.Fatalf("expected 36 templates (34 regions + 自动选择 + 全部节点), got %d", len(templates))
	}
	seen := make(map[string]bool, len(templates))
	for _, tmpl := range templates {
		if seen[tmpl.Name] {
			t.Fatalf("duplicate template name %q", tmpl.Name)
		}
		seen[tmpl.Name] = true
		if err := validateGroupType(tmpl.Type); err != nil {
			t.Fatalf("template %q invalid type: %v", tmpl.Name, err)
		}
		if tmpl.FilterInclude != "" {
			if _, err := regexp.Compile(tmpl.FilterInclude); err != nil {
				t.Fatalf("template %q invalid FilterInclude: %v", tmpl.Name, err)
			}
		}
		if tmpl.FilterExclude != "" {
			if _, err := regexp.Compile(tmpl.FilterExclude); err != nil {
				t.Fatalf("template %q invalid FilterExclude: %v", tmpl.Name, err)
			}
		}
	}
}

func TestAutoGroupDryRunCreateAndIdempotency(t *testing.T) {
	st := openTestStore(t)
	seedTestNodes(t, st)

	var changed atomic.Int32
	svc := New(st, WithOnChanged(func() { changed.Add(1) }))

	// 1. Dry-run preview: should NOT persist anything, and should only match present regions
	//    (HK, JP, SG, US, UK) + 自动选择 + 全部节点 = 7 groups, with zero false positives from
	//    vless/vmess/trojan/hysteria2 protocol names!
	dry, err := svc.AutoGroup(model.AutoGroupRequest{DryRun: true})
	if err != nil {
		t.Fatalf("AutoGroup DryRun failed: %v", err)
	}
	if changed.Load() != 0 {
		t.Fatalf("DryRun must not invoke onChanged; got %d", changed.Load())
	}
	persistedAfterDry, _ := svc.List()
	if len(persistedAfterDry) != 0 {
		t.Fatalf("DryRun must not persist groups; found %d", len(persistedAfterDry))
	}

	wantNames := map[string]bool{
		"香港节点": true,
		"日本节点": true,
		"新加坡节点": true,
		"美国节点": true,
		"英国节点": true,
		"自动选择": true,
		"全部节点": true,
	}
	if dry.Created != len(wantNames) || dry.Skipped != 0 {
		got := make([]string, 0, len(dry.Groups))
		for _, g := range dry.Groups {
			got = append(got, g.Name)
		}
		t.Fatalf("DryRun created=%d skipped=%d groups=%v, want %d groups", dry.Created, dry.Skipped, got, len(wantNames))
	}
	for _, g := range dry.Groups {
		if !wantNames[g.Name] {
			t.Fatalf("unexpected DryRun group %q (matched=%d)", g.Name, g.MatchedCount)
		}
		if g.Name == "香港节点" && (g.MatchedCount != 1 || g.AliveCount != 1) {
			// hk-2 is "免费" so excluded, disabled-1 is disabled -> only hk-1 (alive).
			t.Fatalf("香港节点 dry-run stats = %d/%d, want 1/1", g.MatchedCount, g.AliveCount)
		}
	}

	// 2. Real AutoGroup creation.
	created, err := svc.AutoGroup(model.AutoGroupRequest{DryRun: false})
	if err != nil {
		t.Fatalf("AutoGroup create failed: %v", err)
	}
	if created.Created != len(wantNames) || created.Skipped != 0 {
		t.Fatalf("AutoGroup created=%d skipped=%d, want %d/0", created.Created, created.Skipped, len(wantNames))
	}
	if changed.Load() != 1 {
		t.Fatalf("expected onChanged=1 after AutoGroup, got %d", changed.Load())
	}
	for _, g := range created.Groups {
		if g.ID <= 0 || !g.IsTemplate {
			t.Fatalf("expected persisted template group, got %+v", g)
		}
	}

	// 3. Re-running AutoGroup skips all already-existing groups and does not fire onChanged.
	rerun, err := svc.AutoGroup(model.AutoGroupRequest{DryRun: false})
	if err != nil {
		t.Fatalf("AutoGroup rerun failed: %v", err)
	}
	if rerun.Created != 0 || rerun.Skipped != len(wantNames) {
		t.Fatalf("AutoGroup rerun created=%d skipped=%d, want 0/%d", rerun.Created, rerun.Skipped, len(wantNames))
	}
	if changed.Load() != 1 {
		t.Fatalf("rerun with 0 created must not invoke onChanged; got %d", changed.Load())
	}
}

func TestAutoGroupScopedBySubscriptionAndProtocol(t *testing.T) {
	st := openTestStore(t)
	seedTestNodes(t, st)
	svc := New(st)

	// Scope AutoGroup to BetaSub + vless only -> only sg-1 matches!
	res, err := svc.AutoGroup(model.AutoGroupRequest{
		FilterSubscriptions: "BetaSub",
		FilterProtocols:     "vless",
		DryRun:              true,
	})
	if err != nil {
		t.Fatalf("scoped AutoGroup failed: %v", err)
	}
	// Expect 新加坡节点 + 自动选择 + 全部节点 = 3 groups.
	if res.Created != 3 {
		names := make([]string, 0, len(res.Groups))
		for _, g := range res.Groups {
			names = append(names, g.Name)
		}
		t.Fatalf("expected 3 groups (SG + 自动选择 + 全部节点), got %d: %v", res.Created, names)
	}
}
