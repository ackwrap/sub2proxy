package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"sub2proxy/internal/model"
)

func newGroupCmd(a *cliContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "group",
		Aliases: []string{"groups"},
		Short:   "Manage node groups and regional AutoGroup templates",
	}

	cmd.AddCommand(
		newGroupListCmd(a),
		newGroupAutoCmd(a),
		newGroupCreateCmd(a),
		newGroupSelectCmd(a),
		newGroupDeleteCmd(a),
	)
	return cmd
}

func newGroupListCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all node groups",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			groups, err := client.ListGroups()
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), groups)
			}

			tw := newTabWriter(cmd.OutOrStdout())
			fmt.Fprintln(tw, "ID\tNAME\tTYPE\tMATCHED\tALIVE\tPOOLS\tENABLED\tINCLUDE\tEXCLUDE")
			for _, g := range groups {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%d\t%d\t%t\t%s\t%s\n",
					g.ID,
					truncateStr(g.Name, 24),
					g.Type,
					g.MatchedCount,
					g.AliveCount,
					g.BoundPoolCount,
					g.Enabled,
					truncateStr(g.FilterInclude, 24),
					truncateStr(g.FilterExclude, 20),
				)
			}
			return tw.Flush()
		},
	}
}

func newGroupAutoCmd(a *cliContext) *cobra.Command {
	var (
		subFilter   string
		protoFilter string
		dryRun      bool
	)

	cmd := &cobra.Command{
		Use:   "auto",
		Short: "Automatically create regional groups from built-in global templates",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			res, err := client.AutoGroup(model.AutoGroupRequest{
				FilterSubscriptions: strings.TrimSpace(subFilter),
				FilterProtocols:     strings.TrimSpace(protoFilter),
				DryRun:              dryRun,
			})
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), res)
			}

			prefix := "AutoGroup created"
			if dryRun {
				prefix = "AutoGroup dry-run would create"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %d group(s) (skipped %d existing):\n", prefix, res.Created, res.Skipped)
			tw := newTabWriter(cmd.OutOrStdout())
			fmt.Fprintln(tw, "ID\tNAME\tTYPE\tMATCHED\tALIVE")
			for _, g := range res.Groups {
				fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%d\n", g.ID, g.Name, g.Type, g.MatchedCount, g.AliveCount)
			}
			return tw.Flush()
		},
	}

	cmd.Flags().StringVar(&subFilter, "sub", "", "Limit AutoGroup to comma-separated subscription IDs or names")
	cmd.Flags().StringVar(&protoFilter, "proto", "", "Limit AutoGroup to comma-separated protocols (e.g. vless,hysteria2)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview groups without saving to SQLite")
	return cmd
}

func newGroupCreateCmd(a *cliContext) *cobra.Command {
	var (
		name        string
		groupType   string
		subFilter   string
		protoFilter string
		include     string
		exclude     string
		testURL     string
		intervalSec int
		toleranceMS int
	)

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a custom node group",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return errors.New("--name is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			created, err := client.CreateGroup(model.NodeGroupRequest{
				Name:                strings.TrimSpace(name),
				Type:                strings.TrimSpace(groupType),
				FilterSubscriptions: strings.TrimSpace(subFilter),
				FilterProtocols:     strings.TrimSpace(protoFilter),
				FilterInclude:       include,
				FilterExclude:       exclude,
				TestURL:             strings.TrimSpace(testURL),
				TestIntervalSec:     intervalSec,
				ToleranceMS:         toleranceMS,
				Enabled:             boolPtr(true),
			})
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), created)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created group #%d (%s, type=%s, matched=%d)\n",
				created.ID, created.Name, created.Type, created.MatchedCount)
			return nil
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Group name (required)")
	cmd.Flags().StringVar(&groupType, "type", "urltest", "Group scheduling type: urltest, selector, or fallback")
	cmd.Flags().StringVar(&subFilter, "sub", "", "Filter by comma-separated subscription IDs or names")
	cmd.Flags().StringVar(&protoFilter, "proto", "", "Filter by comma-separated protocol types")
	cmd.Flags().StringVar(&include, "include", "", "Include node name regex")
	cmd.Flags().StringVar(&exclude, "exclude", "", "Exclude node name regex")
	cmd.Flags().StringVar(&testURL, "test-url", "", "Custom urltest/fallback probe URL")
	cmd.Flags().IntVar(&intervalSec, "interval", 180, "Probe interval in seconds")
	cmd.Flags().IntVar(&toleranceMS, "tolerance", 150, "URLTest tolerance in milliseconds")
	return cmd
}

