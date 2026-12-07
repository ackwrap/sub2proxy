package vless_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"testing"

	"sub2proxy/internal/core"
	"sub2proxy/internal/model"
	"sub2proxy/internal/parser"
)

func TestDynamicVLESSEncryptionValidation(t *testing.T) {
	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate x25519 key: %v", err)
	}
	pubB64 := base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes())
	validEnc := "mlkem768x25519plus.native.0rtt." + pubB64

	engine := core.NewEmbeddedEngine(nil)

	t.Run("standard vless with encryption=none validates", func(t *testing.T) {
		uri := "vless://11111111-1111-1111-1111-111111111111@vless-plain.example.com:443?encryption=none&security=tls&sni=vless-plain.example.com#VLESS-Plain"
		parsed, err := parser.ParseProxyURI(uri)
		if err != nil {
			t.Fatalf("ParseProxyURI: %v", err)
		}
		node := model.Node{
			UID:        parsed.UID,
			Name:       parsed.Name,
			Type:       parsed.Type,
			Server:     parsed.Server,
			ServerPort: parsed.ServerPort,
			RawJSON:    parsed.RawJSON,
			Enabled:    true,
		}
		cfg, meta, err := core.GenerateConfig(core.ConfigInput{
			Nodes:        []model.Node{node},
			Settings:     model.DefaultSettings(),
			EmbeddedMode: true,
		})
		if err != nil {
			t.Fatalf("GenerateConfig: %v", err)
		}
		if _, ok := meta.ActiveNodeTags[node.UID]; !ok {
			t.Fatalf("expected VLESS plain node in active tags; skipped=%v", meta.SkippedNodes)
		}
		if err := engine.Validate(cfg); err != nil {
			t.Fatalf("Validate standard VLESS failed: %v", err)
		}
	})

	t.Run("vless with mlkem768x25519plus encryption validates and starts", func(t *testing.T) {
		uri := "vless://22222222-2222-2222-2222-222222222222@vless-pq.example.com:443?encryption=" + validEnc + "&security=tls&sni=vless-pq.example.com#VLESS-PQ"
		parsed, err := parser.ParseProxyURI(uri)
		if err != nil {
			t.Fatalf("ParseProxyURI: %v", err)
		}
		node := model.Node{
			UID:        parsed.UID,
			Name:       parsed.Name,
			Type:       parsed.Type,
			Server:     parsed.Server,
			ServerPort: parsed.ServerPort,
			RawJSON:    parsed.RawJSON,
			Enabled:    true,
		}
		cfg, meta, err := core.GenerateConfig(core.ConfigInput{
			Nodes:        []model.Node{node},
			Settings:     model.DefaultSettings(),
			EmbeddedMode: true,
		})
		if err != nil {
			t.Fatalf("GenerateConfig: %v", err)
		}
		if _, ok := meta.ActiveNodeTags[node.UID]; !ok {
			t.Fatalf("expected VLESS PQ node in active tags; skipped=%v", meta.SkippedNodes)
		}
		if err := engine.Validate(cfg); err != nil {
			t.Fatalf("Validate VLESS encryption failed: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		if err := engine.Start(ctx, cfg); err != nil {
			t.Fatalf("Start VLESS encryption failed: %v", err)
		}
		if err := engine.Stop(); err != nil {
			t.Fatalf("Stop failed: %v", err)
		}
	})

	t.Run("vless with invalid encryption is rejected cleanly", func(t *testing.T) {
		raw, _ := json.Marshal(map[string]any{
			"type":        "vless",
			"server":      "vless-bad.example.com",
			"server_port": 443,
			"uuid":        "33333333-3333-3333-3333-333333333333",
			"encryption":  "mlkem768x25519plus.invalid.0rtt.badkey",
		})
		node := model.Node{
			UID:        "vlessbad00000001",
			Name:       "VLESS-Bad",
			Type:       "vless",
			Server:     "vless-bad.example.com",
			ServerPort: 443,
			RawJSON:    string(raw),
			Enabled:    true,
		}
		cfg, _, err := core.GenerateConfig(core.ConfigInput{
			Nodes:        []model.Node{node},
			Settings:     model.DefaultSettings(),
			EmbeddedMode: true,
		})
		if err != nil {
			t.Fatalf("GenerateConfig: %v", err)
		}
		if err := engine.Validate(cfg); err == nil {
			t.Fatalf("expected invalid vless encryption to fail validation, got nil")
		}
	})
}
