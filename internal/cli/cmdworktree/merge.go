package cmdworktree

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/spf13/cobra"

	cliprogress "github.com/sneat-dev/wb/internal/cli/progress"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/orchestrate"
	"github.com/sneat-dev/wb/internal/progress"
	"github.com/sneat-dev/wb/internal/quality"
)

type worktreeMergeFlags struct {
	target, route, onFailure, format       string
	rebatchReceipt                         string
	rebatchPublishedTargetSHA              string
	rebatchAuditOnly                       bool
	model, runtime, agentID, cli, provider string
	cleanup                                bool
	allowUnfenced                          bool
	progress                               bool
	stopBeforeMerge                        bool
	allowSaturatedHost                     bool
	validateLocally                        bool
	directCIPullRequest                    string
	timeout                                time.Duration
	prepareTimeout                         time.Duration
	checkTimeout                           time.Duration
	shardAttemptTimeout                    time.Duration
	retry                                  int
	interval                               time.Duration
	takeOverLane                           bool
	laneReason                             string
}

// checkHostLoadAdmission refuses to start candidate validation when the
// host's 1-minute load average exceeds the admission.load_floor in wb.yaml,
// unless --allow-saturated-host was passed. See internal/hostload: two
// orphaned fixture processes drove load to 7-12 on a shared machine and the
// merge-gate kept scheduling more CPU-heavy validation on top of it.
// Admission is disabled entirely (and the load is never read for the
// refusal decision) in CI, or via WB_ADMISSION_LOAD_FLOOR — see
// internal/hostload.Resolve for the exact precedence.
//
// On success it also returns the admission record for this check (nil only
// when the host's load could not be read at all, e.g. an unsupported
// platform) so the caller can attach it to the merge receipt — see
// orchestrate.WorktreeMergeHostLoadAdmission — making an override provable
// from the receipt itself, not only from the caller's own log.
func checkHostLoadAdmission(load mergeHostLoad, flags worktreeMergeFlags) (*orchestrate.WorktreeMergeHostLoadAdmission, error) {
	floor, skippedReason := load.resolve()
	if err := load.check(floor, flags.allowSaturatedHost); err != nil {
		return nil, fmt.Errorf("wb worktree merge: %w", err)
	}
	return hostLoadAdmissionRecord(load, floor, skippedReason, flags.allowSaturatedHost), nil
}

// hostLoadAdmissionRecord reads the current load directly (hostload.Check
// short-circuits that read when allow is true, or when the floor is
// disabled) so the receipt always names the exact load an override admitted
// past, not just that one was passed. A reader that cannot report at all
// (missing/unsupported source) yields no record — there is nothing truthful
// to write down.
func hostLoadAdmissionRecord(loadEffects mergeHostLoad, floor float64, skippedReason string, allow bool) *orchestrate.WorktreeMergeHostLoadAdmission {
	reader := loadEffects.reader()
	if reader == nil {
		return nil
	}
	load, err := reader()
	if err != nil {
		return nil
	}
	return &orchestrate.WorktreeMergeHostLoadAdmission{
		Load: load, Floor: floor, Overridden: allow, SkippedReason: skippedReason, CheckedAt: loadEffects.now().UTC(),
	}
}

func newWorktreeMergeCmd(inv *mergeInvocation) *cobra.Command {
	var flags worktreeMergeFlags
	command := &cobra.Command{
		Use:   "merge <source-worktree...>",
		Short: "Prepare and mechanically land compatible WB worktrees",
		Long: `Prepare an isolated integration candidate, then land it through an
authoritatively permitted direct push or pull request. Phase 1 is prepared locally, not landed,
and its immutable SHA can unblock dependent agents. WB will never force-push. Landing is
proved against the exact remote target before optional receipt-gated cleanup. Clean target
drift rebases an unpublished candidate and reruns validation; a conflict or already-published
candidate stops without rewriting it. Candidate validation consumes tracked .wb/quality.yaml
policy; an exact target baseline runs only when candidate failure needs comparison. A landed failure retains before/after evidence for a
forward revert. If exact post-target CI fails and the same source advances with a clean
forward repair, rerunning merge advances the retained candidate onto the landed target,
records the failed landing, and opens a new repair PR without rewriting history.
Use acknowledge-landed-failed only for an audited historical
validation_failed, landed failed-validation, or landed_post_target_ci_failed receipt whose exact candidate
is already contained in the current remote target; it writes a separate
acknowledgement rather than rewriting the failed receipt. Use
acknowledge-stranded-landing only for a non-terminal land receipt whose published
pull request is proved MERGED and still contained in the current remote target
using only GitHub's own state -- for exactly the case where the candidate
worktree that acknowledge-landed-failed would otherwise need is already gone.
Use acknowledge-attested-landing only when GitHub reports that receipt's pull
request MERGED but WB cannot prove its content landed: it records a named
person's human attestation, not a proof.
Use seal-validation-failed to prepare a target-tree-identical ancestry-only
replacement when an audited squash landing broke the historical graph. Use
supersede-validation-failed only for a prepare failure that did not land: it
binds a separately proved replacement candidate without rewriting history.
Use acknowledge-absorbed-conflict for an unpublished prepare conflict whose
every receipted source worktree is gone and whose content is proved reachable
from the current remote target. It also accepts a land conflict whose recorded
publication, candidate, previous target, and target are the same commit, with
no candidate-branch pull request and every source proved by graph ancestry. Use
acknowledge-retired-prepare-candidate only for a legacy prepare/conflict
receipt with an empty candidate SHA whose clean unpublished candidate remains
exactly at the deleted recorded target's SHA and is now contained in the
freshly fetched default target. It writes only a candidate-specific
acknowledgement and never asserts source absorption or frees the historical
lane. Use
acknowledge-retired-publication only for a conflict/validation_failed/
checks_failed receipt whose exact published pull request was closed without
ever merging and whose remote candidate branch is gone, proved fresh from
GitHub and the current remote target: the case where the target advanced past
a published candidate, WB refused to rewrite the published branch without
force-push, and the operator retired the stale pull request by hand.

LANDING LANE. Only one live WB session may drive this (repository, target)
lane at a time, across merge, prepare, land, resume, and revert. A different
live session already landing here is refused, naming that session, its pid,
and the receipt it is driving; ask it to hand off with
'wb session recall <id>', or force the issue with
--take-over-lane --lane-reason "<text>" (recorded on the lane and the
receipt). A session whose registry entry is gone, or whose heartbeat has gone
stale, is taken over automatically with a printed note.`,
		Example: `# Finish one compatible worktree end to end
wb worktree merge . --route auto --cleanup

# Split preparation from landing for a resumable handoff
wb worktree merge prepare /path/to/worktree --format json
wb worktree merge land /path/to/landing-receipt --cleanup

# Free a stale lane only after proving the failed candidate already landed
wb worktree merge acknowledge-landed-failed /path/to/merge-receipt --apply --actor operator --reason "audited landed validation failure"

# Free a stale lane after proving a stranded published PR landed, using only GitHub's remote state
wb worktree merge acknowledge-stranded-landing /path/to/merge-receipt --apply --actor operator --reason "audited stranded landing"

# Free a stale lane on a named person's attestation that a merged PR delivered the candidate (not a proof)
wb worktree merge acknowledge-attested-landing /path/to/merge-receipt --apply --actor dev --reason "PR merged; dropped files landed separately"

# Free a stale lane after proving every gone source's content already reached the target
wb worktree merge acknowledge-absorbed-conflict /path/to/merge-receipt --apply --actor operator --reason "audited absorbed conflict"

# Restore only one historical prepare candidate to ordinary WB lifecycle after its recorded target was deleted
wb worktree merge acknowledge-retired-prepare-candidate /path/to/merge-receipt --apply --actor operator --reason "audited retired prepare candidate"

# Free a stale lane after proving a stale published pull request was closed unmerged and its branch is gone
wb worktree merge acknowledge-retired-publication /path/to/merge-receipt --apply --actor operator --reason "audited retired publication"

# Free a stale lane after proving an unpublished validation failure preserved every source
wb worktree merge acknowledge-retired-unpublished-validation-failure /path/to/merge-receipt --apply --actor operator --reason "audited unpublished failure"

# Prepare an ancestry-only replacement without changing the target tree
wb worktree merge seal-validation-failed /path/to/merge-receipt --apply --actor operator --reason "audited squash recovery"

# Replace a stale prepare failure only after proving every immutable root
wb worktree merge supersede-validation-failed /path/to/merge-receipt /path/to/replacement --apply --actor operator --reason "audited replacement candidate"`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return runCombinedWorktreeMerge(inv, command, args, &flags)
		},
	}
	inv.bindings.Discovery(command, "finish work merge land deliver ship integrate complete cleanup agent worktree branch pull request main")
	inv.bindings.Quiet(command)
	inv.bindings.Landing(command, "worktree")
	bindWorktreeMergeFlags(command, &flags, true, true, false)
	command.AddCommand(newWorktreeMergePrepareCmd(inv), newWorktreeMergeLandCmd(inv, "land"), newWorktreeMergeLandCmd(inv, "resume"), newWorktreeMergeRevertCmd(inv))
	command.AddCommand(newWorktreeMergeAcknowledgeUnpublishedConflictCmd(inv))
	command.AddCommand(newWorktreeMergeAcknowledgeLandedFailedCmd(inv), newWorktreeMergeAcknowledgeStrandedLandingCmd(inv), newWorktreeMergeAcknowledgeAttestedLandingCmd(inv), newWorktreeMergeAcknowledgeAbsorbedConflictCmd(inv), newWorktreeMergeAcknowledgeRetiredPrepareCandidateCmd(inv), newWorktreeMergeAcknowledgeRetiredPublicationCmd(inv), newWorktreeMergeAcknowledgeUnpublishedValidationFailureCmd(inv), newWorktreeMergeAcknowledgeMissingCleanupCmd(inv), newWorktreeMergeAcknowledgeTargetAbsorbedCmd(inv), newWorktreeMergeAcknowledgeReceiptCollisionCmd(inv), newWorktreeMergeAdoptPublishedCandidateCmd(inv), newWorktreeMergeSealValidationFailedCmd(inv), newWorktreeMergeSupersedeValidationFailedCmd(inv), newWorktreeMergeCorrectSelfSupersessionCmd(inv), newWorktreeMergePreparePublishedForwardRepairCmd(inv), newWorktreeMergePrepareConflictReplacementCmd(inv))
	return command
}

