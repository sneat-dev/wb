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

type branchPullRequest struct {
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

func (view branchPullRequest) open() bool { return strings.EqualFold(view.State, "open") }

// branchPullRequests lists every pull request from branch, in any state.
// GitHub's commit association omits closed ones, so this asks by branch.
func branchPullRequests(ctx context.Context, repository, branch string) ([]branchPullRequest, error) {
	owner, _, _ := strings.Cut(repository, "/")
	output, err := githubRead(ctx, "", "api", "repos/"+repository+"/pulls?state=all&per_page=100&head="+url.QueryEscape(owner+":"+branch))
	if err != nil {
		return nil, fmt.Errorf("query pull requests for pushed branch %s: %w", branch, err)
	}
	var views []branchPullRequest
	if err := json.Unmarshal([]byte(output), &views); err != nil {
		return nil, fmt.Errorf("decode pull requests for pushed branch %s: %w", branch, err)
	}
	for _, view := range views {
		if view.HTMLURL == "" || view.Head.Ref != branch {
			return nil, fmt.Errorf("GitHub's list of pull requests for pushed branch %s names another branch or omits a URL", branch)
		}
	}
	return views, nil
}

// findPushedWorktreeMergePullRequest finds the pull request that owns the
// pushed candidate. A merged one wins, then an open one: a closed one decides
// only when nobody opened or merged another. A pull request for another head
// proves nothing about this candidate, so it is an error.
func findPushedWorktreeMergePullRequest(ctx context.Context, receipt WorktreeMergeReceipt) (pushedPullRequest, error) {
	pushed := pushedWorktreeMergeCandidate(receipt)
	views, err := branchPullRequests(ctx, receipt.Repository, receipt.Candidate.Branch)
	if err != nil {
		return pushedPullRequest{}, err
	}
	var open, refused string
	var unrelated, unrelatedClosed *branchPullRequest
	for index, view := range views {
		if view.Base.Ref != receipt.Target {
			continue
		}
		exact, merged := view.Head.SHA == pushed, view.MergedAt != ""
		if merged && !exact {
			// Commits added on the branch before the merge still carry this work.
			contains, reason := githubchecks.ContainsTarget(ctx, receipt.Repository, pushed, view.Head.SHA)
			if reason != "" {
				return pushedPullRequest{}, fmt.Errorf("cannot tell whether merged pull request %s holds the pushed candidate %s: %s", view.HTMLURL, pushed, reason)
			}
			exact = contains
		}
		switch {
		case exact && merged:
			return pushedPullRequest{URL: view.HTMLURL}, nil
		case exact && view.open():
			open = view.HTMLURL
		case exact:
			refused = view.HTMLURL
		case merged || view.open():
			unrelated = &views[index]
		default:
			unrelatedClosed = &views[index]
		}
	}
	if open != "" {
		return pushedPullRequest{URL: open}, nil
	}
	if unrelated == nil && refused != "" {
		return pushedPullRequest{URL: refused, Refused: true}, nil
	}
	if unrelated == nil {
		unrelated = unrelatedClosed
	}
	if unrelated != nil {
		return pushedPullRequest{}, fmt.Errorf("pull request %s uses branch %s at %s, not at the recorded %s, so WB cannot tell what became of this candidate; open a pull request for %s yourself, or settle that one, then run `wb worktree merge resume %s`",
			unrelated.HTMLURL, receipt.Candidate.Branch, unrelated.Head.SHA, pushed, pushed, receipt.ReceiptPath)
	}
	return pushedPullRequest{}, nil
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
	if found.Refused {
		return fmt.Errorf("pull request %s for the pushed candidate was closed without merging; run `wb worktree merge resume %s` to record that; only then does preparing the same work again publish it again", found.URL, receipt.ReceiptPath)
	}
	if found.URL != "" {
		return fmt.Errorf("pull request %s already covers the pushed candidate; run `wb worktree merge resume %s` to record it", found.URL, receipt.ReceiptPath)
	}
	return nil
}

// setAsideLostCandidateBranch clears the way for a fresh candidate when the old
// worktree was removed outside WB and its branch stayed behind. It renames the
// branch, so no commit is lost, and forgets only that one missing checkout. It
// returns the new name, or "" when there was nothing to move. pushed is the head
// that the receipt recorded for the remote branch, or "".
func setAsideLostCandidateBranch(ctx context.Context, run runner.Runner, projectsRoot, repository, branch, pushed string, timeout time.Duration, retry int) (string, error) {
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
		return "", refuseLostPushedCandidate(ctx, canonical, repository, branch, pushed, strings.Fields(remote)[0])
	}
	if checkout != "" {
		if _, err := git("worktree", "remove", "--force", checkout); err != nil {
			return "", fmt.Errorf("forget missing candidate worktree %s: %w", checkout, err)
		}
	}
	aside := branch + "-lost-" + time.Now().UTC().Format("20060102T150405.000000000Z")
	if _, err := git("branch", "-m", branch, aside); err != nil {
		return "", fmt.Errorf("keep the commits of candidate branch %s as %s: %w", branch, aside, err)
	}
	return aside, nil
}

// refuseLostPushedCandidate says why a lost candidate whose branch is still on
// the remote cannot be replaced. It names the command that removes the branch
// only when nobody else uses it.
func refuseLostPushedCandidate(ctx context.Context, canonical, repository, branch, pushed, remote string) error {
	gone := "the worktree of candidate branch " + branch + " is gone, but the branch is still on the remote"
	views, err := branchPullRequests(ctx, repository, branch)
	if err != nil {
		return fmt.Errorf("%s: %w", gone, err)
	}
	for _, view := range views {
		if view.open() {
			return fmt.Errorf("%s, and pull request %s is open for it; merge or close that pull request first", gone, view.HTMLURL)
		}
	}
	if remote != pushed {
		return fmt.Errorf("%s at %s, and this receipt recorded no push of that commit (last recorded push: %q); find out whose commit it is before you remove the branch", gone, remote, pushed)
	}
	return fmt.Errorf("%s; once nobody needs it, run `git -C %s push --force-with-lease=%s:%s origin :%s` and try again", gone, canonical, branch, remote, branch)
}
