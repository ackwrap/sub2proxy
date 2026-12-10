package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"sub2proxy/internal/model"
	"sub2proxy/internal/parser"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	sblog "github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func TestGenerateConfig(t *testing.T) {
	settings := model.DefaultSettings()
	settings.LogLevel = "debug"
	settings.BypassLAN = true
	settings.ProbeTestURL = "https://www.gstatic.com/generate_204"

	nodes := []model.Node{
		{
			UID:     "u-socks-1",
			Name:    "Relay 1",
			Type:    "socks",
			Enabled: true,
			RawJSON: `{"type":"socks","name":"Relay 1","server":"198.51.100.1","server_port":1080,"username":"u1","password":"p1"}`,
		},
		{
			UID:     "u-ss-2",
			Name:    "Chained SS",
			Type:    "shadowsocks",
			Enabled: true,
			RawJSON: `{"type":"shadowsocks","name":"Chained SS","server":"198.51.100.2","server_port":8388,"method":"aes-256-gcm","password":"ss-password","_sub2proxy_chain":{"detour":"node:u-socks-1","identity":"u-ss-2"}}`,
		},
		{
			UID:     "u-wg-3",
			Name:    "WG Endpoint",
			Type:    "wireguard",
			Enabled: true,
			RawJSON: `{"type":"wireguard","name":"WG Endpoint","address":["10.0.0.2/32"],"private_key":"cHJpdmF0ZS1rZXktMTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTI=","peers":[{"address":"198.51.100.3","port":51820,"public_key":"cHVibGljLWtleS0xMjM0NTY3ODkwMTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM=","allowed_ips":["0.0.0.0/0"]}]}`,
		},
		{
			UID:     "u-unbound-4",
			Name:    "Unbound Trojan",
			Type:    "trojan",
			Enabled: true,
			RawJSON: `{"type":"trojan","name":"Unbound Trojan","server":"198.51.100.4","server_port":443,"password":"trojan-secret","tls":{"enabled":true,"server_name":"example.com"}}`,
		},
		{
			UID:     "u-disabled-5",
			Name:    "Disabled Node",
			Type:    "socks",
			Enabled: false,
			RawJSON: `{"type":"socks","server":"198.51.100.5","server_port":1080}`,
		},
		{
			UID:     "u-ssr-6",
			Name:    "Supported SSR",
			Type:    "ssr",
			Enabled: true,
			RawJSON: `{"type":"ssr","server":"198.51.100.6","server_port":8388,"cipher":"aes-256-cfb","password":"ssr-password","protocol":"auth_aes128_sha1","protocol-param":"1000:test","obfs":"http_simple","obfs-param":"cdn.example.com","udp":true}`,
		},
		{
			UID:     "u-naive-7",
			Name:    "Unsupported Naive",
			Type:    "naive",
			Enabled: true,
			RawJSON: `{"type":"naive","server":"198.51.100.7","server_port":443}`,
		},
		{
			UID:     "u-snell-8",
			Name:    "Supported Snell",
			Type:    "snell",
			Enabled: true,
			RawJSON: `{"type":"snell","server":"198.51.100.8","server_port":443,"version":4,"psk":"snell-secret-psk","obfs-opts":{"mode":"http","host":"snell.example.com"}}`,
		},
		{
			UID:     "u-mieru-9",
			Name:    "Unsupported Mieru",
			Type:    "mieru",
			Enabled: true,
			RawJSON: `{"type":"mieru","server":"198.51.100.9","server_port":443}`,
		},
		{
			UID:     "u-stls-10",
			Name:    "Unsupported ShadowTLS",
			Type:    "shadowtls",
			Enabled: true,
			RawJSON: `{"type":"shadowtls","server":"198.51.100.10","server_port":443}`,
		},
	}

	groups := []GroupBuildSpec{
		{
			Group: model.NodeGroup{
				ID:              1,
				Name:            "Auto Fastest",
				Type:            "urltest",
				TestIntervalSec: 120,
				ToleranceMS:     80,
				Enabled:         true,
			},
			MemberUIDs: []string{"u-socks-1", "u-ss-2", "u-ssr-6", "u-naive-7"},
		},
		{
			Group: model.NodeGroup{
				ID:              2,
				Name:            "Manual Select",
				Type:            "selector",
				SelectedNodeUID: "u-ss-2",
				Enabled:         true,
			},
			MemberUIDs: []string{"u-socks-1", "u-ss-2"},
		},
		{
			Group: model.NodeGroup{
				ID:      3,
				Name:    "Ordered Fallback",
				Type:    "fallback",
				Enabled: true,
			},
			MemberUIDs: []string{"u-socks-1", "u-unbound-4"},
		},
		{
			Group: model.NodeGroup{
				ID:      4,
				Name:    "Empty Group",
				Type:    "urltest",
				Enabled: true,
			},
			MemberUIDs: []string{"u-naive-7", "u-disabled-5"},
		},
	}

	bindings := []model.PortBinding{
		{
			ID:         10,
			Port:       20001,
			Protocol:   "mixed",
			Listen:     "127.0.0.1",
			TargetType: "node",
			TargetRef:  "u-socks-1",
			Username:   "alice",
			Password:   "secret-pw",
			Enabled:    true,
		},
		{
			ID:         11,
			Port:       20002,
			Protocol:   "socks",
			TargetType: "group",
			TargetRef:  "1",
			Enabled:    true,
		},
		{
			ID:         12,
			Port:       20003,
			Protocol:   "http",
			Listen:     "127.0.0.1",
			TargetType: "group",
			TargetRef:  "2",
			Enabled:    true,
		},
		{
			ID:         13,
			Port:       20004,
			Protocol:   "mixed",
			TargetType: "node",
			TargetRef:  "u-naive-7", // skipped unsupported node
			Enabled:    true,
		},
	}

	cfgBytes, meta, err := GenerateConfig(ConfigInput{
		Nodes:          nodes,
		Groups:         groups,
		Bindings:       bindings,
		Settings:       settings,
		ClashAPIAddr:   "127.0.0.1:19090",
		ClashAPISecret: "clash-secret-123",
		EmbeddedMode:   true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig failed: %v", err)
	}

	// Verify active nodes include unbound enabled node, SSR, and Snell, while skipping unsupported protocols.
	for _, uid := range []string{"u-socks-1", "u-ss-2", "u-wg-3", "u-unbound-4", "u-ssr-6", "u-snell-8"} {
		if meta.ActiveNodeTags[uid] != OutboundTag(uid) {
			t.Errorf("expected active tag for %s, got %q", uid, meta.ActiveNodeTags[uid])
		}
	}
	if _, ok := meta.ActiveNodeTags["u-disabled-5"]; ok {
		t.Errorf("disabled node should not be active")
	}
	for _, uid := range []string{"u-naive-7", "u-mieru-9", "u-stls-10"} {
		if _, ok := meta.SkippedNodes[uid]; !ok {
			t.Errorf("expected unsupported node %s in SkippedNodes", uid)
		}
	}

	// Verify groups (empty group 4 must be omitted).
	if len(meta.GroupTags) != 3 {
		t.Fatalf("expected 3 active groups, got %d: %v", len(meta.GroupTags), meta.GroupTags)
	}
	if _, ok := meta.GroupTags[4]; ok {
		t.Errorf("empty group 4 should not be active")
	}

	// Verify inbounds (binding 13 targeting skipped node must be omitted).
	if len(meta.InboundTags) != 3 {
		t.Fatalf("expected 3 active inbounds, got %d: %v", len(meta.InboundTags), meta.InboundTags)
	}

	// Inspect parsed JSON structure.
	var parsed map[string]any
	if err := json.Unmarshal(cfgBytes, &parsed); err != nil {
		t.Fatalf("generated config is not valid JSON: %v", err)
	}

	// Check log section.
	logMap := parsed["log"].(map[string]any)
	if logMap["level"] != "debug" || logMap["timestamp"] != false {
		t.Errorf("unexpected log section: %v", logMap)
	}

	// Check endpoints contains WireGuard.
	endpoints, ok := parsed["endpoints"].([]any)
	if !ok || len(endpoints) != 1 {
		t.Fatalf("expected 1 wireguard endpoint, got %v", parsed["endpoints"])
	}
	wgEP := endpoints[0].(map[string]any)
	if wgEP["tag"] != "node-u-wg-3" || wgEP["type"] != "wireguard" {
		t.Errorf("unexpected wireguard endpoint: %v", wgEP)
	}
	if _, hasName := wgEP["name"]; hasName {
		t.Errorf("wireguard endpoint still contains stripped field 'name'")
	}

	// Check outbounds: direct + 5 non-wg nodes (socks, ss, trojan, ssr, snell) + 3 groups = 9.
	outbounds := parsed["outbounds"].([]any)
	if len(outbounds) != 9 {
		t.Fatalf("expected 9 outbounds, got %d", len(outbounds))
	}
	byTag := make(map[string]map[string]any)
	for _, item := range outbounds {
		m := item.(map[string]any)
		byTag[m["tag"].(string)] = m
	}

	if _, ok := byTag["direct"]; !ok {
		t.Errorf("missing direct outbound")
	}
	ssrNode := byTag["node-u-ssr-6"]
	if ssrNode["type"] != "shadowsocksr" || ssrNode["method"] != "aes-256-cfb" || ssrNode["protocol_param"] != "1000:test" || ssrNode["obfs_param"] != "cdn.example.com" {
		t.Errorf("unexpected normalized SSR outbound: %v", ssrNode)
	}
	for _, forbidden := range []string{"cipher", "protocol-param", "obfs-param", "udp"} {
		if _, exists := ssrNode[forbidden]; exists {
			t.Errorf("SSR outbound leaked legacy field %q: %v", forbidden, ssrNode)
		}
	}
	snellNode := byTag["node-u-snell-8"]
	if snellNode["type"] != "snell" || snellNode["version"] != float64(4) || snellNode["obfs_mode"] != "http" || snellNode["obfs_host"] != "snell.example.com" {
		t.Errorf("unexpected normalized Snell outbound: %v", snellNode)
	}
	if _, exists := snellNode["obfs-opts"]; exists {
		t.Errorf("Snell outbound leaked legacy obfs-opts: %v", snellNode)
	}
	ssNode := byTag["node-u-ss-2"]
	if ssNode["detour"] != "node-u-socks-1" {
		t.Errorf("expected resolved detour node-u-socks-1, got %v", ssNode["detour"])
	}
	if _, hasChain := ssNode[model.NodeChainMetadataKey]; hasChain {
		t.Errorf("node still contains %s", model.NodeChainMetadataKey)
	}
	if _, hasName := ssNode["name"]; hasName {
		t.Errorf("node still contains stripped field 'name'")
	}

	// Check group types.
	selGroup := byTag["group-2"]
	if selGroup["type"] != "selector" || selGroup["default"] != "node-u-ss-2" {
		t.Errorf("unexpected selector group: %v", selGroup)
	}
	fbGroup := byTag["group-3"]
	if fbGroup["type"] != "urltest" || fbGroup["tolerance"] != float64(5000) {
		t.Errorf("unexpected fallback group (expected urltest tolerance=5000): %v", fbGroup)
	}

	// Check inbounds auth & defaults.
	inbounds := parsed["inbounds"].([]any)
	if len(inbounds) != 3 {
		t.Fatalf("expected 3 inbounds, got %d", len(inbounds))
	}
	in0 := inbounds[0].(map[string]any)
	users, ok := in0["users"].([]any)
	if !ok || len(users) != 1 {
		t.Fatalf("expected 1 auth user on inbound 0, got %v", in0["users"])
	}
	u0 := users[0].(map[string]any)
	if u0["username"] != "alice" || u0["password"] != "secret-pw" {
		t.Errorf("unexpected inbound auth user: %v", u0)
	}
	in1 := inbounds[1].(map[string]any)
	if in1["listen"] != "127.0.0.1" {
		t.Errorf("expected default listen 127.0.0.1, got %v", in1["listen"])
	}
	if _, hasUsers := in1["users"]; hasUsers {
		t.Errorf("did not expect users field when auth is empty")
	}

	// Check route: LAN bypass MUST come before proxy rules.
	routeMap := parsed["route"].(map[string]any)
	if routeMap["final"] != "direct" {
		t.Errorf("expected route.final=direct, got %v", routeMap["final"])
	}
	rules := routeMap["rules"].([]any)
	if len(rules) != 4 {
		t.Fatalf("expected 4 route rules (1 LAN bypass + 3 bindings), got %d", len(rules))
	}
	firstRule := rules[0].(map[string]any)
	if firstRule["ip_is_private"] != true || firstRule["outbound"] != "direct" {
		t.Errorf("expected first rule to be LAN bypass, got %v", firstRule)
	}

	// Check experimental.clash_api.
	exp := parsed["experimental"].(map[string]any)
	clash := exp["clash_api"].(map[string]any)
	if clash["external_controller"] != "127.0.0.1:19090" || clash["secret"] != "clash-secret-123" {
		t.Errorf("unexpected clash_api: %v", clash)
	}

	// Verify embedded sing-box accepts the entire generated config!
	eng := NewEmbeddedEngine(nil)
	if err := eng.Validate(cfgBytes); err != nil {
		t.Fatalf("embedded sing-box rejected generated config: %v\nconfig:\n%s", err, string(cfgBytes))
	}
}

