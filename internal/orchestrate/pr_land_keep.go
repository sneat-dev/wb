package orchestrate

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Landing an agent pull request squashes by default, and the squash message
// aggregates every source commit. Keeping specific commits separate is an
// explicit, reasoned exception rather than a shape the tool falls into.
//
// The reason is that history on the default branch is read by people who were
// not in the room. One opaque squash hides what changed; a thicket of "fix
// typo" commits hides it just as well. The aggregate keeps the branch's own
// messages inside one commit, and `--keep-commits` promotes the few that are
// worth their own place in the log — each of which must build on its own,
// because a commit that does not build is not a place anyone can bisect to.

// LandRefusalKeepReasonMissing and friends are the refusals specific to a
// partially kept landing.
const (
	LandRefusalKeepReasonMissing = "keep-commits-without-reason"
	LandRefusalKeepUnknownCommit = "keep-commit-not-on-branch"
	LandRefusalKeepDoesNotBuild  = "kept-commit-does-not-build"
	LandRefusalKeepNeedsCheckout = "keep-commits-needs-local-checkout"
	// LandRefusalKeepCommitsMechanical: a mechanical bump lands without a
	// review, so its commits are never rewritten (#1106).
	LandRefusalKeepCommitsMechanical = "keep-commits-on-mechanical-bump"
)

// LandedCommit pairs a source commit with the commit that carried it onto the
// base. GitHub's rebase merge always rewrites the commits, so after landing
// these pairs are the only way back to the originals.
type LandedCommit struct {
	SourceSHA string `json:"source_sha"`
	LandedSHA string `json:"landed_sha,omitempty"`
	Subject   string `json:"subject"`
	Kept      bool   `json:"kept"`
}

// keepPlan is the rewritten branch: kept commits in their original relative
// order, and one aggregated commit holding everything else, placed where the
// first aggregated commit was.
type keepPlan struct {
	// steps are the commits to build, in order. An aggregate step carries the
	// several source commits it absorbs.
	steps []keepStep
	kept  []string
}

type keepStep struct {
	aggregate bool
	sources   []SourceCommit
}

// planKeptCommits arranges the source commits into the sequence that will land.
func planKeptCommits(commits []SourceCommit, keep []string) (keepPlan, *landRefusal) {
	wanted := map[string]bool{}
	for _, raw := range keep {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		matched := ""
		for _, commit := range commits {
			if strings.HasPrefix(commit.SHA, value) {
				if matched != "" && matched != commit.SHA {
					return keepPlan{}, &landRefusal{
						code:   LandRefusalKeepUnknownCommit,
						reason: "commit prefix " + value + " matches more than one commit on this branch; give more characters",
					}
				}
				matched = commit.SHA
			}
		}
		if matched == "" {
			return keepPlan{}, &landRefusal{
				code: LandRefusalKeepUnknownCommit,
				reason: "commit " + value + " is not on this pull request's branch; " +
					"--keep-commits names commits of the branch being landed",
			}
		}
		wanted[matched] = true
	}
	// Walk the branch in order. Kept commits become their own steps as they
	// appear; everything else accumulates into one aggregate, whose position is
	// decided at the end.
	plan := keepPlan{}
	aggregated := make([]SourceCommit, 0, len(commits))
	keptBeforeLastAggregated := 0
	for _, commit := range commits {
		if wanted[commit.SHA] {
			plan.steps = append(plan.steps, keepStep{sources: []SourceCommit{commit}})
			plan.kept = append(plan.kept, commit.SHA)
			continue
		}
		aggregated = append(aggregated, commit)
		// Everything the aggregate absorbs has to be in place before a kept
		// commit that came after it can replay, so the aggregate belongs after
		// every kept commit that precedes its LAST member — never hoisted to
		// the front, which would reorder the branch under the reader's feet.
		keptBeforeLastAggregated = len(plan.steps)
	}
	if len(aggregated) > 0 {
		aggregate := keepStep{aggregate: true, sources: aggregated}
		steps := make([]keepStep, 0, len(plan.steps)+1)
		steps = append(steps, plan.steps[:keptBeforeLastAggregated]...)
		steps = append(steps, aggregate)
		steps = append(steps, plan.steps[keptBeforeLastAggregated:]...)
		plan.steps = steps
	}
	sort.Strings(plan.kept)
	return plan, nil
}

