package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"sub2proxy/internal/model"
)

func newPoolCmd(a *cliContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "pool",
		Aliases: []string{"pools"},
		Short:   "Manage local proxy pools and sticky port bindings",
	}

	cmd.AddCommand(
		newPoolListCmd(a),
		newPoolBindingsCmd(a),
		newPoolCreateBatchCmd(a),
		newPoolCreateGatewayCmd(a),
		newPoolCreatePinCmd(a),
		newPoolStartRegionsCmd(a),
		newPoolRebuildCmd(a),
		newPoolDeleteCmd(a),
	)
	return cmd
}

func newPoolListCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all configured proxy pools",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			pools, err := client.ListPools()
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), pools)
			}

			tw := newTabWriter(cmd.OutOrStdout())
			fmt.Fprintln(tw, "ID\tNAME\tKIND\tSOURCE\tPROTO\tLISTEN\tPORT\tAUTH\tSYNC\tBINDINGS\tENABLED")
			for _, p := range pools {
				portInfo := fmt.Sprintf("%d+", p.StartPort)
				if p.Kind != "batch" && p.FixedPort > 0 {
					portInfo = fmt.Sprintf("%d", p.FixedPort)
				}
				src := p.SourceType
				if p.SourceID > 0 {
					src = fmt.Sprintf("%s:%d", p.SourceType, p.SourceID)
				} else if p.NodeUID != "" {
					src = "node:" + truncateStr(p.NodeUID, 12)
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%d/%d\t%t\n",
					p.ID,
					truncateStr(p.Name, 22),
					p.Kind,
					src,
					p.Protocol,
					p.Listen,
					portInfo,
					p.AuthMode,
					p.SyncMode,
					p.AliveBindings,
					p.BindingCount,
					p.Enabled,
				)
			}
			return tw.Flush()
		},
	}
}

func newPoolBindingsCmd(a *cliContext) *cobra.Command {
	var poolID int64

	cmd := &cobra.Command{
		Use:   "bindings",
		Short: "List allocated local port bindings (optionally filtered by --pool)",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			bindings, err := client.ListBindings(poolID)
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), bindings)
			}

			tw := newTabWriter(cmd.OutOrStdout())
			fmt.Fprintln(tw, "ID\tPOOL\tLISTEN\tPORT\tPROTO\tTARGET\tAUTH\tVERIFY\tLATENCY\tEXIT IP\tCOUNTRY")
			for _, b := range bindings {
				target := b.TargetName
				if target == "" {
					target = b.TargetRef
				}
				auth := "none"
				if b.Username != "" || b.Password != "" {
					auth = b.Username + ":***"
				}
				lat := b.VerifyLatencyMS
				if lat <= 0 {
					lat = b.NodeLatencyMS
				}
				exitIP := b.ExitIP
				if exitIP == "" {
					exitIP = "-"
				}
				country := b.ExitCountry
				if country == "" {
					country = "-"
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					b.ID,
					truncateStr(b.PoolName, 18),
					b.Listen,
					b.Port,
					b.Protocol,
					truncateStr(target, 26),
					auth,
					b.VerifyStatus,
					formatLatency(lat),
					exitIP,
					country,
				)
			}
			return tw.Flush()
		},
	}

	cmd.Flags().Int64Var(&poolID, "pool", 0, "Filter bindings by pool ID (0 = all pools)")
	return cmd
}

