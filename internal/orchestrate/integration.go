package orchestrate

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/quality"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Integration branches (spec/features/integration-branch-batches): a lane
// pushes its branch with no pull request, a reviewer comments
// `Reviewed-Head: <sha>` on the lane commit, and the operator merges that
// exact commit into the integration branch locally with one merge commit,
// runs the repository's local checks, and pushes. The merge commits' own
// trailers are the only record: there is no batch pull request or cache.

const (
	// BatchRefusalPinInvalid: a pin is not <branch>@<sha>=<commit-comment-url>.
	BatchRefusalPinInvalid = "batch-pin-invalid"
	// BatchRefusalSourceNotOnBranch: the pinned SHA is not a unique commit
	// reachable from origin/<branch>.
	BatchRefusalSourceNotOnBranch = "batch-source-not-on-branch"
	// BatchRefusalSourceUnreviewed: the named commit comment does not bind
	// the pinned SHA.
	BatchRefusalSourceUnreviewed = "batch-source-unreviewed"
	// BatchRefusalSourceSelfReview: the review identity is incomplete or is
	// the lane author's or the operator's own session.
	BatchRefusalSourceSelfReview = "batch-source-self-review"
	// BatchRefusalOperatorIdentityIncomplete: the invoking operator has no
	// known session or harness, so a merge could not record who made it.
	BatchRefusalOperatorIdentityIncomplete = "batch-operator-identity-incomplete"
	// BatchRefusalWorktree: the integration worktree is missing, foreign,
	// dirty, or does not contain origin/<integration>.
	BatchRefusalWorktree = "batch-worktree-invalid"
	// BatchRefusalConflict: a merge stopped on conflicts; resolve, run
	// `git commit --no-edit`, and rerun.
	BatchRefusalConflict = "batch-conflict"
	// IntegrationRefusalCheckFailed: a local check failed; nothing was pushed.
	IntegrationRefusalCheckFailed = "integration-check-failed"
	// IntegrationRefusalMoved: origin's integration branch moved; nothing is
	// force-pushed.
	IntegrationRefusalMoved = "integration-moved"
	// IntegrationRefusalCheckSkipped: the recipe ran no check at all, so
	// nothing was verified; nothing is pushed.
	IntegrationRefusalCheckSkipped = "integration-check-skipped"
	// BatchRefusalUnrecordedMerge: a merge commit whose trailers do not bind
	// its second parent to a still-valid review, and which brings in no
	// target history.
	BatchRefusalUnrecordedMerge = "batch-unrecorded-merge"
	// BatchRefusalLaneNotSingleCommit: the pinned commit is not one commit
	// whose only parent is integration history (REQ batch-lane-gates).
	BatchRefusalLaneNotSingleCommit = "batch-lane-not-single-commit"
	// BatchRefusalSourceNotLandable: the review's last VERDICT: line does not
	// say blockers=0 majors=0 land=yes.
	BatchRefusalSourceNotLandable = "batch-source-not-landable"
	// BatchRefusalMergeTreeMismatch: a conflict-free lane merge whose tree is
	// not the plain merge of its two parents (REQ batch-lane-gates).
	BatchRefusalMergeTreeMismatch = "batch-merge-tree-mismatch"
	// BatchRefusalLaneUnrecorded: a local lane merge WB did not make from a
	// verified pin this run names a lane that no task's Work Log here
	// records at that SHA (REQ batch-lane-gates).
	BatchRefusalLaneUnrecorded = "batch-lane-unrecorded"
	// IntegrationRefusalLaneSuperseded: origin holds a later lane of the same
	// task, cut from the same work branch; only the newest may enter, so a
	// stale lane can never land after a later one (REQ batch-lane-gates).
	IntegrationRefusalLaneSuperseded = "integration-lane-superseded"
	// IntegrationRefusalLaneUnsynced: a lower lane of the same task merged
	// into the integration branch after this lane was cut, so the cut could
	// bring back what its work branch removed since (REQ batch-lane-gates).
	IntegrationRefusalLaneUnsynced = "integration-lane-unsynced"
)

// laneCutTrailer names, in a cut commit's own message, the lane wb lane cut
// made it for, so the commit is judged as that lane under any branch name.
const (
	laneCutKey     = "Wb-Lane-Cut"
	laneCutTrailer = laneCutKey + ":"
)

// Lane merge states.
const (
	LaneStatePending       = "pending"
	LaneStateMerged        = "merged"
	LaneStateAlreadyMerged = "already-merged"
	LaneStateConflicted    = "conflicted"
)

// Trailers every lane merge commit carries.
const (
	trailerLane     = "Wb-Lane"
	trailerReview   = "Wb-Review"
	trailerDigest   = "Wb-Review-Digest"
	trailerReviewer = "Wb-Reviewer"
	trailerMergedBy = "Wb-Merged-By"
	trailerRefresh  = "Wb-Refresh"
)

// batchMergeOptions are the fixed merge settings every lane merge and every
// delta merge-tree run with, so a machine's own Git config never changes
// either result.
var batchMergeOptions = []string{"merge.renames=true", "merge.conflictStyle=merge", "rerere.enabled=false"}

// LanePin is one lane commit as the operator names it.
type LanePin struct {
	Branch          string
	SHA             string
	ReviewURL       string
	ReviewCommentID int64
}

var (
	lanePinPattern          = regexp.MustCompile(`^(\S+)@([0-9a-fA-F]{7,40})=(\S+)$`)
	commitCommentURLPattern = regexp.MustCompile(`^https://github\.com/([^/\s]+/[^/\s]+)/commit/([0-9a-fA-F]{7,40})#commitcomment-([0-9]+)$`)
)

// validBranchName reports a branch name WB passes to git.
func validBranchName(name string) bool { return worktrees.ValidBranchName(name) }

// ParseLanePin parses `<branch>@<sha>=<commit-comment-url>`.
func ParseLanePin(repository, raw string) (LanePin, error) {
	match := lanePinPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if match == nil {
		return LanePin{}, fmt.Errorf("pin %q is not <branch>@<sha>=<commit-comment-url>", raw)
	}
	if !validBranchName(match[1]) {
		return LanePin{}, fmt.Errorf("pin %q: %q is not a branch name WB accepts", raw, match[1])
	}
	sha := strings.ToLower(match[2])
	comment := commitCommentURLPattern.FindStringSubmatch(match[3])
	if comment == nil {
		return LanePin{}, fmt.Errorf("pin %q: %q is not a GitHub commit-comment URL", raw, match[3])
	}
	commented := strings.ToLower(comment[2])
	if !strings.EqualFold(comment[1], repository) || (!strings.HasPrefix(commented, sha) && !strings.HasPrefix(sha, commented)) {
		return LanePin{}, fmt.Errorf("pin %q: the review comment is on %s@%s, not %s@%s", raw, comment[1], comment[2], repository, sha)
	}
	id, err := strconv.ParseInt(comment[3], 10, 64)
	if err != nil {
		return LanePin{}, fmt.Errorf("pin %q: comment id %q: %w", raw, comment[3], err)
	}
	return LanePin{Branch: match[1], SHA: sha, ReviewURL: match[3], ReviewCommentID: id}, nil
}

// LaneMerge is one pinned lane and what happened to it.
type LaneMerge struct {
	Branch        string   `json:"branch"`
	SHA           string   `json:"sha"`
	Subject       string   `json:"subject,omitempty"`
	Review        string   `json:"review"`
	ReviewDigest  string   `json:"review_digest,omitempty"`
	Reviewer      string   `json:"reviewer,omitempty"`
	State         string   `json:"state"`
	MergeCommit   string   `json:"merge_commit,omitempty"`
	ConflictPaths []string `json:"conflict_paths,omitempty"`
}

// BatchIssue is one refusal among several reported together.
type BatchIssue struct {
	Code   string `json:"code"`
	Source string `json:"source,omitempty"`
	Reason string `json:"reason"`
}

