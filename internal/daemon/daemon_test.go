package daemon

import (
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
)

func TestLogStoreRingBufferAndRedaction(t *testing.T) {
	hub := control.NewEventHub()
	defer hub.Close()

	secretToken := "super-secret-bearer-token-1234567890"
	ls := NewLogStore(3, hub, secretToken)
	errLogPath := filepath.Join(t.TempDir(), "sub2proxy-error.log")
	if got := ls.SetErrorLogFile(errLogPath, ""); got != errLogPath {
		t.Fatalf("expected error log path %q, got %q", errLogPath, got)
	}
	defer ls.CloseErrorLog()

	ls.Add("app", "info", "auth", "token="+secretToken)
	ls.Add("core", "warn", "sing-box", "url http://alice:topsecret@127.0.0.1:8080")
	ls.Add("app", "error", "reconcile", "uuid 123e4567-e89b-12d3-a456-426614174000 failed")
	ls.Add("app", "info", "export", "exported 2 rows")

	rawErrLog, err := os.ReadFile(errLogPath)
	if err != nil {
		t.Fatalf("read error log file: %v", err)
	}
	errContent := string(rawErrLog)
	if strings.Contains(errContent, "exported 2 rows") || strings.Contains(errContent, "topsecret") || strings.Contains(errContent, "123e4567-e89b-12d3-a456-426614174000") || strings.Contains(errContent, secretToken) {
		t.Fatalf("unexpected info or unredacted secret in error log: %q", errContent)
	}
	if !strings.Contains(errContent, "[WARN] [core/sing-box]") || !strings.Contains(errContent, "[ERROR] [app/reconcile]") {
		t.Fatalf("expected warn/error lines in error log, got: %q", errContent)
	}

	all := ls.List("", "", 0)
	if len(all) != 3 {
		t.Fatalf("expected ring buffer capacity 3, got %d entries", len(all))
	}
	if all[0].ID != 2 || all[1].ID != 3 || all[2].ID != 4 {
		t.Fatalf("expected retained IDs [2 3 4], got [%d %d %d]", all[0].ID, all[1].ID, all[2].ID)
	}
	if strings.Contains(all[0].Message, "topsecret") {
		t.Fatalf("expected password in URL to be redacted, got %q", all[0].Message)
	}
	if strings.Contains(all[1].Message, "123e4567-e89b-12d3-a456-426614174000") {
		t.Fatalf("expected UUID to be redacted, got %q", all[1].Message)
	}

	// Explicit secret redaction check.
	ls.Add("app", "debug", "test", "raw "+secretToken+" leaked")
	debugLogs := ls.List("debug", "", 0)
	if len(debugLogs) != 1 {
		t.Fatalf("expected 1 debug log, got %d", len(debugLogs))
	}
	if strings.Contains(debugLogs[0].Message, secretToken) {
		t.Fatalf("expected explicit secret to be redacted, got %q", debugLogs[0].Message)
	}

	// Keyword & limit filtering.
	limited := ls.List("", "", 2)
	if len(limited) != 2 || limited[0].ID != 4 || limited[1].ID != 5 {
		t.Fatalf("unexpected limited entries: %+v", limited)
	}
	kw := ls.List("", "export", 0)
	if len(kw) != 1 || kw[0].Module != "export" {
		t.Fatalf("unexpected keyword filter result: %+v", kw)
	}

	ls.Clear()
	if got := ls.List("", "", 0); len(got) != 0 {
		t.Fatalf("expected empty logs after Clear, got %d", len(got))
	}
}

