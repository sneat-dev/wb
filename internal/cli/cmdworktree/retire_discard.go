package cmdworktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

// DiscardDependencies drive `wb worktree retire <task> --discard`, the
// founder's deletion of unmerged work.
type DiscardDependencies struct {
	Run   func(context.Context, worktrees.DiscardOptions) (worktrees.DiscardOutcome, error)
	Admit func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error)
	// Release releases the task's remote claim and reports a leak.
	Release func(*cobra.Command, string, string) bool
}

// discardIncompatibleFlags select another retirement mode or tune one that
// --discard does not run.
var discardIncompatibleFlags = []string{
	"preserve", "saved", "contained-in", "absorbed-by", "superseded-by", "remote", "base",
	"older-than", "report-dir", "message", "repo", "allow-residue", "peer-evidence",
	"require-host", "recover-stages", "recover-terminal-lock", "merge-receipt",
	"resume-interrupted", "parallel", "workers", "verbose",
}

type discardRequest struct {
	discard, keepTag, apply, jsonShortcut bool
	confirm, format                       string
}

// discardRequested reports whether any --discard flag was given, so a stray
// --confirm or --keep-tag is refused instead of silently ignored.
func discardRequested(command *cobra.Command, request discardRequest) bool {
	return request.discard || request.keepTag || command.Flags().Changed("confirm")
}

func runDiscard(command *cobra.Command, runtime shared.Runtime, deps DiscardDependencies, args []string, request discardRequest) error {
	usage := func(format string, values ...any) error {
		return runtime.ExitError(shared.ExitUsage, fmt.Sprintf(format, values...))
	}
	if !request.discard {
		return usage("--confirm and --keep-tag are valid only with --discard")
	}
	if len(args) != 1 {
		return usage("--discard deletes exactly one task per invocation; name one task")
	}
	for _, name := range discardIncompatibleFlags {
		if command.Flags().Changed(name) {
			return usage("--discard cannot be combined with --%s", name)
		}
	}
	flags := runtime.Flags()
	if flags.Filter != "" {
		return usage("--discard deletes the task in every repository it holds; --filter cannot narrow it")
	}
	if request.confirm != args[0] {
		return usage("--discard needs --confirm %s, repeating the exact task name", args[0])
	}
	format := request.format
	if request.jsonShortcut {
		format = "json"
	}
	if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
		return err
	}
	_, release, err := deps.Admit(command, request.apply)
	if err != nil {
		return err
	}
	defer release()
	outcome, runErr := deps.Run(command.Context(), worktrees.DiscardOptions{
		ProjectsRoot: flags.ProjectsRoot, Task: args[0], Apply: request.apply, KeepTag: request.keepTag,
	})
	if err := printDiscard(command, outcome, request.apply, format); err != nil {
		return err
	}
	var refused *worktrees.DiscardRefusedError
	if errors.As(runErr, &refused) {
		return runtime.ExitError(shared.ExitFindings, runErr.Error())
	}
	if runErr != nil {
		return runErr
	}
	if request.apply && deps.Release(command, flags.ProjectsRoot, args[0]) {
		return fmt.Errorf("task %q was discarded but its remote claim release failed (see wb#321)", args[0])
	}
	return nil
}

func printDiscard(command *cobra.Command, outcome worktrees.DiscardOutcome, apply bool, format string) error {
	if format == "json" {
		encoder := json.NewEncoder(command.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(outcome)
	}
	out := &stickyWriter{out: command.OutOrStdout()}
	switch {
	case outcome.AlreadyDiscarded:
		out.printf("task %s was already discarded: nothing is left to delete\n", outcome.Task)
	case outcome.Applied:
		out.printf("discarded task %s (%s)\n", outcome.Task, outcome.Reason)
	case apply:
		out.printf("discard of task %s did not finish; rerun the same command to resume\n", outcome.Task)
	default:
		out.printf("would discard task %s (%s); nothing is deleted without --apply\n", outcome.Task, outcome.Reason)
	}
	for _, evidence := range outcome.Repositories {
		printDiscardEvidence(out, evidence)
	}
	if outcome.ReportPath != "" {
		out.printf("report: %s\n", outcome.ReportPath)
	}
	return out.err
}

func printDiscardEvidence(out *stickyWriter, evidence worktrees.DiscardEvidence) {
	out.printf("%s %s\n", evidence.Repository, evidence.Worktree)
	if evidence.Resuming {
		out.printf("  resuming: the checkout is gone; the durable cleanup backlog finishes the branch deletion\n")
		printDiscardApplied(out, evidence)
		return
	}
	out.printf("  branch %s at %s\n", firstNonEmpty(evidence.Branch, "(detached)"), evidence.HeadSHA)
	if evidence.Containment != "" {
		printDiscardFacts(out, evidence)
	}
	if evidence.Refusal != "" {
		out.printf("  refused: %s\n", evidence.Refusal)
	}
	if evidence.AuditPath != "" {
		out.printf("  audit: %s\n", evidence.AuditPath)
	}
	printDiscardApplied(out, evidence)
}

// printDiscardFacts prints the evidence gathered for an eligible checkout.
func printDiscardFacts(out *stickyWriter, evidence worktrees.DiscardEvidence) {
	if evidence.BaseSHA != "" {
		out.printf("  commits not in origin/%s (%s): %d\n", evidence.Base, evidence.BaseSHA, evidence.UnmergedCommits)
	}
	out.printf("  squash containment in origin/%s: %s\n", evidence.Base, evidence.Containment)
	out.printf("  dirty files: %d%s\n", evidence.DirtyCount, discardDirtyList(evidence))
	if evidence.Branch != "" {
		out.printf("  remote branch: %s\n", discardRemoteLine(evidence))
		out.printf("  open pull requests: %s\n", discardPullRequestLine(evidence.OpenPullRequests))
	}
	if evidence.TagRef != "" {
		state := "will push"
		if evidence.TagPushed {
			state = "pushed"
		}
		out.printf("  retired tag: %s (%s)\n", evidence.TagRef, state)
	}
}

func printDiscardApplied(out *stickyWriter, evidence worktrees.DiscardEvidence) {
	if evidence.Applied || evidence.WorktreeGone && !evidence.Resuming {
		out.printf("  checkout removed: %t, local branch deleted: %t, remote branch deleted: %t\n",
			evidence.WorktreeGone, evidence.BranchDeleted, evidence.RemoteDeleted)
	}
}

func discardDirtyList(evidence worktrees.DiscardEvidence) string {
	if evidence.DirtyCount == 0 {
		return ""
	}
	more := ""
	if hidden := evidence.DirtyCount - len(evidence.DirtyFiles); hidden > 0 {
		more = fmt.Sprintf(", and %d more", hidden)
	}
	return " (" + strings.Join(evidence.DirtyFiles, ", ") + more + ")"
}

func discardRemoteLine(evidence worktrees.DiscardEvidence) string {
	if evidence.RemoteSHA == "" {
		return "origin/" + evidence.Branch + " does not exist"
	}
	return fmt.Sprintf("origin/%s at %s (deleted under an exact lease on this SHA)", evidence.Branch, evidence.RemoteSHA)
}

func discardPullRequestLine(numbers []int) string {
	if len(numbers) == 0 {
		return "none"
	}
	labels := make([]string, len(numbers))
	for index, number := range numbers {
		labels[index] = fmt.Sprintf("#%d", number)
	}
	return strings.Join(labels, ", ")
}
