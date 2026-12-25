package orchestrate

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/runner"
)

func pushedReceiptFixture() WorktreeMergeReceipt {
	return WorktreeMergeReceipt{
		ID: "id", Repository: "acme/app", Target: "main", ReceiptPath: "/reports/id.json", PublishedCandidateSHA: "pushed",
		Candidate: WorktreeMergeCandidate{Branch: "wb/integration/main/id", SHA: "pushed"}, Sources: []WorktreeMergeSource{{SHA: "source"}},
	}
}

// answerPullRequests makes every GitHub read return output and err.
func answerPullRequests(t *testing.T, output string, err error) context.Context {
	t.Helper()
	return githubobserver.WithReader(t.Context(), githubobserver.Reader{Read: func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if want := "repos/acme/app/pulls?state=all&per_page=100&head=acme%3Awb%2Fintegration%2Fmain%2Fid"; args[len(args)-1] != want {
			t.Errorf("read %v; want %s", args, want)
		}
		return []byte(output), err
	}})
}

func TestTheOwnerOfAPushedCandidateIsMergedThenOpenThenClosed(t *testing.T) {
	t.Parallel()
	view := func(url, state, mergedAt, ref, sha string) string {
		return `{"html_url":"` + url + `","state":"` + state + `","merged_at":` + mergedAt + `,"head":{"ref":"` + ref + `","sha":"` + sha + `"},"base":{"ref":"main"}}`
	}
	const branch, never, merged = "wb/integration/main/id", "null", `"2026-09-01T00:00:00Z"`
	closed := view("closed", "closed", never, branch, "pushed")
	open := view("open", "open", never, branch, "pushed")
	for _, test := range []struct {
		name, views string
		want        pushedPullRequest
	}{
		{"none", "", pushedPullRequest{}},
		{"closed", closed, pushedPullRequest{URL: "closed", Refused: true}},
		{"open after a closed one", open + "," + closed, pushedPullRequest{URL: "open"}},
		{"merged after a closed one", closed + "," + view("merged", "closed", merged, branch, "pushed"), pushedPullRequest{URL: "merged"}},
		{"another target", strings.ReplaceAll(open, `"main"`, `"release"`), pushedPullRequest{}},
		{"open after one of an earlier attempt", view("other", "closed", never, branch, "different") + "," + open, pushedPullRequest{URL: "open"}},
		{"closed after one of an earlier attempt", view("other", "closed", never, branch, "different") + "," + closed, pushedPullRequest{URL: "closed", Refused: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, err := findPushedWorktreeMergePullRequest(answerPullRequests(t, "["+test.views+"]", nil), pushedReceiptFixture())
			if err != nil || got != test.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, test.want)
			}
		})
	}
}

func TestAnUnreadablePullRequestListNeverCountsAsNone(t *testing.T) {
	t.Parallel()
	refused := errors.New("GitHub is down")
	for _, test := range []struct {
		name, output, want string
		err                error
	}{
		{"read", "", "GitHub is down", refused},
		{"decode", "{", "decode pull requests", nil},
		{"no URL", `[{"head":{"ref":"wb/integration/main/id"},"base":{"ref":"main"}}]`, "omits a URL", nil},
		{"another branch", `[{"html_url":"u","head":{"ref":"elsewhere"},"base":{"ref":"main"}}]`, "names another branch", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if err := requireNoPushedWorktreeMergePullRequest(answerPullRequests(t, test.output, test.err), pushedReceiptFixture()); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v; want %q", err, test.want)
			}
		})
	}
}

func TestAnOpenPullRequestIsNeverForgottenByAFreshCandidate(t *testing.T) {
	t.Parallel()
	const open = `[{"html_url":"mine","state":"open","head":{"ref":"wb/integration/main/id","sha":"pushed"},"base":{"ref":"main"}}]`
	if err := requireNoPushedWorktreeMergePullRequest(answerPullRequests(t, open, nil), pushedReceiptFixture()); err == nil || !strings.Contains(err.Error(), "pull request mine already covers the pushed candidate") {
		t.Fatalf("got %v; want the open pull request named", err)
	}
}

func TestAnOldRevertThatKeptTheLandedCandidateWasNotPushed(t *testing.T) {
	t.Parallel()
	receipt := pushedReceiptFixture()
	receipt.Sources, receipt.RevertOf = nil, &WorktreeMergeRevertReceipt{CandidateSHA: "pushed"}
	if pushedWithoutPullRequest(receipt) {
		t.Fatal("the landed candidate was mistaken for a pushed revert")
	}
	receipt.PublishedCandidateSHA = "revert"
	if !pushedWithoutPullRequest(receipt) {
		t.Fatal("a pushed revert was not recognised")
	}
}