func TestDaemonSingleInstanceLockAndDiscovery(t *testing.T) {
	dataDir := t.TempDir()
	p, err := paths.Resolve(dataDir)
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}

	d1, err := New(Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("New d1: %v", err)
	}
	if err := d1.Start(context.Background()); err != nil {
		t.Fatalf("Start d1: %v", err)
	}
	defer func() { _ = d1.Stop() }()

	info := d1.RuntimeInfo()
	if len(info.Token) != 64 {
		t.Fatalf("expected 64-char hex bearer token, got len=%d", len(info.Token))
	}
	if info.ControlAddr == "" {
		t.Fatalf("expected non-empty control_addr")
	}

	// Auto-discovery via control.DiscoverClient.
	client, discovered, err := control.DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient: %v", err)
	}
	if discovered.ControlAddr != info.ControlAddr || discovered.Token != info.Token {
		t.Fatalf("discovered runtime info mismatch: got %+v, want %+v", discovered, info)
	}

	status, err := client.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.PID != os.Getpid() || status.Version != Version || status.DataDir != p.DataDir {
		t.Fatalf("unexpected status: %+v", status)
	}
	if !status.CoreRunning {
		t.Fatalf("expected embedded sing-box core to be running, core_error=%q", status.CoreError)
	}

	// Second daemon on the same data directory must fail fast due to daemon.lock.
	d2, err := New(Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("New d2: %v", err)
	}
	if err := d2.Start(context.Background()); err == nil {
		_ = d2.Stop()
		t.Fatalf("expected second daemon on same data dir to fail acquiring daemon.lock")
	}

	// Stop d1 -> runtime file removed -> lock released -> d3 can start cleanly.
	if err := d1.Stop(); err != nil {
		t.Fatalf("Stop d1: %v", err)
	}
	if _, err := os.Stat(p.RuntimePath()); !os.IsNotExist(err) {
		t.Fatalf("expected daemon.runtime.json to be removed on shutdown, err=%v", err)
	}

	d3, err := New(Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("New d3: %v", err)
	}
	if err := d3.Start(context.Background()); err != nil {
		t.Fatalf("Start d3 after d1 stop: %v", err)
	}
	if err := d3.Stop(); err != nil {
		t.Fatalf("Stop d3: %v", err)
	}
}

