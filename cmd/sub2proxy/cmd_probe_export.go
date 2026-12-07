package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"sub2proxy/internal/daemon"
	"sub2proxy/internal/model"
)

func newProbeCmd(a *cliContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "probe",
		Short: "Run delay tests, TCP pings, end-to-end binding verification, and exit IP probes",
	}

	cmd.AddCommand(
		newProbeDelayCmd(a),
		newProbeTCPingCmd(a),
		newProbeVerifyCmd(a),
		newProbeExitIPCmd(a),
	)
	return cmd
}

func newProbeDelayCmd(a *cliContext) *cobra.Command {
	var (
		groupRef string
		uidsRaw  string
		all      bool
	)

	cmd := &cobra.Command{
		Use:   "delay",
		Short: "Measure real proxy HTTP delay through sing-box Clash API",
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runNodeProbe(cmd, "delay", groupRef, uidsRaw, all)
		},
	}

	cmd.Flags().StringVar(&groupRef, "group", "", "Target node group name or ID")
	cmd.Flags().StringVar(&uidsRaw, "uids", "", "Comma-separated node UIDs")
	cmd.Flags().BoolVar(&all, "all", false, "Probe all enabled nodes")
	return cmd
}

func newProbeTCPingCmd(a *cliContext) *cobra.Command {
	var (
		groupRef string
		uidsRaw  string
		all      bool
	)

	cmd := &cobra.Command{
		Use:   "tcping",
		Short: "Measure TCP connect latency to node servers",
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runNodeProbe(cmd, "tcping", groupRef, uidsRaw, all)
		},
	}

	cmd.Flags().StringVar(&groupRef, "group", "", "Target node group name or ID")
	cmd.Flags().StringVar(&uidsRaw, "uids", "", "Comma-separated node UIDs")
	cmd.Flags().BoolVar(&all, "all", false, "Probe all enabled nodes")
	return cmd
}

func (a *cliContext) runNodeProbe(cmd *cobra.Command, mode, groupRef, uidsRaw string, all bool) error {
	client, _, _, err := a.connectClient()
	if err != nil {
		return err
	}

	req := model.ProbeRequest{
		Mode:     mode,
		NodeUIDs: splitCSV(uidsRaw),
		All:      all,
	}
	if strings.TrimSpace(groupRef) != "" {
		g, err := resolveGroupRef(client, groupRef)
		if err != nil {
			return err
		}
		req.GroupID = g.ID
	}
	if len(req.NodeUIDs) == 0 && req.GroupID == 0 && !req.All {
		req.All = true
	}

	summary, err := client.RunProbe(cmd.Context(), req)
	if err != nil {
		return err
	}
	return printProbeSummary(cmd.OutOrStdout(), summary, a.jsonOutput)
}

func newProbeVerifyCmd(a *cliContext) *cobra.Command {
	var (
		poolID    int64
		bindingID int64
		all       bool
	)

	cmd := &cobra.Command{
		Use:   "verify",
		Short: "End-to-end verify exposed local SOCKS5/HTTP proxy ports",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			req := model.ProbeRequest{
				Mode:      "verify",
				PoolID:    poolID,
				BindingID: bindingID,
				All:       all,
			}
			if req.PoolID == 0 && req.BindingID == 0 && !req.All {
				req.All = true
			}

			summary, err := client.RunProbe(cmd.Context(), req)
			if err != nil {
				return err
			}
			return printProbeSummary(cmd.OutOrStdout(), summary, a.jsonOutput)
		},
	}

	cmd.Flags().Int64Var(&poolID, "pool", 0, "Verify bindings belonging to pool ID")
	cmd.Flags().Int64Var(&bindingID, "binding", 0, "Verify a single binding ID")
	cmd.Flags().BoolVar(&all, "all", false, "Verify all active bindings")
	return cmd
}

