package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"

	"github.com/sneat-dev/wb/internal/mechanicalchange"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/landinglane"
	"github.com/sneat-dev/wb/internal/progress"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/streams"
	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// PullRequestLand is the deterministic replacement for the sequence an operator
// or an agent otherwise performs by hand: view the pull request, poll its
// checks until they settle, merge it, verify the merge reached the base, delete
// the branch, and retire the worktree that produced it.
//
// Every one of those steps is a place the hand-run sequence goes wrong, and the
// measured failure is specific: the merge stage of the existing verb broke on
// the installed `gh`, so operators used raw `gh pr merge`, and the opt-in
// cleanup that should have retired the worktree simply never ran. Cleanup is
// therefore the default here, `--keep` is the only way out of it, and every
// GitHub call goes through `gh api` so no newer client is required.

// LandRefusal codes are the machine-readable half of a refusal. A caller
// branches on these rather than on prose.
const (
	LandRefusalDraft             = "draft-pull-request"
	LandRefusalNotOpen           = "pull-request-not-open"
	LandRefusalLocked            = "pull-request-locked"
	LandRefusalHeadMoved         = "head-moved"
	LandRefusalNotMergeable      = "not-mergeable"
	LandRefusalUnapprovedPatch   = "unapproved-patch-set"
	LandRefusalChecksPending     = "checks-pending"
	LandRefusalChecksFailed      = "checks-failed"
	LandRefusalMergeRejected     = "merge-rejected"
	LandRefusalLandingUnverified = "landing-unverified"
	LandRefusalUnfencedTarget    = "target-has-no-strict-fence"
	LandRefusalCanonicalSync     = "canonical-sync-blocked"
	// LandRefusalLandingLaneHeld reports that a different live WB session
	// already owns the (repository, target) landing lane. See
	// internal/landinglane and LaneGuardRequest.
	LandRefusalLandingLaneHeld = "landing-lane-held"
	// LandRefusalReviewCommentEmpty reports that the identity form of
	// --approved-by was given with no --review-comment/--review-comment-file
	// text, or an empty one (#604).
	LandRefusalReviewCommentEmpty = "review-comment-empty"
	// LandRefusalBranchRetirement marks a merged pull request whose source
	// branch could not be retired on origin.
	LandRefusalBranchRetirement = "branch-retirement-failed"
	// LandRefusalWaiveReasonEmpty reports that --waive-check was passed with an
	// empty --waive-reason, or --waive-reason without any --waive-check.
	LandRefusalWaiveReasonEmpty = "waive-reason-empty"
	// LandRefusalWaivedCheckRequired reports that a check named in --waive-check
	// is required by the target branch policy.
	LandRefusalWaivedCheckRequired = "waived-check-required"
	// LandRefusalWaivedCheckGreen reports that a check named in --waive-check
	// passed on the target branch tip.
	LandRefusalWaivedCheckGreen = "waived-check-green-on-target"
	// LandRefusalWaivedCheckAbsent reports that a check named in --waive-check
	// was not observed on the target branch tip.
	LandRefusalWaivedCheckAbsent = "waived-check-absent-on-target"
	// LandRefusalWaivedCheckMismatch reports that a check named in --waive-check
	// failed on the target branch tip with a different conclusion.
	LandRefusalWaivedCheckMismatch = "waived-check-conclusion-mismatch"
	// LandRefusalWaivedCheckNotFailed reports that a check named in --waive-check
	// did not fail or cancel on the pull request head.
	LandRefusalWaivedCheckNotFailed = "waived-check-not-failed"
	// LandRefusalWaivedCheckTargetUnfenced reports that the target branch has no
	// server-enforced required checks, so non-required waivers cannot be judged.
	LandRefusalWaivedCheckTargetUnfenced = "waived-check-target-unfenced"
)

// LandOutcome is the envelope outcome. It maps onto the exit-code contract:
// success is 0, findings is 1, refused is 2, and landed-incomplete is 3.
type LandOutcome string

const (
	LandSuccess  LandOutcome = "success"
	LandFindings LandOutcome = "findings"
	LandRefused  LandOutcome = "refused"
	// LandLandedIncomplete means the merge reached the base branch and was
	// verified there, but a step after it (canonical sync, branch retirement,
	// worktree cleanup) did not finish. It is not "not landed": re-running the
	// resume command finishes the tail (sneat-dev/wb#824).
	LandLandedIncomplete LandOutcome = "landed-incomplete"
)

// ExitLandedIncomplete is the exit status of a landing whose merge succeeded
// but whose follow-up did not finish. It is distinct from 1 ("not landed, see
// the finding") so a caller never re-lands, re-reviews or reverts work that is
// already on the base branch.
const ExitLandedIncomplete = 3

// PullRequestLandOptions identifies one pull request to land.
type PullRequestLandOptions struct {
	Repository   string
	PullRequest  string
	ProjectsRoot string
	// SourceWorktree is an explicit registered producer for already-merged PR recovery only.
	SourceWorktree string
	// Keep retains the task's worktrees and claims. Cleanup is the default
	// precisely because the opt-in form was never passed.
	Keep bool
	// ApprovedBy records the review that authorized a non-mechanical change.
	// It is one of: an existing file path or a pull-request comment URL
	// (unchanged, back-compatible); the literal "ci"; or a reviewer identity
	// `{model}[@{harness}[@{session}]]`, which requires ReviewComment or
	// ReviewCommentFile and causes WB to post the review as a PR comment and
	// bind it to the exact head it reviewed (#604, #586).
	ApprovedBy string
	// ReviewComment is the review text for the identity form of ApprovedBy.
	// Mutually exclusive with ReviewCommentFile; the caller validates that.
	ReviewComment string
	// ReviewCommentFile is a path to the review text for the identity form
	// of ApprovedBy.
	ReviewCommentFile string
	// MergeMethod is merge by default: preserve commits and the reviewed PR boundary.
	MergeMethod string
	// MergeMethodExplicit distinguishes an operator-selected method from the merge
	// default. KeepCommits requires an explicitly selected squash hybrid.
	MergeMethodExplicit bool
	// Subject overrides the explicit squash commit subject. The default is the pull
	// request's own title, which is the thing GitHub will otherwise replace
	// with the branch's first commit subject.
	Subject string
	// KeepCommits names source commits that must land as their own commits
	// instead of being folded into the aggregate. Reason is mandatory with it:
	// the exception has to be justified in the history it creates.
	KeepCommits []string
	Reason      string
	// BuildCommand overrides the per-kept-commit build guard. Empty uses the
	// repository's own target, which is `go build ./...` for a Go module.
	BuildCommand []string
	// AllowUnfenced lands on observed checks alone, where the target branch has
	// no server-enforced strict up-to-date policy. Without such a fence, green
	// checks prove the head was green, not that it is still green against the
	// target the merge will use, so this is an explicit widening rather than a
	// default — and the receipt records that it was used.
	AllowUnfenced bool
	// Slice is the total foreground wait budget retained under its historical
	// name for API compatibility. A landing may outlive the bounded CI waiter:
	// WB divides this budget into exact-identity observation slices instead of
	// rejecting an otherwise valid long-running landing.
	Slice             time.Duration
	CheckPollInterval time.Duration
	Progress          func(githubchecks.PullRequestWaitProgress)
	OperationProgress progress.Reporter
	// Events receives one structured record per invocation, whatever the
	// outcome. A refusal is the most useful event of all — it is the one that
	// says a verb was reached and declined — so `--keep` and every refusal
	// write one too. A nil appender discards.
	Events streams.EventAppender
	// Stream names the stream this landing belongs to, when it belongs to one.
	Stream string
	Now    func() time.Time
	// NoUpdateBranch keeps the historical behaviour of refusing a candidate
	// that is behind the target instead of bringing it up to date. The default
	// updates, because a target with a strict up-to-date policy puts every
	// candidate behind whenever anything else lands, and refusing then costs a
	// manual merge plus a full fresh CI cycle.
	NoUpdateBranch bool
	// NoAutoMerge stops the shared landing engine arming GitHub auto-merge.
	// wb pr land always sets it: it never hands the merge to GitHub, because
	// GitHub would merge whatever head next passes the required checks — a
	// fix or a conflict resolution nobody reviewed. It waits for the checks
	// and merges the reviewed head itself, with the head SHA as a lease. The
	// worktree-merge PR route still arms unless it is set.
	NoAutoMerge bool
	WaiveChecks []string
	WaiveReason string
	// WaiveBaseline names a first-parent ancestor of the target tip to judge
	// a waived check against when the tip has no terminal run of it.
	WaiveBaseline string
	// WaiveAggregates names aggregator checks waived because every failed
	// input of their workflow job's needs: is itself waived.
	WaiveAggregates []string
	// commitParents and aggregateNeeds are test seams for the waiver's
	// first-parent walk and workflow read; nil uses GitHub.
	commitParents  func(ctx context.Context, repository, sha string) ([]string, error)
	aggregateNeeds func(ctx context.Context, repository, headSHA string, check githubchecks.RemoteCheck) (string, []string, error)
	// readPullRequest is the waiver's merged-by-GitHub re-read seam; nil
	// reads GitHub.
	readPullRequest func(ctx context.Context, repository, selector string) (githubchecks.PullRequestView, error)
	// promotePorts is the promotion-landing seam; nil reads GitHub.
	promotePorts *promoteLandingPorts
	// laneCleanup is the automatic lane-cleanup seam; nil uses worktrees.
	laneCleanup *laneCleanupPorts
	// pullRequestsOnto is the seam for "has any pull request targeted the
	// head branch"; nil reads GitHub.
	pullRequestsOnto func(ctx context.Context, repository, branch string) (int, error)
	// sourceCommits are the pull request's commits when this invocation
	// already read them; the retention decision reads them otherwise.
	sourceCommits []SourceCommit
	// Lane optionally names the acquiring session for the landing-lane
	// ownership guard (see LaneGuardRequest in internal/orchestrate). Left
	// zero, no guard runs — existing direct callers are unaffected.
	Lane            LaneGuardRequest
	CheckoutUpdated func(context.Context, CheckoutUpdate)
	// mergeAttempted is a test seam recording that the merge write was issued.
	beforeMerge func()
	// observeForeignMerge is set by wb pr land, which never arms auto-merge:
	// a wait that does not pass re-reads the pull request, because an
	// auto-merge someone else enabled (at any time) may have merged it, and
	// the engine then returns the merged view so the receipt names the head
	// GitHub merged. The worktree-merge route leaves it unset.
	observeForeignMerge bool
	// headUpdated is called by the shared awaitLandablePullRequest engine
	// after every successful update-branch and re-read, with the previous
	// and the updated head SHA. A non-nil error aborts the wait and is
	// returned to the caller unchanged. `wb pr land` leaves it nil; the
	// worktree-merge PR route uses it to persist the receipt's advanced
	// target/candidate before fast-forwarding the local candidate worktree.
	headUpdated func(previous, updated string) error
	// git overrides this package's Git port (ports.go); nil uses defaultGit.
	// A unit test sets this to a *gitclitest.Fake so a landing that reaches
	// the migrated call sites (spec/plans/coverage-to-100 task-17) never
	// starts a real process, without mutating any shared package state --
	// following internal/streams/ports.go's engine.Git struct-field
	// precedent rather than a package-level mutable var. See the git()
	// accessor below.
	git Git
	// run overrides this package's generic command runner (ports.go); nil
	// uses defaultRunner. A unit test sets this to a runnertest.Fake for the
	// same reason as git above.
	run runner.Runner
	// Inspector overrides the check policy and check inspection seam. Nil
	// uses defaultChecksPolicyInspectorInstance.
	Inspector ChecksPolicyInspector
	// Requeue lets a merge-queue landing enqueue a head the queue already
	// removed. Without it a removal nobody watched is reported instead, so a
	// resume never re-runs a failing merge group on its own.
	Requeue bool
	// releaseLane frees the landing lane once the pull request is queued:
	// from then on the queue serializes the target. Nil keeps the lane.
	releaseLane func()
	// mergeQueue is the target's merge queue, when its active rules require
	// one. A landing with it set never arms auto-merge, never updates the
	// branch and never calls a merge endpoint: it enqueues (pr_land_merge_queue.go).
	mergeQueue *githubchecks.MergeQueuePolicy
	// UmbrellaProviders overrides the umbrella provider registry; nil uses
	// umbrella.DefaultProviders(nil).
	UmbrellaProviders *umbrella.Registry
}

// resolveGit returns options.git, falling back to defaultGit (ports.go) when
// the caller left it nil -- production's implicit choice, and every existing
// caller's behaviour before task-17 introduced this seam.
func (options PullRequestLandOptions) resolveGit() Git {
	if options.git != nil {
		return options.git
	}
	return defaultGit
}

// resolveRunner returns options.run, falling back to defaultRunner
// (ports.go) when the caller left it nil.
func (options PullRequestLandOptions) resolveRunner() runner.Runner {
	if options.run != nil {
		return options.run
	}
	return defaultRunner
}

func (options PullRequestLandOptions) resolveInspector() ChecksPolicyInspector {
	if options.Inspector != nil {
		return options.Inspector
	}
	return defaultChecksPolicyInspectorInstance
}

