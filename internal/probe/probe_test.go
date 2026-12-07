package probe

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sub2proxy/internal/core"
	"sub2proxy/internal/model"
	"sub2proxy/internal/store"
)

func openProbeTestStore(t *testing.T) (*store.Store, int64) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "probe_test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	sub, err := st.CreateSubscription(model.SubscriptionRequest{
		Name:       "sub-probe",
		URL:        "https://example.com/sub",
		SourceType: "http",
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}
	return st, sub.ID
}

// startMockHTTPProxy starts a minimal HTTP forward proxy enforcing Basic Proxy-Authorization when user/pass is non-empty.
func startMockHTTPProxy(t *testing.T, expectedUser, expectedPass string) (host string, port int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if expectedUser != "" || expectedPass != "" {
			want := "Basic " + base64.StdEncoding.EncodeToString([]byte(expectedUser+":"+expectedPass))
			if r.Header.Get("Proxy-Authorization") != want {
				w.Header().Set("Proxy-Authenticate", `Basic realm="mock"`)
				http.Error(w, "proxy auth required", http.StatusProxyAuthRequired)
				return
			}
		}

		targetURL := r.URL.String()
		if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
			targetURL = "http://" + r.Host + r.URL.RequestURI()
		}
		outReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for k, vals := range r.Header {
			if strings.EqualFold(k, "Proxy-Authorization") || strings.EqualFold(k, "Proxy-Connection") {
				continue
			}
			for _, v := range vals {
				outReq.Header.Add(k, v)
			}
		}
		resp, err := http.DefaultTransport.RoundTrip(outReq)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vals := range resp.Header {
			for _, v := range vals {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse mock http proxy url: %v", err)
	}
	h, pStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatalf("split proxy host/port: %v", err)
	}
	p, err := strconv.Atoi(pStr)
	if err != nil {
		t.Fatalf("parse proxy port: %v", err)
	}
	return h, p
}

// startMockSOCKS5Proxy starts a minimal RFC 1928 + RFC 1929 SOCKS5 proxy supporting optional username/password auth.
func startMockSOCKS5Proxy(t *testing.T, expectedUser, expectedPass string) (host string, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5 mock: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleMockSOCKS5Conn(conn, expectedUser, expectedPass)
		}
	}()

	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func handleMockSOCKS5Conn(conn net.Conn, expectedUser, expectedPass string) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	// Greeting: VER(1), NMETHODS(1), METHODS(N)
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(conn, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}

	requireAuth := expectedUser != "" || expectedPass != ""
	if requireAuth {
		hasUserPass := false
		for _, m := range methods {
			if m == 0x02 {
				hasUserPass = true
				break
			}
		}
		if !hasUserPass {
			_, _ = conn.Write([]byte{0x05, 0xFF})
			return
		}
		if _, err := conn.Write([]byte{0x05, 0x02}); err != nil {
			return
		}

		// RFC 1929 Username/Password subnegotiation.
		verLen := make([]byte, 2)
		if _, err := io.ReadFull(conn, verLen); err != nil || verLen[0] != 0x01 {
			return
		}
		userBuf := make([]byte, verLen[1])
		if _, err := io.ReadFull(conn, userBuf); err != nil {
			return
		}
		passLen := make([]byte, 1)
		if _, err := io.ReadFull(conn, passLen); err != nil {
			return
		}
		passBuf := make([]byte, passLen[0])
		if _, err := io.ReadFull(conn, passBuf); err != nil {
			return
		}
		if string(userBuf) != expectedUser || string(passBuf) != expectedPass {
			_, _ = conn.Write([]byte{0x01, 0x01})
			return
		}
		if _, err := conn.Write([]byte{0x01, 0x00}); err != nil {
			return
		}
	} else {
		if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
			return
		}
	}

	// Request: VER(1), CMD(1), RSV(1), ATYP(1)
	reqHdr := make([]byte, 4)
	if _, err := io.ReadFull(conn, reqHdr); err != nil || reqHdr[0] != 0x05 || reqHdr[1] != 0x01 {
		return
	}

	var targetHost string
	switch reqHdr[3] {
	case 0x01: // IPv4
		ip := make([]byte, 4)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return
		}
		targetHost = net.IP(ip).String()
	case 0x03: // Domain
		dlen := make([]byte, 1)
		if _, err := io.ReadFull(conn, dlen); err != nil {
			return
		}
		dom := make([]byte, dlen[0])
		if _, err := io.ReadFull(conn, dom); err != nil {
			return
		}
		targetHost = string(dom)
	case 0x04: // IPv6
		ip := make([]byte, 16)
		if _, err := io.ReadFull(conn, ip); err != nil {
			return
		}
		targetHost = net.IP(ip).String()
	default:
		return
	}

	portBuf := make([]byte, 2)
	if _, err := io.ReadFull(conn, portBuf); err != nil {
		return
	}
	targetPort := int(binary.BigEndian.Uint16(portBuf))

	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(targetHost, strconv.Itoa(targetPort)), 3*time.Second)
	if err != nil {
		_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer upstream.Close()

	// Success reply.
	if _, err := conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0}); err != nil {
		return
	}

	_ = conn.SetDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(upstream, conn)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(conn, upstream)
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