func newWorktreeMergeAcknowledgeRetiredPrepareCandidateCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "acknowledge-retired-prepare-candidate <merge-receipt>",
		Short: "Acknowledge one unpublished failed prepare candidate absorbed by the default target",
		Long:  `Prove only that one clean unpublished legacy prepare/conflict candidate is still exactly at its immutable receipt target SHA, its recorded target branch is gone, and that exact candidate SHA is contained in a freshly fetched current repository default target. This never asserts that any receipted source landed or frees the historical lane. It writes an append-only acknowledgement bound to the unchanged receipt; after applying it, adopt the candidate and run ordinary WB cleanup.`,
		Args:  cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, release, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer release()
			ack, err := inv.operations.AcknowledgeRetiredPrepareCandidate(command.Context(), orchestrate.WorktreeMergeRetiredPrepareCandidateAcknowledgementOptions{ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason})
			if err != nil {
				return err
			}
			if format == "json" {
				return json.NewEncoder(command.OutOrStdout()).Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\ncandidate-worktree: %s\ndefault-target: %s@%s\nacknowledgement: %s\n", ack.Status, ack.ReceiptPath, ack.Candidate.Worktree, ack.DefaultBranch, ack.DefaultSHA, ack.ReceiptPath+".retired-prepare-candidate.ack.json")
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			} else {
				_, _ = fmt.Fprintf(command.OutOrStdout(), "next: wb worktree adopt %s --apply --mode manual --initiator %s\n", ack.Candidate.Worktree, actor)
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited candidate-only acknowledgement")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited acknowledgement reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAcknowledgeMissingCleanupCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "acknowledge-missing-cleanup <merge-receipt>",
		Short: "Acknowledge proved legacy cleanup with missing Work Log evidence",
		Long: `Prove that an exact landed cleanup-pending receipt is contained in the
freshly fetched remote target and that every receipted worktree and local and
remote branch is already absent. This narrowly recovers legacy cleanup which
did not retain terminal Work Log evidence. It writes a separate immutable
receipt. It writes a separate immutable acknowledgement and never fabricates a Work Log or rewrites the historical
receipt. Dry-run is the default; --apply requires --actor and --reason.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeMissingWorktreeMergeCleanup(command.Context(), orchestrate.WorktreeMergeMissingCleanupAcknowledgementOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\nlanding: %s\ncurrent-target: %s\nacknowledgement: %s\n", ack.Status, ack.ReceiptPath, ack.LandingSHA, ack.CurrentTargetSHA, ack.AcknowledgementPath)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited missing-cleanup acknowledgement")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited recovery reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAdoptPublishedCandidateCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	command := &cobra.Command{Use: "adopt-published-candidate <unlanded-receipt> <pull-request>", Short: "Adopt an exactly proved externally published candidate", Long: `Record append-only publication evidence for an unlanded prepare/conflict receipt whose candidate branch and open pull request were published outside WB. WB re-reads the receipt, candidate worktree, active Work Log claim, sources, remote branch, and GitHub pull-request identity under the lane lock. The pull request must be OPEN in the exact receipt repository, target the receipt target, and use the exact receipt candidate branch and SHA. This is a dry-run by default; --apply requires --actor and --reason. It never force-pushes or rewrites the merge receipt.`, Args: cobra.ExactArgs(2), RunE: func(command *cobra.Command, args []string) error {
		if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
			return err
		}
		_, release, err := inv.bindings.Admission(command, apply)
		if err != nil {
			return err
		}
		defer release()
		ack, err := inv.operations.AdoptPublishedWorktreeMergeCandidate(command.Context(), orchestrate.WorktreeMergePublishedCandidateAdoptionOptions{ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], PullRequest: args[1], Apply: apply, Actor: actor, Reason: reason})
		if err != nil {
			return err
		}
		if format == "json" {
			e := json.NewEncoder(command.OutOrStdout())
			e.SetIndent("", "  ")
			return e.Encode(ack)
		}
		_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\npull-request: %s\ncandidate: %s\nacknowledgement: %s\n", ack.Status, ack.ReceiptPath, ack.PullRequest, ack.Candidate.SHA, ack.AcknowledgementPath)
		if !apply {
			_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
		}
		return err
	}}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited publication adoption acknowledgement")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited recovery reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeLandCmd(inv *mergeInvocation) *cobra.Command {
	flags := worktreeMergeFlags{cleanup: true}
	command := &cobra.Command{
		Use:   "land <source-worktree...>",
		Short: "Validate, land, prove, and clean completed WB worktrees",
		Long: `Run the complete WB worktree landing journey. WB prepares and validates
one isolated candidate, selects an authorized direct-push or pull-request route,
waits for exact checks, proves the remote target receipt, and cleans terminal
source worktrees and branches. Pass --cleanup=false only to retain the proved
sources deliberately.`,
		Example: "wb worktree land .\nwb worktree land /path/to/one /path/to/two --format json",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			return runCombinedWorktreeMerge(inv, command, args, &flags)
		},
	}
	inv.bindings.Discovery(command, "finish work land deliver ship integrate complete cleanup agent worktree branch pull request merge main multi repo repository")
	inv.bindings.Quiet(command)
	inv.bindings.Landing(command, "worktree")
	bindWorktreeMergeFlags(command, &flags, true, true, true)
	return command
}

func runCombinedWorktreeMerge(inv *mergeInvocation, command *cobra.Command, args []string, flags *worktreeMergeFlags) error {
	if err := validateWorktreeMergeFlags(*flags); err != nil {
		return err
	}
	if err := inv.bindings.RefusePaths(inv.runtime.Flags().ProjectsRoot, args); err != nil {
		return err
	}
	// Gate on host load only when this call will actually run local
	// CPU-heavy validation. A cheap pre-resolution of the merge route and
	// pull-request deferral eligibility -- before any receipt exists --
	// lets a call whose validation is about to be deferred to the
	// pull-request route's authoritative CI skip the refusal instead of
	// being gated on host load for CPU work it will never do locally. Any
	// error resolving the plan falls back to checking admission, the same
	// safe default `wb worktree merge land`'s receipt peek uses (Minor 10,
	// sneat-dev/wb#591 round 3 red-team follow-up).
	var admission *orchestrate.WorktreeMergeHostLoadAdmission
	var requireAdmission func() (*orchestrate.WorktreeMergeHostLoadAdmission, error)
	deferred, peekErr := inv.operations.PeekWorktreeMergeValidationDeferral(command.Context(), inv.runtime.Flags().ProjectsRoot, args, flags.target, orchestrate.WorktreeMergeRoute(flags.route), flags.validateLocally, flags.allowUnfenced, flags.directCIPullRequest)
	if peekErr != nil || !deferred {
		var err error
		admission, err = checkHostLoadAdmission(inv.hostLoad, *flags)
		if err != nil {
			return err
		}
	} else {
		// Round 4, minor 2: this cheap Peek predicted the resolved plan
		// will defer, so admission is skipped here rather than gating
		// nothing. But prepare re-resolves the plan for real (a separate
		// GitHub read), and a transient failure there can make it disagree
		// with Peek and fall back to local validation. Hand PrepareWorktreeMerge
		// a lazy fallback so that disagreement still gets checked, just in
		// time, instead of running CPU-heavy validation ungated.
		flagsCopy := *flags
		requireAdmission = func() (*orchestrate.WorktreeMergeHostLoadAdmission, error) {
			return checkHostLoadAdmission(inv.hostLoad, flagsCopy)
		}
	}
	campaign := newWorktreeMergeProgress(inv, command, *flags)
	receipt, err := inv.operations.RunWorktreeMerge(command.Context(), prepareMergeOptions(inv, *flags, args, campaign.Reporter(), admission, requireAdmission), landMergeOptions(inv, *flags, "", campaign.Reporter(), admission, command.ErrOrStderr()))
	finishWorktreeMergeProgress(campaign, receipt, err)
	inv.bindings.ReleaseLane(inv.runtime.Flags().ProjectsRoot, receipt)
	if writeErr := writeWorktreeMergeReceipt(command.OutOrStdout(), flags.format, receipt); writeErr != nil && err == nil {
		return writeErr
	}
	return landedIncompleteExit(inv.runtime, receipt, err)
}

// landedIncompleteExit gives a landing whose merge reached the target but
// whose canonical sync or cleanup did not finish its own exit status and the
// exact resume command. A bare error exits 1, which reads as "not landed" and
// sends the caller back to re-land finished work (sneat-dev/wb#824).
func landedIncompleteExit(runtime shared.Runtime, receipt orchestrate.WorktreeMergeReceipt, err error) error {
	if err == nil {
		return nil
	}
	if receipt.Status != orchestrate.WorktreeMergeLanded && receipt.Status != orchestrate.WorktreeMergeCanonicalSyncBlocked {
		return err
	}
	resume := "wb " + strings.Join(receipt.ResumeArgs, " ")
	if len(receipt.ResumeArgs) == 0 {
		resume = "wb worktree merge resume " + receipt.ReceiptPath
	}
	return runtime.ExitError(3, fmt.Sprintf("the change is landed on %s (%s) but the follow-up did not finish: %v; resume with: %s", receipt.Target, receipt.Status, err, resume))
}

func newWorktreeMergeSealValidationFailedCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	var model, runtime, agentID, cli, provider string
	var timeout time.Duration
	var retry int
	command := &cobra.Command{
		Use:   "seal-validation-failed <merge-receipt>",
		Short: "Prepare a target-tree-identical ancestry seal for a failed receipt",
		Long: `Prepare a fresh WB-managed replacement candidate at the exact current
remote target for one historical prepare validation_failed receipt. Any missing
immutable failed-candidate claim base, receipt target, current remote target,
and receipted source ancestry is added with a no-content merge. WB then requires
the final candidate tree to equal the fetched target tree exactly and rechecks
every source, target, claim, and clean-worktree boundary. The failed receipt and
all existing Work Logs remain immutable. This is a dry-run by default; --apply
requires --actor and --reason. The resulting candidate must still be recorded
separately with supersede-validation-failed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			identity, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			if strings.TrimSpace(model) == "" {
				model = identity.Model
			}
			if strings.TrimSpace(runtime) == "" {
				runtime = identity.Runtime
			}
			if strings.TrimSpace(agentID) == "" {
				agentID = identity.AgentID
			}
			seal, err := inv.operations.PrepareValidationFailedWorktreeMergeSeal(command.Context(), orchestrate.WorktreeMergeValidationFailureSealOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason,
				Model: model, AgentRuntime: runtime, AgentID: agentID, Initiator: inv.bindings.Initiator(command), CLI: cli, Provider: provider,
				SessionRequired: identity.Registered, Timeout: timeout, Retry: retry,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(seal)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\ncurrent-target: %s\ntarget-tree: %s\ncandidate: %s\n",
				seal.Status, seal.ReceiptPath, seal.CurrentTargetSHA, seal.TargetTreeSHA, seal.Candidate.Worktree)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to create the ancestry seal candidate")
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "create the WB-managed ancestry seal candidate")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited recovery reason")
	command.Flags().StringVar(&model, "model", "", "model identity recorded in the replacement Work Log")
	command.Flags().StringVar(&runtime, "agent-runtime", "", "agent runtime recorded in the replacement Work Log")
	command.Flags().StringVar(&agentID, "agent-id", "", "agent identity recorded in the replacement Work Log")
	command.Flags().StringVar(&cli, "cli", "wb", "CLI identity recorded in the replacement Work Log")
	command.Flags().StringVar(&provider, "provider", "", "routing or billing provider identity, never a credential")
	command.Flags().DurationVar(&timeout, "timeout", 8*time.Minute, "bounded Git operation timeout")
	command.Flags().IntVar(&retry, "retry", 0, "retry transient Git command failures")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