// PullRequestLandResult is the receipt, and the JSON envelope.
type PullRequestLandResult struct {
	SchemaVersion int         `json:"v"`
	Verb          string      `json:"verb"`
	Outcome       LandOutcome `json:"outcome"`
	RefusalCode   string      `json:"refusal_code,omitempty"`
	// SanctionedCommand is the exact command that satisfies the guard that
	// fired. A refusal an agent cannot resolve becomes a hand-written
	// workaround, which is how the cleanup path was bypassed in the first place.
	SanctionedCommand string `json:"sanctioned_command,omitempty"`
	// AutoMergeArmed records that this invocation armed GitHub auto-merge.
	// wb pr land never arms it (see NoAutoMerge), so it stays false; the
	// field remains for the JSON contract. Evidence "merged_by" says when an
	// auto-merge someone else enabled performed the merge.
	AutoMergeArmed bool   `json:"auto_merge_armed,omitempty"`
	Reason         string `json:"reason,omitempty"`

	Repository  string `json:"repository"`
	PullRequest int    `json:"pull_request"`
	URL         string `json:"url,omitempty"`
	Title       string `json:"title,omitempty"`
	HeadRef     string `json:"head_ref,omitempty"`
	HeadSHA     string `json:"head_sha,omitempty"`
	BaseRef     string `json:"base_ref,omitempty"`
	MergeSHA    string `json:"merge_sha,omitempty"`
	Subject     string `json:"subject,omitempty"`

	// Mechanical records the diff-derived classification and the files it was
	// derived from, so a reader can check the judgement rather than trust it.
	Mechanical   bool     `json:"mechanical"`
	ChangedFiles []string `json:"changed_files,omitempty"`
	NonManifest  []string `json:"non_manifest_files,omitempty"`
	ApprovedBy   string   `json:"approved_by,omitempty"`
	// Reviewer, ReviewedHeadSHA, ReviewDigest, ReviewCommentURL, and
	// SelfReview are the #604/#586 receipt fields: the full reviewer
	// identity triple, the exact head it reviewed, a digest of the review
	// text, the posted comment's URL (identity form only), and whether the
	// reviewer identity fully matches this session's own (see
	// currentSessionIdentity).
	Reviewer         string `json:"reviewer,omitempty"`
	ReviewedHeadSHA  string `json:"reviewed_head,omitempty"`
	ReviewDigest     string `json:"review_digest,omitempty"`
	ReviewCommentURL string `json:"review_comment_url,omitempty"`
	SelfReview       bool   `json:"self_review,omitempty"`
	// ReviewBound is nil (omitted from JSON) when no review applied at all
	// (a mechanical landing, round 3 minor 7). Once a review did apply, it
	// is a pointer to false when the recorded review named no commit to
	// bind to, or when the binding could not be verified (#586's
	// warn-still-land design, founder-decided 2026-09-18) — the landing
	// proceeds either way, this is never a refusal — but Evidence["review"]
	// carries the informational finding so the gap is visible rather than
	// silent. It is a pointer to true only once the binding is positively
	// confirmed.
	ReviewBound *bool `json:"review_bound,omitempty"`
	// Closes lists the issues GitHub's own closingIssuesReferences reports
	// this landing closes (#615). Empty is reported as the informational
	// "no linked issue" finding in Evidence["closes"], never a refusal.
	Closes []int `json:"closes,omitempty"`

	Checks       *githubchecks.PullRequestWaitResult `json:"checks,omitempty"`
	WaivedChecks []WaivedCheck                       `json:"waived_checks,omitempty" yaml:"waived_checks,omitempty"`

	BranchDeleted bool `json:"branch_deleted"`
	// HeadRetained says why the head branch was kept after landing: a
	// long-lived integration branch is never retired.
	HeadRetained  string `json:"head_retained,omitempty"`
	LandingOnBase bool   `json:"landing_on_base"`
	CanonicalSync string `json:"canonical_sync,omitempty"`
	// LocalSync records the outcome of fast-forwarding the local WB worktree
	// (if any) after a server-side update-branch, or the reason it was left
	// alone (#611). Empty when no worktree holds the branch.
	LocalSync string `json:"local_sync,omitempty"`
	// Commits pairs every source commit with the commit that landed it, and
	// marks the ones kept separate. GitHub's rebase merge rewrites the SHAs, so
	// after landing this pairing is the only way back to the originals.
	Commits      []LandedCommit `json:"commits,omitempty"`
	KeptCommits  []string       `json:"kept_commits,omitempty"`
	KeepReason   string         `json:"keep_reason,omitempty"`
	CleanedTasks []string       `json:"cleaned_tasks,omitempty"`
	// ResumeCommand is the exact command that finishes a landing whose merge
	// succeeded but whose follow-up did not (outcome landed-incomplete).
	ResumeCommand  string   `json:"resume_command,omitempty"`
	CleanupReports []string `json:"cleanup_reports,omitempty"`
	Kept           bool     `json:"kept"`

	// ManualEquivalent is the ordered list of calls a caller would otherwise
	// have made. SavedToolCalls is that count minus one — the one call they
	// made instead.
	ManualEquivalent    []string `json:"manual_equivalent"`
	SavedToolCalls      int      `json:"saved_tool_calls"`
	SavedTokensEstimate int      `json:"saved_tokens_est"`
	// AbsorbedPolls counts the check observations the verb waited through.
	// Absorbing a poll loop is the largest single saving it makes.
	AbsorbedPolls int `json:"absorbed_polls"`

	Evidence map[string]string `json:"evidence,omitempty"`

	// LaneOwner is the landing-lane record this landing acquired, when the
	// caller populated Lane. It is nil when no guard ran.
	LaneOwner *landinglane.Record `json:"lane_owner,omitempty"`

	// MergeQueue is set when the target requires GitHub's merge queue, which
	// then performed the merge instead of WB.
	MergeQueue *MergeQueueReceipt `json:"merge_queue,omitempty"`
	// Promotion is what WB verified when this pull request promotes an
	// integration branch.
	Promotion *PromotionReceipt `json:"promotion,omitempty"`
	// LaneCleanup is what a landed promotion retired or kept of the lane-cut
	// tasks it carried in (spec/features/lane-cut, REQ lane-cut-cleanup).
	LaneCleanup []LaneCleanup `json:"lane_cleanup,omitempty"`
	// Umbrella is the canonical typed umbrella reference updated by this landing.
	Umbrella string `json:"umbrella,omitempty"`
}

// ExitCode maps the outcome onto WB's exit contract.
func (result PullRequestLandResult) ExitCode() int {
	switch result.Outcome {
	case LandSuccess:
		return 0
	case LandRefused:
		return 2
	case LandLandedIncomplete:
		return ExitLandedIncomplete
	default:
		return 1
	}
}

