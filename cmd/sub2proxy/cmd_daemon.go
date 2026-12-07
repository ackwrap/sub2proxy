package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"sub2proxy/internal/control"
	"sub2proxy/internal/daemon"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
)

func newDaemonCmd(a *cliContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Manage the persistent sub2proxy background daemon",
	}

	cmd.AddCommand(
		newDaemonStartCmd(a),
		newDaemonStopCmd(a),
		newDaemonRestartCmd(a),
		newDaemonStatusCmd(a),
	)
	return cmd
}

func newDaemonStartCmd(a *cliContext) *cobra.Command {
	var (
		background  bool
		controlAddr string
	)

	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the sub2proxy daemon (foreground by default, or --background)",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.resolvePaths()
			if err != nil {
				return err
			}

			if background {
				if _, info, err := control.DiscoverClient(p); err == nil {
					if a.jsonOutput {
						return writeJSON(cmd.OutOrStdout(), info)
					}
					fmt.Fprintf(cmd.OutOrStdout(), "Daemon already running (pid=%d, control=%s, data-dir=%s)\n",
						info.PID, info.ControlAddr, info.DataDir)
					return nil
				}
				info, err := daemon.StartBackground(p)
				if err != nil {
					return err
				}
				if a.jsonOutput {
					return writeJSON(cmd.OutOrStdout(), info)
				}
				fmt.Fprintf(cmd.OutOrStdout(), "Daemon started in background (pid=%d, control=%s, data-dir=%s)\n",
					info.PID, info.ControlAddr, info.DataDir)
				return nil
			}

			return daemon.RunForeground(cmd.Context(), daemon.Options{
				DataDir:     p.DataDir,
				ControlAddr: controlAddr,
				Version:     version,
			})
		},
	}

	cmd.Flags().BoolVarP(&background, "background", "d", false, "Start the daemon detached in the background")
	cmd.Flags().StringVar(&controlAddr, "control-addr", "127.0.0.1:0", "Control plane listen address (foreground mode)")
	return cmd
}

func newDaemonStopCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the running sub2proxy daemon gracefully",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, info, p, err := a.connectClient()
			if err != nil {
				return err
			}
			if err := client.StopDaemon(); err != nil {
				return err
			}
			waitForDaemonStop(p, 5*time.Second)

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"stopped":  true,
					"pid":      info.PID,
					"data_dir": p.DataDir,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Daemon stopped (pid=%d, data-dir=%s)\n", info.PID, p.DataDir)
			return nil
		},
	}
}

func newDaemonRestartCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "restart",
		Short: "Restart the background sub2proxy daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := a.resolvePaths()
			if err != nil {
				return err
			}
			if client, _, err := control.DiscoverClient(p); err == nil {
				if err := client.StopDaemon(); err != nil {
					return fmt.Errorf("stop existing daemon: %w", err)
				}
				waitForDaemonStop(p, 5*time.Second)
			}

			info, err := daemon.StartBackground(p)
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), info)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Daemon restarted (pid=%d, control=%s, data-dir=%s)\n",
				info.PID, info.ControlAddr, info.DataDir)
			return nil
		},
	}
}

func newDaemonStatusCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show live status of the running sub2proxy daemon",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, info, _, err := a.connectClient()
			if err != nil {
				return err
			}
			status, err := client.Status()
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), status)
			}

			tw := newTabWriter(cmd.OutOrStdout())
			fmt.Fprintf(tw, "Status:\tRUNNING\n")
			fmt.Fprintf(tw, "PID:\t%d\n", status.PID)
			fmt.Fprintf(tw, "Version:\t%s\n", status.Version)
			fmt.Fprintf(tw, "Control Addr:\t%s\n", info.ControlAddr)
			fmt.Fprintf(tw, "Data Dir:\t%s\n", status.DataDir)
			fmt.Fprintf(tw, "Uptime:\t%s\n", formatDurationSec(status.UptimeSec))
			coreState := "STOPPED"
			if status.CoreRunning {
				coreState = "RUNNING"
			}
			fmt.Fprintf(tw, "Core:\t%s (%s %s)\n", coreState, status.CoreMode, status.CoreVersion)
			if status.CoreError != "" {
				fmt.Fprintf(tw, "Core Error:\t%s\n", status.CoreError)
			}
			fmt.Fprintf(tw, "Subscriptions:\t%d\n", status.SubscriptionCount)
			fmt.Fprintf(tw, "Nodes:\t%d alive / %d total\n", status.AliveNodeCount, status.NodeCount)
			fmt.Fprintf(tw, "Groups:\t%d\n", status.GroupCount)
			fmt.Fprintf(tw, "Pools:\t%d\n", status.PoolCount)
			fmt.Fprintf(tw, "Bindings:\t%d alive / %d total\n", status.AliveBindingCount, status.BindingCount)
			fmt.Fprintf(tw, "Traffic:\t↑%s/s  ↓%s/s  (conns=%d)\n",
				formatBytes(status.UploadRate), formatBytes(status.DownloadRate), status.ActiveConnections)
			if status.FeedAPIEnabled {
				fmt.Fprintf(tw, "Feed API:\tON (%s)\n", status.FeedAPIListen)
			} else {
				fmt.Fprintf(tw, "Feed API:\tOFF\n")
			}
			if status.LastExportPath != "" {
				fmt.Fprintf(tw, "Last Export:\t%s (%s)\n", status.LastExportPath, formatTimestamp(status.LastExportAt))
			}
			return tw.Flush()
		},
	}
}

func newReloadCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "reload",
		Short: "Reconcile dynamic pools, regenerate sing-box config, and reload core",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			if err := client.Reload(); err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"reloaded": true})
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Core and dynamic pools reloaded.")
			return nil
		},
	}
}

func newLogsCmd(a *cliContext) *cobra.Command {
	var (
		follow  bool
		level   string
		keyword string
		limit   int
	)

	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Show or stream redacted daemon and sing-box runtime logs",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			entries, err := client.ListLogs(level, keyword, limit)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if !follow {
				if a.jsonOutput {
					return writeJSON(out, entries)
				}
				for _, e := range entries {
					printLogEntry(out, e)
				}
				return nil
			}

			// Follow mode: emit initial entries as NDJSON (when --json) or formatted lines,
			// then stream live log.entry WebSocket events until Ctrl+C.
			for _, e := range entries {
				if a.jsonOutput {
					raw, _ := json.Marshal(e)
					fmt.Fprintln(out, string(raw))
				} else {
					printLogEntry(out, e)
				}
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			events, errs := client.SubscribeEvents(ctx)
			levelFilter := strings.ToLower(strings.TrimSpace(level))
			kwFilter := strings.ToLower(strings.TrimSpace(keyword))

			for {
				select {
				case <-ctx.Done():
					return nil
				case err, ok := <-errs:
					if ok && err != nil && ctx.Err() == nil {
						return fmt.Errorf("log stream error: %w", err)
					}
					return nil
				case evt, ok := <-events:
					if !ok {
						return nil
					}
					if evt.Type != "log.entry" {
						continue
					}
					entry, ok := decodeLogEvent(evt.Data)
					if !ok {
						continue
					}
					if !matchesLogFilter(entry, levelFilter, kwFilter) {
						continue
					}
					if a.jsonOutput {
						raw, _ := json.Marshal(entry)
						fmt.Fprintln(out, string(raw))
					} else {
						printLogEntry(out, entry)
					}
				}
			}
		},
	}

	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Stream live log entries until interrupted (Ctrl+C)")
	cmd.Flags().StringVar(&level, "level", "", "Filter logs by minimum/exact level (debug, info, warn, error)")
	cmd.Flags().StringVar(&keyword, "keyword", "", "Filter logs containing keyword")
	cmd.Flags().IntVar(&limit, "limit", 100, "Maximum number of historical log entries to display")
	return cmd
}

func waitForDaemonStop(p *paths.Paths, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, _, err := control.DiscoverClient(p); err != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func printLogEntry(out interface{ Write([]byte) (int, error) }, e model.LogEntry) {
	ts := formatTimestamp(e.Time)
	lvl := strings.ToUpper(strings.TrimSpace(e.Level))
	if lvl == "" {
		lvl = "INFO"
	}
	src := e.Source
	if e.Module != "" {
		src = src + "/" + e.Module
	}
	fmt.Fprintf(out, "%s [%-5s] [%s] %s\n", ts, lvl, src, e.Message)
}

func decodeLogEvent(data any) (model.LogEntry, bool) {
	raw, err := json.Marshal(data)
	if err != nil {
		return model.LogEntry{}, false
	}
	var entry model.LogEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return model.LogEntry{}, false
	}
	return entry, true
}

func matchesLogFilter(entry model.LogEntry, levelFilter, kwFilter string) bool {
	if levelFilter != "" {
		if !strings.EqualFold(strings.TrimSpace(entry.Level), levelFilter) {
			return false
		}
	}
	if kwFilter != "" {
		haystack := strings.ToLower(entry.Source + " " + entry.Module + " " + entry.Message)
		if !strings.Contains(haystack, kwFilter) {
			return false
		}
	}
	return true
}
