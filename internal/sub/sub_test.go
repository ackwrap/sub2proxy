package sub

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2proxy/internal/model"
	"sub2proxy/internal/store"
)

const sampleClashYAML = `proxies:
  - name: "🇭🇰 HK-01"
    type: vless
    server: hk1.example.com
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    tls: true
    servername: hk1.example.com
  - name: "🇯🇵 JP-01"
    type: trojan
    server: jp1.example.com
    port: 443
    password: secret-jp-password
    sni: jp1.example.com
  - name: "🇺🇸 US-过期节点"
    type: trojan
    server: us1.example.com
    port: 443
    password: secret-us-password
    sni: us1.example.com
  - name: "🇸🇬 SG-01"
    type: ss
    server: sg1.example.com
    port: 8388
    cipher: aes-256-gcm
    password: sg-password
`

const sampleURIList = `vless://22222222-2222-2222-2222-222222222222@hk2.example.com:443?security=tls&sni=hk2.example.com#HK-Manual-1
trojan://pass123@jp2.example.com:443?sni=jp2.example.com#JP-Manual-2
trojan://pass456@us2.example.com:443?sni=us2.example.com#US-Expired
`

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "sub2proxy_sub_test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

func boolPtr(v bool) *bool { return &v }

func TestSyncRequiresLocalProxyWhenRequested(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(sampleURIList))
	}))
	defer server.Close()

	svc := New(openTestStore(t))
	sub, err := svc.Create(model.SubscriptionRequest{Name: "proxied", URL: server.URL, UseProxy: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Sync(context.Background(), sub.ID); err == nil || !strings.Contains(err.Error(), "none is active") {
		t.Fatalf("expected missing proxy error, got %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("subscription was fetched directly without the requested local proxy")
	}
}

func TestOversizedSyncPreservesExistingNodes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sampleURIList))
		chunk := strings.Repeat("#", 1024*1024)
		for written := 0; written < maxResponseBytes; written += len(chunk) {
			if _, err := w.Write([]byte(chunk)); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	st := openTestStore(t)
	svc := New(st)
	sub, err := svc.Create(model.SubscriptionRequest{Name: "oversized", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ReplaceSubscriptionNodes(sub.ID, []model.ParsedNode{{UID: "existing", Name: "existing"}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Sync(context.Background(), sub.ID); err == nil || !strings.Contains(err.Error(), "response exceeds") {
		t.Fatalf("expected size error, got %v", err)
	}
	nodes, err := st.ListNodesBySubscription(sub.ID)
	if err != nil || len(nodes) != 1 || nodes[0].UID != "existing" {
		t.Fatalf("oversized sync changed the old nodes: %+v, %v", nodes, err)
	}
}

func TestUserAgentOptions(t *testing.T) {
	opts := UserAgentOptions()
	if len(opts) < 6 {
		t.Fatalf("expected at least 6 UA options, got %d", len(opts))
	}
	labels := make(map[string]bool, len(opts))
	for _, o := range opts {
		if o.Label == "" || o.Value == "" {
			t.Fatalf("UA option missing label/value: %+v", o)
		}
		labels[o.Label] = true
	}
	for _, required := range []string{"Clash Meta", "Mihomo", "Clash Verge", "sing-box", "v2rayN", "Shadowrocket"} {
		if !labels[required] {
			t.Fatalf("missing expected UA preset %q", required)
		}
	}
}

func TestCRUDValidationAndNormalizeCron(t *testing.T) {
	st := openTestStore(t)
	svc := New(st)

	// Invalid include_regex rejected.
	if _, err := svc.Create(model.SubscriptionRequest{
		Name:         "Bad Regex",
		URL:          "https://example.com/sub",
		IncludeRegex: "[unclosed",
	}); err == nil {
		t.Fatal("expected error for invalid include_regex")
	}

	// Invalid exclude_regex rejected.
	if _, err := svc.Create(model.SubscriptionRequest{
		Name:         "Bad Exclude",
		URL:          "https://example.com/sub",
		ExcludeRegex: "(?P<bad",
	}); err == nil {
		t.Fatal("expected error for invalid exclude_regex")
	}

	// Invalid cron rejected.
	if _, err := svc.Create(model.SubscriptionRequest{
		Name:     "Bad Cron",
		URL:      "https://example.com/sub",
		SyncMode: "cron",
		CronExpr: "not a cron",
	}); err == nil {
		t.Fatal("expected error for invalid cron_expr")
	}

	// Valid shorthand intervals & 6-field cron accepted.
	for _, tc := range []struct {
		mode string
		expr string
		want string
	}{
		{"interval", "6h", "@every 6h"},
		{"interval", "12h", "@every 12h"},
		{"interval", "24h", "@every 24h"},
		{"cron", "0 0 */6 * * *", "0 0 */6 * * *"},
		{"cron", "*/30 * * * *", "0 */30 * * * *"},
		{"cron", "@every 2h", "@every 2h"},
	} {
		got, err := normalizeCronSpec(tc.mode, tc.expr)
		if err != nil {
			t.Fatalf("normalizeCronSpec(%q, %q) unexpected error: %v", tc.mode, tc.expr, err)
		}
		if got != tc.want {
			t.Fatalf("normalizeCronSpec(%q, %q) = %q, want %q", tc.mode, tc.expr, got, tc.want)
		}
	}

	// Create, Get, List, Update, Delete happy path.
	var changedCount atomic.Int32
	svc.SetOnNodesChanged(func() { changedCount.Add(1) })

	created, err := svc.Create(model.SubscriptionRequest{
		Name:         "Airport A",
		URL:          "https://example.com/sub",
		SyncMode:     "interval",
		CronExpr:     "6h",
		IncludeRegex: "HK|JP",
		ExcludeRegex: "过期",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.UserAgent != defaultUserAgent {
		t.Fatalf("expected default UA %q, got %q", defaultUserAgent, created.UserAgent)
	}

	got, err := svc.Get(created.ID)
	if err != nil || got.Name != "Airport A" {
		t.Fatalf("Get failed: %+v, %v", got, err)
	}

	updated, err := svc.Update(created.ID, model.SubscriptionRequest{
		Name:         "Airport A+",
		URL:          "https://example.com/sub2",
		SyncMode:     "cron",
		CronExpr:     "0 0 */12 * * *",
		IncludeRegex: "HK|JP|SG",
		ExcludeRegex: "免费",
	})
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if updated.Name != "Airport A+" || updated.CronExpr != "0 0 */12 * * *" {
		t.Fatalf("unexpected updated sub: %+v", updated)
	}

	list, err := svc.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("List failed: len=%d err=%v", len(list), err)
	}

	if err := svc.Delete(created.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if changedCount.Load() != 1 {
		t.Fatalf("expected onNodesChanged called once on delete, got %d", changedCount.Load())
	}
}

func TestSyncHTTPUserinfoRegexAndZeroNodeGuard(t *testing.T) {
	st := openTestStore(t)

	var (
		receivedUA   string
		responseBody = sampleClashYAML
		userinfoHdr  = "upload=1048576; download=2097152; total=10737418240; expire=1798761600"
		statusCode   = http.StatusOK
		mu           sync.Mutex
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		receivedUA = r.Header.Get("User-Agent")
		body := responseBody
		hdr := userinfoHdr
		code := statusCode
		mu.Unlock()

		if hdr != "" {
			w.Header().Set("Subscription-Userinfo", hdr)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	var (
		events       []string
		eventsMu     sync.Mutex
		nodesChanged atomic.Int32
	)
	svc := New(st,
		WithEventHandler(func(eventType string, data any) {
			eventsMu.Lock()
			events = append(events, eventType)
			eventsMu.Unlock()
		}),
		WithOnNodesChanged(func() {
			nodesChanged.Add(1)
		}),
	)

	subItem, err := svc.Create(model.SubscriptionRequest{
		Name:         "Test HTTP Sub",
		URL:          ts.URL,
		SourceType:   "http",
		UserAgent:    "mihomo/1.18.0",
		IncludeRegex: "HK|JP|US",
		ExcludeRegex: "过期",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// 1. Successful sync with Subscription-Userinfo & regex filtering.
	if err := svc.Sync(context.Background(), subItem.ID); err != nil {
		t.Fatalf("Sync failed: %v", err)
	}

	if receivedUA != "mihomo/1.18.0" {
		t.Fatalf("expected User-Agent mihomo/1.18.0, got %q", receivedUA)
	}

	refreshed, err := svc.Get(subItem.ID)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if refreshed.LastSyncStatus != "ok" {
		t.Fatalf("LastSyncStatus = %q, want ok", refreshed.LastSyncStatus)
	}
	if refreshed.TrafficUsedBytes != 1048576+2097152 {
		t.Fatalf("TrafficUsedBytes = %d, want %d", refreshed.TrafficUsedBytes, 1048576+2097152)
	}
	if refreshed.TrafficTotalBytes != 10737418240 {
		t.Fatalf("TrafficTotalBytes = %d, want 10737418240", refreshed.TrafficTotalBytes)
	}
	if refreshed.ExpireAt != 1798761600 {
		t.Fatalf("ExpireAt = %d, want 1798761600", refreshed.ExpireAt)
	}
	// sampleClashYAML has 4 nodes: HK, JP, US-过期, SG.
	// Include "HK|JP|US" keeps 3, Exclude "过期" removes US -> 2 nodes remain (HK, JP).
	if refreshed.NodeCount != 2 {
		t.Fatalf("NodeCount = %d, want 2", refreshed.NodeCount)
	}
	if nodesChanged.Load() != 1 {
		t.Fatalf("onNodesChanged called %d times, want 1", nodesChanged.Load())
	}

	hist, err := svc.ListSyncHistory(subItem.ID, 10)
	if err != nil || len(hist) != 1 {
		t.Fatalf("ListSyncHistory: len=%d err=%v", len(hist), err)
	}
	if hist[0].Status != "ok" || hist[0].ParsedCount != 4 || hist[0].FilteredCount != 2 || hist[0].AddedCount != 2 {
		t.Fatalf("unexpected sync history[0]: %+v", hist[0])
	}

	// 2. Zero-node safety guard (stage 1: empty / unparseable response preserves existing nodes).
	mu.Lock()
	responseBody = "not valid subscription data at all"
	mu.Unlock()

	err = svc.Sync(context.Background(), subItem.ID)
	if err == nil {
		t.Fatal("expected error when subscription parses 0 nodes")
	}
	if !strings.Contains(err.Error(), "0 nodes") {
		t.Fatalf("expected clear zero-node error, got: %v", err)
	}
	nodesAfterEmpty, err := st.ListNodesBySubscription(subItem.ID)
	if err != nil {
		t.Fatalf("ListNodesBySubscription failed: %v", err)
	}
	if len(nodesAfterEmpty) != 2 {
		t.Fatalf("expected 2 previous nodes preserved after 0-parsed sync, got %d", len(nodesAfterEmpty))
	}
	refreshed, _ = svc.Get(subItem.ID)
	if refreshed.LastSyncStatus != "error" {
		t.Fatalf("LastSyncStatus = %q, want error", refreshed.LastSyncStatus)
	}

	// 3. Zero-node safety guard (stage 2: nodes parsed > 0, but regex filters everything to 0).
	mu.Lock()
	responseBody = sampleClashYAML
	mu.Unlock()
	if _, err := svc.Update(subItem.ID, model.SubscriptionRequest{
		Name:         "Test HTTP Sub",
		URL:          ts.URL,
		SourceType:   "http",
		IncludeRegex: "ANTARCTICA_ONLY",
	}); err != nil {
		t.Fatalf("Update failed: %v", err)
	}

	err = svc.Sync(context.Background(), subItem.ID)
	if err == nil {
		t.Fatal("expected error when regex filters all nodes to 0")
	}
	nodesAfterFilterZero, err := st.ListNodesBySubscription(subItem.ID)
	if err != nil {
		t.Fatalf("ListNodesBySubscription failed: %v", err)
	}
	if len(nodesAfterFilterZero) != 2 {
		t.Fatalf("expected 2 previous nodes preserved after 0-filtered sync, got %d", len(nodesAfterFilterZero))
	}

	hist, err = svc.ListSyncHistory(subItem.ID, 10)
	if err != nil || len(hist) != 3 {
		t.Fatalf("expected 3 sync history records, got %d (err=%v)", len(hist), err)
	}
	if hist[0].Status != "error" || hist[0].ParsedCount != 4 || hist[0].FilteredCount != 0 {
		t.Fatalf("unexpected latest sync history: %+v", hist[0])
	}
	if nodesChanged.Load() != 1 {
		t.Fatalf("onNodesChanged should not fire on failed syncs; got %d", nodesChanged.Load())
	}

	eventsMu.Lock()
	eventCount := len(events)
	eventsMu.Unlock()
	if eventCount < 6 {
		t.Fatalf("expected at least 6 subscription.sync events (syncing + result x 3), got %d", eventCount)
	}
}

func TestSyncUseProxyTransport(t *testing.T) {
	st := openTestStore(t)

	var proxyHit atomic.Bool
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit.Store(true)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sampleClashYAML))
	}))
	defer proxySrv.Close()

	svc := New(st, WithProxyURLProvider(func() string {
		return proxySrv.URL
	}))

	subItem, err := svc.Create(model.SubscriptionRequest{
		Name:       "Proxied Sub",
		URL:        "http://target.invalid/subscription.yaml",
		SourceType: "http",
		UseProxy:   true,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if err := svc.Sync(context.Background(), subItem.ID); err != nil {
		t.Fatalf("Sync via proxy failed: %v", err)
	}
	if !proxyHit.Load() {
		t.Fatal("expected HTTP request to be routed through proxyURLProvider")
	}
	nodes, err := st.ListNodesBySubscription(subItem.ID)
	if err != nil || len(nodes) != 4 {
		t.Fatalf("expected all 4 valid nodes synced via proxy, got %d (err=%v)", len(nodes), err)
	}
}

func TestConcurrentSyncPrevented(t *testing.T) {
	st := openTestStore(t)

	started := make(chan struct{})
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sampleClashYAML))
	}))
	defer ts.Close()

	svc := New(st)
	subItem, err := svc.Create(model.SubscriptionRequest{
		Name:       "Slow Sub",
		URL:        ts.URL,
		SourceType: "http",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- svc.Sync(context.Background(), subItem.ID)
	}()

	<-started
	dupErr := svc.Sync(context.Background(), subItem.ID)
	if !errors.Is(dupErr, ErrSyncInProgress) {
		t.Fatalf("expected ErrSyncInProgress for concurrent sync, got %v", dupErr)
	}

	close(release)
	if err := <-errCh; err != nil {
		t.Fatalf("first Sync failed: %v", err)
	}
}

func TestFileSourceSyncAndSyncAll(t *testing.T) {
	st := openTestStore(t)
	svc := New(st)

	filePath := filepath.Join(t.TempDir(), "local-sub.yaml")
	if err := os.WriteFile(filePath, []byte(sampleClashYAML), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	fileSub, err := svc.Create(model.SubscriptionRequest{
		Name:         "Local File Sub",
		URL:          filePath,
		SourceType:   "file",
		IncludeRegex: "shadowsocks|vless", // matches by type!
	})
	if err != nil {
		t.Fatalf("Create file sub failed: %v", err)
	}

	// Disabled HTTP sub should be skipped by SyncAll.
	_, err = svc.Create(model.SubscriptionRequest{
		Name:       "Disabled Sub",
		URL:        "http://127.0.0.1:1/unreachable",
		SourceType: "http",
		Enabled:    boolPtr(false),
	})
	if err != nil {
		t.Fatalf("Create disabled sub failed: %v", err)
	}

	// Manual sub should also be skipped by SyncAll.
	if _, err := svc.ImportManual(model.ManualImportRequest{
		Name:    "My Manual",
		Content: sampleURIList,
	}); err != nil {
		t.Fatalf("ImportManual failed: %v", err)
	}

	if err := svc.SyncAll(context.Background()); err != nil {
		t.Fatalf("SyncAll failed: %v", err)
	}

	fileNodes, err := st.ListNodesBySubscription(fileSub.ID)
	if err != nil {
		t.Fatalf("ListNodesBySubscription failed: %v", err)
	}
	// sampleClashYAML has 1 vless + 1 ss (shadowsocks) = 2 nodes matching type regex.
	if len(fileNodes) != 2 {
		t.Fatalf("expected 2 nodes from file sub matching shadowsocks|vless, got %d", len(fileNodes))
	}
}

func TestImportManualContentAndFile(t *testing.T) {
	st := openTestStore(t)
	var changed atomic.Int32
	svc := New(st, WithOnNodesChanged(func() { changed.Add(1) }))

	// 1. Raw content import with exclude_regex.
	resp, err := svc.ImportManual(model.ManualImportRequest{
		Name:         "Manual Batch",
		Content:      sampleURIList,
		ExcludeRegex: "Expired",
	})
	if err != nil {
		t.Fatalf("ImportManual content failed: %v", err)
	}
	if resp.Imported != 2 || resp.Skipped != 1 || resp.SubscriptionID <= 0 {
		t.Fatalf("unexpected ImportManual response: %+v", resp)
	}
	if changed.Load() != 1 {
		t.Fatalf("expected onNodesChanged=1, got %d", changed.Load())
	}

	// 2. Local file import into same manual subscription.
	fPath := filepath.Join(t.TempDir(), "manual.yaml")
	if err := os.WriteFile(fPath, []byte(sampleClashYAML), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	resp2, err := svc.ImportManual(model.ManualImportRequest{
		Name:         "Manual Batch",
		FilePath:     fPath,
		IncludeRegex: "sg1\\.example\\.com", // matches by server!
	})
	if err != nil {
		t.Fatalf("ImportManual file failed: %v", err)
	}
	if resp2.SubscriptionID != resp.SubscriptionID {
		t.Fatalf("expected upsert into same manual sub %d, got %d", resp.SubscriptionID, resp2.SubscriptionID)
	}
	if resp2.Imported != 1 || resp2.Skipped != 3 {
		t.Fatalf("unexpected file ImportManual response: %+v", resp2)
	}

	allManual, err := st.ListNodesBySubscription(resp.SubscriptionID)
	if err != nil {
		t.Fatalf("ListNodesBySubscription failed: %v", err)
	}
	if len(allManual) != 3 {
		t.Fatalf("expected 3 total manual nodes (2 + 1), got %d", len(allManual))
	}
}

func TestPreviewFilterByContentAndSubscription(t *testing.T) {
	st := openTestStore(t)
	svc := New(st)

	// 1. Preview raw content.
	prev, err := svc.PreviewFilter(model.FilterPreviewRequest{
		Content:      sampleClashYAML,
		IncludeRegex: "HK|JP|SG",
		ExcludeRegex: "SG",
	})
	if err != nil {
		t.Fatalf("PreviewFilter content failed: %v", err)
	}
	if prev.Total != 4 || prev.Matched != 2 || prev.Excluded != 2 || len(prev.Items) != 2 {
		t.Fatalf("unexpected PreviewFilter content result: %+v", prev)
	}

	// 2. Preview existing subscription's stored nodes.
	imp, err := svc.ImportManual(model.ManualImportRequest{
		Name:    "Preview Source",
		Content: sampleURIList,
	})
	if err != nil {
		t.Fatalf("ImportManual failed: %v", err)
	}

	prevSub, err := svc.PreviewFilter(model.FilterPreviewRequest{
		SubscriptionID: imp.SubscriptionID,
		IncludeRegex:   "trojan",
		ExcludeRegex:   "Expired",
	})
	if err != nil {
		t.Fatalf("PreviewFilter subscription failed: %v", err)
	}
	if prevSub.Total != 3 || prevSub.Matched != 1 || prevSub.Excluded != 2 {
		t.Fatalf("unexpected PreviewFilter sub result: %+v", prevSub)
	}
	if prevSub.Items[0].Name != "JP-Manual-2" {
		t.Fatalf("expected JP-Manual-2, got %q", prevSub.Items[0].Name)
	}
}

func TestSchedulerLifecycleAndRefresh(t *testing.T) {
	st := openTestStore(t)

	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(sampleClashYAML))
	}))
	defer ts.Close()

	svc := New(st)
	sub1, err := svc.Create(model.SubscriptionRequest{
		Name:       "Fast Interval",
		URL:        ts.URL,
		SourceType: "http",
		SyncMode:   "interval",
		CronExpr:   "1s",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	if err := svc.StartScheduler(); err != nil {
		t.Fatalf("StartScheduler failed: %v", err)
	}
	defer svc.StopScheduler()

	if svc.ScheduledCount() != 1 {
		t.Fatalf("ScheduledCount = %d, want 1", svc.ScheduledCount())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && hits.Load() == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if hits.Load() == 0 {
		t.Fatal("expected scheduled job to execute at least once within 3s")
	}

	// Turning sync_mode off removes the job on RefreshSchedule.
	if _, err := svc.Update(sub1.ID, model.SubscriptionRequest{
		Name:       "Fast Interval",
		URL:        ts.URL,
		SourceType: "http",
		SyncMode:   "off",
	}); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if svc.ScheduledCount() != 0 {
		t.Fatalf("ScheduledCount after disabling = %d, want 0", svc.ScheduledCount())
	}
}

func TestBuiltinJunkFilterDefaultAndToggle(t *testing.T) {
	const junkAndRealYAML = `proxies:
  - name: "剩余流量：120GB"
    type: trojan
    server: notice1.example.com
    port: 443
    password: p1
  - name: "套餐到期：2027-12-31"
    type: trojan
    server: notice2.example.com
    port: 443
    password: p2
  - name: "官网地址：example.com"
    type: trojan
    server: notice3.example.com
    port: 443
    password: p3
  - name: "防失联TG群"
    type: trojan
    server: notice4.example.com
    port: 443
    password: p4
  - name: "Traffic Left 99GB"
    type: trojan
    server: notice5.example.com
    port: 443
    password: p5
  - name: "🇭🇰 HK-01 低流量试用线路"
    type: vless
    server: hk1.example.com
    port: 443
    uuid: 11111111-1111-1111-1111-111111111111
    tls: true
    servername: hk1.example.com
  - name: "JP-01"
    type: trojan
    server: official.example.com
    port: 443
    password: secret-jp-official-host
    sni: official.example.com
  - name: "🇺🇸 US-01"
    type: ss
    server: us1.example.com
    port: 8388
    cipher: aes-256-gcm
    password: us-password
`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(junkAndRealYAML))
	}))
	defer ts.Close()

	st := openTestStore(t)
	svc := New(st)

	// Verify BuiltinJunkFilter defaults to true.
	settings, err := st.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings failed: %v", err)
	}
	if !settings.BuiltinJunkFilter {
		t.Fatalf("expected BuiltinJunkFilter to default to true")
	}

	subItem, err := svc.Create(model.SubscriptionRequest{
		Name:       "Junk Filter Sub",
		URL:        ts.URL,
		SourceType: "http",
	})
	if err != nil {
		t.Fatalf("Create subscription failed: %v", err)
	}

	// 1. Default BuiltinJunkFilter=true strips all 5 junk nodes while keeping real HK/JP/US nodes
	//    including JP-01 whose server hostname contains "official".
	if err := svc.Sync(context.Background(), subItem.ID); err != nil {
		t.Fatalf("Sync with default junk filter failed: %v", err)
	}

	keptNodes, err := st.ListNodesBySubscription(subItem.ID)
	if err != nil {
		t.Fatalf("ListNodesBySubscription failed: %v", err)
	}
	if len(keptNodes) != 3 {
		t.Fatalf("expected 3 real nodes kept with BuiltinJunkFilter=true, got %d: %+v", len(keptNodes), keptNodes)
	}
	byName := make(map[string]model.Node, len(keptNodes))
	for _, n := range keptNodes {
		byName[n.Name] = n
	}
	for _, wantName := range []string{"🇭🇰 HK-01 低流量试用线路", "JP-01", "🇺🇸 US-01"} {
		if _, ok := byName[wantName]; !ok {
			t.Fatalf("expected real node %q to be kept; got %+v", wantName, byName)
		}
	}
	if byName["JP-01"].Server != "official.example.com" {
		t.Fatalf("expected JP-01 server official.example.com to be preserved, got %q", byName["JP-01"].Server)
	}

	// An invalid regex left by an older daemon must not silently disable filtering.
	invalid := settings
	invalid.BuiltinJunkRegex = "["
	if err := st.SaveSettings(invalid); err != nil {
		t.Fatal(err)
	}
	if err := svc.Sync(context.Background(), subItem.ID); err == nil {
		t.Fatal("sync succeeded with an invalid legacy filter")
	}
	keptNodes, err = st.ListNodesBySubscription(subItem.ID)
	if err != nil || len(keptNodes) != 3 {
		t.Fatalf("invalid legacy filter changed the existing nodes: %+v, %v", keptNodes, err)
	}

	// 2. Disabling BuiltinJunkFilter preserves all 8 nodes (5 junk + 3 real).
	settings.BuiltinJunkFilter = false
	if err := st.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings(BuiltinJunkFilter=false) failed: %v", err)
	}

	if err := svc.Sync(context.Background(), subItem.ID); err != nil {
		t.Fatalf("Sync with BuiltinJunkFilter=false failed: %v", err)
	}

	allNodes, err := st.ListNodesBySubscription(subItem.ID)
	if err != nil {
		t.Fatalf("ListNodesBySubscription after disabling junk filter failed: %v", err)
	}
	if len(allNodes) != 8 {
		t.Fatalf("expected all 8 nodes preserved when BuiltinJunkFilter=false, got %d", len(allNodes))
	}
}