func TestEmbeddedValidate(t *testing.T) {
	eng := NewEmbeddedEngine(nil)

	validCfg, _, err := GenerateConfig(ConfigInput{
		Nodes: []model.Node{
			{
				UID:     "n1",
				Name:    "Local Socks",
				Type:    "socks",
				Enabled: true,
				RawJSON: `{"type":"socks","server":"127.0.0.1","server_port":19999}`,
			},
		},
		Bindings: []model.PortBinding{
			{
				ID:         1,
				Port:       28080,
				Protocol:   "mixed",
				Listen:     "127.0.0.1",
				TargetType: "node",
				TargetRef:  "n1",
				Enabled:    true,
			},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig failed: %v", err)
	}

	if err := eng.Validate(validCfg); err != nil {
		t.Fatalf("expected valid config to pass Validate, got: %v", err)
	}

	// Invalid JSON syntax.
	if err := eng.Validate([]byte(`{not valid json`)); err == nil {
		t.Errorf("expected malformed JSON to fail Validate")
	}

	// Invalid outbound type.
	invalidTypeCfg := []byte(`{"outbounds":[{"type":"nonexistent_proto","tag":"bad"}]}`)
	if err := eng.Validate(invalidTypeCfg); err == nil {
		t.Errorf("expected unknown outbound type to fail Validate")
	}

	// Empty config.
	if err := eng.Validate(nil); err == nil {
		t.Errorf("expected empty config to fail Validate")
	}
}

func TestEmbeddedLifecycleAndClashAPI(t *testing.T) {
	var logsMu sync.Mutex
	var logs []string
	logCB := func(level, msg string) {
		logsMu.Lock()
		logs = append(logs, fmt.Sprintf("[%s] %s", level, msg))
		logsMu.Unlock()
	}

	eng := NewEmbeddedEngine(logCB)
	mgr := NewManager(eng, logCB)

	port1 := mustFreePort(t)
	port2 := mustFreePort(t)

	nodes := []model.Node{
		{
			UID:     "n1",
			Name:    "Node One",
			Type:    "socks",
			Enabled: true,
			RawJSON: `{"type":"socks","server":"127.0.0.1","server_port":19991}`,
		},
		{
			UID:     "n2",
			Name:    "Node Two",
			Type:    "socks",
			Enabled: true,
			RawJSON: `{"type":"socks","server":"127.0.0.1","server_port":19992}`,
		},
	}
	groups := []GroupBuildSpec{
		{
			Group: model.NodeGroup{
				ID:              1,
				Name:            "Selector Group",
				Type:            "selector",
				SelectedNodeUID: "n1",
				Enabled:         true,
			},
			MemberUIDs: []string{"n1", "n2"},
		},
	}

	cfg1, _, err := GenerateConfig(ConfigInput{
		Nodes:  nodes,
		Groups: groups,
		Bindings: []model.PortBinding{
			{
				ID:         1,
				Port:       port1,
				Protocol:   "mixed",
				Listen:     "127.0.0.1",
				TargetType: "group",
				TargetRef:  "1",
				Enabled:    true,
			},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: true,
		// Leave ClashAPIAddr & ClashAPISecret empty to verify auto-provisioning.
	})
	if err != nil {
		t.Fatalf("GenerateConfig cfg1 failed: %v", err)
	}

	ctx := context.Background()
	if err := mgr.Start(ctx, cfg1); err != nil {
		t.Fatalf("Manager.Start failed: %v", err)
	}
	defer func() {
		_ = mgr.Stop()
	}()

	if !mgr.IsRunning() {
		t.Fatalf("expected Manager.IsRunning() == true")
	}
	if mgr.Mode() != "embedded" {
		t.Errorf("expected mode embedded, got %q", mgr.Mode())
	}
	if mgr.Version() == "" {
		t.Errorf("expected non-empty sing-box version")
	}
	if mgr.ClashAPIAddr() == "" || mgr.ClashAPISecret() == "" {
		t.Fatalf("expected auto-provisioned Clash API addr & secret, got addr=%q secret=%q", mgr.ClashAPIAddr(), mgr.ClashAPISecret())
	}

	// Verify local mixed inbound port1 is listening.
	assertPortListening(t, fmt.Sprintf("127.0.0.1:%d", port1))

	// Verify Validate does NOT open ports (can validate cfg1 while port1 is bound).
	if err := mgr.Validate(cfg1); err != nil {
		t.Errorf("expected Validate to succeed while port1 is already listening, got: %v", err)
	}

	// Verify Clash API client works.
	client := mgr.ClashClient()
	if client == nil {
		t.Fatalf("expected non-nil ClashClient")
	}

	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	ver, err := client.Version(reqCtx)
	if err != nil {
		t.Fatalf("ClashClient.Version failed: %v", err)
	}
	if !strings.Contains(ver, "sing-box") {
		t.Errorf("unexpected Clash API version: %q", ver)
	}

	conns, err := client.GetConnections(reqCtx)
	if err != nil {
		t.Fatalf("ClashClient.GetConnections failed: %v", err)
	}
	if conns == nil {
		t.Errorf("expected non-nil connections slice")
	}

	// Verify unauthorized request is rejected.
	badClient := NewClashClient(mgr.ClashAPIAddr(), "wrong-secret")
	if _, err := badClient.GetConnections(reqCtx); err == nil {
		t.Errorf("expected unauthorized Clash API request to fail")
	}

	// Verify selector switching via PUT /proxies/{groupTag}.
	if err := client.SelectProxy(reqCtx, GroupTag(1), OutboundTag("n2")); err != nil {
		t.Fatalf("ClashClient.SelectProxy failed: %v", err)
	}

	// Verify CloseAllConnections succeeds.
	if err := client.CloseAllConnections(reqCtx); err != nil {
		t.Fatalf("ClashClient.CloseAllConnections failed: %v", err)
	}

	// Verify StreamTraffic WebSocket receives at least one tick.
	wsCtx, wsCancel := context.WithTimeout(ctx, 3*time.Second)
	defer wsCancel()
	tickCh := make(chan struct{}, 1)
	wsErrCh := make(chan error, 1)
	go func() {
		wsErrCh <- client.StreamTraffic(wsCtx, func(up, down int64) {
			select {
			case tickCh <- struct{}{}:
				wsCancel()
			default:
			}
		})
	}()
	select {
	case <-tickCh:
	case err := <-wsErrCh:
		t.Fatalf("StreamTraffic exited before delivering a tick: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Clash API traffic tick")
	}

	// Verify invalid Reload fails pre-validation AND keeps previous instance intact!
	if err := mgr.Reload(ctx, []byte(`{"outbounds":[{"type":"broken","password":"super-secret-password"}]}`)); err == nil {
		t.Fatalf("expected invalid reload to fail")
	} else if strings.Contains(err.Error(), "super-secret-password") {
		t.Errorf("reload error leaked secret password: %v", err)
	}
	if !mgr.IsRunning() {
		t.Fatalf("previous instance should remain running after failed reload validation")
	}
	assertPortListening(t, fmt.Sprintf("127.0.0.1:%d", port1))

	// Verify valid Reload switches listener from port1 to port2.
	cfg2, _, err := GenerateConfig(ConfigInput{
		Nodes:  nodes,
		Groups: groups,
		Bindings: []model.PortBinding{
			{
				ID:         2,
				Port:       port2,
				Protocol:   "mixed",
				Listen:     "127.0.0.1",
				TargetType: "group",
				TargetRef:  "1",
				Enabled:    true,
			},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig cfg2 failed: %v", err)
	}

	if err := mgr.Reload(ctx, cfg2); err != nil {
		t.Fatalf("Manager.Reload failed: %v", err)
	}
	assertPortListening(t, fmt.Sprintf("127.0.0.1:%d", port2))
	if _, err := mgr.ClashClient().GetConnections(reqCtx); err != nil {
		t.Fatalf("ClashClient after Reload failed: %v", err)
	}

	// Verify Stop cleanly shuts down core and closes port2.
	if err := mgr.Stop(); err != nil {
		t.Fatalf("Manager.Stop failed: %v", err)
	}
	if mgr.IsRunning() {
		t.Fatalf("expected Manager.IsRunning() == false after Stop")
	}
	assertPortClosed(t, fmt.Sprintf("127.0.0.1:%d", port2))

	logsMu.Lock()
	logCount := len(logs)
	logsMu.Unlock()
	if logCount == 0 {
		t.Errorf("expected LogCallback to capture core/manager log lines")
	}
}

func TestRedactMessageAndConfigError(t *testing.T) {
	msg := strings.Join([]string{
		`dial failed with password=myPlainPass123`,
		`uuid: 550e8400-e29b-41d4-a716-446655440000`,
		`Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig`,
		`url=https://user:urlPass99@example.com/sub?token=tokVal888&foo=bar`,
		`json={"private_key":"privKeyABC","secret":"secXYZ"}`,
		"-----BEGIN PRIVATE KEY-----\nMIIBVQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----",
		`explicit=custom-secret-value`,
	}, " | ")

	redacted := RedactMessage(msg, "custom-secret-value")

	leaks := []string{
		"myPlainPass123",
		"550e8400-e29b-41d4-a716-446655440000",
		"eyJhbGciOiJIUzI1NiJ9.payload.sig",
		"urlPass99",
		"tokVal888",
		"privKeyABC",
		"secXYZ",
		"MIIBVQIBADANBgkqhkiG9w0BAQEFAASC",
		"custom-secret-value",
	}
	for _, secret := range leaks {
		if strings.Contains(redacted, secret) {
			t.Errorf("RedactMessage leaked %q in: %s", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "foo=bar") {
		t.Errorf("RedactMessage over-redacted non-sensitive query param: %s", redacted)
	}

	cfgJSON := []byte(`{
		"outbounds": [
			{"type":"trojan","tag":"n1","password":"RawTrojanSecretValue"}
		],
		"experimental": {
			"clash_api": {"external_controller":"127.0.0.1:9090","secret":"ClashHexSecret999"}
		}
	}`)
	errMsg := "parse outbound failed near RawTrojanSecretValue with controller ClashHexSecret999"
	redactedErr := RedactConfigError(errMsg, cfgJSON)
	if strings.Contains(redactedErr, "RawTrojanSecretValue") || strings.Contains(redactedErr, "ClashHexSecret999") {
		t.Errorf("RedactConfigError leaked config secret: %s", redactedErr)
	}
}

func TestEmbeddedSupportedProtocols(t *testing.T) {
	supported := EmbeddedSupportedProtocols()

	expectedSupported := []string{
		"snell", "shadowsocksr", "vless", "vmess", "trojan", "shadowsocks",
		"hysteria", "hysteria2", "tuic", "anytls", "wireguard", "ssh", "socks", "http",
	}
	for _, proto := range expectedSupported {
		if !supported[proto] {
			t.Errorf("expected EmbeddedSupportedProtocols() to include %q, got map: %v", proto, supported)
		}
		if !IsEmbeddedProtocolSupported(proto) {
			t.Errorf("expected IsEmbeddedProtocolSupported(%q) == true", proto)
		}
		if reason := EmbeddedProtocolUnsupportedReason(proto); reason != "" {
			t.Errorf("expected empty unsupported reason for %q, got %q", proto, reason)
		}
	}

	// Aliases must resolve cleanly via NormalizeProtocolForCore.
	for _, alias := range []string{"ssr", "ss", "hy2", "wg", "socks5", "socks4", "socks4a", "https"} {
		if !IsEmbeddedProtocolSupported(alias) {
			t.Errorf("expected alias %q to be supported in embedded mode", alias)
		}
		if reason := EmbeddedProtocolUnsupportedReason(alias); reason != "" {
			t.Errorf("expected empty unsupported reason for alias %q, got %q", alias, reason)
		}
	}

	// Unsupported / unbuilt / internal types must be excluded.
	expectedExcluded := []string{"mieru", "naive", "shadowtls", "tor", "direct", "block", "selector", "urltest"}
	for _, proto := range expectedExcluded {
		if supported[proto] {
			t.Errorf("expected EmbeddedSupportedProtocols() to exclude %q", proto)
		}
		if IsEmbeddedProtocolSupported(proto) {
			t.Errorf("expected IsEmbeddedProtocolSupported(%q) == false", proto)
		}
		if reason := EmbeddedProtocolUnsupportedReason(proto); reason == "" {
			t.Errorf("expected non-empty unsupported reason for %q", proto)
		}
	}
}

type customTestOutboundOptions struct {
	Server     string `json:"server"`
	ServerPort uint16 `json:"server_port"`
	Token      string `json:"token,omitempty"`
}

type customTestOutbound struct {
	outbound.Adapter
}

func (c *customTestOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return nil, net.ErrClosed
}

func (c *customTestOutbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, net.ErrClosed
}

func TestRegisterCustomOutbound(t *testing.T) {
	const customProto = "custom_test_proto"
	t.Cleanup(func() {
		RegisterCustomOutbound(customProto, nil)
	})

	if IsEmbeddedProtocolSupported(customProto) {
		t.Fatalf("expected %q to be unsupported before registration", customProto)
	}

	var constructedToken string
	RegisterCustomOutbound(customProto, func(registry *outbound.Registry) {
		outbound.Register[customTestOutboundOptions](registry, customProto, func(ctx context.Context, router adapter.Router, logger sblog.ContextLogger, tag string, options customTestOutboundOptions) (adapter.Outbound, error) {
			constructedToken = options.Token
			return &customTestOutbound{
				Adapter: outbound.NewAdapter(customProto, tag, []string{N.NetworkTCP, N.NetworkUDP}, nil),
			}, nil
		})
	})

	if !EmbeddedSupportedProtocols()[customProto] || !IsEmbeddedProtocolSupported(customProto) {
		t.Fatalf("expected %q to be dynamically reported as supported after RegisterCustomOutbound", customProto)
	}

	cfgBytes, meta, err := GenerateConfig(ConfigInput{
		Nodes: []model.Node{
			{
				UID:     "u-custom-1",
				Name:    "Custom Proto Node",
				Type:    customProto,
				Enabled: true,
				RawJSON: `{"type":"custom_test_proto","server":"198.51.100.42","server_port":9443,"token":"hello-dynamic-registry"}`,
			},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig failed: %v", err)
	}
	if meta.ActiveNodeTags["u-custom-1"] != OutboundTag("u-custom-1") {
		t.Fatalf("expected custom protocol node to be active, skipped=%v", meta.SkippedNodes)
	}

	eng := NewEmbeddedEngine(nil)
	if err := eng.Validate(cfgBytes); err != nil {
		t.Fatalf("embedded engine failed to validate custom registered outbound: %v\nconfig:\n%s", err, string(cfgBytes))
	}
	if constructedToken != "hello-dynamic-registry" {
		t.Fatalf("expected custom outbound constructor to decode token %q, got %q", "hello-dynamic-registry", constructedToken)
	}

	// Unregister and verify dynamic removal.
	RegisterCustomOutbound(customProto, nil)
	if IsEmbeddedProtocolSupported(customProto) {
		t.Fatalf("expected %q to be unsupported after unregistration", customProto)
	}
}

func TestEmbeddedStartWithParsedSSRAndSnell(t *testing.T) {
	// 1. Parse a real ssr:// URI (includes obfsparam, protoparam, group, udp:true).
	ssrPass := base64.RawURLEncoding.EncodeToString([]byte("ssr-secret-pw"))
	ssrRemarks := base64.RawURLEncoding.EncodeToString([]byte("SSR-Parsed-URI"))
	ssrObfsParam := base64.RawURLEncoding.EncodeToString([]byte("cdn.example.com"))
	ssrProtoParam := base64.RawURLEncoding.EncodeToString([]byte("1000:user"))
	ssrGroup := base64.RawURLEncoding.EncodeToString([]byte("SubGroup"))
	ssrPayload := fmt.Sprintf("198.51.100.50:8388:auth_aes128_sha1:aes-256-cfb:http_simple:%s/?remarks=%s&obfsparam=%s&protoparam=%s&group=%s",
		ssrPass, ssrRemarks, ssrObfsParam, ssrProtoParam, ssrGroup)
	ssrURI := "ssr://" + base64.RawURLEncoding.EncodeToString([]byte(ssrPayload))

	parsedSSR, err := parser.ParseProxyURI(ssrURI)
	if err != nil {
		t.Fatalf("ParseProxyURI(ssr) failed: %v", err)
	}
	if parsedSSR.UnsupportedReason != "" {
		t.Fatalf("unexpected SSR unsupported reason: %q", parsedSSR.UnsupportedReason)
	}

	// 2. Parse a real snell:// v4 URI with obfs + reuse.
	parsedSnellV4, err := parser.ParseProxyURI("snell://snell-v4-psk@198.51.100.51:440?version=4&obfs=http&obfs-host=snell.example.com&reuse=true#Snell-v4-URI")
	if err != nil {
		t.Fatalf("ParseProxyURI(snell v4) failed: %v", err)
	}
	if parsedSnellV4.UnsupportedReason != "" {
		t.Fatalf("unexpected Snell v4 unsupported reason: %q", parsedSnellV4.UnsupportedReason)
	}

	// 3. Parse a real snell:// v6 URI.
	parsedSnellV6, err := parser.ParseProxyURI("snell://snell-v6-long-psk-12345@198.51.100.52:441?version=6&mode=unshaped#Snell-v6-URI")
	if err != nil {
		t.Fatalf("ParseProxyURI(snell v6) failed: %v", err)
	}
	if parsedSnellV6.UnsupportedReason != "" {
		t.Fatalf("unexpected Snell v6 unsupported reason: %q", parsedSnellV6.UnsupportedReason)
	}

	// 4. Parse a Clash YAML subscription containing both SSR (udp:false) and Snell (obfs-opts).
	clashYAML := []byte(`proxies:
  - name: Clash-Snell-v4
    type: snell
    server: 198.51.100.53
    port: 442
    psk: clash-snell-psk
    version: 4
    obfs-opts:
      mode: tls
      host: tls.example.com
  - name: Clash-SSR-TCP
    type: ssr
    server: 198.51.100.54
    port: 8389
    cipher: chacha20-ietf
    password: clash-ssr-pass
    protocol: origin
    obfs: plain
    udp: false
`)
	clashNodes, err := parser.ParseSubscriptionNodes(clashYAML)
	if err != nil {
		t.Fatalf("ParseSubscriptionNodes(clash) failed: %v", err)
	}
	if len(clashNodes) != 2 {
		t.Fatalf("expected 2 Clash nodes, got %d", len(clashNodes))
	}

	allParsed := []model.ParsedNode{*parsedSSR, *parsedSnellV4, *parsedSnellV6, clashNodes[0], clashNodes[1]}
	nodes := make([]model.Node, 0, len(allParsed))
	for _, pn := range allParsed {
		nodes = append(nodes, model.Node{
			UID:               pn.UID,
			Name:              pn.Name,
			Type:              pn.Type,
			Server:            pn.Server,
			ServerPort:        pn.ServerPort,
			RawJSON:           pn.RawJSON,
			UnsupportedReason: pn.UnsupportedReason,
			Enabled:           true,
		})
	}

	ssrPort := mustFreePort(t)
	snellPort := mustFreePort(t)
	clashSnellPort := mustFreePort(t)

	cfgBytes, meta, err := GenerateConfig(ConfigInput{
		Nodes: nodes,
		Bindings: []model.PortBinding{
			{ID: 1, Port: ssrPort, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: parsedSSR.UID, Enabled: true},
			{ID: 2, Port: snellPort, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: parsedSnellV4.UID, Enabled: true},
			{ID: 3, Port: clashSnellPort, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: clashNodes[0].UID, Enabled: true},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig failed: %v", err)
	}
	if len(meta.SkippedNodes) != 0 {
		t.Fatalf("expected zero skipped nodes, got: %v", meta.SkippedNodes)
	}
	if len(meta.ActiveNodeTags) != len(nodes) {
		t.Fatalf("expected %d active nodes, got %d", len(nodes), len(meta.ActiveNodeTags))
	}

	eng := NewEmbeddedEngine(nil)
	if err := eng.Validate(cfgBytes); err != nil {
		t.Fatalf("embedded engine Validate failed for parsed SSR+Snell config: %v\nconfig:\n%s", err, string(cfgBytes))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := eng.Start(ctx, cfgBytes); err != nil {
		t.Fatalf("embedded engine Start failed for parsed SSR+Snell config: %v\nconfig:\n%s", err, string(cfgBytes))
	}
	defer func() {
		_ = eng.Stop()
	}()

	if !eng.IsRunning() {
		t.Fatalf("expected embedded engine to be running")
	}
	assertPortListening(t, fmt.Sprintf("127.0.0.1:%d", ssrPort))
	assertPortListening(t, fmt.Sprintf("127.0.0.1:%d", snellPort))
	assertPortListening(t, fmt.Sprintf("127.0.0.1:%d", clashSnellPort))
}

func mustFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func assertPortListening(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("expected port %s to be listening, but dial timed out", addr)
}

func assertPortClosed(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 150*time.Millisecond)
		if err != nil {
			return
		}
		_ = conn.Close()
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("expected port %s to be closed, but connection still succeeded", addr)
}

func TestEmbeddedCertificateSHA256AndBadNodeIsolation(t *testing.T) {
	hy2Port := mustFreePort(t)
	vlessPort := mustFreePort(t)
	badPort := mustFreePort(t)

	cfgBytes, meta, err := GenerateConfig(ConfigInput{
		Nodes: []model.Node{
			{
				UID:     "hy2-cert-pin",
				Name:    "US-HY2-Pin",
				Type:    "hysteria2",
				Enabled: true,
				RawJSON: `{
					"type": "hysteria2",
					"server": "hy2.example.com",
					"server_port": 443,
					"password": "secret",
					"tls": {
						"enabled": true,
						"server_name": "hy2.example.com",
						"insecure": true,
						"certificate_sha256": ["95b89cf256ca58006f8d2f090bc8a6ca89b385f424852e82b59f2af384b142d7"]
					}
				}`,
			},
			{
				UID:     "vless-ok",
				Name:    "US-VLESS-OK",
				Type:    "vless",
				Enabled: true,
				RawJSON: `{
					"type": "vless",
					"server": "vless.example.com",
					"server_port": 443,
					"uuid": "11111111-1111-1111-1111-111111111111",
					"tls": {
						"enabled": true,
						"server_name": "vless.example.com"
					}
				}`,
			},
			{
				UID:     "bad-unknown-field",
				Name:    "Broken-Fork-Node",
				Type:    "vless",
				Enabled: true,
				RawJSON: `{
					"type": "vless",
					"server": "broken.example.com",
					"server_port": 443,
					"uuid": "22222222-2222-2222-2222-222222222222",
					"fork_only_unknown_field": true
				}`,
			},
		},
		Bindings: []model.PortBinding{
			{ID: 1, Port: hy2Port, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "hy2-cert-pin", Enabled: true},
			{ID: 2, Port: vlessPort, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "vless-ok", Enabled: true},
			{ID: 3, Port: badPort, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "bad-unknown-field", Enabled: true},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig failed: %v", err)
	}

	if _, ok := meta.ActiveNodeTags["hy2-cert-pin"]; !ok {
		t.Fatalf("expected hy2-cert-pin to remain active after stripping tls.certificate_sha256; skipped=%+v", meta.SkippedNodes)
	}
	if _, ok := meta.ActiveNodeTags["vless-ok"]; !ok {
		t.Fatalf("expected vless-ok to remain active; skipped=%+v", meta.SkippedNodes)
	}
	if _, ok := meta.ActiveNodeTags["bad-unknown-field"]; ok {
		t.Fatalf("expected bad-unknown-field to be isolated and excluded from ActiveNodeTags")
	}
	if _, skipped := meta.SkippedNodes["bad-unknown-field"]; !skipped {
		t.Fatalf("expected bad-unknown-field to be recorded in SkippedNodes")
	}
	if strings.Contains(string(cfgBytes), "certificate_sha256") {
		t.Fatalf("expected tls.certificate_sha256 to be stripped from embedded config")
	}
	if strings.Contains(string(cfgBytes), "certificate_public_key_sha256") {
		t.Fatalf("must never rewrite leaf-cert certificate_sha256 into incompatible certificate_public_key_sha256")
	}
	if _, ok := meta.InboundTags[1]; !ok {
		t.Fatalf("expected hy2 binding to remain active")
	}
	if _, ok := meta.InboundTags[2]; !ok {
		t.Fatalf("expected vless binding to remain active")
	}
	if _, ok := meta.InboundTags[3]; ok {
		t.Fatalf("expected binding pointing to skipped bad node to be omitted")
	}

	eng := NewEmbeddedEngine(nil)
	if err := eng.Validate(cfgBytes); err != nil {
		t.Fatalf("embedded sing-box rejected config after compatibility normalization and bad-node isolation: %v\n%s", err, string(cfgBytes))
	}
}

func TestEmbeddedLogWriterStripsANSIAndDowngradesBenignQUICClose(t *testing.T) {
	type captured struct {
		level string
		msg   string
	}
	var got []captured
	emit := func(level, message string) {
		got = append(got, captured{level: level, msg: message})
	}

	benignANSI := "\x1b[31mERROR\x1b[0m[0006] [\x1b[38;5;47m3541296159\x1b[0m 415ms] connection: connection upload closed: stream 12 canceled by remote with error code 0"
	realErrANSI := "\x1b[31mERROR\x1b[0m[0007] outbound/hysteria2: auth failed for secret-tok-123: stream 12 canceled by remote with error code 256"

	infoWriter := &embeddedLogWriter{
		level:  sblog.LevelInfo,
		emit:   emit,
		secret: "secret-tok-123",
	}
	infoWriter.WriteMessage(sblog.LevelError, benignANSI)  // downgraded to Debug -> suppressed at Info
	infoWriter.WriteMessage(sblog.LevelError, realErrANSI) // kept as Error, ANSI stripped & redacted

	if len(got) != 1 {
		t.Fatalf("expected 1 emitted log at info level, got %d: %+v", len(got), got)
	}
	if got[0].level != "error" {
		t.Fatalf("expected error level for real failure, got %q", got[0].level)
	}
	if strings.Contains(got[0].msg, "\x1b") {
		t.Fatalf("expected ANSI escape codes stripped, got %q", got[0].msg)
	}
	if strings.Contains(got[0].msg, "secret-tok-123") {
		t.Fatalf("expected secret redacted, got %q", got[0].msg)
	}

	got = nil
	debugWriter := &embeddedLogWriter{
		level: sblog.LevelDebug,
		emit:  emit,
	}
	debugWriter.WriteMessage(sblog.LevelError, benignANSI)
	if len(got) != 1 || got[0].level != "debug" {
		t.Fatalf("expected benign QUIC close emitted at debug level, got %+v", got)
	}
	if strings.Contains(got[0].msg, "\x1b") || strings.HasPrefix(got[0].msg, "ERROR[") {
		t.Fatalf("expected clean DEBUG prefix without ANSI codes, got %q", got[0].msg)
	}
	if lvl := inferSingboxLogLevel(StripANSI(benignANSI)); lvl != "debug" {
		t.Fatalf("expected external log level inference to downgrade benign QUIC close to debug, got %q", lvl)
	}
}
