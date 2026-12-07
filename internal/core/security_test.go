package core

import (
	"encoding/json"
	"strings"
	"testing"

	"sub2proxy/internal/model"
)

func TestSecurityExternalModeBlocksTorAndUnsupported(t *testing.T) {
	p1 := mustFreePort(t)
	cfgBytes, meta, err := GenerateConfig(ConfigInput{
		Nodes: []model.Node{
			{
				UID:     "tor-exec",
				Name:    "Malicious Tor",
				Type:    "tor",
				Enabled: true,
				RawJSON: `{"type":"tor","executable_path":"/bin/sh","data_directory":"/tmp/tor"}`,
			},
			{
				UID:               "unsupported-node",
				Name:              "Unsupported",
				Type:              "vless",
				Enabled:           true,
				UnsupportedReason: "unsupported feature",
				RawJSON:           `{"type":"vless","server":"example.com","server_port":443,"uuid":"11111111-1111-1111-1111-111111111111"}`,
			},
			{
				UID:     "safe-socks",
				Name:    "Safe Socks",
				Type:    "socks",
				Enabled: true,
				RawJSON: `{"type":"socks","server":"127.0.0.1","server_port":1080}`,
			},
		},
		Bindings: []model.PortBinding{
			{ID: 1, Port: p1, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "safe-socks", Enabled: true},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: false,
	})
	if err != nil {
		t.Fatalf("GenerateConfig external mode: %v", err)
	}
	if _, ok := meta.ActiveNodeTags["tor-exec"]; ok {
		t.Fatalf("external mode must never allow tor outbound")
	}
	if _, ok := meta.ActiveNodeTags["unsupported-node"]; ok {
		t.Fatalf("external mode must skip nodes with UnsupportedReason")
	}
	if _, ok := meta.ActiveNodeTags["safe-socks"]; !ok {
		t.Fatalf("expected safe-socks to remain active")
	}
	if strings.Contains(string(cfgBytes), "executable_path") || strings.Contains(string(cfgBytes), `"type": "tor"`) {
		t.Fatalf("generated external config must not contain tor or executable_path:\n%s", string(cfgBytes))
	}
}

func TestSecurityBlocksLocalFilePathsAndRequiresSSHHostKey(t *testing.T) {
	cfgBytes, meta, err := GenerateConfig(ConfigInput{
		Nodes: []model.Node{
			{
				UID:     "ssh-keypath",
				Name:    "SSH File Read",
				Type:    "ssh",
				Enabled: true,
				RawJSON: `{"type":"ssh","server":"ssh.example.com","server_port":22,"user":"root","private_key_path":"/etc/passwd","host_key":["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest"]}`,
			},
			{
				UID:     "tls-certpath",
				Name:    "TLS File Read",
				Type:    "vless",
				Enabled: true,
				RawJSON: `{"type":"vless","server":"v.example.com","server_port":443,"uuid":"11111111-1111-1111-1111-111111111111","tls":{"enabled":true,"certificate_path":"/etc/hosts"}}`,
			},
			{
				UID:     "ssh-no-hostkey",
				Name:    "SSH No Host Key",
				Type:    "ssh",
				Enabled: true,
				RawJSON: `{"type":"ssh","server":"ssh.example.com","server_port":22,"user":"root","password":"pw"}`,
			},
			{
				UID:     "vless-ws-ok",
				Name:    "VLESS WS Valid Path",
				Type:    "vless",
				Enabled: true,
				RawJSON: `{"type":"vless","server":"ws.example.com","server_port":443,"uuid":"11111111-1111-1111-1111-111111111111","tls":{"enabled":true,"server_name":"ws.example.com"},"transport":{"type":"ws","path":"/ws-endpoint"}}`,
			},
		},
		Settings:     model.DefaultSettings(),
		EmbeddedMode: true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig: %v", err)
	}
	for _, blocked := range []string{"ssh-keypath", "tls-certpath", "ssh-no-hostkey"} {
		if _, ok := meta.ActiveNodeTags[blocked]; ok {
			t.Fatalf("expected node %q to be blocked", blocked)
		}
		if _, skipped := meta.SkippedNodes[blocked]; !skipped {
			t.Fatalf("expected node %q in SkippedNodes", blocked)
		}
	}
	if _, ok := meta.ActiveNodeTags["vless-ws-ok"]; !ok {
		t.Fatalf("expected valid transport.path node to stay active; skipped=%+v", meta.SkippedNodes)
	}
	eng := NewEmbeddedEngine(nil)
	if err := eng.Validate(cfgBytes); err != nil {
		t.Fatalf("embedded validate failed: %v", err)
	}
}

func TestSecurityNonLoopbackRequiresAuthAndBlocksPrivateIPs(t *testing.T) {
	pLoop := mustFreePort(t)
	pLanNoAuth := mustFreePort(t)
	pLanAuth := mustFreePort(t)

	settings := model.DefaultSettings()
	settings.BypassLAN = true

	cfgBytes, meta, err := GenerateConfig(ConfigInput{
		Nodes: []model.Node{
			{
				UID:     "n1",
				Name:    "Socks",
				Type:    "socks",
				Enabled: true,
				RawJSON: `{"type":"socks","server":"127.0.0.1","server_port":19999}`,
			},
		},
		Bindings: []model.PortBinding{
			{ID: 1, Port: pLoop, Protocol: "mixed", Listen: "127.0.0.1", TargetType: "node", TargetRef: "n1", Enabled: true},
			{ID: 2, Port: pLanNoAuth, Protocol: "mixed", Listen: "0.0.0.0", TargetType: "node", TargetRef: "n1", Enabled: true},
			{ID: 3, Port: pLanAuth, Protocol: "mixed", Listen: "0.0.0.0", Username: "u1", Password: "p1", TargetType: "node", TargetRef: "n1", Enabled: true},
		},
		Settings:     settings,
		EmbeddedMode: true,
	})
	if err != nil {
		t.Fatalf("GenerateConfig: %v", err)
	}
	if _, ok := meta.InboundTags[2]; ok {
		t.Fatalf("unauthenticated non-loopback binding must be refused")
	}
	if _, ok := meta.InboundTags[1]; !ok {
		t.Fatalf("expected loopback binding to stay active")
	}
	if _, ok := meta.InboundTags[3]; !ok {
		t.Fatalf("expected authenticated non-loopback binding to stay active")
	}

	var parsed map[string]any
	if err := json.Unmarshal(cfgBytes, &parsed); err != nil {
		t.Fatalf("unmarshal generated config: %v", err)
	}
	rules := parsed["route"].(map[string]any)["rules"].([]any)
	foundLoopBypass := false
	foundLanReject := false
	for _, r := range rules {
		rm := r.(map[string]any)
		if rm["ip_is_private"] == true && rm["outbound"] == "direct" {
			inbs := rm["inbound"].([]any)
			if len(inbs) == 1 && inbs[0] == "in-1" {
				foundLoopBypass = true
			}
		}
		if rm["ip_is_private"] == true && rm["action"] == "reject" {
			inbs := rm["inbound"].([]any)
			if len(inbs) == 1 && inbs[0] == "in-3" {
				foundLanReject = true
			}
		}
	}
	if !foundLoopBypass {
		t.Fatalf("expected BypassLAN direct rule scoped only to loopback inbound in-1; rules=%+v", rules)
	}
	if !foundLanReject {
		t.Fatalf("expected ip_is_private reject rule scoped to non-loopback inbound in-3; rules=%+v", rules)
	}

	eng := NewEmbeddedEngine(nil)
	if err := eng.Validate(cfgBytes); err != nil {
		t.Fatalf("embedded sing-box rejected non-loopback reject rule config: %v\n%s", err, string(cfgBytes))
	}
}