// WaivedCheck records one GitHub check whose failure was waived against target tip.
type WaivedCheck struct {
	Name       string `json:"name" yaml:"name"`
	Conclusion string `json:"conclusion" yaml:"conclusion"`
	TargetSHA  string `json:"target_sha" yaml:"target_sha"`
	Reason     string `json:"reason" yaml:"reason"`
	// BaselineSHA is the commit the failure was matched on: the target tip,
	// or a first-parent ancestor when the tip had no terminal run.
	BaselineSHA   string `json:"baseline_sha,omitempty" yaml:"baseline_sha,omitempty"`
	BaselineIsTip bool   `json:"baseline_is_tip" yaml:"baseline_is_tip"`
	// Authority is what made the waiver evaluable: the target's
	// server-enforced required policy, or an explicit --allow-unfenced.
	Authority string `json:"authority,omitempty" yaml:"authority,omitempty"`
	// WaivedBy is "aggregation" for a --waive-aggregate, with the inputs
	// read from Workflow's needs: at the pull request head.
	WaivedBy string   `json:"waived_by,omitempty" yaml:"waived_by,omitempty"`
	Inputs   []string `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Workflow string   `json:"workflow,omitempty" yaml:"workflow,omitempty"`
}

// perCallTokenOverhead is the estimated prompt-and-response cost of one tool
// call an agent does not have to make. It is deliberately conservative and is
// always displayed as an estimate; a calibration pass against harness truth is
// a later phase.
const perCallTokenOverhead = 400

// LandPullRequest verifies, merges, and tidies up after one pull request.
func LandPullRequest(ctx context.Context, options PullRequestLandOptions) (result PullRequestLandResult, err error) {
	started := time.Now()
	telemetry := &githubobserver.RetryTelemetry{}
	ctx = githubobserver.WithRetryTelemetry(ctx, telemetry)
	defer func() {
		if telemetry.Count > 0 {
			result.Evidence["github_read_retries"] = fmt.Sprintf("%d (last: %s)", telemetry.Count, telemetry.LastReason)
		}
		// A single transient GitHub read failure recovers in-process (see
		// githubobserver); only exhausting every in-process retry reaches
		// here, and the exact resume command replaces the raw "start over"
		// an agent would otherwise have to guess at.
		err = withPullRequestLandResumeGuidance(err, options, result)
		// Every outcome leaves exactly one event, including the error paths:
		// a verb that only records its successes produces a log in which
		// nothing ever goes wrong.
		appendLandEvent(options, result, started, err)
	}()
	return landPullRequest(ctx, options)
}

// withPullRequestLandResumeGuidance appends the exact resumable `wb pr land`
// invocation to a transient GitHub failure: either exhausted in-process read
// retries or a mutation whose response was lost and outcome remains unknown.
// Any authoritative GitHub failure, refusal, or validation error is returned
// unchanged.
func withPullRequestLandResumeGuidance(err error, options PullRequestLandOptions, result PullRequestLandResult) error {
	if err == nil || !githubobserver.IsTransientGitHubFailure(err) {
		return err
	}
	number, numberErr := githubchecks.PullRequestNumber(options.PullRequest)
	if numberErr != nil {
		return err
	}
	// Round 3, B4: if this attempt already posted the identity form's
	// review comment before hitting the exhausted-retries error, the
	// resume command must carry the posted comment's URL, never the
	// identity and review text again — copy-running it must not post a
	// second comment re-approving whatever head is current when it runs.
	if result.MergeQueue != nil && result.MergeQueue.Enqueued {
		// --requeue was spent by this attempt's enqueue (pr_land_merge_queue.go).
		options.Requeue = false
	}
	if strings.TrimSpace(result.ReviewCommentURL) != "" {
		options.ApprovedBy = result.ReviewCommentURL
		options.ReviewComment = ""
		options.ReviewCommentFile = ""
	}
	note := ""
	// Round 4, B4 (second half): the comment can fail to post at all — the
	// transient failure that lands here can happen anywhere before it, in
	// ReadPullRequest, pullRequestChangedFiles, or lane acquisition — and
	// in that case result.ReviewCommentURL is empty above, so this attempt
	// never swapped ApprovedBy for a URL. options.ReviewComment (the raw
	// review text) must still never be echoed into a shell command: it can
	// contain a backtick or "$(...)" that would run on copy-paste, and
	// pullRequestLandResumeCommand refuses to print it. When the review
	// came from a file, that file's path is carried instead (safe: it is a
	// path, not the review's own content); when it came from literal
	// --review-comment text, the printed command gets a placeholder and
	// this note explains why.
	if strings.TrimSpace(result.ReviewCommentURL) == "" &&
		strings.TrimSpace(options.ReviewCommentFile) == "" &&
		strings.TrimSpace(options.ReviewComment) != "" {
		note = "; the review text was never posted and is not echoed into this command (it may contain shell metacharacters) — replace " +
			reviewCommentFilePlaceholder + " with the real review file, or rerun with --review-comment \"<the review>\""
	}
	return fmt.Errorf("%w; resumable: %s%s", err, pullRequestLandResumeCommand(options, number, ""), note)
}

// reviewCommentFilePlaceholder stands in for a review's literal text in a
// printed resume command, when there is no file path to carry instead — see
// withPullRequestLandResumeGuidance and pullRequestLandResumeCommand.
const reviewCommentFilePlaceholder = "--review-comment-file '<review.md>'"

// shellSingleQuote wraps a free-text argument in POSIX single quotes so a
// shell that copy-runs a printed command treats it as one literal argument.
// Single quotes are the only shell metacharacter this cannot itself quote,
// so each embedded "'" is closed, escaped, and reopened: `'\”`. Unlike
// strconv.Quote (Go's double-quote syntax), this leaves nothing — not a
// backtick, not "$", not "$(...)" — for the shell to expand.
func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// pullRequestLandResumeCommand rebuilds the exact `wb pr land` invocation
// that recovers a landing left incomplete - by exhausted transient GitHub
// read retries, or by a checks-pending timeout (#584) - carrying forward
// every option that changes what the command does. timeoutFlag is the
// --timeout value to print; a caller with no opinion on it (the transient-
// retry resume, which is not a budget problem) passes "".
//
// It never echoes options.ReviewComment: that field is the review's own
// literal text, which may contain a backtick or "$(...)" that would run on
// copy-paste. A file-backed review carries its path instead (safe: paths
// are not review content); an inline review with no file gets a placeholder
// (see reviewCommentFilePlaceholder), and the caller explains why.
func pullRequestLandResumeCommand(options PullRequestLandOptions, number, timeoutFlag string) string {
	parts := []string{"wb", "pr", "land", options.Repository + "#" + number}
	if timeoutFlag != "" {
		parts = append(parts, "--timeout", timeoutFlag)
	}
	if options.MergeMethodExplicit && strings.TrimSpace(options.MergeMethod) != "" {
		parts = append(parts, "--merge-method", options.MergeMethod)
	}
	if options.Keep {
		parts = append(parts, "--keep")
	}
	if options.SourceWorktree != "" {
		parts = append(parts, "--source-worktree", shellSingleQuote(options.SourceWorktree))
	}
	if options.Requeue {
		parts = append(parts, "--requeue")
	}
	if options.AllowUnfenced {
		parts = append(parts, "--allow-unfenced")
	}
	if options.NoUpdateBranch {
		parts = append(parts, "--no-update-branch")
	}
	for _, waive := range options.WaiveChecks {
		parts = append(parts, "--waive-check", shellSingleQuote(waive))
	}
	for _, aggregate := range options.WaiveAggregates {
		parts = append(parts, "--waive-aggregate", shellSingleQuote(aggregate))
	}
	if strings.TrimSpace(options.WaiveBaseline) != "" {
		parts = append(parts, "--waive-baseline", shellSingleQuote(options.WaiveBaseline))
	}
	if strings.TrimSpace(options.WaiveReason) != "" {
		parts = append(parts, "--waive-reason", shellSingleQuote(options.WaiveReason))
	}
	if len(options.KeepCommits) > 0 {
		parts = append(parts, "--keep-commits", strings.Join(options.KeepCommits, ","))
	}
	if strings.TrimSpace(options.Reason) != "" {
		parts = append(parts, "--reason", shellSingleQuote(options.Reason))
	}
	if strings.TrimSpace(options.Subject) != "" {
		parts = append(parts, "--subject", shellSingleQuote(options.Subject))
	}
	if strings.TrimSpace(options.ApprovedBy) != "" {
		parts = append(parts, "--approved-by", shellSingleQuote(options.ApprovedBy))
	}
	if strings.TrimSpace(options.ReviewCommentFile) != "" {
		parts = append(parts, "--review-comment-file", shellSingleQuote(options.ReviewCommentFile))
	} else if strings.TrimSpace(options.ReviewComment) != "" {
		parts = append(parts, reviewCommentFilePlaceholder)
	}
	return strings.Join(parts, " ")
}

// pullRequestLandRerunCommand is the full invocation to run again after a
// refusal: every landing flag the original used, including its own
// --timeout and --poll-interval when they differ from the defaults and a
// landing-lane takeover and the projects root it resolved (which selects
// the session registry, landing lane and checkouts), so a copied command
// never widens what the original allowed. --format only shapes output and
// is not repeated.
func pullRequestLandRerunCommand(options PullRequestLandOptions, number string) string {
	timeout := ""
	if options.Slice > 0 && options.Slice != recommendedPRLandResumeTimeout {
		timeout = formatPRLandTimeoutFlag(options.Slice)
	}
	command := pullRequestLandResumeCommand(options, number, timeout)
	if options.CheckPollInterval > 0 && options.CheckPollInterval != githubchecks.DefaultCheckPollInterval {
		command += " --poll-interval " + options.CheckPollInterval.String()
	}
	if options.Lane.TakeOver {
		command += " --take-over-lane --lane-reason " + shellSingleQuote(options.Lane.TakeoverReason)
	}
	if options.ProjectsRoot != "" {
		command += " --projects-root " + shellSingleQuote(options.ProjectsRoot)
	}
	return command
}

func pullRequestLandWaiveCommand(options PullRequestLandOptions, number string, waivableChecks []string, targetBranch, targetSHA string) string {
	opts := options
	merged := append([]string(nil), opts.WaiveChecks...)
	for _, wc := range waivableChecks {
		normalized := githubchecks.NormalizeCheckName(wc)
		found := false
		for _, existing := range merged {
			if githubchecks.NormalizeCheckName(existing) == normalized {
				found = true
				break
			}
		}
		if !found {
			merged = append(merged, normalized)
		}
	}
	opts.WaiveChecks = merged
	if strings.TrimSpace(opts.WaiveReason) == "" {
		opts.WaiveReason = fmt.Sprintf("fails on %s tip (%s)", targetBranch, shortMergeRevision(targetSHA))
	}
	return pullRequestLandResumeCommand(opts, number, "")
}

func landPullRequest(ctx context.Context, options PullRequestLandOptions) (PullRequestLandResult, error) {
	// wb pr land waits and merges the reviewed head itself; it never arms
	// GitHub auto-merge (see NoAutoMerge).
	options.NoAutoMerge = true
	options.observeForeignMerge = true
	number, err := githubchecks.PullRequestNumber(options.PullRequest)
	if err != nil {
		return PullRequestLandResult{}, err
	}
	if strings.TrimSpace(options.Repository) == "" {
		return PullRequestLandResult{}, fmt.Errorf("repository is required (owner/repository#number)")
	}
	if options.MergeMethod == "" {
		options.MergeMethod = "merge"
	}
	switch options.MergeMethod {
	case "squash", "merge", "rebase":
	default:
		return PullRequestLandResult{}, fmt.Errorf("unsupported merge method %q; use squash, merge, or rebase", options.MergeMethod)
	}
	if strings.TrimSpace(options.Subject) != "" && options.MergeMethod != "squash" {
		return PullRequestLandResult{}, fmt.Errorf("--subject requires --merge-method squash")
	}
	if len(options.KeepCommits) > 0 && (!options.MergeMethodExplicit || options.MergeMethod != "squash") {
		return PullRequestLandResult{}, fmt.Errorf("--keep-commits requires explicit --merge-method squash")
	}
	result := PullRequestLandResult{
		SchemaVersion: 1,
		Verb:          "pr land",
		Repository:    options.Repository,
		Kept:          options.Keep,
		Evidence:      map[string]string{},
		ManualEquivalent: []string{
			"gh pr view " + number + " --repo " + options.Repository,
			"gh api repos/" + options.Repository + "/pulls/" + number + "/files",
			"gh pr checks " + number + " --repo " + options.Repository + "  (repeated until settled)",
			manualPullRequestMergeCommand(options.Repository, number, options.MergeMethod),
			"gh api repos/" + options.Repository + "/pulls/" + number + "  (verify merged)",
			"gh api repos/" + options.Repository + "/compare/…  (verify the merge is on the base)",
			"gh api --method DELETE repos/" + options.Repository + "/git/refs/heads/…",
			"wb worktree retire <task> --apply",
		},
	}

	if options.hasWaivers() && strings.TrimSpace(options.WaiveReason) == "" {
		return mergeRefusal(result, landRefusal{
			code:    LandRefusalWaiveReasonEmpty,
			reason:  "--waive-check requires a non-empty --waive-reason",
			command: "wb pr land " + options.Repository + "#" + number + " --waive-reason \"<reason>\"",
		}), nil
	}
	if duplicate := DuplicateWaiver(options.WaiveChecks, options.WaiveAggregates); duplicate != "" {
		return mergeRefusal(result, landRefusal{
			code:    LandRefusalWaivedCheckDuplicate,
			reason:  fmt.Sprintf("check %q is named more than once across --waive-check and --waive-aggregate", duplicate),
			command: "wb pr land " + options.Repository + "#" + number,
		}), nil
	}
	if (strings.TrimSpace(options.WaiveReason) != "" || strings.TrimSpace(options.WaiveBaseline) != "") && !options.hasWaivers() {
		return mergeRefusal(result, landRefusal{
			code:    LandRefusalWaiveReasonEmpty,
			reason:  "--waive-reason was given without any --waive-check",
			command: "wb pr land " + options.Repository + "#" + number + " --waive-check <name>",
		}), nil
	}

	// Re-read the pull request now. A value read at session start is a
	// snapshot, and everything below is decided against the live one.
	reportPullRequestLandProgress(options.OperationProgress, "inspect_pull_request", progress.Started, options.Repository+"#"+number, 0, 0)
	view, err := githubchecks.ReadPullRequest(ctx, options.Repository, number)
	if err != nil {
		return result, err
	}
	reportPullRequestLandProgress(options.OperationProgress, "inspect_pull_request", progress.Completed, shortMergeRevision(view.Head.SHA), 0, 0)
	result.PullRequest = view.Number
	result.URL = view.HTMLURL
	result.Title = view.Title
	result.HeadRef = view.Head.Ref
	result.HeadSHA = view.Head.SHA
	result.BaseRef = view.Base.Ref
	result.Evidence["head"] = shortMergeRevision(view.Head.SHA)
	result.Evidence["base"] = view.Base.Ref
	result.Evidence["mergeable_state"] = view.MergeableState
	if options.SourceWorktree != "" && (!view.Merged || options.Keep) {
		return result, fmt.Errorf("--source-worktree requires an already merged pull request and cleanup enabled")
	}

	// The landing-lane guard runs before any check wait or merge attempt: a
	// different live session already driving this (repository, target) lane
	// must be refused before this call spends its CI-wait budget on a target
	// it does not own landing onto. See LaneGuardRequest. `wb pr land`
	// carries no resumable receipt across invocations, so the lane this
	// acquires is released unconditionally once this call returns.
	laneRecord, laneErr := acquireLandingLane(options.ProjectsRoot, options.Repository, view.Base.Ref, options.Lane)
	if laneErr != nil {
		var conflict *landinglane.ConflictError
		if errors.As(laneErr, &conflict) {
			return mergeRefusal(result, landRefusal{
				code:    LandRefusalLandingLaneHeld,
				reason:  laneErr.Error(),
				command: "wb session recall " + conflict.Record.Owner.WBSessionID,
			}), nil
		}
		return result, laneErr
	}
	if laneRecord.Owner.WBSessionID != "" {
		result.LaneOwner = &laneRecord
		var releaseOnce sync.Once
		options.releaseLane = func() {
			releaseOnce.Do(func() {
				_ = releaseLandingLane(options.ProjectsRoot, options.Repository, view.Base.Ref, laneRecord.Owner.WBSessionID)
			})
		}
		defer options.releaseLane()
	}
	if view.Merged {
		// A prior invocation may have issued the exact leased merge write and
		// then lost both its response and the first verification read. Resume
		// from GitHub's authoritative merged state and finish the same remote
		// reachability, canonical-sync, branch-retirement, and cleanup tail.
		result.Evidence["recovery"] = "pull request was already merged when landing resumed"
		return finalizeLandedPullRequest(ctx, options, result, view, view.Head.SHA, number)
	}
	autoMergeEvidence, foreignAutoMerge, autoMergeRefusal := retireEarlierAutoMerge(ctx, options.Repository, number, view)
	if autoMergeEvidence != "" {
		result.Evidence["auto_merge"] = autoMergeEvidence
	}
	if autoMergeRefusal != nil {
		return mergeRefusal(result, *autoMergeRefusal), nil
	}

	if refusal := landPreflightRefusal(view, options.Repository, number); refusal != nil {
		return mergeRefusal(result, *refusal), nil
	}
	// A merge-queue target is read before any flag is acted on: the queue
	// overrides the merge method and message, and a direct merge would go
	// around it, so the whole landing below takes the enqueue route instead.
	queue, rulesetsUnavailable, err := githubchecks.TargetMergeQueue(ctx, options.Repository, view.Base.Ref)
	if rulesetsUnavailable != "" {
		result.Evidence["merge_queue"] = "none: rulesets are unavailable on this repository's GitHub plan, so no ruleset applies: " + rulesetsUnavailable
	}
	if options.AllowUnfenced && githubchecks.IsTargetPolicyRead403(err) {
		result.Evidence["merge_queue"] = "unknown: " + err.Error() + "; landing under explicit --allow-unfenced"
		queue, err = nil, nil
	}
	if err != nil {
		return result, err
	}
	if queue != nil {
		if refusal := mergeQueueOptionConflict(options, *queue, view.Base.Ref, number); refusal != nil {
			return mergeRefusal(result, *refusal), nil
		}
		options.mergeQueue, options.MergeMethod = queue, queue.MergeMethod
		result.MergeQueue = newMergeQueueReceipt(*queue)
		result.Evidence["merge_queue"] = mergeQueueEvidence(*queue, view.Base.Ref)
	}
	if len(options.KeepCommits) > 0 && !options.AllowUnfenced && !targetHasRequiredChecks(ctx, options.Repository, view.Base.Ref) {
		// Rewriting the branch means the checks that were observed no longer
		// describe what will land. Without a server-enforced required check on
		// the target, nothing will re-observe the rewritten head either, so the
		// landing would be authorized by a receipt for content that no longer
		// exists.
		return mergeRefusal(result, landRefusal{
			code: LandRefusalUnfencedTarget,
			reason: "keeping commits separate rewrites the branch, and " + view.Base.Ref +
				" has no required status check to re-observe the rewritten head against",
			command: "wb pr land " + options.Repository + "#" + number + " --keep-commits " +
				strings.Join(options.KeepCommits, ",") + " --reason \"…\" --allow-unfenced",
		}), nil
	}
	if len(options.KeepCommits) > 0 && strings.TrimSpace(options.Reason) == "" {
		return mergeRefusal(result, landRefusal{
			code: LandRefusalKeepReasonMissing,
			reason: "keeping commits separate is an exception to the aggregated squash, and the exception " +
				"has to be justified in the history it creates",
			command: "wb pr land " + options.Repository + "#" + number +
				" --keep-commits " + strings.Join(options.KeepCommits, ",") + " --reason \"<why these commits stand alone>\"",
		}), nil
	}

	reportPullRequestLandProgress(options.OperationProgress, "inspect_changed_files", progress.Started, options.Repository+"#"+number, 0, 0)
	files, err := pullRequestChangedFiles(ctx, options.Repository, number)
	if err != nil {
		return result, err
	}
	reportPullRequestLandProgress(options.OperationProgress, "inspect_changed_files", progress.Completed, "files", len(files), len(files))
	for _, file := range files {
		result.ChangedFiles = append(result.ChangedFiles, file.Filename)
	}
	verdict := classifyPullRequestChange(ctx, options.Repository, number, view, files)
	classifiedHead := view.Head.SHA
	result.Mechanical, result.NonManifest = verdict.Mechanical, verdict.NonManifest
	result.Evidence["classification"] = "from-diff-content"
	if !verdict.Mechanical {
		result.Evidence["not_mechanical_because"] = verdict.Summary()
	}
	// A --keep-commits rewrite authors new commits, so a mechanical verdict
	// that depends on the original commits (a verified bot's) cannot carry to
	// it, and a bump needs no history kept apart. Refuse rather than prove.
	if verdict.Mechanical && len(options.KeepCommits) > 0 {
		plain := options
		plain.KeepCommits, plain.Reason = nil, ""
		return mergeRefusal(result, landRefusal{
			code: LandRefusalKeepCommitsMechanical,
			reason: "this is a mechanical dependency bump landing without a review, and --keep-commits would rewrite its commits; " +
				"land it as one commit without --keep-commits",
			command: pullRequestLandRerunCommand(plain, number),
		}), nil
	}

	result.ApprovedBy = strings.TrimSpace(options.ApprovedBy)
	// Classification must precede any ordinary approval comment or arming:
	// legacy provenance can survive removal of both editable PR-body markers.
	reportPullRequestLandProgress(options.OperationProgress, "inspect_source_commits", progress.Started, view.Head.Ref, 0, 0)
	sourceCommits, err := pullRequestCommits(ctx, options.Repository, number)
	if err != nil {
		return result, err
	}
	reportPullRequestLandProgress(options.OperationProgress, "inspect_source_commits", progress.Completed, "commits", len(sourceCommits), len(sourceCommits))
	// A promotion lands only under its own rules, decided before anything is
	// armed; the gate also turns off update-branch and auto-merge.
	if promotion, refusal, promoteErr := promotionLandingGate(ctx, &options, view, number, sourceCommits); promoteErr != nil {
		return result, promoteErr
	} else if refusal != nil {
		return mergeRefusal(result, *refusal), nil
	} else if promotion != nil {
		result.Promotion = promotion
		result.Evidence["promotion"] = fmt.Sprintf("%d reviewed lane(s), head reviewed by %s", len(promotion.Lanes), promotion.Reviewer)
	}
	// reviewedHead is the head this landing binds any review to (#586): the
	// exact head observed before any update-branch cycle runs. A review
	// supplied for a different head — whether the identity form (posted
	// against this head) or a back-compat file/URL (assumed to describe
	// this head, since nothing else names one) — is stale the moment the
	// head advances by anything other than WB's own update-branch merges.
	reviewedHead := result.HeadSHA
	hasReviewComment := strings.TrimSpace(options.ReviewComment) != "" || strings.TrimSpace(options.ReviewCommentFile) != ""
	// pendingIdentity/pendingComment (round 3, B4) defer actually POSTING the
	// identity form's review comment until after the preflight cleanup check
	// passes, and it happens exactly once per invocation: classification
	// only validates and resolves what it can without side effects, so a
	// preflight refusal right after never leaves a comment posted for a
	// landing that did not happen, and nothing downstream can re-run this
	// switch and post a second one.
	var pendingIdentity *ReviewerIdentity
	var pendingComment string
	if !result.Mechanical {
		kind := classifyApprovedBy(result.ApprovedBy, hasReviewComment)
		switch kind {
		case approvalKindEmpty:
			return mergeRefusal(result, landRefusal{
				code: LandRefusalUnapprovedPatch,
				reason: "this change is not a mechanical dependency bump (" + verdict.Summary() +
					"), so it needs a recorded review approval before it can land",
				command: "wb pr land " + options.Repository + "#" + number + " --approved-by <review-file-or-comment-url>",
			}), nil
		case approvalKindCI:
			return mergeRefusal(result, landRefusal{
				code:    LandRefusalUnapprovedPatch,
				reason:  "--approved-by ci is not implemented yet; follow-up: https://github.com/sneat-dev/wb/issues/619",
				command: "wb pr land " + options.Repository + "#" + number + " --approved-by <review-file-or-comment-url-or-reviewer-identity>",
			}), nil
		case approvalKindIdentity:
			identity := FinalizeReviewerIdentity(FillReviewerIdentityFromEnvironment(ParseReviewerIdentity(result.ApprovedBy)))
			comment, commentErr := readReviewCommentText(options.ReviewComment, options.ReviewCommentFile)
			if commentErr != nil {
				return result, commentErr
			}
			if comment == "" {
				return mergeRefusal(result, landRefusal{
					code:   LandRefusalReviewCommentEmpty,
					reason: "--approved-by " + result.ApprovedBy + " is a reviewer identity and needs a non-empty --review-comment or --review-comment-file",
					command: "wb pr land " + options.Repository + "#" + number + " --approved-by " + result.ApprovedBy +
						" --review-comment \"<the review>\"",
				}), nil
			}
			pendingIdentity = &identity
			pendingComment = comment
		case approvalKindFile, approvalKindURL:
			// #586: a file or comment review binds to whatever commit its own
			// "Reviewed-Head: <sha>" line names — read now, from the review
			// artifact itself, so a foreign push that happened between when
			// the review was written and this invocation is still caught.
			// A review that names no head is refused with review-unbound
			// (#1105, founder-decided 2026-12-16): it covers no head. A
			// malformed line, or (URL kind) a comment naming a different
			// repository or pull request, IS refused (round 3, minors 1/2):
			// those are cases where the review artifact plainly asserts
			// something that does not check out, never silently downgraded
			// to "unbound".
			named, namedErr := namedReviewedHead(ctx, result.ApprovedBy, kind, options.Repository, number)
			if namedErr != nil {
				if errors.Is(namedErr, errReviewUnreadable) {
					return mergeRefusal(result, landRefusal{
						code:    LandRefusalReviewUnverified,
						reason:  namedErr.Error() + "; wb pr land merges only a head a review it has read names. Make the review readable, then rerun",
						command: pullRequestLandRerunCommand(options, number),
					}), nil
				}
				if errors.Is(namedErr, errReviewedHeadCrossRepository) {
					return mergeRefusal(result, landRefusal{
						code: LandRefusalReviewCommentCrossRepo,
						reason: "the review comment URL " + result.ApprovedBy +
							" names a different repository or pull/issue than " + options.Repository + "#" + number,
						command: "wb pr land " + options.Repository + "#" + number + " --approved-by <a comment URL on this pull request>",
					}), nil
				}
				return mergeRefusal(result, landRefusal{
					code: LandRefusalReviewHeadMalformed,
					reason: "the review named by --approved-by " + result.ApprovedBy +
						" has a \"Reviewed-Head:\" line that is not a full 40-character SHA",
					command: "wb pr land " + options.Repository + "#" + number + " --approved-by " + result.ApprovedBy,
				}), nil
			}
			if named != "" {
				reviewedHead = named
				result.ReviewedHeadSHA = named
				result.ReviewBound = boolPtr(true)
			} else {
				return mergeRefusal(result, landRefusal{
					code: LandRefusalReviewUnbound,
					reason: "the review named by --approved-by " + result.ApprovedBy +
						" does not name the commit it reviewed, so it covers no head; wb pr land merges only a head a review names. " +
						"Add a \"Reviewed-Head: <the full SHA you reviewed>\" line to the review, then rerun",
					command: pullRequestLandRerunCommand(options, number),
				}), nil
			}
		}
	}

	// Pre-flight the cleanup now, while refusing is still free, and before the
	// wait: a guard that runs only after the merge guards nothing.
	// Discovering after the merge that the worktree cannot be retired leaves the
	// landing done and the tidy-up impossible, which is the shape that produced
	// sixty abandoned checkouts in the first place.
	// The live-link half of this runs whatever --keep says. --keep opts out of
	// retiring the worktree; it does not opt out of the rule that a worktree
	// building against an unpublished tree must not be landed, and reading it
	// as a bypass would make the guard optional by accident.
	reportPullRequestLandProgress(options.OperationProgress, "preflight_cleanup", progress.Started, view.Head.Ref, 0, 0)
	// A promotion's head is an integration branch whose worktrees landing
	// keeps, so only their live links are pre-flighted, never their state.
	if refusal := preflightLandingCleanup(ctx, options, view, number, options.Keep || isPromotion(view)); refusal != nil {
		return mergeRefusal(result, *refusal), nil
	}
	reportPullRequestLandProgress(options.OperationProgress, "preflight_cleanup", progress.Completed, view.Head.Ref, 0, 0)

	// The identity form's review comment is posted here — after the
	// preflight passes, before anything is armed — and exactly once (round
	// 3, B4). Posting any earlier risked a comment for a landing that then
	// refused on the preflight; posting is also the point at which
	// result.ApprovedBy (and options.ApprovedBy, mutated below so every
	// resume command built from here on reflects it) switches from the
	// identity+comment form to the posted comment's URL. WB's own
	// resume/sanctioned commands from here on use only that URL and never
	// again echo the review text — both because a second run must not post
	// a second comment re-approving whatever head is current by then, and
	// because a review comment is never echoed into a shell command at
	// all (round 4): it may contain "$" or a backtick, which would
	// shell-substitute if a sanctioned command carrying it were copy-run.
	// See pullRequestLandResumeCommand.
	if pendingIdentity != nil {
		commentURL, postErr := postReviewComment(ctx, options.Repository, number, *pendingIdentity, reviewedHead, pendingComment)
		if postErr != nil {
			return result, postErr
		}
		result.Reviewer = pendingIdentity.String()
		result.ReviewedHeadSHA = reviewedHead
		result.ReviewBound = boolPtr(true)
		result.ReviewDigest = ReviewDigest(pendingComment)
		result.ReviewCommentURL = commentURL
		result.SelfReview = pendingIdentity.SelfReview(currentSessionIdentity())
		result.ApprovedBy = commentURL
		result.Evidence["reviewer"] = pendingIdentity.String()
		result.Evidence["review_comment_url"] = commentURL
		if result.SelfReview {
			result.Evidence["self_review"] = "true"
		}
		options.ApprovedBy = commentURL
		options.ReviewComment = ""
		options.ReviewCommentFile = ""
	}

	// #586/round 3 (B3): a named review is checked before the wait as well as
	// after it, so a review that is already stale refuses before any
	// update-branch or CI wait is spent on it. reviewedHead
	// still equals view.Head.SHA here for the identity form (it was just
	// posted against this exact head) and for a mechanical/no-review
	// landing (reviewedHead == "" or unset); it can differ for a back-compat
	// file/URL review naming an older head, which is exactly the case this
	// guards.
	if !result.Mechanical && reviewedHead != "" && reviewedHead != view.Head.SHA {
		if refusal := applyPullRequestLandReviewBinding(ctx, options, view, reviewedHead, view.Head.SHA, number, &result); refusal != nil {
			return mergeRefusal(result, *refusal), nil
		}
	}

	// The commit message is settled before the wait. It is read before any
	// update-branch, so GitHub's own "Merge main into …" commit never
	// becomes part of the aggregated body.
	subject := strings.TrimSpace(options.Subject)
	if subject == "" {
		// GitHub takes the branch's first commit subject when none is given, so
		// a `wip(...)` or `fix typo` message lands on the default branch
		// verbatim and cannot be corrected without rewriting history.
		subject = fmt.Sprintf("%s (#%d)", view.Title, view.Number)
	}
	if options.mergeQueue == nil {
		// The queue writes its own commit message, so a queue landing does
		// not claim one.
		result.Subject = subject
	}

	options.sourceCommits = sourceCommits
	body := appendPullRequestUmbrellaTrailer(options.ProjectsRoot, options.Repository, view.Number, pullRequestHeadRepository(view), view.Head.Ref, aggregatedCommitMessage(view, sourceCommits, result.ApprovedBy, options.Reason))

	// Wait, bringing the candidate up to date whenever the target moves under
	// it — the shared engine both this verb and the worktree-merge PR route
	// drive (only the route arms auto-merge; NoAutoMerge is set here). See
	// awaitLandablePullRequest for why this is a loop rather than one check
	// before one wait.
	var (
		waited         githubchecks.PullRequestWaitResult
		mergedByGitHub bool
		updateRefusal  *landRefusal
	)
	// The merge-queue tail shares this wait's budget rather than starting a
	// second one, so one invocation stays inside its --timeout. Only a queue
	// landing reads the clock here; every other landing keeps its exact reads.
	var deadline time.Time
	if options.mergeQueue != nil {
		deadline = waitDeadline(options)
	}
	view, waited, result.AutoMergeArmed, mergedByGitHub, updateRefusal, err = awaitLandablePullRequest(ctx, options, view, number, subject, body, result.Evidence)
	// Record the exact head this attempt last observed on every path - the
	// refusal and error returns below included - so a caller reading the
	// result can see what it landed against even when the attempt did not
	// finish landing.
	result.HeadSHA = view.Head.SHA
	// local_sync is copied to the typed LocalSync field and removed from the
	// evidence map so it does not also leak as a stray evidence.local_sync
	// key into `wb pr land --json`.
	result.LocalSync = result.Evidence["local_sync"]
	delete(result.Evidence, "local_sync")
	if err != nil {
		return result, err
	}
	if updateRefusal != nil {
		return mergeRefusal(result, *updateRefusal), nil
	}
	result.Checks = &waited
	result.AbsorbedPolls = waited.StableObservations
	if mergedByGitHub {
		// The receipt keeps the checks exactly as WB observed them, on the
		// head it waited for; the landing itself is the head GitHub merged.
		observed := waited
		result.Checks = &observed
		waited.Status = githubchecks.PullRequestWaitPassed
		result.Evidence["merged_by"] = "github auto-merge"
		result.Evidence["head"] = shortMergeRevision(view.Head.SHA)
	}
	if options.hasWaivers() {
		var stop bool
		if result, stop, err = applyWaivers(ctx, options, number, view, waited, mergedByGitHub, result); stop || err != nil {
			return result, err
		}
	}
	switch waited.Status {
	case githubchecks.PullRequestWaitPassed:
	case githubchecks.PullRequestWaitPending:
		result.Outcome = LandFindings
		result.RefusalCode = LandRefusalChecksPending
		result.Reason = waited.Reason + "; run the resume command in the background - it carries a budget above the foreground harness ceiling"
		result.SanctionedCommand = pullRequestLandResumeCommand(options, number, prLandResumeTimeoutFlag(options.Slice))
		// Nothing is armed: nothing merges until a wb pr land run sees the
		// reviewed head go green and merges it.
		return withSavings(result), nil
	default:
		result.Outcome = LandFindings
		result.RefusalCode = LandRefusalChecksFailed
		result.Reason = waited.Reason
		if strings.Contains(waited.Reason, "strict up-to-date fence") {
			// This is a policy gap, not a red check: say which, and name the
			// widening rather than leaving the operator to guess that green
			// checks were not the problem.
			result.RefusalCode = LandRefusalUnfencedTarget
			result.SanctionedCommand = "wb pr land " + options.Repository + "#" + number + " --allow-unfenced"
		} else {
			inspector := options.resolveInspector()
			required, _, _ := inspector.RequiredChecks(ctx, options.Repository, view.Base.Ref, false)
			targetSHA, _ := inspector.TargetHead(ctx, options.Repository, view.Base.Ref)
			var targetChecks []githubchecks.RemoteCheck
			if targetSHA != "" {
				targetChecks, _, _ = inspector.CommitChecks(ctx, githubchecks.PullRequestWaitOptions{
					Repository: options.Repository,
					Head:       targetSHA,
				})
			}
			targetFenced := len(required) > 0

			var (
				failedDescriptions []string
				waivableChecks     []string
				allFailedWaivable  = targetFenced
				failedCount        = 0
			)
			for _, check := range waited.Checks {
				if check.Bucket != "fail" && check.Bucket != "cancel" {
					continue
				}
				normalized := githubchecks.NormalizeCheckName(check.Name)
				isRequired := isCheckRequiredByPolicy(normalized, check.AppID, required)
				// A waived check is not a reason this landing failed: the
				// waivers are judged once the non-waived failures are fixed.
				// A required one stays in the report: no waiver can cover it.
				if !isRequired && checkNameIn(check.Name, options.waitWaivedChecks()) {
					continue
				}
				failedCount++
				var targetCheck *githubchecks.RemoteCheck
				for i := range targetChecks {
					if githubchecks.NormalizeCheckName(targetChecks[i].Name) == normalized {
						targetCheck = &targetChecks[i]
						break
					}
				}
				var desc string
				if isRequired {
					desc = fmt.Sprintf("%q (required by %s)", check.Name, view.Base.Ref)
					allFailedWaivable = false
				} else if targetCheck == nil {
					desc = fmt.Sprintf("%q (not required by %s; absent on %s tip %s)", check.Name, view.Base.Ref, view.Base.Ref, shortMergeRevision(targetSHA))
					allFailedWaivable = false
				} else if targetCheck.Bucket == "pass" || targetCheck.Bucket == "skipping" {
					desc = fmt.Sprintf("%q (not required by %s; green on %s tip %s)", check.Name, view.Base.Ref, view.Base.Ref, shortMergeRevision(targetSHA))
					allFailedWaivable = false
				} else {
					headConc := check.Conclusion
					if headConc == "" {
						headConc = check.Bucket
					}
					targetConc := targetCheck.Conclusion
					if targetConc == "" {
						targetConc = targetCheck.Bucket
					}
					if headConc == targetConc {
						desc = fmt.Sprintf("%q (not required by %s; fails on %s tip %s with conclusion %q)", check.Name, view.Base.Ref, view.Base.Ref, shortMergeRevision(targetSHA), headConc)
						waivableChecks = append(waivableChecks, check.Name)
					} else {
						desc = fmt.Sprintf("%q (not required by %s; conclusion %q on head vs %q on %s tip %s)", check.Name, view.Base.Ref, headConc, targetConc, view.Base.Ref, shortMergeRevision(targetSHA))
						allFailedWaivable = false
					}
				}
				failedDescriptions = append(failedDescriptions, desc)
			}
			if failedCount == 0 {
				allFailedWaivable = false
			}

			if allFailedWaivable && len(waivableChecks) > 0 {
				result.SanctionedCommand = pullRequestLandWaiveCommand(options, number, waivableChecks, view.Base.Ref, targetSHA)
			} else {
				result.SanctionedCommand = checksFailedSanctionedCommand(waited.FailureDetails, options.Repository, number)
			}

			if len(failedDescriptions) > 0 {
				result.Reason = waited.Reason + "; " + strings.Join(failedDescriptions, ", ")
			}
			if summary := githubchecks.SummarizeFailures(waited.FailureDetails); summary != "" {
				result.Reason += "; " + summary
			}
		}
		return withSavings(result), nil
	}
	if options.AllowUnfenced {
		result.Evidence["fence"] = "none; landed on observed checks under --allow-unfenced"
		result.Evidence["allow_unfenced"] = "true"
		if waited.PolicyAuthorityUnavailable != "" {
			result.Evidence["required_check_policy"] = "unavailable: " + waited.PolicyAuthorityUnavailable
		}
	}

	// #1107: no verdict carries across a head change. The verdict was
	// judged on classifiedHead; the head this process is about to merge may
	// be one it adopted after an update-branch race (a push between its read
	// and its update) or WB's own update merge, so it is classified again
	// here, from a complete diff listing, and the receipt's file list is
	// refreshed. A reviewed landing also re-runs its binding just below.
	if !mergedByGitHub && view.Head.SHA != classifiedHead {
		if refusal := reclassifyAdoptedHead(ctx, options, view, classifiedHead, number, &result); refusal != nil {
			return mergeRefusal(result, *refusal), nil
		}
	}

	// #586: a review — identity, file, or URL — authorizes landing exactly
	// the head it was recorded against. WB's own update-branch merges are
	// the one exception (proved by reviewedHeadStillCurrent); a foreign
	// push, a fix commit, or a force-push in between is not. This is the
	// post-wait half of the check (round 3, B3): the pre-wait check above
	// covers everything up to the wait; this one catches a foreign push that
	// landed DURING the wait, while !mergedByGitHub still means this process
	// performs the merge write below — so refusing here prevents it.
	if !result.Mechanical && !mergedByGitHub && reviewedHead != "" {
		if refusal := applyPullRequestLandReviewBinding(ctx, options, view, reviewedHead, view.Head.SHA, number, &result); refusal != nil {
			return mergeRefusal(result, *refusal), nil
		}
	}
	// mergedByGitHub means an auto-merge someone else enabled already landed the
	// current head before this process's own check could run — the merge
	// cannot be undone, so this is never a refusal (round 3, B3's third
	// bullet). recordMergedByGitHubReviewBinding verifies the merge is
	// provably covered before letting the receipt claim it is.
	if !result.Mechanical && mergedByGitHub && reviewedHead != "" {
		recordMergedByGitHubReviewBinding(ctx, options, view, reviewedHead, &result)
	}

	if options.mergeQueue != nil {
		return landThroughMergeQueue(ctx, options, result, view, number, deadline)
	}

	head := view.Head.SHA
	mergeMethod := options.MergeMethod

	if len(options.KeepCommits) > 0 && !mergedByGitHub {
		kept, keptHead, refusal, keepErr := landKeepingCommits(ctx, options, view, sourceCommits, number, result.ApprovedBy)
		if keepErr != nil {
			return result, keepErr
		}
		if refusal != nil {
			return mergeRefusal(result, *refusal), nil
		}
		result.Commits = kept
		result.KeepReason = strings.TrimSpace(options.Reason)
		for _, commit := range kept {
			if commit.Kept {
				result.KeptCommits = append(result.KeptCommits, commit.SourceSHA)
			}
		}
		head = keptHead
		// The branch now holds exactly the commits that should appear on the
		// base, so the landing route is the one that replays them individually.
		mergeMethod = "rebase"
		result.HeadSHA = keptHead
		result.Evidence["rewritten_head"] = shortMergeRevision(keptHead)

		// The checks observed above were the OLD head's. The rewritten branch
		// is different content in a different order, and merging it on the
		// strength of a receipt for something else is exactly the substitution
		// the head-SHA lease exists to prevent. Wait for its own.
		rewritten := githubchecks.PullRequestWaitOptions{
			Repository:        options.Repository,
			PullRequest:       number,
			Target:            view.Base.Ref,
			AllowUnfenced:     options.AllowUnfenced,
			WaiveChecks:       options.waitWaivedChecks(),
			Slice:             remainingWaitBudget(options, waitDeadline(options)),
			CheckPollInterval: options.CheckPollInterval,
			Progress:          options.Progress,
			OperationProgress: options.OperationProgress,
			Head:              keptHead,
		}
		reobserved, waitErr := waitForPullRequestLandChecks(ctx, rewritten)
		if waitErr != nil {
			return result, waitErr
		}
		result.Checks = &reobserved
		result.AbsorbedPolls += reobserved.StableObservations
		if reobserved.Status != githubchecks.PullRequestWaitPassed {
			result.Outcome = LandFindings
			result.RefusalCode = LandRefusalChecksPending
			if reobserved.Status == githubchecks.PullRequestWaitFailed {
				result.RefusalCode = LandRefusalChecksFailed
			}
			// The rewrite is a new head the review never saw, so no resume
			// command can land it (#1106): it needs a fresh review.
			// The waiter's own reason ends in resume guidance for a pending
			// wait, which does not apply to a head the review never saw.
			status := "had not settled when the wait budget ran out"
			if reobserved.Status == githubchecks.PullRequestWaitFailed {
				status = "are not green: " + reobserved.Reason
			} else {
				reobserved.Reason = "the rewritten head's checks had not settled when the wait budget ran out"
			}
			result.Reason = "the rewritten branch's own checks " + status +
				"; the rewrite published a new head, " + keptHead + ", and landing it needs a fresh review of that head " +
				"(a review naming \"Reviewed-Head: " + keptHead + "\"), then wb pr land with that review"
			result.SanctionedCommand = ""
			return withSavings(result), nil
		}
	}

	result.ManualEquivalent[3] = manualPullRequestMergeCommand(options.Repository, number, mergeMethod)
	mergeSHA, mergeCallRefusal, mergeErr := mergeOrAdoptAutoMerge(ctx, options, number, head, mergeMethod, subject, body, foreignAutoMerge, mergedByGitHub, result.Evidence)
	if mergeErr != nil {
		return result, mergeErr
	}
	if mergeCallRefusal != nil {
		// GitHub refuses the merge write once the pull request is merged:
		// wb pr land never arms auto-merge, so that is an auto-merge someone
		// else enabled (possibly after WB's first read), on this head or a
		// later push. That is a landing WB did not make and cannot undo, so
		// the receipt names the merged head and judges the review on it.
		if merged, readErr := githubchecks.ReadPullRequest(ctx, options.Repository, number); readErr == nil && merged.Merged {
			return landMergedByForeignAutoMerge(ctx, options, result, merged, reviewedHead, number)
		}
		return mergeRefusal(result, *mergeCallRefusal), nil
	}
	if mergeSHA != "" {
		result.MergeSHA = mergeSHA
	}

	return finalizeLandedPullRequest(ctx, options, result, view, head, number)
}

// maxListedPullRequestFiles is GitHub's cap on a pull request's file
// listing; a pull request at the cap may change files the listing omits.
const maxListedPullRequestFiles = 3000

// reclassifyAdoptedHead re-runs the classification on a head adopted after
// the first one was classified (#1107), and refreshes the receipt's file
// list. The listing must be complete and bound to that head: every listed
// file served at that SHA, and GitHub's changed-file count for it (read with
// the head) matching the files listed, below the listing cap. Anything less,
// or a listing that cannot be read, refuses review-unverified. A reviewed
// landing keeps needing its review (its binding re-runs next). A mechanical
// one keeps its verdict only if the adopted head is mechanical too, judged
// afresh; anything else needs a review (founder decision 2026-12-16: no
// exception for a bot's pull request after WB's own update merge).
func reclassifyAdoptedHead(ctx context.Context, options PullRequestLandOptions, view githubchecks.PullRequestView, classifiedHead, number string, result *PullRequestLandResult) *landRefusal {
	head := shortMergeRevision(view.Head.SHA)
	unverified := func(why, remedy string) *landRefusal {
		return &landRefusal{
			code:    LandRefusalReviewUnverified,
			reason:  "WB could not read the complete diff of the head it would merge (" + head + "): " + why + ", so the head cannot be classified; nothing was merged. " + remedy,
			command: pullRequestLandRerunCommand(options, number),
		}
	}
	const rerun = "Rerun once GitHub serves the full listing"
	if view.ChangedFiles >= maxListedPullRequestFiles {
		// The same read that reported the head already shows the listing
		// cannot be complete: no rerun can change that, so no command.
		refusal := unverified(fmt.Sprintf("GitHub lists at most %d changed files and this head changes %d", maxListedPullRequestFiles, view.ChangedFiles),
			"Narrow the pull request below the cap before landing it")
		refusal.command = ""
		return refusal
	}
	files, err := adoptedHeadChangedFiles(ctx, options.Repository, number)
	if err != nil {
		return unverified(err.Error(), rerun)
	}
	result.Evidence["reclassified_at"] = head
	result.ChangedFiles = result.ChangedFiles[:0]
	for _, file := range files {
		result.ChangedFiles = append(result.ChangedFiles, file.Filename)
	}
	if view.ChangedFiles <= 0 || len(files) != view.ChangedFiles {
		return unverified(fmt.Sprintf("GitHub listed %d of the %d changed files it reports", len(files), view.ChangedFiles), rerun)
	}
	for _, file := range files {
		if !servedAtHead(file, view.Head.SHA) {
			return unverified(file.Filename+" was listed for a different commit than that head", rerun)
		}
	}
	verdict := adoptedHeadVerdict(ctx, options.Repository, number, view, files)
	result.NonManifest = verdict.NonManifest
	delete(result.Evidence, "not_mechanical_because")
	if !verdict.Mechanical {
		result.Evidence["not_mechanical_because"] = verdict.Summary()
	}
	if !result.Mechanical || verdict.Mechanical {
		return nil
	}
	result.Mechanical = false
	approval := options
	approval.ApprovedBy = "<a review naming Reviewed-Head: " + view.Head.SHA + ">"
	return &landRefusal{
		code: LandRefusalUnapprovedPatch,
		reason: "the head moved from " + shortMergeRevision(classifiedHead) + " to " + head +
			" during this landing, and the head it would merge is not a mechanical dependency bump (" + verdict.Summary() +
			"), so it needs a recorded review approval before it can land",
		command: pullRequestLandRerunCommand(approval, number),
	}
}

// servedAtHead reports whether GitHub listed file at sha: its contents_url
// names that commit as its ref.
func servedAtHead(file mechanicalchange.ChangedFile, sha string) bool {
	parsed, err := url.Parse(file.ContentsURL)
	return err == nil && sha != "" && parsed.Query().Get("ref") == sha
}

// adoptedHeadChangedFiles and adoptedHeadVerdict are reclassifyAdoptedHead's
// GitHub reads, seams so its decision table is tested without a fake gh.
var (
	adoptedHeadChangedFiles = pullRequestChangedFiles
	adoptedHeadVerdict      = classifyPullRequestChange
)

// landMergedByForeignAutoMerge finishes a landing GitHub made through an
// auto-merge someone else enabled, on a head other than the one WB tried to
// merge: the receipt names the merged head, never the one WB waited for, and
// claims the review binding only if it provably covers what was merged.
func landMergedByForeignAutoMerge(ctx context.Context, options PullRequestLandOptions, result PullRequestLandResult, merged githubchecks.PullRequestView, reviewedHead, number string) (PullRequestLandResult, error) {
	result.HeadSHA = merged.Head.SHA
	result.Evidence["head"] = shortMergeRevision(merged.Head.SHA)
	result.Evidence["merged_by"] = "github auto-merge"
	if !result.Mechanical && reviewedHead != "" {
		recordMergedByGitHubReviewBinding(ctx, options, merged, reviewedHead, &result)
	}
	return finalizeLandedPullRequest(ctx, options, result, merged, merged.Head.SHA, number)
}

// resumeCommand is the exact command that finishes the tail of a landing whose
// merge already succeeded: `wb pr land` on a merged pull request resumes from
// GitHub's merged state (see landPullRequest) and runs the same canonical sync,
// branch retirement and cleanup.
func resumeCommand(options PullRequestLandOptions, number string) string {
	return pullRequestLandResumeCommand(options, number, "")
}

// landedIncomplete reports a landing whose merge is verified on the base
// branch but whose follow-up step failed. The outcome is distinct from
// findings so the exit status is: the work is landed, only the tail is not.
func landedIncomplete(options PullRequestLandOptions, result PullRequestLandResult, number, code, reason, remedy string) PullRequestLandResult {
	result.Outcome = LandLandedIncomplete
	result.RefusalCode = code
	result.Reason = "landed on " + result.baseDescription() + " but the follow-up did not finish: " + reason
	result.SanctionedCommand = remedy
	result.ResumeCommand = resumeCommand(options, number)
	return withSavings(result)
}

// baseDescription names where the merge landed, for messages.
func (result PullRequestLandResult) baseDescription() string {
	if result.BaseRef != "" && result.MergeSHA != "" {
		return result.BaseRef + " (" + shortMergeRevision(result.MergeSHA) + ")"
	}
	if result.BaseRef != "" {
		return result.BaseRef
	}
	return "the base branch"
}

// finalizeLandedPullRequest proves and completes the observable landing
// effects. It is shared by an ordinary successful merge call and recovery of
// an exact pull request that a prior invocation merged before losing its
// response, so the recovery cannot skip canonical sync or cleanup.
func finalizeLandedPullRequest(ctx context.Context, options PullRequestLandOptions, result PullRequestLandResult, view githubchecks.PullRequestView, remoteHeadSHA, number string) (PullRequestLandResult, error) {
	// Assert the observable effect rather than the exit status of the call that
	// was supposed to produce it.
	reportPullRequestLandProgress(options.OperationProgress, "verify_remote_landing", progress.Started, view.Base.Ref, 0, 0)
	landed, err := githubchecks.ReadPullRequest(ctx, options.Repository, number)
	if err != nil {
		return result, err
	}
	if !landed.Merged || landed.MergeCommitSHA == "" {
		result.Outcome = LandFindings
		result.RefusalCode = LandRefusalLandingUnverified
		result.Reason = "GitHub accepted the merge but the pull request does not report itself merged"
		result.SanctionedCommand = "wb pr land " + options.Repository + "#" + number
		return withSavings(result), nil
	}
	result.MergeSHA = landed.MergeCommitSHA
	result.Evidence["merge_commit"] = shortMergeRevision(landed.MergeCommitSHA)
	if len(result.Commits) > 0 {
		// The landed SHAs exist only now: a rebase merge replays every commit.
		canonical, _, _, locateErr := locateBranchCheckout(ctx, options.ProjectsRoot, options.Repository, view.Head.Ref, view.Base.Ref)
		if locateErr == nil && canonical != "" {
			if fetchErr := options.resolveGit().FetchRefs(ctx, canonical, "origin", view.Base.Ref); fetchErr == nil {
				mapped, mapErr := MapLandedCommits(ctx, options.resolveGit(), options.resolveRunner(), canonical, "refs/remotes/origin/"+view.Base.Ref, view.Base.SHA, result.Commits)
				if mapErr == nil {
					result.Commits = mapped
				}
			}
		}
	}

	onBase, err := commitIsOnBranch(ctx, options.Repository, landed.MergeCommitSHA, view.Base.Ref)
	if err != nil {
		return result, err
	}
	result.LandingOnBase = onBase
	if !onBase {
		result.Outcome = LandFindings
		result.RefusalCode = LandRefusalLandingUnverified
		result.Reason = "merge commit " + shortMergeRevision(landed.MergeCommitSHA) + " is not reachable from " + view.Base.Ref
		result.SanctionedCommand = "wb pr land " + options.Repository + "#" + number
		return withSavings(result), nil
	}
	reportPullRequestLandProgress(options.OperationProgress, "verify_remote_landing", progress.Completed, shortMergeRevision(landed.MergeCommitSHA), 0, 0)

	var boundProof []worktrees.MergeReceiptCleanupProof
	if options.SourceWorktree != "" {
		pullNumber, parseErr := strconv.Atoi(number)
		if parseErr != nil {
			return result, parseErr
		}
		proof, proofErr := worktrees.BoundPullRequestCleanupProof(ctx, options.ProjectsRoot, options.SourceWorktree, options.Repository, pullNumber, view.Head.Ref, view.Head.SHA, view.Base.Ref, landed.MergeCommitSHA)
		if proofErr != nil {
			return landedIncomplete(options, result, number, "cleanup-incomplete", proofErr.Error(), resumeCommand(options, number)), nil
		}
		boundProof = append(boundProof, proof)
		result.Evidence["cleanup_source_worktree"] = proof.SourceWorktree
		result.Evidence["cleanup_source_canonical"] = proof.CanonicalDir
		result.Evidence["cleanup_local_repository"] = proof.Repository
		result.Evidence["cleanup_remote_repository_id"] = strconv.FormatInt(proof.RemoteRepositoryID, 10)
	}

	reportPullRequestLandProgress(options.OperationProgress, "sync_canonical", progress.Started, view.Base.Ref+"@"+shortMergeRevision(landed.MergeCommitSHA), 0, 0)
	var canonical string
	var canonicalErr error
	if len(boundProof) == 1 {
		canonical = boundProof[0].CanonicalDir
	} else {
		canonical, canonicalErr = worktrees.CanonicalRepositoryPath(options.ProjectsRoot, options.Repository)
	}
	if canonicalErr != nil {
		return landedIncomplete(options, result, number, LandRefusalCanonicalSync, canonicalErr.Error(), "wb sync --filter "+options.Repository), nil
	}
	result.CanonicalSync, err = syncCanonicalMergeTarget(ctx, canonical, view.Base.Ref, landed.MergeCommitSHA, options.Slice, 0, options.CheckoutUpdated)
	if err != nil {
		return landedIncomplete(options, result, number, LandRefusalCanonicalSync, err.Error(), "wb sync --filter "+options.Repository), nil
	}
	reportPullRequestLandProgress(options.OperationProgress, "sync_canonical", progress.Completed, result.CanonicalSync, 0, 0)

	headRepo := pullRequestHeadRepository(view)
	result.HeadRetained = integrationHeadReason(ctx, options, view, number, result.Promotion)
	if result.HeadRetained != "" {
		// An integration branch outlives every promotion: neither the branch
		// nor the worktrees on it are retired. The lane-cut tasks it carried
		// in exactly are.
		if isPromotion(view) && !options.Keep {
			result.LaneCleanup = retireLandedLaneTasks(ctx, options.resolveRunner(), resolveLaneCleanupPorts(options.laneCleanup), landedRange{
				projectsRoot: options.ProjectsRoot, repository: options.Repository, canonical: canonical,
				base: view.Base.Ref, old: landed.MergeCommitSHA + "^1", new: landed.MergeCommitSHA,
			})
		}
		result.Evidence["head_branch"] = "retained " + view.Head.Ref + ": " + result.HeadRetained
		return finishLandedPullRequest(ctx, options, result, headRepo, number)
	}
	reportPullRequestLandProgress(options.OperationProgress, "delete_remote_branch", progress.Started, view.Head.Ref, 0, 0)
	deleteCanonical := canonical
	if len(boundProof) == 1 {
		// Use the very canonical whose origin and source registration were
		// corroborated, rather than a different clone selected by its new name.
		proof := boundProof[0]
		refreshed, proofErr := worktrees.BoundPullRequestCleanupProof(ctx, options.ProjectsRoot, options.SourceWorktree, options.Repository, proof.PullRequest, view.Head.Ref, view.Head.SHA, view.Base.Ref, landed.MergeCommitSHA)
		if proofErr != nil || refreshed != proof {
			return landedIncomplete(options, result, number, "cleanup-incomplete", fmt.Sprintf("bound source changed before remote retirement: %v", proofErr), resumeCommand(options, number)), nil
		}
		deleteCanonical = proof.CanonicalDir
	}
	if deleted, deleteErr := deleteRemoteBranch(ctx, options.resolveRunner(), deleteCanonical, options.Repository, view, landed, remoteHeadSHA, boundProof...); deleteErr != nil {
		// The merge is already on the base branch: report that, not a bare
		// error that reads as "not landed".
		return landedIncomplete(options, result, number, LandRefusalBranchRetirement, deleteErr.Error(), resumeCommand(options, number)), nil
	} else {
		result.BranchDeleted = deleted
	}
	reportPullRequestLandProgress(options.OperationProgress, "delete_remote_branch", progress.Completed, view.Head.Ref, 0, 0)

	if !options.Keep && view.Head.Repo != nil && strings.EqualFold(view.Head.Repo.FullName, options.Repository) {
		reportPullRequestLandProgress(options.OperationProgress, "cleanup", progress.Started, view.Head.Ref, 0, 0)
		tasks, reports, cleanupErr := cleanupLandedWorktrees(ctx, options.ProjectsRoot, options.Repository, view.Head.Ref, view.Head.SHA, view.Base.Ref, landed.MergeCommitSHA, boundProof...)
		result.CleanedTasks = tasks
		result.CleanupReports = reports
		if cleanupErr == nil && len(tasks) == 0 {
			// Silence here reads as "the worktree was retired". Say instead
			// that there was none, so a caller who expected one knows to look.
			result.Evidence["cleanup"] = "no WB worktree for " + options.Repository + " on " + view.Head.Ref +
				"; nothing to retire"
		}
		if cleanupErr != nil {
			// The landing itself succeeded and must be reported as such; a
			// checkout that could not be retired is a finding, with the verb
			// that finishes it named.
			retry := "wb clean --apply"
			if options.SourceWorktree != "" {
				retry = resumeCommand(options, number)
			}
			return landedIncomplete(options, result, number, "cleanup-incomplete", cleanupErr.Error(), retry), nil
		}
		reportPullRequestLandProgress(options.OperationProgress, "cleanup", progress.Completed, "tasks", len(tasks), len(tasks))
	} else if !options.Keep {
		result.Evidence["cleanup"] = "fork source worktrees retained; target-repository worktrees do not belong to this pull request head"
	}

	return finishLandedPullRequest(ctx, options, result, headRepo, number)
}

// finishLandedPullRequest reports what the landing closes and succeeds.
func finishLandedPullRequest(ctx context.Context, options PullRequestLandOptions, result PullRequestLandResult, headRepo, number string) (PullRequestLandResult, error) {
	// #615: report the issues this landing closes, from GitHub's own
	// closingIssuesReferences — an informational finding, never a refusal,
	// including when there are none.
	if issues, closesErr := closingIssuesReferences(ctx, options.Repository, number); closesErr == nil {
		result.Closes = issues
		result.Evidence["closes"] = formatClosesFinding(issues)
	} else {
		result.Evidence["closes_error"] = closesErr.Error()
	}

	reportPullRequestLandedUmbrella(ctx, options, &result, headRepo, number)
	result.Outcome = LandSuccess
	return withSavings(result), nil
}

func manualPullRequestMergeCommand(repository, number, method string) string {
	return "gh pr merge " + number + " --repo " + repository + " --" + method
}

// checksFailedSanctionedCommand names the command that shows the actual
// failure (#600), rather than the PR page, which shows nothing about which
// check or job failed. SanctionedCommand must be a runnable command, never a
// bare URL: a check run's Link is a GitHub Actions job URL, but a commit
// status's Link is the provider-controlled TargetURL, which is not
// necessarily one, and is never safe to print as "the command" (#584 round
// 3, minor 8). So this only ever returns a gh invocation, built from a
// GitHub Actions run/job URL when the first failing check's Link parses as
// one, else the previous PR-page fallback.
func checksFailedSanctionedCommand(details []githubchecks.CIFailureDetail, repository, number string) string {
	if len(details) > 0 {
		if runID, jobID, ok := githubchecks.ActionsRunAndJob(details[0].JobURL); ok {
			return "gh run view " + runID + " --job " + jobID + " --repo " + repository + " --log-failed"
		}
	}
	return "gh pr view " + number + " --repo " + repository + " --web"
}

// recommendedPRLandResumeTimeout is the budget named on a checks-pending
// resume (#584). Measured CI wall-clock on this fleet ranges 3-11 minutes for
// sneat-co/sneat-go and around 8 minutes for sneat-dev/wb, so the identical
// invocation this refusal used to print - no --timeout, which defaults to
// defaultCIWaitSlice (8 minutes) - could time out again about as often as it
// succeeds. 45 minutes clears the measured range with headroom. Foreground
// calls must still respect the harness's own ~10 minute ceiling; a caller
// that needs 45 minutes backgrounds the resume rather than waiting on it.
const recommendedPRLandResumeTimeout = 45 * time.Minute

// prLandResumeTimeoutFlag names the --timeout value a checks-pending resume
// should carry: the budget already in effect when it is at least the
// recommended floor, or the recommended floor itself when the effective
// budget was smaller (the common case, since defaultCIWaitSlice undercuts
// it). Re-running the identical invocation that just timed out, with no
// --timeout at all, cannot converge.
func prLandResumeTimeoutFlag(inEffect time.Duration) string {
	timeout := inEffect
	if timeout < recommendedPRLandResumeTimeout {
		timeout = recommendedPRLandResumeTimeout
	}
	return formatPRLandTimeoutFlag(timeout)
}

// formatPRLandTimeoutFlag renders a duration as a --timeout value a caller
// would actually type. time.Duration.String() renders 45*time.Minute as
// "45m0s"; whole minutes render as "<N>m" instead, and anything else falls
// back to the standard rendering.
func formatPRLandTimeoutFlag(d time.Duration) string {
	if d > 0 && d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int64(d/time.Minute))
	}
	return d.String()
}

