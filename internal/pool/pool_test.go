package pool

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"sub2proxy/internal/model"
	"sub2proxy/internal/store"
)

type fakeGroupResolver struct {
	groups map[int64]*model.NodeGroup
	nodes  map[int64][]model.Node
}

func (f *fakeGroupResolver) Get(id int64) (*model.NodeGroup, error) {
	g, ok := f.groups[id]
	if !ok {
		return nil, store.ErrNotFound
	}
	return g, nil
}

func (f *fakeGroupResolver) ResolveGroupNodes(groupID int64) ([]model.Node, error) {
	if _, ok := f.groups[groupID]; !ok {
		return nil, store.ErrNotFound
	}
	list := f.nodes[groupID]
	out := make([]model.Node, len(list))
	copy(out, list)
	return out, nil
}

func openTestStore(t *testing.T) (*store.Store, int64) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sub, err := st.CreateSubscription(model.SubscriptionRequest{
		Name:       "test-sub",
		URL:        "https://example.com/sub",
		SourceType: "http",
	})
	if err != nil {
		t.Fatalf("create subscription: %v", err)
	}
	return st, sub.ID
}

func seedNodes(t *testing.T, st *store.Store, subID int64, specs []model.Node) {
	t.Helper()
	parsed := make([]model.ParsedNode, 0, len(specs))
	for _, n := range specs {
		proto := n.Type
		if proto == "" {
			proto = "vless"
		}
		server := n.Server
		if server == "" {
			server = "1.2.3.4"
		}
		port := n.ServerPort
		if port == 0 {
			port = 443
		}
		parsed = append(parsed, model.ParsedNode{
			UID:               n.UID,
			Name:              n.Name,
			Type:              proto,
			Server:            server,
			ServerPort:        port,
			RawJSON:           fmt.Sprintf(`{"type":%q,"server":%q,"server_port":%d}`, proto, server, port),
			UnsupportedReason: n.UnsupportedReason,
		})
	}
	if _, _, err := st.ReplaceSubscriptionNodes(subID, parsed); err != nil {
		t.Fatalf("replace subscription nodes: %v", err)
	}
	now := time.Now().Unix()
	for _, n := range specs {
		if !n.Enabled || n.Favorite {
			en := n.Enabled
			fav := n.Favorite
			if _, err := st.UpdateNode(n.UID, model.NodeUpdateRequest{
				Enabled:  &en,
				Favorite: &fav,
			}); err != nil {
				t.Fatalf("update node %s: %v", n.UID, err)
			}
		}
		if n.Status != "" || n.LatencyMS > 0 {
			status := n.Status
			if status == "" {
				status = "unknown"
			}
			if err := st.UpdateNodeProbe(n.UID, status, n.LatencyMS, now); err != nil {
				t.Fatalf("update node probe %s: %v", n.UID, err)
			}
		}
		if n.ExitIP != "" {
			if err := st.UpdateNodeExitIP(n.UID, n.ExitIP, n.ExitCountry, n.ExitASN, now); err != nil {
				t.Fatalf("update node exit ip %s: %v", n.UID, err)
			}
		}
	}
}