func TestAPullRequestForAnotherHeadIsReportedAndDecidesNothing(t *testing.T) {
	t.Parallel()
	const closed = `{"html_url":"closed","state":"closed","head":{"ref":"wb/integration/main/id","sha":"pushed"},"base":{"ref":"main"}}`
	for name, views := range map[string]string{
		"open":                  `{"html_url":"other","state":"open","head":{"ref":"wb/integration/main/id","sha":"different"},"base":{"ref":"main"}}`,
		"open after a closed":   closed + `,{"html_url":"other","state":"open","head":{"ref":"wb/integration/main/id","sha":"different"},"base":{"ref":"main"}}`,
		"closed without merge ": `{"html_url":"other","state":"closed","head":{"ref":"wb/integration/main/id","sha":"different"},"base":{"ref":"main"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := requireNoPushedWorktreeMergePullRequest(answerPullRequests(t, "["+views+"]", nil), pushedReceiptFixture())
			if err == nil || !strings.Contains(err.Error(), "pull request other uses branch wb/integration/main/id at different, not at the recorded pushed") {
				t.Fatalf("got %v; want the pull request named", err)
			}
		})
	}
}

// lostBranchRunner answers Git for a candidate branch whose checkout is
// registered at checkout, and fails the command named by refuse.
type lostBranchRunner struct {
	runner.Runner
	refuse, checkout string
	remote           string // head of the branch on the remote, or ""
	calls            []string
}

func (r *lostBranchRunner) RunOpts(_ context.Context, _ string, _ runner.RunOptions, _ string, args ...string) (runner.Result, error) {
	command := strings.Join(args[:2], " ")
	r.calls = append(r.calls, command)
	if strings.HasPrefix(command, r.refuse) {
		return runner.Result{}, errors.New("git refused")
	}
	switch command {
	case "for-each-ref --format=%(refname)":
		return runner.Result{Stdout: "refs/heads/lost\n"}, nil
	case "worktree list":
		return runner.Result{Stdout: "worktree /elsewhere\nHEAD a\nbranch refs/heads/other\n\nworktree " + r.checkout + "\nHEAD b\nbranch refs/heads/lost\n\n"}, nil
	}
	if strings.HasPrefix(command, "ls-remote") && r.remote != "" {
		return runner.Result{Stdout: r.remote + "\trefs/heads/lost\n"}, nil
	}
	return runner.Result{}, nil
}

func TestALostCandidateThatIsStillOnTheRemoteNamesWhoUsesIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, remote, views, want string
		err                       error
	}{
		{name: "nobody", remote: "pushed", views: "[]", want: "push --force-with-lease=lost:pushed origin :lost`"},
		{name: "a closed pull request", remote: "pushed", views: `[{"html_url":"u","state":"closed","head":{"ref":"lost"}}]`, want: "push --force-with-lease=lost:pushed origin :lost`"},
		{name: "an open pull request", remote: "pushed", views: `[{"html_url":"u","state":"open","head":{"ref":"lost"}}]`, want: "pull request u is open for it"},
		{name: "a foreign commit", remote: "foreign", views: "[]", want: "at foreign, and this receipt recorded no push of that commit"},
		{name: "unknown", remote: "pushed", err: errors.New("GitHub is down"), want: "GitHub is down"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := githubobserver.WithReader(t.Context(), githubobserver.Reader{Read: func(context.Context, string, ...string) ([]byte, error) {
				return []byte(test.views), test.err
			}})
			run := &lostBranchRunner{refuse: "never", checkout: filepath.Join(t.TempDir(), "gone"), remote: test.remote}
			aside, err := setAsideLostCandidateBranch(ctx, run, t.TempDir(), "acme/app", "lost", "pushed", time.Second, 0)
			if err == nil || aside != "" || !strings.Contains(err.Error(), test.want) || strings.Contains(test.want, "origin :lost") != strings.Contains(err.Error(), "origin :lost") {
				t.Fatalf("got %q, %v; want %q", aside, err, test.want)
			}
			if last := run.calls[len(run.calls)-1]; !strings.HasPrefix(last, "ls-remote") {
				t.Fatalf("changed something after the refusal: %v", run.calls)
			}
		})
	}
}