func newPoolCreateBatchCmd(a *cliContext) *cobra.Command {
	var (
		name        string
		groupRef    string
		subID       int64
		allNodes    bool
		protocol    string
		listen      string
		startPort   int
		limit       int
		aliveOnly   bool
		maxLatency  int
		dedupExitIP bool
		authMode    string
		authUser    string
		authPass    string
		syncMode    string
	)

	cmd := &cobra.Command{
		Use:   "create-batch",
		Short: "Create a batch proxy pool expanding nodes across sequential local ports",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return errors.New("--name is required")
			}

			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			sourceType := ""
			var sourceID int64

			selectedSources := 0
			if strings.TrimSpace(groupRef) != "" {
				selectedSources++
			}
			if subID > 0 {
				selectedSources++
			}
			if allNodes {
				selectedSources++
			}
			if selectedSources > 1 {
				return errors.New("specify only one of --group, --sub, or --all")
			}

			switch {
			case strings.TrimSpace(groupRef) != "":
				g, err := resolveGroupRef(client, groupRef)
				if err != nil {
					return err
				}
				sourceType = "group"
				sourceID = g.ID
			case subID > 0:
				sourceType = "subscription"
				sourceID = subID
			default:
				sourceType = "all"
			}

			created, err := client.CreatePool(model.ProxyPoolRequest{
				Name:         strings.TrimSpace(name),
				Kind:         "batch",
				SourceType:   sourceType,
				SourceID:     sourceID,
				Protocol:     strings.TrimSpace(protocol),
				Listen:       strings.TrimSpace(listen),
				StartPort:    startPort,
				MaxCount:     limit,
				AliveOnly:    aliveOnly,
				MaxLatencyMS: maxLatency,
				DedupExitIP:  dedupExitIP,
				AuthMode:     strings.TrimSpace(authMode),
				AuthUsername: authUser,
				AuthPassword: authPass,
				SyncMode:     strings.TrimSpace(syncMode),
				Enabled:      boolPtr(true),
			})
			if err != nil {
				return err
			}

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), created)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created batch pool #%d (%s): %d port binding(s) starting at %s:%d [%s, auth=%s, sync=%s]\n",
				created.ID, created.Name, created.BindingCount, created.Listen, created.StartPort, created.Protocol, created.AuthMode, created.SyncMode)
			return nil
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Pool name (required)")
	cmd.Flags().StringVar(&groupRef, "group", "", "Source node group name or ID")
	cmd.Flags().Int64Var(&subID, "sub", 0, "Source subscription ID")
	cmd.Flags().BoolVar(&allNodes, "all", false, "Use all enabled nodes as source")
	cmd.Flags().StringVar(&protocol, "protocol", "mixed", "Listener protocol: mixed, socks, http, or dual")
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1", "Listen address")
	cmd.Flags().IntVar(&startPort, "start-port", 20000, "Starting local port number")
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum number of nodes to expose (0 = unlimited)")
	cmd.Flags().BoolVar(&aliveOnly, "alive-only", false, "Include only alive nodes")
	cmd.Flags().IntVar(&maxLatency, "max-latency", 0, "Maximum node latency in ms (0 = unlimited)")
	cmd.Flags().BoolVar(&dedupExitIP, "dedup-exit-ip", false, "Deduplicate nodes sharing the same probed exit IP")
	cmd.Flags().StringVar(&authMode, "auth", "none", "Authentication mode: none, shared, or random")
	cmd.Flags().StringVar(&authUser, "user", "", "Shared auth username (when --auth shared)")
	cmd.Flags().StringVar(&authPass, "pass", "", "Shared auth password (when --auth shared)")
	cmd.Flags().StringVar(&syncMode, "sync", "dynamic", "Sync mode: dynamic (sticky port reconcile) or snapshot")
	return cmd
}

func newPoolCreateGatewayCmd(a *cliContext) *cobra.Command {
	var (
		name     string
		groupRef string
		protocol string
		listen   string
		port     int
		authMode string
		authUser string
		authPass string
	)

	cmd := &cobra.Command{
		Use:   "create-gateway",
		Short: "Create a single fixed local gateway port backed by a node group",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return errors.New("--name is required")
			}
			if strings.TrimSpace(groupRef) == "" {
				return errors.New("--group is required")
			}
			if port <= 0 || port > 65535 {
				return errors.New("--port must be between 1 and 65535")
			}

			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			g, err := resolveGroupRef(client, groupRef)
			if err != nil {
				return err
			}

			created, err := client.CreatePool(model.ProxyPoolRequest{
				Name:         strings.TrimSpace(name),
				Kind:         "group_gateway",
				SourceType:   "group",
				SourceID:     g.ID,
				Protocol:     strings.TrimSpace(protocol),
				Listen:       strings.TrimSpace(listen),
				FixedPort:    port,
				AuthMode:     strings.TrimSpace(authMode),
				AuthUsername: authUser,
				AuthPassword: authPass,
				SyncMode:     "dynamic",
				Enabled:      boolPtr(true),
			})
			if err != nil {
				return err
			}

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), created)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created group gateway #%d (%s): %s:%d [%s] -> group %q (#%d)\n",
				created.ID, created.Name, created.Listen, created.FixedPort, created.Protocol, g.Name, g.ID)
			return nil
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Gateway pool name (required)")
	cmd.Flags().StringVar(&groupRef, "group", "", "Target node group name or ID (required)")
	cmd.Flags().StringVar(&protocol, "protocol", "mixed", "Listener protocol: mixed, socks, http, or dual")
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1", "Listen address")
	cmd.Flags().IntVar(&port, "port", 0, "Fixed local port number (required)")
	cmd.Flags().StringVar(&authMode, "auth", "none", "Authentication mode: none, shared, or random")
	cmd.Flags().StringVar(&authUser, "user", "", "Shared auth username (when --auth shared)")
	cmd.Flags().StringVar(&authPass, "pass", "", "Shared auth password (when --auth shared)")
	return cmd
}