func newGroupSelectCmd(a *cliContext) *cobra.Command {
	var (
		groupID int64
		nodeUID string
	)

	cmd := &cobra.Command{
		Use:   "select",
		Short: "Hot-switch the active node of a selector group",
		RunE: func(cmd *cobra.Command, args []string) error {
			if groupID <= 0 {
				return errors.New("--id is required")
			}
			if strings.TrimSpace(nodeUID) == "" {
				return errors.New("--uid is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			if err := client.SelectGroupNode(groupID, strings.TrimSpace(nodeUID)); err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"selected": true,
					"group_id": groupID,
					"node_uid": strings.TrimSpace(nodeUID),
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Selected node %s for group #%d.\n", strings.TrimSpace(nodeUID), groupID)
			return nil
		},
	}

	cmd.Flags().Int64Var(&groupID, "id", 0, "Selector group ID (required)")
	cmd.Flags().StringVar(&nodeUID, "uid", "", "Target node UID (required)")
	return cmd
}

func newGroupDeleteCmd(a *cliContext) *cobra.Command {
	var groupID int64

	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete a node group",
		RunE: func(cmd *cobra.Command, args []string) error {
			if groupID <= 0 {
				return errors.New("--id is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			if err := client.DeleteGroup(groupID); err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"deleted":  true,
					"group_id": groupID,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted group #%d.\n", groupID)
			return nil
		},
	}

	cmd.Flags().Int64Var(&groupID, "id", 0, "Group ID to delete (required)")
	return cmd
}

// --- Node commands ---

func newNodeCmd(a *cliContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "node",
		Aliases: []string{"nodes"},
		Short:   "Inspect and manage proxy nodes",
	}

	cmd.AddCommand(
		newNodeListCmd(a),
		newNodeRenameCmd(a),
		newNodeDeleteCmd(a),
	)
	return cmd
}

func newNodeListCmd(a *cliContext) *cobra.Command {
	var (
		subID        int64
		groupID      int64
		proto        string
		status       string
		keyword      string
		enabledOnly  bool
		favoriteOnly bool
		sortBy       string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List proxy nodes with optional filtering",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			nodes, err := client.ListNodes(model.NodeFilter{
				SubscriptionID: subID,
				GroupID:        groupID,
				Protocol:       strings.TrimSpace(proto),
				Status:         strings.TrimSpace(status),
				Keyword:        strings.TrimSpace(keyword),
				EnabledOnly:    enabledOnly,
				FavoriteOnly:   favoriteOnly,
				SortBy:         strings.TrimSpace(sortBy),
			})
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), nodes)
			}

			tw := newTabWriter(cmd.OutOrStdout())
			fmt.Fprintln(tw, "UID\tNAME\tPROTO\tSERVER\tSTATUS\tLATENCY\tEXIT IP\tCOUNTRY\tPORTS")
			for _, n := range nodes {
				ports := "-"
				if len(n.BoundPorts) > 0 {
					parts := make([]string, len(n.BoundPorts))
					for i, port := range n.BoundPorts {
						parts[i] = strconv.Itoa(port)
					}
					ports = strings.Join(parts, ",")
				}
				exitIP := n.ExitIP
				if exitIP == "" {
					exitIP = "-"
				}
				country := n.ExitCountry
				if country == "" {
					country = "-"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s:%d\t%s\t%s\t%s\t%s\t%s\n",
					n.UID,
					truncateStr(n.DisplayName(), 28),
					n.Type,
					n.Server,
					n.ServerPort,
					n.Status,
					formatLatency(n.LatencyMS),
					exitIP,
					country,
					ports,
				)
			}
			return tw.Flush()
		},
	}

	cmd.Flags().Int64Var(&subID, "sub", 0, "Filter by subscription ID")
	cmd.Flags().Int64Var(&groupID, "group", 0, "Filter by node group ID")
	cmd.Flags().StringVar(&proto, "proto", "", "Filter by protocol (e.g. vless, vmess, socks)")
	cmd.Flags().StringVar(&status, "status", "", "Filter by probe status (alive, dead, unknown)")
	cmd.Flags().StringVar(&keyword, "keyword", "", "Filter by name/server keyword")
	cmd.Flags().BoolVar(&enabledOnly, "enabled-only", false, "Show only enabled nodes")
	cmd.Flags().BoolVar(&favoriteOnly, "favorite-only", false, "Show only favorite nodes")
	cmd.Flags().StringVar(&sortBy, "sort", "", "Sort order (default, latency, name, type)")
	return cmd
}

func newNodeRenameCmd(a *cliContext) *cobra.Command {
	var (
		uid  string
		name string
	)

	cmd := &cobra.Command{
		Use:   "rename",
		Short: "Set a persistent custom display name for a node",
		RunE: func(cmd *cobra.Command, args []string) error {
			uid = strings.TrimSpace(uid)
			name = strings.TrimSpace(name)
			if uid == "" {
				return errors.New("--uid is required")
			}
			if name == "" {
				return errors.New("--name is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			updated, err := client.UpdateNode(uid, model.NodeUpdateRequest{
				CustomName: strPtr(name),
			})
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), updated)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Renamed node %s -> %s\n", updated.UID, updated.DisplayName())
			return nil
		},
	}

	cmd.Flags().StringVar(&uid, "uid", "", "Node UID (required)")
	cmd.Flags().StringVar(&name, "name", "", "New custom display name (required)")
	return cmd
}

func newNodeDeleteCmd(a *cliContext) *cobra.Command {
	var uid string

	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete a node by UID",
		RunE: func(cmd *cobra.Command, args []string) error {
			uid = strings.TrimSpace(uid)
			if uid == "" {
				return errors.New("--uid is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			if err := client.DeleteNode(uid); err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"deleted":  true,
					"node_uid": uid,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted node %s.\n", uid)
			return nil
		},
	}

	cmd.Flags().StringVar(&uid, "uid", "", "Node UID to delete (required)")
	return cmd
}
