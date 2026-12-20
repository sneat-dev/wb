package cmdworktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	// CheckOwnership refuses an apply while another machine claims the task
	// or holds a checkout of it. It returns the remote claim generation it
	// observed, which Release must still find before releasing.
	CheckOwnership func(context.Context, string, string) (string, error)
	// Release releases the task's remote claim if it is still the observed
	// generation, and reports a failed release as an error.
	Release func(*cobra.Command, string, string, string) error
	// Machine names this host for the audit record.
	Machine func() (string, error)
}

// discardIncompatibleFlags select another retirement mode or tune one that
// --discard does not run.
var discardIncompatibleFlags = []string{
	"preserve", "saved", "contained-in", "absorbed-by", "superseded-by", "remote", "base",
	"older-than", "report-dir", "message", "repo", "allow-residue", "peer-evidence",
	"require-host", "recover-stages", "recover-terminal-lock", "merge-receipt",
	"resume-interrupted", "parallel", "workers", "verbose",
}

// discardOnlyFlags are valid only with --discard.
var discardOnlyFlags = []string{"confirm", "keep-tag", "plan"}

type discardRequest struct {
	discard, keepTag, apply, jsonShortcut bool
	confirm, plan, format                 string
}

// flagGiven reports a flag the command line named, whatever its value, so
// `--keep-tag=false` or `--filter=` is checked like any other use.
func flagGiven(command *cobra.Command, name string) bool {
	return command.Flags().Changed(name) || command.InheritedFlags().Changed(name)
}

// discardRequested reports whether any --discard flag was given, so a stray
// --confirm, --plan or --keep-tag is refused instead of silently ignored.
func discardRequested(command *cobra.Command) bool {
	if flagGiven(command, "discard") {
		return true
	}
	for _, name := range discardOnlyFlags {
		if flagGiven(command, name) {
			return true
		}
	}
	return false
}

func discardUsageError(command *cobra.Command, args []string, request discardRequest, filter string) string {
	switch {
	case !request.discard:
		return "--confirm, --plan and --keep-tag are valid only with --discard"
	case len(args) != 1:
		return "--discard deletes exactly one task per invocation; name one task"
	case flagGiven(command, "filter") || filter != "":
		return "--discard deletes the task in every repository it holds; --filter cannot narrow it"
	case request.confirm != args[0]:
		return fmt.Sprintf("--discard needs --confirm %s, repeating the exact task name", args[0])
	case request.apply && request.plan == "":
		return "--discard --apply needs --plan with the digest its dry run printed"
	case !request.apply && flagGiven(command, "plan"):
		return "--plan binds an --apply to its dry run; add --apply, or drop --plan to dry-run"
	}
	for _, name := range discardIncompatibleFlags {
		if flagGiven(command, name) {
			return fmt.Sprintf("--discard cannot be combined with --%s", name)
		}
	}
	return ""
}

func runDiscard(command *cobra.Command, runtime shared.Runtime, deps DiscardDependencies, args []string, request discardRequest) error {
	if message := discardUsageError(command, args, request, runtime.Flags().Filter); message != "" {
		return runtime.ExitError(shared.ExitUsage, message)
	}
	format := request.format
	if request.jsonShortcut {
		format = "json"
	}
	if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
		return err
	}
	task, root := args[0], runtime.Flags().ProjectsRoot
	identity, release, err := deps.Admit(command, request.apply)
	if err != nil {
		return err
	}
	defer release()
	options := worktrees.DiscardOptions{ProjectsRoot: root, Task: task, Apply: request.apply, Plan: request.plan, KeepTag: request.keepTag}
	generation := ""
	if request.apply {
		if generation, err = deps.CheckOwnership(command.Context(), root, task); err != nil {
			return runtime.ExitError(shared.ExitFindings, fmt.Sprintf("refuse to discard task %s: %v", task, err))
		}
		machine, err := deps.Machine()
		if err != nil {
			return fmt.Errorf("name this machine for the audit record: %w", err)
		}
		options.Actor = worktrees.DiscardActor{Session: identity.WBSessionID, AgentID: identity.AgentID, Model: identity.Model, Runtime: identity.Runtime, Machine: machine}
		if format == "text" {
			// The evidence apply acts on is printed before anything is deleted.
			options.Announce = func(outcome worktrees.DiscardOutcome) error {
				return printDiscardPlan(command, outcome, "discarding")
			}
		}
	}
	outcome, runErr := deps.Run(command.Context(), options)
	if err := printDiscard(command, outcome, request, format, runErr); err != nil {
		return err
	}
	var refused *worktrees.DiscardRefusedError
	var planErr *worktrees.DiscardPlanError
	switch {
	case errors.As(runErr, &planErr):
		return runtime.ExitError(shared.ExitUsage, runErr.Error())
	case errors.As(runErr, &refused):
		return runtime.ExitError(shared.ExitFindings, runErr.Error())
	case runErr != nil:
		return runErr
	}
	if outcome.Completed {
		if err := deps.Release(command, root, task, generation); err != nil {
			return runtime.ExitError(shared.ExitFindings, fmt.Sprintf("task %s was discarded, but its remote claim was not released: %v", task, err))
		}
	}
	return nil
}

