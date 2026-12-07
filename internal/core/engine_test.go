package core

import (
	"context"
	"errors"
	"testing"
)

type applyTestEngine struct {
	Engine
	running  bool
	startErr error
	starts   int
}

func (e *applyTestEngine) Validate([]byte) error  { return nil }
func (e *applyTestEngine) Mode() string           { return "test" }
func (e *applyTestEngine) Version() string        { return "test" }
func (e *applyTestEngine) ClashAPIAddr() string   { return "" }
func (e *applyTestEngine) ClashAPISecret() string { return "" }
func (e *applyTestEngine) IsRunning() bool        { return e.running }

func (e *applyTestEngine) Start(context.Context, []byte) error {
	if e.startErr != nil {
		return e.startErr
	}
	e.running = true
	e.starts++
	return nil
}

func (e *applyTestEngine) Stop() error {
	e.running = false
	return nil
}

func TestApplyConfigRestoresPreviousEngineOnStartOrCommitFailure(t *testing.T) {
	ctx := context.Background()
	previous := &applyTestEngine{}
	mgr := NewManager(previous, nil)
	oldConfig := []byte(`{"outbounds":[]}`)
	newConfig := []byte(`{"outbounds":[{"type":"direct"}]}`)
	if err := mgr.Start(ctx, oldConfig); err != nil {
		t.Fatal(err)
	}

	for i, tc := range []struct {
		name     string
		startErr error
	}{
		{name: "start", startErr: errors.New("cannot bind")},
		{name: "commit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replacement := &applyTestEngine{startErr: tc.startErr}
			committed := false
			err := mgr.ApplyConfig(ctx, newConfig, replacement, func() error {
				committed = true
				return errors.New("save failed")
			})
			if err == nil || committed != (tc.startErr == nil) {
				t.Fatalf("unexpected result: error=%v, commit attempted=%t", err, committed)
			}
			if !previous.running || previous.starts != i+2 || replacement.running ||
				string(mgr.ActiveConfig()) != string(oldConfig) {
				t.Fatal("failed change did not restore the previous engine and configuration")
			}
		})
	}
}