// rewriteBranchForKeptCommits rebuilds the pull request's branch as the planned
// sequence and pushes it under a lease. It works in a throwaway linked worktree
// so nothing it does can touch the canonical clone or the lane's own checkout.
func rewriteBranchForKeptCommits(
	ctx context.Context,
	git Git,
	run runner.Runner,
	canonical, repository, headRef, baseSHA string,
	plan keepPlan,
	view githubchecks.PullRequestView,
	commits []SourceCommit,
	approvedBy, reason string,
	buildCommand []string,
) ([]LandedCommit, string, *landRefusal, error) {
	return rewriteBranchForKeptCommitsInTempDir(ctx, "", git, run, canonical, repository, headRef, baseSHA, plan, view, commits, approvedBy, reason, buildCommand)
}

func rewriteBranchForKeptCommitsInTempDir(
	ctx context.Context,
	tempDir string,
	git Git,
	run runner.Runner,
	canonical, repository, headRef, baseSHA string,
	plan keepPlan,
	view githubchecks.PullRequestView,
	commits []SourceCommit,
	approvedBy, reason string,
	buildCommand []string,
) ([]LandedCommit, string, *landRefusal, error) {
	scratch, err := os.MkdirTemp(tempDir, "wb-pr-land-")
	if err != nil {
		return nil, "", nil, fmt.Errorf("create landing scratch directory: %w", err)
	}
	worktree := filepath.Join(scratch, "rewrite")
	defer func() {
		// A cancelled context would make this cleanup a no-op and leave a
		// registered worktree behind — the exact debris this whole feature
		// exists to stop producing — so the removal gets its own bounded
		// context that the cancellation cannot reach.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = git.WorktreeRemoveForce(cleanupCtx, canonical, worktree)
		_ = os.RemoveAll(scratch)
	}()
	if err := git.WorktreeAddDetached(ctx, canonical, worktree, baseSHA); err != nil {
		return nil, "", nil, fmt.Errorf("prepare landing scratch worktree: %w", err)
	}

	landed := make([]LandedCommit, 0, len(commits))
	for _, step := range plan.steps {
		if step.aggregate {
			shas := make([]string, 0, len(step.sources))
			for _, source := range step.sources {
				shas = append(shas, source.SHA)
			}
			if err := git.CherryPickNoCommit(ctx, worktree, shas...); err != nil {
				return nil, "", &landRefusal{
					code:   LandRefusalMergeRejected,
					reason: "the aggregated commits do not replay cleanly onto the base: " + err.Error(),
				}, nil
			}
			message := view.Title + "\n\n" + aggregatedCommitMessage(view, step.sources, approvedBy, reason)
			if err := git.CommitNoVerify(ctx, worktree, message); err != nil {
				return nil, "", nil, fmt.Errorf("write the aggregated commit: %w", err)
			}
			for _, source := range step.sources {
				landed = append(landed, LandedCommit{SourceSHA: source.SHA, Subject: source.Subject})
			}
			continue
		}
		source := step.sources[0]
		if err := git.CherryPick(ctx, worktree, source.SHA); err != nil {
			return nil, "", &landRefusal{
				code:   LandRefusalMergeRejected,
				reason: "kept commit " + shortMergeRevision(source.SHA) + " does not replay cleanly onto the base: " + err.Error(),
			}, nil
		}
		// A commit that does not build is not a place anyone can bisect to, so
		// promoting it to its own place in the log is worse than aggregating it.
		if refusal := buildAt(ctx, run, worktree, source, buildCommand); refusal != nil {
			return nil, "", refusal, nil
		}
		// The SHA this scratch worktree produced is not the SHA that will land:
		// GitHub's rebase merge replays every commit with new committer
		// metadata. Recording it here would put a commit id in the ledger that
		// exists nowhere afterwards, so the pairing is read back from the base
		// after the merge — see MapLandedCommits.
		landed = append(landed, LandedCommit{SourceSHA: source.SHA, Subject: source.Subject, Kept: true})
	}

	head, err := git.RevParse(ctx, worktree, "HEAD")
	if err != nil {
		return nil, "", nil, err
	}
	// #1106: the rewritten head is merged on the strength of the review (or
	// mechanical classification) of view.Head.SHA, so it must carry exactly
	// that content. This runs before the branch is published: a head WB
	// cannot prove equivalent is refused without rewriting the pull request,
	// and the merge's head-SHA lease then pins the exact head proven here.
	if refusal := rewrittenHeadTreeRefusal(ctx, git, run, worktree, repository, baseSHA, view.Head.SHA, head, view.Number, approvedBy); refusal != nil {
		return nil, "", refusal, nil
	}
	if err := git.PushForceWithLeaseHead(ctx, worktree, headRef, view.Head.SHA); err != nil {
		return nil, "", &landRefusal{
			code: LandRefusalHeadMoved,
			reason: "the rewritten branch could not be published under a lease on " +
				shortMergeRevision(view.Head.SHA) + ": " + err.Error(),
			command: "wb pr land " + repository + "#" + fmt.Sprint(view.Number),
		}, nil
	}
	return landed, head, nil, nil
}

