package main

import (
	"net/http"
	"os"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/wbupdate"
	"github.com/strongo/cli-helpers/selfupdate"
)

// Seams for the wb host config's network and token source. Production leaves
// them nil (default transport, real environment and `gh`); command-level
// tests replace them so no request leaves the process.
var (
	hostBaseTransport http.RoundTripper
	hostTokenResolver = func() wbupdate.GitHubTokenResolver {
		return wbupdate.GitHubTokenResolver{Getenv: os.Getenv, Runner: runner.New()}
	}
)

// newHostConfig is the one selfupdate.Config for wb itself, shared by
// `wb self-update` and `wb upgrade wb` (REQ: upgrade-host-config-and-hook).
// Its release lookup is authenticated with GH_TOKEN, GITHUB_TOKEN or
// `gh auth token` when one is available (sneat-dev/wb#1094).
func newHostConfig() selfupdate.Config {
	cfg := wbupdate.Config(collectVersion().Version)
	if hostBaseTransport != nil {
		cfg.HTTPClient = &http.Client{Transport: hostBaseTransport}
	}
	return wbupdate.WithGitHubAuth(cfg, hostTokenResolver())
}