// IntegrationResult is the envelope `wb pr batch add` and `wb integration
// merge` return.
type IntegrationResult struct {
	SchemaVersion int                         `json:"v"`
	Verb          string                      `json:"verb"`
	Outcome       LandOutcome                 `json:"outcome"`
	RefusalCode   string                      `json:"refusal_code,omitempty"`
	Reason        string                      `json:"reason,omitempty"`
	Refusals      []BatchIssue                `json:"refusals,omitempty"`
	Command       string                      `json:"sanctioned_command,omitempty"`
	Worktree      string                      `json:"worktree,omitempty"`
	Integration   string                      `json:"integration"`
	Head          string                      `json:"head,omitempty"`
	Lanes         []LaneMerge                 `json:"lanes,omitempty"`
	Checks        *quality.VerificationReport `json:"checks,omitempty"`
	Refreshed     string                      `json:"refreshed,omitempty"`
	Pushed        bool                        `json:"pushed"`
	Changed       bool                        `json:"changed"`
}

// ExitCode maps the outcome onto WB's exit contract.
func (result IntegrationResult) ExitCode() int {
	switch result.Outcome {
	case LandSuccess:
		return 0
	case LandRefused:
		return 2
	default:
		return 1
	}
}

func (result IntegrationResult) refuse(code, reason, command string) IntegrationResult {
	result.Outcome, result.RefusalCode, result.Reason, result.Command = LandRefused, code, reason, command
	return result
}

func (result IntegrationResult) finding(code, reason, command string) IntegrationResult {
	result.Outcome, result.RefusalCode, result.Reason, result.Command = LandFindings, code, reason, command
	return result
}

// MarshalIntegrationResult renders the JSON envelope.
func MarshalIntegrationResult(result IntegrationResult) ([]byte, error) {
	return json.MarshalIndent(result, "", "  ")
}

// IntegrationText renders the text form of a result.
func IntegrationText(result IntegrationResult) string {
	var text strings.Builder
	fmt.Fprintf(&text, "%s: %s\n", result.Outcome, result.Reason)
	if result.RefusalCode != "" {
		fmt.Fprintf(&text, "refusal: %s\n", result.RefusalCode)
	}
	for _, issue := range result.Refusals {
		fmt.Fprintf(&text, "  %s %s: %s\n", issue.Code, issue.Source, issue.Reason)
	}
	for _, lane := range result.Lanes {
		fmt.Fprintf(&text, "  %s@%s %s", lane.Branch, shortMergeRevision(lane.SHA), lane.State)
		if len(lane.ConflictPaths) > 0 {
			fmt.Fprintf(&text, " conflicts: %s", strings.Join(lane.ConflictPaths, ", "))
		}
		text.WriteString("\n")
	}
	if result.Checks != nil {
		for _, entry := range result.Checks.Results {
			if entry.Status == quality.StatusFailed {
				fmt.Fprintf(&text, "  check %s failed: %s\n", entry.Check, strings.TrimSpace(entry.Detail))
			}
		}
	}
	if result.Command != "" {
		fmt.Fprintf(&text, "next: %s\n", result.Command)
	}
	return text.String()
}

// IntegrationOptions configures `wb pr batch add` and `wb integration merge`.
type IntegrationOptions struct {
	Repository   string
	Integration  string
	Worktree     string
	Pins         []string
	ProjectsRoot string
	// Checks are the local checks `wb integration merge` runs before it
	// pushes; empty means the repository's integration_checks recipe, else
	// defaultIntegrationChecks.
	Checks []quality.Check
	// CheckTimeout bounds the local checks; 0 is the quality default.
	CheckTimeout time.Duration
	// To is the promotion target; empty means the repository's default
	// branch. `wb integration merge` refreshes the integration branch from it
	// whenever the branch does not contain it.
	To     string
	GitHub IntegrationGitHub

	verb        string
	run         runner.Runner
	checkout    func(worktree string) (repository string, err error)
	laneSession func(projectsRoot, repository, branch string) string
	// laneCut reports whether a task's Work Log on this machine records a
	// cut of exactly lane at sha.
	laneCut  func(projectsRoot, repository, lane, sha string) (bool, error)
	operator func() ReviewerIdentity
	verify   func(ctx context.Context, repository, dir string, checks []quality.Check, timeout time.Duration) quality.VerificationReport
}

func (options IntegrationOptions) checkoutGit() batchGit {
	run := options.run
	if run == nil {
		run = defaultRunner
	}
	return batchGit{run: run, dir: options.Worktree}
}

func (options IntegrationOptions) resolveGitHub() IntegrationGitHub {
	if options.GitHub != nil {
		return options.GitHub
	}
	return DefaultIntegrationGitHub()
}

func (options IntegrationOptions) resolveCheckout() func(string) (string, error) {
	if options.checkout != nil {
		return options.checkout
	}
	return func(worktree string) (string, error) {
		manifest, err := worktrees.ReadManifest(worktree)
		return manifest.Repository, err
	}
}

func (options IntegrationOptions) resolveLaneSession() func(string, string, string) string {
	if options.laneSession != nil {
		return options.laneSession
	}
	return claimSessionForBranch
}

func (options IntegrationOptions) resolveLaneCut() func(string, string, string, string) (bool, error) {
	if options.laneCut != nil {
		return options.laneCut
	}
	return worktrees.RecordedLaneCut
}

func (options IntegrationOptions) resolveOperator() ReviewerIdentity {
	if options.operator != nil {
		return options.operator()
	}
	return currentSessionIdentity()
}

func (options IntegrationOptions) resolveVerify() func(context.Context, string, string, []quality.Check, time.Duration) quality.VerificationReport {
	if options.verify != nil {
		return options.verify
	}
	return localChecks
}

func anyCheckPassed(report quality.VerificationReport) bool {
	for _, entry := range report.Results {
		if entry.Status == quality.StatusPassed {
			return true
		}
	}
	return false
}

// defaultIntegrationChecks run when neither --checks nor the repository's
// integration_checks recipe names any; typecheck runs only where a project
// defines it.
var defaultIntegrationChecks = []quality.Check{quality.CheckLint, quality.CheckTest, quality.CheckBuild, quality.CheckTypecheck}

// localChecks runs the repository's own local-check recipe, as `wb worktree
// merge` validates a candidate: explicit checks, else the repository's
// integration_checks, else defaultIntegrationChecks.
func localChecks(ctx context.Context, repository, dir string, checks []quality.Check, timeout time.Duration) quality.VerificationReport {
	runOptions, err := quality.RepositoryRunOptions(dir, quality.RunOptions{Timeout: timeout})
	if err != nil {
		return quality.VerificationReport{Repository: repository, Path: dir, Status: quality.StatusFailed,
			Results: []quality.VerificationEntry{{Status: quality.StatusFailed, Detail: err.Error()}}}
	}
	switch {
	case len(checks) > 0:
	case len(runOptions.IntegrationChecks) > 0:
		checks = runOptions.IntegrationChecks
	default:
		checks = defaultIntegrationChecks
	}
	return quality.VerifyWithOptions(ctx, repository, dir, checks, runOptions)
}

// claimSessionForBranch returns the WB session of this machine's active Work
// Log claim on branch, or "" when none is readable here.
func claimSessionForBranch(projectsRoot, repository, branch string) string {
	claims, _ := worktrees.ListActiveClaimSummaries(projectsRoot, "")
	return claimSessionIn(claims, repository, branch)
}

// claimSessionIn finds the claim that authored branch: the claim on that
// branch, or for a cut lane lane/<task>/<n> (n a lane number, never any
// other suffix) the claim of <task>, whose work branch the lane was cut from.
func claimSessionIn(claims []worktrees.ActiveClaimSummary, repository, branch string) string {
	task, _, ok := worktrees.ParseLaneBranch(branch)
	if !ok {
		task = ""
	}
	for _, claim := range claims {
		if strings.EqualFold(claim.Repository, repository) && (claim.Branch == branch || task != "" && claim.Task == task) {
			return claim.WBSessionID
		}
	}
	return ""
}

var reviewHeaderPattern = regexp.MustCompile(`(?m)^\*\*Review by ([^*\s]+)\*\*`)

// declaredReviewer returns the identity a review comment declares in its
// `**Review by model@harness@session**` header.
func declaredReviewer(body string) ReviewerIdentity {
	match := reviewHeaderPattern.FindStringSubmatch(body)
	if match == nil {
		return ReviewerIdentity{}
	}
	return ParseReviewerIdentity(match[1])
}

func identityComplete(identity ReviewerIdentity) bool {
	for _, part := range []string{identity.Model, identity.Harness, identity.Session} {
		if part == "" || strings.EqualFold(part, unknownIdentityPart) {
			return false
		}
	}
	return true
}