// buildAt runs the repository's own build at the current checkout.
// rewrittenHeadTreeRefusal proves a --keep-commits rewrite changed history
// only, never content (#1106): the rewritten head's tree must be the landed
// head's tree, or the tree a clean merge of the base into that head writes
// (the rewrite replays onto the base tip, which a behind head lacks). A
// different tree refuses review-stale; a tree WB could not read refuses
// review-unverified. Nothing is published in either case.
func rewrittenHeadTreeRefusal(ctx context.Context, git Git, run runner.Runner, worktree, repository, baseSHA, landedHead, rewrittenHead string, number int, approvedBy string) *landRefusal {
	command := "wb pr land " + repository + "#" + strconv.Itoa(number)
	if strings.TrimSpace(approvedBy) != "" {
		command += " --approved-by " + shellSingleQuote(approvedBy)
	}
	unverified := func(cause error) *landRefusal {
		return &landRefusal{
			code: LandRefusalReviewUnverified,
			reason: "WB could not prove the --keep-commits rewrite " + shortMergeRevision(rewrittenHead) + " carries the content of " +
				shortMergeRevision(landedHead) + " (" + cause.Error() + "); nothing was published",
			command: command,
		}
	}
	rewrittenTree, err := git.RevParse(ctx, worktree, rewrittenHead+"^{tree}")
	if err != nil {
		return unverified(err)
	}
	landedTree, err := git.RevParse(ctx, worktree, landedHead+"^{tree}")
	if err != nil {
		return unverified(err)
	}
	if strings.TrimSpace(rewrittenTree) == strings.TrimSpace(landedTree) {
		return nil
	}
	merged, mergeErr := run.RunOpts(ctx, worktree, runner.RunOptions{Env: console.Env()}, "git", "merge-tree", "--write-tree", baseSHA, landedHead)
	// Exit 1 is merge-tree's conflicted answer only when git answered.
	if mergeErr != nil && (merged.ExitCode != 1 || runner.Indeterminate(mergeErr)) {
		return unverified(fmt.Errorf("git merge-tree: %w", mergeErr))
	}
	if mergedTree, _, _ := strings.Cut(strings.TrimSpace(merged.Stdout), "\n"); mergeErr == nil && mergedTree == strings.TrimSpace(rewrittenTree) {
		return nil
	}
	return &landRefusal{
		code: LandRefusalReviewStale,
		reason: "the --keep-commits rewrite " + shortMergeRevision(rewrittenHead) + " does not carry the same content as " +
			shortMergeRevision(landedHead) + ", the head this landing was approved for; nothing was published. " +
			"Land it as one commit without --keep-commits, or fix the kept-commit plan and rerun",
		command: command,
	}
}

