package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sub2proxy/internal/daemon"
	"sub2proxy/internal/model"
)

func execCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func TestVersionCmd(t *testing.T) {
	out, err := execCLI(t, "version")
	if err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.Contains(out, "sub2proxy") {
		t.Fatalf("expected version output to contain sub2proxy, got %q", out)
	}

	jsonOut, err := execCLI(t, "version", "--json")
	if err != nil {
		t.Fatalf("version --json failed: %v", err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(jsonOut), &payload); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, jsonOut)
	}
	if payload["version"] == "" {
		t.Fatalf("expected non-empty version field in %v", payload)
	}
}

func TestCLISubcommandsAgainstDaemon(t *testing.T) {
	dataDir := t.TempDir()
	d, err := daemon.New(daemon.Options{
		DataDir:     dataDir,
		ControlAddr: "127.0.0.1:0",
		Version:     "test-1.0.0",
	})
	if err != nil {
		t.Fatalf("daemon.New: %v", err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer func() { _ = d.Stop() }()

	// 1. daemon status --json
	out, err := execCLI(t, "--data-dir", dataDir, "--json", "daemon", "status")
	if err != nil {
		t.Fatalf("daemon status failed: %v\n%s", err, out)
	}
	var status model.DaemonStatus
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatalf("decode status json: %v\n%s", err, out)
	}
	if status.Version != "test-1.0.0" {
		t.Fatalf("unexpected version %q", status.Version)
	}

	// 2. sub import --file
	subFile := filepath.Join(t.TempDir(), "nodes.txt")
	content := strings.Join([]string{
		"socks5://127.0.0.1:19991#JP-Tokyo-01",
		"socks5://127.0.0.1:19992#US-West-01",
	}, "\n")
	if err := os.WriteFile(subFile, []byte(content), 0o600); err != nil {
		t.Fatalf("write sub file: %v", err)
	}
	out, err = execCLI(t, "--data-dir", dataDir, "--json", "sub", "import", "--name", "local-test", "--file", subFile)
	if err != nil {
		t.Fatalf("sub import failed: %v\n%s", err, out)
	}
	var impResp model.ManualImportResponse
	if err := json.Unmarshal([]byte(out), &impResp); err != nil {
		t.Fatalf("decode import resp: %v\n%s", err, out)
	}
	if impResp.Imported != 2 {
		t.Fatalf("expected 2 imported nodes, got %d", impResp.Imported)
	}

	// 3. group auto (may already be populated by AutoGroupOnSync during sub import)
	out, err = execCLI(t, "--data-dir", dataDir, "--json", "group", "auto")
	if err != nil {
		t.Fatalf("group auto failed: %v\n%s", err, out)
	}
	var agRes model.AutoGroupResult
	if err := json.Unmarshal([]byte(out), &agRes); err != nil {
		t.Fatalf("decode auto group result: %v\n%s", err, out)
	}
	if agRes.Created+agRes.Skipped < 4 {
		t.Fatalf("expected at least 4 groups (JP, US, 自动选择, 全部节点), got %+v", agRes)
	}

	// 4. node list
	out, err = execCLI(t, "--data-dir", dataDir, "--json", "node", "list")
	if err != nil {
		t.Fatalf("node list failed: %v\n%s", err, out)
	}
	var nodes []model.Node
	if err := json.Unmarshal([]byte(out), &nodes); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(nodes))
	}

	// 5. node rename
	out, err = execCLI(t, "--data-dir", dataDir, "node", "rename", "--uid", nodes[0].UID, "--name", "Tokyo-Custom")
	if err != nil {
		t.Fatalf("node rename failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Tokyo-Custom") {
		t.Fatalf("expected renamed confirmation, got %q", out)
	}

	// 6. pool create-batch
	out, err = execCLI(t, "--data-dir", dataDir, "--json",
		"pool", "create-batch",
		"--name", "cli-batch",
		"--all",
		"--protocol", "mixed",
		"--start-port", "31200",
		"--auth", "shared",
		"--user", "u1",
		"--pass", "p1",
	)
	if err != nil {
		t.Fatalf("pool create-batch failed: %v\n%s", err, out)
	}
	var createdPool model.ProxyPool
	if err := json.Unmarshal([]byte(out), &createdPool); err != nil {
		t.Fatalf("decode pool: %v", err)
	}
	if createdPool.BindingCount != 2 {
		t.Fatalf("expected 2 bindings, got %d", createdPool.BindingCount)
	}

	// 7. export csv to file
	csvPath := filepath.Join(t.TempDir(), "out.csv")
	out, err = execCLI(t, "--data-dir", dataDir, "export", "--format", "csv", "--template", "standard", "--bom", "-o", csvPath)
	if err != nil {
		t.Fatalf("export csv failed: %v\n%s", err, out)
	}
	rawCSV, err := os.ReadFile(csvPath)
	if err != nil {
		t.Fatalf("read exported csv: %v", err)
	}
	if !bytes.HasPrefix(rawCSV, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("expected UTF-8 BOM in exported CSV")
	}
	if !strings.Contains(string(rawCSV), "u1") || !strings.Contains(string(rawCSV), "p1") {
		t.Fatalf("expected credentials in CSV:\n%s", string(rawCSV))
	}

	// 8. pool start-regions (step 5 renamed JP-Tokyo-01 -> Tokyo-Custom, leaving 美国节点 + 自动选择 matched)
	regCSVPath := filepath.Join(t.TempDir(), "regions.csv")
	out, err = execCLI(t, "--data-dir", dataDir, "--json",
		"pool", "start-regions",
		"--mode", "gateway",
		"--protocol", "mixed",
		"--start-port", "31300",
		"--include-global=true",
		"--export-csv", regCSVPath,
	)
	if err != nil {
		t.Fatalf("pool start-regions failed: %v\n%s", err, out)
	}
	var regRes model.RegionalLaunchResult
	if err := json.Unmarshal([]byte(out), &regRes); err != nil {
		t.Fatalf("decode start-regions json: %v\n%s", err, out)
	}
	if regRes.GroupsMatched != 2 || regRes.PoolsCreated != 2 || regRes.TotalBindings != 2 {
		t.Fatalf("unexpected start-regions result: %+v", regRes)
	}
	if regRes.ExportedPath != regCSVPath {
		t.Fatalf("expected ExportedPath=%q, got %q", regCSVPath, regRes.ExportedPath)
	}

	// 9. reload & logs
	if out, err := execCLI(t, "--data-dir", dataDir, "reload"); err != nil {
		t.Fatalf("reload failed: %v\n%s", err, out)
	}
	if out, err := execCLI(t, "--data-dir", dataDir, "logs", "--limit", "10"); err != nil {
		t.Fatalf("logs failed: %v\n%s", err, out)
	}
}
