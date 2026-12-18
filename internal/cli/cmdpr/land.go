package cmdpr

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/orchestrate"
	"github.com/sneat-dev/wb/internal/prselector"
	"github.com/spf13/cobra"
)

func NewUpdate(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var format string
	command := &cobra.Command{
		Use:   "update <owner/repository#number>",
		Short: "Merge a PR target into its head without landing the PR",
		Long: `Bring one open pull request's head up to date with its target through
GitHub update-branch, pinned to the observed head SHA. WB verifies the new
merge and writes an exact-SHA receipt. A clean matching WB-managed local
worktree is fast-forwarded; an unmanaged, dirty, or diverged checkout is left
untouched and reported. This command never waits for CI, arms auto-merge,
merges the pull request into its target, or cleans up the worktree.`,
		Example: "wb pr update sneat-dev/wb#773 --format json",
		Args:    cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			repository, number, err := prselector.Parse(args[0])
			if err != nil {
				return runtime.ExitError(shared.ExitUsage, err.Error())
			}
			result, updateErr := deps.Update(command.Context(), orchestrate.PullRequestUpdateOptions{
				Repository: repository, PullRequest: number, ProjectsRoot: runtime.Flags().ProjectsRoot,
			})
			if result.ReceiptPath != "" {
				if format == "json" {
					encoder := json.NewEncoder(command.OutOrStdout())
					encoder.SetIndent("", "  ")
					if err := encoder.Encode(result); err != nil {
						return err
					}
				} else if _, err := fmt.Fprintf(command.OutOrStdout(), "PR %s#%s: %s; %s -> %s; target %s -> %s; local: %s; receipt: %s\n",
					result.Repository, result.PullRequest, result.Status, result.BeforeSHA, result.AfterSHA,
					result.TargetBeforeSHA, result.TargetCurrentSHA, result.LocalSync, result.ReceiptPath); err != nil {
					return err
				}
			}
			if updateErr != nil {
				return runtime.ExitError(shared.ExitFindings, updateErr.Error())
			}
			if strings.HasSuffix(result.Status, "_partial") || result.Status == "unverified" {
				return runtime.ExitError(shared.ExitFindings, "PR target freshness or local sync needs attention; see receipt")
			}
			return nil
		},
	}
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	discovery(command, "update pull request pr sync target into feature branch without landing")
	return command
}