func buildAt(ctx context.Context, run runner.Runner, worktree string, source SourceCommit, buildCommand []string) *landRefusal {
	command := buildCommand
	if len(command) == 0 {
		command = defaultBuildCommand(worktree)
	}
	if len(command) == 0 {
		// The guard exists because a commit that does not build is not a state
		// anyone can bisect to. Skipping it where WB cannot infer the build
		// would keep the promise only for Go repositories while appearing to
		// keep it everywhere, which is worse than not making it.
		return &landRefusal{
			code: LandRefusalKeepDoesNotBuild,
			reason: "WB cannot infer this repository's build, so it cannot prove kept commit " +
				shortMergeRevision(source.SHA) + " builds on its own",
			command: "wb pr land … --keep-commits … --reason \"…\" --build-command \"<the repository's build>\"",
		}
	}
	result, err := run.RunOpts(ctx, worktree, runner.RunOptions{Env: console.Env(), CaptureCombined: true}, command[0], command[1:]...)
	// The build's verdict is its exit status; its output is only a failure's
	// diagnostic. A build server it starts (a Gradle or Bazel daemon) may keep
	// the output pipe open, which must not turn a successful build into a
	// refusal. Only that exact outcome is tolerated: the standalone sentinel
	// the runner returns for a zero exit under a live context. Joined with a
	// cancellation or an exit status it is a failure.
	if err != nil && (err != runner.ErrOutputIncomplete || result.ExitCode != 0) { //nolint:errorlint // only the standalone sentinel is a successful build
		output := result.CombinedOutput
		if output == "" {
			output = result.Stdout + result.Stderr
		}
		return &landRefusal{
			code: LandRefusalKeepDoesNotBuild,
			reason: "kept commit " + shortMergeRevision(source.SHA) + " (" + source.Subject + ") does not build: " +
				strings.TrimSpace(lastLines(output, 5)),
			command: "wb pr land --keep-commits <a smaller set that excludes " + shortMergeRevision(source.SHA) + "> --reason \"…\"",
		}
	}
	return nil
}

// defaultBuildCommand picks the repository's own build target. Only Go is
// recognised automatically; anything else must be named explicitly rather than
// guessed, because a guessed build that silently does nothing would turn the
// guard into decoration.
func defaultBuildCommand(worktree string) []string {
	if _, err := os.Stat(filepath.Join(worktree, "go.mod")); err == nil {
		return []string{"go", "build", "./..."}
	}
	return nil
}

func lastLines(output string, count int) string {
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	if len(lines) <= count {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-count:], "\n")
}

// runGitPushDeleteWithLease keeps a possibly credential-bearing push URL out
// of the process arguments and every returned error. The temporary remote is
// configured only in the child process environment, while the command and
// diagnostics expose a stable non-secret name.
func runGitPushDeleteWithLease(ctx context.Context, run runner.Runner, dir, remoteURL, remoteRef, expected string) (string, error) {
	remoteName, err := unusedTemporaryGitRemoteName(ctx, run, dir)
	if err != nil {
		return "", err
	}
	args := []string{"push", "--force-with-lease=" + remoteRef + ":" + expected, remoteName, ":" + remoteRef}
	env := console.Env()
	configCount := 0
	for index := len(env) - 1; index >= 0; index-- {
		if value, found := strings.CutPrefix(env[index], "GIT_CONFIG_COUNT="); found {
			if parsed, parseErr := strconv.Atoi(value); parseErr == nil && parsed >= 0 {
				configCount = parsed
			}
			break
		}
	}
	env = append(env,
		"GIT_CONFIG_COUNT="+strconv.Itoa(configCount+1),
		"GIT_CONFIG_KEY_"+strconv.Itoa(configCount)+"=remote."+remoteName+".url",
		"GIT_CONFIG_VALUE_"+strconv.Itoa(configCount)+"="+remoteURL,
	)
	// Stdout is discarded: a pre-push hook inherits it and its background job
	// may hold it (sneat-dev/wb#1127); the diagnostics are on stderr.
	result, err := run.RunOpts(ctx, dir, runner.RunOptions{Env: env, DiscardStdout: true}, "git", args...)
	output := result.Stderr
	redact := func(value string) string {
		if remoteURL == "" {
			return value
		}
		return strings.ReplaceAll(value, remoteURL, "<redacted-origin-push-url>")
	}
	detail := strings.TrimSpace(redact(output))
	if err != nil {
		return "", fmt.Errorf("git %s: %s: %s", strings.Join(args, " "), redact(err.Error()), detail)
	}
	return detail, nil
}

