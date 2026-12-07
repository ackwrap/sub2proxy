package core

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestExternalStartReportsChildExitBeforeReadiness(t *testing.T) {
	// The Go executable rejects the core's run arguments and exits without
	// opening any listeners, after successfully spawning.
	bin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("Go executable unavailable: %v", err)
	}
	engine := NewExternalEngine(bin, t.TempDir(), nil)
	t.Cleanup(func() { _ = engine.Stop() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err = engine.Start(ctx, []byte(`{"outbounds":[]}`))
	if err == nil || !strings.Contains(err.Error(), "exited before readiness") {
		t.Fatalf("expected child exit error, got %v", err)
	}
	if engine.IsRunning() {
		t.Fatal("exited process is marked running")
	}
}