func newPoolCreatePinCmd(a *cliContext) *cobra.Command {
	var (
		name     string
		nodeUID  string
		protocol string
		listen   string
		port     int
		authMode string
		authUser string
		authPass string
	)

	cmd := &cobra.Command{
		Use:   "create-pin",
		Short: "Pin a specific node UID to a fixed local proxy port",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return errors.New("--name is required")
			}
			if strings.TrimSpace(nodeUID) == "" {
				return errors.New("--node-uid is required")
			}
			if port <= 0 || port > 65535 {
				return errors.New("--port must be between 1 and 65535")
			}

			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			created, err := client.CreatePool(model.ProxyPoolRequest{
				Name:         strings.TrimSpace(name),
				Kind:         "pinned",
				SourceType:   "manual",
				NodeUID:      strings.TrimSpace(nodeUID),
				Protocol:     strings.TrimSpace(protocol),
				Listen:       strings.TrimSpace(listen),
				FixedPort:    port,
				AuthMode:     strings.TrimSpace(authMode),
				AuthUsername: authUser,
				AuthPassword: authPass,
				SyncMode:     "snapshot",
				Enabled:      boolPtr(true),
			})
			if err != nil {
				return err
			}

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), created)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created pinned pool #%d (%s): %s:%d [%s] -> node %s\n",
				created.ID, created.Name, created.Listen, created.FixedPort, created.Protocol, created.NodeUID)
			return nil
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Pinned pool name (required)")
	cmd.Flags().StringVar(&nodeUID, "node-uid", "", "Target node UID (required)")
	cmd.Flags().StringVar(&protocol, "protocol", "mixed", "Listener protocol: mixed, socks, http, or dual")
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1", "Listen address")
	cmd.Flags().IntVar(&port, "port", 0, "Fixed local port number (required)")
	cmd.Flags().StringVar(&authMode, "auth", "none", "Authentication mode: none, shared, or random")
	cmd.Flags().StringVar(&authUser, "user", "", "Shared auth username (when --auth shared)")
	cmd.Flags().StringVar(&authPass, "pass", "", "Shared auth password (when --auth shared)")
	return cmd
}

func newPoolRebuildCmd(a *cliContext) *cobra.Command {
	var poolID int64

	cmd := &cobra.Command{
		Use:   "rebuild",
		Short: "Rebuild a proxy pool while preserving sticky ports and credentials",
		RunE: func(cmd *cobra.Command, args []string) error {
			if poolID <= 0 {
				return errors.New("--id is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			bindings, err := client.RebuildPool(poolID)
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), bindings)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Rebuilt pool #%d (%d active binding(s)).\n", poolID, len(bindings))
			return nil
		},
	}

	cmd.Flags().Int64Var(&poolID, "id", 0, "Pool ID to rebuild (required)")
	return cmd
}