// pullRequestLandWaitSlice selects the next bounded slice from a user-facing
// landing timeout. Returning one slice at a time avoids allocating from an
// attacker-controlled duration while preserving the full final remainder.
func pullRequestLandWaitSlice(remaining time.Duration) (time.Duration, error) {
	if remaining <= 0 {
		return 0, fmt.Errorf("pull request landing timeout must be positive")
	}
	return min(remaining, githubchecks.MaxForegroundCheckWaitSlice), nil
}

// waitForPullRequestLandChecks keeps one CLI call alive for its requested
// total budget while every individual observation remains resumable and below
// the harness-safe ceiling. Each slice reuses the same repository, PR, target,
// and exact head; any drift is therefore still refused by the underlying
// observer.
func waitForPullRequestLandChecks(ctx context.Context, options githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
	return waitForPullRequestLandChecksWith(ctx, options, githubchecks.WaitForPullRequestChecks)
}

func waitForPullRequestLandChecksWith(
	ctx context.Context,
	options githubchecks.PullRequestWaitOptions,
	wait func(context.Context, githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error),
) (githubchecks.PullRequestWaitResult, error) {
	if options.Slice <= 0 {
		return githubchecks.PullRequestWaitResult{}, fmt.Errorf("pull request landing timeout must be positive")
	}
	var waited githubchecks.PullRequestWaitResult
	for remaining := options.Slice; remaining > 0; {
		// The loop guarantees a positive budget, the helper's only precondition.
		slice, _ := pullRequestLandWaitSlice(remaining)
		current := options
		current.Slice = slice
		if current.CheckPollInterval >= slice {
			return githubchecks.PullRequestWaitResult{}, fmt.Errorf("check poll interval must be shorter than the total foreground timeout")
		}
		var err error
		waited, err = wait(ctx, current)
		if err != nil || waited.Status != githubchecks.PullRequestWaitPending {
			return waited, err
		}
		remaining -= slice
	}
	return waited, nil
}

