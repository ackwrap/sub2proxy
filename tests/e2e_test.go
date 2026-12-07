package tests

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/proxy"

	"sub2proxy/internal/control"
	"sub2proxy/internal/daemon"
	"sub2proxy/internal/exporter"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
)

// miniSocks5Server is a tiny RFC 1928 SOCKS5 server (no-auth, CONNECT IPv4/domain/IPv6)
// used strictly as a local synthetic upstream proxy node in E2E tests.
type miniSocks5Server struct {
	ln      net.Listener
	wg      sync.WaitGroup
	handled atomic.Int64
	closed  atomic.Bool
}

func startMiniSocks5Server(t *testing.T) *miniSocks5Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mini socks5: %v", err)
	}
	s := &miniSocks5Server{ln: ln}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				s.handleConn(c)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		s.Close()
	})
	return s
}

func (s *miniSocks5Server) Port() int {
	return s.ln.Addr().(*net.TCPAddr).Port
}

func (s *miniSocks5Server) HandledCount() int64 {
	return s.handled.Load()
}

func (s *miniSocks5Server) Close() {
	if s.closed.Swap(true) {
		return
	}
	_ = s.ln.Close()
	s.wg.Wait()
}

func (s *miniSocks5Server) handleConn(client net.Conn) {
	defer func() { _ = client.Close() }()
	_ = client.SetDeadline(time.Now().Add(10 * time.Second))

	// Greeting: VER(1), NMETHODS(1), METHODS(N)
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(client, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(client, methods); err != nil {
		return
	}
	// Reply: VER=5, METHOD=0x00 (No Authentication Required)
	if _, err := client.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	// Request: VER(1), CMD(1), RSV(1), ATYP(1)
	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(client, reqHdr); err != nil {
		return
	}
	if reqHdr[0] != 0x05 || reqHdr[1] != 0x01 { // Only CONNECT
		_, _ = client.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	var host string
	switch reqHdr[3] {
	case 0x01: // IPv4
		ip := make([]byte, 4)
		if _, err := io.ReadFull(client, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	case 0x03: // Domain
		lenBuf := make([]byte, 1)
		if _, err := io.ReadFull(client, lenBuf); err != nil {
			return
		}
		dom := make([]byte, int(lenBuf[0]))
		if _, err := io.ReadFull(client, dom); err != nil {
			return
		}
		host = string(dom)
	case 0x04: // IPv6
		ip := make([]byte, 16)
		if _, err := io.ReadFull(client, ip); err != nil {
			return
		}
		host = net.IP(ip).String()
	default:
		_, _ = client.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(client, portBuf); err != nil {
		return
	}
	port := binary.BigEndian.Uint16(portBuf)
	targetAddr := net.JoinHostPort(host, strconv.Itoa(int(port)))

	upstream, err := net.DialTimeout("tcp", targetAddr, 5*time.Second)
	if err != nil {
		_, _ = client.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer func() { _ = upstream.Close() }()

	// Success reply
	if _, err := client.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
		return
	}
	_ = client.SetDeadline(time.Time{})
	s.handled.Add(1)

	var pipeWG sync.WaitGroup
	pipeWG.Add(2)
	go func() {
		defer pipeWG.Done()
		_, _ = io.Copy(upstream, client)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer pipeWG.Done()
		_, _ = io.Copy(client, upstream)
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	pipeWG.Wait()
}

// pickFreeStartPort finds a contiguous range of unused localhost TCP ports for tests.
func pickFreeStartPort(t *testing.T, count int) int {
	t.Helper()
	for base := 36000; base < 55000; base += 100 {
		ok := true
		var held []net.Listener
		for i := 0; i < count; i++ {
			ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", base+i))
			if err != nil {
				ok = false
				break
			}
			held = append(held, ln)
		}
		for _, ln := range held {
			_ = ln.Close()
		}
		if ok {
			return base
		}
	}
	t.Fatalf("could not find %d free contiguous TCP ports", count)
	return 0
}

func TestFullPipelineE2E(t *testing.T) {
	// 1. Synthetic local HTTP target server (NO external internet calls).
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geoip":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ip":"203.0.113.42","country_code":"JP","asn":"AS64500"}`))
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("SUB2PROXY-E2E-OK"))
		}
	}))
	defer targetSrv.Close()

	// 2. Two minimal local RFC 1928 SOCKS5 servers acting as synthetic JP & US upstream nodes.
	jpUpstream := startMiniSocks5Server(t)
	usUpstream := startMiniSocks5Server(t)

	// 3. Mock HTTP subscription server serving Clash YAML + Subscription-Userinfo header.
	clashYAML := fmt.Sprintf(`proxies:
  - name: "JP Tokyo 01"
    type: socks5
    server: 127.0.0.1
    port: %d
    udp: false
  - name: "US West 01"
    type: socks5
    server: 127.0.0.1
    port: %d
    udp: false
`, jpUpstream.Port(), usUpstream.Port())

	subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		w.Header().Set("Subscription-Userinfo", "upload=1073741824; download=2147483648; total=10737418240; expire=1893456000")
		_, _ = w.Write([]byte(clashYAML))
	}))
	defer subSrv.Close()

	// 4. Start real Daemon 1 on an isolated TempDir.
	dataDir := t.TempDir()
	p, err := paths.Resolve(dataDir)
	if err != nil {
		t.Fatalf("paths.Resolve: %v", err)
	}

	d1, err := daemon.New(daemon.Options{
		DataDir:     dataDir,
		ControlAddr: "127.0.0.1:0",
		Version:     "e2e-1.0.0",
	})
	if err != nil {
		t.Fatalf("daemon.New (d1): %v", err)
	}
	if err := d1.Start(context.Background()); err != nil {
		t.Fatalf("d1.Start: %v", err)
	}
	d1Stopped := false
	defer func() {
		if !d1Stopped {
			_ = d1.Stop()
		}
	}()

	// Connect via control.DiscoverClient(p).
	client, info, err := control.DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient (d1): %v", err)
	}
	if info.DataDir != p.DataDir {
		t.Fatalf("unexpected RuntimeInfo DataDir: got %q want %q", info.DataDir, p.DataDir)
	}

	// Configure settings: disable BypassLAN so loopback test target traverses the upstream SOCKS5 proxy,
	// and point ProbeTestURL / ExitIPURL at our local mock target server.
	settings, err := client.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	settings.BypassLAN = false
	settings.ProbeTestURL = targetSrv.URL + "/test"
	settings.ExitIPURL = targetSrv.URL + "/geoip"
	settings.ProbeTimeoutMS = 5000
	settings.ProbeConcurrency = 4
	if _, err := client.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// Step 1: Create subscription & sync -> verify nodes + traffic/expire metadata persisted in SQLite.
	enabled := true
	createdSub, err := client.CreateSubscription(model.SubscriptionRequest{
		Name:       "e2e-sub",
		URL:        subSrv.URL,
		SourceType: "http",
		SyncMode:   "off",
		Enabled:    &enabled,
	})
	if err != nil {
		t.Fatalf("CreateSubscription: %v", err)
	}
	if err := client.SyncSubscription(createdSub.ID); err != nil {
		t.Fatalf("SyncSubscription: %v", err)
	}

	subs, err := client.ListSubscriptions()
	if err != nil {
		t.Fatalf("ListSubscriptions: %v", err)
	}
	if len(subs) != 1 {
		t.Fatalf("expected 1 subscription, got %d", len(subs))
	}
	gotSub := subs[0]
	const expectedUsed = int64(1073741824 + 2147483648)
	const expectedTotal = int64(10737418240)
	const expectedExpire = int64(1893456000)
	if gotSub.NodeCount != 2 {
		t.Fatalf("expected sub node_count=2, got %d", gotSub.NodeCount)
	}
	if gotSub.TrafficUsedBytes != expectedUsed || gotSub.TrafficTotalBytes != expectedTotal || gotSub.ExpireAt != expectedExpire {
		t.Fatalf("unexpected subscription metadata: used=%d total=%d expire=%d",
			gotSub.TrafficUsedBytes, gotSub.TrafficTotalBytes, gotSub.ExpireAt)
	}

	nodes, err := client.ListNodes(model.NodeFilter{})
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 nodes stored in SQLite, got %d", len(nodes))
	}

	// Step 2: Run AutoGroup -> verify regional groups exist (AutoGroupOnSync may already have created them).
	agRes, err := client.AutoGroup(model.AutoGroupRequest{})
	if err != nil {
		t.Fatalf("AutoGroup: %v", err)
	}
	if agRes.Created+agRes.Skipped < 4 {
		t.Fatalf("expected >=4 auto groups, got %+v", agRes)
	}
	groups, err := client.ListGroups()
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	groupNames := make(map[string]model.NodeGroup, len(groups))
	for _, g := range groups {
		groupNames[g.Name] = g
	}
	for _, reqName := range []string{"日本节点", "美国节点", "自动选择", "全部节点"} {
		if _, ok := groupNames[reqName]; !ok {
			t.Fatalf("expected AutoGroup %q to exist; got groups: %v", reqName, groupNames)
		}
	}

	// Step 3: Create Batch Pool (dual protocol + random auth + dynamic sync).
	startPort := pickFreeStartPort(t, 12)
	createdPool, err := client.CreatePool(model.ProxyPoolRequest{
		Name:       "e2e-dual-pool",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "dual",
		Listen:     "127.0.0.1",
		StartPort:  startPort,
		AuthMode:   "random",
		SyncMode:   "dynamic",
		Enabled:    &enabled,
	})
	if err != nil {
		t.Fatalf("CreatePool: %v", err)
	}
	// Reload synchronously so embedded sing-box binds all listeners immediately.
	if err := client.Reload(); err != nil {
		t.Fatalf("Reload after CreatePool: %v", err)
	}

	bindings, err := client.ListBindings(createdPool.ID)
	if err != nil {
		t.Fatalf("ListBindings: %v", err)
	}
	if len(bindings) != 4 {
		t.Fatalf("expected 4 bindings (2 nodes x dual socks+http), got %d", len(bindings))
	}

	protoCount := map[string]int{}
	nodeProtos := map[string]map[string]model.PortBinding{}
	var firstHTTPBinding *model.PortBinding
	for i := range bindings {
		b := bindings[i]
		protoCount[b.Protocol]++
		if b.Username == "" || b.Password == "" {
			t.Fatalf("expected random auth credentials on binding id=%d port=%d", b.ID, b.Port)
		}
		if nodeProtos[b.TargetRef] == nil {
			nodeProtos[b.TargetRef] = map[string]model.PortBinding{}
		}
		nodeProtos[b.TargetRef][b.Protocol] = b
		if b.Protocol == "http" && firstHTTPBinding == nil {
			cp := b
			firstHTTPBinding = &cp
		}
	}
	if protoCount["socks"] != 2 || protoCount["http"] != 2 {
		t.Fatalf("expected 2 socks and 2 http paired bindings, got %v", protoCount)
	}
	for uid, pair := range nodeProtos {
		if pair["socks"].Port == 0 || pair["http"].Port == 0 || pair["socks"].Port == pair["http"].Port {
			t.Fatalf("node %s does not have distinct paired socks/http ports: %+v", uid, pair)
		}
	}
	if firstHTTPBinding == nil {
		t.Fatal("expected at least one HTTP binding")
	}

	// Step 4: Send a REAL HTTP request through the sing-box exposed local HTTP port with generated random auth.
	unauthClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(&url.URL{
				Scheme: "http",
				Host:   fmt.Sprintf("127.0.0.1:%d", firstHTTPBinding.Port),
			}),
		},
	}
	unauthResp, err := unauthClient.Get(targetSrv.URL + "/test")
	if err == nil {
		_ = unauthResp.Body.Close()
		if unauthResp.StatusCode == http.StatusOK {
			t.Fatalf("expected unauthenticated request through random-auth HTTP proxy to be rejected, got 200 OK")
		}
	}

	authProxyURL := &url.URL{
		Scheme: "http",
		User:   url.UserPassword(firstHTTPBinding.Username, firstHTTPBinding.Password),
		Host:   fmt.Sprintf("127.0.0.1:%d", firstHTTPBinding.Port),
	}
	authClient := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(authProxyURL),
			DisableKeepAlives: true,
		},
	}
	resp, err := authClient.Get(targetSrv.URL + "/test")
	if err != nil {
		t.Fatalf("HTTP request through sing-box local HTTP port %d failed: %v", firstHTTPBinding.Port, err)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read proxied response: %v", err)
	}
	if resp.StatusCode != http.StatusOK || string(bodyBytes) != "SUB2PROXY-E2E-OK" {
		t.Fatalf("unexpected proxied response: status=%d body=%q", resp.StatusCode, string(bodyBytes))
	}
	if jpUpstream.HandledCount()+usUpstream.HandledCount() == 0 {
		t.Fatalf("expected traffic to traverse synthetic upstream SOCKS5 server, but handled count is 0")
	}

	// Step 5: Run probe verify AND probe exit_ip -> verify persisted in SQLite.
	verifySummary, err := client.RunProbe(context.Background(), model.ProbeRequest{
		Mode:   "verify",
		PoolID: createdPool.ID,
	})
	if err != nil {
		t.Fatalf("RunProbe verify: %v", err)
	}
	if verifySummary.Total != 4 || verifySummary.Succeeded != 4 || verifySummary.Failed != 0 {
		t.Fatalf("expected all 4 bindings verified ok, got %+v", verifySummary)
	}

	exitSummary, err := client.RunProbe(context.Background(), model.ProbeRequest{
		Mode:   "exit_ip",
		PoolID: createdPool.ID,
	})
	if err != nil {
		t.Fatalf("RunProbe exit_ip: %v", err)
	}
	if exitSummary.Total != 2 || exitSummary.Succeeded != 2 || exitSummary.Failed != 0 {
		t.Fatalf("expected 2 unique nodes exit_ip probed ok, got %+v", exitSummary)
	}

	verifiedBindings, err := client.ListBindings(createdPool.ID)
	if err != nil {
		t.Fatalf("ListBindings after probe: %v", err)
	}
	for _, b := range verifiedBindings {
		if b.VerifyStatus != "ok" {
			t.Fatalf("expected binding %d verify_status=ok, got %q", b.ID, b.VerifyStatus)
		}
		if b.ExitIP != "203.0.113.42" || b.ExitCountry != "JP" || b.ExitASN != "AS64500" {
			t.Fatalf("expected exit IP metadata persisted on binding %d, got ip=%q country=%q asn=%q",
				b.ID, b.ExitIP, b.ExitCountry, b.ExitASN)
		}
	}

	// Step 6: Export standard.csv (with UTF-8 BOM), simple.csv, and proxies.json.
	exportDir := t.TempDir()
	stdCSVPath := filepath.Join(exportDir, "standard.csv")
	stdResp, err := client.Export(model.ExportRequest{
		Format:      "csv",
		Template:    "standard",
		ScopePoolID: createdPool.ID,
		AliveOnly:   true,
		UTF8BOM:     true,
		FilePath:    stdCSVPath,
	})
	if err != nil {
		t.Fatalf("Export standard.csv: %v", err)
	}
	if stdResp.RowCount != 4 {
		t.Fatalf("expected 4 rows in standard.csv, got %d", stdResp.RowCount)
	}
	rawStdCSV, err := os.ReadFile(stdCSVPath)
	if err != nil {
		t.Fatalf("read standard.csv: %v", err)
	}
	if !bytes.HasPrefix(rawStdCSV, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("expected UTF-8 BOM prefix on standard.csv")
	}
	stdRows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(rawStdCSV, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil {
		t.Fatalf("parse standard.csv: %v", err)
	}
	if len(stdRows) != 5 { // 1 header + 4 rows
		t.Fatalf("expected 5 CSV lines in standard.csv, got %d", len(stdRows))
	}
	if len(stdRows[0]) != 20 || stdRows[0][0] != "port" || stdRows[0][16] != "exit_ip" || stdRows[0][17] != "country" {
		t.Fatalf("unexpected standard.csv header: %v", stdRows[0])
	}
	for _, row := range stdRows[1:] {
		if row[6] == "" || row[7] == "" {
			t.Fatalf("expected username/password columns populated in standard.csv row: %v", row)
		}
		if row[16] != "203.0.113.42" || row[17] != "JP" || row[18] != "AS64500" {
			t.Fatalf("expected exit_ip/country/asn in standard.csv row: %v", row)
		}
	}

	simpleCSVPath := filepath.Join(exportDir, "simple.csv")
	simpleResp, err := client.Export(model.ExportRequest{
		Format:      "csv",
		Template:    "simple",
		ScopePoolID: createdPool.ID,
		AliveOnly:   true,
		FilePath:    simpleCSVPath,
	})
	if err != nil {
		t.Fatalf("Export simple.csv: %v", err)
	}
	if simpleResp.RowCount != 4 {
		t.Fatalf("expected 4 rows in simple.csv, got %d", simpleResp.RowCount)
	}
	rawSimpleCSV, err := os.ReadFile(simpleCSVPath)
	if err != nil {
		t.Fatalf("read simple.csv: %v", err)
	}
	simpleRows, err := csv.NewReader(bytes.NewReader(rawSimpleCSV)).ReadAll()
	if err != nil {
		t.Fatalf("parse simple.csv: %v", err)
	}
	if len(simpleRows) != 5 || len(simpleRows[0]) != 7 || simpleRows[0][6] != "country" {
		t.Fatalf("unexpected simple.csv shape/header: %v", simpleRows)
	}
	for _, row := range simpleRows[1:] {
		if row[3] == "" || row[4] == "" || row[6] != "JP" {
			t.Fatalf("unexpected simple.csv row: %v", row)
		}
	}

	jsonPath := filepath.Join(exportDir, "proxies.json")
	jsonResp, err := client.Export(model.ExportRequest{
		Format:      "json",
		ScopePoolID: createdPool.ID,
		AliveOnly:   true,
		FilePath:    jsonPath,
	})
	if err != nil {
		t.Fatalf("Export proxies.json: %v", err)
	}
	if jsonResp.RowCount != 4 {
		t.Fatalf("expected 4 rows in proxies.json, got %d", jsonResp.RowCount)
	}
	rawJSON, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("read proxies.json: %v", err)
	}
	var jsonDoc exporter.JSONExportDocument
	if err := json.Unmarshal(rawJSON, &jsonDoc); err != nil {
		t.Fatalf("unmarshal proxies.json: %v", err)
	}
	if jsonDoc.Total != 4 || jsonDoc.AliveCount != 4 || len(jsonDoc.Entries) != 4 {
		t.Fatalf("unexpected JSONExportDocument counts: total=%d alive=%d len=%d",
			jsonDoc.Total, jsonDoc.AliveCount, len(jsonDoc.Entries))
	}
	for _, entry := range jsonDoc.Entries {
		if entry.Username == "" || entry.Password == "" || entry.ExitIP != "203.0.113.42" || entry.Country != "JP" {
			t.Fatalf("unexpected JSONExportEntry: %+v", entry)
		}
	}

	// Step 7: Enable FeedAPI -> fetch GET /proxies.csv?alive=1 and GET /proxies.json.
	settings.FeedAPIEnabled = true
	settings.FeedAPIListen = "127.0.0.1:0"
	if _, err := client.SaveSettings(settings); err != nil {
		t.Fatalf("enable FeedAPI via SaveSettings: %v", err)
	}
	st, err := client.Status()
	if err != nil {
		t.Fatalf("Status after enabling FeedAPI: %v", err)
	}
	if !st.FeedAPIEnabled || st.FeedAPIListen == "" {
		t.Fatalf("expected FeedAPI running with bound address, got enabled=%t listen=%q", st.FeedAPIEnabled, st.FeedAPIListen)
	}

	feedHTTP := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}

	// Direct loopback requests from localhost/127.0.0.1 succeed without auth.
	feedCSVResp, err := feedHTTP.Get("http://" + st.FeedAPIListen + "/proxies.csv?alive=1")
	if err != nil {
		t.Fatalf("GET feed /proxies.csv: %v", err)
	}
	feedCSVBody, _ := io.ReadAll(feedCSVResp.Body)
	_ = feedCSVResp.Body.Close()
	if feedCSVResp.StatusCode != http.StatusOK {
		t.Fatalf("feed /proxies.csv status=%d body=%s", feedCSVResp.StatusCode, string(feedCSVBody))
	}
	feedCSVRows, err := csv.NewReader(bytes.NewReader(feedCSVBody)).ReadAll()
	if err != nil || len(feedCSVRows) != 5 {
		t.Fatalf("expected 5 lines from feed /proxies.csv, got err=%v lines=%d", err, len(feedCSVRows))
	}

	// Cross-origin / forwarded requests without token are rejected (401), and succeed with Bearer token.
	fwdUnauthReq, _ := http.NewRequest(http.MethodGet, "http://"+st.FeedAPIListen+"/proxies.json", nil)
	fwdUnauthReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	fwdUnauthResp, err := feedHTTP.Do(fwdUnauthReq)
	if err != nil {
		t.Fatalf("GET forwarded unauth feed /proxies.json: %v", err)
	}
	_ = fwdUnauthResp.Body.Close()
	if fwdUnauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected forwarded feed /proxies.json without token -> 401, got %d", fwdUnauthResp.StatusCode)
	}

	jsonReq, _ := http.NewRequest(http.MethodGet, "http://"+st.FeedAPIListen+"/proxies.json", nil)
	jsonReq.Header.Set("X-Forwarded-For", "203.0.113.10")
	jsonReq.Header.Set("Authorization", "Bearer "+info.Token)
	feedJSONResp, err := feedHTTP.Do(jsonReq)
	if err != nil {
		t.Fatalf("GET feed /proxies.json: %v", err)
	}
	feedJSONBody, _ := io.ReadAll(feedJSONResp.Body)
	_ = feedJSONResp.Body.Close()
	if feedJSONResp.StatusCode != http.StatusOK {
		t.Fatalf("feed /proxies.json status=%d body=%s", feedJSONResp.StatusCode, string(feedJSONBody))
	}
	var feedDoc exporter.JSONExportDocument
	if err := json.Unmarshal(feedJSONBody, &feedDoc); err != nil {
		t.Fatalf("decode feed /proxies.json: %v", err)
	}
	if feedDoc.Total != 4 || len(feedDoc.Entries) != 4 {
		t.Fatalf("expected 4 entries from feed /proxies.json, got %+v", feedDoc)
	}

	// Capture sticky port & credential snapshot before restart.
	type bindingKey struct {
		targetRef string
		protocol  string
	}
	beforeSnapshot := make(map[bindingKey]model.PortBinding, len(verifiedBindings))
	for _, b := range verifiedBindings {
		beforeSnapshot[bindingKey{targetRef: b.TargetRef, protocol: b.Protocol}] = b
	}

	// Step 8: Persistence across restart -> Stop Daemon 1, Start Daemon 2 on SAME dataDir.
	if err := d1.Stop(); err != nil {
		t.Fatalf("d1.Stop: %v", err)
	}
	d1Stopped = true

	d2, err := daemon.New(daemon.Options{
		DataDir:     dataDir,
		ControlAddr: "127.0.0.1:0",
		Version:     "e2e-1.0.0",
	})
	if err != nil {
		t.Fatalf("daemon.New (d2): %v", err)
	}
	if err := d2.Start(context.Background()); err != nil {
		t.Fatalf("d2.Start: %v", err)
	}
	d2Stopped := false
	defer func() {
		if !d2Stopped {
			_ = d2.Stop()
		}
	}()

	client2, _, err := control.DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient (d2): %v", err)
	}

	subs2, err := client2.ListSubscriptions()
	if err != nil || len(subs2) != 1 || subs2[0].TrafficUsedBytes != expectedUsed || subs2[0].ExpireAt != expectedExpire {
		t.Fatalf("subscriptions not preserved across restart: err=%v subs=%+v", err, subs2)
	}

	nodes2, err := client2.ListNodes(model.NodeFilter{})
	if err != nil || len(nodes2) != 2 {
		t.Fatalf("nodes not preserved across restart: err=%v len=%d", err, len(nodes2))
	}
	for _, n := range nodes2 {
		if n.ExitIP != "203.0.113.42" || n.ExitCountry != "JP" || n.ExitASN != "AS64500" {
			t.Fatalf("node %s exit IP metadata not preserved across restart: ip=%q country=%q asn=%q",
				n.UID, n.ExitIP, n.ExitCountry, n.ExitASN)
		}
	}

	groups2, err := client2.ListGroups()
	if err != nil || len(groups2) != len(groups) {
		t.Fatalf("groups not preserved across restart: err=%v before=%d after=%d", err, len(groups), len(groups2))
	}

	pools2, err := client2.ListPools()
	if err != nil || len(pools2) != 1 || pools2[0].Name != "e2e-dual-pool" {
		t.Fatalf("pools not preserved across restart: err=%v pools=%+v", err, pools2)
	}

	bindings2, err := client2.ListBindings(pools2[0].ID)
	if err != nil || len(bindings2) != len(beforeSnapshot) {
		t.Fatalf("bindings count mismatch after restart: err=%v before=%d after=%d", err, len(beforeSnapshot), len(bindings2))
	}
	for _, b := range bindings2 {
		prev, ok := beforeSnapshot[bindingKey{targetRef: b.TargetRef, protocol: b.Protocol}]
		if !ok {
			t.Fatalf("unexpected binding after restart: target=%s proto=%s", b.TargetRef, b.Protocol)
		}
		if b.Port != prev.Port || b.Username != prev.Username || b.Password != prev.Password {
			t.Fatalf("sticky port/credentials drifted after restart for %s/%s: before=(port=%d user=%s pass=%s) after=(port=%d user=%s pass=%s)",
				b.TargetRef, b.Protocol, prev.Port, prev.Username, prev.Password, b.Port, b.Username, b.Password)
		}
		if b.ExitIP != "203.0.113.42" || b.ExitCountry != "JP" {
			t.Fatalf("binding exit IP lost after restart: %+v", b)
		}
	}

	// Verify restored proxy listener on Daemon 2 serves real traffic with the preserved port & credentials.
	resp2, err := authClient.Get(targetSrv.URL + "/test")
	if err != nil {
		t.Fatalf("HTTP request through restored port %d on Daemon 2 failed: %v", firstHTTPBinding.Port, err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || !strings.EqualFold(string(body2), "SUB2PROXY-E2E-OK") {
		t.Fatalf("unexpected response from Daemon 2 proxy: status=%d body=%q", resp2.StatusCode, string(body2))
	}

	// Step 9: Stop Daemon 2 cleanly.
	if err := d2.Stop(); err != nil {
		t.Fatalf("d2.Stop: %v", err)
	}
	d2Stopped = true
}

func fetchViaHTTPProxy(b model.PortBinding, targetURL string) (string, error) {
	proxyURL := &url.URL{
		Scheme: "http",
		Host:   fmt.Sprintf("127.0.0.1:%d", b.Port),
	}
	if b.Username != "" || b.Password != "" {
		proxyURL.User = url.UserPassword(b.Username, b.Password)
	}
	c := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			Proxy:             http.ProxyURL(proxyURL),
			DisableKeepAlives: true,
		},
	}
	resp, err := c.Get(targetURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected HTTP status %d: %q", resp.StatusCode, string(body))
	}
	return string(body), nil
}

func fetchViaSOCKS5Proxy(b model.PortBinding, targetURL string) (string, error) {
	var auth *proxy.Auth
	if b.Username != "" || b.Password != "" {
		auth = &proxy.Auth{
			User:     b.Username,
			Password: b.Password,
		}
	}
	baseDialer := &net.Dialer{Timeout: 5 * time.Second}
	socksDialer, err := proxy.SOCKS5("tcp", fmt.Sprintf("127.0.0.1:%d", b.Port), auth, baseDialer)
	if err != nil {
		return "", fmt.Errorf("create socks5 dialer for port %d: %w", b.Port, err)
	}
	c := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return socksDialer.Dial(network, addr)
			},
			DisableKeepAlives: true,
		},
	}
	resp, err := c.Get(targetURL)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected HTTP status %d: %q", resp.StatusCode, string(body))
	}
	return string(body), nil
}

func assertConcurrentMixedTraffic(t *testing.T, bindings []model.PortBinding, targetURL string) {
	t.Helper()
	var wg sync.WaitGroup
	errCh := make(chan error, len(bindings)*2)

	for _, binding := range bindings {
		b := binding
		wg.Add(2)
		go func() {
			defer wg.Done()
			body, err := fetchViaHTTPProxy(b, targetURL)
			if err != nil {
				errCh <- fmt.Errorf("pool=%s port=%d HTTP proxy request failed: %w", b.PoolName, b.Port, err)
				return
			}
			if body != "SUB2PROXY-E2E-OK" {
				errCh <- fmt.Errorf("pool=%s port=%d HTTP proxy body = %q, want %q", b.PoolName, b.Port, body, "SUB2PROXY-E2E-OK")
			}
		}()
		go func() {
			defer wg.Done()
			body, err := fetchViaSOCKS5Proxy(b, targetURL)
			if err != nil {
				errCh <- fmt.Errorf("pool=%s port=%d SOCKS5 proxy request failed: %w", b.PoolName, b.Port, err)
				return
			}
			if body != "SUB2PROXY-E2E-OK" {
				errCh <- fmt.Errorf("pool=%s port=%d SOCKS5 proxy body = %q, want %q", b.PoolName, b.Port, body, "SUB2PROXY-E2E-OK")
			}
		}()
	}

	wg.Wait()
	close(errCh)
	var errs []string
	for err := range errCh {
		errs = append(errs, err.Error())
	}
	if len(errs) > 0 {
		t.Fatalf("concurrent mixed proxy traffic failures:\n%s", strings.Join(errs, "\n"))
	}
}

func TestMultipleSimultaneousMixedPoolsE2E(t *testing.T) {
	// 1. Local synthetic HTTP target server (zero external network).
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/geoip":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ip":"198.51.100.77","country_code":"JP","asn":"AS64512"}`))
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("SUB2PROXY-E2E-OK"))
		}
	}))
	defer targetSrv.Close()

	// 2. Two local RFC 1928 SOCKS5 servers acting as synthetic JP & US upstreams.
	jpUpstream := startMiniSocks5Server(t)
	usUpstream := startMiniSocks5Server(t)

	// 3. Mock subscription HTTP server serving Clash YAML with JP & US nodes.
	clashYAML := fmt.Sprintf(`proxies:
  - name: "JP Tokyo 01"
    type: socks5
    server: 127.0.0.1
    port: %d
    udp: false
  - name: "US West 01"
    type: socks5
    server: 127.0.0.1
    port: %d
    udp: false
`, jpUpstream.Port(), usUpstream.Port())

	subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		_, _ = w.Write([]byte(clashYAML))
	}))
	defer subSrv.Close()

	// 4. Start real Daemon 1 with embedded sing-box on isolated TempDir.
	dataDir := t.TempDir()
	p, err := paths.Resolve(dataDir)
	if err != nil {
		t.Fatalf("paths.Resolve: %v", err)
	}

	d1, err := daemon.New(daemon.Options{
		DataDir:     dataDir,
		ControlAddr: "127.0.0.1:0",
		Version:     "e2e-mixed-1.0.0",
	})
	if err != nil {
		t.Fatalf("daemon.New (d1): %v", err)
	}
	if err := d1.Start(context.Background()); err != nil {
		t.Fatalf("d1.Start: %v", err)
	}
	d1Stopped := false
	defer func() {
		if !d1Stopped {
			_ = d1.Stop()
		}
	}()

	client, _, err := control.DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient (d1): %v", err)
	}

	// Disable BypassLAN so loopback target traffic traverses the local upstream SOCKS5 nodes.
	settings, err := client.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if settings.Language != "en" {
		t.Fatalf("initial settings.Language = %q, want %q", settings.Language, "en")
	}
	settings.BypassLAN = false
	settings.ProbeTestURL = targetSrv.URL + "/test"
	settings.ExitIPURL = targetSrv.URL + "/geoip"
	settings.ProbeTimeoutMS = 5000
	settings.ProbeConcurrency = 4
	if _, err := client.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// Create subscription, sync nodes, and run AutoGroup.
	enabled := true
	sub, err := client.CreateSubscription(model.SubscriptionRequest{
		Name:       "mixed-e2e-sub",
		URL:        subSrv.URL,
		SourceType: "http",
		SyncMode:   "off",
		Enabled:    &enabled,
	})
	if err != nil {
		t.Fatalf("CreateSubscription: %v", err)
	}
	if err := client.SyncSubscription(sub.ID); err != nil {
		t.Fatalf("SyncSubscription: %v", err)
	}

	nodes, err := client.ListNodes(model.NodeFilter{})
	if err != nil || len(nodes) != 2 {
		t.Fatalf("ListNodes: len=%d err=%v, want 2", len(nodes), err)
	}
	var jpNodeUID string
	for _, n := range nodes {
		if strings.Contains(n.Name, "JP") {
			jpNodeUID = n.UID
		}
	}
	if jpNodeUID == "" {
		t.Fatalf("failed to find JP node UID in %+v", nodes)
	}

	if _, err := client.AutoGroup(model.AutoGroupRequest{}); err != nil {
		t.Fatalf("AutoGroup: %v", err)
	}
	groups, err := client.ListGroups()
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	groupByName := make(map[string]model.NodeGroup, len(groups))
	for _, g := range groups {
		groupByName[g.Name] = g
	}
	jpGroup, okJP := groupByName["日本节点"]
	usGroup, okUS := groupByName["美国节点"]
	allGroup, okAll := groupByName["全部节点"]
	if !okJP || !okUS || !okAll {
		t.Fatalf("expected 日本节点, 美国节点, 全部节点 groups to exist; got %v", groupByName)
	}

	// 5. Create 4 simultaneous mixed proxy pools running concurrently in the same daemon & sing-box instance:
	//    1) Batch Pool A (jp-mixed, mixed, JP group)
	//    2) Batch Pool B (us-mixed, mixed, US group)
	//    3) Group Gateway C (all-gw, mixed, 全部节点 group)
	//    4) Pinned Port D (pin-jp, mixed, SAME JP node UID as Pool A)
	basePort := pickFreeStartPort(t, 20)

	poolA, err := client.CreatePool(model.ProxyPoolRequest{
		Name:       "jp-mixed",
		Kind:       "batch",
		SourceType: "group",
		SourceID:   jpGroup.ID,
		Protocol:   "mixed",
		Listen:     "127.0.0.1",
		StartPort:  basePort,
		AuthMode:   "none",
		SyncMode:   "dynamic",
		Enabled:    &enabled,
	})
	if err != nil {
		t.Fatalf("CreatePool jp-mixed: %v", err)
	}

	poolB, err := client.CreatePool(model.ProxyPoolRequest{
		Name:         "us-mixed",
		Kind:         "batch",
		SourceType:   "group",
		SourceID:     usGroup.ID,
		Protocol:     "mixed",
		Listen:       "127.0.0.1",
		StartPort:    basePort + 2,
		AuthMode:     "shared",
		AuthUsername: "ususer",
		AuthPassword: "uspass",
		SyncMode:     "dynamic",
		Enabled:      &enabled,
	})
	if err != nil {
		t.Fatalf("CreatePool us-mixed: %v", err)
	}

	poolC, err := client.CreatePool(model.ProxyPoolRequest{
		Name:       "all-gw",
		Kind:       "group_gateway",
		SourceType: "group",
		SourceID:   allGroup.ID,
		Protocol:   "mixed",
		Listen:     "127.0.0.1",
		FixedPort:  basePort + 5,
		AuthMode:   "random",
		SyncMode:   "dynamic",
		Enabled:    &enabled,
	})
	if err != nil {
		t.Fatalf("CreatePool all-gw: %v", err)
	}

	poolD, err := client.CreatePool(model.ProxyPoolRequest{
		Name:      "pin-jp",
		Kind:      "pinned",
		NodeUID:   jpNodeUID,
		Protocol:  "mixed",
		Listen:    "127.0.0.1",
		FixedPort: basePort + 8,
		AuthMode:  "none",
		SyncMode:  "dynamic",
		Enabled:   &enabled,
	})
	if err != nil {
		t.Fatalf("CreatePool pin-jp: %v", err)
	}

	if err := client.Reload(); err != nil {
		t.Fatalf("Reload after creating 4 mixed pools: %v", err)
	}

	// 6. Verify ALL 4 pools' bindings exist simultaneously with distinct ports and protocol == "mixed".
	allBindings, err := client.ListBindings(0)
	if err != nil {
		t.Fatalf("ListBindings(0): %v", err)
	}
	if len(allBindings) != 4 {
		t.Fatalf("expected 4 bindings across 4 simultaneous mixed pools, got %d: %+v", len(allBindings), allBindings)
	}

	seenPorts := make(map[int]string, 4)
	bindingByPool := make(map[string]model.PortBinding, 4)
	for _, b := range allBindings {
		if b.Protocol != "mixed" {
			t.Fatalf("binding pool=%s port=%d protocol = %q, want %q", b.PoolName, b.Port, b.Protocol, "mixed")
		}
		if !b.Enabled {
			t.Fatalf("expected binding pool=%s port=%d to be enabled", b.PoolName, b.Port)
		}
		if prevPool, dup := seenPorts[b.Port]; dup {
			t.Fatalf("duplicate port %d shared by pools %q and %q", b.Port, prevPool, b.PoolName)
		}
		seenPorts[b.Port] = b.PoolName
		bindingByPool[b.PoolName] = b
	}

	for _, wantPool := range []string{poolA.Name, poolB.Name, poolC.Name, poolD.Name} {
		if _, ok := bindingByPool[wantPool]; !ok {
			t.Fatalf("missing binding for pool %q; got %+v", wantPool, bindingByPool)
		}
	}
	if bindingByPool["jp-mixed"].TargetRef != jpNodeUID || bindingByPool["pin-jp"].TargetRef != jpNodeUID {
		t.Fatalf("expected both jp-mixed and pin-jp to target jpNodeUID=%q, got jp-mixed=%q pin-jp=%q",
			jpNodeUID, bindingByPool["jp-mixed"].TargetRef, bindingByPool["pin-jp"].TargetRef)
	}
	if bindingByPool["jp-mixed"].Port == bindingByPool["pin-jp"].Port {
		t.Fatalf("expected same JP node exposed on distinct ports, both got %d", bindingByPool["jp-mixed"].Port)
	}
	if bindingByPool["all-gw"].Username == "" || bindingByPool["all-gw"].Password == "" {
		t.Fatalf("expected random auth credentials on all-gw binding, got %+v", bindingByPool["all-gw"])
	}

	// 7. Send REAL concurrent proxy requests through EVERY exposed mixed port via BOTH HTTP AND SOCKS5.
	assertConcurrentMixedTraffic(t, allBindings, targetSrv.URL+"/test")
	if jpUpstream.HandledCount() < 4 {
		t.Fatalf("expected jpUpstream to handle >=4 requests (jp-mixed + pin-jp x HTTP+SOCKS5), got %d", jpUpstream.HandledCount())
	}
	if usUpstream.HandledCount() < 2 {
		t.Fatalf("expected usUpstream to handle >=2 requests (us-mixed x HTTP+SOCKS5), got %d", usUpstream.HandledCount())
	}

	// 8. Export CSV (standard + UTF-8 BOM) and verify all 4 pools appear with both socks5_url and http_url populated.
	csvPath := filepath.Join(t.TempDir(), "mixed-pools.csv")
	exportResp, err := client.Export(model.ExportRequest{
		Format:   "csv",
		Template: "standard",
		UTF8BOM:  true,
		FilePath: csvPath,
	})
	if err != nil {
		t.Fatalf("Export standard CSV: %v", err)
	}
	if exportResp.RowCount != 4 {
		t.Fatalf("Export RowCount = %d, want 4", exportResp.RowCount)
	}
	rawCSV, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatalf("read exported CSV: %v", err)
	}
	if !bytes.HasPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("expected UTF-8 BOM prefix on exported CSV")
	}
	csvRows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil {
		t.Fatalf("parse exported CSV: %v", err)
	}
	if len(csvRows) != 5 { // 1 header + 4 rows
		t.Fatalf("expected 5 CSV lines, got %d", len(csvRows))
	}
	if len(csvRows[0]) != 20 || csvRows[0][4] != "socks5_url" || csvRows[0][5] != "http_url" || csvRows[0][8] != "pool_name" {
		t.Fatalf("unexpected standard CSV header: %v", csvRows[0])
	}
	exportedPools := make(map[string]bool, 4)
	for _, row := range csvRows[1:] {
		portStr := row[0]
		proto := row[1]
		socks5URL := row[4]
		httpURL := row[5]
		poolName := row[8]
		if proto != "mixed" {
			t.Fatalf("CSV row for pool %q has protocol %q, want mixed", poolName, proto)
		}
		if !strings.HasPrefix(socks5URL, "socks5://") || !strings.Contains(socks5URL, ":"+portStr) {
			t.Fatalf("CSV row for pool %q has invalid socks5_url %q (port=%s)", poolName, socks5URL, portStr)
		}
		if !strings.HasPrefix(httpURL, "http://") || !strings.Contains(httpURL, ":"+portStr) {
			t.Fatalf("CSV row for pool %q has invalid http_url %q (port=%s)", poolName, httpURL, portStr)
		}
		exportedPools[poolName] = true
	}
	for _, wantPool := range []string{"jp-mixed", "us-mixed", "all-gw", "pin-jp"} {
		if !exportedPools[wantPool] {
			t.Fatalf("pool %q missing from exported CSV; exported=%v", wantPool, exportedPools)
		}
	}

	// 9. Save Settings.Language = "zh" via control.Client and restart Daemon 1 -> Daemon 2 on the same SQLite DB.
	settings, err = client.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings before language change: %v", err)
	}
	settings.Language = "zh"
	savedSettings, err := client.SaveSettings(settings)
	if err != nil {
		t.Fatalf("SaveSettings(Language=zh): %v", err)
	}
	if savedSettings.Language != "zh" {
		t.Fatalf("SaveSettings returned Language=%q, want %q", savedSettings.Language, "zh")
	}

	if err := d1.Stop(); err != nil {
		t.Fatalf("d1.Stop: %v", err)
	}
	d1Stopped = true

	d2, err := daemon.New(daemon.Options{
		DataDir:     dataDir,
		ControlAddr: "127.0.0.1:0",
		Version:     "e2e-mixed-1.0.0",
	})
	if err != nil {
		t.Fatalf("daemon.New (d2): %v", err)
	}
	if err := d2.Start(context.Background()); err != nil {
		t.Fatalf("d2.Start: %v", err)
	}
	d2Stopped := false
	defer func() {
		if !d2Stopped {
			_ = d2.Stop()
		}
	}()

	client2, _, err := control.DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient (d2): %v", err)
	}

	// Verify Settings.Language == "zh" survived restart.
	settings2, err := client2.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings (d2): %v", err)
	}
	if settings2.Language != "zh" {
		t.Fatalf("Settings.Language after restart = %q, want %q", settings2.Language, "zh")
	}

	// Verify all 4 concurrent pools & sticky ports survived restart.
	pools2, err := client2.ListPools()
	if err != nil {
		t.Fatalf("ListPools (d2): %v", err)
	}
	if len(pools2) != 4 {
		t.Fatalf("expected 4 pools after restart, got %d: %+v", len(pools2), pools2)
	}

	bindings2, err := client2.ListBindings(0)
	if err != nil {
		t.Fatalf("ListBindings (d2): %v", err)
	}
	if len(bindings2) != 4 {
		t.Fatalf("expected 4 bindings after restart, got %d: %+v", len(bindings2), bindings2)
	}
	for _, b := range bindings2 {
		prev, ok := bindingByPool[b.PoolName]
		if !ok {
			t.Fatalf("unexpected pool %q after restart", b.PoolName)
		}
		if b.Port != prev.Port || b.Protocol != "mixed" || b.TargetType != prev.TargetType ||
			b.TargetRef != prev.TargetRef || b.Username != prev.Username || b.Password != prev.Password {
			t.Fatalf("sticky binding drifted after restart for pool %q:\nbefore: %+v\nafter:  %+v", b.PoolName, prev, b)
		}
	}

	// Verify all 4 restored mixed ports still serve concurrent HTTP + SOCKS5 traffic after restart.
	assertConcurrentMixedTraffic(t, bindings2, targetSrv.URL+"/test")

	if err := d2.Stop(); err != nil {
		t.Fatalf("d2.Stop: %v", err)
	}
	d2Stopped = true
}