func newProbeExitIPCmd(a *cliContext) *cobra.Command {
	var (
		poolID    int64
		bindingID int64
		groupRef  string
		uidsRaw   string
		all       bool
	)

	cmd := &cobra.Command{
		Use:   "exit-ip",
		Short: "Probe outbound exit IP, country, and ASN through active local proxy bindings",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			req := model.ProbeRequest{
				Mode:      "exit_ip",
				PoolID:    poolID,
				BindingID: bindingID,
				NodeUIDs:  splitCSV(uidsRaw),
				All:       all,
			}
			if strings.TrimSpace(groupRef) != "" {
				g, err := resolveGroupRef(client, groupRef)
				if err != nil {
					return err
				}
				req.GroupID = g.ID
			}
			if req.PoolID == 0 && req.BindingID == 0 && req.GroupID == 0 && len(req.NodeUIDs) == 0 && !req.All {
				req.All = true
			}

			summary, err := client.RunProbe(cmd.Context(), req)
			if err != nil {
				return err
			}
			return printProbeSummary(cmd.OutOrStdout(), summary, a.jsonOutput)
		},
	}

	cmd.Flags().Int64Var(&poolID, "pool", 0, "Probe exit IP for bindings in pool ID")
	cmd.Flags().Int64Var(&bindingID, "binding", 0, "Probe exit IP for a single binding ID")
	cmd.Flags().StringVar(&groupRef, "group", "", "Probe exit IP for bound nodes in group name or ID")
	cmd.Flags().StringVar(&uidsRaw, "uids", "", "Comma-separated node UIDs")
	cmd.Flags().BoolVar(&all, "all", false, "Probe exit IP for all active bindings")
	return cmd
}

func printProbeSummary(w io.Writer, summary *model.ProbeSummary, asJSON bool) error {
	if asJSON {
		return writeJSON(w, summary)
	}
	fmt.Fprintf(w, "Probe (%s): %d/%d succeeded (%d failed)\n",
		summary.Mode, summary.Succeeded, summary.Total, summary.Failed)
	if len(summary.Results) == 0 {
		return nil
	}

	tw := newTabWriter(w)
	if summary.Mode == "exit_ip" {
		fmt.Fprintln(tw, "TARGET\tNAME\tOK\tLATENCY\tEXIT IP\tCOUNTRY\tASN\tERROR")
		for _, r := range summary.Results {
			fmt.Fprintf(tw, "%s\t%s\t%t\t%s\t%s\t%s\t%s\t%s\n",
				truncateStr(r.Target, 18),
				truncateStr(r.Name, 26),
				r.Success,
				formatLatency(r.LatencyMS),
				emptyDash(r.ExitIP),
				emptyDash(r.ExitCountry),
				truncateStr(emptyDash(r.ExitASN), 24),
				truncateStr(emptyDash(r.Error), 36),
			)
		}
	} else {
		fmt.Fprintln(tw, "TARGET\tNAME\tOK\tLATENCY\tERROR")
		for _, r := range summary.Results {
			fmt.Fprintf(tw, "%s\t%s\t%t\t%s\t%s\n",
				truncateStr(r.Target, 18),
				truncateStr(r.Name, 28),
				r.Success,
				formatLatency(r.LatencyMS),
				truncateStr(emptyDash(r.Error), 48),
			)
		}
	}
	return tw.Flush()
}

// --- Export command ---

func newExportCmd(a *cliContext) *cobra.Command {
	var (
		format     string
		template   string
		shellAlias string
		scheme     string
		poolID     int64
		groupRef   string
		port       int
		aliveOnly  bool
		bom        bool
		host       string
		outputPath string
	)

	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export active local proxy bindings to CSV, JSON, TXT, or Shell env snippets",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			tmpl := strings.TrimSpace(template)
			if tmpl == "" && strings.TrimSpace(shellAlias) != "" {
				tmpl = strings.TrimSpace(shellAlias)
			}

			req := model.ExportRequest{
				Format:      strings.TrimSpace(format),
				Template:    tmpl,
				Scheme:      strings.TrimSpace(scheme),
				ScopePoolID: poolID,
				Port:        port,
				AliveOnly:   aliveOnly,
				UTF8BOM:     bom,
				ExportHost:  strings.TrimSpace(host),
			}

			if strings.TrimSpace(groupRef) != "" {
				if id, err := strconv.ParseInt(strings.TrimSpace(groupRef), 10, 64); err == nil && id > 0 {
					req.ScopeGroupID = id
				} else {
					req.GroupName = strings.TrimSpace(groupRef)
				}
			}

			if strings.TrimSpace(outputPath) != "" {
				abs, err := filepath.Abs(strings.TrimSpace(outputPath))
				if err != nil {
					return fmt.Errorf("resolve output path: %w", err)
				}
				req.FilePath = abs
			}

			resp, err := client.Export(req)
			if err != nil {
				return err
			}

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), resp)
			}
			if resp.FilePath != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "Exported %d row(s) [%s/%s] -> %s\n",
					resp.RowCount, resp.Format, resp.Template, resp.FilePath)
				return nil
			}
			_, err = io.WriteString(cmd.OutOrStdout(), resp.Content)
			return err
		},
	}

	cmd.Flags().StringVar(&format, "format", "csv", "Export format: csv, json, txt, or env")
	cmd.Flags().StringVar(&template, "template", "", "Template: standard, simple, url, hostport, pwsh, bash, cmd, dotenv")
	cmd.Flags().StringVar(&shellAlias, "shell", "", "Alias for --template when --format env (pwsh, bash, cmd, dotenv)")
	cmd.Flags().StringVar(&scheme, "scheme", "", "Preferred scheme for txt/simple/env exports: socks5 or http")
	cmd.Flags().Int64Var(&poolID, "pool", 0, "Limit export to a specific pool ID")
	cmd.Flags().StringVar(&groupRef, "group", "", "Limit export to a specific group name or ID")
	cmd.Flags().IntVar(&port, "port", 0, "Limit export to a single local port")
	cmd.Flags().BoolVar(&aliveOnly, "alive-only", false, "Export only verified/alive bindings")
	cmd.Flags().BoolVar(&bom, "bom", false, "Prepend UTF-8 BOM to CSV output (Excel-friendly)")
	cmd.Flags().StringVar(&host, "host", "", "Override exported host/IP (e.g. 192.168.1.10 or host.docker.internal)")
	cmd.Flags().StringVarP(&outputPath, "output", "o", "", "Write output atomically to file path (omit to print to stdout)")
	return cmd
}