func TestDynamicPoolKeepsEditsAndExclusionsAfterReopen(t *testing.T) {
	st, subID := openTestStore(t)
	spec := model.Node{UID: "node-1", Name: "One", Enabled: true}
	seedNodes(t, st, subID, []model.Node{spec})
	svc := NewService(st, nil, nil)
	freePort := func(string, int) bool { return true }
	svc.SetPortCheck(freePort)
	req := model.ProxyPoolRequest{
		Name: "dynamic", Kind: "batch", SourceType: "subscription", SourceID: subID,
		Protocol: "dual", StartPort: 28500, AuthMode: "random", SyncMode: "dynamic",
	}
	created, err := svc.CreatePool(req)
	if err != nil {
		t.Fatal(err)
	}
	bindings, err := svc.ListBindings(created.ID)
	if err != nil || len(bindings) != 2 {
		t.Fatalf("expected two protocol slots: %+v, %v", bindings, err)
	}
	port, protocol, listen := 28507, "http", "127.0.0.2"
	user, pass, disabled := "override", "new-credentials", false
	_, err = svc.UpdateBinding(bindings[0].ID, model.PortBindingUpdateRequest{
		Port: &port, Protocol: &protocol, Listen: &listen, Username: &user, Password: &pass, Enabled: &disabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteBinding(bindings[1].ID); err != nil {
		t.Fatal(err)
	}
	check := func(svc *Service) {
		t.Helper()
		current, err := svc.ListBindings(created.ID)
		if err != nil || len(current) != 1 {
			t.Fatalf("deleted slot reappeared: %+v, %v", current, err)
		}
		b := current[0]
		if b.Enabled || b.Port != port || b.Protocol != protocol || b.Listen != listen || b.Username != user || b.Password != pass {
			t.Fatalf("binding override was lost: %+v", b)
		}
	}
	if err := svc.ReconcileDynamicPools(); err != nil {
		t.Fatal(err)
	}
	check(svc)
	req.Enabled = &disabled
	if _, err := svc.UpdatePool(created.ID, req); err != nil {
		t.Fatal(err)
	}
	enabled := true
	req.Enabled = &enabled
	if _, err := svc.UpdatePool(created.ID, req); err != nil {
		t.Fatal(err)
	}
	check(svc)

	dbPath := st.DBPath()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc = NewService(st, nil, nil)
	svc.SetPortCheck(freePort)
	seedNodes(t, st, subID, nil)
	if err := svc.ReconcileDynamicPools(); err != nil {
		t.Fatal(err)
	}
	seedNodes(t, st, subID, []model.Node{spec})
	if err := svc.ReconcileDynamicPools(); err != nil {
		t.Fatal(err)
	}
	check(svc)
}

func TestBatchPoolAndStickyPortPreservation(t *testing.T) {
	st, subID := openTestStore(t)
	seedNodes(t, st, subID, []model.Node{
		{UID: "node-a", Name: "Node A", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 50},
		{UID: "node-b", Name: "Node B", Type: "trojan", Enabled: true, Status: "alive", LatencyMS: 80},
		{UID: "node-c", Name: "Node C", Type: "vmess", Enabled: true, Status: "alive", LatencyMS: 120},
	})

	changedCount := 0
	svc := NewService(st, nil, func() { changedCount++ })
	svc.SetPortCheck(func(string, int) bool { return true })

	p, err := svc.CreatePool(model.ProxyPoolRequest{
		Name:       "jp-batch",
		Kind:       "batch",
		SourceType: "subscription",
		SourceID:   subID,
		Protocol:   "mixed",
		Listen:     "127.0.0.1",
		StartPort:  20000,
		AuthMode:   "none",
		SyncMode:   "dynamic",
	})
	if err != nil {
		t.Fatalf("CreatePool failed: %v", err)
	}
	if p.BindingCount != 3 {
		t.Fatalf("expected 3 bindings, got %d", p.BindingCount)
	}
	if changedCount != 1 {
		t.Fatalf("expected onChanged called once, got %d", changedCount)
	}

	initialBindings, err := svc.ListBindings(p.ID)
	if err != nil {
		t.Fatalf("ListBindings failed: %v", err)
	}
	portByUID := make(map[string]int)
	for _, b := range initialBindings {
		portByUID[b.TargetRef] = b.Port
	}
	if portByUID["node-a"] != 20000 || portByUID["node-b"] != 20001 || portByUID["node-c"] != 20002 {
		t.Fatalf("unexpected initial port mapping: %+v", portByUID)
	}

	// Simulate subscription update: node-b removed, node-d added with LOWER latency (10ms) than node-a & node-c!
	// Sticky Port MUST preserve node-a (20000) and node-c (20002), and assign freed port 20001 to node-d!
	seedNodes(t, st, subID, []model.Node{
		{UID: "node-a", Name: "Node A", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 50},
		{UID: "node-c", Name: "Node C", Type: "vmess", Enabled: true, Status: "alive", LatencyMS: 120},
		{UID: "node-d", Name: "Node D", Type: "hysteria2", Enabled: true, Status: "alive", LatencyMS: 10},
		{UID: "node-e", Name: "Node E", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 20},
	})

	if err := svc.ReconcileDynamicPools(); err != nil {
		t.Fatalf("ReconcileDynamicPools failed: %v", err)
	}

	afterBindings, err := svc.ListBindings(p.ID)
	if err != nil {
		t.Fatalf("ListBindings after reconcile failed: %v", err)
	}
	afterPorts := make(map[string]int)
	for _, b := range afterBindings {
		afterPorts[b.TargetRef] = b.Port
	}
	if afterPorts["node-a"] != 20000 {
		t.Fatalf("expected sticky port 20000 for node-a, got %d", afterPorts["node-a"])
	}
	if afterPorts["node-c"] != 20002 {
		t.Fatalf("expected sticky port 20002 for node-c, got %d", afterPorts["node-c"])
	}
	if afterPorts["node-d"] != 20001 {
		t.Fatalf("expected freed port 20001 for node-d, got %d", afterPorts["node-d"])
	}
	if afterPorts["node-e"] != 20003 {
		t.Fatalf("expected next port 20003 for node-e, got %d", afterPorts["node-e"])
	}
	if _, exists := afterPorts["node-b"]; exists {
		t.Fatalf("expected removed node-b to have no binding")
	}
}

func TestDualProtocolAndRandomAuthStickyPreservation(t *testing.T) {
	st, subID := openTestStore(t)
	seedNodes(t, st, subID, []model.Node{
		{UID: "n1", Name: "N1", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 30},
		{UID: "n2", Name: "N2", Type: "trojan", Enabled: true, Status: "alive", LatencyMS: 60},
	})

	svc := NewService(st, nil, nil)
	svc.SetPortCheck(func(string, int) bool { return true })

	p, err := svc.CreatePool(model.ProxyPoolRequest{
		Name:       "dual-random",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "dual",
		Listen:     "127.0.0.1",
		StartPort:  21000,
		AuthMode:   "random",
		SyncMode:   "dynamic",
	})
	if err != nil {
		t.Fatalf("CreatePool dual failed: %v", err)
	}

	bindings, err := svc.ListBindings(p.ID)
	if err != nil {
		t.Fatalf("ListBindings failed: %v", err)
	}
	if len(bindings) != 4 {
		t.Fatalf("expected 4 bindings for 2 dual nodes, got %d", len(bindings))
	}

	userRe := regexp.MustCompile(`^u[0-9a-f]{6}$`)
	passRe := regexp.MustCompile(`^[0-9a-f]{12}$`)

	type nodeDual struct {
		socksPort int
		httpPort  int
		user      string
		pass      string
	}
	before := make(map[string]nodeDual)
	for _, b := range bindings {
		if !userRe.MatchString(b.Username) {
			t.Fatalf("unexpected random username format: %q", b.Username)
		}
		if !passRe.MatchString(b.Password) {
			t.Fatalf("unexpected random password format: %q", b.Password)
		}
		d := before[b.TargetRef]
		if d.user != "" && (d.user != b.Username || d.pass != b.Password) {
			t.Fatalf("dual pair for %s should share auth credentials: (%s,%s) vs (%s,%s)",
				b.TargetRef, d.user, d.pass, b.Username, b.Password)
		}
		d.user = b.Username
		d.pass = b.Password
		if b.Protocol == "socks" {
			d.socksPort = b.Port
		} else if b.Protocol == "http" {
			d.httpPort = b.Port
		} else {
			t.Fatalf("unexpected protocol %q in dual pool", b.Protocol)
		}
		before[b.TargetRef] = d
	}

	if before["n1"].user == before["n2"].user && before["n1"].pass == before["n2"].pass {
		t.Fatalf("expected distinct random credentials across different nodes")
	}
	if before["n1"].socksPort != 21000 || before["n1"].httpPort != 21001 ||
		before["n2"].socksPort != 21002 || before["n2"].httpPort != 21003 {
		t.Fatalf("unexpected dual ports: %+v", before)
	}

	// Add n3 and rebuild: n1 & n2 must preserve BOTH ports and BOTH random credentials!
	seedNodes(t, st, subID, []model.Node{
		{UID: "n1", Name: "N1", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 30},
		{UID: "n2", Name: "N2", Type: "trojan", Enabled: true, Status: "alive", LatencyMS: 60},
		{UID: "n3", Name: "N3", Type: "vmess", Enabled: true, Status: "alive", LatencyMS: 5},
	})

	if _, err := svc.RebuildPool(p.ID); err != nil {
		t.Fatalf("RebuildPool failed: %v", err)
	}

	afterBindings, err := svc.ListBindings(p.ID)
	if err != nil {
		t.Fatalf("ListBindings failed: %v", err)
	}
	if len(afterBindings) != 6 {
		t.Fatalf("expected 6 bindings after adding n3, got %d", len(afterBindings))
	}
	after := make(map[string]nodeDual)
	for _, b := range afterBindings {
		d := after[b.TargetRef]
		d.user = b.Username
		d.pass = b.Password
		if b.Protocol == "socks" {
			d.socksPort = b.Port
		} else if b.Protocol == "http" {
			d.httpPort = b.Port
		}
		after[b.TargetRef] = d
	}

	for _, uid := range []string{"n1", "n2"} {
		if after[uid] != before[uid] {
			t.Fatalf("sticky dual binding mutated for %s: before=%+v after=%+v", uid, before[uid], after[uid])
		}
	}
	if after["n3"].socksPort != 21004 || after["n3"].httpPort != 21005 {
		t.Fatalf("expected n3 to receive ports 21004/21005, got %+v", after["n3"])
	}
}

func TestBatchFilteringAndSorting(t *testing.T) {
	st, subID := openTestStore(t)
	seedNodes(t, st, subID, []model.Node{
		{UID: "n-disabled", Name: "Disabled", Type: "vless", Enabled: false, Status: "alive", LatencyMS: 10, ExitIP: "10.0.0.1"},
		{UID: "n-naive", Name: "EmbeddedUnsupported", Type: "naive", Enabled: true, Status: "alive", LatencyMS: 15, ExitIP: "10.0.0.2"},
		{UID: "n-unsup-reason", Name: "HasReason", Type: "vless", UnsupportedReason: "custom unsupported", Enabled: true, Status: "alive", LatencyMS: 12, ExitIP: "10.0.0.3"},
		{UID: "n-dead", Name: "Dead", Type: "vless", Enabled: true, Status: "dead", LatencyMS: 20, ExitIP: "10.0.0.4"},
		{UID: "n-slow", Name: "TooSlow", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 250, ExitIP: "10.0.0.5"},
		{UID: "n-dup-slow", Name: "DupSlow", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 90, ExitIP: "1.1.1.1"},
		{UID: "n-dup-fast", Name: "DupFast", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 30, ExitIP: "1.1.1.1"},
		{UID: "n-ok-mid", Name: "Mid", Type: "trojan", Enabled: true, Status: "alive", LatencyMS: 60, ExitIP: "2.2.2.2"},
		{UID: "n-ok-low-3", Name: "Third", Type: "vmess", Enabled: true, Status: "alive", LatencyMS: 110, ExitIP: "3.3.3.3"},
	})

	svc := NewService(st, nil, nil)
	svc.SetPortCheck(func(string, int) bool { return true })

	preview, err := svc.PreviewPool(model.ProxyPoolRequest{
		Name:         "filtered",
		Kind:         "batch",
		SourceType:   "all",
		Protocol:     "socks",
		StartPort:    22000,
		AliveOnly:    true,
		MaxLatencyMS: 150,
		DedupExitIP:  true,
		MaxCount:     2,
	})
	if err != nil {
		t.Fatalf("PreviewPool failed: %v", err)
	}
	if preview.PlannedCount != 2 || len(preview.Bindings) != 2 {
		t.Fatalf("expected 2 planned bindings, got %d (%+v)", preview.PlannedCount, preview.Bindings)
	}
	if preview.Bindings[0].TargetRef != "n-dup-fast" {
		t.Fatalf("expected first node n-dup-fast (30ms), got %s", preview.Bindings[0].TargetRef)
	}
	if preview.Bindings[1].TargetRef != "n-ok-mid" {
		t.Fatalf("expected second node n-ok-mid (60ms), got %s", preview.Bindings[1].TargetRef)
	}

	// Verify PreviewPool did NOT mutate the DB.
	pools, err := svc.ListPools()
	if err != nil {
		t.Fatalf("ListPools failed: %v", err)
	}
	if len(pools) != 0 {
		t.Fatalf("expected PreviewPool not to create any pools, found %d", len(pools))
	}
}

func TestBatchIncludesSSRAndSnellInEmbeddedMode(t *testing.T) {
	st, subID := openTestStore(t)
	seedNodes(t, st, subID, []model.Node{
		{UID: "n-ssr", Name: "SSR-Node", Type: "ssr", Enabled: true, Status: "alive", LatencyMS: 20, ExitIP: "10.1.0.1"},
		{UID: "n-snell", Name: "Snell-Node", Type: "snell", Enabled: true, Status: "alive", LatencyMS: 30, ExitIP: "10.1.0.2"},
		{UID: "n-naive", Name: "Naive-Node", Type: "naive", Enabled: true, Status: "alive", LatencyMS: 10, ExitIP: "10.1.0.3"},
	})

	svc := NewService(st, nil, nil)
	svc.SetPortCheck(func(string, int) bool { return true })

	preview, err := svc.PreviewPool(model.ProxyPoolRequest{
		Name:       "ssr-snell-batch",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "socks",
		StartPort:  22100,
		AliveOnly:  true,
	})
	if err != nil {
		t.Fatalf("PreviewPool failed: %v", err)
	}
	if preview.PlannedCount != 2 || len(preview.Bindings) != 2 {
		t.Fatalf("expected 2 planned bindings (ssr + snell), got %d (%+v)", preview.PlannedCount, preview.Bindings)
	}
	if preview.Bindings[0].TargetRef != "n-ssr" || preview.Bindings[1].TargetRef != "n-snell" {
		t.Fatalf("unexpected bindings order/targets: %+v", preview.Bindings)
	}
}

func TestPortConflictSkippingAndPreviewWarnings(t *testing.T) {
	st, subID := openTestStore(t)
	seedNodes(t, st, subID, []model.Node{
		{UID: "a", Name: "A", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 10},
		{UID: "b", Name: "B", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 20},
		{UID: "c", Name: "C", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 30},
	})

	// Simulate OS occupying ports 23001 and 23003.
	osBusy := map[int]bool{23001: true, 23003: true}
	svc := NewService(st, nil, nil)
	svc.SetPortCheck(func(_ string, port int) bool { return !osBusy[port] })

	// First create a pinned pool occupying DB port 23000.
	_, err := svc.CreatePool(model.ProxyPoolRequest{
		Name:      "pin-a",
		Kind:      "pinned",
		NodeUID:   "a",
		Protocol:  "mixed",
		FixedPort: 23000,
	})
	if err != nil {
		t.Fatalf("CreatePool pinned failed: %v", err)
	}

	preview, err := svc.PreviewPool(model.ProxyPoolRequest{
		Name:       "batch-skip",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "http",
		StartPort:  23000,
	})
	if err != nil {
		t.Fatalf("PreviewPool failed: %v", err)
	}
	// Expected ports:
	// 23000 -> skipped (DB conflict)
	// 23001 -> skipped (OS busy -> warning)
	// 23002 -> assigned to a
	// 23003 -> skipped (OS busy -> warning)
	// 23004 -> assigned to b
	// 23005 -> assigned to c
	if len(preview.Bindings) != 3 {
		t.Fatalf("expected 3 bindings, got %d", len(preview.Bindings))
	}
	gotPorts := []int{preview.Bindings[0].Port, preview.Bindings[1].Port, preview.Bindings[2].Port}
	wantPorts := []int{23002, 23004, 23005}
	for i := range wantPorts {
		if gotPorts[i] != wantPorts[i] {
			t.Fatalf("got ports %v, want %v", gotPorts, wantPorts)
		}
	}
	if len(preview.SkippedPorts) != 3 {
		t.Fatalf("expected 3 skipped ports (23000, 23001, 23003), got %v", preview.SkippedPorts)
	}
	if len(preview.Warnings) != 2 {
		t.Fatalf("expected 2 OS occupation warnings, got %v", preview.Warnings)
	}
	if !strings.Contains(preview.Warnings[0], "23001") || !strings.Contains(preview.Warnings[1], "23003") {
		t.Fatalf("unexpected warnings: %v", preview.Warnings)
	}
}

func TestGroupGatewayPinnedAndBindingConflict(t *testing.T) {
	st, subID := openTestStore(t)
	seedNodes(t, st, subID, []model.Node{
		{UID: "u1", Name: "JP-1", Type: "vless", Enabled: true, Status: "alive", LatencyMS: 40},
	})

	grp, err := st.CreateNodeGroup(model.NodeGroupRequest{
		Name: "Japan",
		Type: "urltest",
	}, false)
	if err != nil {
		t.Fatalf("CreateNodeGroup failed: %v", err)
	}

	resolver := &fakeGroupResolver{
		groups: map[int64]*model.NodeGroup{grp.ID: grp},
		nodes:  map[int64][]model.Node{grp.ID: {}},
	}

	svc := NewService(st, resolver, nil)
	svc.SetPortCheck(func(string, int) bool { return true })

	// 1. Group Gateway (dual protocol starting at fixed port 10810 -> 10810 socks, 10811 http).
	gw, err := svc.CreatePool(model.ProxyPoolRequest{
		Name:         "jp-gw",
		Kind:         "group_gateway",
		SourceID:     grp.ID,
		Protocol:     "dual",
		FixedPort:    10810,
		AuthMode:     "shared",
		AuthUsername: "alice",
		AuthPassword: "secret",
	})
	if err != nil {
		t.Fatalf("CreatePool group_gateway failed: %v", err)
	}
	gwBindings, err := svc.ListBindings(gw.ID)
	if err != nil {
		t.Fatalf("ListBindings failed: %v", err)
	}
	if len(gwBindings) != 2 {
		t.Fatalf("expected 2 dual bindings for gateway, got %d", len(gwBindings))
	}
	if gwBindings[0].Port != 10810 || gwBindings[0].Protocol != "socks" || gwBindings[0].TargetType != "group" || gwBindings[0].TargetRef != fmt.Sprintf("%d", grp.ID) {
		t.Fatalf("unexpected first gateway binding: %+v", gwBindings[0])
	}
	if gwBindings[1].Port != 10811 || gwBindings[1].Protocol != "http" || gwBindings[1].Username != "alice" || gwBindings[1].Password != "secret" {
		t.Fatalf("unexpected second gateway binding: %+v", gwBindings[1])
	}

	// 2. Pinned pool conflicting with gateway port 10810 MUST fail and roll back (no orphan pool in DB).
	if _, err := svc.CreatePool(model.ProxyPoolRequest{
		Name:      "pin-conflict",
		Kind:      "pinned",
		NodeUID:   "u1",
		Protocol:  "mixed",
		FixedPort: 10810,
	}); err == nil {
		t.Fatalf("expected port conflict error when creating pinned pool on 10810")
	}
	if _, err := st.GetProxyPoolByName("pin-conflict"); err != store.ErrNotFound {
		t.Fatalf("expected rolled back pool not to exist in DB, got err=%v", err)
	}

	// 3. Pinned pool on free port 10888 succeeds.
	pin, err := svc.CreatePool(model.ProxyPoolRequest{
		Name:      "pin-ok",
		Kind:      "pinned",
		NodeUID:   "u1",
		Protocol:  "mixed",
		FixedPort: 10888,
	})
	if err != nil {
		t.Fatalf("CreatePool pinned failed: %v", err)
	}
	pinBindings, err := svc.ListBindings(pin.ID)
	if err != nil || len(pinBindings) != 1 {
		t.Fatalf("expected 1 pinned binding, got %d (err=%v)", len(pinBindings), err)
	}
	if pinBindings[0].TargetType != "node" || pinBindings[0].TargetRef != "u1" || pinBindings[0].Port != 10888 {
		t.Fatalf("unexpected pinned binding: %+v", pinBindings[0])
	}

	// 4. UpdateBinding attempting to move 10888 -> 10810 MUST fail with port conflict.
	conflictPort := 10810
	if _, err := svc.UpdateBinding(pinBindings[0].ID, model.PortBindingUpdateRequest{
		Port: &conflictPort,
	}); err == nil {
		t.Fatalf("expected UpdateBinding conflict error when moving to port 10810")
	}

	// Moving to free port 10899 succeeds.
	freePort := 10899
	updated, err := svc.UpdateBinding(pinBindings[0].ID, model.PortBindingUpdateRequest{
		Port: &freePort,
	})
	if err != nil {
		t.Fatalf("UpdateBinding to free port failed: %v", err)
	}
	if updated.Port != 10899 {
		t.Fatalf("expected updated port 10899, got %d", updated.Port)
	}

	// 5. CreatePool with 0 eligible candidates rolls back cleanly.
	if _, err := svc.CreatePool(model.ProxyPoolRequest{
		Name:         "empty-batch",
		Kind:         "batch",
		SourceType:   "all",
		MaxLatencyMS: 1, // u1 is 40ms -> 0 candidates
	}); err == nil {
		t.Fatalf("expected error when batch pool has 0 eligible candidates")
	}
	if _, err := st.GetProxyPoolByName("empty-batch"); err != store.ErrNotFound {
		t.Fatalf("expected empty-batch to be rolled back, got err=%v", err)
	}
}