// unusedTemporaryGitRemoteName checks the candidate name through the same
// injected runner as the push, without exposing the remote URL to argv.
func unusedTemporaryGitRemoteName(ctx context.Context, run runner.Runner, dir string) (string, error) {
	for attempt := 0; attempt < 3; attempt++ {
		name := "wb-landing-" + rand.Text()
		// Exit status alone answers: 0 is taken, 1 with no diagnostic is
		// free. Stdout, which would print the remote's URL, is discarded.
		result, err := run.RunOpts(ctx, dir, runner.RunOptions{Env: console.Env(), DiscardStdout: true},
			"git", "config", "--get-regexp", "^remote\\."+name+"\\.")
		output := result.Stderr
		if err == nil {
			continue
		}
		if result.ExitCode == 1 && strings.TrimSpace(output) == "" && !runner.Indeterminate(err) {
			return name, nil
		}
		return "", fmt.Errorf("check temporary Git remote name: %v: %s", err, strings.TrimSpace(output))
	}
	return "", fmt.Errorf("could not allocate an unused temporary Git remote name")
}

// locateBranchCheckout finds the canonical clone and the WB task for a branch.
func locateBranchCheckout(ctx context.Context, projectsRoot, repository, headRef, base string) (canonical, task string, found bool, err error) {
	listed, listErr := worktrees.ListWithDiagnostics(ctx, worktrees.ListOptions{
		ProjectsRoot: projectsRoot, Base: base,
	})
	if listErr != nil {
		return "", "", false, listErr
	}
	for _, entry := range listed.Results {
		if entry.Repository == repository && entry.Branch == headRef {
			return entry.CanonicalDir, entry.Task, true, nil
		}
	}
	return "", "", false, nil
}

// landKeepingCommits rewrites the branch so the named commits land as their
// own and everything else lands as one aggregated commit.
func landKeepingCommits(
	ctx context.Context,
	options PullRequestLandOptions,
	view githubchecks.PullRequestView,
	commits []SourceCommit,
	number, approvedBy string,
) ([]LandedCommit, string, *landRefusal, error) {
	plan, refusal := planKeptCommits(commits, options.KeepCommits)
	if refusal != nil {
		if refusal.command == "" {
			refusal.command = "wb pr land " + options.Repository + "#" + number +
				" --keep-commits <a commit on this branch> --reason \"…\""
		}
		return nil, "", refusal, nil
	}
	canonical, _, found, err := locateBranchCheckout(ctx, options.ProjectsRoot, options.Repository, view.Head.Ref, view.Base.Ref)
	if err != nil {
		return nil, "", nil, err
	}
	if !found {
		// Rewriting a branch is local Git work, and WB will not do it against a
		// clone it cannot identify.
		return nil, "", &landRefusal{
			code: LandRefusalKeepNeedsCheckout,
			reason: "keeping commits separate rewrites the branch, which needs the repository's canonical clone; " +
				"WB found no worktree for " + options.Repository + " on " + view.Head.Ref,
			command: "wb pr land " + options.Repository + "#" + number,
		}, nil
	}
	if err := options.resolveGit().FetchRefs(ctx, canonical, "origin", view.Base.Ref, view.Head.Ref); err != nil {
		return nil, "", nil, fmt.Errorf("fetch the branch before rewriting it: %w", err)
	}
	baseSHA, err := options.resolveGit().RevParse(ctx, canonical, "refs/remotes/origin/"+view.Base.Ref)
	if err != nil {
		return nil, "", nil, err
	}
	return rewriteBranchForKeptCommits(ctx, options.resolveGit(), options.resolveRunner(), canonical, options.Repository, view.Head.Ref, baseSHA,
		plan, view, commits, approvedBy, options.Reason, options.BuildCommand)
}