// worktreeMergePrepareForcesLocalValidation is Minor 13's fix (sneat-dev/wb#591
// round 3 red-team follow-up): a standalone `wb worktree merge prepare` has
// no later `land` call to resolve the route, so under the "auto" default it
// can resolve to the pull-request route and defer local validation to CI —
// but dependent agents consume THIS command's exact candidate SHA directly
// and may need it validated now, before any land call ever runs. It reports
// true (force flags.validateLocally) for every requested route except an
// explicit --route pr, which is this call's own signal that it intends to
// land through the pull-request route itself and so may still defer. This
// applies only to the standalone prepare command's own PrepareWorktreeMerge
// call — never to prepareMergeOptions, resolveWorktreeMergeValidationPlan,
// or the combined `wb worktree land`/`wb land`'s own prepare phase (which is
// invoked inside the land PR route and calls prepareMergeOptions directly).
func worktreeMergePrepareForcesLocalValidation(requestedRoute string) bool {
	return orchestrate.WorktreeMergeRoute(requestedRoute) != orchestrate.WorktreeMergeRoutePullRequest
}

func newWorktreeMergePrepareCmd(inv *mergeInvocation) *cobra.Command {
	var flags worktreeMergeFlags
	command := &cobra.Command{
		Use: "prepare <source-worktree...>", Short: "Create and validate an isolated local integration candidate",
		Args: cobra.MinimumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := validateWorktreeMergeFlags(flags); err != nil {
				return err
			}
			if err := inv.bindings.RefusePaths(inv.runtime.Flags().ProjectsRoot, args); err != nil {
				return err
			}
			// Minor 13 (sneat-dev/wb#591 round 3 red-team follow-up): see
			// worktreeMergePrepareForcesLocalValidation.
			if worktreeMergePrepareForcesLocalValidation(flags.route) && flags.directCIPullRequest == "" {
				flags.validateLocally = true
			}
			admission, err := checkHostLoadAdmission(inv.hostLoad, flags)
			if err != nil {
				return err
			}
			campaign := newWorktreeMergeProgress(inv, command, flags)
			receipt, err := inv.operations.PrepareWorktreeMerge(command.Context(), prepareMergeOptions(inv, flags, args, campaign.Reporter(), admission, nil))
			finishWorktreeMergeProgress(campaign, receipt, err)
			if !flags.rebatchAuditOnly {
				inv.bindings.ReleaseLane(inv.runtime.Flags().ProjectsRoot, receipt)
			}
			if writeErr := writeWorktreeMergeReceipt(command.OutOrStdout(), flags.format, receipt); writeErr != nil && err == nil {
				return writeErr
			}
			return err
		},
	}
	inv.bindings.Quiet(command)
	inv.bindings.Landing(command, "worktree")
	bindWorktreeMergeFlags(command, &flags, true, false, false)
	command.Flags().BoolVar(&flags.rebatchAuditOnly, "rebatch-audit-only", false, "prove an explicit refreshed-publication rebatch without creating a candidate, changing receipts, or retiring its PR")
	command.Flags().StringVar(&flags.rebatchPublishedTargetSHA, "rebatch-published-target-sha", "", "exact current target SHA authorizing immutable rebatch of a prepare/conflict refreshed publication; requires --rebatch-receipt and strictly advanced source heads")
	command.Flags().StringVar(&flags.rebatchReceipt, "rebatch-receipt", "", "immutable unlanded prepared or exact published receipt to replace with an additive source-set rebatch")
	return command
}

func newWorktreeMergeLandCmd(inv *mergeInvocation, name string) *cobra.Command {
	var flags worktreeMergeFlags
	command := &cobra.Command{
		Use: name + " <candidate-worktree-or-receipt>", Short: "Resume a receipt and land its exact integration candidate",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := validateWorktreeMergeFlags(flags); err != nil {
				return err
			}
			// The land verbs are the ones that push, so the live-link guard
			// has to run here too — it used to cover only merge/prepare, so
			// preparing before linking and then landing the receipt walked a
			// linked worktree straight past it.
			if err := inv.bindings.RefuseReceipt(inv.runtime.Flags().ProjectsRoot, args[0]); err != nil {
				return err
			}
			// Gate on host load only when this step will actually run local
			// CPU-heavy validation. A receipt that is already complete, or
			// already published and validated for its exact candidate SHA,
			// neither re-validates nor does anything else CPU-heavy here — it
			// only proves/observes remote state — so refusing it starves an
			// unrelated, already-finished lane for no reason. See
			// hostLoadCheckSkippable.
			var admission *orchestrate.WorktreeMergeHostLoadAdmission
			if peeked, peekErr := inv.operations.PeekWorktreeMergeReceipt(inv.runtime.Flags().ProjectsRoot, args[0]); peekErr != nil || !hostLoadCheckSkippable(peeked, flags.validateLocally, flags.allowUnfenced, orchestrate.WorktreeMergeRoute(flags.route)) {
				var err error
				admission, err = checkHostLoadAdmission(inv.hostLoad, flags)
				if err != nil {
					return err
				}
			}
			campaign := newWorktreeMergeProgress(inv, command, flags)
			receipt, err := inv.operations.ResumeWorktreeMerge(command.Context(), landMergeOptions(inv, flags, args[0], campaign.Reporter(), admission, command.ErrOrStderr()))
			finishWorktreeMergeProgress(campaign, receipt, err)
			inv.bindings.ReleaseLane(inv.runtime.Flags().ProjectsRoot, receipt)
			if writeErr := writeWorktreeMergeReceipt(command.OutOrStdout(), flags.format, receipt); writeErr != nil && err == nil {
				return writeErr
			}
			return landedIncompleteExit(inv.runtime, receipt, err)
		},
	}
	inv.bindings.Quiet(command)
	inv.bindings.Landing(command, "receipt")
	bindWorktreeMergeFlags(command, &flags, false, true, false)
	if name == "resume" {
		command.Long = "Resume a receipt and land its exact integration candidate.\n\n" +
			"A receipt at prepare/validation_failed (or an interrupted prepare/preparing) " +
			"is re-validated for the exact candidate SHA before anything else, using the " +
			"receipt's stored validation timeouts unless overridden below. Publish and " +
			"landing then refuse unless that exact candidate has left validation_failed " +
			"and its recorded validation identity still names it. A published PR already " +
			"merged after its integration worktree was retired is recovered from GitHub's " +
			"remote evidence, then continues through target checks and cleanup. An explicit " +
			"--allow-unfenced approval is persisted across every later resume."
		command.Flags().DurationVar(&flags.prepareTimeout, "prepare-timeout", 0, "optional deadline for recovering an interrupted prepare or re-validating a validation_failed receipt; zero keeps the stored behavior")
		command.Flags().DurationVar(&flags.checkTimeout, "check-timeout", 0, "override the logical validation-check deadline while recovering an interrupted prepare or re-validating a validation_failed receipt")
		command.Flags().DurationVar(&flags.shardAttemptTimeout, "shard-attempt-timeout", 0, "override the process-isolated Go test shard-attempt deadline while recovering an interrupted prepare or re-validating a validation_failed receipt")
		command.Flags().BoolVar(&flags.stopBeforeMerge, "stop-before-merge", false, "PR-only: validate and publish the exact candidate, prove the open PR, then stop before checks or merge")
	}
	return command
}

