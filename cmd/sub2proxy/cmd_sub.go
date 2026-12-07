package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"sub2proxy/internal/model"
)

func newSubCmd(a *cliContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "sub",
		Aliases: []string{"subscription", "subs"},
		Short:   "Manage proxy subscriptions",
	}

	cmd.AddCommand(
		newSubListCmd(a),
		newSubAddCmd(a),
		newSubImportCmd(a),
		newSubUpdateCmd(a),
		newSubDeleteCmd(a),
	)
	return cmd
}

func newSubListCmd(a *cliContext) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List all configured subscriptions",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			subs, err := client.ListSubscriptions()
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), subs)
			}

			tw := newTabWriter(cmd.OutOrStdout())
			fmt.Fprintln(tw, "ID\tNAME\tSOURCE\tENABLED\tNODES\tALIVE\tSTATUS\tTRAFFIC\tEXPIRE\tLAST SYNC")
			for _, s := range subs {
				traffic := "-"
				if s.TrafficTotalBytes > 0 {
					traffic = fmt.Sprintf("%s/%s", formatBytes(s.TrafficUsedBytes), formatBytes(s.TrafficTotalBytes))
				}
				expire := "-"
				if s.ExpireAt > 0 {
					expire = formatTimestamp(s.ExpireAt)
				}
				status := s.LastSyncStatus
				if s.LastSyncError != "" {
					status = status + " (" + truncateStr(s.LastSyncError, 28) + ")"
				}
				fmt.Fprintf(tw, "%d\t%s\t%s\t%t\t%d\t%d\t%s\t%s\t%s\t%s\n",
					s.ID,
					truncateStr(s.Name, 24),
					s.SourceType,
					s.Enabled,
					s.NodeCount,
					s.AliveCount,
					status,
					traffic,
					expire,
					formatTimestamp(s.LastSyncAt),
				)
			}
			return tw.Flush()
		},
	}
}

func newSubAddCmd(a *cliContext) *cobra.Command {
	var (
		name       string
		subURL     string
		sourceType string
		ua         string
		useProxy   bool
		cronExpr   string
		include    string
		exclude    string
	)

	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a new HTTP or local file subscription",
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(name) == "" {
				return errors.New("--name is required")
			}
			if strings.TrimSpace(subURL) == "" {
				return errors.New("--url is required")
			}

			src := strings.ToLower(strings.TrimSpace(sourceType))
			if src == "" {
				src = "http"
			}
			resolvedURL := strings.TrimSpace(subURL)
			if src == "file" {
				if abs, err := filepath.Abs(resolvedURL); err == nil {
					resolvedURL = abs
				}
			}

			syncMode := "off"
			if strings.TrimSpace(cronExpr) != "" {
				syncMode = "cron"
			}

			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			created, err := client.CreateSubscription(model.SubscriptionRequest{
				Name:         strings.TrimSpace(name),
				URL:          resolvedURL,
				SourceType:   src,
				UserAgent:    strings.TrimSpace(ua),
				UseProxy:     useProxy,
				CronExpr:     strings.TrimSpace(cronExpr),
				SyncMode:     syncMode,
				IncludeRegex: include,
				ExcludeRegex: exclude,
				Enabled:      boolPtr(true),
			})
			if err != nil {
				return err
			}

			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), created)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created subscription #%d (%s, source=%s)\n", created.ID, created.Name, created.SourceType)
			return nil
		},
	}

	cmd.Flags().StringVar(&name, "name", "", "Subscription display name (required)")
	cmd.Flags().StringVar(&subURL, "url", "", "Subscription HTTP(S) URL or local file path (required)")
	cmd.Flags().StringVar(&sourceType, "source", "http", "Subscription source type: http or file")
	cmd.Flags().StringVar(&ua, "ua", "", "Custom or preset User-Agent header")
	cmd.Flags().BoolVar(&useProxy, "use-proxy", false, "Require an active local proxy to fetch the subscription")
	cmd.Flags().StringVar(&cronExpr, "cron", "", "Cron expression for scheduled automatic sync")
	cmd.Flags().StringVar(&include, "include", "", "Include node name regex filter")
	cmd.Flags().StringVar(&exclude, "exclude", "", "Exclude node name regex filter")
	return cmd
}

