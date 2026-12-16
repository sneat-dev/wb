package main

import (
	"os"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/stalewb"

	"github.com/sneat-dev/wb/internal/daemonruntime"

	"github.com/sneat-dev/wb/internal/cli/cmdinstall"
	"github.com/sneat-dev/wb/internal/wbupdate"
	"github.com/spf13/cobra"
)

func newSelfUpdateCmd() *cobra.Command {
	// The release lookup is authenticated with GH_TOKEN, GITHUB_TOKEN or
	// `gh auth token` when one is available (sneat-dev/wb#1094).
	cfg := wbupdate.WithGitHubAuth(wbupdate.Config(collectVersion().Version), wbupdate.GitHubTokenResolver{Getenv: os.Getenv, Runner: runner.New()})
	return cmdinstall.NewSelfUpdate(newCLIErrorRuntime(), cfg, maintenanceUpdateService().AfterUpdate)
}
func maintenanceUpdateService() wbupdate.Service {
	return wbupdate.Service{RunChild: wbupdate.RunChild, HandoffTimeout: daemonHandoffTimeout(daemonruntime.DefaultLifecycleBounds), StaleScanner: stalewb.New}
}

// The operation reads these actual lifecycle bounds when the verified handoff starts.
func daemonHandoffTimeout(bounds func() daemonruntime.LifecycleBounds) func() time.Duration {
	return func() time.Duration {
		current := bounds()
		return current.Stop + current.SupervisorRestart + wbupdate.HandoffMargin
	}
}
