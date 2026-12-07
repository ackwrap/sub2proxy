package exporter

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sub2proxy/internal/model"
)

func sampleBindings() []model.PortBinding {
	return []model.PortBinding{
		{
			ID:               1,
			PoolID:           10,
			PoolName:         "jp-batch",
			PoolKind:         "batch",
			Port:             20001,
			Protocol:         "mixed",
			Listen:           "0.0.0.0",
			TargetType:       "node",
			TargetRef:        "uid-jp-1",
			TargetName:       "JP-Tokyo-01",
			GroupName:        "Japan",
			SubscriptionName: "main-sub",
			NodeType:         "vless",
			NodeLatencyMS:    88,
			NodeStatus:       "alive",
			ExitIP:           "1.2.3.4",
			ExitCountry:      "JP",
			ExitASN:          "AS1234",
			Username:         "u1",
			Password:         "p@ss:1",
			VerifyStatus:     "ok",
			VerifyLatencyMS:  65,
			Enabled:          true,
		},
		{
			ID:               2,
			PoolID:           10,
			PoolName:         "jp-batch",
			PoolKind:         "batch",
			Port:             20002,
			Protocol:         "socks",
			Listen:           "127.0.0.1",
			TargetType:       "node",
			TargetRef:        "uid-jp-2",
			TargetName:       "JP-Osaka-02",
			GroupName:        "Japan",
			SubscriptionName: "main-sub",
			NodeType:         "trojan",
			NodeLatencyMS:    120,
			NodeStatus:       "dead",
			VerifyStatus:     "error",
			Enabled:          true,
		},
		{
			ID:               3,
			PoolID:           20,
			PoolName:         "us-http",
			PoolKind:         "pinned",
			Port:             20003,
			Protocol:         "http",
			Listen:           "::1",
			TargetType:       "node",
			TargetRef:        "uid-us-1",
			TargetName:       "US-LA-01",
			GroupName:        "USA",
			SubscriptionName: "sub-2",
			NodeType:         "vmess",
			NodeLatencyMS:    180,
			NodeStatus:       "alive",
			ExitIP:           "8.8.4.4",
			ExitCountry:      "US",
			ExitASN:          "AS15169",
			Username:         "httpuser",
			Password:         "httppass",
			VerifyStatus:     "unknown",
			Enabled:          true,
		},
		{
			ID:           4,
			PoolID:       30,
			PoolName:     "gw-sg",
			PoolKind:     "group_gateway",
			Port:         10810,
			Protocol:     "mixed",
			Listen:       "127.0.0.1",
			TargetType:   "group",
			TargetRef:    "7",
			TargetName:   "Singapore",
			GroupName:    "Singapore",
			VerifyStatus: "ok",
			Enabled:      true,
		},
		{
			ID:         5,
			PoolID:     10,
			PoolName:   "jp-batch",
			PoolKind:   "batch",
			Port:       20005,
			Protocol:   "mixed",
			Listen:     "127.0.0.1",
			TargetType: "node",
			TargetRef:  "uid-disabled",
			TargetName: "JP-Disabled",
			GroupName:  "Japan",
			NodeStatus: "alive",
			Enabled:    false,
		},
	}
}

func TestUnverifiedGatewayIsNotAlive(t *testing.T) {
	gateway := sampleBindings()[3]
	gateway.VerifyStatus = "unknown"
	if IsBindingAlive(gateway) {
		t.Fatal("an unverified group gateway was counted as alive")
	}
	got, err := Render([]model.PortBinding{gateway}, model.ExportRequest{Format: "json", AliveOnly: true}, model.DefaultSettings())
	if err != nil || got.RowCount != 0 {
		t.Fatalf("alive-only export included an unverified gateway: %+v, %v", got, err)
	}
}

func TestResolveHost(t *testing.T) {
	tests := []struct {
		name     string
		listen   string
		reqHost  string
		defHost  string
		expected string
	}{
		{"req overrides all", "0.0.0.0", "192.168.1.50", "10.0.0.2", "192.168.1.50"},
		{"default overrides listen", "127.0.0.1", "", "host.docker.internal", "host.docker.internal"},
		{"wildcard ipv4 falls back to loopback", "0.0.0.0", "", "", "127.0.0.1"},
		{"wildcard ipv6 falls back to loopback", "::", "", "", "127.0.0.1"},
		{"empty listen falls back to loopback", "", "", "", "127.0.0.1"},
		{"explicit listen preserved", "192.168.10.5", "", "", "192.168.10.5"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveHost(tc.listen, tc.reqHost, tc.defHost)
			if got != tc.expected {
				t.Fatalf("ResolveHost(%q, %q, %q) = %q, want %q", tc.listen, tc.reqHost, tc.defHost, got, tc.expected)
			}
		})
	}
}

