package orchestrate

import (
	"context"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/githubchecks"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/runner"
)

// #586: the review-stale refusal never speaks for auto-merge. Before arming
// nothing is armed, and after arming the caller withdraws an arming it owns
// and says so itself (withdrawUnlandedAutoMerge), so a refusal that claimed
// "auto-merge remains armed" would contradict that.
func TestReviewStaleRefusalNeverClaimsAutoMergeRemainsArmed(t *testing.T) {
	restoreProof := reviewHeadAdvanceProof
	restoreParents := reviewCommitParents
	restoreCheckout := resolveReviewCheckout
	t.Cleanup(func() {
		reviewHeadAdvanceProof = restoreProof
		reviewCommitParents = restoreParents
		resolveReviewCheckout = restoreCheckout
	})
	// A checkout is available (round 3, minor 5's seam), so the walk
	// actually runs the fakes below rather than short-circuiting on "no
	// checkout" — that path is unverifiable, not stale, and is covered by
	// TestReviewStaleRefusalUnverifiableWithNoCheckoutDoesNotRefuse.
	resolveReviewCheckout = func(ctx context.Context, options PullRequestLandOptions, view githubchecks.PullRequestView) (string, string, bool) {
		return "wt", "feature", true
	}
	// Any head shape that is not provably a WB update-branch advance.
	reviewCommitParents = func(ctx context.Context, repository, sha string) ([]string, error) {
		return []string{"unrelated-parent"}, nil
	}

	options := PullRequestLandOptions{Repository: "acme/app"}
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	view.Head.Ref = "feature"

	armed, armedNote := reviewStaleRefusal(context.Background(), options, view, "reviewed-head", "current-head", "7")
	if armed == nil {
		t.Fatal("a head that is not the reviewed one must refuse")
	}
	if armedNote != "" {
		t.Fatalf("a genuine refusal must carry no unverifiable note: %q", armedNote)
	}
	if armed.code != LandRefusalReviewStale {
		t.Fatalf("code = %q, want %q", armed.code, LandRefusalReviewStale)
	}
	if strings.Contains(armed.reason, "auto-merge") {
		t.Fatalf("a review-stale refusal must not speak for auto-merge: %q", armed.reason)
	}
}

// Round 3, minor 5: with no local checkout anywhere (no branch-specific
// worktree, no canonical clone) the walk cannot run at all. That must never
// be reported as review-stale — false-refusing here is exactly the bug
// that made landing a second, unrelated pull request after WB's own
// update-branch on a different branch fail outright. It is an
// unverifiable note instead, so the caller records a finding and lands.
func TestReviewStaleRefusalUnverifiableWithNoCheckoutDoesNotRefuse(t *testing.T) {
	restoreCheckout := resolveReviewCheckout
	t.Cleanup(func() { resolveReviewCheckout = restoreCheckout })
	resolveReviewCheckout = func(ctx context.Context, options PullRequestLandOptions, view githubchecks.PullRequestView) (string, string, bool) {
		return "", "", false
	}

	options := PullRequestLandOptions{Repository: "acme/app", ProjectsRoot: "/does/not/exist"}
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	view.Head.Ref = "feature"

	refusal, note := reviewStaleRefusal(context.Background(), options, view, "reviewed-head", "current-head", "7")
	if refusal != nil {
		t.Fatalf("an unverifiable binding must never be refused: %#v", refusal)
	}
	if note == "" {
		t.Fatal("an unverifiable binding must be reported as a note the caller records as a finding")
	}
	if !strings.Contains(note, "no local checkout") {
		t.Fatalf("note = %q, want it to name the actual cause (no checkout)", note)
	}
}