func TestSettingsFailuresKeepWorkingCoreAndFeed(t *testing.T) {
	d, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	rt := d.RuntimeInfo()
	client := control.NewClient(rt.ControlAddr, rt.Token)
	settings, err := client.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.FeedAPIEnabled, settings.FeedAPIListen = true, "127.0.0.1:0"
	settings, err = client.SaveSettings(settings)
	if err != nil {
		t.Fatal(err)
	}
	oldCore := string(d.coreMgr.ActiveConfig())
	oldFeed := d.feedServer.ListenAddr()
	if oldCore == "" || oldFeed == "" {
		t.Fatal("test requires an active core and feed")
	}
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	for _, tc := range []struct{ listen, mode, bin string }{
		{listen: "0.0.0.0:0", mode: "embedded"},
		{listen: occupied.Addr().String(), mode: "embedded"},
		{listen: "localhost:0", mode: "external", bin: filepath.Join(t.TempDir(), "missing-sing-box")},
	} {
		request := settings
		request.FeedAPIListen, request.EngineMode, request.ExternalSingboxBin = tc.listen, tc.mode, tc.bin
		if _, err := client.SaveSettings(request); err == nil {
			t.Fatalf("invalid settings were accepted: %+v", tc)
		}
		got, err := client.GetSettings()
		if err != nil || got != settings {
			t.Fatalf("failed save changed stored settings: %+v, %v", got, err)
		}
		if !d.coreMgr.IsRunning() || string(d.coreMgr.ActiveConfig()) != oldCore || d.feedServer.ListenAddr() != oldFeed {
			t.Fatal("failed save disrupted the working core or feed")
		}
	}
	feedClient := &http.Client{Timeout: 5 * time.Second}
	feedReq, err := http.NewRequest(http.MethodGet, "http://"+oldFeed+"/proxies.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	feedReq.Header.Set("Authorization", "Bearer "+d.RuntimeInfo().Token)
	response, err := feedClient.Do(feedReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("old feed returned HTTP %d", response.StatusCode)
	}
	invalid := settings
	invalid.BuiltinJunkRegex = "["
	if _, err := client.SaveSettings(invalid); err == nil || !strings.Contains(err.Error(), "invalid builtin_junk_regex") {
		t.Fatalf("invalid filter was accepted: %v", err)
	}
	if stored, err := client.GetSettings(); err != nil || stored.BuiltinJunkRegex != settings.BuiltinJunkRegex {
		t.Fatalf("invalid filter changed stored settings: %+v, %v", stored, err)
	}
	settings.FeedAPIEnabled = false
	if _, err := client.SaveSettings(settings); err != nil || d.feedServer.IsRunning() {
		t.Fatalf("failed to disable the feed: %v", err)
	}
}

func TestReconcileSkipsUnchangedCoreAndDoesNotExportUnloadedGateway(t *testing.T) {
	d, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer d.Stop()
	if err := d.Reload(); err != nil {
		t.Fatal(err)
	}
	logs, err := d.ListLogs("", "core reloaded (", 0)
	if err != nil || len(logs) != 1 {
		t.Fatalf("unchanged config restarted core; log entries: %+v, %v", logs, err)
	}
	group, err := d.CreateGroup(model.NodeGroupRequest{Name: "empty", Type: "selector"})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := d.CreatePool(model.ProxyPoolRequest{
		Name: "gateway", Kind: "group_gateway", SourceID: group.ID, FixedPort: pickFreeStartPort(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Reload(); err != nil {
		t.Fatal(err)
	}
	got, err := d.Export(model.ExportRequest{Format: "json", ScopePoolID: pool.ID, AliveOnly: true})
	if err != nil || got.RowCount != 0 {
		t.Fatalf("unloaded gateway was exported: %+v, %v", got, err)
	}
}

func TestDaemonFullWorkflowEndToEnd(t *testing.T) {
	dataDir := t.TempDir()
	p, err := paths.Resolve(dataDir)
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}

	d, err := New(Options{DataDir: dataDir})
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start daemon: %v", err)
	}
	defer func() { _ = d.Stop() }()

	client, _, err := control.DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient: %v", err)
	}

	// Subscribe to WebSocket events to verify live event broadcast.
	evCtx, evCancel := context.WithCancel(context.Background())
	defer evCancel()
	eventsCh, _ := client.SubscribeEvents(evCtx)

	// 1. Manual import of two valid nodes (HK + JP).
	rawNodes := strings.Join([]string{
		"ss://YWVzLTI1Ni1nY206cGFzc3dvcmQx@198.51.100.10:8388#HK-Edge-01",
		"ss://YWVzLTI1Ni1nY206cGFzc3dvcmQy@198.51.100.11:8389#JP-Tokyo-01",
	}, "\n")
	importResp, err := client.ImportManual(model.ManualImportRequest{
		Name:    "test-manual",
		Content: rawNodes,
	})
	if err != nil {
		t.Fatalf("ImportManual: %v", err)
	}
	if importResp.Imported != 2 {
		t.Fatalf("expected 2 imported nodes, got %+v", importResp)
	}

	nodes, err := client.ListNodes(model.NodeFilter{})
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 stored nodes, got %d", len(nodes))
	}

	// EncodeNodeURI check.
	uri, err := client.EncodeNodeURI(nodes[0].UID)
	if err != nil || !strings.HasPrefix(uri, "ss://") {
		t.Fatalf("EncodeNodeURI failed: uri=%q err=%v", uri, err)
	}

	// 2. AutoGroup (may already be populated by AutoGroupOnSync during ImportManual).
	agRes, err := client.AutoGroup(model.AutoGroupRequest{})
	if err != nil {
		t.Fatalf("AutoGroup: %v", err)
	}
	if agRes.Created+agRes.Skipped < 4 {
		t.Fatalf("expected at least 4 auto groups (HK, JP, 自动选择, 全部节点), got %+v", agRes)
	}

	groups, err := client.ListGroups()
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	var allNodesGroupID int64
	var hkGroupID int64
	for _, g := range groups {
		switch g.Name {
		case "全部节点":
			allNodesGroupID = g.ID
		case "香港节点":
			hkGroupID = g.ID
		}
	}
	if allNodesGroupID == 0 || hkGroupID == 0 {
		t.Fatalf("expected both '全部节点' and '香港节点' groups, got %+v", groups)
	}

	// ListNodes filtered by GroupID.
	hkNodes, err := client.ListNodes(model.NodeFilter{GroupID: hkGroupID})
	if err != nil {
		t.Fatalf("ListNodes(GroupID=HK): %v", err)
	}
	if len(hkNodes) != 1 || !strings.Contains(hkNodes[0].Name, "HK") {
		t.Fatalf("expected 1 HK node in 香港节点 group, got %+v", hkNodes)
	}

	// 3. Create batch mixed proxy pool starting on an available port block.
	startPort := pickFreeStartPort(t)
	createdPool, err := client.CreatePool(model.ProxyPoolRequest{
		Name:       "mixed-batch",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "mixed",
		Listen:     "127.0.0.1",
		StartPort:  startPort,
		SyncMode:   "dynamic",
	})
	if err != nil {
		t.Fatalf("CreatePool: %v", err)
	}
	if createdPool.BindingCount != 2 {
		t.Fatalf("expected 2 bindings in pool, got %+v", createdPool)
	}

	bindings, err := client.ListBindings(createdPool.ID)
	if err != nil {
		t.Fatalf("ListBindings: %v", err)
	}
	if len(bindings) != 2 {
		t.Fatalf("expected 2 port bindings, got %d", len(bindings))
	}

	// 4. Reload synchronously and verify embedded sing-box is running & listening on bound ports.
	if err := client.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	status, err := client.Status()
	if err != nil {
		t.Fatalf("Status after reload: %v", err)
	}
	if !status.CoreRunning || status.BindingCount != 2 {
		t.Fatalf("expected running core with 2 bindings, got %+v", status)
	}
	if _, err := os.Stat(p.CoreConfigPath()); err != nil {
		t.Fatalf("expected active sing-box config at %s: %v", p.CoreConfigPath(), err)
	}

	for _, b := range bindings {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(b.Port))
		conn, dialErr := net.DialTimeout("tcp", addr, 2*time.Second)
		if dialErr != nil {
			t.Fatalf("expected embedded sing-box listening on %s: %v", addr, dialErr)
		}
		_ = conn.Close()
	}

	// 5. Selector hot-switch via Clash API without core restart.
	if err := client.SelectGroupNode(allNodesGroupID, nodes[1].UID); err != nil {
		t.Fatalf("SelectGroupNode: %v", err)
	}

	// 6. Export CSV with UTF-8 BOM.
	exportResp, err := client.Export(model.ExportRequest{
		Format:   "csv",
		Template: "standard",
		PoolName: "mixed-batch",
		UTF8BOM:  true,
	})
	if err != nil {
		t.Fatalf("Export CSV: %v", err)
	}
	if exportResp.RowCount != 2 {
		t.Fatalf("expected 2 exported rows, got %+v", exportResp)
	}
	if !strings.HasPrefix(exportResp.Content, "\xEF\xBB\xBF") {
		t.Fatalf("expected UTF-8 BOM prefix in exported CSV")
	}
	csvReader := csv.NewReader(strings.NewReader(strings.TrimPrefix(exportResp.Content, "\xEF\xBB\xBF")))
	records, err := csvReader.ReadAll()
	if err != nil {
		t.Fatalf("parse exported CSV: %v", err)
	}
	if len(records) != 3 { // header + 2 rows
		t.Fatalf("expected 3 CSV lines (header + 2 rows), got %d", len(records))
	}

	// 7. Create auto-sync ExportTarget and verify file is written & synced on Reload.
	exportFile := filepath.Join(p.ExportDir(), "auto-proxies.csv")
	target, err := client.CreateExportTarget(model.ExportTarget{
		Name:        "auto-csv",
		FilePath:    exportFile,
		Format:      "csv",
		Template:    "standard",
		ScopePoolID: createdPool.ID,
		UTF8BOM:     true,
		AutoSync:    true,
	})
	if err != nil {
		t.Fatalf("CreateExportTarget: %v", err)
	}
	if target.LastRowCount != 2 || target.LastError != "" {
		t.Fatalf("expected auto-sync export target to run immediately with 2 rows, got %+v", target)
	}
	rawExported, err := os.ReadFile(exportFile)
	if err != nil {
		t.Fatalf("read auto-exported file: %v", err)
	}
	if !strings.HasPrefix(string(rawExported), "\xEF\xBB\xBF") || !strings.Contains(string(rawExported), strconv.Itoa(bindings[0].Port)) {
		t.Fatalf("unexpected auto-exported CSV contents: %q", string(rawExported))
	}

	// Trigger Reload again and ensure auto-export still succeeds.
	if err := client.Reload(); err != nil {
		t.Fatalf("second Reload: %v", err)
	}

	// 8. Enable FeedServer via SaveSettings and query /proxies.csv & /health.
	settings, err := client.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	settings.FeedAPIEnabled = true
	settings.FeedAPIListen = "127.0.0.1:0"
	savedSettings, err := client.SaveSettings(settings)
	if err != nil {
		t.Fatalf("SaveSettings(FeedAPIEnabled=true): %v", err)
	}
	if !savedSettings.FeedAPIEnabled {
		t.Fatalf("expected FeedAPIEnabled=true in saved settings")
	}

	status, err = client.Status()
	if err != nil {
		t.Fatalf("Status after enabling feed: %v", err)
	}
	if !status.FeedAPIEnabled || status.FeedAPIListen == "" {
		t.Fatalf("expected running FeedAPI with bound address, got %+v", status)
	}

	feedClient := &http.Client{
		Transport: &http.Transport{Proxy: nil},
		Timeout:   5 * time.Second,
	}
	feedReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/proxies.csv", status.FeedAPIListen), nil)
	if err != nil {
		t.Fatalf("new feed request: %v", err)
	}
	feedReq.Header.Set("Authorization", "Bearer "+d.RuntimeInfo().Token)
	feedResp, err := feedClient.Do(feedReq)
	if err != nil {
		t.Fatalf("GET /proxies.csv: %v", err)
	}
	feedBody, _ := io.ReadAll(feedResp.Body)
	_ = feedResp.Body.Close()
	if feedResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /proxies.csv status=%d body=%s", feedResp.StatusCode, string(feedBody))
	}
	if !strings.Contains(string(feedBody), strconv.Itoa(bindings[0].Port)) || !strings.Contains(string(feedBody), strconv.Itoa(bindings[1].Port)) {
		t.Fatalf("expected feed /proxies.csv to contain bound ports %d and %d, got:\n%s", bindings[0].Port, bindings[1].Port, string(feedBody))
	}

	healthResp, err := feedClient.Get(fmt.Sprintf("http://%s/health", status.FeedAPIListen))
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	_ = healthResp.Body.Close()
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status=%d", healthResp.StatusCode)
	}

	// 9. BackupDB with default path.
	backupPath, err := client.BackupDB("")
	if err != nil {
		t.Fatalf("BackupDB: %v", err)
	}
	if !strings.HasPrefix(backupPath, p.BackupDir()) {
		t.Fatalf("expected default backup under %s, got %s", p.BackupDir(), backupPath)
	}
	if st, err := os.Stat(backupPath); err != nil || st.Size() == 0 {
		t.Fatalf("expected non-empty backup db at %s: err=%v", backupPath, err)
	}

	// 10. Logs check and verify at least one WebSocket event was received.
	logs, err := client.ListLogs("", "", 50)
	if err != nil || len(logs) == 0 {
		t.Fatalf("expected non-empty daemon logs, len=%d err=%v", len(logs), err)
	}

	gotEvent := false
	deadline := time.After(500 * time.Millisecond)
	for !gotEvent {
		select {
		case _, ok := <-eventsCh:
			if !ok {
				break
			}
			gotEvent = true
		case <-deadline:
			goto doneEvents
		}
	}
