package main

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"sub2proxy/internal/control"
	"sub2proxy/internal/model"
	"sub2proxy/internal/paths"
	"sub2proxy/internal/update"
)

func newUpdateCmd(a *cliContext) *cobra.Command {
	cmd := &cobra.Command{Use: "update", Short: "Check for and install stable sub2proxy releases"}
	for _, item := range []struct{ action, help string }{
		{"status", "Show the update policy and latest check result"},
		{model.UpdateCheck, "Check GitHub for a newer stable release now"},
		{model.UpdateInstall, "Download and install the latest stable release"},
	} {
		cmd.AddCommand(&cobra.Command{
			Use:   item.action,
			Short: item.help,
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return a.runUpdate(cmd, model.UpdateRequest{Action: item.action})
			},
		})
	}
	cmd.AddCommand(&cobra.Command{
		Use:       "mode <off|check|install>",
		Short:     "Set the daemon's automatic update policy (default: check)",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{model.UpdateOff, model.UpdateCheck, model.UpdateInstall},
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runUpdate(cmd, model.UpdateRequest{Action: "mode", Mode: args[0]})
		},
	})
	return cmd
}

func (a *cliContext) runUpdate(cmd *cobra.Command, req model.UpdateRequest) error {
	client, runtime, p, err := a.connectClient()
	if err != nil {
		return err
	}
	var hadCore bool
	if req.Action == model.UpdateInstall {
		status, err := client.StatusContext(cmd.Context())
		if err != nil {
			return err
		}
		hadCore = status.CoreRunning
	}
	state, err := client.RunUpdate(cmd.Context(), req)
	if err != nil {
		return err
	}
	activated := state.Restarting && req.Action == model.UpdateInstall
	if activated {
		if !a.jsonOutput {
			fmt.Fprintf(cmd.OutOrStdout(), "Installed %s; waiting for daemon restart...\n", state.InstalledVersion)
		}
		if err := waitForUpdatedVersion(cmd.Context(), p, runtime.PID, state.InstalledVersion, hadCore); err != nil {
			return err
		}
		state.CurrentVersion = state.InstalledVersion
		state.Restarting = false
	}
	if a.jsonOutput {
		return writeJSON(cmd.OutOrStdout(), state)
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Update mode: %s\nRunning version: %s\n", state.Mode, state.CurrentVersion)
	if state.LatestVersion != "" {
		fmt.Fprintf(out, "Latest stable: %s\n", state.LatestVersion)
	}
	if state.CheckedAt != 0 {
		fmt.Fprintf(out, "Last checked: %s\n", formatTimestamp(state.CheckedAt))
	}
	switch {
	case state.Restarting:
		fmt.Fprintf(out, "Installed %s; daemon restart in progress.\n", state.InstalledVersion)
	case activated:
		fmt.Fprintf(out, "Daemon running %s.\n", state.CurrentVersion)
	case state.InstalledVersion != "":
		fmt.Fprintf(out, "Installed %s; restart sub2proxy to activate it.\n", state.InstalledVersion)
	case state.Error != "":
		fmt.Fprintf(out, "Last update error: %s\n", state.Error)
	case state.Available:
		fmt.Fprintln(out, "Update available. Run `sub2proxy update install` to install it.")
	case state.CheckedAt != 0:
		fmt.Fprintln(out, "No newer stable release.")
	}
	return nil
}

func waitForUpdatedVersion(ctx context.Context, p *paths.Paths, previousPID int, version string, hadCore bool) error {
	ctx, cancel := context.WithTimeout(ctx, 65*time.Second)
	defer cancel()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("could not confirm daemon running %s; check daemon status and update logs: %w", version, ctx.Err())
		case <-ticker.C:
			client, rt, err := control.DiscoverClient(p)
			if err != nil || rt.PID == previousPID {
				continue
			}
			status, err := client.StatusContext(ctx)
			if err != nil || !status.Ready {
				continue
			}
			if !update.SameVersion(status.Version, version) {
				return fmt.Errorf("update did not activate: daemon restarted on %s instead of %s; see update error log", status.Version, version)
			}
			if !hadCore || (status.CoreRunning && status.CoreError == "") {
				return nil
			}
		}
	}
}