func reportPullRequestLandProgress(reporter progress.Reporter, phase string, state progress.State, detail string, completed, total int) {
	progress.Report(reporter, progress.Event{
		Operation: "pr_land", Phase: phase, State: state, Detail: detail,
		Completed: completed, Total: total,
	})
}

type landRefusal struct {
	code    string
	reason  string
	command string
}

// boolPtr is PullRequestLandResult.ReviewBound's constructor: a pointer so
// the receipt can distinguish "no review applied" (nil, omitted from JSON)
// from a review that applied but is not (yet, or provably) bound (false).
func boolPtr(value bool) *bool {
	return &value
}

func mergeRefusal(result PullRequestLandResult, refusal landRefusal) PullRequestLandResult {
	result.Outcome = LandRefused
	result.RefusalCode = refusal.code
	result.Reason = refusal.reason
	result.SanctionedCommand = refusal.command
	return withSavings(result)
}

func landPreflightRefusal(view githubchecks.PullRequestView, repository, number string) *landRefusal {
	switch {
	case view.Merged:
		return &landRefusal{
			code:    LandRefusalNotOpen,
			reason:  "pull request is already merged as " + shortMergeRevision(view.MergeCommitSHA),
			command: "wb clean --apply",
		}
	case !strings.EqualFold(view.State, "open"):
		return &landRefusal{
			code:    LandRefusalNotOpen,
			reason:  "pull request state is " + view.State,
			command: "gh pr view " + number + " --repo " + repository + " --web",
		}
	case view.Draft:
		return &landRefusal{
			code:    LandRefusalDraft,
			reason:  "pull request is a draft; landing one would bypass the review it is waiting for",
			command: "gh pr ready " + number + " --repo " + repository,
		}
	case view.Locked:
		return &landRefusal{
			code:    LandRefusalLocked,
			reason:  "pull request conversation is locked",
			command: "gh pr view " + number + " --repo " + repository + " --web",
		}
	case view.Mergeable != nil && !*view.Mergeable:
		return &landRefusal{
			code:    LandRefusalNotMergeable,
			reason:  "GitHub reports the pull request as not mergeable (" + view.MergeableState + ")",
			command: "wb worktree merge " + repository + " --route auto",
		}
	}
	return nil
}