type fakeClashEngine struct {
	addr   string
	secret string
}

func (f *fakeClashEngine) Start(context.Context, []byte) error  { return nil }
func (f *fakeClashEngine) Reload(context.Context, []byte) error { return nil }
func (f *fakeClashEngine) Stop() error                          { return nil }
func (f *fakeClashEngine) Validate([]byte) error                { return nil }
func (f *fakeClashEngine) IsRunning() bool                      { return true }
func (f *fakeClashEngine) Mode() string                         { return "embedded" }
func (f *fakeClashEngine) Version() string                      { return "test" }
func (f *fakeClashEngine) ClashAPIAddr() string                 { return f.addr }
func (f *fakeClashEngine) ClashAPISecret() string               { return f.secret }

func TestTCPingProbe(t *testing.T) {
	st, subID := openProbeTestStore(t)

	// Start a real TCP listener for the alive node.
	aliveLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer aliveLn.Close()
	go func() {
		for {
			c, err := aliveLn.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	alivePort := aliveLn.Addr().(*net.TCPAddr).Port

	// Allocate and immediately close a listener to get a guaranteed closed port.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen closed port: %v", err)
	}
	closedPort := closedLn.Addr().(*net.TCPAddr).Port
	_ = closedLn.Close()

	if _, _, err := st.ReplaceSubscriptionNodes(subID, []model.ParsedNode{
		{UID: "tcp-alive", Name: "AliveTCP", Type: "vless", Server: "127.0.0.1", ServerPort: alivePort},
		{UID: "tcp-dead", Name: "DeadTCP", Type: "vless", Server: "127.0.0.1", ServerPort: closedPort},
	}); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}

	settings, _ := st.GetSettings()
	settings.ProbeTimeoutMS = 1000
	settings.ProbeConcurrency = 2
	if err := st.SaveSettings(settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	var (
		mu             sync.Mutex
		progressEvents []ProgressEvent
		stateChanged   int32
	)
	svc := NewService(st, nil, nil, func(eventType string, data any) {
		if eventType == "probe.progress" {
			if pe, ok := data.(ProgressEvent); ok {
				mu.Lock()
				progressEvents = append(progressEvents, pe)
				mu.Unlock()
			}
		}
	}, func() {
		atomic.AddInt32(&stateChanged, 1)
	})

	summary, err := svc.Run(context.Background(), model.ProbeRequest{
		Mode: "tcping",
		All:  true,
	})
	if err != nil {
		t.Fatalf("Run tcping failed: %v", err)
	}
	if summary.Total != 2 || summary.Succeeded != 1 || summary.Failed != 1 {
		t.Fatalf("unexpected tcping summary: %+v", summary)
	}
	if len(progressEvents) != 2 {
		t.Fatalf("expected 2 progress events, got %d", len(progressEvents))
	}
	if atomic.LoadInt32(&stateChanged) != 1 {
		t.Fatalf("expected onStateChanged called once, got %d", stateChanged)
	}

	aliveNode, err := st.GetNode("tcp-alive")
	if err != nil {
		t.Fatalf("GetNode tcp-alive: %v", err)
	}
	if aliveNode.Status != "alive" || aliveNode.LatencyMS <= 0 || aliveNode.LastTestedAt == 0 {
		t.Fatalf("expected alive node persisted with latency > 0, got %+v", aliveNode)
	}

	deadNode, err := st.GetNode("tcp-dead")
	if err != nil {
		t.Fatalf("GetNode tcp-dead: %v", err)
	}
	if deadNode.Status != "dead" || deadNode.LatencyMS != 0 {
		t.Fatalf("expected dead node persisted, got %+v", deadNode)
	}
}

func TestVerifyHTTPAndSOCKS5Proxies(t *testing.T) {
	st, subID := openProbeTestStore(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/generate_204" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	httpHost, httpPort := startMockHTTPProxy(t, "httpuser", "httppass")
	socksHost, socksPort := startMockSOCKS5Proxy(t, "socksuser", "sockspass")

	if _, _, err := st.ReplaceSubscriptionNodes(subID, []model.ParsedNode{
		{UID: "n1", Name: "N1", Type: "vless", Server: "127.0.0.1", ServerPort: 443},
	}); err != nil {
		t.Fatalf("seed node: %v", err)
	}

	p, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name:       "verify-pool",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "mixed",
	})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}

	if err := st.ReplacePoolBindings(p.ID, []model.PortBinding{
		{
			PoolID:     p.ID,
			Port:       httpPort,
			Protocol:   "http",
			Listen:     httpHost,
			TargetType: "node",
			TargetRef:  "n1",
			Username:   "httpuser",
			Password:   "httppass",
			Enabled:    true,
		},
		{
			PoolID:     p.ID,
			Port:       socksPort,
			Protocol:   "socks",
			Listen:     socksHost,
			TargetType: "node",
			TargetRef:  "n1",
			Username:   "socksuser",
			Password:   "sockspass",
			Enabled:    true,
		},
	}); err != nil {
		t.Fatalf("replace bindings: %v", err)
	}

	// Create a second pool with wrong credentials on another binding to verify auth failure detection.
	pBad, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name:       "verify-bad-pool",
		Kind:       "batch",
		SourceType: "all",
		Protocol:   "socks",
	})
	if err != nil {
		t.Fatalf("create bad pool: %v", err)
	}
	_, badSocksPort := startMockSOCKS5Proxy(t, "expected", "secret")
	if err := st.ReplacePoolBindings(pBad.ID, []model.PortBinding{
		{
			PoolID:     pBad.ID,
			Port:       badSocksPort,
			Protocol:   "socks",
			Listen:     "0.0.0.0", // also exercises 0.0.0.0 -> 127.0.0.1 mapping!
			TargetType: "node",
			TargetRef:  "n1",
			Username:   "expected",
			Password:   "wrongpass",
			Enabled:    true,
		},
	}); err != nil {
		t.Fatalf("replace bad bindings: %v", err)
	}

	settings, _ := st.GetSettings()
	settings.ProbeTestURL = upstream.URL + "/generate_204"
	settings.ProbeTimeoutMS = 3000
	if err := st.SaveSettings(settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	svc := NewService(st, nil, nil, nil, nil)
	summary, err := svc.Run(context.Background(), model.ProbeRequest{
		Mode: "verify",
		All:  true,
	})
	if err != nil {
		t.Fatalf("Run verify failed: %v", err)
	}
	if summary.Total != 3 || summary.Succeeded != 2 || summary.Failed != 1 {
		t.Fatalf("expected 3 total (2 ok, 1 error), got %+v", summary)
	}

	goodBindings, err := st.ListPortBindings(p.ID)
	if err != nil {
		t.Fatalf("ListPortBindings good: %v", err)
	}
	for _, b := range goodBindings {
		if b.VerifyStatus != "ok" || b.VerifyLatencyMS <= 0 || b.LastVerifiedAt == 0 {
			t.Fatalf("expected ok verify status on %s:%d, got %+v", b.Protocol, b.Port, b)
		}
	}

	badBindings, err := st.ListPortBindings(pBad.ID)
	if err != nil {
		t.Fatalf("ListPortBindings bad: %v", err)
	}
	if len(badBindings) != 1 || badBindings[0].VerifyStatus != "error" {
		t.Fatalf("expected error verify status for wrong socks5 auth, got %+v", badBindings)
	}
}

