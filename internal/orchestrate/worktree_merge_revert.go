package orchestrate

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// PrepareWorktreeMergeRevert creates a fresh forward candidate which applies
// the inverse landing tree delta onto today's remote target. It never resets or
// force-pushes shared history. A revert that cannot be prepared leaves the
// recorded receipt as it was, so its landing keeps every recovery it already
// had. Running it again on an unpublished revert attempt that later stopped
// prepares a fresh candidate from the landing that attempt recorded.
func PrepareWorktreeMergeRevert(ctx context.Context, projectsRoot, input string, timeout time.Duration, retry int) (WorktreeMergeReceipt, error) {
	return prepareWorktreeMergeRevertInjected(ctx, projectsRoot, input, timeout, retry, nil)
}

// prepareWorktreeMergeRevertInjected is PrepareWorktreeMergeRevert's test
// seam (task-9 PR-9): every production call site reaches it only through
// PrepareWorktreeMergeRevert, which always passes a nil *filewrite.Injector,
// so production behaviour is unchanged. A test passes its own Injector to
// reach the scratch git-diff patch file's create/write/close failure
// branches deterministically.
func prepareWorktreeMergeRevertInjected(ctx context.Context, projectsRoot, input string, timeout time.Duration, retry int, inj *filewrite.Injector) (WorktreeMergeReceipt, error) {
	return prepareWorktreeMergeRevertWithRunner(ctx, projectsRoot, input, timeout, retry, inj, defaultRunner)
}

// prepareWorktreeMergeRevertWithRunner scopes only existing Git observations and mutations to this invocation.
func prepareWorktreeMergeRevertWithRunner(ctx context.Context, projectsRoot, input string, timeout time.Duration, retry int, inj *filewrite.Injector, run runner.Runner) (WorktreeMergeReceipt, error) {
	path, err := resolveWorktreeMergeReceiptPath(projectsRoot, input)
	if err != nil {
		return WorktreeMergeReceipt{}, err
	}
	receipt, err := readWorktreeMergeReceipt(path)
	if err != nil {
		return receipt, err
	}
	if receipt.Phase == WorktreeMergePhaseRevert && receipt.Status == WorktreeMergePrepared {
		return receipt, nil
	}
	revertOf, err := forwardRevertIdentity(receipt)
	if err != nil {
		return receipt, err
	}
	if err := requireNoPushedWorktreeMergePullRequest(ctx, receipt); err != nil {
		return receipt, err
	}
	task := "revert-" + receipt.ID
	branch := "wb/revert/" + receipt.ID
	if _, err := setAsideLostCandidateBranch(ctx, defaultRunner, projectsRoot, receipt.Repository, branch, timeout, retry); err != nil {
		return receipt, err
	}
	prompt, err := writeWorktreeMergePromptInjected(receipt.Repository, receipt.Target, receipt.Sources, inj)
	if err != nil {
		return receipt, err
	}
	defer func() { _ = os.Remove(prompt) }()
	created, err := worktrees.Create(ctx, []string{receipt.Repository}, worktrees.CreateOptions{
		ProjectsRoot: projectsRoot, Operation: task, Branch: branch, BranchChosen: true, Base: receipt.Target,
		// Each attempt is its own Work Log run: a run keeps its first claim, and
		// a later attempt starts from a different target.
		WorkLog: worktrees.WorkLogOptions{EffortID: task, Model: "unknown", AgentRuntime: "wb", OriginalPrompt: prompt, RequireOriginalPrompt: true},
	})
	if err != nil {
		return receipt, err
	}
	patchOutput, _, err := runCommand(ctx, run, timeout, retry, created[0].WorktreeDir, "git", "diff", "--binary", revertOf.PreviousTargetSHA, revertOf.LandingSHA)
	if err != nil {
		return receipt, unpreparedForwardRevert(created[0], task, err)
	}
	patchPath, err := filewrite.CreateScratch("", "wb-worktree-revert-*.patch", 0, []byte(patchOutput), inj)
	if patchPath != "" {
		defer func() { _ = os.Remove(patchPath) }()
	}
	if err != nil {
		return receipt, unpreparedForwardRevert(created[0], task, err)
	}
	if _, err := runCommandStatus(ctx, run, timeout, retry, created[0].WorktreeDir, "git", "apply", "--check", "--3way", "--reverse", patchPath); err != nil {
		return receipt, unpreparedForwardRevert(created[0], task, fmt.Errorf("forward revert conflicts with current target: %w", err))
	}
	if _, err := runCommandStatus(ctx, run, timeout, retry, created[0].WorktreeDir, "git", "apply", "--3way", "--reverse", "--index", patchPath); err != nil {
		return receipt, unpreparedForwardRevert(created[0], task, err)
	}
	revertMsg := "revert: reverse worktree merge " + receipt.ID
	if len(receipt.Sources) > 0 {
		revertMsg = commitMessageWithTaskUmbrella(projectsRoot, receipt.Sources[0].Task, revertMsg)
	}
	if _, err := runCommandStatus(ctx, run, timeout, retry, created[0].WorktreeDir, "git", "commit", "-m", revertMsg); err != nil {
		return receipt, unpreparedForwardRevert(created[0], task, err)
	}
	landed := receipt
	receipt.Phase = WorktreeMergePhaseRevert
	receipt.Status = WorktreeMergePrepared
	receipt.TargetSHA = created[0].BaseSHA
	receipt.Sources = nil
	receipt.Candidate = WorktreeMergeCandidate{Task: task, Worktree: created[0].WorktreeDir, Branch: created[0].Branch}
	receipt.Candidate.SHA, err = mergeRevision(ctx, run, created[0].WorktreeDir, "HEAD")
	receipt.RevertOf = revertOf
	receipt.Rebase = nil
	receipt.Route = WorktreeMergeRouteDecision{}
	receipt.PullRequest = ""
	receipt.PublishedCandidateSHA = ""
	receipt.PreviousTargetSHA = ""
	receipt.LandingSHA = ""
	receipt.CanonicalSync = ""
	receipt.Checks = githubchecks.PullRequestWaitResult{}
	receipt.Cleanup = false
	receipt.CleanupReports = nil
	receipt.CleanedTasks = nil
	receipt.Failure = ""
	receipt.UpdatedAt = time.Now().UTC()
	if err != nil {
		return receipt, unpreparedForwardRevert(created[0], task, err)
	}
	if validationErr := validateWorktreeMergeCandidate(ctx, &receipt, timeout, retry, 0, 0, nil); validationErr != nil {
		return landed, unpreparedForwardRevert(created[0], task, fmt.Errorf("forward revert candidate validation failed: %w", validationErr))
	}
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		return receipt, unpreparedForwardRevert(created[0], task, err)
	}
	return receipt, nil
}