func pullRequestChangedFiles(ctx context.Context, repository, number string) ([]mechanicalchange.ChangedFile, error) {
	responses, err := githubobserver.GetPages(ctx, githubobserver.GetRequest{
		Repository: repository,
		Endpoint:   "repos/" + repository + "/pulls/" + url.PathEscape(number) + "/files?per_page=100",
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("read changed files for %s#%s: %w", repository, number, err)
	}
	seen := map[string]bool{}
	files := make([]mechanicalchange.ChangedFile, 0, 16)
	for _, response := range responses {
		var page []mechanicalchange.ChangedFile
		if err := json.Unmarshal(response.Body, &page); err != nil {
			return nil, fmt.Errorf("decode changed files for %s#%s: %w", repository, number, err)
		}
		for _, file := range page {
			name := strings.TrimSpace(file.Filename)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			file.Filename = name
			files = append(files, file)
		}
	}
	for index := range files {
		files[index].Content = headManifestContent(ctx, files[index])
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Filename < files[j].Filename })
	return files, nil
}

// githubAPIPrefix is the host part of a `contents_url` the REST API returns.
const githubAPIPrefix = "https://api.github.com/"

// headManifestContent reads a `package.json`, `pnpm-workspace.yaml` or `go.mod` at the pull request head so the
// classifier can place a hunk whose own lines and header do not name the JSON
// section or go.mod block it sits in. Any failure returns "": the classifier then refuses the
// unplaceable hunk, which is the behaviour without the content, so a failed
// read can never make a change look mechanical.
func headManifestContent(ctx context.Context, file mechanicalchange.ChangedFile) string {
	if base := path.Base(file.Filename); base != "package.json" && base != "pnpm-workspace.yaml" && base != "go.mod" || !strings.HasPrefix(file.ContentsURL, githubAPIPrefix) {
		return ""
	}
	response := githubExecute(ctx, "", "api", "-H", "Accept: application/vnd.github.raw",
		strings.TrimPrefix(file.ContentsURL, githubAPIPrefix))
	if response.Err != nil {
		return ""
	}
	return string(response.Stdout)
}