// mergerIdentityComplete reports whether an identity may be recorded as the
// merger of a lane. Unlike a reviewer identity, the model may be the literal
// "unknown": that is the truthful record when the invoking model is not
// exposed, and it does not make the merge itself unverifiable. The harness and
// session must be present and known, because they are what identify the
// operator, and a merge with guessed provenance must never be created.
func mergerIdentityComplete(identity ReviewerIdentity) bool {
	if identity.Model == "" {
		return false
	}
	for _, part := range []string{identity.Harness, identity.Session} {
		if part == "" || strings.EqualFold(part, unknownIdentityPart) {
			return false
		}
	}
	return true
}

func (options IntegrationOptions) command(verb string) string {
	return fmt.Sprintf("wb %s %s %s --worktree %s", verb, options.Repository, options.integrationArg(verb), shellSingleQuote(options.Worktree))
}

// integrationArg spells the integration branch the way verb takes it.
func (options IntegrationOptions) integrationArg(verb string) string {
	if strings.HasPrefix(verb, "pr batch") {
		return "--target " + options.Integration
	}
	return options.Integration
}

// rerunCommand is the same invocation again, pins quoted.
func (options IntegrationOptions) rerunCommand() string {
	return options.withPins(options.command(options.verb))
}

// withPins appends --to and the run's positional pins, quoted, to command.
func (options IntegrationOptions) withPins(command string) string {
	if options.To != "" {
		command += " --to " + shellSingleQuote(options.To)
	}
	for _, pin := range options.Pins {
		command += " " + shellSingleQuote(pin)
	}
	return command
}

// withMissingPins is this invocation again -- its --to and its pins -- with
// every pin in missing added, or "" when none is missing.
func (options IntegrationOptions) withMissingPins(missing []string) string {
	if len(missing) == 0 {
		return ""
	}
	command := options.rerunCommand()
	for _, pin := range missing {
		command += " " + shellSingleQuote(pin)
	}
	return command
}

func (options IntegrationOptions) remoteRef() string {
	return "refs/remotes/origin/" + options.Integration
}

// checkOperatorIdentity refuses an operator whose provenance cannot be
// recorded truthfully. It runs before any source merge or target refresh, so a
// refused run leaves the integration branch exactly as it was rather than
// creating a merge whose Wb-Merged-By nobody can read or resume.
func (options IntegrationOptions) checkOperatorIdentity() *BatchIssue {
	operator := options.resolveOperator()
	if mergerIdentityComplete(operator) {
		return nil
	}
	return &BatchIssue{Code: BatchRefusalOperatorIdentityIncomplete,
		Reason: fmt.Sprintf("merger identity %q has no known harness and session; the model may be %q when it is not exposed, but WB never guesses the harness or session: record both and rerun", operator.String(), unknownIdentityPart)}
}

// checkWorktree applies REQ batch-construction's worktree rule and fetches
// origin/<integration>.
func (options IntegrationOptions) checkWorktree(ctx context.Context, git batchGit) *BatchIssue {
	create := fmt.Sprintf("wb worktree create <task> %s --base %s --model <model> --original-prompt-file -", options.Repository, options.Integration)
	refuse := func(reason string) *BatchIssue {
		return &BatchIssue{Code: BatchRefusalWorktree, Reason: reason + "; create one with: " + create}
	}
	if strings.TrimSpace(options.Worktree) == "" {
		return refuse("no integration worktree given")
	}
	repository, err := options.resolveCheckout()(options.Worktree)
	switch {
	case err != nil:
		return refuse(fmt.Sprintf("%s is not a WB-managed worktree: %v", options.Worktree, err))
	case !strings.EqualFold(repository, options.Repository):
		return refuse(fmt.Sprintf("%s is a worktree of %s, not %s", options.Worktree, repository, options.Repository))
	}
	status, err := git.out(ctx, "status", "--porcelain")
	if err != nil {
		return refuse(err.Error())
	}
	if status != "" {
		return refuse(fmt.Sprintf("%s has uncommitted changes or a merge in progress (commit a resolution with git commit --no-edit)", options.Worktree))
	}
	if _, err := git.mutate(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+options.Integration+":"+options.remoteRef()); err != nil {
		return refuse(fmt.Sprintf("fetch origin %s: %v", options.Integration, err))
	}
	contains, err := git.test(ctx, "merge-base", "--is-ancestor", options.remoteRef(), "HEAD")
	if err != nil {
		return refuse(err.Error())
	}
	if !contains {
		return refuse(fmt.Sprintf("HEAD of %s does not contain origin/%s", options.Worktree, options.Integration))
	}
	return nil
}

// verifyPins applies REQ batch-source-pins to every pin and returns the
// lanes, or every refusal together.
func (options IntegrationOptions) verifyPins(ctx context.Context, git batchGit, pins []LanePin) ([]LaneMerge, []BatchIssue, error) {
	github := options.resolveGitHub()
	operator := options.resolveOperator()
	var lanes []LaneMerge
	var issues []BatchIssue
	for _, pin := range pins {
		label := pin.Branch + "@" + pin.SHA
		issue := func(code, reason string) {
			issues = append(issues, BatchIssue{Code: code, Source: label, Reason: reason})
		}
		remote := "refs/remotes/origin/" + pin.Branch
		if result, err := git.mutate(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+pin.Branch+":"+remote); err != nil {
			if runner.Indeterminate(err) || !strings.Contains(result.Stderr, "couldn't find remote ref") {
				return nil, nil, fmt.Errorf("fetch origin %s: %w", pin.Branch, err)
			}
			issue(BatchRefusalSourceNotOnBranch, fmt.Sprintf("origin has no branch %s", pin.Branch))
			continue
		}
		resolved, err := git.exec(ctx, "rev-parse", "--verify", "--quiet", pin.SHA+"^{commit}")
		if err != nil {
			// Exit 1 under a live context, with every stream complete, is
			// git's answer that the pin names no unique commit; any other
			// failure -- a cut answer, a stopped or broken git -- answered
			// nothing about the pin.
			if resolved.ExitCode != 1 || runner.Indeterminate(err) {
				return nil, nil, fmt.Errorf("resolve pin %s: %w: %s", pin.SHA, err, strings.TrimSpace(resolved.Stderr))
			}
			issue(BatchRefusalSourceNotOnBranch, fmt.Sprintf("%s is not a unique commit", pin.SHA))
			continue
		}
		full := strings.TrimSpace(resolved.Stdout)
		if onBranch, err := git.test(ctx, "merge-base", "--is-ancestor", full, remote); err != nil {
			return nil, nil, err
		} else if !onBranch {
			issue(BatchRefusalSourceNotOnBranch, fmt.Sprintf("%s is not on origin/%s", shortMergeRevision(full), pin.Branch))
			continue
		}
		lane := LaneMerge{Branch: pin.Branch, SHA: full, Review: pin.ReviewURL, State: LaneStatePending}
		if merged, err := git.test(ctx, "merge-base", "--is-ancestor", full, "HEAD"); err != nil {
			return nil, nil, err
		} else if merged {
			// Only through a recorded merge: a resolution committed without
			// --no-edit loses the trailers, and a rerun must not skip past it.
			recorded, err := options.mergedThroughRecord(ctx, git, full)
			if err != nil {
				return nil, nil, err
			}
			if !recorded {
				issue(BatchRefusalUnrecordedMerge, fmt.Sprintf("%s is in HEAD only through a merge without its Wb-Lane trailers; amend that merge with git commit --amend and the trailers WB printed, or recreate the worktree", shortMergeRevision(full)))
				continue
			}
			lane.State = LaneStateAlreadyMerged
			lanes = append(lanes, lane)
			continue
		}
		code, reason, comment, reviewer, err := options.laneGate(ctx, git, github, operator, pin.Branch, full, "HEAD", pin.ReviewCommentID, pin.ReviewURL)
		if err != nil {
			return nil, nil, err
		}
		if code != "" {
			issue(code, reason)
			continue
		}
		lane.ReviewDigest, lane.Reviewer = ReviewDigest(comment.Body), reviewer.String()
		lanes = append(lanes, lane)
	}
	return lanes, issues, nil
}