func TestParseExitIPResponseSchemas(t *testing.T) {
	tests := []struct {
		name        string
		payload     string
		wantIP      string
		wantCountry string
		wantASN     string
		wantErr     bool
	}{
		{
			name:        "ip.sb schema with integer asn",
			payload:     `{"ip":"203.0.113.10","country_code":"JP","country":"Japan","asn":2497,"asn_organization":"Internet Initiative Japan Inc."}`,
			wantIP:      "203.0.113.10",
			wantCountry: "JP",
			wantASN:     "AS2497 Internet Initiative Japan Inc.",
		},
		{
			name:        "ip-api.com schema",
			payload:     `{"status":"success","country":"United States","countryCode":"US","isp":"Cloudflare, Inc.","as":"AS13335 Cloudflare, Inc.","query":"1.1.1.1"}`,
			wantIP:      "1.1.1.1",
			wantCountry: "US",
			wantASN:     "AS13335 Cloudflare, Inc.",
		},
		{
			name:        "ipinfo.io schema",
			payload:     `{"ip":"8.8.8.8","country":"US","org":"AS15169 Google LLC"}`,
			wantIP:      "8.8.8.8",
			wantCountry: "US",
			wantASN:     "AS15169 Google LLC",
		},
		{
			name:        "custom mock schema with string asn and isp",
			payload:     `{"ip":"198.51.100.7","country":"SG","asn":"AS45102","isp":"Alibaba"}`,
			wantIP:      "198.51.100.7",
			wantCountry: "SG",
			wantASN:     "AS45102 Alibaba",
		},
		{
			name:    "missing ip returns error",
			payload: `{"country":"US"}`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info, err := ParseExitIPResponse([]byte(tc.payload))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", info)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if info.IP != tc.wantIP || info.Country != tc.wantCountry || info.ASN != tc.wantASN {
				t.Fatalf("got %+v, want IP=%q Country=%q ASN=%q", info, tc.wantIP, tc.wantCountry, tc.wantASN)
			}
		})
	}
}