func newWorktreeMergeRevertCmd(inv *mergeInvocation) *cobra.Command {
	var flags worktreeMergeFlags
	command := &cobra.Command{
		Use: "revert <landing-receipt>", Short: "Prepare and land a forward revert without rewriting history",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := validateWorktreeMergeFlags(flags); err != nil {
				return err
			}
			admission, err := checkHostLoadAdmission(inv.hostLoad, flags)
			if err != nil {
				return err
			}
			campaign := newWorktreeMergeProgress(inv, command, flags)
			progress.Report(campaign.Reporter(), progress.Event{Operation: "worktree_merge", Phase: "prepare_revert", State: progress.Started, Detail: args[0]})
			receipt, err := inv.operations.PrepareWorktreeMergeRevert(command.Context(), inv.runtime.Flags().ProjectsRoot, args[0], flags.timeout, flags.retry)
			prepared := err == nil
			if prepared {
				receipt, err = inv.operations.LandWorktreeMerge(command.Context(), landMergeOptions(inv, flags, receipt.ReceiptPath, campaign.Reporter(), admission, command.ErrOrStderr()))
			}
			finishWorktreeMergeProgress(campaign, receipt, err)
			inv.bindings.ReleaseLane(inv.runtime.Flags().ProjectsRoot, receipt)
			if writeErr := writeWorktreeMergeReceipt(command.OutOrStdout(), flags.format, receipt); writeErr != nil && err == nil {
				return writeErr
			}
			if !prepared {
				// The receipt still names the landing that was to be reversed.
				// Reporting that landing as unfinished would hide the refusal.
				return err
			}
			return landedIncompleteExit(inv.runtime, receipt, err)
		},
	}
	inv.bindings.Quiet(command)
	bindWorktreeMergeFlags(command, &flags, false, true, false)
	return command
}