// TestReviewStaleRefusalNamesTheTransientCauseNotAlwaysNoCheckout is round
// 4's minor 5 test: the unverifiable note must name what actually happened
// -- here, a transient GitHub read failure mid-walk, with a checkout
// available throughout -- rather than always blaming "no local checkout"
// regardless of the real cause.
func TestReviewStaleRefusalNamesTheTransientCauseNotAlwaysNoCheckout(t *testing.T) {
	restoreProof := reviewHeadAdvanceProof
	restoreParents := reviewCommitParents
	restoreCheckout := resolveReviewCheckout
	t.Cleanup(func() {
		reviewHeadAdvanceProof = restoreProof
		reviewCommitParents = restoreParents
		resolveReviewCheckout = restoreCheckout
	})
	resolveReviewCheckout = func(ctx context.Context, options PullRequestLandOptions, view githubchecks.PullRequestView) (string, string, bool) {
		return "wt", "feature", true
	}
	reviewCommitParents = func(ctx context.Context, repository, sha string) ([]string, error) {
		return nil, githubobserver.ErrTransientRetriesExhausted
	}
	reviewHeadAdvanceProof = func(ctx context.Context, _ Git, _ runner.Runner, worktree, branch, target, repository, candidateSHA, targetParent, headSHA string) (bool, error) {
		t.Fatal("proof must not be consulted when the parent read itself failed transiently")
		return false, nil
	}

	options := PullRequestLandOptions{Repository: "acme/app"}
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	view.Head.Ref = "feature"

	refusal, note := reviewStaleRefusal(context.Background(), options, view, "reviewed-head", "current-head", "7")
	if refusal != nil {
		t.Fatalf("a transient read failure must never be refused as review-stale: %#v", refusal)
	}
	if note == "" {
		t.Fatal("a transient read failure must still be reported as an unverifiable note")
	}
	if strings.Contains(note, "no local checkout") {
		t.Fatalf("note = %q, wrongly blames no local checkout when a checkout was available and the read failed transiently", note)
	}
	if !strings.Contains(note, "transient") {
		t.Fatalf("note = %q, want it to name the transient GitHub read failure as the actual cause", note)
	}
}

// Round 3, B3 (third bullet): when GitHub's armed auto-merge lands a head
// this review does not provably cover, the receipt must record
// review_bound: false and an informational finding — never a false
// review_bound: true, and never a refusal (the merge already happened and
// cannot be undone).
func TestRecordMergedByGitHubReviewBindingDowngradesAnUnprovenForeignHead(t *testing.T) {
	restoreProof := reviewHeadAdvanceProof
	restoreParents := reviewCommitParents
	restoreCheckout := resolveReviewCheckout
	t.Cleanup(func() {
		reviewHeadAdvanceProof = restoreProof
		reviewCommitParents = restoreParents
		resolveReviewCheckout = restoreCheckout
	})
	resolveReviewCheckout = func(ctx context.Context, options PullRequestLandOptions, view githubchecks.PullRequestView) (string, string, bool) {
		return "wt", "feature", true
	}
	// A foreign, non-merge commit: not provably descended from the reviewed
	// head through any WB/GitHub update-branch merge.
	reviewCommitParents = func(ctx context.Context, repository, sha string) ([]string, error) {
		return []string{"unrelated-parent"}, nil
	}

	options := PullRequestLandOptions{Repository: "acme/app"}
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	view.Head.Ref = "feature"
	view.Head.SHA = "foreign-merged-head"
	result := &PullRequestLandResult{Evidence: map[string]string{}}

	recordMergedByGitHubReviewBinding(context.Background(), options, view, "reviewed-head", result)

	if result.ReviewBound == nil || *result.ReviewBound {
		t.Fatalf("ReviewBound = %v, want a pointer to false", result.ReviewBound)
	}
	if !strings.Contains(result.Evidence["review"], "review-unbound") {
		t.Fatalf("evidence[review] = %q, want the review-unbound finding", result.Evidence["review"])
	}
}

