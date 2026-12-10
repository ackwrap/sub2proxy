package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"sub2proxy/internal/control"
	"sub2proxy/internal/daemon"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
	"sub2proxy/internal/tui"
)

// Build metadata injected via -ldflags "-X main.version=... -X main.commit=... -X main.buildDate=...".
var (
	version   = daemon.Version
	commit    = "dev"
	buildDate = "unknown"
)

type cliContext struct {
	dataDir    string
	jsonOutput bool
	standalone bool
}

func main() {
	defer func() {
		if r := recover(); r != nil {
			fallback := ""
			if p, err := paths.Resolve(""); err == nil {
				fallback = p.ErrorLogPath()
			}
			msg := fmt.Sprintf("panic: %v\n%s", r, string(debug.Stack()))
			logPath := daemon.AppendErrorLog(paths.ExeErrorLogPath(), fallback, "cli", "panic", msg)
			fmt.Fprintf(os.Stderr, "Fatal panic: %v\n", r)
			if logPath != "" {
				fmt.Fprintf(os.Stderr, "Error log: %s\n", logPath)
			}
			os.Exit(2)
		}
	}()

	cmd := newRootCmd()
	if err := cmd.Execute(); err != nil {
		fallback := ""
		if p, pErr := paths.Resolve(""); pErr == nil {
			fallback = p.ErrorLogPath()
		}
		logPath := daemon.AppendErrorLog(paths.ExeErrorLogPath(), fallback, "cli", "cmd", err.Error())
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		if logPath != "" {
			fmt.Fprintf(os.Stderr, "Error log: %s\n", logPath)
		}
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	app := &cliContext{}

	root := &cobra.Command{
		Use:   "sub2proxy",
		Short: "Subscription-to-Local-Proxy Hub (sing-box + SQLite + TUI + CLI)",
		Long: "sub2proxy turns proxy subscriptions into persistent, health-checked local SOCKS5/HTTP/Mixed proxy pools.\n" +
			"Running `sub2proxy` with no subcommand attaches to (or starts) the background daemon and launches the interactive TUI.",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return app.runTUI(cmd)
		},
	}

	root.PersistentFlags().StringVar(&app.dataDir, "data-dir", "", "Data directory path (default: $SUB2PROXY_DATA_DIR or ~/.sub2proxy)")
	root.PersistentFlags().BoolVar(&app.jsonOutput, "json", false, "Output raw JSON for scripting")
	root.Flags().BoolVar(&app.standalone, "standalone", false, "Run an in-process daemon in foreground for this TUI session and stop it on exit")

	root.AddCommand(
		newDaemonCmd(app),
		newSubCmd(app),
		newGroupCmd(app),
		newNodeCmd(app),
		newPoolCmd(app),
		newProbeCmd(app),
		newExportCmd(app),
		newReloadCmd(app),
		newLogsCmd(app),
		newQuickCmd(app),
		newUpdateCmd(app),
		newVersionCmd(app),
	)

	return root
}

func (a *cliContext) resolvePaths() (*paths.Paths, error) {
	return paths.Resolve(a.dataDir)
}

func (a *cliContext) connectClient() (*control.Client, *model.RuntimeInfo, *paths.Paths, error) {
	p, err := a.resolvePaths()
	if err != nil {
		return nil, nil, nil, err
	}
	client, info, err := control.DiscoverClient(p)
	if err != nil {
		return nil, nil, p, fmt.Errorf("daemon is not running for %s (start it with `sub2proxy daemon start --background`): %w", p.DataDir, err)
	}
	return client, info, p, nil
}

func (a *cliContext) runTUI(cmd *cobra.Command) error {
	p, err := a.resolvePaths()
	if err != nil {
		return err
	}

	if a.standalone {
		d, err := daemon.New(daemon.Options{
			DataDir:       p.DataDir,
			ControlAddr:   "127.0.0.1:0",
			Version:       version,
			EnableUpdates: true,
		})
		if err != nil {
			return err
		}
		if err := d.Start(context.Background()); err != nil {
			return err
		}
		defer func() {
			_ = d.Stop()
		}()

		rt := d.RuntimeInfo()
		client := control.NewClient(rt.ControlAddr, rt.Token)
		return tui.Run(tui.Options{
			Client:  client,
			Runtime: &rt,
			DataDir: p.DataDir,
		})
	}

	client, rt, _, err := daemon.EnsureRunning(p)
	if err != nil {
		return err
	}
	return tui.Run(tui.Options{
		Client:  client,
		Runtime: rt,
		DataDir: p.DataDir,
	})
}

func newVersionCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show sub2proxy version information",
		RunE: func(cmd *cobra.Command, args []string) error {
			info := map[string]string{
				"version":    version,
				"commit":     commit,
				"build_date": buildDate,
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), info)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "sub2proxy %s (commit=%s, built=%s)\n", version, commit, buildDate)
			return nil
		},
	}
}

// --- Shared formatting & lookup helpers ---

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func newTabWriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
}

func formatTimestamp(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04:05")
}

func formatBytes(b int64) string {
	if b <= 0 {
		return "0B"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	if exp >= len(suffixes) {
		exp = len(suffixes) - 1
	}
	return fmt.Sprintf("%.1f%s", float64(b)/float64(div), suffixes[exp])
}

func formatDurationSec(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	d := time.Duration(sec) * time.Second
	return d.String()
}

func formatLatency(ms int) string {
	if ms <= 0 {
		return "-"
	}
	return fmt.Sprintf("%dms", ms)
}

func truncateStr(s string, maxLen int) string {
	r := []rune(strings.TrimSpace(s))
	if maxLen <= 0 || len(r) <= maxLen {
		return string(r)
	}
	if maxLen <= 3 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-3]) + "..."
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// resolveGroupRef resolves a group name or numeric ID against the daemon's group list.
func resolveGroupRef(client *control.Client, ref string) (*model.NodeGroup, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, errors.New("group reference is empty")
	}
	groups, err := client.ListGroups()
	if err != nil {
		return nil, fmt.Errorf("list groups: %w", err)
	}
	if id, err := strconv.ParseInt(ref, 10, 64); err == nil && id > 0 {
		for i := range groups {
			if groups[i].ID == id {
				return &groups[i], nil
			}
		}
	}
	for i := range groups {
		if strings.EqualFold(strings.TrimSpace(groups[i].Name), ref) {
			return &groups[i], nil
		}
	}
	return nil, fmt.Errorf("group %q not found", ref)
}

func boolPtr(v bool) *bool {
	return &v
}

func strPtr(v string) *string {
	return &v
}