func newWorktreeMergeAcknowledgeLandedFailedCmd(inv *mergeInvocation) *cobra.Command {
	var apply, legacyRemovedPR bool
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "acknowledge-landed-failed <merge-receipt>",
		Short: "Acknowledge a proved landed failure without rewriting its receipt",
		Long: `Prove that a validation_failed prepare receipt, a landed receipt
with recorded failed validation, or a landed_post_target_ci_failed receipt has
its clean candidate and every receipted source contained in the exact current remote target, then record a
separate audited acknowledgement so a fresh forward repair can own the lane.
The landed failed-validation form may preserve source worktrees that advanced
after landing; other forms still require their exact source heads, except the
legacy prepare validation_failed shape that omitted candidate.SHA. That narrow
compatibility path correlates the immutable validation revision, preserves its
clean same-claim descendant checkout, and authenticates every retired source
through its exact descendant terminal cleanup and merged PR. Both identity and
landed acknowledgement artifacts are required; the preserved descendant is not
declared landed or retired. Post-target CI receipts must also prove their exact failed landing.
A post-target CI receipt whose source worktree was retired by an applied WB
cleanup substitutes that exact cleanup record and sealed Work Log for the live
source, and additionally requires the current target head to be a later
descendant of the failed landing whose exact-head checks pass, with every
receipted failed check executed and passing there; even the dry run observes
GitHub for that proof. The immutable
Work Log and historical merge receipt are never rewritten. This is a dry-run by
default; --apply requires --actor and --reason and writes only the new
acknowledgement artifacts. Any missing claim, target, ancestry, or cleanliness
proof refuses closed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeLandedMergeFailure(command.Context(), orchestrate.WorktreeMergeLandedFailureAcknowledgementOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason, LegacyRemovedPR: legacyRemovedPR,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\ncandidate: %s\ncurrent-target: %s\nacknowledgement: %s\n",
				ack.Status, ack.ReceiptPath, ack.CandidateSHA, ack.CurrentTargetSHA, ack.AcknowledgementPath)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			}
			return err
		},
	}
	command.Flags().BoolVar(&legacyRemovedPR, "legacy-removed-pr", false, "prove an exact legacy merged PR with every receipted checkout and branch absent; preserves failed CI")
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited acknowledgement artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited acknowledgement reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAcknowledgeStrandedLandingCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "acknowledge-stranded-landing <merge-receipt>",
		Short: "Acknowledge a proved stranded pull-request landing without rewriting its receipt",
		Long: `Prove, using only GitHub's own remote state, that a recoverable land
receipt's published pull request reports MERGED at its receipted candidate
or a strict descendant, and that its server merge commit, observed head, and
preserved candidate are contained in the freshly fetched current remote target,
then record a separate audited acknowledgement
so a fresh candidate can own the lane. This accepts only a land-phase receipt
with conflict, published, checks_pending, or checks_failed status that never
recorded a landing SHA but did publish an exact candidate in a pull request:
the case where a resume's own landing-result read failed on pure I/O or
environment error, typically because the candidate worktree was already
removed. Unlike acknowledge-landed-failed, this proof never reads or requires
the candidate or any receipted source worktree. The immutable Work Log and
historical merge receipt are never rewritten. This is a dry-run by default;
--apply requires --actor and --reason and writes only the new acknowledgement
artifact. A pull request that is not proved MERGED, or a merge commit or
candidate not proved contained in the current remote target, refuses closed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeStrandedPullRequestLanding(command.Context(), orchestrate.WorktreeMergeStrandedLandingAcknowledgementOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			candidateLanding := ack.CandidateLanding
			if ack.CandidateLandingTreeSHA != "" {
				candidateLanding = fmt.Sprintf("%s (tree %s)", candidateLanding, ack.CandidateLandingTreeSHA)
			}
			pullRequestHead := ack.CandidateSHA
			if ack.PullRequestHeadSHA != "" {
				pullRequestHead = ack.PullRequestHeadSHA
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\ncandidate: %s\npull-request-head: %s\ncandidate-landing: %s\nproved-landing: %s\ncurrent-target: %s\nacknowledgement: %s\n",
				ack.Status, ack.ReceiptPath, ack.CandidateSHA, pullRequestHead, candidateLanding, ack.ProvedLandingSHA, ack.CurrentTargetSHA, ack.AcknowledgementPath)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited acknowledgement artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited acknowledgement reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAcknowledgeAttestedLandingCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "acknowledge-attested-landing <merge-receipt>",
		Short: "Release a merged pull request's stranded lane on a named person's attestation",
		Long: `Record a human attestation, not a proof, that a stranded land receipt's
merged pull request delivered its candidate, so a fresh candidate can own the
lane. Use it only when GitHub reports the pull request MERGED but WB cannot
prove the content landed -- for example the head was rebased and narrowed
before merging, or a file the candidate changed was later renamed on the
target -- so acknowledge-stranded-landing correctly refuses.

WB still checks, and refuses on any failure: the receipt is a non-terminal
land receipt with conflict, published, checks_pending, or checks_failed status,
no landing SHA, the pull-request route, a pull request and a candidate;
GitHub reports that pull request MERGED into exactly the receipted target with
a merge time and merge commit; and the freshly fetched exact target contains
that merge commit. --actor (a named person, never an automated WB actor) and
--reason are always required.

The acknowledgement records computed evidence only: the pull request number,
merge commit, merged head, candidate, receipted and fetched target SHAs, and
every path the candidate changed with whether its candidate-side blob is
present, absent, or differs at that path on the target. That per-path
comparison is whole-blob and informational: "differs" means not byte-identical,
not that the change is missing, and it never blocks the attestation. The
record is immutable, bound to the receipt's SHA-256, and revalidated whenever
a lane reader honours it, exactly as a stranded-landing acknowledgement. The
historical receipt and Work Log are never rewritten. This is a dry run by
default and prints exactly what would be recorded; --apply writes it.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeAttestedLanding(command.Context(), orchestrate.WorktreeMergeAttestedLandingOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprint(command.OutOrStdout(), ack.AttestedLandingText(apply))
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the immutable attested-landing acknowledgement")
	command.Flags().StringVar(&actor, "actor", "", "required: the named person signing this attestation")
	command.Flags().StringVar(&reason, "reason", "", "required: why this person vouches for the landing")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAcknowledgeAbsorbedConflictCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	var derivedPaths []string
	command := &cobra.Command{
		Use:   "acknowledge-absorbed-conflict <merge-receipt>",
		Short: "Acknowledge an absorbed conflict whose sources are already reachable from the target",
		Long: `Prove, source by source, that an unpublished prepare conflict receipt's
every receipted source is already reachable from the freshly fetched current
remote target -- either because the receipted source SHA is a graph ancestor
of that target, or path by path relative to its merge-base with the target:
an identical blob on the target (an unrelated later commit landed the same
content), a strictly monotonic paired root go.mod/go.sum dependency upgrade,
or, automatically for a "*.jsonl" append-only ledger path, every
line the source added relative to the merge-base present verbatim as a line
in the target's copy ("lines_absorbed") -- then record a separate audited
acknowledgement so a fresh candidate can own the lane. Repeatable --derived-path audits an
operator exclusion for one known generated-index shape,
"spec/**/README.md" -- exactly "README.md" nested anywhere under a
repo-root "spec/" directory -- and only when that path also exists on the
fetched target; every other shape, or one absent from the target, refuses
closed. The ordinary path accepts only a prepare-phase conflict receipt with no published
candidate and no landing SHA whose every receipted source worktree is
already gone from disk, which is exactly the case neither resume nor
prepare-conflict-replacement or supersede-validation-failed can recover:
those all require an exact clean receipted source worktree to still exist.
It never reads or requires a receipted source worktree, never rewrites the
historical receipt or any Work Log, and never deletes a preserved,
unpublished candidate worktree. A missing candidate worktree requires absent
local source/candidate branches; when the receipt records a candidate SHA,
that exact commit must be an ancestor of the freshly fetched current target.
The candidate branch must also remain unpublished. A second, narrower path
accepts a land-phase conflict only when the published candidate SHA, candidate
SHA, previous target SHA, and recorded target SHA are identical; it requires
the candidate and every source worktree and branch to be absent, no pull request
for the exact candidate branch in any state, no landing SHA, and graph ancestry
of that commit and every receipted source in the freshly fetched target.
It permits no --derived-path exceptions. This is a dry-run by default; --apply
requires --actor and --reason and writes only the new acknowledgement
artifact. A source worktree that still exists, an ordinary published or landed
receipt, an invalid or absent --derived-path, or any path whose content
cannot be proved reachable refuses closed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeAbsorbedConflict(command.Context(), orchestrate.WorktreeMergeAbsorbedConflictAcknowledgementOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason, DerivedPaths: derivedPaths,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\ncandidate-worktree: %s\ncurrent-target: %s\nacknowledgement: %s\n",
				ack.Status, ack.ReceiptPath, ack.CandidateWorktree, ack.CurrentTargetSHA, ack.AcknowledgementPath)
			if len(ack.ExcusedDerivedPaths) > 0 {
				_, _ = fmt.Fprintf(command.OutOrStdout(), "excused derived paths: %s\n", strings.Join(ack.ExcusedDerivedPaths, ", "))
			}
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			} else {
				_, _ = fmt.Fprintf(command.OutOrStdout(), "next: wb worktree retire %s --apply --remote --older-than 0\n", ack.CandidateTask)
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited acknowledgement artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited acknowledgement reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	command.Flags().StringArrayVar(&derivedPaths, "derived-path", nil, "repeatable: audit-excuse one generated spec/**/README.md index path (must also exist on the fetched target)")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAcknowledgeRetiredPublicationCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "acknowledge-retired-publication <merge-receipt>",
		Short: "Acknowledge a proved retired pull-request publication without rewriting its receipt",
		Long: `Prove, from a fresh read of GitHub's own pull-request state and a freshly
fetched current remote target, that a conflict/validation_failed/checks_failed
receipt's exact published pull request was closed without ever merging, that
its remote candidate branch is gone, and that neither its published candidate
nor its preserved candidate landed on the target, then record a separate
audited acknowledgement so a fresh candidate can own the lane. This is exactly
the case where the target advanced past a published candidate, WB refused to
rewrite the published branch without force-push, and the operator then closed
the stale pull request and deleted its branch by hand: resume repeats the same
refusal forever, and every other conflict-recovery verb requires an unpublished
receipt. This accepts only a prepare- or land-phase receipt with no recorded
landing SHA and an exact published pull request; a pull request proved MERGED
refuses closed, pointing at acknowledge-stranded-landing instead. It requires
the preserved candidate worktree for read-only git object resolution, never
rewrites the historical receipt or any Work Log, and never deletes that
candidate worktree. This is a dry-run by default; --apply requires --actor and
--reason and writes only the new acknowledgement artifact. A pull request that
is still OPEN or proved MERGED, a candidate branch that still carries a remote
ref, or a candidate already reachable from the current target refuses closed.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeRetiredPublication(command.Context(), orchestrate.WorktreeMergeRetiredPublicationAcknowledgementOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\npull-request: %s (%s)\ncandidate-worktree: %s\ncurrent-target: %s\nacknowledgement: %s\n",
				ack.Status, ack.ReceiptPath, ack.PullRequest, ack.PullRequestState, ack.CandidateWorktree, ack.CurrentTargetSHA, ack.AcknowledgementPath)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			} else {
				_, _ = fmt.Fprintf(command.OutOrStdout(), "next: wb worktree merge prepare <the same sources> --target %s\n", ack.Target)
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited acknowledgement artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited acknowledgement reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAcknowledgeUnpublishedValidationFailureCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "acknowledge-retired-unpublished-validation-failure <merge-receipt>",
		Short: "Retire an unpublished failed attempt with verified source evidence",
		Long: `Prove that the receipt never published its candidate branch and that its
original source work remains preserved in clean, actively claimed worktrees
or is independently proven landed and retired. A prepare/validation_failed
attempt retains its clean candidate. An interrupted preparing attempt, or a
prepared attempt whose validated candidate was abandoned before landing, must
instead name an absent candidate that WB's private lifecycle backlog proves was
deliberately discarded to completion (checkout and local branch). WB freshly checks
that the candidate branch has no remote ref and the candidate is not reachable
from the current remote target. It then records a separate append-only
acknowledgement so another source set can own the repository target lane.
Receipted sources may have advanced only as clean descendants of their
immutable recorded SHAs; the acknowledgement records the observed descendant
heads. An unpublished land/validation_failed receipt may name a retired
candidate only when its exact ordinary cleanup terminal and outbox corroborate
removal, the checkout and local registration/branch are absent, and GitHub has
no pull request in the candidate branch's all-state history. The
source may instead be absent only when exact cleanup-sealed claim,
terminal and outbox evidence plus an exact cleanup receipt and fresh GitHub
proof establish its separate pull-request landing on the current target.
That independent landing is recorded explicitly, rather than as preservation. The
historical receipt and Work Logs remain unchanged. This is a dry-run by default;
--apply requires --actor and --reason.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeUnpublishedValidationFailure(command.Context(), orchestrate.WorktreeMergeUnpublishedValidationFailureAcknowledgementOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\ncandidate-worktree: %s\ncurrent-target: %s\nacknowledgement: %s\n",
				ack.Status, ack.ReceiptPath, ack.Candidate.Worktree, ack.CurrentTargetSHA, ack.AcknowledgementPath)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			} else {
				_, _ = fmt.Fprintf(command.OutOrStdout(), "next: wb worktree merge prepare <preserved or different sources> --target %s\n", ack.Target)
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited acknowledgement artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited acknowledgement reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeAcknowledgeReceiptCollisionCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format string
	var receiptSHA, claimSHA, targetSHA, candidateSHA, currentSourceSHA, historicalSourceSHA string
	command := &cobra.Command{
		Use:   "acknowledge-receipt-collision <merge-receipt>",
		Short: "Append an audited acknowledgement for one historical receipt collision",
		Long: `Record the narrowly scoped recovery evidence for a known prepare receipt
collision without rewriting its receipt or Work Log. The caller must explicitly
pin the current receipt SHA256, immutable claim SHA256, current target,
candidate, current source, and historical refresh source. WB re-reads all
evidence under the lane lock, requires an unlanded clean unpublished preparing
candidate, and writes only <receipt>.receipt-collision.ack.json. The historical validation_failed
status is recorded as an operator assertion because no pre-mutation
receipt digest exists. This is a dry-run by default; --apply also requires
--actor and --reason.`,
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.AcknowledgeWorktreeMergeReceiptCollision(command.Context(), orchestrate.WorktreeMergeReceiptCollisionAcknowledgementOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Apply: apply, Actor: actor, Reason: reason,
				ExpectedReceiptSHA256: receiptSHA, ExpectedImmutableClaimSHA256: claimSHA, ExpectedTargetSHA: targetSHA,
				ExpectedCandidateSHA: candidateSHA, ExpectedCurrentSourceSHA: currentSourceSHA, ExpectedHistoricalRefreshSourceSHA: historicalSourceSHA,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\nacknowledgement: %s\ncandidate: %s\ncurrent-target: %s\n",
				ack.Status, ack.ReceiptPath, ack.AcknowledgementPath, ack.Candidate.SHA, ack.ExpectedTargetSHA)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited acknowledgement artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited recovery reason")
	command.Flags().StringVar(&receiptSHA, "expected-receipt-sha256", "", "required SHA256 of the current mutated receipt")
	command.Flags().StringVar(&claimSHA, "expected-immutable-claim-sha256", "", "required SHA256 of the immutable candidate Work Log claim")
	command.Flags().StringVar(&targetSHA, "expected-target", "", "required exact current remote target SHA")
	command.Flags().StringVar(&candidateSHA, "expected-candidate", "", "required exact collision candidate SHA")
	command.Flags().StringVar(&currentSourceSHA, "expected-current-source", "", "required exact current source SHA in the receipt")
	command.Flags().StringVar(&historicalSourceSHA, "expected-historical-refresh-source", "", "required exact historical source SHA from source_refreshes")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeSupersedeValidationFailedCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var reviewed []string
	var actor, reason, format string
	command := &cobra.Command{
		Use:   "supersede-validation-failed <merge-receipt> <replacement-worktree>",
		Short: "Supersede an unlanded prepare failure with a proved replacement",
		Long: `Prove that a prepare validation_failed or conflict receipt never landed and that
one exact clean replacement candidate contains the immutable failed-candidate
claim base, receipt target, freshly fetched current remote target, and every
exact clean receipted source. A receipted source may itself be the replacement
after an ordinary clean strict-descendant repair; the replacement identity then
binds its observed head while preserving the original source SHA. For an unpublished
failed validation with multiple advanced sources, pin every reviewed branch and
full head with --reviewed-source branch=sha. The target must still match the
receipt and the replacement must be a pinned descendant containing all heads.
Run a fresh merge prepare with --validate-locally before landing. The failed candidate itself need not be an
ancestor. When an unpublished conflict candidate has advanced to a clean strict
descendant, the acknowledgement also binds that observed commit and the
replacement must contain both candidate revisions. For the legacy unpublished
conflict shape whose writer omitted candidate.SHA, WB derives it only from the
clean claimed candidate worktree after proving the receipt target and every
receipted source are ancestors and the candidate is neither published nor
landed; apply persists that identity in a separate sidecar. This is a dry-run by
default; --apply requires --actor and --reason
and writes only a separate append-only supersession acknowledgement. The
historical merge receipt and every Work Log remain immutable. Any missing
identity, active claim, cleanliness, receipt integrity, or ancestry proof
refuses closed.`,
		Args: cobra.ExactArgs(2),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			ack, err := inv.operations.SupersedeValidationFailedWorktreeMerge(command.Context(), orchestrate.WorktreeMergeValidationFailureSupersessionOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], ReplacementWorktree: args[1], ReviewedSources: reviewed, Apply: apply, Actor: actor, Reason: reason,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(ack)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\nreplacement: %s\ncurrent-target: %s\nacknowledgement: %s\n",
				ack.Status, ack.ReceiptPath, ack.Replacement.SHA, ack.CurrentTargetSHA, ack.AcknowledgementPath)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			}
			return err
		},
	}
	command.Flags().StringArrayVar(&reviewed, "reviewed-source", nil, "pin every reviewed source as branch=full-SHA for an unpublished multi-source validation repair (repeatable)")
	command.Flags().BoolVar(&apply, "apply", false, "write the separate audited supersession acknowledgement artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited supersession reason")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergeCorrectSelfSupersessionCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format, expectedSupersessionSHA, expectedClaimSHA string
	command := &cobra.Command{
		Use:   "correct-self-supersession <merge-receipt> <replacement-worktree>",
		Short: "Append a correction for one historical self-supersession",
		Long: `Correct only an existing validation_failed supersession acknowledgement
that incorrectly bound the failed candidate as its own replacement. The caller
must pin the exact existing acknowledgement SHA256 and immutable claim SHA256.
WB re-reads the receipt, claim, corrupt acknowledgement, target, sources, and a
distinct clean active-claim replacement under the lane lock. It writes only a
separate create-if-absent correction artifact; neither the receipt, claim, nor
self-supersession acknowledgement is ever changed. This is dry-run by default;
--apply requires --actor and --reason.`,
		Args: cobra.ExactArgs(2),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			_, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			correction, err := inv.operations.CorrectValidationFailedSelfSupersession(command.Context(), orchestrate.WorktreeMergeSelfSupersessionCorrectionOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], ReplacementWorktree: args[1], ExpectedSupersessionSHA256: expectedSupersessionSHA, ExpectedImmutableClaimSHA256: expectedClaimSHA,
				Apply: apply, Actor: actor, Reason: reason,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(correction)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nreceipt: %s\nreplacement: %s\ncorrection: %s\n", correction.Status, correction.ReceiptPath, correction.CorrectedReplacement.SHA, correction.CorrectionPath)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to write")
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "write the separate append-only correction artifact")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited correction reason")
	command.Flags().StringVar(&expectedSupersessionSHA, "expected-supersession-sha256", "", "required SHA256 of the existing self-supersession acknowledgement")
	command.Flags().StringVar(&expectedClaimSHA, "expected-immutable-claim-sha256", "", "required SHA256 of the immutable failed candidate Work Log claim")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergePreparePublishedForwardRepairCmd(inv *mergeInvocation) *cobra.Command {
	var apply bool
	var actor, reason, format, receiptSHA, claimSHA, supersessionSHA, targetSHA string
	var expectedSourceSHAs []string
	var model, runtime, agentID, cli, provider string
	var timeout time.Duration
	var retry int
	command := &cobra.Command{
		Use:   "prepare-published-forward-repair <failed-merge-receipt> <current-source-worktree...>",
		Short: "Create one evidence-pinned candidate to correct a historical self-supersession",
		Long: `Construct one distinct WB-managed candidate only for an existing historical
validation_failed self-supersession that cannot be corrected until a replacement
exists. This is not ordinary prepare or rebatch: it never changes the failed
receipt, its Work Log, the corrupt self-supersession acknowledgement, a receipt
collision acknowledgement, or any published record, and it does not write a
new merge receipt. The caller pins the failed receipt, immutable claim,
self-supersession acknowledgement, current target, and each supplied source.
WB reads every receipted and source-refresh tuple only from the immutable
receipt as a historical ancestry root; those historical worktrees need not remain live. Each
supplied source is instead a current WB-managed worktree and
must have an exact active claim, path, branch, clean HEAD, and pinned SHA.
Every historical root, claim base, receipt target, historical
self-supersession target, current target, and current repair source must be an
ancestor of the resulting clean candidate. The candidate can then be passed to
correct-self-supersession. Dry-run writes nothing; --apply requires --actor
and --reason and creates only the new WB candidate and Work Log.`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			identity, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			if strings.TrimSpace(model) == "" {
				model = identity.Model
			}
			if strings.TrimSpace(runtime) == "" {
				runtime = identity.Runtime
			}
			if strings.TrimSpace(agentID) == "" {
				agentID = identity.AgentID
			}
			repair, err := inv.operations.PreparePublishedValidationFailureForwardRepair(command.Context(), orchestrate.WorktreeMergePublishedForwardRepairOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Sources: args[1:], Apply: apply, Actor: actor, Reason: reason,
				ExpectedReceiptSHA256: receiptSHA, ExpectedImmutableClaimSHA256: claimSHA, ExpectedSupersessionSHA256: supersessionSHA,
				ExpectedCurrentTargetSHA: targetSHA, ExpectedSourceSHAs: expectedSourceSHAs,
				Model: model, AgentRuntime: runtime, AgentID: agentID, Initiator: inv.bindings.Initiator(command), CLI: cli, Provider: provider,
				SessionRequired: identity.Registered, Timeout: timeout, Retry: retry,
			})
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(repair)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "status: %s\nfailed-receipt: %s\ncandidate: %s\ncurrent-target: %s\n", repair.Status, repair.ReceiptPath, repair.Candidate.Worktree, repair.CurrentTargetSHA)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to create the distinct forward-repair candidate")
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "create the distinct WB-managed forward-repair candidate")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited recovery reason")
	command.Flags().StringVar(&receiptSHA, "expected-receipt-sha256", "", "required SHA256 of the immutable failed receipt")
	command.Flags().StringVar(&claimSHA, "expected-immutable-claim-sha256", "", "required SHA256 of the immutable failed candidate Work Log claim")
	command.Flags().StringVar(&supersessionSHA, "expected-supersession-sha256", "", "required SHA256 of the historical self-supersession acknowledgement")
	command.Flags().StringVar(&targetSHA, "expected-current-target", "", "required exact current remote target SHA")
	command.Flags().StringSliceVar(&expectedSourceSHAs, "expected-source-sha", nil, "required expected SHA for each current source, in argument order")
	command.Flags().StringVar(&model, "model", "", "model identity recorded in the new candidate Work Log")
	command.Flags().StringVar(&runtime, "agent-runtime", "", "agent runtime recorded in the new candidate Work Log")
	command.Flags().StringVar(&agentID, "agent-id", "", "agent identity recorded in the new candidate Work Log")
	command.Flags().StringVar(&cli, "cli", "wb", "CLI identity recorded in the new candidate Work Log")
	command.Flags().StringVar(&provider, "provider", "", "routing or billing provider identity, never a credential")
	command.Flags().DurationVar(&timeout, "timeout", 8*time.Minute, "bounded Git operation timeout")
	command.Flags().IntVar(&retry, "retry", 0, "retry transient Git command failures")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func newWorktreeMergePrepareConflictReplacementCmd(inv *mergeInvocation) *cobra.Command {
	var apply, showProgress bool
	var actor, reason, format, receiptSHA, claimSHA, targetSHA string
	var expectedSourceSHAs []string
	var model, runtime, agentID, cli, provider string
	var timeout time.Duration
	var retry int
	command := &cobra.Command{
		Use:   "prepare-conflict-replacement <conflict-receipt> <receipted-source-worktree...>",
		Short: "Create one receipt-bound replacement for an unlanded conflict",
		Long: `Create one deterministic WB-managed replacement while an unpublished
prepare conflict still owns its merger lane. This is the narrow cycle breaker
for a clean observed conflict-candidate descendant that needs an exact missing
receipted source before supersede-validation-failed can free the lane. The
caller pins the immutable receipt and claim, current target, and every exact
receipted source SHA. WB refuses a published candidate, target drift, dirty or
wrong source/worktree identity, or any non-descendant observation. It writes no
merge receipt or acknowledgement; pass its clean candidate to
supersede-validation-failed. Dry-run is the default; --apply creates only the
new candidate and Work Log. Use --progress for stderr progress while long Git
operations run; JSON stdout remains stable.`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(command *cobra.Command, args []string) error {
			if err := shared.RequireOutputFormat(format, "text", "json"); err != nil {
				return err
			}
			identity, releaseAdmission, err := inv.bindings.Admission(command, apply)
			if err != nil {
				return err
			}
			defer releaseAdmission()
			if strings.TrimSpace(model) == "" {
				model = identity.Model
			}
			if strings.TrimSpace(runtime) == "" {
				runtime = identity.Runtime
			}
			if strings.TrimSpace(agentID) == "" {
				agentID = identity.AgentID
			}
			interactive := console.Interactive(command.ErrOrStderr(), inv.runtime.Flags().NonInteractive)
			campaign := cliprogress.NewCampaignWithHeartbeat(cliprogress.Output(command.ErrOrStderr(), interactive), showProgress || interactive, "conflict replacement", cliprogress.Heartbeat)
			refresh, err := inv.operations.PrepareConflictWorktreeMergeReplacement(command.Context(), orchestrate.WorktreeMergeConflictCandidateRefreshOptions{
				ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: args[0], Sources: args[1:], Apply: apply, Actor: actor, Reason: reason,
				ExpectedReceiptSHA256: receiptSHA, ExpectedImmutableClaimSHA256: claimSHA, ExpectedCurrentTargetSHA: targetSHA, ExpectedSourceSHAs: expectedSourceSHAs,
				Model: model, AgentRuntime: runtime, AgentID: agentID, Initiator: inv.bindings.Initiator(command), CLI: cli, Provider: provider,
				SessionRequired: identity.Registered, Timeout: timeout, Retry: retry, Progress: campaign.Reporter(),
			})
			status := refresh.Status
			if status == "" {
				status = "failed"
			}
			campaign.Finish(status)
			if err != nil {
				return err
			}
			if format == "json" {
				encoder := json.NewEncoder(command.OutOrStdout())
				encoder.SetIndent("", "  ")
				return encoder.Encode(refresh)
			}
			_, err = fmt.Fprintf(command.OutOrStdout(), "%-18s %s\n%-18s %s\n%-18s %s\n%-18s %s\n", "status:", refresh.Status, "conflict receipt:", refresh.ReceiptPath, "candidate:", refresh.Candidate.Worktree, "current target:", refresh.CurrentTargetSHA)
			if !apply {
				_, _ = fmt.Fprintln(command.OutOrStdout(), "dry-run only, pass --apply to create the receipt-bound replacement candidate")
			}
			return err
		},
	}
	command.Flags().BoolVar(&apply, "apply", false, "create the distinct WB-managed replacement candidate")
	command.Flags().StringVar(&actor, "actor", "", "required with --apply: trusted operator or agent identity")
	command.Flags().StringVar(&reason, "reason", "", "required with --apply: bounded audited recovery reason")
	command.Flags().StringVar(&receiptSHA, "expected-receipt-sha256", "", "required SHA256 of the immutable conflict receipt")
	command.Flags().StringVar(&claimSHA, "expected-immutable-claim-sha256", "", "required SHA256 of the immutable conflict candidate Work Log claim")
	command.Flags().StringVar(&targetSHA, "expected-current-target", "", "required exact current remote target SHA")
	command.Flags().StringSliceVar(&expectedSourceSHAs, "expected-source-sha", nil, "required expected SHA for each receipted source, in argument order")
	command.Flags().StringVar(&model, "model", "", "model identity recorded in the new candidate Work Log")
	command.Flags().StringVar(&runtime, "agent-runtime", "", "agent runtime recorded in the new candidate Work Log")
	command.Flags().StringVar(&agentID, "agent-id", "", "agent identity recorded in the new candidate Work Log")
	command.Flags().StringVar(&cli, "cli", "wb", "CLI identity recorded in the new candidate Work Log")
	command.Flags().StringVar(&provider, "provider", "", "routing or billing provider identity, never a credential")
	command.Flags().BoolVar(&showProgress, "progress", false, "show progress on stderr while creating the replacement")
	command.Flags().DurationVar(&timeout, "timeout", 8*time.Minute, "bounded Git operation timeout")
	command.Flags().IntVar(&retry, "retry", 0, "retry transient Git command failures")
	command.Flags().StringVar(&format, "format", "text", "stdout format: text or json")
	addMergeAdmissionFlags(command)
	return command
}

