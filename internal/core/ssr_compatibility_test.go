package core

import (
	"testing"

	"sub2proxy/internal/model"
)

func TestGenerateConfigIsolatesIncompatibleSSR(t *testing.T) {
	cfg, meta, err := GenerateConfig(ConfigInput{
		EmbeddedMode: true,
		Nodes: []model.Node{
			{UID: "unsupported", Type: "ssr", Enabled: true, RawJSON: `{"type":"ssr","server":"192.0.2.1","server_port":443,"cipher":"unsupported","password":"fixture"}`},
			{UID: "healthy", Type: "socks", Enabled: true, RawJSON: `{"type":"socks","server":"192.0.2.2","server_port":1080}`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if meta.SkippedNodes["unsupported"] == "" || meta.ActiveNodeTags["healthy"] == "" {
		t.Fatalf("incompatible SSR node was not isolated: %+v", meta)
	}
	if err := NewEmbeddedEngine(nil).Validate(cfg); err != nil {
		t.Fatalf("the remaining configuration does not validate: %v", err)
	}
}