func TestProxyURLAndCurlCommand(t *testing.T) {
	if got := ProxyURL("socks5", "127.0.0.1", 10808, "", ""); got != "socks5://127.0.0.1:10808" {
		t.Fatalf("unexpected no-auth url: %q", got)
	}
	if got := ProxyURL("socks5", "127.0.0.1", 10808, "user@a", "p:ss/1"); got != "socks5://user%40a:p%3Ass%2F1@127.0.0.1:10808" {
		t.Fatalf("unexpected encoded auth url: %q", got)
	}
	if got := ProxyURL("http", "::1", 8080, "admin", "secret"); got != "http://admin:secret@[::1]:8080" {
		t.Fatalf("unexpected ipv6 url: %q", got)
	}
	if got := ProxyURL("socks5", "127.0.0.1", 1080, "onlyuser", ""); got != "socks5://onlyuser@127.0.0.1:1080" {
		t.Fatalf("unexpected user-only url: %q", got)
	}

	mixed := model.PortBinding{
		Port:     20001,
		Protocol: "mixed",
		Listen:   "0.0.0.0",
		Username: "u1",
		Password: "p1",
	}
	if got := CurlCommand(mixed, "10.0.0.5"); got != "curl -x socks5h://u1:p1@10.0.0.5:20001 https://api.ip.sb/ip" {
		t.Fatalf("unexpected mixed curl command: %q", got)
	}

	httpBinding := model.PortBinding{
		Port:     20003,
		Protocol: "http",
		Listen:   "127.0.0.1",
	}
	if got := CurlCommand(httpBinding, ""); got != "curl -x http://127.0.0.1:20003 https://api.ip.sb/ip" {
		t.Fatalf("unexpected http curl command: %q", got)
	}
}

func TestRenderCSVStandardAndBOM(t *testing.T) {
	bindings := sampleBindings()
	settings := model.DefaultSettings()
	settings.ExportHost = "192.168.1.10"

	resp, err := Render(bindings, model.ExportRequest{
		Format:   "csv",
		Template: "standard",
		UTF8BOM:  true,
	}, settings)
	if err != nil {
		t.Fatalf("Render csv standard failed: %v", err)
	}
	if resp.RowCount != 4 {
		t.Fatalf("RowCount = %d, want 4 (disabled binding should be skipped)", resp.RowCount)
	}
	if !strings.HasPrefix(resp.Content, utf8BOM) {
		t.Fatalf("expected UTF-8 BOM prefix")
	}

	body := strings.TrimPrefix(resp.Content, utf8BOM)
	rows, err := csv.NewReader(strings.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("failed to parse CSV: %v", err)
	}
	if len(rows) != 5 {
		t.Fatalf("got %d CSV rows (header+data), want 5", len(rows))
	}

	wantHeader := []string{
		"port", "protocol", "listen", "export_host", "socks5_url", "http_url",
		"username", "password", "pool_name", "bind_type", "group_name", "subscription",
		"node_name", "node_type", "latency_ms", "status", "exit_ip", "country", "asn", "node_uid",
	}
	if strings.Join(rows[0], ",") != strings.Join(wantHeader, ",") {
		t.Fatalf("header mismatch:\n got: %v\nwant: %v", rows[0], wantHeader)
	}

	// Row 1: mixed binding -> both socks5_url and http_url populated, settings.ExportHost applied.
	r1 := rows[1]
	if r1[0] != "20001" || r1[1] != "mixed" || r1[3] != "192.168.1.10" {
		t.Fatalf("unexpected row 1 basics: %v", r1[:6])
	}
	if r1[4] != "socks5://u1:p%40ss%3A1@192.168.1.10:20001" {
		t.Fatalf("unexpected row 1 socks5_url: %q", r1[4])
	}
	if r1[5] != "http://u1:p%40ss%3A1@192.168.1.10:20001" {
		t.Fatalf("unexpected row 1 http_url: %q", r1[5])
	}
	if r1[14] != "65" || r1[15] != "ok" || r1[16] != "1.2.3.4" || r1[17] != "JP" || r1[18] != "AS1234" || r1[19] != "uid-jp-1" {
		t.Fatalf("unexpected row 1 metadata: %v", r1[14:])
	}

	// Row 2: socks binding -> socks5_url only.
	r2 := rows[2]
	if r2[4] == "" || r2[5] != "" {
		t.Fatalf("socks binding should only populate socks5_url: socks5=%q http=%q", r2[4], r2[5])
	}

	// Row 3: http binding -> http_url only.
	r3 := rows[3]
	if r3[4] != "" || r3[5] == "" {
		t.Fatalf("http binding should only populate http_url: socks5=%q http=%q", r3[4], r3[5])
	}
}