type mergeResponse struct {
	SHA     string `json:"sha"`
	Merged  bool   `json:"merged"`
	Message string `json:"message"`
}

// mergePullRequest issues the merge with the head SHA as a lease: GitHub
// refuses the call outright if the branch moved since the checks were observed,
// so a race cannot land an unverified head.
func mergePullRequest(ctx context.Context, repository, number, head, method, subject, body string) (string, *landRefusal, error) {
	arguments := []string{"api", "--method", "PUT",
		"repos/" + repository + "/pulls/" + url.PathEscape(number) + "/merge",
		"-f", "merge_method=" + method,
		"-f", "sha=" + head,
	}
	if method == "squash" {
		// Only a squash produces a commit message of WB's own; a rebase merge
		// replays the branch's commits with their own messages, which is the
		// whole point of having kept them.
		arguments = append(arguments, "-f", "commit_title="+subject, "-f", "commit_message="+body)
	}
	response := githubExecute(ctx, "", arguments...)
	var decoded mergeResponse
	_ = json.Unmarshal(response.Stdout, &decoded)
	if response.Err != nil || !decoded.Merged {
		message := strings.TrimSpace(decoded.Message)
		if message == "" {
			message = strings.TrimSpace(string(response.Stderr))
		}
		if message == "" {
			message = strings.TrimSpace(string(response.Stdout))
		}
		if strings.Contains(strings.ToLower(message), "head branch was modified") ||
			strings.Contains(strings.ToLower(message), "base branch was modified") {
			return "", &landRefusal{
				code:    LandRefusalHeadMoved,
				reason:  "the branch moved after its checks were observed: " + message,
				command: "wb pr land " + repository + "#" + number,
			}, nil
		}
		if githubobserver.IsTransientCommandFailure(ctx, response) {
			return "", nil, fmt.Errorf("%w: merge %s#%s at %s: %s",
				githubobserver.ErrTransientMutationOutcomeUnknown, repository, number, shortMergeRevision(head), message)
		}
		return "", &landRefusal{
			code:    LandRefusalMergeRejected,
			reason:  "GitHub refused the merge: " + message,
			command: "gh pr view " + number + " --repo " + repository + " --web",
		}, nil
	}
	return decoded.SHA, nil, nil
}

type compareResponse struct {
	Status string `json:"status"`
}

// commitIsOnBranch proves the merge reached the base, rather than trusting the
// call that was supposed to put it there.
func commitIsOnBranch(ctx context.Context, repository, commit, branch string) (bool, error) {
	body, err := githubGet(ctx, "", repository, branch, commit,
		"repos/"+repository+"/compare/"+url.PathEscape(commit)+"..."+url.PathEscape(branch))
	if err != nil {
		return false, fmt.Errorf("compare %s with %s: %w", shortMergeRevision(commit), branch, err)
	}
	var compare compareResponse
	if err := json.Unmarshal(body, &compare); err != nil {
		return false, fmt.Errorf("decode comparison of %s with %s: %w", shortMergeRevision(commit), branch, err)
	}
	// identical: the base is exactly this commit. ahead: the base has moved on
	// past it. Either way the base contains it; "behind" or "diverged" mean it
	// does not.
	return compare.Status == "identical" || compare.Status == "ahead", nil
}

// deleteRemoteBranch retires the source branch and verifies it is gone. It
// never touches a branch in another repository — a fork's head is not this
// repository's to delete — and treats an already-absent ref as success,
// because GitHub's own "automatically delete head branches" setting may have
// removed it first.
func deleteRemoteBranch(ctx context.Context, run runner.Runner, canonical, repository string, view, landed githubchecks.PullRequestView, expectedHeadSHA string, bound ...worktrees.MergeReceiptCleanupProof) (bool, error) {
	if view.Head.Repo == nil || !strings.EqualFold(view.Head.Repo.FullName, repository) {
		return false, nil
	}
	ref := strings.TrimSpace(view.Head.Ref)
	if ref == "" || strings.EqualFold(ref, landed.Base.Ref) {
		return false, nil
	}
	// Recovery may be resuming an older merged pull request after its branch
	// name has been reused. A force-with-lease deletion makes the expected PR
	// head and deletion one atomic remote operation; an unconditional API
	// DELETE after a separate read would retain a destructive race window.
	expected := strings.TrimSpace(expectedHeadSHA)
	if expected == "" {
		return false, fmt.Errorf("refuse to delete branch %s without the merged pull request head SHA", ref)
	}
	// Keep the existing retry behavior for resolving origin. Both this
	// command and the lease-checked deletion use the injected runner.
	remoteURLRaw, _, remoteErr := runCommand(ctx, run, 0, 0, canonical, "git", "remote", "get-url", "--push", "origin")
	if remoteErr != nil {
		return false, fmt.Errorf("resolve origin before deleting branch %s: %w", ref, remoteErr)
	}
	remoteURL := strings.TrimSpace(remoteURLRaw)
	if len(bound) == 1 {
		if err := worktrees.ValidateBoundCleanupPush(ctx, bound[0], remoteURL); err != nil {
			return false, err
		}
	}
	remoteRef := "refs/heads/" + ref
	_, deleteErr := runGitPushDeleteWithLease(ctx, run, canonical, remoteURL, remoteRef, expected)
	if deleteErr != nil {
		check := githubExecute(ctx, "", "api", "repos/"+repository+"/git/ref/heads/"+ref)
		if check.Err != nil && branchAlreadyGone(check.Stdout, check.Stderr) {
			return true, nil
		}
		return false, fmt.Errorf("delete branch %s at merged head %s: %w", ref, shortMergeRevision(expected), deleteErr)
	}
	// Verify the effect: ask for the ref and require it to be absent.
	check := githubExecute(ctx, "", "api", "repos/"+repository+"/git/ref/heads/"+ref)
	if check.Err == nil {
		return false, fmt.Errorf("branch %s still exists on origin after its deletion was accepted", ref)
	}
	if branchAlreadyGone(check.Stdout, check.Stderr) {
		return true, nil
	}
	return false, fmt.Errorf("verify branch %s is absent after deletion: %s", ref,
		strings.TrimSpace(string(check.Stderr)+string(check.Stdout)))
}

func branchAlreadyGone(stdout, stderr []byte) bool {
	body := strings.ToLower(strings.TrimSpace(string(stdout) + " " + string(stderr)))
	return strings.Contains(body, "reference does not exist") || strings.Contains(body, "not found")
}

// cleanupLandedWorktrees retires every WB worktree that produced this branch.
// It reuses the ordinary cleanup transaction — one deletion path, one durable
// Work Log seal — and passes the exact PR head, base, and landing commit as a
// receipt. That proof may supersede an earlier manifest base in memory without
// rewriting the append-only creation record.
func cleanupLandedWorktrees(ctx context.Context, projectsRoot, repository, headRef, headSHA, base, landingSHA string, bound ...worktrees.MergeReceiptCleanupProof) ([]string, []string, error) {
	var listed worktrees.ListOutcome
	var err error
	if len(bound) == 1 {
		proof := bound[0]
		listed.Results = []worktrees.ListResult{{Repository: proof.Repository, Task: proof.SourceTask, WorktreeDir: proof.SourceWorktree}}
	} else {
		listed, err = worktrees.ListSourceWithDiagnostics(ctx, worktrees.SourceListOptions{
			ProjectsRoot: projectsRoot, Repository: repository, Branch: headRef, HeadSHA: headSHA,
		})
	}
	if err != nil {
		return nil, nil, err
	}
	if len(listed.Diagnostics) > 0 {
		return nil, nil, fmt.Errorf("source worktree cleanup inventory is incomplete at %s: %s", listed.Diagnostics[0].Path, listed.Diagnostics[0].Message)
	}
	tasks := make([]string, 0, 1)
	seen := map[string]bool{}
	proofsByTask := map[string][]worktrees.MergeReceiptCleanupProof{}
	repositoriesByTask := map[string]string{}
	// The exact-source query has already corroborated every result's
	// repository and branch against its authoritative Git registration/claim.
	for _, entry := range listed.Results {
		repositoriesByTask[entry.Task] = entry.Repository
		proofsByTask[entry.Task] = append(proofsByTask[entry.Task], worktrees.MergeReceiptCleanupProof{
			Repository: entry.Repository, Target: base, SourceTask: entry.Task,
			SourceWorktree: entry.WorktreeDir, SourceBranch: headRef, SourceSHA: headSHA,
			CandidateSHA: headSHA, LandingSHA: landingSHA,
		})
		if len(bound) == 1 {
			proofsByTask[entry.Task] = bound
		}
		if !seen[entry.Task] {
			seen[entry.Task] = true
			tasks = append(tasks, entry.Task)
		}
	}
	cleaned := make([]string, 0, len(tasks))
	reports := make([]string, 0, len(tasks))
	for _, task := range tasks {
		absorbedBy := landingSHA
		if len(bound) == 1 {
			absorbedBy = ""
		}
		outcome, cleanupErr := worktrees.Cleanup(ctx, worktrees.CleanupOptions{
			ProjectsRoot:       projectsRoot,
			Tasks:              []string{task},
			ExactRepository:    repositoriesByTask[task],
			Base:               base,
			AbsorbedBy:         absorbedBy,
			MergeReceiptProofs: proofsByTask[task],
			Apply:              true,
			OlderThan:          0,
			Workers:            1,
		})
		if outcome.ReportPath != "" {
			reports = append(reports, outcome.ReportPath)
		}
		if cleanupErr != nil {
			return cleaned, reports, fmt.Errorf("retire worktree for task %s: %w", task, cleanupErr)
		}
		applied := false
		for _, entry := range outcome.Results {
			if entry.Applied {
				applied = true
			}
		}
		if !applied {
			reason := "cleanup reported no applied result"
			for _, entry := range outcome.Results {
				if entry.Reason != "" {
					reason = entry.Reason
					break
				}
			}
			return cleaned, reports, fmt.Errorf("worktree for task %s was not retired: %s", task, reason)
		}
		cleaned = append(cleaned, task)
	}
	return cleaned, reports, nil
}

// withSavings records what the caller did not have to do. The estimate is
// labelled an estimate everywhere it is displayed.
func withSavings(result PullRequestLandResult) PullRequestLandResult {
	if result.Outcome == LandRefused {
		// A refused invocation did not do the caller's work, so it saved them
		// nothing. Counting the calls it happened to make before refusing would
		// inflate every savings total with the runs that achieved nothing.
		result.SavedToolCalls = 0
		result.SavedTokensEstimate = 0
		return result
	}
	calls := len(result.ManualEquivalent)
	if result.AbsorbedPolls > 1 {
		// Each absorbed poll is a call the caller would have made; absorbing a
		// poll loop is the largest single saving this verb makes.
		calls += result.AbsorbedPolls - 1
	}
	if result.Kept {
		calls--
	}
	if calls < 1 {
		calls = 1
	}
	result.SavedToolCalls = calls - 1
	bytesAbsorbed := 0
	for _, file := range result.ChangedFiles {
		bytesAbsorbed += len(file)
	}
	if result.Checks != nil {
		for _, check := range result.Checks.Checks {
			bytesAbsorbed += len(check.Name) + len(check.Link) + len(check.Bucket)
		}
	}
	result.SavedTokensEstimate = bytesAbsorbed/4 + result.SavedToolCalls*perCallTokenOverhead
	return result
}

// FooterLine is the interactive-mode summary. It is suppressed under
// --non-interactive, where the JSON envelope carries the same figures.
func (result PullRequestLandResult) FooterLine() string {
	return fmt.Sprintf("saved %d tool calls, ~%s tokens (estimate)",
		result.SavedToolCalls, approximateTokens(result.SavedTokensEstimate))
}

func approximateTokens(tokens int) string {
	if tokens < 1000 {
		return fmt.Sprintf("%d", tokens)
	}
	return fmt.Sprintf("%.1fk", float64(tokens)/1000)
}