func TestJunkFilterAutoGroupAndStartRegionalMixedE2E(t *testing.T) {
	// 1. Synthetic local HTTP target server (NO external internet calls).
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/geoip" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ip":"192.0.2.10","country_code":"JP","asn":"AS64500"}`))
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("SUB2PROXY-E2E-OK"))
	}))
	defer targetSrv.Close()

	// 2. Two local RFC 1928 SOCKS5 servers acting as synthetic JP & US upstreams.
	jpUpstream := startMiniSocks5Server(t)
	usUpstream := startMiniSocks5Server(t)

	// 3. Mock subscription containing airport junk notice nodes + real JP and US nodes.
	clashYAML := fmt.Sprintf(`proxies:
  - name: "剩余流量：500GB"
    type: socks5
    server: 127.0.0.1
    port: 1
    udp: false
  - name: "套餐到期：2027-01-01"
    type: socks5
    server: 127.0.0.1
    port: 2
    udp: false
  - name: "防失联官网"
    type: socks5
    server: 127.0.0.1
    port: 3
    udp: false
  - name: "🇯🇵 JP Tokyo 01"
    type: socks5
    server: 127.0.0.1
    port: %d
    udp: false
  - name: "🇺🇸 US West 01"
    type: socks5
    server: 127.0.0.1
    port: %d
    udp: false