func TestExitIPProbeEndToEnd(t *testing.T) {
	st, subID := openProbeTestStore(t)

	geoServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ip":"198.51.100.42","country_code":"HK","asn":13335,"organization":"Cloudflare"}`)
	}))
	defer geoServer.Close()

	httpHost, httpPort := startMockHTTPProxy(t, "", "")

	if _, _, err := st.ReplaceSubscriptionNodes(subID, []model.ParsedNode{
		{UID: "bound-node", Name: "BoundHK", Type: "vless", Server: "127.0.0.1", ServerPort: 443},
		{UID: "unbound-node", Name: "Unbound", Type: "vless", Server: "127.0.0.1", ServerPort: 443},
	}); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}

	p, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name: "exit-pool",
		Kind: "pinned",
	})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	if err := st.ReplacePoolBindings(p.ID, []model.PortBinding{
		{
			PoolID:     p.ID,
			Port:       httpPort,
			Protocol:   "http",
			Listen:     httpHost,
			TargetType: "node",
			TargetRef:  "bound-node",
			Enabled:    true,
		},
	}); err != nil {
		t.Fatalf("replace bindings: %v", err)
	}

	settings, _ := st.GetSettings()
	settings.ExitIPURL = geoServer.URL
	settings.ProbeTimeoutMS = 3000
	if err := st.SaveSettings(settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	svc := NewService(st, nil, nil, nil, nil)
	summary, err := svc.Run(context.Background(), model.ProbeRequest{
		Mode:     "exit_ip",
		NodeUIDs: []string{"bound-node", "unbound-node"},
	})
	if err != nil {
		t.Fatalf("Run exit_ip failed: %v", err)
	}
	if summary.Total != 2 || summary.Succeeded != 1 || summary.Failed != 1 {
		t.Fatalf("unexpected exit_ip summary: %+v", summary)
	}
	if !strings.Contains(summary.Results[1].Error, "local port binding") {
		t.Fatalf("expected clear unbound node error, got %q", summary.Results[1].Error)
	}

	node, err := st.GetNode("bound-node")
	if err != nil {
		t.Fatalf("GetNode bound-node: %v", err)
	}
	if node.ExitIP != "198.51.100.42" || node.ExitCountry != "HK" || node.ExitASN != "AS13335 Cloudflare" || node.ExitProbedAt == 0 {
		t.Fatalf("unexpected persisted exit ip info: %+v", node)
	}
}

