package main

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/buildinfo"
	"github.com/sneat-dev/wb/internal/cli/cmdbrief"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

func newBriefCmd(inv *invocation) *cobra.Command {
	command := cmdbrief.New(newCLIRuntime(inv), briefDependencies())
	for _, sub := range command.Commands() {
		switch sub.Name() {
		case "check":
			setDiscoveryTerms(sub, "validate brief lint brief review brief task brief ready to dispatch delegation brief decision model consensus")
		case "stats":
			setDiscoveryTerms(sub, "brief check statistics brief analytics question dispute rate model agreement")
		}
	}
	return command
}

func briefDependencies() cmdbrief.Dependencies {
	return cmdbrief.Dependencies{
		DefaultConfigPath: wbconfig.DefaultPath,
		LoadConfig:        wbconfig.LoadDecisions,
		NewProvider: func(profile wbconfig.DecisionProfile) (briefcheck.Provider, error) {
			return briefcheck.NewProvider(profile, briefcheck.DefaultProviderDeps())
		},
		NewArbiter: func(profile wbconfig.DecisionProfile, excludeEnv []string) (briefcheck.Arbiter, error) {
			deps := briefcheck.DefaultArbiterDeps()
			deps.ExcludeEnv = excludeEnv
			return briefcheck.NewArbiter(profile, deps)
		},
		ReadFile:       os.ReadFile,
		OriginalPrompt: worktreeOriginalPrompt(worktrees.LoadWorkLogView),
		Getenv:         os.Getenv,
		StoreDir:       briefStoreDir(wbhome.EnsureRoot),
		Run:            briefcheck.Run,
		Now:            time.Now,
		NewID:          briefcheck.NewCheckID,
		Version:        buildinfo.Version(),
	}
}

// worktreeOriginalPrompt reads the original prompt `wb worktree create
// --original-prompt-file` recorded for the worktree containing dir.
func worktreeOriginalPrompt(load func(context.Context, worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error)) func(context.Context, string, string) (string, bool) {
	return func(ctx context.Context, projectsRoot, dir string) (string, bool) {
		view, err := load(ctx, worktrees.LoadWorkLogOptions{ProjectsRoot: projectsRoot, Worktree: dir, IncludePromptBodies: true})
		if err != nil || view.OriginalPrompt == nil || view.OriginalPrompt.Body == "" {
			return "", false
		}
		return view.OriginalPrompt.Body, true
	}
}

// briefStoreDir places the brief store in the WB home, beside agent-run
// telemetry.
func briefStoreDir(ensureRoot func(string) (string, error)) func(string) (string, error) {
	return func(projectsRoot string) (string, error) {
		home, err := ensureRoot(projectsRoot)
		if err != nil {
			return "", err
		}
		return filepath.Join(home, briefcheck.StoreDirName), nil
	}
}