func TestRenderCSVSimpleAndExportHostOverride(t *testing.T) {
	bindings := sampleBindings()
	settings := model.DefaultSettings()
	settings.ExportHost = "10.0.0.1"

	resp, err := Render(bindings, model.ExportRequest{
		Format:     "csv",
		Template:   "simple",
		AliveOnly:  true,
		Scheme:     "http",
		ExportHost: "proxy.local",
	}, settings)
	if err != nil {
		t.Fatalf("Render csv simple failed: %v", err)
	}
	if strings.HasPrefix(resp.Content, utf8BOM) {
		t.Fatalf("did not expect UTF-8 BOM when UTF8BOM=false")
	}
	// Alive bindings: ID 1 (verify ok), ID 3 (node alive), ID 4 (group target). ID 2 is error/dead, ID 5 is disabled.
	if resp.RowCount != 3 {
		t.Fatalf("RowCount = %d, want 3", resp.RowCount)
	}

	rows, err := csv.NewReader(strings.NewReader(resp.Content)).ReadAll()
	if err != nil {
		t.Fatalf("parse simple csv failed: %v", err)
	}
	wantHeader := "protocol,host,port,username,password,tag,country"
	if strings.Join(rows[0], ",") != wantHeader {
		t.Fatalf("simple header = %q, want %q", strings.Join(rows[0], ","), wantHeader)
	}
	// First row is mixed with req.Scheme="http" -> protocol should be "http", host overridden to "proxy.local".
	if rows[1][0] != "http" || rows[1][1] != "proxy.local" || rows[1][2] != "20001" || rows[1][5] != "JP-Tokyo-01" || rows[1][6] != "JP" {
		t.Fatalf("unexpected simple row 1: %v", rows[1])
	}
}

func TestRenderJSON(t *testing.T) {
	bindings := sampleBindings()
	resp, err := Render(bindings, model.ExportRequest{
		Format: "json",
	}, model.DefaultSettings())
	if err != nil {
		t.Fatalf("Render json failed: %v", err)
	}

	var doc JSONExportDocument
	if err := json.Unmarshal([]byte(resp.Content), &doc); err != nil {
		t.Fatalf("unmarshal json failed: %v", err)
	}
	if doc.Total != 4 || doc.AliveCount != 3 || len(doc.Entries) != 4 {
		t.Fatalf("unexpected json summary: total=%d alive=%d len=%d", doc.Total, doc.AliveCount, len(doc.Entries))
	}
	if doc.GeneratedAt <= 0 {
		t.Fatalf("expected positive generated_at")
	}
	if doc.Entries[0].Host != "127.0.0.1" || doc.Entries[0].Listen != "0.0.0.0" {
		t.Fatalf("unexpected entry[0] host/listen: %+v", doc.Entries[0])
	}
	if doc.Entries[2].Host != "::1" || doc.Entries[2].HTTPURL != "http://httpuser:httppass@[::1]:20003" {
		t.Fatalf("unexpected ipv6 entry[2]: %+v", doc.Entries[2])
	}
	if doc.Entries[3].BindType != "group" || doc.Entries[3].GroupName != "Singapore" || doc.Entries[3].NodeUID != "" {
		t.Fatalf("unexpected group entry[3]: %+v", doc.Entries[3])
	}
}