func TestDelayProbeViaClashAPI(t *testing.T) {
	st, subID := openProbeTestStore(t)
	if _, _, err := st.ReplaceSubscriptionNodes(subID, []model.ParsedNode{
		{UID: "clash-ok", Name: "ClashOK", Type: "vless", Server: "1.1.1.1", ServerPort: 443},
		{UID: "clash-fail", Name: "ClashFail", Type: "vless", Server: "1.1.1.2", ServerPort: 443},
	}); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}

	clashSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/proxies/" + core.OutboundTag("clash-ok") + "/delay":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"delay":42}`)
		default:
			http.Error(w, `{"message":"timeout"}`, http.StatusGatewayTimeout)
		}
	}))
	defer clashSrv.Close()

	u, _ := url.Parse(clashSrv.URL)
	mgr := core.NewManager(&fakeClashEngine{addr: u.Host, secret: "test-secret"}, nil)

	svc := NewService(st, mgr, nil, nil, nil)
	summary, err := svc.Run(context.Background(), model.ProbeRequest{
		Mode: "delay",
		All:  true,
	})
	if err != nil {
		t.Fatalf("Run delay failed: %v", err)
	}
	if summary.Total != 2 || summary.Succeeded != 1 || summary.Failed != 1 {
		t.Fatalf("unexpected delay summary: %+v", summary)
	}

	okNode, _ := st.GetNode("clash-ok")
	if okNode.Status != "alive" || okNode.LatencyMS != 42 {
		t.Fatalf("expected clash-ok alive 42ms, got %+v", okNode)
	}
	failNode, _ := st.GetNode("clash-fail")
	if failNode.Status != "dead" || failNode.LatencyMS != 0 {
		t.Fatalf("expected clash-fail dead, got %+v", failNode)
	}
}