func NewLand(runtime shared.Runtime, deps Dependencies) *cobra.Command {
	var format, approvedBy, subject, reason, laneReason, mergeMethod, reviewComment, reviewCommentFile, waiveReason, waiveBaseline, sourceWorktree string
	var keepCommits, waiveChecks, waiveAggregates []string
	var keep, allowUnfenced, nonInteractive, takeOverLane bool
	var pollInterval, totalTimeout time.Duration
	var noUpdateBranch, noAutoMerge, requeue bool
	command := &cobra.Command{
		Use:   "land <owner/repository#number>",
		Short: "Verify, land, and tidy up after one pull request",
		Long: `Land one pull request and leave nothing behind.

This replaces the sequence an operator or an agent otherwise runs by hand —
view the pull request, poll its checks until they settle, merge it, verify the
merge reached the base, delete the branch, retire the worktree — with one verb
that performs and verifies all of it. Every one of those steps is a place the
hand-run sequence goes wrong, and one of them is measured: the merge stage of
'wb worktree merge' broke on the installed gh, so operators used raw
'gh pr merge', and the opt-in cleanup that should have retired the worktree
never ran. Sixty abandoned checkouts followed.

Every GitHub call goes through 'gh api' with an endpoint, and pagination
follows GitHub's own link header, so nothing here needs a newer gh than the one
installed.

CLEANUP IS THE DEFAULT. The task's worktree is retired and its claim released
unless --keep is passed. An opt-in cleanup is a cleanup that does not happen.

MERGE COMMIT IS THE DEFAULT. It keeps the reviewed commits and records the pull
request boundary without rewriting either. Use --merge-method squash when one
aggregated commit is intentional; WB then builds its subject and body from the
pull request and source commits rather than accepting an accidental first
commit message. Explicit --merge-method rebase remains available.

--keep-commits <sha>[,<sha>...] is the explicit squash hybrid and therefore
requires --merge-method squash plus --reason "<text>". wb rebuilds the branch so
those commits land as their own commits, in order, with the rest squashed into
one aggregated commit that records the reason. Each kept commit must build on
its own; one that does not is refused, naming a smaller set, because a commit
that does not build is not a place anyone can bisect to. The rewrite is
published only if its content equals the approved head's (or a clean merge of
the base into it); a mechanical bump, which needs no review, refuses
--keep-commits. A rewritten head whose checks are not green needs a fresh
review of that new head.

WAIT, THEN MERGE. wb never arms GitHub auto-merge. It waits for the required
checks itself and then merges with the head SHA as a lease, so the merge
happens only if the head is still the one the review covers (the Reviewed-Head,
or WB's own proven update-branch merge of it). A review file or comment URL
must name a Reviewed-Head: one naming none refuses review-unbound, and a binding
WB cannot prove (no local checkout to check the update merges, or a failed
GitHub read) refuses review-unverified. A head adopted mid-landing is
classified again from its complete diff, bound to that head: a listing that
cannot be read, is incomplete, or names another commit refuses
review-unverified, and anything but a mechanical dependency bump there
(application code, or a bot's workflow-pin or fixture bump after wb's own
update merge) needs a review. A push during the wait, a red check, a conflicting update, or a head
the review no longer covers refuses and merges nothing. The wait blocks until
the checks settle or --timeout (default 45m) runs out; run it in the
background when CI takes longer than the harness's foreground limit. When the
budget runs out wb arms nothing and merges nothing: run the printed resume
command (after a --keep-commits rewrite there is none: the new head needs a
fresh review). An auto-merge wb armed
earlier (enabled by the account wb acts as) is turned off; anyone else's is
reported and left as it is, and can still merge without wb. --no-auto-merge is deprecated and has no
effect.

BEHIND IS NOT A REFUSAL. On a target that requires branches to be up to date, a
candidate behind the target is brought up to date through GitHub's
update-branch (with the observed head as a compare-and-swap), and the checks are
waited on again, inside one --timeout budget. A target that moves again while
the checks run is caught up again. An update changes the head, so the review
must cover the new one: WB accepts its own proven update-branch merge of the
reviewed head and nothing else. A conflicting update refuses with
update-branch-conflict. --no-update-branch refuses a behind candidate instead.

MERGE QUEUE TARGETS ARE ENQUEUED, NEVER MERGED. When the target's active rules
include a merge_queue rule, wb waits for the pull request's own required checks
(a candidate behind the target needs no update-branch), then adds it to the
queue with GitHub's enqueuePullRequest pinned to the observed head, and watches
until the queue merges it, removes it, or the --timeout budget runs out. It
never arms auto-merge and never calls a merge endpoint, even when the caller is
a ruleset bypass actor who could merge around the queue. The queue merges with
its own method and message, so a conflicting --merge-method, --subject or
--keep-commits is refused (merge-queue-option-conflict). A failed merge group
reports merge-group-failed, any other removal merge-queue-dequeued, and a
still-queued pull request merge-queue-pending with a resume command; re-running
it finds the pull request already queued and does not enqueue it again. A head
the queue already removed is reported, not re-enqueued, unless --requeue is
passed or a new head was pushed since the removal.

REVIEW. A mechanical dependency bump — a diff touching only go.mod, go.sum,
package.json dependency fields, pnpm-lock.yaml, pnpm-workspace.yaml — lands on
its batch verification with no review ledger entry. The classification is made from the diff,
never from the title, author or labels: a bot-titled bump that
also edits a source file is not mechanical, and is refused without
--approved-by <review-file-or-comment-url>.

LANDING LANE. Only one live WB session may drive 'wb pr land' or
'wb worktree merge' toward a given (repository, target) at a time. A
different live session already landing here is refused, naming that session,
its pid, and the receipt it is driving; ask it to hand off with
'wb session recall <id>', or force the issue with
--take-over-lane --lane-reason "<text>" (the reason is recorded on the lane
and the receipt). A session whose registry entry is gone is taken over
automatically with a printed note; a live session is never taken over
implicitly, no matter how old its heartbeat looks.

WAIVING CHECKS ALREADY FAILING ON TARGET. When a check fails or was cancelled
on the candidate, is not required by the target branch's server-enforced policy,
and fails with the exact same conclusion on the target branch's current tip,
it may be waived with --waive-check <name> (repeatable) and a mandatory
--waive-reason "<text>". Both the check and the target branch tip SHA are
verified authoritatively before landing, and recorded on the receipt. A waived
check still running is waited for, never judged (waived-check-pending). When
the target tip has no concluded run of it, WB names the nearest first-parent
ancestor (within 20 commits) that failed the same way; pass it as
--waive-baseline <sha>. --waive-aggregate <name> waives an aggregator job whose
needs: are all green or waived. A required check is never waived. A target with
no server-enforced required checks accepts waivers only with --allow-unfenced,
and WB merges after the verdict.

PROMOTION PULL REQUESTS. A pull request opened by wb integration promote (its
body carries the promotion marker) lands only with --approved-by naming a
review comment on it whose Reviewed-Head is its current head, from an identity
that is not yours and made none of its lane merges, after every merge on its
first-parent history is proved to bring in a still-reviewed lane commit or
target history. It never updates the branch server-side or arms auto-merge,
and otherwise follows the repository's merge policy. A pull request without
the marker whose commits include a WB lane merge is refused.

LONG-LIVED HEAD BRANCHES ARE KEPT. After landing, wb retires the head branch
and its worktrees unless the branch is long-lived: a promotion's integration
branch, a branch whose commits carry WB lane or refresh merges, or one that any
pull request has ever targeted. This holds when resuming an already-merged
pull request too, and a read that cannot decide keeps the branch. The receipt
names why (head_retained).

Exit codes: 0 landed, 1 the work is not ready (checks red or pending, landing
unverified), 2 a guard refused, 3 landed but the follow-up (canonical sync, branch
retirement, cleanup) did not finish: the change is on the base branch, and the
output names the exact command that finishes it.`,
		Example: `# Land a green dependency bump, retiring its worktree
wb pr land sneat-co/sneat-go#1041

# Land a reviewed change
wb pr land sneat-co/sneat-go#1041 --approved-by review-sneat-go-1041.md

# Keep one commit in its own place in the history
wb pr land sneat-co/sneat-go#1041 --approved-by review.md \
  --merge-method squash --keep-commits 4f2a1c9 \
  --reason "the migration must be revertable on its own"

# Land past a non-required check that also fails on the target branch tip
wb pr land specscore/specscore#63 --waive-check "Workers Builds: specscore-md" \
  --waive-reason "Cloudflare build fails on target tip and is not required by main"

# Machine-readable envelope
wb pr land sneat-co/sneat-go#1041 --format json`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			if len(splitCommaSeparated(keepCommits)) > 0 && (!command.Flags().Changed("merge-method") || mergeMethod != "squash") {
				return runtime.ExitError(shared.ExitUsage, "--keep-commits requires explicit --merge-method squash")
			}
			if takeOverLane && strings.TrimSpace(laneReason) == "" {
				return runtime.ExitError(shared.ExitUsage, "--take-over-lane requires --lane-reason <text>")
			}
			if strings.TrimSpace(reviewComment) != "" && strings.TrimSpace(reviewCommentFile) != "" {
				return runtime.ExitError(shared.ExitUsage, "--review-comment and --review-comment-file are mutually exclusive")
			}
			if problem := waiverFlagProblem(waiveChecks, waiveAggregates, waiveBaseline, waiveReason); problem != "" {
				return runtime.ExitError(shared.ExitUsage, problem)
			}
			repository, number, err := prselector.Parse(args[0])
			if err != nil {
				return runtime.ExitError(shared.ExitUsage, err.Error())
			}
			// Quiet implies non-interactive: no terminal UI, and no savings footer.
			effectiveNonInteractive := nonInteractive || runtime.Flags().Quiet
			progress := landingProgress(runtime, deps, command, effectiveNonInteractive)
			progress.Start(repository, number, "", "")
			// Land resolves the authoritative PR head before checking its source
			// worktrees. Other branches of this repository are independent work.
			if command.Flags().Changed("no-auto-merge") {
				if _, err := fmt.Fprintln(command.ErrOrStderr(), "wb pr land: --no-auto-merge is deprecated and has no effect; wb pr land never arms GitHub auto-merge"); err != nil {
					return err
				}
			}
			events, streamName := deps.Events(runtime.Flags().ProjectsRoot, repository)
			result, err := deps.Land(command.Context(), orchestrate.PullRequestLandOptions{
				Repository:          repository,
				PullRequest:         number,
				ProjectsRoot:        runtime.Flags().ProjectsRoot,
				Keep:                keep,
				SourceWorktree:      sourceWorktree,
				ApprovedBy:          approvedBy,
				ReviewComment:       reviewComment,
				ReviewCommentFile:   reviewCommentFile,
				MergeMethod:         mergeMethod,
				MergeMethodExplicit: command.Flags().Changed("merge-method"),
				Subject:             subject,
				KeepCommits:         splitCommaSeparated(keepCommits),
				Reason:              reason,
				AllowUnfenced:       allowUnfenced,
				WaiveChecks:         splitCommaSeparated(waiveChecks),
				WaiveReason:         waiveReason,
				WaiveBaseline:       waiveBaseline,
				WaiveAggregates:     splitCommaSeparated(waiveAggregates),
				Slice:               totalTimeout,
				NoUpdateBranch:      noUpdateBranch,
				NoAutoMerge:         noAutoMerge,
				Requeue:             requeue,
				CheckPollInterval:   pollInterval,
				Progress:            progress.Report,
				OperationProgress:   progress.OperationReporter("pr land"),
				Events:              events,
				Stream:              streamName,
				Lane:                deps.Lane(runtime.Flags().ProjectsRoot, "wb pr land", laneReason, takeOverLane),
				CheckoutUpdated:     deps.CheckoutUpdated(command.ErrOrStderr()),
			})
			if err != nil {
				progress.Fail(err)
				return err
			}
			progress.FinishOperation("pr land: " + string(result.Outcome))
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				if err := encoder.Encode(result); err != nil {
					return err
				}
			} else if err := printPullRequestLand(command, result); err != nil {
				return err
			}
			// The savings footer is an interactive courtesy: under
			// --non-interactive or --quiet the same figures are in the
			// envelope, and a script must not have to strip prose to read them.
			if format == "text" && !effectiveNonInteractive && deps.IsTerminal(command.OutOrStdout()) {
				if _, err := fmt.Fprintln(command.OutOrStdout(), result.FooterLine()); err != nil {
					return err
				}
			}
			switch result.ExitCode() {
			case 0:
				return nil
			case shared.ExitUsage:
				return runtime.ExitError(shared.ExitUsage, result.Reason+"; resolve with: "+result.SanctionedCommand)
			case 3:
				return runtime.ExitError(3, result.Reason+"; resume with: "+result.ResumeCommand)
			default:
				return runtime.ExitError(shared.ExitFindings, result.Reason)
			}
		},
	}
	command.Flags().StringVar(&sourceWorktree, "source-worktree", "", "exact registered producer to reconcile for an already merged PR; preserves its local custody identity")
	command.Flags().BoolVar(&keep, "keep", false, "retain the task's worktree and claim instead of retiring them")
	command.Flags().StringVar(&approvedBy, "approved-by", "", "the recorded review that authorized a non-mechanical change: a review file, a comment URL, \"ci\", or a reviewer identity {model}[@{harness}[@{session}]] (needs --review-comment/--review-comment-file)")
	command.Flags().StringVar(&reviewComment, "review-comment", "", "the review text; required with a reviewer-identity --approved-by; mutually exclusive with --review-comment-file")
	command.Flags().StringVar(&reviewCommentFile, "review-comment-file", "", "path to the review text; required with a reviewer-identity --approved-by; mutually exclusive with --review-comment")
	command.Flags().StringVar(&subject, "subject", "", "override the squash commit subject; used with --merge-method squash")
	command.Flags().StringSliceVar(&keepCommits, "keep-commits", nil, "source commits that must land separately; requires explicit --merge-method squash and --reason")
	command.Flags().StringVar(&reason, "reason", "", "why the kept commits stand alone; required with --keep-commits")
	command.Flags().StringVar(&mergeMethod, "merge-method", "merge", "merge (default), squash, or rebase")
	command.Flags().BoolVar(&noUpdateBranch, "no-update-branch", false, "refuse a candidate that is behind the target instead of bringing it up to date")
	command.Flags().BoolVar(&noAutoMerge, "no-auto-merge", false, "deprecated, no effect: wb pr land never arms GitHub auto-merge")
	// Hidden rather than cobra-deprecated: cobra writes its deprecation
	// note to stdout, which would corrupt --format json. The note goes to
	// stderr instead, before the landing starts.
	_ = command.Flags().MarkHidden("no-auto-merge")
	command.Flags().BoolVar(&requeue, "requeue", false, "on a merge-queue target, enqueue again a head the queue already removed")
	command.Flags().BoolVar(&allowUnfenced, "allow-unfenced", false, "land on observed checks where the target has no server-enforced strict up-to-date policy")
	command.Flags().StringSliceVar(&waiveChecks, "waive-check", nil, "GitHub check name whose failure to waive when it is not required by target policy and fails on target tip with the same conclusion (repeatable)")
	command.Flags().StringVar(&waiveReason, "waive-reason", "", "why the waived checks are safe to ignore; required with --waive-check")
	command.Flags().StringVar(&waiveBaseline, "waive-baseline", "", "first-parent ancestor of the target tip (within 20 commits) to judge waived checks against when the tip has no concluded run of them")
	command.Flags().StringSliceVar(&waiveAggregates, "waive-aggregate", nil, "aggregator check to waive when every input in its workflow job's needs: passed or is waived (repeatable)")
	command.Flags().DurationVar(&pollInterval, "poll-interval", githubchecks.DefaultCheckPollInterval, "interval between check observations")
	command.Flags().DurationVar(&totalTimeout, "timeout", shared.DefaultPRLandTimeout, "total wait budget for the checks; when it runs out WB stops waiting and makes no merge write of its own (WB uses bounded resumable CI observation slices internally)")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	command.Flags().BoolVar(&nonInteractive, "non-interactive", false, "never use a terminal UI, and suppress the savings footer")
	command.Flags().BoolVar(&takeOverLane, "take-over-lane", false, "override a refused landing lane held by a different WB session; requires --lane-reason <text>, which is recorded on the lane and the receipt")
	command.Flags().StringVar(&laneReason, "lane-reason", "", "required with --take-over-lane: why a landing lane held by a different session is being taken over")
	discovery(command, "land merge pull request pr squash aggregate keep commits cleanup worktree claim checks green approve review bump take over lane")
	quietVerb(command)
	return landingGuard(command)
}