// The provably-covered case must leave the receipt untouched: the caller
// already recorded review_bound: true when it originally bound the review,
// and this must not overwrite that with a spurious finding.
func TestRecordMergedByGitHubReviewBindingLeavesAProvenHeadAlone(t *testing.T) {
	options := PullRequestLandOptions{Repository: "acme/app"}
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	view.Head.Ref = "feature"
	view.Head.SHA = "reviewed-head"
	result := &PullRequestLandResult{Evidence: map[string]string{}, ReviewBound: boolPtr(true)}

	recordMergedByGitHubReviewBinding(context.Background(), options, view, "reviewed-head", result)

	if result.ReviewBound == nil || !*result.ReviewBound {
		t.Fatalf("ReviewBound = %v, want unchanged true", result.ReviewBound)
	}
	if result.Evidence["review"] != "" {
		t.Fatalf("evidence[review] = %q, want no finding for a head that equals the reviewed one", result.Evidence["review"])
	}
}

// The identical-head case is the ordinary one and must need no git call at
// all — locateBranchCheckout is never reached.
func TestReviewStaleRefusalNilWhenHeadUnchanged(t *testing.T) {
	options := PullRequestLandOptions{Repository: "acme/app", ProjectsRoot: "/does/not/exist"}
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	view.Head.Ref = "feature"
	if refusal, note := reviewStaleRefusal(context.Background(), options, view, "same", "same", "7"); refusal != nil || note != "" {
		t.Fatalf("unchanged head must not refuse or note: refusal=%#v note=%q", refusal, note)
	}
	if refusal, note := reviewStaleRefusal(context.Background(), options, view, "", "current", "7"); refusal != nil || note != "" {
		t.Fatalf("an unrecorded reviewed head must not refuse or note: refusal=%#v note=%q", refusal, note)
	}
}

//nolint:paralleltest // swaps the package-level review proof seams
func TestReviewArmCheckRefusesAStaleReviewAndLeavesAnUnprovenOneUnarmed(t *testing.T) {
	restoreParents := reviewCommitParents
	restoreCheckout := resolveReviewCheckout
	t.Cleanup(func() {
		reviewCommitParents = restoreParents
		resolveReviewCheckout = restoreCheckout
	})
	reviewCommitParents = func(context.Context, string, string) ([]string, error) {
		return []string{"unrelated-parent"}, nil
	}
	options := PullRequestLandOptions{Repository: "acme/app"}
	view := githubchecks.PullRequestView{}
	view.Base.Ref = "main"
	view.Head.Ref = "feature"

	view.Head.SHA = "reviewed-head"
	result := PullRequestLandResult{Evidence: map[string]string{}}
	if refusal, skip := reviewArmCheck(context.Background(), options, "reviewed-head", "7", &result)(view); refusal != nil || skip != "" {
		t.Fatalf("the reviewed head itself: refusal = %+v skip = %q", refusal, skip)
	}

	view.Head.SHA = "current-head"
	resolveReviewCheckout = func(context.Context, PullRequestLandOptions, githubchecks.PullRequestView) (string, string, bool) {
		return "wt", "feature", true
	}
	result = PullRequestLandResult{Evidence: map[string]string{}}
	if refusal, skip := reviewArmCheck(context.Background(), options, "reviewed-head", "7", &result)(view); refusal == nil || refusal.code != LandRefusalReviewStale || skip != "" {
		t.Fatalf("a head the review does not cover: refusal = %+v skip = %q", refusal, skip)
	}

	resolveReviewCheckout = func(context.Context, PullRequestLandOptions, githubchecks.PullRequestView) (string, string, bool) {
		return "", "", false
	}
	result = PullRequestLandResult{Evidence: map[string]string{}}
	refusal, skip := reviewArmCheck(context.Background(), options, "reviewed-head", "7", &result)(view)
	if refusal != nil || skip != "the review is not proven to cover head current-head" {
		t.Fatalf("an unprovable head: refusal = %+v skip = %q", refusal, skip)
	}
}