func TestRenderTXTURLAndHostPort(t *testing.T) {
	bindings := sampleBindings()

	// Scheme = http -> skips pure socks (port 20002).
	respHTTP, err := Render(bindings, model.ExportRequest{
		Format:   "txt",
		Template: "url",
		Scheme:   "http",
	}, model.DefaultSettings())
	if err != nil {
		t.Fatalf("Render txt http failed: %v", err)
	}
	linesHTTP := strings.Split(strings.TrimSpace(respHTTP.Content), "\n")
	if respHTTP.RowCount != 3 || len(linesHTTP) != 3 {
		t.Fatalf("expected 3 http lines, got rowCount=%d lines=%v", respHTTP.RowCount, linesHTTP)
	}
	for _, line := range linesHTTP {
		if !strings.HasPrefix(line, "http://") {
			t.Fatalf("expected http:// prefix, got %q", line)
		}
	}

	// Scheme = socks5 -> skips pure http (port 20003).
	respSocks, err := Render(bindings, model.ExportRequest{
		Format:   "txt",
		Template: "url",
		Scheme:   "socks5",
	}, model.DefaultSettings())
	if err != nil {
		t.Fatalf("Render txt socks5 failed: %v", err)
	}
	linesSocks := strings.Split(strings.TrimSpace(respSocks.Content), "\n")
	if respSocks.RowCount != 3 || len(linesSocks) != 3 {
		t.Fatalf("expected 3 socks5 lines, got rowCount=%d lines=%v", respSocks.RowCount, linesSocks)
	}
	for _, line := range linesSocks {
		if !strings.HasPrefix(line, "socks5://") {
			t.Fatalf("expected socks5:// prefix, got %q", line)
		}
	}

	// Template = hostport
	respHP, err := Render(bindings, model.ExportRequest{
		Format:   "txt",
		Template: "hostport",
	}, model.DefaultSettings())
	if err != nil {
		t.Fatalf("Render txt hostport failed: %v", err)
	}
	linesHP := strings.Split(strings.TrimSpace(respHP.Content), "\n")
	wantHP := []string{
		"127.0.0.1:20001:u1:p@ss:1",
		"127.0.0.1:20002",
		"[::1]:20003:httpuser:httppass",
		"127.0.0.1:10810",
	}
	if strings.Join(linesHP, "\n") != strings.Join(wantHP, "\n") {
		t.Fatalf("hostport mismatch:\n got:\n%s\nwant:\n%s", strings.Join(linesHP, "\n"), strings.Join(wantHP, "\n"))
	}
}

