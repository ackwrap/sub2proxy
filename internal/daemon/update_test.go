package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
)

func TestUpdateModePersistsAcrossSettingsAndRestart(t *testing.T) {
	p := t.TempDir()
	start := func() (*Daemon, *control.Client) {
		t.Helper()
		d, err := New(Options{DataDir: p})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Stop() })
		info := d.RuntimeInfo()
		return d, control.NewClient(info.ControlAddr, info.Token)
	}
	d, client := start()
	status, err := client.RunUpdate(t.Context(), model.UpdateRequest{Action: "status"})
	if err != nil || status.Mode != model.UpdateCheck {
		t.Fatalf("initial update policy: %+v, %v", status, err)
	}
	if _, err := client.RunUpdate(t.Context(), model.UpdateRequest{Action: "mode", Mode: "invalid"}); !errors.Is(err, control.ErrBadRequest) {
		t.Fatalf("invalid mode error: %v", err)
	}
	if _, err := client.RunUpdate(t.Context(), model.UpdateRequest{Action: "mode", Mode: model.UpdateOff}); err != nil {
		t.Fatal(err)
	}
	settings, err := client.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.Language = "zh"
	if _, err := client.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if err := d.Stop(); err != nil {
		t.Fatal(err)
	}

	_, client = start()
	status, err = client.RunUpdate(t.Context(), model.UpdateRequest{Action: "status"})
	if err != nil || status.Mode != model.UpdateOff {
		t.Fatalf("update policy after restart: %+v, %v", status, err)
	}
}

func TestReplaceExecutableRetainsOldVersionAndRestoresOnFailure(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sub2proxy")
	staged := filepath.Join(dir, "staged")
	backup := filepath.Join(dir, "backup")
	if err := os.WriteFile(target, []byte("previous"), 0o755); err != nil {
		t.Fatal(err)
	}
	assertContents := func(path, want string) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", path, data, err, want)
		}
	}
	if err := replaceExecutable(target, staged, backup); err == nil {
		t.Fatal("replace succeeded without staged executable")
	}
	assertContents(target, "previous")

	if err := os.WriteFile(staged, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceExecutable(target, staged, backup); err != nil {
		t.Fatal(err)
	}
	assertContents(target, "new")
	assertContents(backup, "previous")
}