func newSubImportCmd(a *cliContext) *cobra.Command {
	var (
		filePath string
		content  string
		name     string
		include  string
		exclude  string
	)

	cmd := &cobra.Command{
		Use:   "import",
		Short: "Import nodes from a local file or raw subscription/URI content",
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath = strings.TrimSpace(filePath)
			if filePath == "" && strings.TrimSpace(content) == "" {
				return errors.New("specify either --file or --content")
			}

			req := model.ManualImportRequest{
				Name:         strings.TrimSpace(name),
				IncludeRegex: include,
				ExcludeRegex: exclude,
			}

			if filePath == "-" {
				raw, err := io.ReadAll(os.Stdin)
				if err != nil {
					return fmt.Errorf("read stdin: %w", err)
				}
				req.Content = string(raw)
			} else if filePath != "" {
				abs, err := filepath.Abs(filePath)
				if err != nil {
					return fmt.Errorf("resolve file path: %w", err)
				}
				req.FilePath = abs
			} else {
				req.Content = content
			}

			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			resp, err := client.ImportManual(req)
			if err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), resp)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Imported %d nodes (skipped %d) into subscription #%d\n",
				resp.Imported, resp.Skipped, resp.SubscriptionID)
			if resp.Warning != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "Warning: %s\n", resp.Warning)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&filePath, "file", "", "Path to local subscription/node file (use '-' for stdin)")
	cmd.Flags().StringVar(&content, "content", "", "Inline subscription content (YAML, JSON, Base64, or URI lines)")
	cmd.Flags().StringVar(&name, "name", "manual", "Subscription name for imported nodes")
	cmd.Flags().StringVar(&include, "include", "", "Include node name regex filter")
	cmd.Flags().StringVar(&exclude, "exclude", "", "Exclude node name regex filter")
	return cmd
}

func newSubUpdateCmd(a *cliContext) *cobra.Command {
	var (
		subID int64
		all   bool
	)

	cmd := &cobra.Command{
		Use:   "update",
		Short: "Sync one subscription (--id) or all enabled subscriptions (--all)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if subID <= 0 && !all {
				return errors.New("specify --id <N> or --all")
			}

			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}

			if all {
				if err := client.SyncAllSubscriptions(); err != nil {
					return err
				}
				if a.jsonOutput {
					subs, _ := client.ListSubscriptions()
					return writeJSON(cmd.OutOrStdout(), map[string]any{
						"synced":        "all",
						"subscriptions": subs,
					})
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Synced all enabled subscriptions.")
				return nil
			}

			if err := client.SyncSubscription(subID); err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"synced":          true,
					"subscription_id": subID,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Synced subscription #%d.\n", subID)
			return nil
		},
	}

	cmd.Flags().Int64Var(&subID, "id", 0, "Subscription ID to sync")
	cmd.Flags().BoolVar(&all, "all", false, "Sync all enabled subscriptions")
	return cmd
}

func newSubDeleteCmd(a *cliContext) *cobra.Command {
	var subID int64

	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete a subscription and its nodes",
		RunE: func(cmd *cobra.Command, args []string) error {
			if subID <= 0 {
				return errors.New("--id is required")
			}
			client, _, _, err := a.connectClient()
			if err != nil {
				return err
			}
			if err := client.DeleteSubscription(subID); err != nil {
				return err
			}
			if a.jsonOutput {
				return writeJSON(cmd.OutOrStdout(), map[string]any{
					"deleted":         true,
					"subscription_id": subID,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted subscription #%d.\n", subID)
			return nil
		},
	}

	cmd.Flags().Int64Var(&subID, "id", 0, "Subscription ID to delete (required)")
	return cmd
}
