package pool

import (
	"path/filepath"
	"strings"
	"testing"

	"sub2proxy/internal/model"
	"sub2proxy/internal/store"
)

func TestSecurityNonLoopbackPoolRequiresAuth(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "pool-sec.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := NewService(st, nil, nil)

	_, err = svc.CreatePool(model.ProxyPoolRequest{
		Name:      "LAN-Open",
		Kind:      "batch",
		Protocol:  "mixed",
		Listen:    "0.0.0.0",
		StartPort: 32000,
		AuthMode:  "none",
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "requires authentication") {
		t.Fatalf("expected unauthenticated non-loopback pool to be rejected, got: %v", err)
	}

	_, err = svc.CreatePool(model.ProxyPoolRequest{
		Name:         "LAN-Shared-NoPass",
		Kind:         "batch",
		Protocol:     "mixed",
		Listen:       "0.0.0.0",
		StartPort:    32000,
		AuthMode:     "shared",
		AuthUsername: "onlyuser",
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "requires both auth_username and auth_password") {
		t.Fatalf("expected non-loopback shared pool without password to be rejected, got: %v", err)
	}
}
