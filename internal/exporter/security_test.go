package exporter

import (
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sub2proxy/internal/model"
)

type secFeedProvider struct {
	bindings []model.PortBinding
	settings model.Settings
	status   model.DaemonStatus
}

func (p *secFeedProvider) ListBindingsForFeed() ([]model.PortBinding, error) { return p.bindings, nil }
func (p *secFeedProvider) GetSettingsForFeed() (model.Settings, error)       { return p.settings, nil }
func (p *secFeedProvider) GetHealthForFeed() (model.DaemonStatus, error)     { return p.status, nil }

func TestSecurityFeedAuthRequiredWhenTokenSet(t *testing.T) {
	provider := &secFeedProvider{
		bindings: []model.PortBinding{
			{ID: 1, Port: 20000, Protocol: "mixed", Listen: "127.0.0.1", Username: "alice", Password: "secret", Enabled: true, TargetType: "node", TargetName: "US-1"},
		},
		settings: model.DefaultSettings(),
		status:   model.DaemonStatus{CoreRunning: true},
	}

	fs := NewFeedServer(provider)
	fs.SetAuthToken("feed-secret-token-123")
	h := fs.Handler()

	// /health stays accessible without token (returns no credentials).
	recHealth := httptest.NewRecorder()
	reqHealth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:38470/health", nil)
	h.ServeHTTP(recHealth, reqHealth)
	if recHealth.Code != http.StatusOK {
		t.Fatalf("expected /health 200 without auth, got %d", recHealth.Code)
	}
	if strings.Contains(recHealth.Body.String(), "secret") {
		t.Fatalf("/health must never leak proxy credentials")
	}

	// Direct loopback requests (127.0.0.1 / ::1) are exempt from auth for local scripts.
	for _, remoteAddr := range []string{"127.0.0.1:54321", "[::1]:54322"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:38470/proxies.json", nil)
		req.RemoteAddr = remoteAddr
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected direct loopback %s -> 200 without auth, got %d: %s", remoteAddr, rec.Code, rec.Body.String())
		}
	}

	// Non-loopback remote, forwarded requests, and cross-origin browser requests require auth.
	for _, tc := range []struct {
		name   string
		remote string
		header map[string]string
	}{
		{name: "remote LAN IP", remote: "192.168.1.50:55555"},
		{name: "X-Forwarded-For", remote: "127.0.0.1:55555", header: map[string]string{"X-Forwarded-For": "203.0.113.10"}},
		{name: "cross-origin browser", remote: "127.0.0.1:55555", header: map[string]string{"Origin": "https://evil.example.com"}},
	} {
		for _, path := range []string{"/proxies.csv", "/proxies.json", "/proxies.txt"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:38470"+path, nil)
			req.RemoteAddr = tc.remote
			for k, v := range tc.header {
				req.Header.Set(k, v)
			}
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected %s %s without token -> 401, got %d", tc.name, path, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("unauthorized %s %s leaked credentials", tc.name, path)
			}
		}
	}

	// Non-loopback/forwarded request with valid Bearer token succeeds.
	recAuth := httptest.NewRecorder()
	reqAuth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:38470/proxies.json", nil)
	reqAuth.RemoteAddr = "192.168.1.50:55555"
	reqAuth.Header.Set("Authorization", "Bearer feed-secret-token-123")
	h.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("expected /proxies.json with Bearer token -> 200, got %d: %s", recAuth.Code, recAuth.Body.String())
	}
}

func TestSecurityCSVFormulaInjectionNeutralized(t *testing.T) {
	bindings := []model.PortBinding{
		{
			ID:               1,
			Port:             20001,
			Protocol:         "mixed",
			Listen:           "127.0.0.1",
			Enabled:          true,
			PoolName:         "+PoolCalc",
			GroupName:        "@GroupCmd",
			SubscriptionName: "-SubExpr",
			TargetType:       "node",
			TargetRef:        "uid-formula",
			TargetName:       "=CMD|' /C calc'!A0",
			ExitCountry:      "=HYPERLINK(\"http://evil\")",
			ExitASN:          "\t=1+1",
		},
	}

	for _, tmpl := range []string{"standard", "simple"} {
		resp, err := Render(bindings, model.ExportRequest{Format: "csv", Template: tmpl}, model.DefaultSettings())
		if err != nil {
			t.Fatalf("Render csv/%s: %v", tmpl, err)
		}
		rows, err := csv.NewReader(strings.NewReader(resp.Content)).ReadAll()
		if err != nil || len(rows) != 2 {
			t.Fatalf("parse csv/%s: err=%v rows=%d", tmpl, err, len(rows))
		}
		for idx, cell := range rows[1] {
			trimmed := strings.TrimLeft(cell, " \t\r\n")
			if trimmed != "" && strings.ContainsRune("=+-@", rune(trimmed[0])) {
				t.Fatalf("csv/%s col %d still starts with formula trigger: %q", tmpl, idx, cell)
			}
		}
	}
}