doneEvents:
	if !gotEvent {
		t.Fatalf("expected at least one WebSocket event from daemon EventHub")
	}

	// 11. StopDaemon graceful cleanup via HTTP control API.
	if err := client.StopDaemon(); err != nil {
		t.Fatalf("StopDaemon: %v", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- d.Wait()
	}()
	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("daemon Wait returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("daemon did not shut down within 10s after StopDaemon()")
	}

	if _, err := os.Stat(p.RuntimePath()); !os.IsNotExist(err) {
		t.Fatalf("expected daemon.runtime.json removed after StopDaemon, err=%v", err)
	}
	if _, _, err := control.DiscoverClient(p); err == nil {
		t.Fatalf("expected DiscoverClient to fail after StopDaemon")
	}
}

func TestDaemonRunForegroundAndDebounceReconcile(t *testing.T) {
	dataDir := t.TempDir()
	p, err := paths.Resolve(dataDir)
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- RunForeground(ctx, Options{DataDir: dataDir})
	}()

	// Wait until daemon is discoverable via daemon.runtime.json.
	var client *control.Client
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, _, err := control.DiscoverClient(p)
		if err == nil {
			client = c
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("RunForeground daemon did not become discoverable: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Subscribe to events and verify debounced reconcile + traffic.tick work automatically.
	evCtx, evCancel := context.WithCancel(context.Background())
	defer evCancel()
	eventsCh, _ := client.SubscribeEvents(evCtx)

	rawNodes := "ss://YWVzLTI1Ni1nY206cGFzc3dvcmQz@198.51.100.12:8390#SG-Edge-01\n"
	if _, err := client.ImportManual(model.ManualImportRequest{
		Name:    "fg-manual",
		Content: rawNodes,
	}); err != nil {
		t.Fatalf("ImportManual: %v", err)
	}

	startPort := pickFreeStartPort(t)
	if _, err := client.CreatePool(model.ProxyPoolRequest{
		Name:       "fg-pool",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "mixed",
		Listen:     "127.0.0.1",
		StartPort:  startPort,
		SyncMode:   "dynamic",
	}); err != nil {
		t.Fatalf("CreatePool: %v", err)
	}

	// Do NOT call Reload(): wait for debounced reconcile (250ms) to open the bound port
	// and traffic monitor to emit a "traffic.tick" event.
	gotTrafficTick := false
	portReady := false
	waitDeadline := time.After(4 * time.Second)
	checkTicker := time.NewTicker(100 * time.Millisecond)
	defer checkTicker.Stop()

	for !gotTrafficTick || !portReady {
		select {
		case evt, ok := <-eventsCh:
			if !ok {
				goto doneWait
			}
			if evt.Type == "traffic.tick" {
				gotTrafficTick = true
			}
		case <-checkTicker.C:
			if !portReady {
				conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", startPort), 200*time.Millisecond)
				if err == nil {
					_ = conn.Close()
					portReady = true
				}
			}
		case <-waitDeadline:
			goto doneWait
		}
	}
doneWait:
	if !portReady {
		t.Fatalf("debounced reconcile did not open bound port %d within 4s", startPort)
	}
	if !gotTrafficTick {
		t.Fatalf("expected traffic.tick event from Clash API traffic monitor within 4s")
	}

	// Cancel RunForeground context and verify clean shutdown.
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("RunForeground returned error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("RunForeground did not exit within 10s after context cancel")
	}

	if _, err := os.Stat(p.RuntimePath()); !os.IsNotExist(err) {
		t.Fatalf("expected daemon.runtime.json removed after RunForeground exit, err=%v", err)
	}
}

func pickFreeStartPort(t *testing.T) int {
	t.Helper()
	// Try to find a port where port and port+1 are both free on 127.0.0.1.
	for attempt := 0; attempt < 30; attempt++ {
		ln1, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			continue
		}
		port := ln1.Addr().(*net.TCPAddr).Port
		ln2, err2 := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port+1))
		_ = ln1.Close()
		if err2 == nil {
			_ = ln2.Close()
			return port
		}
	}
	t.Fatal("failed to allocate two consecutive free loopback ports")
	return 0
}