// --- Quick one-shot pipeline command ---

func newQuickCmd(a *cliContext) *cobra.Command {
	var (
		name          string
		include       string
		exclude       string
		protocol      string
		startPort     int
		limit         int
		aliveOnly     bool
		probeExitIP   bool
		exportCSV     string
		byRegion      bool
		mode          string
		includeGlobal bool
	)

	cmd := &cobra.Command{
		Use:   "quick <sub-url>",
		Short: "Ensure daemon is running, sync subscription, expose a batch proxy pool, and optionally export CSV",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			subURL := strings.TrimSpace(args[0])
			if subURL == "" {
				return errors.New("subscription URL is required")
			}

			p, err := a.resolvePaths()
			if err != nil {
				return err
			}

			client, rt, startedNow, err := daemon.EnsureRunning(p)
			if err != nil {
				return err
			}

			// Reuse existing subscription with same name if present, otherwise create a new one.
			subName := strings.TrimSpace(name)
			if subName == "" {
				subName = "quick"
			}
			sourceType := "http"
			if !strings.HasPrefix(strings.ToLower(subURL), "http://") && !strings.HasPrefix(strings.ToLower(subURL), "https://") {
				sourceType = "file"
				if abs, err := filepath.Abs(subURL); err == nil {
					subURL = abs
				}
			}

			subReq := model.SubscriptionRequest{
				Name:         subName,
				URL:          subURL,
				SourceType:   sourceType,
				IncludeRegex: include,
				ExcludeRegex: exclude,
				SyncMode:     "off",
				Enabled:      boolPtr(true),
			}

			subs, err := client.ListSubscriptions()
			if err != nil {
				return err
			}
			var targetSub *model.Subscription
			for i := range subs {
				if strings.EqualFold(strings.TrimSpace(subs[i].Name), subName) {
					targetSub, err = client.UpdateSubscription(subs[i].ID, subReq)
					if err != nil {
						return fmt.Errorf("update subscription %q: %w", subName, err)
					}
					break
				}
			}
			if targetSub == nil {
				targetSub, err = client.CreateSubscription(subReq)
				if err != nil {
					return fmt.Errorf("create subscription %q: %w", subName, err)
				}
			}

			if err := client.SyncSubscription(targetSub.ID); err != nil {
				return fmt.Errorf("sync subscription #%d: %w", targetSub.ID, err)
			}

			// Reload core so newly synced nodes are active before probing.
			if err := client.Reload(); err != nil {
				return fmt.Errorf("reload core after sync: %w", err)
			}

			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}

			var delaySummary *model.ProbeSummary
			if aliveOnly {
				nodes, err := client.ListNodes(model.NodeFilter{SubscriptionID: targetSub.ID, EnabledOnly: true})
				if err != nil {
					return err
				}
				uids := make([]string, 0, len(nodes))
				for _, n := range nodes {
					uids = append(uids, n.UID)
				}
				if len(uids) > 0 {
					delaySummary, err = client.RunProbe(ctx, model.ProbeRequest{
						Mode:     "delay",
						NodeUIDs: uids,
					})
					if err != nil {
						return fmt.Errorf("probe delay: %w", err)
					}
				}
			}

			if byRegion {
				absCSV := ""
				if strings.TrimSpace(exportCSV) != "" {
					absCSV, err = filepath.Abs(strings.TrimSpace(exportCSV))
					if err != nil {
						return fmt.Errorf("resolve export csv path: %w", err)
					}
				}

				regionalRes, err := client.StartRegionalProxies(ctx, model.RegionalLaunchRequest{
					SubscriptionID: targetSub.ID,
					SyncFirst:      false,
					Mode:           strings.TrimSpace(mode),
					Protocol:       strings.TrimSpace(protocol),
					Listen:         "127.0.0.1",
					StartPort:      startPort,
					IncludeGlobal:  includeGlobal,
					AliveOnly:      aliveOnly,
					MaxPerRegion:   limit,
					AuthMode:       "none",
					SyncMode:       "dynamic",
					ExportCSVPath:  absCSV,
					ProbeExitIP:    probeExitIP,
				})
				if err != nil {
					return fmt.Errorf("start regional proxies: %w", err)
				}

				if a.jsonOutput {
					return writeJSON(cmd.OutOrStdout(), map[string]any{
						"daemon_started": startedNow,
						"daemon_pid":     rt.PID,
						"subscription":   targetSub,
						"regional":       regionalRes,
						"bindings":       regionalRes.Bindings,
						"delay_probe":    delaySummary,
						"exit_ip_probe":  regionalRes.ExitIPProbe,
						"export":         regionalRes.Export,
					})
				}

				out := cmd.OutOrStdout()
				fmt.Fprintf(out, "Quick regional setup complete (daemon pid=%d, started_now=%t)\n", rt.PID, startedNow)
				fmt.Fprintf(out, "  Subscription: #%d %s\n", targetSub.ID, targetSub.Name)
				fmt.Fprintf(out, "  Regional:     mode=%s, groups=%d (+%d created), pools=+%d/~%d, bindings=%d\n",
					strings.TrimSpace(mode), regionalRes.GroupsMatched, regionalRes.GroupsCreated,
					regionalRes.PoolsCreated, regionalRes.PoolsUpdated, regionalRes.TotalBindings)
				if delaySummary != nil {
					fmt.Fprintf(out, "  Delay Probe:  %d/%d alive\n", delaySummary.Succeeded, delaySummary.Total)
				}
				if exitIPSummary := regionalRes.ExitIPProbe; exitIPSummary != nil {
					fmt.Fprintf(out, "  Exit IP:      %d/%d probed\n", exitIPSummary.Succeeded, exitIPSummary.Total)
				}
				if regionalRes.ExportedPath != "" {
					fmt.Fprintf(out, "  Export CSV:   %s\n", regionalRes.ExportedPath)
				}
				for _, w := range regionalRes.Warnings {
					fmt.Fprintf(out, "  Warning:      %s\n", w)
				}
				if len(regionalRes.Bindings) > 0 {
					fmt.Fprintln(out, "\nExposed regional proxies:")
					tw := newTabWriter(out)
					fmt.Fprintln(tw, "PORT\tPROTO\tLISTEN\tPOOL\tTARGET\tEXIT IP\tCOUNTRY")
					for _, b := range regionalRes.Bindings {
						target := b.TargetName
						if target == "" {
							target = b.TargetRef
						}
						fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
							b.Port, b.Protocol, b.Listen,
							truncateStr(b.PoolName, 22),
							truncateStr(target, 28),
							emptyDash(b.ExitIP), emptyDash(b.ExitCountry))
					}
					_ = tw.Flush()
				}
				return nil
			}

			poolName := subName + "-pool"
			poolReq := model.ProxyPoolRequest{
				Name:       poolName,
				Kind:       "batch",
				SourceType: "subscription",
				SourceID:   targetSub.ID,
				Protocol:   strings.TrimSpace(protocol),
				Listen:     "127.0.0.1",
				StartPort:  startPort,
				MaxCount:   limit,
				AliveOnly:  aliveOnly,
				AuthMode:   "none",
				SyncMode:   "dynamic",
				Enabled:    boolPtr(true),
			}

			pools, err := client.ListPools()
			if err != nil {
				return err
			}
			var targetPool *model.ProxyPool
			for i := range pools {
				if strings.EqualFold(strings.TrimSpace(pools[i].Name), poolName) {
					targetPool, err = client.UpdatePool(pools[i].ID, poolReq)
					if err != nil {
						return fmt.Errorf("update pool %q: %w", poolName, err)
					}
					break
				}
			}
			if targetPool == nil {
				targetPool, err = client.CreatePool(poolReq)
				if err != nil {
					return fmt.Errorf("create batch pool %q: %w", poolName, err)
				}
			}

			// Reload core immediately so all allocated local ports are live.
			if err := client.Reload(); err != nil {
				return fmt.Errorf("reload core after pool creation: %w", err)
			}

			var exitIPSummary *model.ProbeSummary
			if probeExitIP {
				exitIPSummary, err = client.RunProbe(ctx, model.ProbeRequest{
					Mode:   "exit_ip",
					PoolID: targetPool.ID,
				})
				if err != nil {
					return fmt.Errorf("probe exit-ip: %w", err)
				}
			}

			bindings, err := client.ListBindings(targetPool.ID)
			if err != nil {
				return err
			}

			var exportResp *model.ExportResponse
			if strings.TrimSpace(exportCSV) != "" {
				absCSV, err := filepath.Abs(strings.TrimSpace(exportCSV))
				if err != nil {
					return fmt.Errorf("resolve export csv path: %w", err)
				}
				exportResp, err = client.Export(model.ExportRequest{
					Format:      "csv",
					Template:    "standard",
					ScopePoolID: targetPool.ID,
					AliveOnly:   aliveOnly,
					UTF8BOM:     true,
					FilePath:    absCSV,
				})
				if err != nil {
					return fmt.Errorf("export csv: %w", err)
				}
			}

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"daemon_started": startedNow,
					"daemon_pid":     rt.PID,
					"subscription":   targetSub,
					"pool":           targetPool,
					"bindings":       bindings,
					"delay_probe":    delaySummary,
					"exit_ip_probe":  exitIPSummary,
					"export":         exportResp,
				})
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Quick setup complete (daemon pid=%d, started_now=%t)\n", rt.PID, startedNow)
			fmt.Fprintf(out, "  Subscription: #%d %s\n", targetSub.ID, targetSub.Name)
			fmt.Fprintf(out, "  Pool:         #%d %s (%d active binding(s), protocol=%s, start=%d)\n",
				targetPool.ID, targetPool.Name, len(bindings), targetPool.Protocol, targetPool.StartPort)
			if delaySummary != nil {
				fmt.Fprintf(out, "  Delay Probe:  %d/%d alive\n", delaySummary.Succeeded, delaySummary.Total)
			}
			if exitIPSummary != nil {
				fmt.Fprintf(out, "  Exit IP:      %d/%d probed\n", exitIPSummary.Succeeded, exitIPSummary.Total)
			}
			if exportResp != nil {
				fmt.Fprintf(out, "  Export CSV:   %s (%d row(s))\n", exportResp.FilePath, exportResp.RowCount)
			}
			if len(bindings) > 0 {
				fmt.Fprintln(out, "\nExposed local proxies (first 10):")
				tw := newTabWriter(out)
				fmt.Fprintln(tw, "PORT\tPROTO\tLISTEN\tNODE\tEXIT IP\tCOUNTRY")
				maxShow := len(bindings)
				if maxShow > 10 {
					maxShow = 10
				}
				for _, b := range bindings[:maxShow] {
					fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n",
						b.Port, b.Protocol, b.Listen, truncateStr(b.TargetName, 28),
						emptyDash(b.ExitIP), emptyDash(b.ExitCountry))
				}
				_ = tw.Flush()
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&name, "name", "quick", "Subscription and pool base name")
	cmd.Flags().StringVar(&include, "include", "", "Include node name regex filter")
	cmd.Flags().StringVar(&exclude, "exclude", "", "Exclude node name regex filter")
	cmd.Flags().StringVar(&protocol, "protocol", "mixed", "Listener protocol: mixed, socks, http, or dual")
	cmd.Flags().IntVar(&startPort, "start-port", 20000, "Starting local port number")
	cmd.Flags().IntVar(&limit, "limit", 30, "Maximum number of nodes to expose")
	cmd.Flags().BoolVar(&aliveOnly, "alive-only", false, "Probe node delay first and expose only alive nodes")
	cmd.Flags().BoolVar(&probeExitIP, "probe-exit-ip", false, "Probe exit IP/country for all exposed pool ports")
	cmd.Flags().StringVar(&exportCSV, "export-csv", "", "Export resulting pool bindings to CSV file path")
	cmd.Flags().BoolVar(&byRegion, "by-region", false, "Auto-group nodes by region and launch regional proxies instead of a single flat batch pool")
	cmd.Flags().StringVar(&mode, "mode", "gateway", "Regional launch mode when --by-region is set: gateway or batch")
	cmd.Flags().BoolVar(&includeGlobal, "include-global", true, "Include global 自动选择 group when --by-region is set")
	return cmd
}

func emptyDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}