// SourceCommit is one commit of the pull request's branch.
type SourceCommit struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
	Body    string `json:"body,omitempty"`
	// Parents are read for a promotion's first-parent walk; they stay out of
	// receipts.
	Parents []string `json:"-"`
}

// classifyPullRequestChange classifies a pull request's diff with its author
// and title. The commit list is read only for a bot-authored pull request, and
// any failure to read it leaves CommitsByBot false, so the bot-only shapes
// are refused rather than assumed.
func classifyPullRequestChange(ctx context.Context, repository, number string, view githubchecks.PullRequestView, files []mechanicalchange.ChangedFile) mechanicalchange.MechanicalVerdict {
	if strings.TrimSpace(view.Head.SHA) == "" {
		return mechanicalchange.MechanicalVerdict{Reasons: []string{"the pull request head commit is unknown, so the files cannot be tied to it"}}
	}
	pr := mechanicalchange.PullRequest{Author: view.User.Login, Title: view.Title, HeadSHA: view.Head.SHA}
	if mechanicalchange.IsDependencyBotLogin(pr.Author) {
		actors, err := pullRequestCommitActors(ctx, repository, number)
		pr.CommitsByBot = err == nil && commitListIsComplete(actors, view) && mechanicalchange.AllCommitsByDependencyBot(actors)
	}
	return mechanicalchange.ClassifyMechanicalPullRequest(files, pr)
}

// commitListIsComplete reports whether the listed commits are all of the pull
// request's commits and end at the head the merge is pinned to, so a later
// non-bot commit cannot hide behind the listing's cap or a push in between.
func commitListIsComplete(actors []mechanicalchange.CommitActors, view githubchecks.PullRequestView) bool {
	return len(actors) > 0 && len(actors) < maxListedPullRequestCommits && len(actors) == view.Commits &&
		actors[len(actors)-1].SHA == view.Head.SHA
}

type commitActorEntry struct {
	SHA    string `json:"sha"`
	Commit struct {
		Verification struct {
			Verified bool `json:"verified"`
		} `json:"verification"`
	} `json:"commit"`
	Author *struct {
		Login string `json:"login"`
	} `json:"author"`
	Committer *struct {
		Login string `json:"login"`
	} `json:"committer"`
}

// pullRequestCommitActors lists the GitHub account behind each commit's author
// and committer. A git identity GitHub cannot map to an account has a null
// user and reads as an empty login.
func pullRequestCommitActors(ctx context.Context, repository, number string) ([]mechanicalchange.CommitActors, error) {
	responses, err := githubobserver.GetPages(ctx, githubobserver.GetRequest{
		Repository: repository,
		Endpoint:   "repos/" + repository + "/pulls/" + url.PathEscape(number) + "/commits?per_page=100",
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("read commit authors of %s#%s: %w", repository, number, err)
	}
	actors := make([]mechanicalchange.CommitActors, 0, 8)
	for _, response := range responses {
		var page []commitActorEntry
		if err := json.Unmarshal(response.Body, &page); err != nil {
			return nil, fmt.Errorf("decode commit authors of %s#%s: %w", repository, number, err)
		}
		for _, entry := range page {
			actor := mechanicalchange.CommitActors{SHA: entry.SHA, Verified: entry.Commit.Verification.Verified}
			if entry.Author != nil {
				actor.Author = entry.Author.Login
			}
			if entry.Committer != nil {
				actor.Committer = entry.Committer.Login
			}
			actors = append(actors, actor)
		}
	}
	return actors, nil
}

type commitListEntry struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

// pullRequestCommits lists the branch's commits in order.
func pullRequestCommits(ctx context.Context, repository, number string) ([]SourceCommit, error) {
	responses, err := githubobserver.GetPages(ctx, githubobserver.GetRequest{
		Repository: repository,
		Endpoint:   "repos/" + repository + "/pulls/" + url.PathEscape(number) + "/commits?per_page=100",
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("read commits of %s#%s: %w", repository, number, err)
	}
	commits := make([]SourceCommit, 0, 8)
	for _, response := range responses {
		var page []commitListEntry
		if err := json.Unmarshal(response.Body, &page); err != nil {
			return nil, fmt.Errorf("decode commits of %s#%s: %w", repository, number, err)
		}
		for _, entry := range page {
			subject, body, _ := strings.Cut(strings.TrimSpace(entry.Commit.Message), "\n")
			commit := SourceCommit{
				SHA:     entry.SHA,
				Subject: strings.TrimSpace(subject),
				Body:    strings.TrimSpace(body),
			}
			for _, parent := range entry.Parents {
				commit.Parents = append(commit.Parents, parent.SHA)
			}
			commits = append(commits, commit)
		}
	}
	return commits, nil
}

// aggregatedCommitMessage builds the squash body.
//
// A squash that keeps only the pull request's title throws away every commit
// message the branch carried, and `git log` on the default branch then cannot
// answer what a change actually contained. The aggregate keeps them: one line
// per source commit, with any commit that carried a real body folded under its
// own line, plus the pull request number and the review that authorized it.
//
// The subject is deliberately the pull request title. GitHub substitutes the
// branch's first commit subject when none is given, so a `wip(...)` or
// `fix typo` message lands on the default branch verbatim — and correcting it
// afterwards means rewriting history on a protected branch, which is to say it
// cannot be corrected at all.
// repositoryOf names the repository a pull request belongs to. The head's own
// repository is authoritative for a same-repository pull request and is what a
// reader needs to find it again; a fork's head names the fork, so the caller
// supplies the base repository through the view it read.
func repositoryOf(view githubchecks.PullRequestView) string {
	if view.Base.Repo != nil && strings.TrimSpace(view.Base.Repo.FullName) != "" {
		return view.Base.Repo.FullName
	}
	if view.Head.Repo != nil && strings.TrimSpace(view.Head.Repo.FullName) != "" {
		return view.Head.Repo.FullName
	}
	return ""
}

func aggregatedCommitMessage(view githubchecks.PullRequestView, commits []SourceCommit, approvedBy, reason string) string {
	var builder strings.Builder
	if summary := pullRequestBodySummary(view.Body); summary != "" {
		builder.WriteString(summary)
		builder.WriteString("\n\n")
	}
	if len(commits) > 0 {
		builder.WriteString("Source commits:\n\n")
		for _, commit := range commits {
			builder.WriteString("- " + shortMergeRevision(commit.SHA) + " " + commit.Subject + "\n")
			for _, line := range informativeBodyLines(commit.Body) {
				builder.WriteString("  " + line + "\n")
			}
		}
		builder.WriteString("\n")
	}
	if strings.TrimSpace(reason) != "" {
		builder.WriteString("Commits kept separate because: " + strings.TrimSpace(reason) + "\n\n")
	}
	fmt.Fprintf(&builder, "Pull request: %s#%d\n", repositoryOf(view), view.Number)
	if strings.TrimSpace(approvedBy) != "" {
		builder.WriteString("Review: " + strings.TrimSpace(approvedBy) + "\n")
	} else {
		builder.WriteString("Review: mechanical dependency bump, no review ledger entry required\n")
	}
	return builder.String()
}

// pullRequestBodySummary keeps the leading prose of a pull request body and
// stops at the first heading, so the aggregate carries the summary rather than
// the whole review template.
func pullRequestBodySummary(body string) string {
	lines := make([]string, 0, 8)
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "<!--") {
			break
		}
		lines = append(lines, strings.TrimRight(line, " \t"))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// informativeBodyLines keeps a commit body only when it says something the
// subject did not. Trailers are provenance, not information about the change.
func informativeBodyLines(body string) []string {
	lines := make([]string, 0, 4)
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if isCommitTrailer(trimmed) {
			continue
		}
		lines = append(lines, trimmed)
	}
	return lines
}

func isCommitTrailer(line string) bool {
	for _, trailer := range []string{
		"Co-Authored-By:", "Co-authored-by:", "Signed-off-by:", "Claude-Session:",
		"Reviewed-by:", "Refs:", "Closes:", "Fixes:",
	} {
		if strings.HasPrefix(line, trailer) {
			return true
		}
	}
	return false
}

// targetHasRequiredChecks reports whether the target branch carries a
// server-enforced required status check. It is read from the same
// branch-protection and ruleset sources the waiter uses, so the answer is the
// one the merge will actually be judged by.
func targetHasRequiredChecks(ctx context.Context, repository, target string) bool {
	checks, _, reason := githubchecks.RequiredChecks(ctx, repository, target, false)
	return reason == "" && len(checks) > 0
}

func verifyWaivedChecks(
	ctx context.Context,
	options PullRequestLandOptions,
	number string,
	target string,
	headSHA string,
	headChecks []githubchecks.RemoteCheck,
) ([]WaivedCheck, *landRefusal, error) {
	inspector := options.resolveInspector()
	required, _, reqReason := inspector.RequiredChecks(ctx, options.Repository, target, false)
	authority := waiverAuthorityServerPolicy
	if reqReason != "" || len(required) == 0 {
		// REQ waiver-on-unfenced-target: an explicit --allow-unfenced makes an
		// authoritatively empty policy judgeable; an unreadable one never is.
		if reqReason != "" || !options.AllowUnfenced {
			return nil, &landRefusal{
				code:    LandRefusalWaivedCheckTargetUnfenced,
				reason:  fmt.Sprintf("target branch %s has no server-enforced required status checks; check waivers cannot be evaluated", target),
				command: "wb pr land " + options.Repository + "#" + number + " --allow-unfenced",
			}, nil
		}
		authority = waiverAuthorityAllowUnfenced
	}

	targetSHA, targetShaReason := inspector.TargetHead(ctx, options.Repository, target)
	if targetShaReason != "" {
		return nil, nil, fmt.Errorf("read target head for %s: %s", target, targetShaReason)
	}
	targetChecks, _, targetChecksReason := inspector.CommitChecks(ctx, githubchecks.PullRequestWaitOptions{
		Repository: options.Repository,
		Head:       targetSHA,
	})
	if targetChecksReason != "" {
		return nil, nil, fmt.Errorf("read target checks for %s (%s): %s", target, targetSHA, targetChecksReason)
	}
	history := &waiverHistory{
		ctx: ctx, options: options, number: number, target: target,
		tipSHA: targetSHA, tipChecks: targetChecks,
		checks: map[string][]githubchecks.RemoteCheck{},
	}

	waived := make([]WaivedCheck, 0, len(options.WaiveChecks)+len(options.WaiveAggregates))
	for _, waiveName := range options.WaiveChecks {
		normalized := githubchecks.NormalizeCheckName(waiveName)
		// 1. Must have failed or been cancelled on PR head
		headCheck := findCheck(headChecks, normalized)
		if headCheck == nil || (headCheck.Bucket != "fail" && headCheck.Bucket != "cancel") {
			status := "absent"
			if headCheck != nil {
				status = checkConclusion(headCheck)
			}
			return nil, &landRefusal{
				code:    LandRefusalWaivedCheckNotFailed,
				reason:  fmt.Sprintf("waived check %q did not fail or cancel on pull request head (status: %s)", waiveName, status),
				command: "wb pr land " + options.Repository + "#" + number,
			}, nil
		}

		// 2. Target server-enforced policy must not require it
		if isCheckRequiredByPolicy(normalized, headCheck.AppID, required) {
			return nil, &landRefusal{
				code:    LandRefusalWaivedCheckRequired,
				reason:  fmt.Sprintf("waived check %q is required by target branch %s policy (target SHA %s)", waiveName, target, shortMergeRevision(targetSHA)),
				command: "wb pr land " + options.Repository + "#" + number,
			}, nil
		}

		// 3. Must fail the same way on the target tip, or - only when the tip
		// has no terminal run - on a bounded first-parent baseline.
		headConclusion := checkConclusion(headCheck)
		baselineSHA, refusal, err := history.judge(waiveName, headConclusion)
		if err != nil {
			return nil, nil, err
		}
		if refusal != nil {
			return nil, refusal, nil
		}

		waived = append(waived, WaivedCheck{
			Name:          githubchecks.NormalizeCheckName(headCheck.Name),
			Conclusion:    headConclusion,
			TargetSHA:     targetSHA,
			Reason:        options.WaiveReason,
			BaselineSHA:   baselineSHA,
			BaselineIsTip: baselineSHA == targetSHA,
			Authority:     authority,
		})
	}
	waived, refusal := judgeAggregates(ctx, options, history, headSHA, headChecks, required, waived, authority)
	if refusal != nil {
		return nil, refusal, nil
	}
	return waived, nil, nil
}

func isCheckRequiredByPolicy(normalizedName string, appID int64, required []githubchecks.RequiredRemoteCheck) bool {
	for _, req := range required {
		if githubchecks.NormalizeCheckName(req.Name) == normalizedName && (req.IntegrationID == 0 || appID == 0 || appID == req.IntegrationID) {
			return true
		}
	}
	return false
}

// appendLandEvent records one invocation. It never fails the landing: an event
// that cannot be written is a lost record, and refusing a completed merge
// because of one would be a far worse outcome than the gap.
func appendLandEvent(options PullRequestLandOptions, result PullRequestLandResult, started time.Time, landErr error) {
	if options.Events == nil {
		return
	}
	outcome := string(result.Outcome)
	if landErr != nil {
		outcome = string(LandFindings)
	}
	if outcome == "" {
		outcome = string(LandFindings)
	}
	evidence := map[string]string{
		"pull_request":     options.Repository + "#" + strings.TrimSpace(options.PullRequest),
		"head":             result.HeadSHA,
		"mechanical":       strconv.FormatBool(result.Mechanical),
		"saved_tool_calls": strconv.Itoa(result.SavedToolCalls),
		"kept":             strconv.FormatBool(result.Kept),
	}
	if result.MergeSHA != "" {
		evidence["merge_commit"] = result.MergeSHA
	}
	if result.ApprovedBy != "" {
		evidence["approved_by"] = result.ApprovedBy
	}
	if len(result.KeptCommits) > 0 {
		evidence["kept_commits"] = strings.Join(result.KeptCommits, ",")
	}
	if len(result.CleanedTasks) > 0 {
		evidence["cleaned_tasks"] = strings.Join(result.CleanedTasks, ",")
	}
	detail := result.Reason
	if landErr != nil {
		detail = landErr.Error()
	}
	_ = options.Events.Append(streams.Event{
		Stream:      options.Stream,
		Verb:        "pr land",
		Repository:  options.Repository,
		Outcome:     outcome,
		RefusalCode: result.RefusalCode,
		Detail:      detail,
		DurationMS:  time.Since(started).Milliseconds(),
		Evidence:    evidence,
	})
}