func bindWorktreeMergeFlags(command *cobra.Command, flags *worktreeMergeFlags, prepare, land, cleanupDefault bool) {
	if prepare {
		command.Flags().StringVar(&flags.target, "target", "", "target branch; defaults to the remote default branch")
		command.Flags().StringVar(&flags.model, "model", "unknown", "model identity recorded in the candidate Work Log")
		command.Flags().StringVar(&flags.runtime, "agent-runtime", "wb", "agent runtime recorded in the candidate Work Log")
		command.Flags().StringVar(&flags.agentID, "agent-id", "", "agent identity recorded in the candidate Work Log")
		command.Flags().StringVar(&flags.cli, "cli", "wb", "CLI identity recorded in the candidate Work Log")
		command.Flags().StringVar(&flags.provider, "provider", "", "routing or billing provider identity, never a credential")
		command.Flags().DurationVar(&flags.prepareTimeout, "prepare-timeout", 0, "optional overall prepare deadline; zero keeps the existing behavior")
		command.Flags().DurationVar(&flags.checkTimeout, "check-timeout", 0, "optional logical validation-check deadline; zero keeps the existing behavior")
		command.Flags().DurationVar(&flags.shardAttemptTimeout, "shard-attempt-timeout", 0, "optional process-isolated Go test shard-attempt deadline; zero keeps the existing behavior")
		if !land {
			// A standalone prepare has no later `land` call to resolve the
			// route: it must decide for itself whether local validation may be
			// deferred to the pull-request route's authoritative CI. See
			// resolveWorktreeMergeValidationPlan and sneat-dev/wb#591.
			command.Flags().StringVar(&flags.route, "route", "auto", "merge route: auto, direct, or pr; a standalone prepare validates locally regardless of route unless this is explicitly pr, since local validation defers to the pull-request route's authoritative CI only when this call itself intends to land through it")
		}
	}
	if land {
		command.Flags().StringVar(&flags.route, "route", "auto", "landing route: auto, direct, or pr")
		command.Flags().BoolVar(&flags.cleanup, "cleanup", cleanupDefault, "after remote receipt and canonical synchronization, retire absorbed managed assets")
		command.Flags().BoolVar(&flags.allowUnfenced, "allow-unfenced", false, "use observed exact-head checks when the target has no server-enforced strict up-to-date fence; persisted for resume")
		command.Flags().StringVar(&flags.onFailure, "on-failure", "stop", "post-landing failure action: stop or prepare a forward revert")
		command.Flags().DurationVar(&flags.interval, "check-interval", githubchecks.DefaultCheckPollInterval, "foreground interval between exact GitHub check observations (a checks-bearing terminal set's confirming reread waits at most 15s)")
	}
	command.Flags().DurationVar(&flags.timeout, "timeout", 8*time.Minute, "bounded command and check wait duration")
	command.Flags().IntVar(&flags.retry, "retry", 0, "retry transient command failures")
	command.Flags().StringVar(&flags.format, "format", "text", "stdout format: text or json")
	command.Flags().BoolVar(&flags.progress, "progress", false, "show progress on stderr even when it is not a terminal")
	command.Flags().BoolVar(&flags.allowSaturatedHost, "allow-saturated-host", false, "admit candidate validation even when the host's load average exceeds the admission.load_floor in wb.yaml (default: 2x runtime.NumCPU()); the check is disabled automatically in CI (CI=true/GITHUB_ACTIONS=true) and can be disabled or overridden with WB_ADMISSION_LOAD_FLOOR (0 disables, a positive number sets the floor)")
	command.Flags().BoolVar(&flags.validateLocally, "validate-locally", false, "always run local candidate validation, even when the pull-request route's authoritative, non-empty, server-fenced required-check policy would otherwise defer it to CI")
	command.Flags().StringVar(&flags.directCIPullRequest, "defer-direct-ci-pr", "", "for --route direct, defer local validation only when this open target-head PR's exact Go CI aggregate and coverage jobs can be proved after the push")
	command.Flags().BoolVar(&flags.takeOverLane, "take-over-lane", false, "override a refused landing lane held by a different WB session; requires --lane-reason <text>, which is recorded on the lane and the receipt")
	command.Flags().StringVar(&flags.laneReason, "lane-reason", "", "required with --take-over-lane: why a landing lane held by a different session is being taken over")
}