func splitCommaSeparated(values []string) []string {
	split := make([]string, 0, len(values))
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				split = append(split, trimmed)
			}
		}
	}
	return split
}

func printPullRequestLand(command *cobra.Command, result orchestrate.PullRequestLandResult) error {
	out := command.OutOrStdout()
	classification := "needs review"
	if result.Mechanical {
		classification = "mechanical bump"
	}
	if _, err := fmt.Fprintf(out, "%s#%d %s (%s)\n", result.Repository, result.PullRequest, result.Title, classification); err != nil {
		return err
	}
	switch result.Outcome {
	case orchestrate.LandSuccess:
		if _, err := fmt.Fprintf(out, "landed %s on %s\n", shortSHAForDisplay(result.MergeSHA), result.BaseRef); err != nil {
			return err
		}
		if result.BranchDeleted {
			if _, err := fmt.Fprintf(out, "retired origin/%s\n", result.HeadRef); err != nil {
				return err
			}
		}
		for _, task := range result.CleanedTasks {
			if _, err := fmt.Fprintf(out, "retired worktree for task %s\n", task); err != nil {
				return err
			}
		}
		for _, judged := range result.LaneCleanup {
			if _, err := fmt.Fprintln(out, judged.Line()); err != nil {
				return err
			}
		}
		if result.Kept {
			if _, err := fmt.Fprintln(out, "kept the worktree (--keep)"); err != nil {
				return err
			}
		}
		if result.Reviewer != "" {
			if _, err := fmt.Fprintf(out, "reviewer: %s (head %s)\n", result.Reviewer, shortSHAForDisplay(result.ReviewedHeadSHA)); err != nil {
				return err
			}
		}
		if result.Evidence["review"] != "" {
			if _, err := fmt.Fprintf(out, "finding: %s\n", result.Evidence["review"]); err != nil {
				return err
			}
		}
		if len(result.Closes) > 0 || result.Evidence["closes"] != "" {
			if _, err := fmt.Fprintf(out, "%s\n", result.Evidence["closes"]); err != nil {
				return err
			}
		}
		for _, commit := range result.Commits {
			if !commit.Kept {
				continue
			}
			if _, err := fmt.Fprintf(out, "kept commit %s %s\n", shortSHAForDisplay(commit.SourceSHA), commit.Subject); err != nil {
				return err
			}
		}
		for _, waived := range result.WaivedChecks {
			if _, err := fmt.Fprintf(out, "waived check %q (conclusion %q, target SHA %s%s): %s\n", waived.Name, waived.Conclusion, shortSHAForDisplay(waived.TargetSHA), waivedCheckBasis(waived), waived.Reason); err != nil {
				return err
			}
		}
		if result.Umbrella != "" {
			if _, err := fmt.Fprintf(out, "umbrella: %s\n", result.Umbrella); err != nil {
				return err
			}
		}
	default:
		if _, err := fmt.Fprintf(out, "%s: %s\n", result.Outcome, result.Reason); err != nil {
			return err
		}
		if result.RefusalCode != "" {
			if _, err := fmt.Fprintf(out, "refusal: %s\n", result.RefusalCode); err != nil {
				return err
			}
		}
		if result.SanctionedCommand != "" {
			if _, err := fmt.Fprintf(out, "resolve with: %s\n", result.SanctionedCommand); err != nil {
				return err
			}
		}
		if result.ResumeCommand != "" {
			if _, err := fmt.Fprintf(out, "resume with: %s\n", result.ResumeCommand); err != nil {
				return err
			}
		}
	}
	// An auto-merge that was on when the run started is reported on every
	// outcome: wb pr land does not rely on it, and one someone else enabled
	// can still merge without wb.
	if note := result.Evidence["auto_merge"]; note != "" {
		if _, err := fmt.Fprintf(out, "auto-merge: %s\n", note); err != nil {
			return err
		}
	}
	return nil
}