`, jpUpstream.Port(), usUpstream.Port())

	subSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/yaml; charset=utf-8")
		_, _ = w.Write([]byte(clashYAML))
	}))
	defer subSrv.Close()

	// 4. Start real Daemon on isolated TempDir.
	dataDir := t.TempDir()
	p, err := paths.Resolve(dataDir)
	if err != nil {
		t.Fatalf("paths.Resolve: %v", err)
	}

	d, err := daemon.New(daemon.Options{
		DataDir:     dataDir,
		ControlAddr: "127.0.0.1:0",
		Version:     "e2e-regional-1.0.0",
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer func() { _ = d.Stop() }()

	client, _, err := control.DiscoverClient(p)
	if err != nil {
		t.Fatalf("DiscoverClient: %v", err)
	}

	// Disable BypassLAN so loopback target traffic traverses the local upstream SOCKS5 nodes.
	settings, err := client.GetSettings()
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if !settings.BuiltinJunkFilter || !settings.AutoGroupOnSync {
		t.Fatalf("expected BuiltinJunkFilter and AutoGroupOnSync to default to true, got %+v", settings)
	}
	settings.BypassLAN = false
	settings.ProbeTestURL = targetSrv.URL + "/test"
	settings.ExitIPURL = targetSrv.URL + "/geoip"
	if _, err := client.SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// 5. Add subscription (do not manually sync yet) and call StartRegionalProxies with SyncFirst=true.
	enabled := true
	sub, err := client.CreateSubscription(model.SubscriptionRequest{
		Name:       "regional-sub",
		URL:        subSrv.URL,
		SourceType: "http",
		SyncMode:   "off",
		Enabled:    &enabled,
	})
	if err != nil {
		t.Fatalf("CreateSubscription: %v", err)
	}

	startPort := pickFreeStartPort(t, 12)
	csvPath := filepath.Join(t.TempDir(), "regional-mixed.csv")
	launchReq := model.RegionalLaunchRequest{
		SubscriptionID: sub.ID,
		SyncFirst:      true,
		Mode:           "gateway",
		Protocol:       "mixed",
		Listen:         "127.0.0.1",
		StartPort:      startPort,
		IncludeGlobal:  true,
		AliveOnly:      true,
		ExportCSVPath:  csvPath,
		ProbeExitIP:    true,
	}

	res, err := client.StartRegionalProxies(context.Background(), launchReq)
	if err != nil {
		t.Fatalf("StartRegionalProxies (first run): %v", err)
	}

	// 6. Verify junk nodes were automatically stripped (only 2 real nodes in DB).
	nodes, err := client.ListNodes(model.NodeFilter{})
	if err != nil {
		t.Fatalf("ListNodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected only 2 real nodes after built-in junk filtering, got %d: %+v", len(nodes), nodes)
	}

	// 7. Verify regional groups (日本节点, 美国节点, 自动选择) and 3 concurrent mixed gateway ports.
	if res.SyncedSubscriptions != 1 {
		t.Fatalf("SyncedSubscriptions = %d, want 1", res.SyncedSubscriptions)
	}
	if res.GroupsCreated < 3 {
		t.Fatalf("GroupsCreated = %d, want >= 3", res.GroupsCreated)
	}
	if res.GroupsMatched != 3 {
		t.Fatalf("GroupsMatched = %d, want 3 (日本节点, 美国节点, 自动选择)", res.GroupsMatched)
	}
	if res.PoolsCreated != 3 || res.PoolsUpdated != 0 {
		t.Fatalf("unexpected pool counts: created=%d updated=%d (want 3/0)", res.PoolsCreated, res.PoolsUpdated)
	}
	if res.TotalBindings != 3 || len(res.Bindings) != 3 {
		t.Fatalf("expected 3 active mixed bindings, got total=%d len=%d", res.TotalBindings, len(res.Bindings))
	}
	if res.ExitIPProbe == nil || res.ExitIPProbe.Succeeded != 3 {
		t.Fatalf("expected a successful exit IP probe for each regional gateway: %+v", res.ExitIPProbe)
	}

	groups, err := client.ListGroups()
	if err != nil {
		t.Fatalf("ListGroups: %v", err)
	}
	groupNames := make(map[string]bool, len(groups))
	for _, g := range groups {
		groupNames[g.Name] = true
	}
	for _, wantGroup := range []string{"日本节点", "美国节点", "自动选择"} {
		scopedName := fmt.Sprintf("%s（订阅 #%d）", wantGroup, sub.ID)
		if !groupNames[scopedName] {
			t.Fatalf("expected group %q to be created; got %+v", scopedName, groupNames)
		}
	}

	portsByPool := make(map[string]int, 3)
	seenPorts := make(map[int]bool, 3)
	for _, b := range res.Bindings {
		if b.Protocol != "mixed" {
			t.Fatalf("binding %q protocol = %q, want mixed", b.PoolName, b.Protocol)
		}
		if !b.Enabled {
			t.Fatalf("expected binding %q port %d to be enabled", b.PoolName, b.Port)
		}
		if b.ExitIP != "192.0.2.10" {
			t.Fatalf("expected the gateway's exit IP on its binding, got %q", b.ExitIP)
		}
		if seenPorts[b.Port] {
			t.Fatalf("duplicate regional port %d", b.Port)
		}
		seenPorts[b.Port] = true
		portsByPool[b.PoolName] = b.Port
	}

	// 8. Verify REAL concurrent HTTP AND SOCKS5 traffic passes through every regional mixed port.
	assertConcurrentMixedTraffic(t, res.Bindings, targetSrv.URL+"/test")
	if jpUpstream.HandledCount() < 2 {
		t.Fatalf("expected jpUpstream to handle >= 2 requests (HTTP+SOCKS5), got %d", jpUpstream.HandledCount())
	}
	if usUpstream.HandledCount() < 2 {
		t.Fatalf("expected usUpstream to handle >= 2 requests (HTTP+SOCKS5), got %d", usUpstream.HandledCount())
	}

	// 9. Verify CSV file was exported with UTF-8 BOM and 3 data rows.
	if res.ExportedPath != csvPath {
		t.Fatalf("ExportedPath = %q, want %q", res.ExportedPath, csvPath)
	}
	rawCSV, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatalf("read exported regional CSV: %v", err)
	}
	if !bytes.HasPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("expected UTF-8 BOM prefix on exported regional CSV")
	}
	csvRows, err := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF}))).ReadAll()
	if err != nil {
		t.Fatalf("parse regional CSV: %v", err)
	}
	if len(csvRows) != 4 { // 1 header + 3 regional gateways
		t.Fatalf("expected 4 CSV lines (header + 3 gateways), got %d", len(csvRows))
	}
	if !bytes.Contains(rawCSV, []byte("192.0.2.10")) {
		t.Fatal("regional CSV omitted the gateway exit IP")
	}

	// 10. Verify idempotency: re-running StartRegionalProxies updates existing 3 pools with 0 new pools and sticky ports.
	res2, err := client.StartRegionalProxies(context.Background(), launchReq)
	if err != nil {
		t.Fatalf("StartRegionalProxies (second run): %v", err)
	}
	if res2.PoolsCreated != 0 || res2.PoolsUpdated != 3 {
		t.Fatalf("expected idempotent re-run PoolsCreated=0 PoolsUpdated=3, got created=%d updated=%d",
			res2.PoolsCreated, res2.PoolsUpdated)
	}
	if res2.TotalBindings != 3 || len(res2.Bindings) != 3 {
		t.Fatalf("expected 3 bindings on idempotent re-run, got total=%d len=%d", res2.TotalBindings, len(res2.Bindings))
	}
	for _, b := range res2.Bindings {
		if prevPort, ok := portsByPool[b.PoolName]; !ok || prevPort != b.Port {
			t.Fatalf("regional pool %q port changed on idempotent re-run: before=%d after=%d", b.PoolName, prevPort, b.Port)
		}
	}

	batch, err := client.StartRegionalProxies(context.Background(), model.RegionalLaunchRequest{
		SubscriptionID: sub.ID, Mode: "batch", Protocol: "dual", StartPort: startPort + 3,
		ProbeExitIP: true, ExportCSVPath: filepath.Join(t.TempDir(), "regional-dual.csv"),
	})
	if err != nil {
		t.Fatalf("launch dual regional batch: %v", err)
	}
	if batch.TotalBindings != 4 || batch.Export == nil || batch.Export.RowCount != 4 ||
		batch.ExitIPProbe == nil || batch.ExitIPProbe.Succeeded != 4 || batch.ExitIPProbe.Total != 4 {
		t.Fatalf("dual launch must probe and export the same four active ports: %+v", batch)
	}
	probed := make(map[string]bool, 4)
	for _, result := range batch.ExitIPProbe.Results {
		probed[result.Target] = true
	}
	for _, b := range batch.Bindings {
		if !probed[strconv.FormatInt(b.ID, 10)] || b.ExitIP != "192.0.2.10" || seenPorts[b.Port] {
			t.Fatalf("batch included a gateway or failed to probe binding %d (port %d): %+v", b.ID, b.Port, batch.ExitIPProbe)
		}
	}
}