func TestWatchdogLifecycle(t *testing.T) {
	st, subID := openProbeTestStore(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	httpHost, httpPort := startMockHTTPProxy(t, "", "")
	if _, _, err := st.ReplaceSubscriptionNodes(subID, []model.ParsedNode{
		{UID: "wd-node", Name: "WD", Type: "vless", Server: "127.0.0.1", ServerPort: 443},
	}); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	p, err := st.CreateProxyPool(model.ProxyPoolRequest{Name: "wd-pool", Kind: "pinned"})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	if err := st.ReplacePoolBindings(p.ID, []model.PortBinding{
		{PoolID: p.ID, Port: httpPort, Protocol: "http", Listen: httpHost, TargetType: "node", TargetRef: "wd-node", Enabled: true},
	}); err != nil {
		t.Fatalf("replace bindings: %v", err)
	}

	settings, _ := st.GetSettings()
	settings.ProbeTestURL = upstream.URL
	settings.HealthCheckIntervalSec = 0 // initially off
	if err := st.SaveSettings(settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	triggered := make(chan struct{}, 4)
	svc := NewService(st, nil, nil, nil, func() {
		select {
		case triggered <- struct{}{}:
		default:
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	svc.StartWatchdog(ctx)
	svc.UpdateWatchdogInterval(1) // enable 1-second watchdog dynamically

	select {
	case <-triggered:
		// verified tick occurred and triggered onStateChanged
	case <-time.After(3500 * time.Millisecond):
		t.Fatal("timed out waiting for watchdog tick to invoke onStateChanged")
	}

	svc.UpdateWatchdogInterval(0) // disable
	svc.StopWatchdog()

	bindings, err := st.ListPortBindings(p.ID)
	if err != nil || len(bindings) != 1 || bindings[0].VerifyStatus != "ok" {
		t.Fatalf("expected watchdog to verify binding ok, got %+v (err=%v)", bindings, err)
	}
	_ = fmt.Sprint("watchdog ok")
}

func TestHealthGuardianFallbackThresholdCircuitBreakerAndLogs(t *testing.T) {
	st, _ := openProbeTestStore(t)

	// 1. Multi-URL fallback: primary returns 503, fallback returns 204 -> binding passes!
	primaryBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer primaryBad.Close()
	fallbackGood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer fallbackGood.Close()

	_, httpProxyPort := startMockHTTPProxy(t, "", "")

	p, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name: "guardian-pool", Kind: "batch", SourceType: "all", Protocol: "http", Listen: "127.0.0.1", StartPort: httpProxyPort,
	})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	deadPort1 := reserveClosedPort(t)
	if err := st.ReplacePoolBindings(p.ID, []model.PortBinding{
		{PoolID: p.ID, Port: httpProxyPort, Protocol: "http", Listen: "127.0.0.1", TargetType: "node", TargetRef: "uid-ok", Enabled: true},
		{PoolID: p.ID, Port: deadPort1, Protocol: "http", Listen: "127.0.0.1", TargetType: "node", TargetRef: "uid-dead", Enabled: true},
	}); err != nil {
		t.Fatalf("replace bindings: %v", err)
	}

	settings, _ := st.GetSettings()
	settings.ProbeTestURL = primaryBad.URL
	settings.ProbeFallbackURLs = fallbackGood.URL
	settings.ProbeTimeoutMS = 2000
	settings.AutoDisableDeadPorts = true
	settings.DeadPortFailThreshold = 3
	if err := st.SaveSettings(settings); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	var (
		logMu   sync.Mutex
		logMsgs []string
	)
	svc := NewService(st, nil, nil, nil, nil)
	svc.SetLogger(func(level, module, msg string) {
		logMu.Lock()
		logMsgs = append(logMsgs, fmt.Sprintf("[%s][%s] %s", level, module, msg))
		logMu.Unlock()
	})

	// Round 1 & Round 2: dead port gets strikes 1/3 and 2/3, MUST remain enabled; ok port passes via fallback URL.
	for round := 1; round <= 2; round++ {
		if _, err := svc.Run(context.Background(), model.ProbeRequest{Mode: "verify", All: true}); err != nil {
			t.Fatalf("round %d verify: %v", round, err)
		}
		bindings, _ := st.ListPortBindings(p.ID)
		for _, b := range bindings {
			if b.Port == httpProxyPort {
				if b.VerifyStatus != "ok" || b.ConsecutiveFailures != 0 || !b.Enabled {
					t.Fatalf("round %d: expected ok port via fallback URL, got %+v", round, b)
				}
			} else if b.Port == deadPort1 {
				if !b.Enabled || b.AutoDisabled || b.ConsecutiveFailures != round {
					t.Fatalf("round %d: expected dead port still open with %d strikes, got %+v", round, round, b)
				}
			}
		}
	}

	// Round 3: dead port reaches 3/3 -> auto-closed (enabled=false, auto_disabled=true) + error logged.
	if _, err := svc.Run(context.Background(), model.ProbeRequest{Mode: "verify", All: true}); err != nil {
		t.Fatalf("round 3 verify: %v", err)
	}
	bindings, _ := st.ListPortBindings(p.ID)
	for _, b := range bindings {
		if b.Port == deadPort1 {
			if b.Enabled || !b.AutoDisabled || b.ConsecutiveFailures != 3 {
				t.Fatalf("round 3: expected dead port auto-disabled at 3 strikes, got %+v", b)
			}
		}
	}

	// Circuit breaker test: 3 closed ports fail simultaneously -> 0 strikes incremented, all stay enabled!
	pCB, err := st.CreateProxyPool(model.ProxyPoolRequest{
		Name: "cb-pool", Kind: "batch", SourceType: "all", Protocol: "http", Listen: "127.0.0.1", StartPort: 25000,
	})
	if err != nil {
		t.Fatalf("create cb pool: %v", err)
	}
	cp1, cp2, cp3 := reserveClosedPort(t), reserveClosedPort(t), reserveClosedPort(t)
	if err := st.ReplacePoolBindings(pCB.ID, []model.PortBinding{
		{PoolID: pCB.ID, Port: cp1, Protocol: "http", Listen: "127.0.0.1", TargetType: "node", TargetRef: "cb-1", Enabled: true},
		{PoolID: pCB.ID, Port: cp2, Protocol: "http", Listen: "127.0.0.1", TargetType: "node", TargetRef: "cb-2", Enabled: true},
		{PoolID: pCB.ID, Port: cp3, Protocol: "http", Listen: "127.0.0.1", TargetType: "node", TargetRef: "cb-3", Enabled: true},
	}); err != nil {
		t.Fatalf("replace cb bindings: %v", err)
	}
	if _, err := svc.Run(context.Background(), model.ProbeRequest{Mode: "verify", PoolID: pCB.ID}); err != nil {
		t.Fatalf("circuit breaker verify: %v", err)
	}
	cbBindings, _ := st.ListPortBindings(pCB.ID)
	for _, b := range cbBindings {
		if !b.Enabled || b.AutoDisabled || b.ConsecutiveFailures != 0 {
			t.Fatalf("expected circuit breaker to keep port open with 0 strikes, got %+v", b)
		}
	}

	// Verify guardian logs captured strikes, auto-close, and circuit breaker.
	joined := strings.Join(logMsgs, "\n")
	for _, want := range []string{"health check failed (1/3)", "auto-closing local port", "circuit breaker tripped"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected guardian log containing %q, got:\n%s", want, joined)
		}
	}
}

func reserveClosedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}