// MapLandedCommits pairs each source commit with the commit that carried it
// onto the base, by patch identity.
//
// GitHub's rebase merge replays every commit with new committer metadata and
// new SHAs, so the only durable link back to a source commit is the content it
// carried. `git patch-id --stable` is that link: it hashes the diff, ignoring
// whitespace-insensitive noise and every piece of metadata a replay rewrites.
//
// The aggregated sources all map to the one commit that absorbed them, which is
// found by elimination: it is the landed commit no kept source claims.
func MapLandedCommits(ctx context.Context, git Git, run runner.Runner, canonical, base, mergeBase string, landed []LandedCommit) ([]LandedCommit, error) {
	newCommits, err := commitsBetween(ctx, git, canonical, mergeBase, base)
	if err != nil {
		return landed, err
	}
	byPatch := map[string]string{}
	for _, commit := range newCommits {
		identity, identityErr := patchIdentity(ctx, run, canonical, commit)
		if identityErr != nil || identity == "" {
			continue
		}
		byPatch[identity] = commit
	}
	claimed := map[string]bool{}
	for index := range landed {
		if !landed[index].Kept {
			continue
		}
		identity, identityErr := patchIdentity(ctx, run, canonical, landed[index].SourceSHA)
		if identityErr != nil || identity == "" {
			continue
		}
		if match, found := byPatch[identity]; found {
			landed[index].LandedSHA = match
			claimed[match] = true
		}
	}
	// Whatever is left carried the aggregate.
	aggregate := ""
	for _, commit := range newCommits {
		if !claimed[commit] {
			aggregate = commit
			break
		}
	}
	if aggregate == "" {
		return landed, nil
	}
	for index := range landed {
		if !landed[index].Kept {
			landed[index].LandedSHA = aggregate
		}
	}
	return landed, nil
}

func commitsBetween(ctx context.Context, git Git, canonical, from, to string) ([]string, error) {
	output, err := git.RevListReverseRange(ctx, canonical, from, to)
	if err != nil {
		return nil, err
	}
	commits := make([]string, 0, 8)
	for _, line := range strings.Split(output, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			commits = append(commits, trimmed)
		}
	}
	return commits, nil
}

// patchIdentity is the content fingerprint of one commit.
// patchIdentity runs its diff-tree/patch-id pipeline through the injected runner.Runner
// (spec/plans/coverage-to-100 task-17) rather than exec.CommandContext
// directly. The pipe stays inside the "sh -c" script argument -- exactly as
// it did before -- so this is still one child process (sh), not two piped
// through the runner; only how that one child is started has changed. It
// calls RunOpts with an explicit console.Env(), matching the exec.CommandContext
// call this replaced (which set command.Env = console.Env() itself): Run's
// own default is an unmodified inherited environment, not byte-identical to
// what this call site did before (coverage-to-100 rule 1).
func patchIdentity(ctx context.Context, run runner.Runner, canonical, commit string) (string, error) {
	result, err := run.RunOpts(ctx, "", runner.RunOptions{Env: console.Env()}, "sh", "-c",
		"git -C "+shellQuote(canonical)+" diff-tree -p --no-color "+shellQuote(commit)+" | git patch-id --stable")
	if err != nil {
		return "", fmt.Errorf("patch identity of %s: %w", shortMergeRevision(commit), err)
	}
	fields := strings.Fields(result.Stdout)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
