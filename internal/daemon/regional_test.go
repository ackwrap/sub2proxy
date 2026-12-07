package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"sub2proxy/internal/model"
)

func TestRegionalLaunchScopesGroupsPoolsAndCSV(t *testing.T) {
	d, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()

	a, err := d.ImportManual(model.ManualImportRequest{Name: "A", Content: "trojan://a@192.0.2.1:443#JP-A"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := d.ImportManual(model.ManualImportRequest{Name: "B", Content: "trojan://b@192.0.2.2:443#JP-B"})
	if err != nil {
		t.Fatal(err)
	}
	bNodes, err := d.store.ListNodesBySubscription(b.SubscriptionID)
	if err != nil || len(bNodes) != 1 {
		t.Fatalf("expected one B node: %+v, %v", bNodes, err)
	}
	groupA, err := d.store.CreateNodeGroup(model.NodeGroupRequest{
		Name: "Japan A", Type: "selector", FilterInclude: "JP",
		RegionalTemplate: "日本节点", RegionalSubscriptionID: a.SubscriptionID,
		PinnedNodeUIDs: []string{bNodes[0].UID},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	manual, err := d.CreatePool(model.ProxyPoolRequest{
		Name: "manual JP", Kind: "group_gateway", SourceID: groupA.ID, FixedPort: pickFreeStartPort(t),
		AuthMode: "shared", AuthUsername: "manual-user", AuthPassword: "manual-fixture-password",
	})
	if err != nil {
		t.Fatal(err)
	}

	req := model.RegionalLaunchRequest{
		SubscriptionID: a.SubscriptionID, StartPort: pickFreeStartPort(t),
		ExportCSVPath: filepath.Join(t.TempDir(), "region.csv"),
	}
	first, err := d.StartRegionalProxies(ctx, req)
	if err != nil || first.TotalBindings != 1 || first.PoolsCreated != 1 {
		t.Fatalf("expected one regional A binding: %+v, %v", first, err)
	}
	if first.Bindings[0].PoolID == manual.ID || first.Bindings[0].TargetRef != strconv.FormatInt(groupA.ID, 10) {
		t.Fatal("regional launch adopted the manual pool or selected the wrong group")
	}
	nodes, err := d.groupSvc.ResolveGroupNodes(groupA.ID)
	if err != nil || len(nodes) != 1 || nodes[0].SubscriptionID != a.SubscriptionID {
		t.Fatalf("regional scope admitted another subscription's pinned node: %+v, %v", nodes, err)
	}
	raw, err := os.ReadFile(req.ExportCSVPath)
	if err != nil || first.Export == nil || first.Export.RowCount != 1 || strings.Contains(string(raw), "manual-fixture-password") {
		t.Fatalf("regional CSV included bindings outside the launch: %v", err)
	}

	second, err := d.StartRegionalProxies(ctx, model.RegionalLaunchRequest{SubscriptionID: b.SubscriptionID})
	if err != nil || second.TotalBindings != 1 || second.Bindings[0].TargetRef == first.Bindings[0].TargetRef {
		t.Fatalf("subscription B should have its own JP group and binding: %+v, %v", second, err)
	}

	req.Protocol, req.AuthMode, req.AuthUsername, req.AuthPassword = "socks", "shared", "new-user", "new-fixture-password"
	req.ExportCSVPath = ""
	updated, err := d.StartRegionalProxies(ctx, req)
	if err != nil || updated.PoolsUpdated != 1 || len(updated.Bindings) != 1 {
		t.Fatalf("expected an updated A pool: %+v, %v", updated, err)
	}
	current := updated.Bindings[0]
	if current.PoolID != first.Bindings[0].PoolID || current.Port != first.Bindings[0].Port ||
		current.Username != req.AuthUsername || current.Password != req.AuthPassword || current.Protocol != req.Protocol {
		t.Fatalf("sticky regional port did not apply requested protocol and authentication: %+v", current)
	}

	batchReq := model.RegionalLaunchRequest{SubscriptionID: b.SubscriptionID, Mode: "batch"}
	batch, err := d.StartRegionalProxies(ctx, batchReq)
	if err != nil || batch.TotalBindings != 1 {
		t.Fatalf("expected one active regional batch port: %+v, %v", batch, err)
	}
	batchReq.AliveOnly = true
	if _, err := d.StartRegionalProxies(ctx, batchReq); err == nil {
		t.Fatal("launch with no qualifying nodes reported success")
	}
	bindings, err := d.ListBindings(batch.Bindings[0].PoolID)
	if err != nil || len(bindings) != 1 || !bindings[0].SameListener(batch.Bindings[0]) {
		t.Fatalf("failed update removed the old binding: %+v, %v", bindings, err)
	}
}

func TestRegionalCancelDuringAllocationDoesNotCreatePoolOrFile(t *testing.T) {
	d, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	sub, err := d.ImportManual(model.ManualImportRequest{Name: "local fixture", Content: "trojan://a@192.0.2.1:443#JP-A"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.poolSvc.SetPortCheck(func(string, int) bool {
		cancel()
		return true
	})
	path := filepath.Join(t.TempDir(), "canceled.csv")
	_, err = d.StartRegionalProxies(ctx, model.RegionalLaunchRequest{SubscriptionID: sub.SubscriptionID, ExportCSVPath: path})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "1 group(s) created") {
		t.Fatalf("expected cancellation with partial result information, got %v", err)
	}
	if pools, err := d.ListPools(); err != nil || len(pools) != 0 {
		t.Fatalf("canceled launch created a pool: %+v, %v", pools, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("canceled launch wrote the CSV: %v", err)
	}
}

func TestRegionalLaunchReportsPortsSkippedByCore(t *testing.T) {
	d, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	sub, err := d.ImportManual(model.ManualImportRequest{
		Name: "Mixed compatibility",
		Content: `proxies:
  - name: JP supported
    type: socks5
    server: 192.0.2.1
    port: 1080
  - name: US unsupported
    type: ssr
    server: 192.0.2.2
    port: 1080
    cipher: unsupported-fixture
    password: fixture
    protocol: origin
    obfs: plain
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "partial.csv")
	res, err := d.StartRegionalProxies(ctx, model.RegionalLaunchRequest{
		SubscriptionID: sub.SubscriptionID, StartPort: pickFreeStartPort(t), ExportCSVPath: path,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.PoolsCreated != 2 || res.TotalBindings != 1 || res.Export == nil || res.Export.RowCount != 1 {
		t.Fatalf("expected two configured pools and one loaded, exported binding: %+v", res)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "美国节点") ||
		!strings.Contains(res.Warnings[0], "was not loaded by the core") {
		t.Fatalf("expected a warning naming the unavailable US gateway: %v", res.Warnings)
	}
}