func TestRenderEnvTemplates(t *testing.T) {
	bindings := sampleBindings()
	settings := model.DefaultSettings()

	cases := []struct {
		tpl      string
		port     int
		contains []string
	}{
		{
			tpl:  "pwsh",
			port: 20001,
			contains: []string{
				`$env:HTTP_PROXY = "http://u1:p%40ss%3A1@127.0.0.1:20001"`,
				`$env:HTTPS_PROXY = "http://u1:p%40ss%3A1@127.0.0.1:20001"`,
				`$env:ALL_PROXY = "socks5://u1:p%40ss%3A1@127.0.0.1:20001"`,
			},
		},
		{
			tpl:  "bash",
			port: 20003,
			contains: []string{
				`export HTTP_PROXY="http://httpuser:httppass@[::1]:20003"`,
				`export HTTPS_PROXY="http://httpuser:httppass@[::1]:20003"`,
				`export ALL_PROXY="http://httpuser:httppass@[::1]:20003"`,
			},
		},
		{
			tpl:  "cmd",
			port: 10810,
			contains: []string{
				`set HTTP_PROXY=http://127.0.0.1:10810`,
				`set HTTPS_PROXY=http://127.0.0.1:10810`,
				`set ALL_PROXY=socks5://127.0.0.1:10810`,
			},
		},
		{
			tpl:  "dotenv",
			port: 20002,
			contains: []string{
				`HTTP_PROXY=socks5://127.0.0.1:20002`,
				`HTTPS_PROXY=socks5://127.0.0.1:20002`,
				`ALL_PROXY=socks5://127.0.0.1:20002`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.tpl, func(t *testing.T) {
			resp, err := Render(bindings, model.ExportRequest{
				Format:   "env",
				Template: tc.tpl,
				Port:     tc.port,
			}, settings)
			if err != nil {
				t.Fatalf("Render env %s failed: %v", tc.tpl, err)
			}
			if resp.RowCount != 1 {
				t.Fatalf("RowCount = %d, want 1", resp.RowCount)
			}
			for _, sub := range tc.contains {
				if !strings.Contains(resp.Content, sub) {
					t.Fatalf("env %s output missing %q:\n%s", tc.tpl, sub, resp.Content)
				}
			}
		})
	}
}

func TestFilteringScopes(t *testing.T) {
	bindings := sampleBindings()

	// ScopePoolID
	resp, err := Render(bindings, model.ExportRequest{Format: "json", ScopePoolID: 20}, model.DefaultSettings())
	if err != nil || resp.RowCount != 1 {
		t.Fatalf("ScopePoolID=20: err=%v count=%d", err, resp.RowCount)
	}

	// ScopeGroupID (matches group binding TargetRef="7")
	resp, err = Render(bindings, model.ExportRequest{Format: "json", ScopeGroupID: 7}, model.DefaultSettings())
	if err != nil || resp.RowCount != 1 {
		t.Fatalf("ScopeGroupID=7: err=%v count=%d", err, resp.RowCount)
	}

	// GroupName + AliveOnly
	resp, err = Render(bindings, model.ExportRequest{Format: "json", GroupName: "Japan", AliveOnly: true}, model.DefaultSettings())
	if err != nil || resp.RowCount != 1 {
		t.Fatalf("GroupName=Japan AliveOnly: err=%v count=%d", err, resp.RowCount)
	}

	// PoolName
	resp, err = Render(bindings, model.ExportRequest{Format: "json", PoolName: "jp-batch"}, model.DefaultSettings())
	if err != nil || resp.RowCount != 2 {
		t.Fatalf("PoolName=jp-batch: err=%v count=%d", err, resp.RowCount)
	}
}

func TestWriteAtomicViaRender(t *testing.T) {
	tmpDir := t.TempDir()
	outPath := filepath.Join(tmpDir, "nested", "dir", "proxies.csv")

	resp, err := Render(sampleBindings(), model.ExportRequest{
		Format:   "csv",
		Template: "standard",
		UTF8BOM:  true,
		FilePath: outPath,
	}, model.DefaultSettings())
	if err != nil {
		t.Fatalf("Render with FilePath failed: %v", err)
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	if string(data) != resp.Content {
		t.Fatalf("file content does not match rendered content")
	}

	// Overwrite atomically with different format/content.
	resp2, err := Render(sampleBindings(), model.ExportRequest{
		Format:    "csv",
		Template:  "simple",
		AliveOnly: true,
		FilePath:  outPath,
	}, model.DefaultSettings())
	if err != nil {
		t.Fatalf("second atomic write failed: %v", err)
	}
	data2, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile after overwrite failed: %v", err)
	}
	if string(data2) != resp2.Content {
		t.Fatalf("overwritten content mismatch")
	}

	entries, err := os.ReadDir(filepath.Dir(outPath))
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "proxies.csv" {
		t.Fatalf("unexpected leftover temp files in dir: %v", entries)
	}
}

type mockFeedProvider struct {
	bindings []model.PortBinding
	settings model.Settings
	health   model.DaemonStatus
}

func (m *mockFeedProvider) ListBindingsForFeed() ([]model.PortBinding, error) {
	return m.bindings, nil
}

func (m *mockFeedProvider) GetSettingsForFeed() (model.Settings, error) {
	return m.settings, nil
}

func (m *mockFeedProvider) GetHealthForFeed() (model.DaemonStatus, error) {
	return m.health, nil
}

func TestFeedServerLiveHTTP(t *testing.T) {
	provider := &mockFeedProvider{
		bindings: sampleBindings(),
		settings: model.DefaultSettings(),
		health: model.DaemonStatus{
			PID:               4242,
			Version:           "0.1.0-test",
			CoreRunning:       true,
			BindingCount:      4,
			AliveBindingCount: 3,
			FeedAPIEnabled:    true,
		},
	}

	fs := NewFeedServer(provider)
	if err := fs.Start("127.0.0.1:0"); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = fs.Stop(ctx)
	}()

	if !fs.IsRunning() {
		t.Fatalf("expected FeedServer.IsRunning() == true")
	}
	addr := fs.ListenAddr()
	if addr == "" {
		t.Fatalf("expected non-empty ListenAddr")
	}
	baseURL := "http://" + addr
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. GET /proxies.csv with query params
	res, err := client.Get(baseURL + "/proxies.csv?group=Japan&alive=1&template=simple&bom=1&host=10.9.8.7&scheme=http")
	if err != nil {
		t.Fatalf("GET /proxies.csv failed: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /proxies.csv status=%d body=%s", res.StatusCode, string(body))
	}
	if !strings.HasPrefix(string(body), utf8BOM) {
		t.Fatalf("expected BOM on /proxies.csv?bom=1")
	}
	csvRows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(body), utf8BOM))).ReadAll()
	if err != nil {
		t.Fatalf("parse feed csv failed: %v", err)
	}
	if len(csvRows) != 2 || csvRows[1][0] != "http" || csvRows[1][1] != "10.9.8.7" || csvRows[1][2] != "20001" {
		t.Fatalf("unexpected feed csv rows: %v", csvRows)
	}

	// 2. GET /proxies.json
	res, err = client.Get(baseURL + "/proxies.json?pool=jp-batch&alive=true&host=192.168.0.2")
	if err != nil {
		t.Fatalf("GET /proxies.json failed: %v", err)
	}
	body, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /proxies.json status=%d", res.StatusCode)
	}
	var doc JSONExportDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("decode feed json failed: %v", err)
	}
	if doc.Total != 1 || doc.AliveCount != 1 || doc.Entries[0].Host != "192.168.0.2" {
		t.Fatalf("unexpected feed json doc: %+v", doc)
	}

	// 3. GET /proxies.txt
	res, err = client.Get(baseURL + "/proxies.txt?alive=1&scheme=socks5")
	if err != nil {
		t.Fatalf("GET /proxies.txt failed: %v", err)
	}
	body, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /proxies.txt status=%d", res.StatusCode)
	}
	txtLines := strings.Split(strings.TrimSpace(string(body)), "\n")
	// Alive + socks5 compatible: port 20001 (mixed) and port 10810 (mixed group); port 20003 is http-only so skipped.
	if len(txtLines) != 2 {
		t.Fatalf("expected 2 socks5 txt lines, got %v", txtLines)
	}

	// 3b. GET /proxies.txt?template=hostport
	res, err = client.Get(baseURL + "/proxies.txt?template=hostport&pool=us-http&host=10.1.2.3")
	if err != nil {
		t.Fatalf("GET /proxies.txt hostport failed: %v", err)
	}
	body, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "10.1.2.3:20003:httpuser:httppass" {
		t.Fatalf("unexpected hostport feed response: status=%d body=%q", res.StatusCode, string(body))
	}

	// 4. GET /health
	res, err = client.Get(baseURL + "/health")
	if err != nil {
		t.Fatalf("GET /health failed: %v", err)
	}
	body, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status=%d", res.StatusCode)
	}
	var health model.DaemonStatus
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("decode health failed: %v", err)
	}
	if health.PID != 4242 || !health.CoreRunning || health.AliveBindingCount != 3 {
		t.Fatalf("unexpected health payload: %+v", health)
	}

	// 5. Read-only check: POST rejected with 405
	res, err = client.Post(baseURL+"/proxies.csv", "text/plain", strings.NewReader("x"))
	if err != nil {
		t.Fatalf("POST /proxies.csv failed: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 Method Not Allowed, got %d", res.StatusCode)
	}

	// 6. Invalid template -> 400 Bad Request
	res, err = client.Get(baseURL + "/proxies.csv?template=invalid")
	if err != nil {
		t.Fatalf("GET invalid template failed: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request, got %d", res.StatusCode)
	}

	// 7. Reconfigure: switch to another ephemeral port, verify it serves, then disable
	if err := fs.Reconfigure(true, "localhost:0"); err != nil {
		t.Fatalf("Reconfigure restart failed: %v", err)
	}
	newAddr := fs.ListenAddr()
	if !fs.IsRunning() || newAddr == "" || newAddr == addr {
		t.Fatalf("expected running on a new address after Reconfigure(true), old=%q new=%q", addr, newAddr)
	}
	res, err = client.Get("http://" + newAddr + "/health")
	if err != nil {
		t.Fatalf("GET /health on reconfigured addr failed: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on reconfigured /health, got %d", res.StatusCode)
	}
	if err := fs.Reconfigure(false, ""); err != nil {
		t.Fatalf("Reconfigure disable failed: %v", err)
	}
	if fs.IsRunning() || fs.ListenAddr() != "" {
		t.Fatalf("expected stopped after Reconfigure(false)")
	}
}
