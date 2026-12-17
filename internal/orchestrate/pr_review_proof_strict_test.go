package orchestrate

import (
	"context"
	"errors"
	"testing"

	"github.com/sneat-dev/wb/internal/gitcli/gitclitest"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

const (
	proofWorktree = "/checkout"
	proofReviewed = "1111111111111111111111111111111111111111"
	proofTarget   = "2222222222222222222222222222222222222222"
	proofHead     = "3333333333333333333333333333333333333333"
	proofRemote   = "4444444444444444444444444444444444444444"
)

// proofRunner answers the proof's git plumbing by subcommand: the target
// fetch (failing when fetchErr is set), the remote target's rev-parse, and a
// merge-base that names the target parent as the ancestor.
func proofRunner(t *testing.T, fetchErr error) *runnertest.Fake {
	t.Helper()
	return scriptProof(runnertest.New(t), fetchErr)
}

// bindingProofRunner is proofRunner preceded by the review binding's own
// best-effort fetch of the pull request's branch.
func bindingProofRunner(t *testing.T, fetchErr error) *runnertest.Fake {
	t.Helper()
	run := runnertest.New(t).ExpectArgv([]string{"git", "fetch", "--no-tags", "origin", "+refs/heads/feature:refs/remotes/origin/feature"}, runner.Result{}, nil)
	return scriptProof(run, fetchErr)
}

func scriptProof(run *runnertest.Fake, fetchErr error) *runnertest.Fake {
	sub := func(name string) func(runnertest.Call) bool {
		return func(c runnertest.Call) bool { argv := c.Argv(); return len(argv) > 1 && argv[1] == name }
	}
	return run.
		Expect(sub("fetch"), runner.Result{}, fetchErr).
		Expect(sub("rev-parse"), runner.Result{Stdout: proofRemote + "\n"}, nil).
		Expect(sub("merge-base"), runner.Result{Stdout: proofTarget + "\n"}, nil)
}

// #1105, refuse instead of prove: inside the review binding, an update-merge
// proof step that cannot run is review-unverified (unverifiable), while a
// proof that ran and showed a different tree is review-stale. The
// best-effort wrapper other callers use still folds the step failure into
// "not proved".
//
//nolint:paralleltest // swaps the package's review checkout and parent seams
func TestReviewBindingTellsAFailedProofStepFromAShownDifference(t *testing.T) {
	previousCheckout, previousParents, previousProof := resolveReviewCheckout, reviewCommitParents, reviewHeadAdvanceProof
	t.Cleanup(func() {
		resolveReviewCheckout, reviewCommitParents, reviewHeadAdvanceProof = previousCheckout, previousParents, previousProof
	})
	resolveReviewCheckout = func(context.Context, PullRequestLandOptions, githubchecks.PullRequestView) (string, string, bool) {
		return proofWorktree, "feature", true
	}
	reviewCommitParents = func(context.Context, string, string) ([]string, error) {
		return []string{proofReviewed, proofTarget}, nil
	}
	reviewHeadAdvanceProof = updateBranchMergeProof
	fakeGitWithHeadTree := func(headTree string) *gitclitest.Fake {
		return &gitclitest.Fake{
			CommitObjectExistsByCase: map[string]gitclitest.BoolResult{proofWorktree + "\x00" + proofHead: {Value: true}},
			MergeTreeWriteTreeByCase: map[string]gitclitest.Result{proofWorktree + "\x00" + proofReviewed + "\x00" + proofTarget: {Value: "merged-tree"}},
			ShowTreeFormatByCase:     map[string]gitclitest.Result{proofWorktree + "\x00" + proofHead: {Value: headTree}},
		}
	}
	ctx := context.Background()

	fetchFails := errors.New("fetch refused")
	if proved, err := updateBranchMergeProof(ctx, fakeGitWithHeadTree("merged-tree"), proofRunner(t, fetchFails), proofWorktree, "", "main", "acme/app", proofReviewed, proofTarget, proofHead); proved || !errors.Is(err, errUpdateMergeProofStep) {
		t.Fatalf("strict proof with a failed fetch = %v/%v, want a proof-step error", proved, err)
	}
	if proved, err := verifyUpdateBranchMergeProof(ctx, fakeGitWithHeadTree("merged-tree"), proofRunner(t, fetchFails), proofWorktree, "", "main", "acme/app", proofReviewed, proofTarget, proofHead); proved || err != nil {
		t.Fatalf("best-effort proof with a failed fetch = %v/%v, want not proved and no error", proved, err)
	}
	if advanced, unverifiable, cause := reviewedHeadAdvanceChain(ctx, fakeGitWithHeadTree("merged-tree"), proofRunner(t, fetchFails), proofWorktree, "", "acme/app", "main", proofReviewed, proofHead); advanced || !unverifiable || cause == "" {
		t.Fatalf("binding with a failed proof step = %v/%v/%q, want unverifiable", advanced, unverifiable, cause)
	}
	if advanced, unverifiable, _ := reviewedHeadAdvanceChain(ctx, fakeGitWithHeadTree("another-tree"), proofRunner(t, nil), proofWorktree, "", "acme/app", "main", proofReviewed, proofHead); advanced || unverifiable {
		t.Fatalf("binding with a shown tree difference = %v/%v, want stale", advanced, unverifiable)
	}
	if advanced, unverifiable, _ := reviewedHeadAdvanceChain(ctx, fakeGitWithHeadTree("merged-tree"), proofRunner(t, nil), proofWorktree, "", "acme/app", "main", proofReviewed, proofHead); !advanced || unverifiable {
		t.Fatalf("binding with a proven update merge = %v/%v, want advanced", advanced, unverifiable)
	}

	// The same three outcomes through the landing's review binding: the
	// refusal code a caller sees.
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	for _, row := range []struct {
		name     string
		headTree string
		fetchErr error
		wantCode string
	}{
		{name: "a proof step that cannot run", headTree: "merged-tree", fetchErr: fetchFails, wantCode: LandRefusalReviewUnverified},
		{name: "a shown tree difference", headTree: "another-tree", wantCode: LandRefusalReviewStale},
		{name: "a proven update merge", headTree: "merged-tree"},
	} {
		options := PullRequestLandOptions{Repository: "acme/app", git: fakeGitWithHeadTree(row.headTree), run: bindingProofRunner(t, row.fetchErr)}
		result := PullRequestLandResult{Evidence: map[string]string{}}
		refusal := applyPullRequestLandReviewBinding(ctx, options, view, proofReviewed, proofHead, "7", &result)
		gotCode := ""
		if refusal != nil {
			gotCode = refusal.code
		}
		if gotCode != row.wantCode {
			t.Fatalf("%s: refusal = %+v, want code %q", row.name, refusal, row.wantCode)
		}
	}
}