func printDiscard(command *cobra.Command, outcome worktrees.DiscardOutcome, request discardRequest, format string, runErr error) error {
	apply := request.apply
	if format == "json" {
		encoder := json.NewEncoder(command.OutOrStdout())
		encoder.SetIndent("", "  ")
		return encoder.Encode(outcome)
	}
	switch {
	case outcome.AlreadyDiscarded:
		_, err := fmt.Fprintf(command.OutOrStdout(), "task %s was already discarded: its completion record exists and nothing is left to delete\n", outcome.Task)
		return err
	case outcome.Applied:
		return printDiscardResult(command, outcome, runErr)
	case !apply && runErr == nil:
		if err := printDiscardPlan(command, outcome, "would discard"); err != nil {
			return err
		}
		if outcome.Finishing {
			if _, err := fmt.Fprintln(command.OutOrStdout(), "every repository was already discarded and sealed; only the completion record is missing"); err != nil {
				return err
			}
		}
		keepTag := ""
		if request.keepTag {
			keepTag = " --keep-tag"
		}
		_, err := fmt.Fprintf(command.OutOrStdout(), "plan: %s\nto discard, run: wb worktree retire %s --discard --confirm %s%s --plan %s --apply\n", outcome.Plan, outcome.Task, outcome.Task, keepTag, outcome.Plan)
		return err
	case len(outcome.Repositories) != 0:
		// A refusal prints the evidence that refused it; nothing was deleted.
		return printDiscardPlan(command, outcome, "refused to discard")
	}
	return nil
}

// printDiscardPlan prints the evidence a discard binds.
func printDiscardPlan(command *cobra.Command, outcome worktrees.DiscardOutcome, verb string) error {
	out := &stickyWriter{out: command.OutOrStdout()}
	out.printf("%s task %s (%s)\n", verb, outcome.Task, outcome.Reason)
	for _, evidence := range outcome.Repositories {
		printDiscardEvidence(out, evidence)
	}
	return out.err
}

func printDiscardResult(command *cobra.Command, outcome worktrees.DiscardOutcome, runErr error) error {
	out := &stickyWriter{out: command.OutOrStdout()}
	if outcome.Completed {
		out.printf("discarded task %s (%s)\n", outcome.Task, outcome.Reason)
	} else {
		out.printf("discard of task %s stopped part-way (%v); dry-run again to see what is left, then apply its new plan\n", outcome.Task, runErr)
	}
	for _, evidence := range outcome.Repositories {
		out.printf("%s: remote branch deleted: %t, checkout removed: %t, local branch deleted: %t, Work Log sealed: %t\n",
			evidence.Repository, evidence.RemoteDeleted, evidence.WorktreeGone, evidence.BranchDeleted, evidence.Sealed)
		if evidence.AuditPath != "" {
			out.printf("  audit: %s\n", evidence.AuditPath)
		}
		if evidence.TagRef != "" && evidence.TagPushed {
			out.printf("  retired tag: %s\n", evidence.TagRef)
		}
	}
	if outcome.ReportPath != "" {
		out.printf("report: %s\n", outcome.ReportPath)
	}
	return out.err
}

func printDiscardEvidence(out *stickyWriter, evidence worktrees.DiscardEvidence) {
	out.printf("%s %s\n", evidence.Repository, evidence.Worktree)
	out.printf("  branch %s at %s\n", firstNonEmpty(evidence.Branch, "(detached)"), evidence.HeadSHA)
	if evidence.CheckoutGone {
		out.printf("  checkout already removed by an interrupted discard; local branch: %s\n", firstNonEmpty(evidence.LocalBranchSHA, "deleted"))
	}
	if evidence.Refusal != "" {
		out.printf("  refused: %s\n", evidence.Refusal)
		return
	}
	if evidence.BaseSHA != "" {
		out.printf("  commits not in origin/%s (%s): %d\n", evidence.Base, evidence.BaseSHA, evidence.UnmergedCommits)
	}
	out.printf("  squash containment in origin/%s: %s\n", evidence.Base, evidence.Containment)
	if !evidence.CheckoutGone {
		out.printf("  dirty files: %d%s\n", evidence.DirtyCount, discardNameList(evidence.DirtyCount, evidence.DirtyFiles))
		out.printf("  ignored files: %d%s\n", evidence.IgnoredCount, discardNameList(evidence.IgnoredCount, evidence.IgnoredFiles))
	}
	if evidence.Branch != "" {
		out.printf("  remote: %s\n", evidence.RemoteURL)
		out.printf("  remote branch: %s\n", discardRemoteLine(evidence))
		out.printf("  open pull requests: %s\n", discardPullRequestLine(evidence.OpenPullRequests))
	}
	if evidence.WorkLogClaim != "" {
		out.printf("  Work Log claim: %s\n", evidence.WorkLogClaim)
	}
	if evidence.LockNote != "" {
		out.printf("  note: %s\n", evidence.LockNote)
	}
	if evidence.TagRef != "" {
		state := "will push"
		if evidence.TagPushed {
			state = "already pushed"
		}
		out.printf("  retired tag: %s (%s)\n", evidence.TagRef, state)
	}
}

func discardNameList(count int, names []string) string {
	if count == 0 {
		return ""
	}
	more := ""
	if hidden := count - len(names); hidden > 0 {
		more = fmt.Sprintf(", and %d more", hidden)
	}
	return " (" + strings.Join(names, ", ") + more + ")"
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

// DefaultDiscardMachine names this host for the audit record.
func DefaultDiscardMachine() (string, error) { return os.Hostname() }