func TestAutoGroupOnSyncToggleAndGroupUpdatedEvent(t *testing.T) {
	d, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start daemon: %v", err)
	}
	defer func() { _ = d.Stop() }()

	rt := d.RuntimeInfo()
	client := control.NewClient(rt.ControlAddr, rt.Token)

	// 1. Disable AutoGroupOnSync -> importing nodes should not auto-create groups.
	settings, err := client.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if !settings.AutoGroupOnSync {
		t.Fatalf("expected AutoGroupOnSync to default to true")
	}
	settings.AutoGroupOnSync = false
	if _, err := client.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings(AutoGroupOnSync=false): %v", err)
	}

	if _, err := client.ImportManual(model.ManualImportRequest{
		Name:    "manual-no-autogroup",
		Content: "ss://YWVzLTI1Ni1nY206cGFzc3dvcmQx@198.51.100.20:8388#HK-01\n",
	}); err != nil {
		t.Fatalf("ImportManual (disabled auto-group): %v", err)
	}
	groups, err := client.ListGroups()
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	if len(groups) != 0 {
		t.Fatalf("expected 0 groups when AutoGroupOnSync=false, got %d", len(groups))
	}

	// 2. Re-enable AutoGroupOnSync -> importing a JP node auto-creates groups and emits group.updated.
	settings.AutoGroupOnSync = true
	if _, err := client.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings(AutoGroupOnSync=true): %v", err)
	}

	evCtx, evCancel := context.WithCancel(context.Background())
	defer evCancel()
	eventsCh, _ := client.SubscribeEvents(evCtx)

	if _, err := client.ImportManual(model.ManualImportRequest{
		Name:    "manual-with-autogroup",
		Content: "ss://YWVzLTI1Ni1nY206cGFzc3dvcmQy@198.51.100.21:8389#JP-01\n",
	}); err != nil {
		t.Fatalf("ImportManual (enabled auto-group): %v", err)
	}

	groups, err = client.ListGroups()
	if err != nil {
		t.Fatalf("ListGroups after auto-group: %v", err)
	}
	if len(groups) < 4 {
		t.Fatalf("expected at least 4 auto-created groups (HK, JP, 自动选择, 全部节点), got %d: %+v", len(groups), groups)
	}

	sawGroupUpdated := false
	deadline := time.After(1 * time.Second)
	for !sawGroupUpdated {
		select {
		case evt, ok := <-eventsCh:
			if !ok {
				goto doneWait
			}
			if evt.Type == "group.updated" {
				sawGroupUpdated = true
			}
		case <-deadline:
			goto doneWait
		}
	}
