package main

import (
	"context"
	"io"
	"os"

	"github.com/sneat-dev/wb/internal/agents"
	"github.com/sneat-dev/wb/internal/checkoutsetup"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/cli/cmdworktree"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/remotepublish"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreerun"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// autoReleaseWriter selects the output stream for auto-release lines based on
// format. For json output, the release line is informational and belongs on
// stderr to keep stdout as pure JSON (matching worktree create's pattern of
// routing auto-claim output to io.Discard in json mode). For text output,
// stdout is correct.
// remoteClaimWriter returns the stream remote-claim notes belong on.
//
// They are diagnostics about a side channel, not the result of the command the
// user asked for, and wb's contract puts diagnostics on stderr. Keeping them
// off stdout means a json document is never corrupted, a text result is never
// padded with unrelated lines, and a command that fails writes nothing to
// stdout at all.
func remoteClaimWriter(cmd *cobra.Command) io.Writer {
	return cmd.ErrOrStderr()
}

var recoverRetiredStages = worktrees.RecoverRetiredStages

// cleanupWorktreeTasks is the cleanup engine the command drives. It is a
// variable so the flag-to-option mapping can be asserted without Git.
var cleanupWorktreeTasks = worktrees.Cleanup

func newWorktreeCmd(inv *invocation) *cobra.Command {
	command := &cobra.Command{
		Use:     "worktree",
		Aliases: []string{"worktrees", "wt"},
		Short:   "Create, inspect, merge, and safely retire isolated agent work",
	}
	command.AddGroup(
		&cobra.Group{ID: "start", Title: "Start work"},
		&cobra.Group{ID: "finish", Title: "Finish work"},
		&cobra.Group{ID: "inspect", Title: "Inspect progress"},
		&cobra.Group{ID: "recover", Title: "Recover and coordinate"},
		&cobra.Group{ID: "admin", Title: "Administration"},
	)
	children := []struct {
		command *cobra.Command
		group   string
	}{
		{newWorktreeCreateCmd(inv), "start"},
		{newWorktreeAdoptCmd(inv), "start"},
		{newWorktreeMergeCmd(inv), "finish"},
		{newWorktreeLandCmd(inv), "finish"},
		{newWorktreeEndCmd(inv), "finish"},
		{newWorktreeRetireCmd(inv), "finish"},
		{newWorktreeAbortCmd(inv), "finish"},
		{newWorktreeSummaryCmd(inv), "inspect"},
		{newWorktreeActiveCmd(inv), "inspect"},
		{newWorktreeInfoCmd(inv), "inspect"},
		{newWorktreeListCmd(inv), "inspect"},
		{newWorktreeGuardCmd(inv), "recover"},
		{newWorktreeRescueCmd(inv), "recover"},
		{newWorktreeRepairMissingRegistrationCmd(inv), "recover"},
		{cmdworktree.NewRestore(newCLIRuntime(inv), worktrees.Restore, worktreeCreateDependencies(inv)), "recover"},
		{newWorktreeWorkLogCmd(inv), "recover"},
		{newWorktreeCheckpointFetchCmd(), "recover"},
		{newWorktreeOwnCmd(), "recover"},
		{newWorktreeMarkerCmd(inv), "admin"},
		{newWorktreeRelocateCmd(inv), "admin"},
		{newWorktreeRenameCmd(inv), "admin"},
		{newWorktreeCorrectIdentityCmd(inv), "admin"},
		{newWorktreeSetCmd(inv), "admin"},
		{newWorktreeBackfillCmd(inv), "admin"},
	}
	for _, child := range children {
		child.command.GroupID = child.group
		command.AddCommand(child.command)
	}
	addCollaborationCommands(command, inv)
	return command
}

func newWorktreeRelocateCmd(inv *invocation) *cobra.Command {
	command := cmdworktree.NewRelocate(newCLIRuntime(inv), cmdworktree.RelocateDependencies{Run: worktrees.Relocate, Admit: requireMutationAdmission, AfterApply: func(command *cobra.Command, results []worktrees.RelocateResult) {
		markRelocatedCheckouts(inv, command, results)
	}, StartProgress: worktreerun.StartRelocationProgress})
	addMutationAdmissionFlags(command)
	return command
}

func newWorktreeCheckpointFetchCmd() *cobra.Command {
	return cmdworktree.NewCheckpointFetch(worktrees.FetchRemoteCheckpoint)
}

func newWorktreeInfoCmd(inv *invocation) *cobra.Command {
	service := worktreerun.DefaultInfoService()
	return cmdworktree.NewInfo(newCLIRuntime(inv), service.Inspect)
}

func newWorktreeWorkLogCmd(inv *invocation) *cobra.Command {
	return cmdworktree.NewWorkLog(newCLIRuntime(inv), worktreeJournalOperations(), requireMutationAdmission)
}

func newWorktreeCorrectIdentityCmd(inv *invocation) *cobra.Command {
	command := cmdworktree.NewCorrectIdentity(newCLIRuntime(inv), worktrees.CorrectExecutionIdentity, requireMutationAdmission, mutationInitiator)
	addMutationAdmissionFlags(command)
	return command
}

func newWorktreeAbortCmd(inv *invocation) *cobra.Command {
	return cmdworktree.NewAbort(newCLIRuntime(inv), cmdworktree.AbortDependencies{Run: worktrees.Abort, Release: func(command *cobra.Command, root, task string) bool {
		result := releaseRemoteClaim(root, task, remoteClaimWriter(command))
		return exitNonZeroOnReleaseLeak && result.Leaked()
	}, SkipRelease: func(command *cobra.Command, reason string) { skippedAutoRelease(remoteClaimWriter(command), reason) }})
}

func newWorktreeCreateCmd(inv *invocation) *cobra.Command {
	command := cmdworktree.NewCreate(newCLIRuntime(inv), worktreeCreateDependencies(inv))
	setDiscoveryTerms(command, "start begin create new work task agent isolated worktree branch implement edit code save tokens multi repo multiple repositories cross-repository repo")
	markQuietVerb(command)
	return command
}

func worktreeCreateDependencies(inv *invocation) cmdworktree.CreateDependencies {
	return cmdworktree.CreateDependencies{
		Run:                worktrees.Create,
		ReadFile:           os.ReadFile,
		OriginSlug:         worktrees.OriginSlug,
		PrepareLog:         worktrees.PrepareWorkLogOptions,
		RegisteredIdentity: worktrees.RegisteredIdentity,
		BeforeCreate: func(root string, repositories []string) error {
			return checkoutsetup.BeforeCreate(root, repositories, checkoutsetup.DefaultHookDependencies(hookExecutable))
		},
		Claim: func(command *cobra.Command, noClaim bool, root, task string) worktreerun.RemoteClaimOutcome {
			return claimRemoteTask(noClaim, root, task, outcomeClaimWriter(command, inv.quiet))
		},
		AfterCreate: func(command *cobra.Command, base string, results []worktrees.CreateResult) {
			markCreatedCheckouts(inv, command, base, results)
		},
	}
}

// newCreateCmd is the root-level alias for `wb worktree create`: `wb create`.
// Starting isolated work is the other half of the agent workflow `wb land`
// (see newLandCmd in worktree_merge.go) closes out, and it had the identical
// discoverability problem: nothing at the top level named it, so it sat one
// noun below where an agent skimming `wb --help` would look first.
//
// It is built from the exact same constructor as `wb worktree create`, so the
// two commands share identical flags, help text, and exit codes by
// construction rather than by two copies staying in sync; only the command
// path they resolve under differs ("wb create" vs "wb worktree create").
func newCreateCmd(inv *invocation) *cobra.Command {
	return newWorktreeCreateCmd(inv)
}

func newWorktreeGuardCmd(inv *invocation) *cobra.Command {
	return cmdworktree.NewGuard(newCLIRuntime(inv), guardExemptingRemoteStore(wbconfig.DefaultPath, worktrees.Guard), console.IsTerminal)
}

// guardExemptingRemoteStore tells guard which checkout is the configured
// `wb remote` git store clone, so the WB managed hooks installed there do not
// refuse WB's own claim and snapshot commits as canonical-clone "local
// changes" (sneat-dev/wb#899). Existing hook installs pick this up with no
// repair, because every hook calls back into `wb worktree guard`.
func guardExemptingRemoteStore(configPath func() string, guard func(context.Context, string, worktrees.GuardOptions) (worktrees.GuardResult, error)) func(context.Context, string, worktrees.GuardOptions) (worktrees.GuardResult, error) {
	return func(ctx context.Context, path string, options worktrees.GuardOptions) (worktrees.GuardResult, error) {
		options.RemoteStoreClone = remoteStoreClonePath(configPath(), options.ProjectsRoot)
		return guard(ctx, path, options)
	}
}

// remoteStoreClonePath is the git remote store's clone path, or "" when no
// git remote store is configured (or the config cannot be read, in which case
// nothing is exempted and the guard keeps its ordinary rule). It is the clone
// that currently is the store: <root>/.wb/remote-store/<owner>/<name> once
// migrated (sneat-dev/wb#901), where no fleet hook is installed any more, and
// the legacy canonical-path clone on a machine not migrated yet.
func remoteStoreClonePath(configPath, projectsRoot string) string {
	cfg, err := remotestate.LoadConfig(configPath)
	if err != nil || cfg.Provider != "git" {
		return ""
	}
	clone, err := remotepublish.ActiveClonePath(projectsRoot, cfg)
	if err != nil {
		return ""
	}
	return clone
}

// newWorktreeSetCmd is the human-facing remedy the admission gate names. It
// deliberately records a prompt rather than setting a bypass flag: the act of
// unblocking a commit is itself the record of who directed it.
func newWorktreeSetCmd(inv *invocation) *cobra.Command {
	return cmdworktree.NewSet(newCLIRuntime(inv), cmdworktree.SetDependencies{Steer: worktrees.LogSteer})
}

func newWorktreeBackfillCmd(inv *invocation) *cobra.Command {
	return cmdworktree.NewBackfill(newCLIRuntime(inv), worktrees.Backfill)
}

func newWorktreeAdoptCmd(inv *invocation) *cobra.Command {
	command := cmdworktree.NewAdopt(newCLIRuntime(inv), worktrees.Adopt, func(command *cobra.Command, apply bool) (func(), error) {
		_, release, err := requireMutationAdmission(command, apply)
		return release, err
	})
	addMutationAdmissionFlags(command)
	return command
}

func newWorktreeListCmd(inv *invocation) *cobra.Command {
	return cmdworktree.NewList(newCLIRuntime(inv), worktrees.ListWithDiagnostics)
}

func newWorktreeSummaryCmd(inv *invocation) *cobra.Command {
	return cmdworktree.NewSummary(newCLIRuntime(inv), worktrees.ListWithDiagnostics)
}

func newWorktreeRenameCmd(inv *invocation) *cobra.Command {
	command := cmdworktree.NewRename(newCLIRuntime(inv), cmdworktree.RenameDependencies{Run: worktrees.Rename, Admit: requireMutationAdmission, AfterApply: func(command *cobra.Command, base string, results []worktrees.RenameResult) {
		markRenamedCheckouts(inv, command, base, results)
	}})
	addMutationAdmissionFlags(command)
	return command
}

func requireOutputFormat(value string, allowed ...string) error {
	return shared.RequireOutputFormat(value, allowed...)
}

func worktreeJournalOperations() cmdworktree.JournalOperations {
	return cmdworktree.JournalOperations{Load: workLogLoad(worktrees.LoadWorkLogView, agentRunBriefs(wbhome.Root)), Show: workLogShow(worktrees.LogShow, agentRunBriefs(wbhome.Root)), Init: worktrees.LogInit, Steer: worktrees.LogSteer, Checkpoint: worktrees.LogCheckpoint, Refresh: worktrees.LogRefresh, Integrate: worktrees.LogIntegrate, Handoff: worktrees.LogHandoff, Recover: worktrees.LogRecover, Finalize: worktrees.LogFinalize, Sync: worktrees.LogSync, Archive: worktrees.LogArchive}
}

// agentRunBriefs finds the agent runs of a projects root's WB home, so `wb
// worktree log` and `log show` report the newest brief a worktree was given,
// including the task of a later `wb agent run` into the existing worktree,
// which no Work Log claim records. Without a WB home there are no runs.
func agentRunBriefs(root func(string) (string, error)) worktrees.RunBriefSource {
	return func(projectsRoot string) func(string) (worktrees.RunBrief, bool, error) {
		home, err := root(projectsRoot)
		if err != nil {
			return nil
		}
		return agents.NewStore(home).LatestWorktreeBrief
	}
}

// workLogShow is `wb worktree log show` consulting those runs. The redacted
// view carries no brief body, so the run's body is dropped.
func workLogShow(show func(context.Context, string, string) (worktrees.WorkLogView, worktrees.LocalWorkLogProjection, error), source worktrees.RunBriefSource) func(context.Context, string, string) (worktrees.WorkLogView, worktrees.LocalWorkLogProjection, error) {
	return func(ctx context.Context, projectsRoot, worktree string) (worktrees.WorkLogView, worktrees.LocalWorkLogProjection, error) {
		view, projection, err := show(ctx, projectsRoot, worktree)
		if err != nil {
			return view, projection, err
		}
		view = worktrees.WithRunBrief(view, source(projectsRoot))
		if view.Brief != nil {
			view.Brief.Body = ""
		}
		return view, projection, nil
	}
}

// workLogLoad is the bare `wb worktree log` loader consulting those runs.
func workLogLoad(load func(context.Context, worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error), source worktrees.RunBriefSource) func(context.Context, worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error) {
	return func(ctx context.Context, options worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error) {
		options.LatestRunBrief = source(options.ProjectsRoot)
		return load(ctx, options)
	}
}

func newWorktreeRepairMissingRegistrationCmd(inv *invocation) *cobra.Command {
	command := cmdworktree.NewRepairMissingRegistration(newCLIRuntime(inv), worktrees.RepairMissingRegistration, func(command *cobra.Command, apply bool) (func(), error) {
		_, release, err := requireMutationAdmission(command, apply)
		return release, err
	})
	addMutationAdmissionFlags(command)
	return command
}