// laneGate applies REQ batch-source-pins' review binding and REQ
// batch-lane-gates to one lane commit: one commit on the integration branch,
// a review comment on it ending Reviewed-Head naming it, by a complete
// identity that is neither the author of any lane it is (laneNames) nor the
// operator, whose last VERDICT: line is landable. With order, it also applies
// the ordering rule against the history order reaches (laneOrderRefusal). It
// returns the refusal code and reason, both "" when the lane passes.
func (options IntegrationOptions) laneGate(ctx context.Context, git batchGit, github commitCommentReader, operator ReviewerIdentity, branch, sha, order string, commentID int64, reviewURL string) (string, string, CommitComment, ReviewerIdentity, error) {
	if reason, err := options.laneShapeRefusal(ctx, git, sha); err != nil || reason != "" {
		return BatchRefusalLaneNotSingleCommit, reason, CommitComment{}, ReviewerIdentity{}, err
	}
	names, err := laneNames(ctx, git, branch, sha)
	if err != nil {
		return "", "", CommitComment{}, ReviewerIdentity{}, err
	}
	if order != "" {
		if code, reason, err := laneOrderRefusal(ctx, git, branch, sha, order); err != nil || code != "" {
			return code, reason, CommitComment{}, ReviewerIdentity{}, err
		}
	}
	comment, err := github.CommitComment(ctx, options.Repository, commentID)
	if err != nil {
		return BatchRefusalSourceUnreviewed, err.Error(), comment, ReviewerIdentity{}, nil
	}
	if !strings.EqualFold(comment.CommitID, sha) {
		return BatchRefusalSourceUnreviewed, fmt.Sprintf("review comment %d is on %s, not %s", commentID, shortMergeRevision(comment.CommitID), shortMergeRevision(sha)), comment, ReviewerIdentity{}, nil
	}
	if reviewed, parseErr := parseReviewedHeadLine(comment.Body); parseErr != nil || reviewed != sha {
		return BatchRefusalSourceUnreviewed, fmt.Sprintf("review %s does not end Reviewed-Head: %s", reviewURL, sha), comment, ReviewerIdentity{}, nil
	}
	reviewer := declaredReviewer(comment.Body)
	// Independence is judged on the session alone: the same session
	// declaring another model name is still the same author. A cut's author
	// is its task's, under whatever branch name it was pinned.
	selfReview := strings.EqualFold(reviewer.Session, operator.Session)
	for _, name := range append([]string{branch}, names...) {
		author := options.resolveLaneSession()(options.ProjectsRoot, options.Repository, name)
		selfReview = selfReview || author != "" && strings.EqualFold(reviewer.Session, author)
	}
	if !identityComplete(reviewer) || selfReview {
		return BatchRefusalSourceSelfReview, fmt.Sprintf("review identity %q is incomplete, the lane author's, or the operator's", reviewer.String()), comment, reviewer, nil
	}
	if !landableVerdict(comment.Body) {
		return BatchRefusalSourceNotLandable, fmt.Sprintf("review %s does not end with a VERDICT: line saying blockers=0 majors=0 land=yes", reviewURL), comment, reviewer, nil
	}
	return "", "", comment, reviewer, nil
}

// laneOrderRefusal is REQ batch-lane-gates' one ordering rule for the commit
// sha merged as branch, judged as each lane it is (laneNames), against the
// other cuts the history ref reaches: a lane of its task numbered higher,
// there, on origin or in the history alsoSupersede reaches, supersedes it; a
// lower one in ref's history that sha (so the integration commit it was cut
// from) lacks means it was cut before that lane merged, and another cut under
// its own number means a number was reused. It returns the refusal code and
// reason, or "".
func laneOrderRefusal(ctx context.Context, git batchGit, branch, sha, ref string, alsoSupersede ...string) (string, string, error) {
	names, err := laneNames(ctx, git, branch, sha)
	if err != nil {
		return "", "", err
	}
	for _, name := range names {
		task, number, _ := worktrees.ParseLaneBranch(name)
		reached, err := lanesReachable(ctx, git, task, ref)
		if err != nil {
			return "", "", err
		}
		numbers, err := remoteLaneNumbers(ctx, git, task)
		if err != nil {
			return "", "", err
		}
		for _, lane := range reached {
			numbers = append(numbers, lane.number)
		}
		if len(alsoSupersede) > 0 {
			elsewhere, err := lanesReachable(ctx, git, task, alsoSupersede...)
			if err != nil {
				return "", "", err
			}
			for _, lane := range elsewhere {
				numbers = append(numbers, lane.number)
			}
		}
		if newest := slices.Max(append(numbers, number)); newest > number {
			return IntegrationRefusalLaneSuperseded, fmt.Sprintf("%s is superseded by lane/%s/%d, cut later from the same work branch; merge lane/%s/%d instead", name, task, newest, task, newest), nil
		}
		for _, lane := range reached {
			if lane.number == number && lane.sha != sha {
				return IntegrationRefusalLaneUnsynced, fmt.Sprintf("%s names two cuts, %s and %s; merge the integration branch into the work branch, push, and cut again", name, shortMergeRevision(lane.sha), shortMergeRevision(sha)), nil
			}
			if lane.number >= number {
				continue
			}
			// An unanswered question is an error, never "cut before".
			inBase, err := git.test(ctx, "merge-base", "--is-ancestor", lane.sha, sha)
			if err != nil {
				return "", "", err
			}
			if !inBase {
				return IntegrationRefusalLaneUnsynced, fmt.Sprintf("%s was cut before %s merged; merge the integration branch into the work branch, push, and cut again", name, lane.name), nil
			}
		}
	}
	return "", "", nil
}

// reachedLane is one cut of a task found in history.
type reachedLane struct {
	name   string
	number int
	sha    string
}

// lanesReachable lists every cut of task reachable from refs, read from the
// commits' trailer blocks, never a journal, so it holds on any machine: a
// commit whose own Wb-Lane-Cut trailer names a lane of task, and the merged
// commit of a Wb-Lane merge under such a lane's name, through any parent.
func lanesReachable(ctx context.Context, git batchGit, task string, refs ...string) ([]reachedLane, error) {
	entries, err := commitLog(ctx, git, append(append([]string{"--grep=^Wb-Lane"}, refs...), "--")...)
	if err != nil {
		return nil, err
	}
	var lanes []reachedLane
	add := func(name, sha string) {
		other, number, ok := worktrees.ParseLaneBranch(name)
		if ok && other == task && !slices.Contains(lanes, reachedLane{name, number, sha}) {
			lanes = append(lanes, reachedLane{name, number, sha})
		}
	}
	for _, entry := range entries {
		for _, cut := range trailerValues(entry.message, laneCutKey) {
			add(cut, entry.sha)
		}
		// A merge counts only when its trailer block holds that one Wb-Lane.
		if record, ok := laneMergeOf(entry); ok && slices.Equal(trailerValues(entry.message, trailerLane), []string{record.Branch + "@" + record.SHA}) {
			add(record.Branch, record.SHA)
		}
	}
	return lanes, nil
}

// logEntry is one commit as commitLog read it.
type logEntry struct {
	sha     string
	parents []string
	// subject is git's %s: the title paragraph joined onto one line.
	subject string
	// message is the raw message, %B, byte for byte.
	message string
}

// commitLogCommand is the one git log invocation every commit message,
// trailer and lane identity read goes through. Each option pins what a
// repository's or user's configuration would otherwise change:
// --literal-pathspecs reads a path argument as that exact path, never as
// pathspec magic; -z ends every record in a NUL; --encoding=UTF-8 overrides
// i18n.logOutputEncoding; --no-show-signature overrides log.showSignature,
// whose signature check git would print ahead of a record; --basic-regexp
// overrides grep.patternType for a --grep prefilter. Comment characters and
// trailer.* settings change nothing because WB parses %B itself
// (trailerValues, parseLaneTrailers).
var commitLogCommand = []string{"--literal-pathspecs", "log", "-z", "--encoding=UTF-8", "--no-show-signature", "--basic-regexp", "--format=%H %P%n%s%n%B"}

