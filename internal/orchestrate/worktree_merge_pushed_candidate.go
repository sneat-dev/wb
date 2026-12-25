package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// pushedWorktreeMergeCandidate returns the head this receipt last pushed to its
// candidate branch, or "". Older reverts kept the landed candidate in that
// field; that is not a push of the revert.
func pushedWorktreeMergeCandidate(receipt WorktreeMergeReceipt) string {
	if isForwardRevertReceipt(receipt) && receipt.PublishedCandidateSHA == receipt.RevertOf.CandidateSHA {
		return ""
	}
	return receipt.PublishedCandidateSHA
}

// pushedWithoutPullRequest reports a candidate whose branch reached the remote
// but whose pull request was never recorded.
func pushedWithoutPullRequest(receipt WorktreeMergeReceipt) bool {
	return receipt.PullRequest == "" && receipt.LandingSHA == "" && pushedWorktreeMergeCandidate(receipt) != ""
}

type pushedPullRequest struct {
	URL     string
	Refused bool // closed without merging
}

// findPushedWorktreeMergePullRequest finds the pull request, in any state, that
// owns the pushed candidate. GitHub's commit association omits closed pull
// requests, so this asks by branch. A merged one wins, then an open one: a
// closed one decides only when nobody opened or merged another.
func findPushedWorktreeMergePullRequest(ctx context.Context, receipt WorktreeMergeReceipt) (pushedPullRequest, error) {
	pushed := pushedWorktreeMergeCandidate(receipt)
	owner, _, _ := strings.Cut(receipt.Repository, "/")
	output, err := githubRead(ctx, "", "api", "repos/"+receipt.Repository+"/pulls?state=all&per_page=100&base="+
		url.QueryEscape(receipt.Target)+"&head="+url.QueryEscape(owner+":"+receipt.Candidate.Branch))
	if err != nil {
		return pushedPullRequest{}, fmt.Errorf("query pull requests for pushed branch %s: %w", receipt.Candidate.Branch, err)
	}
	var views []struct {
		HTMLURL  string `json:"html_url"`
		State    string `json:"state"`
		MergedAt string `json:"merged_at"`
		Head     struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal([]byte(output), &views); err != nil {
		return pushedPullRequest{}, fmt.Errorf("decode pull requests for pushed branch %s: %w", receipt.Candidate.Branch, err)
	}
	var open, refused string
	for _, view := range views {
		if view.Head.Ref != receipt.Candidate.Branch || view.Base.Ref != receipt.Target {
			continue
		}
		if view.HTMLURL == "" {
			return pushedPullRequest{}, fmt.Errorf("a pull request for pushed branch %s omitted its URL", receipt.Candidate.Branch)
		}
		exact := view.Head.SHA == pushed
		switch {
		case view.MergedAt != "":
			// Commits added on the branch before the merge still carry this work.
			if !exact {
				exact, _ = githubchecks.ContainsTarget(ctx, receipt.Repository, pushed, view.Head.SHA)
			}
			if exact {
				return pushedPullRequest{URL: view.HTMLURL}, nil
			}
		case exact && strings.EqualFold(view.State, "open"):
			open = view.HTMLURL
		case exact:
			refused = view.HTMLURL
		}
	}
	if open != "" {
		return pushedPullRequest{URL: open}, nil
	}
	return pushedPullRequest{URL: refused, Refused: refused != ""}, nil
}

// requireNoPushedWorktreeMergePullRequest guards the verbs that replace a
// pushed candidate by a fresh one: a pull request that already owns the old
// one must be recorded first, never forgotten.
func requireNoPushedWorktreeMergePullRequest(ctx context.Context, receipt WorktreeMergeReceipt) error {
	if !pushedWithoutPullRequest(receipt) {
		return nil
	}
	found, err := findPushedWorktreeMergePullRequest(ctx, receipt)
	if err != nil {
		return err
	}
	if found.URL != "" {
		return fmt.Errorf("pull request %s already covers the pushed candidate; run `wb worktree merge resume %s` to record it", found.URL, receipt.ReceiptPath)
	}
	return nil
}

// setAsideLostCandidateBranch clears the way for a fresh candidate when the old
// worktree was removed outside WB and its branch stayed behind. It renames the
// branch, so no commit is lost, and forgets only that one missing checkout. It
// returns the new name, or "" when there was nothing to move.
func setAsideLostCandidateBranch(ctx context.Context, run runner.Runner, projectsRoot, repository, branch string, timeout time.Duration, retry int) (string, error) {
	canonical, err := worktrees.CanonicalRepositoryPath(projectsRoot, repository)
	if err != nil {
		return "", err
	}
	git := func(args ...string) (string, error) {
		output, _, err := runCommand(ctx, run, timeout, retry, canonical, "git", args...)
		return strings.TrimSpace(output), err
	}
	local, err := git("for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
	if err != nil {
		return "", fmt.Errorf("inspect candidate branch %s: %w", branch, err)
	}
	if local == "" {
		return "", nil
	}
	registered, err := git("worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("inspect the worktree of candidate branch %s: %w", branch, err)
	}
	checkout := ""
	for _, entry := range strings.Split(registered, "\n\n") {
		if strings.Contains(entry+"\n", "\nbranch refs/heads/"+branch+"\n") {
			first, _, _ := strings.Cut(entry, "\n")
			checkout = strings.TrimPrefix(first, "worktree ")
		}
	}
	if checkout != "" {
		if _, statErr := os.Lstat(checkout); !errors.Is(statErr, os.ErrNotExist) {
			return "", statErr
		}
	}
	remote, err := git("ls-remote", "--heads", "origin", "refs/heads/"+branch)
	if err != nil {
		return "", fmt.Errorf("inspect remote candidate branch %s: %w", branch, err)
	}
	if remote != "" {
		return "", fmt.Errorf("the worktree of candidate branch %s is gone, but the branch is still on the remote; once nobody needs it, run `git -C %s push origin --delete %s` and try again", branch, canonical, branch)
	}
	if checkout != "" {
		if _, err := git("worktree", "remove", "--force", checkout); err != nil {
			return "", fmt.Errorf("forget missing candidate worktree %s: %w", checkout, err)
		}
	}
	aside := branch + "-lost-" + time.Now().UTC().Format("20060102T150405Z")
	if _, err := git("branch", "-m", branch, aside); err != nil {
		return "", fmt.Errorf("keep the commits of candidate branch %s as %s: %w", branch, aside, err)
	}
	return aside, nil
}
