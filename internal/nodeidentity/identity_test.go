package nodeidentity

import (
	"encoding/json"
	"testing"

	"sub2proxy/internal/model"
)

func TestStableUIDDeterministicAndIgnoresName(t *testing.T) {
	nodeA := model.ParsedNode{
		Name:       "HK-01",
		Type:       "vless",
		Server:     "hk.example.com",
		ServerPort: 443,
		RawJSON:    `{"type":"vless","server":"hk.example.com","server_port":443,"uuid":"11111111-1111-1111-1111-111111111111","tls":{"enabled":true,"server_name":"sni.example.com","utls":{"enabled":true,"fingerprint":"chrome"}},"transport":{"type":"ws","path":"/ws","headers":{"Host":"ws.example.com"}}}`,
	}
	nodeB := nodeA
	nodeB.Name = "HK-Renamed-02"

	uidA := StableUID(nodeA)
	uidB := StableUID(nodeB)

	if len(uidA) != 16 {
		t.Fatalf("expected 16-char hex UID, got %q (len=%d)", uidA, len(uidA))
	}
	if uidA != uidB {
		t.Fatalf("renaming node must not change StableUID: %q != %q", uidA, uidB)
	}
}

func TestStableUIDChangesOnConnectionFields(t *testing.T) {
	base := model.ParsedNode{
		Name:       "Node",
		Type:       "vless",
		Server:     "edge.example.com",
		ServerPort: 443,
		RawJSON:    `{"type":"vless","server":"edge.example.com","server_port":443,"uuid":"aaaa","tls":{"enabled":true,"server_name":"edge.example.com"},"transport":{"type":"ws","path":"/a","headers":{"Host":"a.example.com"}}}`,
	}
	baseUID := StableUID(base)

	mutations := []struct {
		name string
		node model.ParsedNode
	}{
		{
			name: "different port",
			node: model.ParsedNode{Type: "vless", Server: "edge.example.com", ServerPort: 8443, RawJSON: base.RawJSON},
		},
		{
			name: "different uuid",
			node: model.ParsedNode{Type: "vless", Server: "edge.example.com", ServerPort: 443, RawJSON: `{"type":"vless","server":"edge.example.com","server_port":443,"uuid":"bbbb","tls":{"enabled":true,"server_name":"edge.example.com"},"transport":{"type":"ws","path":"/a","headers":{"Host":"a.example.com"}}}`},
		},
		{
			name: "different sni",
			node: model.ParsedNode{Type: "vless", Server: "edge.example.com", ServerPort: 443, RawJSON: `{"type":"vless","server":"edge.example.com","server_port":443,"uuid":"aaaa","tls":{"enabled":true,"server_name":"other.example.com"},"transport":{"type":"ws","path":"/a","headers":{"Host":"a.example.com"}}}`},
		},
		{
			name: "different ws path",
			node: model.ParsedNode{Type: "vless", Server: "edge.example.com", ServerPort: 443, RawJSON: `{"type":"vless","server":"edge.example.com","server_port":443,"uuid":"aaaa","tls":{"enabled":true,"server_name":"edge.example.com"},"transport":{"type":"ws","path":"/b","headers":{"Host":"a.example.com"}}}`},
		},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			if got := StableUID(tc.node); got == baseUID {
				t.Fatalf("expected different UID for %s, both were %q", tc.name, got)
			}
		})
	}
}

func TestStableUIDFallbackWithoutRawJSON(t *testing.T) {
	node := model.ParsedNode{
		Name:       "Fallback",
		Type:       "socks",
		Server:     "127.0.0.1",
		ServerPort: 1080,
		RawJSON:    "not-json",
	}
	uid := StableUID(node)
	if len(uid) != 16 {
		t.Fatalf("expected valid fallback UID, got %q", uid)
	}
	if StableUID(model.ParsedNode{Type: "socks", Server: "127.0.0.1", ServerPort: 1080}) != uid {
		t.Fatal("empty and invalid RawJSON should fall back identically")
	}
}

func TestStableUIDSSHDefaultUserAndOptions(t *testing.T) {
	implicitRoot := model.ParsedNode{
		Type:       "ssh",
		Server:     "ssh.example.com",
		ServerPort: 22,
		RawJSON:    `{"type":"ssh","server":"ssh.example.com","server_port":22,"password":"secret"}`,
	}
	explicitRoot := model.ParsedNode{
		Type:       "ssh",
		Server:     "ssh.example.com",
		ServerPort: 22,
		RawJSON:    `{"type":"ssh","server":"ssh.example.com","server_port":22,"user":"root","password":"secret"}`,
	}
	deployUser := model.ParsedNode{
		Type:       "ssh",
		Server:     "ssh.example.com",
		ServerPort: 22,
		RawJSON:    `{"type":"ssh","server":"ssh.example.com","server_port":22,"user":"deploy","password":"secret"}`,
	}

	if StableUID(implicitRoot) != StableUID(explicitRoot) {
		t.Fatal("SSH implicit root user should match explicit root user")
	}
	if StableUID(implicitRoot) == StableUID(deployUser) {
		t.Fatal("different SSH users must produce different UIDs")
	}
}

func TestStableUIDWireGuardPeers(t *testing.T) {
	wgA := model.ParsedNode{
		Type:       "wireguard",
		Server:     "wg.example.com",
		ServerPort: 51820,
		RawJSON:    `{"type":"wireguard","address":["10.0.0.2/32"],"private_key":"priv-a","peers":[{"address":"wg.example.com","port":51820,"public_key":"pub-a"}]}`,
	}
	wgB := model.ParsedNode{
		Type:       "wireguard",
		Server:     "wg.example.com",
		ServerPort: 51820,
		RawJSON:    `{"type":"wireguard","address":["10.0.0.2/32"],"private_key":"priv-a","peers":[{"address":"wg.example.com","port":51820,"public_key":"pub-b"}]}`,
	}
	if StableUID(wgA) == StableUID(wgB) {
		t.Fatal("different WireGuard peers must produce different UIDs")
	}
}

func TestStableUIDIncludesChainIdentity(t *testing.T) {
	makeNode := func(identity string) model.ParsedNode {
		cfg := map[string]any{
			"type":        "http",
			"server":      "exit.example.com",
			"server_port": 8080,
			model.NodeChainMetadataKey: model.NodeChain{
				Detour:   "node:front1",
				Identity: identity,
			},
		}
		raw, _ := json.Marshal(cfg)
		return model.ParsedNode{
			Type:       "http",
			Server:     "exit.example.com",
			ServerPort: 8080,
			RawJSON:    string(raw),
		}
	}
	if StableUID(makeNode("node:front1")) == StableUID(makeNode("node:front2")) {
		t.Fatal("different chain identities must produce different UIDs")
	}
}
