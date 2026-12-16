package orchestrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These tests drive `wb pr land` end to end against the fake GitHub in
// pr_land_test.go and assert the auto-merge state GitHub is left in. Before
// this, a landing that armed auto-merge and then refused left it on, and the
// next push that passed the required checks merged by itself on a head no
// review named.

func assertAutoMergeWithdrawn(t *testing.T, fixture *landFixture, result PullRequestLandResult) {
	t.Helper()
	if state := fixture.readState(t, "auto-merge"); state != "disabled" {
		t.Fatalf("auto-merge state = %q, want disabled; outcome = %s (%s): %s", state, result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.AutoMergeArmed {
		t.Error("AutoMergeArmed = true after the withdrawal")
	}
	if !strings.Contains(result.Reason, "auto-merge, which this landing armed, has been turned off") {
		t.Errorf("the refusal does not say auto-merge was turned off: %q", result.Reason)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Error("a refused landing merged")
	}
}

func assertAutoMergeNeverWithdrawn(t *testing.T, fixture *landFixture) {
	t.Helper()
	if calls := fixture.readState(t, "auto-merge-disable-calls"); calls != "" {
		t.Fatalf("auto-merge was turned off: %q", calls)
	}
}

func reviewFileFor(t *testing.T, head string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "review.md")
	if err := os.WriteFile(path, []byte("looks good\n\nReviewed-Head: "+head+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandWithdrawsItsAutoMergeWhenAnUpdateAfterArmingConflicts(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	// The candidate is up to date when armed; the target moves during the
	// wait, and bringing the candidate up to date again conflicts.
	fixtureMarker(t, fixture, "advance-on-checks")
	fixtureMarker(t, fixture, "update-conflict")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalUpdateConflict {
		t.Fatalf("refusal = %q, want %q; reason = %s", result.RefusalCode, LandRefusalUpdateConflict, result.Reason)
	}
	if !fixtureHasMarker(fixture, "auto-merge-args") {
		t.Fatal("auto-merge was never armed, so this does not test a refusal after arming")
	}
	assertAutoMergeWithdrawn(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandWithdrawsItsAutoMergeWhenChecksFail(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "check-conclusion", "failure")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalChecksFailed {
		t.Fatalf("refusal = %q, want %q; reason = %s", result.RefusalCode, LandRefusalChecksFailed, result.Reason)
	}
	assertAutoMergeWithdrawn(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandWithdrawsItsAutoMergeWhenGitHubRefusesTheMerge(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixtureMarker(t, fixture, "merge-forbidden")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalMergeRejected || !strings.Contains(result.Reason, "HTTP 403") {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	assertAutoMergeWithdrawn(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandWithdrawsItsAutoMergeWhenTheHeadMovesAfterTheReviewedHeadWasArmed(t *testing.T) {
	fixture := newLandFixture(t, "feature/moved-after-arm", "main.go")
	// A fix commit nobody reviewed is pushed while the checks run.
	fixtureMarker(t, fixture, "foreign-push-on-checks")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome == LandSuccess {
		t.Fatalf("landed a head the review does not name: %s", result.Reason)
	}
	if !strings.Contains(fixture.readState(t, "auto-merge-args"), "head="+fixture.headSHA) {
		t.Fatalf("auto-merge was not armed on the reviewed head: %q", fixture.readState(t, "auto-merge-args"))
	}
	assertAutoMergeWithdrawn(t, fixture, result)
}

// TestLandWithdrawsAnEarlierWBAutoMergeWhenTheReviewIsStale is the incident
// shape: an earlier `wb pr land` of this pull request armed auto-merge and
// ended with checks pending; a commit nobody reviewed was pushed; this run
// refuses review-stale before arming anything, and must still turn off the
// auto-merge WB left on.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandWithdrawsAnEarlierWBAutoMergeWhenTheReviewIsStale(t *testing.T) {
	fixture := newLandFixture(t, "feature/earlier-arm", "main.go")
	fixture.writeState(t, "auto-merge", "armed")
	reviewed := fixture.headSHA
	fixture.pushForeignCommit(t, "feature/earlier-arm")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, reviewed)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalReviewStale {
		t.Fatalf("refusal = %q, want %q: %s", result.RefusalCode, LandRefusalReviewStale, result.Reason)
	}
	if fixtureHasMarker(fixture, "auto-merge-args") {
		t.Fatal("auto-merge was armed again on a head the review does not name")
	}
	assertAutoMergeWithdrawn(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesAConflictingUpdateBeforeArmingAutoMerge(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixtureMarker(t, fixture, "update-conflict")
	advanceLandTarget(t, fixture)

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalUpdateConflict {
		t.Fatalf("refusal = %q, want %q; reason = %s", result.RefusalCode, LandRefusalUpdateConflict, result.Reason)
	}
	if fixtureHasMarker(fixture, "auto-merge") || result.AutoMergeArmed {
		t.Fatal("auto-merge was armed before the update step, so a conflict left it on for the resolution")
	}
	if !strings.Contains(result.SanctionedCommand, "resolve the conflict") {
		t.Errorf("refusal did not name what the author must do: %q", result.SanctionedCommand)
	}
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandSaysLoudlyWhenItCannotWithdrawItsAutoMerge(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "check-conclusion", "failure")
	fixtureMarker(t, fixture, "disable-auto-merge-fails")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if fixture.readState(t, "auto-merge") != "armed" {
		t.Fatalf("auto-merge state = %q, want still armed", fixture.readState(t, "auto-merge"))
	}
	if !strings.Contains(result.Reason, "WARNING: AUTO-MERGE IS STILL ON for acme/app#7") ||
		!strings.Contains(result.Reason, "gh pr merge 7 --repo acme/app --disable-auto") {
		t.Fatalf("the failed withdrawal is not said loudly with the command to run: %q", result.Reason)
	}
	if !result.AutoMergeArmed {
		t.Error("AutoMergeArmed = false although auto-merge is still on")
	}
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandLeavesAnAutoMergeSomeoneElseEnabledAlone(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "auto-merge-request", `{"enabled_by":{"login":"maintainer"},"merge_method":"squash","commit_title":"feat","commit_message":"* change go.sum"}`)
	fixture.writeState(t, "check-conclusion", "failure")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalChecksFailed {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	assertAutoMergeNeverWithdrawn(t, fixture)
	if fixtureHasMarker(fixture, "auto-merge-args") {
		t.Fatal("re-armed over an auto-merge someone else enabled")
	}
	if !fixtureHasMarker(fixture, "auto-merge-request") || result.AutoMergeArmed {
		t.Fatalf("auto-merge someone else enabled was touched or claimed; armed = %v", result.AutoMergeArmed)
	}
	if want := "already on before this invocation, enabled by maintainer; left as it is"; result.Evidence["auto_merge"] != want {
		t.Fatalf("evidence = %q, want %q", result.Evidence["auto_merge"], want)
	}
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandArmsOnceAndLandsWithoutWithdrawing(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s: %s", result.Outcome, result.Reason)
	}
	if !strings.Contains(fixture.readState(t, "auto-merge-args"), "head="+fixture.headSHA) {
		t.Fatalf("auto-merge was not armed on the landed head: %q", fixture.readState(t, "auto-merge-args"))
	}
	assertAutoMergeNeverWithdrawn(t, fixture)
	if !result.AutoMergeArmed {
		t.Error("AutoMergeArmed = false on a landing that armed")
	}
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandLeavesItsAutoMergeOnWhenChecksArePending(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "check-runs", `{"total_count":1,"check_runs":[{"name":"CI","status":"in_progress","conclusion":null,"app":{"id":42}}]}`)
	options := landOptions(fixture)
	options.Slice = 300 * time.Millisecond

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalChecksPending {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	if fixture.readState(t, "auto-merge") != "armed" || !result.AutoMergeArmed {
		t.Fatalf("auto-merge state = %q armed = %v, want armed: pending checks are what it is for", fixture.readState(t, "auto-merge"), result.AutoMergeArmed)
	}
	assertAutoMergeNeverWithdrawn(t, fixture)
	if !strings.Contains(result.Reason, "a push before then would merge too, unreviewed") || !strings.Contains(result.Reason, "gh pr merge 7 --repo acme/app --disable-auto") {
		t.Fatalf("the pending reason does not say what auto-merge left on means and how to stop it: %q", result.Reason)
	}
}

// TestLandWithdrawsAnAutoMergeGitHubAppliedAlthoughTheRequestFailed covers an
// enable request whose response is lost after GitHub applied it: the landing
// must still own, and withdraw, what it armed.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandWithdrawsAnAutoMergeGitHubAppliedAlthoughTheRequestFailed(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixtureMarker(t, fixture, "auto-merge-response-lost")
	fixture.writeState(t, "check-conclusion", "failure")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalChecksFailed {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	assertAutoMergeWithdrawn(t, fixture, result)
}

// TestLandLeavesAWBShapedAutoMergeAnotherAccountEnabledAlone: a commit
// message alone does not make an auto-merge this landing's; it must also
// have been enabled by the account WB acts as.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandLeavesAWBShapedAutoMergeAnotherAccountEnabledAlone(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "auto-merge", "armed")
	fixture.writeState(t, "viewer-login", "someone-else")
	fixture.writeState(t, "check-conclusion", "failure")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalChecksFailed {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	assertAutoMergeNeverWithdrawn(t, fixture)
	if fixture.readState(t, "auto-merge") != "armed" || result.AutoMergeArmed {
		t.Fatalf("another account's auto-merge was touched or claimed: state = %q armed = %v", fixture.readState(t, "auto-merge"), result.AutoMergeArmed)
	}
}

// TestLandDoesNotClaimTheReviewBoundWhenGitHubMergedALaterPush: when a push
// nobody reviewed goes green and GitHub's auto-merge lands it during the
// wait, the receipt must judge the binding on the head GitHub merged, not on
// the reviewed head the wait started from.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandDoesNotClaimTheReviewBoundWhenGitHubMergedALaterPush(t *testing.T) {
	fixture := newLandFixture(t, "feature/merged-later-push", "main.go")
	fixtureMarker(t, fixture, "foreign-push-on-checks")
	fixtureMarker(t, fixture, "github-merges-foreign-push")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Evidence["merged_by"] != "github auto-merge" {
		t.Fatalf("GitHub did not win the race in this fixture: outcome = %s evidence = %v reason = %s", result.Outcome, result.Evidence, result.Reason)
	}
	if reviewBound(result) {
		t.Fatalf("review_bound = true for a merge of a head the review does not name; evidence = %q", result.Evidence["review"])
	}
	if merged := fixture.readState(t, "head"); result.HeadSHA != merged || merged == fixture.headSHA {
		t.Fatalf("receipt head = %q, want the head GitHub merged %q (reviewed head %q)", result.HeadSHA, merged, fixture.headSHA)
	}
}