func newPoolDeleteCmd(a *cliContext) *cobra.Command {
	var poolID int64

	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete a proxy pool and release its port bindings",
		RunE: func(cmd *cobra.Command, args []string) error {
			if poolID <= 0 {
				return errors.New("--id is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			if err := client.DeletePool(poolID); err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"deleted": true,
					"pool_id": poolID,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted pool #%d.\n", poolID)
			return nil
		},
	}

	cmd.Flags().Int64Var(&poolID, "id", 0, "Pool ID to delete (required)")
	return cmd
}

func newPoolStartRegionsCmd(a *cliContext) *cobra.Command {
	var (
		subID         int64
		syncFirst     bool
		mode          string
		protocol      string
		listen        string
		startPort     int
		includeGlobal bool
		aliveOnly     bool
		maxPerRegion  int
		authMode      string
		authUser      string
		authPass      string
		syncMode      string
		exportCSV     string
	)

	cmd := &cobra.Command{
		Use:   "start-regions",
		Short: "Auto-group nodes by region and launch regional local proxy gateways or batch pools",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			absCSV := ""
			if strings.TrimSpace(exportCSV) != "" {
				absCSV, err = filepath.Abs(strings.TrimSpace(exportCSV))
				if err != nil {
					return fmt.Errorf("resolve export csv path: %w", err)
				}
			}

			res, err := client.StartRegionalProxies(cmd.Context(), model.RegionalLaunchRequest{
				SubscriptionID: subID,
				SyncFirst:      syncFirst,
				Mode:           strings.TrimSpace(mode),
				Protocol:       strings.TrimSpace(protocol),
				Listen:         strings.TrimSpace(listen),
				StartPort:      startPort,
				IncludeGlobal:  includeGlobal,
				AliveOnly:      aliveOnly,
				MaxPerRegion:   maxPerRegion,
				AuthMode:       strings.TrimSpace(authMode),
				AuthUsername:   authUser,
				AuthPassword:   authPass,
				SyncMode:       strings.TrimSpace(syncMode),
				ExportCSVPath:  absCSV,
			})
			if err != nil {
				return err
			}

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), res)
			}

			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Regional proxies ready (%s): %d binding(s) across %d group(s) [pools: +%d created, ~%d updated; groups: +%d created]\n",
				strings.TrimSpace(mode), res.TotalBindings, res.GroupsMatched, res.PoolsCreated, res.PoolsUpdated, res.GroupsCreated)
			if res.SyncedSubscriptions > 0 {
				fmt.Fprintf(out, "  Synced Subscriptions: %d\n", res.SyncedSubscriptions)
			}
			if res.ExportedPath != "" {
				fmt.Fprintf(out, "  Exported CSV:         %s\n", res.ExportedPath)
			}
			for _, w := range res.Warnings {
				fmt.Fprintf(out, "  Warning:              %s\n", w)
			}
			if len(res.Bindings) > 0 {
				fmt.Fprintln(out)
				tw := newTabWriter(out)
				fmt.Fprintln(tw, "PORT\tPROTO\tLISTEN\tPOOL\tTARGET\tAUTH")
				for _, b := range res.Bindings {
					target := b.TargetName
					if target == "" {
						target = b.TargetRef
					}
					auth := "none"
					if b.Username != "" || b.Password != "" {
						auth = b.Username + ":***"
					}
					fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n",
						b.Port,
						b.Protocol,
						b.Listen,
						truncateStr(b.PoolName, 24),
						truncateStr(target, 28),
						auth,
					)
				}
				return tw.Flush()
			}
			return nil
		},
	}

	cmd.Flags().Int64Var(&subID, "sub", 0, "Limit regional launch to a specific subscription ID")
	cmd.Flags().BoolVar(&syncFirst, "sync", false, "Sync subscription(s) before auto-grouping and launching pools")
	cmd.Flags().StringVar(&mode, "mode", "gateway", "Launch mode: gateway (1 port per region) or batch (expand nodes per region)")
	cmd.Flags().StringVar(&protocol, "protocol", "mixed", "Listener protocol: mixed, socks, http, or dual")
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1", "Listen address")
	cmd.Flags().IntVar(&startPort, "start-port", 20000, "Starting local port number")
	cmd.Flags().BoolVar(&includeGlobal, "include-global", true, "Include global 自动选择 group")
	cmd.Flags().BoolVar(&aliveOnly, "alive-only", false, "Include only live nodes in batches and verify regional gateways before listing or exporting")
	cmd.Flags().IntVar(&maxPerRegion, "max-per-region", 0, "Maximum nodes per region in batch mode (0 = unlimited)")
	cmd.Flags().StringVar(&authMode, "auth", "none", "Authentication mode: none, shared, or random")
	cmd.Flags().StringVar(&authUser, "user", "", "Shared auth username (when --auth shared)")
	cmd.Flags().StringVar(&authPass, "pass", "", "Shared auth password (when --auth shared)")
	cmd.Flags().StringVar(&syncMode, "sync-mode", "dynamic", "Sync mode: dynamic or snapshot")
	cmd.Flags().StringVar(&exportCSV, "export-csv", "", "Export resulting bindings to CSV file path")
	return cmd
}