// commitLog runs git log over args, one entry per commit. Each record is
// "%H %P", a newline, %s, a newline, then %B, and ends in a NUL: git refuses
// a NUL in a commit message and joins the subject onto one line, so no
// message can split a record or forge one. Stdout is read untrimmed and only
// that framing is removed, so a message keeps every byte, its final one
// included. Output that does not end a record, or a record whose first line
// is not exactly a commit ID and its parents (SHA-1 or SHA-256), is an
// error, never skipped.
func commitLog(ctx context.Context, git batchGit, args ...string) ([]logEntry, error) {
	command := append(slices.Clone(commitLogCommand), args...)
	result, err := git.exec(ctx, command...)
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(command, " "), err, strings.TrimSpace(result.Stderr))
	}
	if result.Stdout == "" {
		return nil, nil
	}
	if !strings.HasSuffix(result.Stdout, "\x00") {
		return nil, fmt.Errorf("git log %s printed a record that does not end in a NUL", strings.Join(args, " "))
	}
	var entries []logEntry
	for _, record := range strings.Split(strings.TrimSuffix(result.Stdout, "\x00"), "\x00") {
		entry, ok := logRecord(record)
		if !ok {
			return nil, fmt.Errorf("git log %s printed a record %q that is not a commit ID and its parents, its subject, and its message", strings.Join(args, " "), record)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// logRecord reads one commitLog record: "<sha> <parent>...", a newline, the
// subject, a newline, the message.
func logRecord(record string) (logEntry, bool) {
	header, rest, found := strings.Cut(record, "\n")
	subject, message, framed := strings.Cut(rest, "\n")
	sha, parentList, spaced := strings.Cut(header, " ")
	if !found || !framed || !spaced || !objectIDPattern.MatchString(sha) {
		return logEntry{}, false
	}
	var parents []string
	if parentList != "" {
		parents = strings.Split(parentList, " ")
	}
	if slices.ContainsFunc(parents, func(id string) bool { return !objectIDPattern.MatchString(id) }) {
		return logEntry{}, false
	}
	return logEntry{sha: sha, parents: parents, subject: subject, message: message}, true
}

// commitMessage reads one commit through commitLog.
func commitMessage(ctx context.Context, git batchGit, revision string) (logEntry, error) {
	entries, err := commitLog(ctx, git, "-1", revision, "--")
	if err != nil {
		return logEntry{}, err
	}
	if len(entries) != 1 {
		return logEntry{}, fmt.Errorf("git log -1 %s printed %d commits, not one", revision, len(entries))
	}
	return entries[0], nil
}

// trailerValues returns the value of every key trailer in message's trailer
// block, one entry per trailer (an empty value included), parsed here from
// the raw message so that no git configuration -- comment character, trailer
// separators, trailer key aliases -- changes what a commit says. The block is
// git's under default configuration: the last paragraph after the title, once
// the ignored end of the message is dropped (messageEnd), when every line in
// it is a trailer, or at least a quarter are and one is a Signed-off-by: or
// cherry-pick line git writes itself. A trailer is "<token>: <value>", token
// letters, digits and '-', optionally followed by blanks before the ':'; a
// line starting with a blank continues the trailer above it, kept as git
// prints it (no lane name has one, so such a value names none). Unlike git, the
// key matches exactly: wb writes these trailers, and a differently cased
// token is no trailer of its.
func trailerValues(message, key string) []string {
	lines := strings.Split(message, "\n")
	end := messageEnd(lines)
	if !slices.ContainsFunc(lines[:end], blankLine) {
		return nil // the title is never a trailer block
	}
	start := end
	for !blankLine(lines[start-1]) {
		start--
	}
	block := lines[start:end]
	if !trailerBlock(block) {
		return nil
	}
	var values []string
	last := -1
	for _, line := range block {
		switch {
		case strings.HasPrefix(line, "#"):
		case last >= 0 && gitSpaceAt(line):
			values[last] += "\n" + line
		default:
			last = -1
			if at := trailerSeparator(line); at >= 1 && strings.Trim(line[:at], gitSpace) == key {
				values = append(values, strings.Trim(line[at+1:], gitSpace))
				last = len(values) - 1
			}
		}
	}
	return values
}

// messageEnd is where a message's text ends for its trailers: before a
// scissors line and everything after it, then before trailing blank lines,
// lines starting with '#', and the conflicts hint git merge appends
// ("<c> Conflicts:" over "<c>\t<path>" lines, or the older "Conflicts:" over
// tab-indented paths), whatever comment character <c> the committer's
// repository used.
func messageEnd(lines []string) int {
	end := len(lines)
	if scissors := slices.IndexFunc(lines, scissorsLine); scissors >= 0 {
		end = scissors
	}
	for end > 0 {
		if line := lines[end-1]; blankLine(line) || strings.HasPrefix(line, "#") {
			end--
			continue
		}
		hint := conflictsHint(lines[:end])
		if hint < 0 {
			break
		}
		end = hint
	}
	return end
}

// scissorsPattern is git's scissors line, "<c> " then the cut line, under
// any comment character <c>.
var scissorsPattern = regexp.MustCompile(`^\S+ -{24} >8 -{24}$`)

// scissorsLine reports whether line is a scissors line: git ends a message
// before the first one (wt_status_locate_end). A line that is itself a
// trailer ("Wb-Lane-Cut: ------------------------ >8 ...") is git's trailer
// under its default comment character, never a scissors line.
func scissorsLine(line string) bool {
	return scissorsPattern.MatchString(line) && trailerSeparator(line) < 1
}

// conflictsHintHeader is the first line of git merge's conflicts hint.
var conflictsHintHeader = regexp.MustCompile(`^(?:(\S+) )?Conflicts:$`)

// conflictsHint returns where a conflicts hint ending lines starts, or -1.
// Git itself drops the old "Conflicts:" block, paths or none; a heading with
// a comment character drops only with a "<c>\t<path>" line under it naming
// a path, so a body line such as "Known Conflicts:" is never taken for one.
// A heading that is itself a trailer ("Wb-Lane-Cut: Conflicts:") is git's
// trailer under its default comment character, never a hint, so it cannot
// hide the trailer block it ends.
func conflictsHint(lines []string) int {
	for index := len(lines) - 1; index >= 0 && !blankLine(lines[index]); index-- {
		match := conflictsHintHeader.FindStringSubmatch(lines[index])
		if match == nil || match[1] != "" && trailerSeparator(lines[index]) >= 1 {
			continue
		}
		paths := 0
		for _, path := range lines[index+1:] {
			switch {
			case strings.HasPrefix(path, match[1]+"\t"):
				if !blankLine(path[len(match[1])+1:]) {
					paths++
				}
			case match[1] == "" || path != match[1]:
				return -1
			}
		}
		if match[1] != "" && paths == 0 {
			return -1
		}
		return index
	}
	return -1
}

// trailerBlock applies git's test of a final paragraph: trailers only, or at
// least a quarter trailers with a line git itself generates.
func trailerBlock(block []string) bool {
	trailers, others, continued, generated := 0, 0, 0, false
	for index := len(block) - 1; index >= 0; index-- {
		switch line := block[index]; {
		case strings.HasPrefix(line, "#"):
			others, continued = others+continued, 0
		case strings.HasPrefix(line, "Signed-off-by: ") || strings.HasPrefix(line, "(cherry picked from commit "):
			trailers, continued, generated = trailers+1, 0, true
		case trailerSeparator(line) >= 1:
			trailers, continued = trailers+1, 0
		case gitSpaceAt(line):
			continued++
		default:
			others, continued = others+continued+1, 0
		}
	}
	others += continued
	return trailers > 0 && (others == 0 || generated && trailers*3 >= others)
}

// trailerSeparator is git's find_separator with the default separator ':':
// the index of the ':' ending a token of letters, digits and '-' that blanks
// may follow, or -1.
func trailerSeparator(line string) int {
	blank := false
	for index := 0; index < len(line); index++ {
		switch c := line[index]; {
		case c == ':':
			return index
		case !blank && (c == '-' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'):
		case index > 0 && (c == ' ' || c == '\t'):
			blank = true
		default:
			return -1
		}
	}
	return -1
}

// gitSpace is what git's own isspace accepts: no vertical tab, form feed or
// non-ASCII space.
const gitSpace = " \t\n\r"

func blankLine(line string) bool {
	return strings.Trim(line, gitSpace) == ""
}

// gitSpaceAt reports whether a non-empty line starts with a git space, so
// it continues the trailer above.
func gitSpaceAt(line string) bool {
	return strings.IndexByte(gitSpace, line[0]) >= 0
}

// laneNames lists the lanes a candidate commit is judged as: branch, when it
// is lane/<task>/<n>, and the lane its one Wb-Lane-Cut trailer (in the
// trailer block, never the subject) names. An ordinary commit on an ordinary
// branch is none. More than one such trailer, or a lane branch whose trailer
// names another lane, is an error: nothing is merged or pushed.
func laneNames(ctx context.Context, git batchGit, branch, sha string) ([]string, error) {
	commit, err := commitMessage(ctx, git, sha)
	if err != nil {
		return nil, err
	}
	message := commit.message
	var names []string
	_, _, isLane := worktrees.ParseLaneBranch(branch)
	if isLane {
		names = append(names, branch)
	}
	switch cuts := trailerValues(message, laneCutKey); {
	case len(cuts) > 1:
		return nil, fmt.Errorf("%s carries %d %s trailers; a cut names exactly one lane", shortMergeRevision(sha), len(cuts), laneCutTrailer)
	case len(cuts) == 0 || cuts[0] == branch:
	case isLane:
		return nil, fmt.Errorf("%s is %s, but its %s trailer names %s", shortMergeRevision(sha), branch, laneCutTrailer, cuts[0])
	default:
		if _, _, ok := worktrees.ParseLaneBranch(cuts[0]); ok {
			names = append(names, cuts[0])
		}
	}
	return names, nil
}

// laneShapeRefusal applies REQ batch-lane-gates' shape rule: the pinned commit
// has exactly one parent, and that parent is history of origin/<integration>.
// It returns why not, or "".
func (options IntegrationOptions) laneShapeRefusal(ctx context.Context, git batchGit, sha string) (string, error) {
	parents, err := git.out(ctx, "rev-list", "--parents", "-n", "1", sha)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(parents)[1:]
	if len(fields) != 1 {
		return fmt.Sprintf("%s has %d parents; a lane is one commit (cut it with wb lane cut --integration %s)", shortMergeRevision(sha), len(fields), options.Integration), nil
	}
	if onIntegration, err := git.test(ctx, "merge-base", "--is-ancestor", fields[0], options.remoteRef()); err != nil || onIntegration {
		return "", err
	}
	return fmt.Sprintf("the parent %s of %s is not on origin/%s; a lane is one commit on the integration branch (cut it with wb lane cut --integration %s)",
		shortMergeRevision(fields[0]), shortMergeRevision(sha), options.Integration, options.Integration), nil
}

var (
	verdictLinePattern  = regexp.MustCompile(`(?m)^VERDICT:(.*)$`)
	verdictTokenPattern = regexp.MustCompile(`^(blockers|majors|minors|land)=(\S+)$`)
	verdictCountPattern = regexp.MustCompile(`^[0-9]+$`)
)

// landableVerdict reports whether the last VERDICT: line of a review is well
// formed and says blockers=0, majors=0 and land=yes (REQ batch-lane-gates).
// Well formed means space- or comma-separated key=value tokens only, from
// blockers, majors, minors and land, none repeated; integer counts; land
// exactly yes or no; blockers, majors and land present.
func landableVerdict(body string) bool {
	lines := verdictLinePattern.FindAllStringSubmatch(body, -1)
	if len(lines) == 0 {
		return false
	}
	values := map[string]string{}
	for _, token := range strings.FieldsFunc(lines[len(lines)-1][1], func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\r' }) {
		match := verdictTokenPattern.FindStringSubmatch(token)
		if match == nil || values[match[1]] != "" {
			return false
		}
		if (match[1] == "land" && match[2] != "yes" && match[2] != "no") || (match[1] != "land" && !verdictCountPattern.MatchString(match[2])) {
			return false
		}
		values[match[1]] = match[2]
	}
	return values["blockers"] == "0" && values["majors"] == "0" && values["land"] == "yes"
}

// mergedThroughRecord reports whether sha, already in HEAD, is either on
// origin/<integration> or brought in by a local first-parent merge whose
// Wb-Lane trailer names its own second parent, a commit that contains sha.
func (options IntegrationOptions) mergedThroughRecord(ctx context.Context, git batchGit, sha string) (bool, error) {
	if pushed, err := git.test(ctx, "merge-base", "--is-ancestor", sha, options.remoteRef()); err != nil || pushed {
		return pushed, err
	}
	entries, err := commitLog(ctx, git, "--first-parent", "--merges", "^"+options.remoteRef(), "HEAD", "--")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		record, ok := laneMergeOf(entry)
		if !ok {
			continue
		}
		if contains, err := git.test(ctx, "merge-base", "--is-ancestor", sha, record.SHA); err != nil || contains {
			return contains, err
		}
	}
	return false, nil
}

// refreshFromTarget resolves and fetches the promotion target and, when the
// integration branch does not contain it (the target moved, or a promotion
// squashed), merges the target into the integration branch as a recorded
// refresh, so the promotion pull request is never behind its target. It returns the target's remote ref, the
// target SHA it merged ("" when none was needed), and a finding when the
// refresh conflicts or the target is not a branch WB accepts.
func (options IntegrationOptions) refreshFromTarget(ctx context.Context, git batchGit) (string, string, func(IntegrationResult) IntegrationResult, error) {
	github := options.resolveGitHub()
	to := options.To
	if to == "" {
		var err error
		if to, err = github.DefaultBranch(ctx, options.Repository); err != nil {
			return "", "", nil, err
		}
	}
	if !validBranchName(to) {
		return "", "", func(result IntegrationResult) IntegrationResult {
			return result.refuse(BatchRefusalPinInvalid, fmt.Sprintf("%q is not a branch name WB accepts", to), "")
		}, nil
	}
	ref := "refs/remotes/origin/" + to
	if _, err := git.mutate(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+to+":"+ref); err != nil {
		return "", "", nil, err
	}
	if contained, err := git.test(ctx, "merge-base", "--is-ancestor", ref, "HEAD"); err != nil || contained {
		return ref, "", nil, err
	}
	tip, err := git.out(ctx, "rev-parse", ref)
	if err != nil {
		return ref, "", nil, err
	}
	subject := fmt.Sprintf("Merge %s (%s) into %s", to, shortMergeRevision(tip), options.Integration)
	trailers := fmt.Sprintf("%s: %s@%s\n%s: %s", trailerRefresh, to, tip, trailerMergedBy, options.resolveOperator().String())
	if _, mergeErr := git.mutate(ctx, configArgs(batchMergeOptions, "merge", "--no-ff", "--no-edit", "--no-log", "-m", subject, "-m", trailers, tip)...); mergeErr != nil {
		if runner.Indeterminate(mergeErr) {
			return ref, "", nil, mergeErr
		}
		conflicts, listErr := git.out(ctx, "diff", "--name-only", "--diff-filter=U")
		if listErr != nil || conflicts == "" {
			return ref, "", nil, mergeErr
		}
		return ref, tip, func(result IntegrationResult) IntegrationResult {
			return result.finding(BatchRefusalConflict,
				fmt.Sprintf("refreshing from %s conflicts in %s; resolve them in %s, run git commit --no-edit, and rerun",
					to, strings.ReplaceAll(conflicts, "\n", ", "), options.Worktree), options.rerunCommand())
		}, nil
	}
	return ref, tip, nil, nil
}

// localMerges walks every local first-parent merge not yet on
// origin/<integration>. It returns the first that neither names its own
// second parent in Wb-Lane trailers nor brings in target history, and the
// lane-gate issues (REQ batch-lane-gates) of the recorded lane merges, so a
// merge made by hand, or one a rerun recognised as already merged, is gated
// before it is pushed. A recorded merge WB did not make this run from a
// verified pin (merged, keyed branch@sha) must name a recorded lane cut, and
// a conflict-free one must carry exactly the plain merge of its parents; the
// pins of the unrecorded cuts are returned, so one rerun can name them all.
// Merges already published are not judged again.
func (options IntegrationOptions) localMerges(ctx context.Context, git batchGit, target string, merged map[string]bool) (string, []BatchIssue, []string, error) {
	entries, err := commitLog(ctx, git, "--first-parent", "--merges", "^"+options.remoteRef(), "HEAD", "--")
	if err != nil {
		return "", nil, nil, err
	}
	github, operator := options.resolveGitHub(), options.resolveOperator()
	var issues []BatchIssue
	var missing []string
	for _, entry := range entries {
		parents := entry.parents
		if record, ok := laneMergeOf(entry); ok {
			merge := entry.sha
			code, reason, err := options.localLaneMergeGate(ctx, git, github, operator, merge, parents[0], record, merged)
			if err != nil {
				return "", nil, nil, err
			}
			if code != "" {
				issues = append(issues, BatchIssue{Code: code, Source: record.Branch + "@" + record.SHA, Reason: fmt.Sprintf("local merge %s: %s", shortMergeRevision(merge), reason)})
			}
			if code == BatchRefusalLaneUnrecorded {
				missing = append(missing, record.Branch+"@"+record.SHA+"="+record.Review)
			}
			continue
		}
		if len(parents) == 2 {
			refresh, err := git.test(ctx, "merge-base", "--is-ancestor", parents[1], target)
			if err != nil {
				return "", nil, nil, err
			}
			if refresh {
				continue
			}
		}
		return entry.sha, issues, missing, nil
	}
	return "", issues, missing, nil
}

// localLaneMergeGate judges one recorded local lane merge: the lane is a
// recorded cut unless WB merged it this run from a verified pin, it passes the
// lane gates, and when its parents merge without a conflict its tree is
// exactly that merge. A conflicted merge carries the operator's resolution,
// which the promotion review reads (REQ batch-conflict-stop-rerun).
func (options IntegrationOptions) localLaneMergeGate(ctx context.Context, git batchGit, github commitCommentReader, operator ReviewerIdentity, merge, first string, record laneRecord, merged map[string]bool) (string, string, error) {
	if !merged[record.Branch+"@"+record.SHA] {
		if reason, err := options.unrecordedCut(ctx, git, record); err != nil || reason != "" {
			return BatchRefusalLaneUnrecorded, reason, err
		}
	}
	code, reason, _, _, err := options.laneGate(ctx, git, github, operator, record.Branch, record.SHA, "", record.CommentID, record.Review)
	if err != nil || code != "" {
		return code, reason, err
	}
	// The review must still be the one the merge recorded, by a reviewer
	// independent of its merger, as promotion will require (Astra M25).
	if !reviewStillBinds(ctx, github, options.Repository, record) {
		return BatchRefusalSourceUnreviewed, fmt.Sprintf("review %s no longer matches the Wb-Review-Digest the merge recorded, or its reviewer is the merge's merger; merge the lane again from a fresh pin", record.Review), nil
	}
	want, conflicts, err := laneTree(ctx, git, first, record.SHA)
	if err != nil || conflicts != nil {
		return "", "", err
	}
	got, err := git.out(ctx, "rev-parse", merge+"^{tree}")
	if err != nil {
		return "", "", err
	}
	if got != want {
		return BatchRefusalMergeTreeMismatch, fmt.Sprintf("its tree %s is not the conflict-free merge %s of its parents", shortMergeRevision(got), shortMergeRevision(want)), nil
	}
	return "", "", nil
}

// unrecordedCut says why a staged merge of a lane cut no explicit pin of
// this run names must wait: no Work Log here records a cut of any lane it is
// at its SHA. An ordinary commit, which is no lane, needs no record; its
// review binding is checked like any other.
func (options IntegrationOptions) unrecordedCut(ctx context.Context, git batchGit, record laneRecord) (string, error) {
	names, err := laneNames(ctx, git, record.Branch, record.SHA)
	if err != nil || len(names) == 0 {
		return "", err
	}
	for _, name := range names {
		if recorded, err := options.resolveLaneCut()(options.ProjectsRoot, options.Repository, name, record.SHA); err != nil || recorded {
			return "", err
		}
	}
	return fmt.Sprintf("no task's Work Log here records a cut of %s at %s; rerun naming its pin %s (the next command adds every missing pin)", strings.Join(names, " or "), shortMergeRevision(record.SHA),
		shellSingleQuote(record.Branch+"@"+record.SHA+"="+record.Review)), nil
}

// mergedThisRun keys the lanes this run's verified pins name: merged now,
// or already merged through a recorded merge (a rerun after a conflict or
// after wb pr batch add).
func mergedThisRun(lanes []LaneMerge) map[string]bool {
	merged := map[string]bool{}
	for _, lane := range lanes {
		if lane.State == LaneStateMerged || lane.State == LaneStateAlreadyMerged {
			merged[lane.Branch+"@"+lane.SHA] = true
		}
	}
	return merged
}

// laneRecord is what a lane merge commit's trailers claim.
type laneRecord struct {
	Branch    string
	SHA       string
	Review    string
	CommentID int64
	Digest    string
	Reviewer  string
	MergedBy  ReviewerIdentity
}

var (
	trailerLinePattern = regexp.MustCompile(`(?m)^(Wb-[A-Za-z-]+): (.+)$`)
	fullSHAPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// objectIDPattern is a full SHA-1 or SHA-256 object ID: the reader takes
	// either, and each caller that needs a SHA-1 lane checks for one.
	objectIDPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

// parseLaneTrailers reads a lane merge commit's trailers; ok is false unless
// every one is present and well formed. Nothing after a scissors line is
// message.
func parseLaneTrailers(message string) (laneRecord, bool) {
	values := map[string]string{}
	lines := strings.Split(message, "\n")
	if scissors := slices.IndexFunc(lines, scissorsLine); scissors >= 0 {
		message = strings.Join(lines[:scissors], "\n")
	}
	for _, match := range trailerLinePattern.FindAllStringSubmatch(message, -1) {
		values[match[1]] = strings.TrimSpace(match[2])
	}
	lane := values[trailerLane]
	at := strings.LastIndex(lane, "@")
	if at < 0 {
		return laneRecord{}, false
	}
	record := laneRecord{Branch: lane[:at], SHA: strings.ToLower(lane[at+1:]), Review: values[trailerReview],
		Digest: values[trailerDigest], Reviewer: values[trailerReviewer], MergedBy: ParseReviewerIdentity(values[trailerMergedBy])}
	comment := commitCommentURLPattern.FindStringSubmatch(record.Review)
	if !fullSHAPattern.MatchString(record.SHA) || comment == nil || record.Digest == "" || !mergerIdentityComplete(record.MergedBy) {
		return laneRecord{}, false
	}
	record.CommentID, _ = strconv.ParseInt(comment[3], 10, 64) // the pattern admits digits only
	return record, true
}

// laneTrailers is the trailer block a lane merge commit carries.
func laneTrailers(lane LaneMerge, operator ReviewerIdentity) string {
	return fmt.Sprintf("%s: %s@%s\n%s: %s\n%s: %s\n%s: %s\n%s: %s",
		trailerLane, lane.Branch, lane.SHA, trailerReview, lane.Review, trailerDigest, lane.ReviewDigest,
		trailerReviewer, lane.Reviewer, trailerMergedBy, operator.String())
}

// mergeLane makes the lane's merge commit, or returns the conflicting paths
// with the merge left in progress.
func (options IntegrationOptions) mergeLane(ctx context.Context, git batchGit, lane *LaneMerge, operator ReviewerIdentity) ([]string, error) {
	subject := fmt.Sprintf("Merge %s (%s) into %s", lane.Branch, shortMergeRevision(lane.SHA), options.Integration)
	if _, err := git.mutate(ctx, configArgs(batchMergeOptions, "merge", "--no-ff", "--no-edit", "--no-log", "-m", subject, "-m", laneTrailers(*lane, operator), lane.SHA)...); err != nil {
		if runner.Indeterminate(err) {
			return nil, err
		}
		conflicts, listErr := git.out(ctx, "diff", "--name-only", "--diff-filter=U")
		if listErr != nil || conflicts == "" {
			return nil, err
		}
		return strings.Split(conflicts, "\n"), nil
	}
	merge, err := git.out(ctx, "rev-parse", "HEAD")
	lane.MergeCommit, lane.State = merge, LaneStateMerged
	return nil, err
}

func (options IntegrationOptions) parsePins() ([]LanePin, *BatchIssue) {
	pins := make([]LanePin, 0, len(options.Pins))
	for _, raw := range options.Pins {
		pin, err := ParseLanePin(options.Repository, raw)
		if err != nil {
			return nil, &BatchIssue{Code: BatchRefusalPinInvalid, Reason: err.Error()}
		}
		pins = append(pins, pin)
	}
	return pins, nil
}

func (options IntegrationOptions) newResult() IntegrationResult {
	return IntegrationResult{SchemaVersion: 1, Verb: options.verb, Worktree: options.Worktree, Integration: options.Integration}
}

// AddToBatch is `wb pr batch add`: verify every pin, then merge each one into
// the integration worktree with its own merge commit. It never pushes.
func AddToBatch(ctx context.Context, options IntegrationOptions) (IntegrationResult, error) {
	if options.verb == "" {
		options.verb = "pr batch add"
	}
	result := options.newResult()
	if !validBranchName(options.Integration) {
		return result.refuse(BatchRefusalPinInvalid, fmt.Sprintf("%q is not a branch name WB accepts", options.Integration), ""), nil
	}
	pins, issue := options.parsePins()
	if issue != nil {
		return result.refuse(issue.Code, issue.Reason, ""), nil
	}
	if issue := options.checkOperatorIdentity(); issue != nil {
		return result.refuse(issue.Code, issue.Reason, ""), nil
	}
	git := options.checkoutGit()
	if issue := options.checkWorktree(ctx, git); issue != nil {
		return result.refuse(issue.Code, issue.Reason, ""), nil
	}
	lanes, issues, err := options.verifyPins(ctx, git, pins)
	if err != nil {
		return result, err
	}
	if len(issues) > 0 {
		result.Refusals = issues
		return result.refuse(issues[0].Code, fmt.Sprintf("%d of %d pins refused; nothing was merged", len(issues), len(pins)), ""), nil
	}
	operator := options.resolveOperator()
	merged := 0
	for i := range lanes {
		lane := &lanes[i]
		if lane.State == LaneStateAlreadyMerged {
			continue
		}
		// An earlier pin of this run may already contain this one.
		if contained, err := git.test(ctx, "merge-base", "--is-ancestor", lane.SHA, "HEAD"); err != nil {
			return result, err
		} else if contained {
			lane.State = LaneStateAlreadyMerged
			continue
		}
		conflicts, err := options.mergeLane(ctx, git, lane, operator)
		if err != nil {
			return result, err
		}
		if conflicts != nil {
			lane.State, lane.ConflictPaths = LaneStateConflicted, conflicts
			result.Lanes, result.Changed = lanes, true
			return result.finding(BatchRefusalConflict,
				fmt.Sprintf("merging %s@%s conflicts in %s; resolve them in %s, run git commit --no-edit, and rerun", lane.Branch, shortMergeRevision(lane.SHA), strings.Join(conflicts, ", "), options.Worktree),
				options.rerunCommand()), nil
		}
		merged++
	}
	result.Lanes, result.Changed = lanes, merged > 0
	if result.Head, err = git.out(ctx, "rev-parse", "HEAD"); err != nil {
		return result, err
	}
	result.Outcome = LandSuccess
	result.Reason = fmt.Sprintf("merged %d lane(s), %d already merged", merged, len(lanes)-merged)
	if options.verb == "pr batch add" {
		// The pins stay named, so publishing needs no Work Log record of them.
		result.Command = options.withPins(options.command("integration merge"))
	}
	return result, nil
}

// MergeIntegration is `wb integration merge`: AddToBatch for any pins, then
// the repository's local checks on the result, then a push without force.
func MergeIntegration(ctx context.Context, options IntegrationOptions) (IntegrationResult, error) {
	options.verb = "integration merge"
	result := options.newResult()
	if !validBranchName(options.Integration) {
		return result.refuse(BatchRefusalPinInvalid, fmt.Sprintf("%q is not a branch name WB accepts", options.Integration), ""), nil
	}
	// Refuse unrecordable operator provenance before any source merge or
	// target refresh, including a pinless run: a merge WB cannot attribute is
	// worse than a refusal.
	if issue := options.checkOperatorIdentity(); issue != nil {
		return result.refuse(issue.Code, issue.Reason, ""), nil
	}
	git := options.checkoutGit()
	if len(options.Pins) > 0 {
		added, err := AddToBatch(ctx, options)
		if err != nil || added.Outcome != LandSuccess {
			return added, err
		}
		result = added
	} else {
		if issue := options.checkWorktree(ctx, git); issue != nil {
			return result.refuse(issue.Code, issue.Reason, ""), nil
		}
	}
	target, refreshed, finding, err := options.refreshFromTarget(ctx, git)
	if err != nil {
		return result, err
	}
	result.Refreshed = refreshed
	if finding != nil {
		return finding(result), nil
	}
	head, err := git.out(ctx, "rev-parse", "HEAD")
	if err != nil {
		return result, err
	}
	remote, err := git.out(ctx, "rev-parse", options.remoteRef())
	if err != nil {
		return result, err
	}
	result.Head, result.Command = head, ""
	if head == remote {
		result.Outcome, result.Reason = LandSuccess, fmt.Sprintf("origin/%s is already at %s; nothing to check or push", options.Integration, shortMergeRevision(head))
		return result, nil
	}
	// Whatever is pushed must be what WB merged: every local merge carries
	// trailers naming its own second parent.
	unrecorded, issues, missing, err := options.localMerges(ctx, git, target, mergedThisRun(result.Lanes))
	switch {
	case err != nil:
		return result, err
	case unrecorded != "":
		return result.refuse(BatchRefusalUnrecordedMerge,
			fmt.Sprintf("local merge %s carries no Wb-Lane trailers naming its second parent; nothing was checked or pushed", shortMergeRevision(unrecorded)), ""), nil
	case len(issues) > 0:
		result.Refusals = issues
		return result.refuse(issues[0].Code, fmt.Sprintf("%d local lane merge(s) fail the lane gates; nothing was checked or pushed", len(issues)), options.withMissingPins(missing)), nil
	}
	report := options.resolveVerify()(ctx, options.Repository, options.Worktree, options.Checks, options.CheckTimeout)
	result.Checks = &report
	// A report of skipped entries only is "passed" to quality; here it means
	// nothing ran, so nothing was verified.
	switch {
	case report.Status == quality.StatusPassed && anyCheckPassed(report):
	case report.Status != quality.StatusFailed:
		return result.refuse(IntegrationRefusalCheckSkipped,
			fmt.Sprintf("the local-check recipe ran no check on %s, so nothing was verified; nothing was pushed", shortMergeRevision(head)), ""), nil
	default:
		return result.finding(IntegrationRefusalCheckFailed,
			fmt.Sprintf("the local checks failed on %s; nothing was pushed", shortMergeRevision(head)), options.command("integration merge")), nil
	}
	// The one ordering rule, on the exact candidate right before it is
	// published: every lane it brings in unpublished, this run's and any an
	// earlier invocation staged, against every cut the candidate reaches
	// through any parent. The candidate contains the promotion target just
	// fetched (refreshFromTarget), so that branch's cuts count too.
	// With --to naming a branch other than origin's default, the default's
	// cuts still supersede (a merged lane whose ref was deleted).
	var trunk []string
	if options.To != "" {
		if ref, err := fetchDefaultBranch(ctx, git); err != nil {
			return result, err
		} else if ref != "" && ref != target {
			trunk = append(trunk, ref)
		}
	}
	unpublished, err := commitLog(ctx, git, "--first-parent", "--merges", "^"+options.remoteRef(), head)
	if err != nil {
		return result, err
	}
	for _, entry := range unpublished {
		if record, ok := laneMergeOf(entry); !ok {
			continue
		} else if code, reason, err := laneOrderRefusal(ctx, git, record.Branch, record.SHA, head, trunk...); err != nil {
			return result, err
		} else if code != "" {
			return result.refuse(code, reason+"; nothing was pushed", ""), nil
		}
	}
	// Push exactly the commit that was checked.
	if pushed, err := git.push(ctx, "--quiet", "origin", head+":refs/heads/"+options.Integration); err != nil {
		stderr := pushed.Stderr
		if strings.Contains(stderr, "[rejected]") || strings.Contains(stderr, "non-fast-forward") || strings.Contains(stderr, "fetch first") {
			return result.refuse(IntegrationRefusalMoved,
				fmt.Sprintf("origin/%s moved; nothing was force-pushed. Rerun in a fresh worktree of %s: merged pins are skipped", options.Integration, options.Integration), ""), nil
		}
		return result, fmt.Errorf("push %s: %w: %s", options.Integration, err, strings.TrimSpace(stderr))
	}
	result.Outcome, result.Pushed, result.Changed = LandSuccess, true, true
	result.Reason = fmt.Sprintf("checked %s locally and pushed it to %s", shortMergeRevision(head), options.Integration)
	return result, nil
}