doneWait:
	if !sawGroupUpdated {
		t.Fatalf("expected group.updated WebSocket event when AutoGroupOnSync creates groups")
	}
}

func TestDynamicMaxCountPoolReconcilesOnProbeStateChange(t *testing.T) {
	d, err := New(Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New daemon: %v", err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("Start daemon: %v", err)
	}
	defer func() { _ = d.Stop() }()

	rt := d.RuntimeInfo()
	client := control.NewClient(rt.ControlAddr, rt.Token)

	// Import 2 nodes initially unprobed (status=unknown, latency=0).
	if _, err := client.ImportManual(model.ManualImportRequest{
		Name: "maxcount-reconcile",
		Content: strings.Join([]string{
			"ss://YWVzLTI1Ni1nY206cGFzc3dvcmQx@198.51.100.31:8388#US-Node-A",
			"ss://YWVzLTI1Ni1nY206cGFzc3dvcmQy@198.51.100.32:8389#US-Node-B",
		}, "\n"),
	}); err != nil {
		t.Fatalf("ImportManual: %v", err)
	}

	nodes, err := client.ListNodes(model.NodeFilter{})
	if err != nil || len(nodes) != 2 {
		t.Fatalf("ListNodes: len=%d err=%v", len(nodes), err)
	}
	// Sort by UID ascending to identify which node initially wins the single MaxCount=1 slot.
	firstUID, secondUID := nodes[0].UID, nodes[1].UID
	if secondUID < firstUID {
		firstUID, secondUID = secondUID, firstUID
	}

	startPort := pickFreeStartPort(t)
	en := true
	poolItem, err := client.CreatePool(model.ProxyPoolRequest{
		Name:       "pool-max1",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "mixed",
		Listen:     "127.0.0.1",
		StartPort:  startPort,
		MaxCount:   1,
		SyncMode:   "dynamic",
		Enabled:    &en,
	})
	if err != nil {
		t.Fatalf("CreatePool: %v", err)
	}

	bindings, err := client.ListBindings(poolItem.ID)
	if err != nil || len(bindings) != 1 {
		t.Fatalf("expected 1 initial binding, got %d (err=%v)", len(bindings), err)
	}
	if bindings[0].TargetRef != firstUID {
		t.Fatalf("expected initial unprobed binding to pick lower UID %s, got %s", firstUID, bindings[0].TargetRef)
	}

	// Simulate probe completion where secondUID is fast & alive (30ms) while firstUID is slow (4000ms).
	now := time.Now().Unix()
	if err := d.store.UpdateNodeProbe(firstUID, "alive", 4000, now); err != nil {
		t.Fatalf("UpdateNodeProbe firstUID: %v", err)
	}
	if err := d.store.UpdateNodeProbe(secondUID, "alive", 30, now); err != nil {
		t.Fatalf("UpdateNodeProbe secondUID: %v", err)
	}
	d.onProbeStateChanged()

	deadline := time.Now().Add(4 * time.Second)
	promoted := false
	for time.Now().Before(deadline) {
		bList, err := client.ListBindings(poolItem.ID)
		if err == nil && len(bList) == 1 && bList[0].TargetRef == secondUID {
			promoted = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !promoted {
		bList, _ := client.ListBindings(poolItem.ID)
		t.Fatalf("expected dynamic MaxCount pool to promote faster 30ms node %s after probe, bindings=%+v", secondUID, bList)
	}
}

func TestEmitChangedCoreWarningsDeduplicatesRepeatedWarnings(t *testing.T) {
	hub := control.NewEventHub()
	defer hub.Close()

	d := &Daemon{
		logs: NewLogStore(50, hub),
	}

	d.emitChangedCoreWarnings([]string{"warn-a", "warn-b", "warn-a"})
	if got := len(d.logs.List("warn", "", 0)); got != 2 {
		t.Fatalf("expected 2 unique warnings on first reconcile, got %d", got)
	}

	// Re-emitting identical warnings should not append duplicate log entries.
	d.emitChangedCoreWarnings([]string{"warn-a", "warn-b"})
	if got := len(d.logs.List("warn", "", 0)); got != 2 {
		t.Fatalf("expected unchanged warnings to be suppressed, got %d log entries", got)
	}

	// A newly introduced warning should still be logged once.
	d.emitChangedCoreWarnings([]string{"warn-b", "warn-c"})
	if got := len(d.logs.List("warn", "", 0)); got != 3 {
		t.Fatalf("expected new warning warn-c to be logged (total 3), got %d", got)
	}
}