func shortSHAForDisplay(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// waiveBaselinePattern is the commit SHA shape --waive-baseline accepts.
var waiveBaselinePattern = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

// waiverFlagProblem validates the waiver flags `wb pr land` and `wb pr create
// --land` share, returning the usage error or "".
func waiverFlagProblem(waiveChecks, waiveAggregates []string, waiveBaseline, waiveReason string) string {
	checks, aggregates := splitCommaSeparated(waiveChecks), splitCommaSeparated(waiveAggregates)
	waivers := len(checks) + len(aggregates)
	switch {
	case waivers > 0 && strings.TrimSpace(waiveReason) == "":
		return "--waive-check requires a non-empty --waive-reason (as does --waive-aggregate)"
	case strings.TrimSpace(waiveReason) != "" && waivers == 0:
		return "--waive-reason was given without any --waive-check"
	case strings.TrimSpace(waiveBaseline) != "" && len(checks) == 0:
		return "--waive-baseline requires --waive-check"
	case strings.TrimSpace(waiveBaseline) != "" && !waiveBaselinePattern.MatchString(strings.TrimSpace(waiveBaseline)):
		return "--waive-baseline must be a 7-40 character hex commit SHA"
	}
	if duplicate := orchestrate.DuplicateWaiver(checks, aggregates); duplicate != "" {
		return fmt.Sprintf("check %q is named more than once across --waive-check and --waive-aggregate", duplicate)
	}
	return ""
}

// waivedCheckBasis names what a waiver was judged on beyond the target tip.
func waivedCheckBasis(waived orchestrate.WaivedCheck) string {
	switch {
	case waived.WaivedBy != "":
		return ", waived by " + waived.WaivedBy + " of " + strings.Join(waived.Inputs, ", ")
	case waived.BaselineSHA != "" && !waived.BaselineIsTip:
		return ", baseline " + shortSHAForDisplay(waived.BaselineSHA)
	default:
		return ""
	}
}