func TestALostCandidateBranchMovesOnlyWhenEveryFactIsProved(t *testing.T) {
	t.Parallel()
	for _, refuse := range []string{"for-each-ref", "worktree list", "ls-remote", "worktree remove", "branch -m"} {
		t.Run(refuse, func(t *testing.T) {
			t.Parallel()
			run := &lostBranchRunner{refuse: refuse, checkout: filepath.Join(t.TempDir(), "gone")}
			aside, err := setAsideLostCandidateBranch(t.Context(), run, t.TempDir(), "acme/app", "lost", "pushed", time.Second, 0)
			if err == nil || aside != "" || !strings.HasPrefix(run.calls[len(run.calls)-1], refuse) {
				t.Fatalf("got %q, %v after %v", aside, err, run.calls)
			}
		})
	}
	t.Run("twice in one second", func(t *testing.T) {
		t.Parallel()
		names := map[string]bool{}
		for range 3 {
			run := &lostBranchRunner{refuse: "never", checkout: filepath.Join(t.TempDir(), "gone")}
			aside, err := setAsideLostCandidateBranch(t.Context(), run, t.TempDir(), "acme/app", "lost", "", time.Second, 0)
			if err != nil || names[aside] {
				t.Fatalf("got %q, %v after %v", aside, err, names)
			}
			names[aside] = true
		}
	})
	t.Run("checkout still there", func(t *testing.T) {
		t.Parallel()
		run := &lostBranchRunner{refuse: "never", checkout: t.TempDir()}
		if aside, err := setAsideLostCandidateBranch(t.Context(), run, t.TempDir(), "acme/app", "lost", "pushed", time.Second, 0); err != nil || aside != "" || len(run.calls) != 2 {
			t.Fatalf("got %q, %v after %v; want nothing moved", aside, err, run.calls)
		}
	})
	t.Run("invalid repository", func(t *testing.T) {
		t.Parallel()
		if _, err := setAsideLostCandidateBranch(t.Context(), &lostBranchRunner{}, t.TempDir(), "../unsafe", "lost", "pushed", time.Second, 0); err == nil {
			t.Fatal("an unsafe repository was accepted")
		}
	})
}

func TestAMergeOfLaterCommitsOwnsThePushedCandidateOnlyWhenItCarriesIt(t *testing.T) {
	t.Parallel()
	const later = `[{"html_url":"later","state":"closed","merged_at":"2026-09-01T00:00:00Z","head":{"ref":"wb/integration/main/id","sha":"later"},"base":{"ref":"main"}}]`
	for status, want := range map[string]string{"ahead": "", "diverged": "uses branch", "unheard-of": "cannot tell whether"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			mergeBase := map[string]string{"ahead": "pushed", "diverged": "older", "unheard-of": "older"}[status]
			ctx := githubobserver.WithReader(t.Context(), githubobserver.Reader{
				Read: func(context.Context, string, ...string) ([]byte, error) { return []byte(later), nil },
				Get: func(context.Context, githubobserver.GetRequest) (githubobserver.Response, error) {
					return githubobserver.Response{Body: []byte(`{"status":"` + status + `","base_commit":{"sha":"pushed"},"merge_base_commit":{"sha":"` + mergeBase + `"}}`)}, nil
				},
			})
			got, err := findPushedWorktreeMergePullRequest(ctx, pushedReceiptFixture())
			if want == "" && (err != nil || got != pushedPullRequest{URL: "later"}) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Fatalf("got %+v, %v; want %q", got, err, want)
			}
		})
	}
}

func TestAnUnprovedLandConflictCannotAdvance(t *testing.T) {
	t.Parallel()
	incomplete := pushedReceiptFixture()
	incomplete.PublishedCandidateSHA, incomplete.Phase, incomplete.Status = "", WorktreeMergePhaseLand, WorktreeMergeConflict
	unexplained := incomplete
	unexplained.TargetSHA, unexplained.Failure = "target", "something else"
	unexplained.Candidate.Task, unexplained.Candidate.Worktree = "merge-id", "/worktree"
	for want, receipt := range map[string]WorktreeMergeReceipt{
		"has no recoverable conflict candidate":          incomplete,
		"does not prove an unpublished pre-push refusal": unexplained,
	} {
		if owned, err := ownsConflictCandidateAdvance(receipt); owned || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("got %v, %v; want %q", owned, err, want)
		}
	}
}