func validateWorktreeMergeFlags(flags worktreeMergeFlags) error {
	if err := shared.RequireOutputFormat(flags.format, "text", "json"); err != nil {
		return err
	}
	switch orchestrate.WorktreeMergeRoute(flags.route) {
	case "", orchestrate.WorktreeMergeRouteAuto, orchestrate.WorktreeMergeRouteDirect, orchestrate.WorktreeMergeRoutePullRequest:
	default:
		return fmt.Errorf("unsupported --route %q; use auto, direct, or pr", flags.route)
	}
	if flags.onFailure != "" && flags.onFailure != "stop" && flags.onFailure != "revert" {
		return fmt.Errorf("unsupported --on-failure %q; use stop or revert", flags.onFailure)
	}
	if flags.stopBeforeMerge && orchestrate.WorktreeMergeRoute(flags.route) != orchestrate.WorktreeMergeRoutePullRequest {
		return fmt.Errorf("--stop-before-merge requires --route pr")
	}
	if flags.stopBeforeMerge && flags.cleanup {
		return fmt.Errorf("--stop-before-merge cannot be combined with --cleanup")
	}
	if flags.directCIPullRequest != "" && (orchestrate.WorktreeMergeRoute(flags.route) != orchestrate.WorktreeMergeRouteDirect || flags.validateLocally || flags.allowUnfenced) {
		return fmt.Errorf("--defer-direct-ci-pr requires --route direct and cannot combine with --validate-locally or --allow-unfenced")
	}
	if flags.retry < 0 || flags.timeout <= 0 || flags.prepareTimeout < 0 || flags.checkTimeout < 0 || flags.shardAttemptTimeout < 0 {
		return fmt.Errorf("--timeout must be positive; --prepare-timeout, --check-timeout, and --shard-attempt-timeout must not be negative; --retry must not be negative")
	}
	if flags.takeOverLane && strings.TrimSpace(flags.laneReason) == "" {
		return fmt.Errorf("--take-over-lane requires --lane-reason <text>")
	}
	return nil
}