// isForwardRevertReceipt reports a receipt that a forward revert took over. It
// has no source branches: its one candidate commit is all it has to land.
func isForwardRevertReceipt(receipt WorktreeMergeReceipt) bool {
	return receipt.RevertOf != nil && len(receipt.Sources) == 0
}

// worktreeMergeContentRoots returns the commits whose arrival in the target
// means that nothing is left to land: every source head or, for a forward
// revert, its candidate.
func worktreeMergeContentRoots(receipt WorktreeMergeReceipt) []WorktreeMergeSource {
	if isForwardRevertReceipt(receipt) {
		return []WorktreeMergeSource{{SHA: receipt.Candidate.SHA}}
	}
	return receipt.Sources
}

// forwardRevertIdentity returns the exact landing a forward revert reverses. A
// landed receipt names it directly. A stopped revert attempt names it in
// RevertOf, and may be prepared again only while it has no pull request and no
// landing: from then on, its pull request owns the outcome.
func forwardRevertIdentity(receipt WorktreeMergeReceipt) (*WorktreeMergeRevertReceipt, error) {
	if isForwardRevertReceipt(receipt) && receipt.LandingSHA == "" {
		if receipt.PullRequest != "" {
			return nil, fmt.Errorf("receipt already published a forward revert with status %s; resume it, or acknowledge its closed pull request", receipt.Status)
		}
		revertOf := *receipt.RevertOf
		return &revertOf, nil
	}
	if receipt.Phase == WorktreeMergePhaseRevert {
		return nil, fmt.Errorf("receipt already represents a forward revert with status %s", receipt.Status)
	}
	if receipt.PreviousTargetSHA == "" || receipt.LandingSHA == "" {
		return nil, fmt.Errorf("receipt has no landed before/after target identity to revert")
	}
	return &WorktreeMergeRevertReceipt{
		PreviousTargetSHA: receipt.PreviousTargetSHA,
		LandingSHA:        receipt.LandingSHA,
		CandidateSHA:      receipt.Candidate.SHA,
	}, nil
}

// unpreparedForwardRevert names what a failed revert left behind. The receipt
// is unchanged, and the worktree must go before the revert can be tried again.
func unpreparedForwardRevert(created worktrees.CreateResult, task string, cause error) error {
	return fmt.Errorf("%w; the recorded receipt is unchanged; before another revert, remove %s with `wb worktree abort %s --disposition discarded --remote --apply`", cause, created.WorktreeDir, task)
}