func prepareMergeOptions(inv *mergeInvocation, flags worktreeMergeFlags, sources []string, reporter progress.Reporter, admission *orchestrate.WorktreeMergeHostLoadAdmission, requireAdmission func() (*orchestrate.WorktreeMergeHostLoadAdmission, error)) orchestrate.WorktreeMergePrepareOptions {
	return orchestrate.WorktreeMergePrepareOptions{ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Sources: sources, Target: flags.target,
		Model: flags.model, AgentRuntime: flags.runtime, AgentID: flags.agentID, CLI: flags.cli, Provider: flags.provider,
		Timeout: flags.timeout, Retry: flags.retry, PrepareTimeout: flags.prepareTimeout, CheckTimeout: flags.checkTimeout, ShardAttemptTimeout: flags.shardAttemptTimeout,
		Progress: reporter, ProgressRequested: flags.progress, RebatchReceipt: flags.rebatchReceipt, RebatchPublishedTargetSHA: flags.rebatchPublishedTargetSHA, RebatchAuditOnly: flags.rebatchAuditOnly, HostLoadAdmission: admission,
		RequireHostLoadAdmission: requireAdmission,
		Route:                    orchestrate.WorktreeMergeRoute(flags.route), ValidateLocally: flags.validateLocally, DirectCIPullRequest: flags.directCIPullRequest,
		Lane: inv.bindings.LaneRequest(inv.runtime.Flags().ProjectsRoot, "wb worktree merge prepare", flags.laneReason, flags.takeOverLane)}
}

func landMergeOptions(inv *mergeInvocation, flags worktreeMergeFlags, receipt string, reporter progress.Reporter, admission *orchestrate.WorktreeMergeHostLoadAdmission, errOut io.Writer) orchestrate.WorktreeMergeLandOptions {
	return orchestrate.WorktreeMergeLandOptions{ProjectsRoot: inv.runtime.Flags().ProjectsRoot, Receipt: receipt,
		Route: orchestrate.WorktreeMergeRoute(flags.route), Cleanup: flags.cleanup, AllowUnfenced: flags.allowUnfenced, OnFailure: flags.onFailure,
		ValidateLocally: flags.validateLocally, DirectCIPullRequest: flags.directCIPullRequest,
		Timeout: flags.timeout, Retry: flags.retry, PrepareTimeout: flags.prepareTimeout, CheckTimeout: flags.checkTimeout,
		ShardAttemptTimeout: flags.shardAttemptTimeout, CheckPollInterval: flags.interval, Progress: reporter, ProgressRequested: flags.progress,
		Lane:            inv.bindings.LaneRequest(inv.runtime.Flags().ProjectsRoot, "wb worktree merge land", flags.laneReason, flags.takeOverLane),
		StopBeforeMerge: flags.stopBeforeMerge, HostLoadAdmission: admission, CheckoutUpdated: inv.bindings.CheckoutUpdated(errOut)}
}

// hostLoadCheckSkippable reports whether a land/resume step for receipt will
// neither run local CPU-heavy validation nor push a fresh candidate, so
// gating it on host load would only refuse work that cannot add load. Four
// shapes qualify: a receipt already complete (nothing left to do); a receipt
// whose exact candidate SHA is already published in an open pull request and
// already validated (only remote observation/merge is left); a receipt whose
// exact candidate SHA was deferred to the pull-request route's authoritative
// CI (sneat-dev/wb#591) rather than validated locally at all; and a receipt
// whose candidate was just advanced by an engine-driven server-side update
// (TargetRefreshes), where the published head is already the current
// candidate SHA and only remote observation/merge is left. Every other
// status — preparing, validation_failed, checks_pending, a stale-candidate
// published receipt, etc. — still re-validates or otherwise does CPU-heavy
// work locally, so the check still applies to it.
//
// validateLocally, allowUnfenced, and requestedRoute are this call's own
// --validate-locally, --allow-unfenced, and --route flags (minor finding,
// sneat-dev/wb#591 red-team follow-up): --validate-locally and --route
// direct both force a real local validation run regardless of any deferral
// recorded on the receipt, and --allow-unfenced tells ciwait it may accept
// an unfenced or unreadable required-check policy as a merge gate -- the
// exact opposite of the authoritative fence deferral relies on -- so this
// call is never skippable when any of the three is set (Minor 10, round 3:
// --allow-unfenced was missing from this list).
func hostLoadCheckSkippable(receipt orchestrate.WorktreeMergeReceipt, validateLocally, allowUnfenced bool, requestedRoute orchestrate.WorktreeMergeRoute) bool {
	if receipt.Status == orchestrate.WorktreeMergeComplete {
		return true
	}
	if validateLocally || allowUnfenced {
		return false
	}
	if requestedRoute == "" || requestedRoute == orchestrate.WorktreeMergeRouteAuto {
		if receipt.ValidationDeferral != nil && receipt.ValidationDeferral.Route == orchestrate.WorktreeMergeRouteDirect {
			requestedRoute = orchestrate.WorktreeMergeRouteDirect
		}
	}
	if requestedRoute == orchestrate.WorktreeMergeRouteDirect {
		deferral := receipt.ValidationDeferral
		return deferral != nil && deferral.Route == orchestrate.WorktreeMergeRouteDirect && deferral.CandidateSHA == receipt.Candidate.SHA &&
			deferral.DirectCIPullRequest != "" && receipt.Validation.Status == quality.StatusSkipped
	}
	if strings.TrimSpace(receipt.PullRequest) == "" || receipt.Candidate.SHA == "" {
		return false
	}
	if deferral := receipt.ValidationDeferral; deferral != nil &&
		deferral.Route == orchestrate.WorktreeMergeRoutePullRequest &&
		deferral.CandidateSHA == receipt.Candidate.SHA &&
		receipt.Validation.Status == quality.StatusSkipped {
		return true
	}
	if len(receipt.TargetRefreshes) > 0 && receipt.PublishedCandidateSHA == receipt.Candidate.SHA {
		return true
	}
	return receipt.ValidationIdentity != nil &&
		receipt.ValidationIdentity.CandidateSHA == receipt.Candidate.SHA &&
		receipt.Validation.Status == quality.StatusPassed
}

func newWorktreeMergeProgress(inv *mergeInvocation, command *cobra.Command, flags worktreeMergeFlags) *cliprogress.Campaign {
	interactive := console.Interactive(command.ErrOrStderr(), inv.runtime.Flags().NonInteractive)
	out := cliprogress.Output(command.ErrOrStderr(), interactive)
	// --quiet wins over --progress: a caller who asked for the outcome alone
	// gets it, and the persisted resume command still carries --progress.
	return cliprogress.NewCampaignWithHeartbeat(out, !inv.runtime.Flags().Quiet, "worktree merge", cliprogress.Heartbeat)
}

func finishWorktreeMergeProgress(campaign *cliprogress.Campaign, receipt orchestrate.WorktreeMergeReceipt, err error) {
	if err != nil {
		status := strings.TrimSpace(string(receipt.Status))
		if status == "" {
			status = "failed"
		}
		campaign.Finish(status)
		return
	}
	status := strings.TrimSpace(string(receipt.Status))
	if status == "" {
		status = "completed"
	}
	campaign.Finish(status)
}

func writeWorktreeMergeReceipt(writer io.Writer, format string, receipt orchestrate.WorktreeMergeReceipt) error {
	if format == "json" {
		encoder := json.NewEncoder(writer)
		encoder.SetIndent("", "  ")
		return encoder.Encode(receipt)
	}
	if _, err := fmt.Fprintf(writer, "status: %s\nrepository: %s\ntarget: %s\ncandidate: %s\nreceipt: %s\nresume: wb %s\n",
		receipt.Status, receipt.Repository, receipt.Target, receipt.Candidate.SHA, receipt.ReceiptPath, strings.Join(receipt.ResumeArgs, " ")); err != nil {
		return err
	}
	if admission := receipt.HostLoadAdmission; admission != nil {
		if _, err := fmt.Fprintf(writer, "host_load_admission: load=%.2f floor=%.2f overridden=%t checked_at=%s\n",
			admission.Load, admission.Floor, admission.Overridden, admission.CheckedAt.Format(time.RFC3339)); err != nil {
			return err
		}
	}
	for _, finding := range receipt.Findings {
		if _, err := fmt.Fprintf(writer, "finding: %s: %s\n", finding.Code, finding.Message); err != nil {
			return err
		}
	}
	if receipt.Umbrella != "" {
		if _, err := fmt.Fprintf(writer, "umbrella: %s\n", receipt.Umbrella); err != nil {
			return err
		}
	}
	return nil
}

func addMergeAdmissionFlags(command *cobra.Command) {
	if command.Flags().Lookup("mode") == nil {
		command.Flags().String("mode", "auto", "execution mode: auto, agent (requires a live registered session), or manual (requires --initiator)")
	}
	if command.Flags().Lookup("initiator") == nil {
		command.Flags().String("initiator", "", "human or agent that authorized a manual mutation")
	}
}
