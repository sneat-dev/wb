package orchestrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
)

// These tests drive `wb pr land` end to end against the fake GitHub in
// pr_land_test.go. wb pr land used to arm GitHub auto-merge before waiting;
// a later refusal left it on, and the next push that passed the required
// checks merged by itself on a head no review named. It now waits and merges
// the reviewed head itself, so every path below asserts auto-merge was never
// armed, and every refusal asserts nothing merged.

func assertNeverArmed(t *testing.T, fixture *landFixture, result PullRequestLandResult) {
	t.Helper()
	if fixtureHasMarker(fixture, "auto-merge-args") || result.AutoMergeArmed {
		t.Fatalf("wb pr land armed GitHub auto-merge: %q", fixture.readState(t, "auto-merge-args"))
	}
}

func assertNothingMerged(t *testing.T, fixture *landFixture, result PullRequestLandResult) {
	t.Helper()
	if fixture.readState(t, "merged") != "false" || fixtureHasMarker(fixture, "merge-args") {
		t.Fatalf("a refused landing merged; outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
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
func TestLandWaitsThenMergesTheReviewedHeadWithItsSHAAsALease(t *testing.T) {
	fixture := newLandFixture(t, "feature/reviewed", "main.go")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if args := fixture.readState(t, "merge-args"); !strings.Contains(args, "sha="+fixture.headSHA) {
		t.Fatalf("the merge was not leased to the reviewed head %s: %q", fixture.headSHA, args)
	}
	if result.Evidence["merged_by"] != "" {
		t.Fatalf("merged_by = %q, want WB's own merge", result.Evidence["merged_by"])
	}
	assertNeverArmed(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesAConflictingUpdateWithNothingArmedOrMerged(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	// The target moves during the wait, and bringing the candidate up to
	// date again conflicts.
	fixtureMarker(t, fixture, "advance-on-checks")
	fixtureMarker(t, fixture, "update-conflict")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalUpdateConflict {
		t.Fatalf("refusal = %q, want %q; reason = %s", result.RefusalCode, LandRefusalUpdateConflict, result.Reason)
	}
	assertNeverArmed(t, fixture, result)
	assertNothingMerged(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesRedChecksWithNothingArmedOrMerged(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "check-conclusion", "failure")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalChecksFailed {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	if strings.Contains(result.Reason, "auto-merge") {
		t.Fatalf("a red result must not claim anything about auto-merge: %q", result.Reason)
	}
	assertNeverArmed(t, fixture, result)
	assertNothingMerged(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesWhenGitHubRefusesTheMergeWithNothingArmed(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixtureMarker(t, fixture, "merge-forbidden")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalMergeRejected || !strings.Contains(result.Reason, "HTTP 403") {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	assertNeverArmed(t, fixture, result)
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("a refused merge write left the pull request merged")
	}
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesAHeadPushedDuringTheWaitWithNothingArmedOrMerged(t *testing.T) {
	fixture := newLandFixture(t, "feature/pushed-mid-wait", "main.go")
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
	assertNeverArmed(t, fixture, result)
	assertNothingMerged(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandEndsPendingWithNothingArmedOrMergedWhenTheBudgetRunsOut(t *testing.T) {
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
	if !strings.HasPrefix(result.SanctionedCommand, "wb pr land acme/app#7") || strings.Contains(result.SanctionedCommand, "--no-auto-merge") {
		t.Fatalf("resume command = %q, want a plain wb pr land resume", result.SanctionedCommand)
	}
	assertNeverArmed(t, fixture, result)
	assertNothingMerged(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandTurnsOffAnAutoMergeAnEarlierWBArmed(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "auto-merge", "armed")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if fixture.readState(t, "auto-merge") != "disabled" {
		t.Fatalf("auto-merge state = %q, want disabled", fixture.readState(t, "auto-merge"))
	}
	if !strings.HasPrefix(result.Evidence["auto_merge"], "turned off: wb armed it earlier") {
		t.Fatalf("evidence = %q", result.Evidence["auto_merge"])
	}
	assertNeverArmed(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesWhileAnAutoMergeAnEarlierWBArmedCannotBeTurnedOff(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "auto-merge", "armed")
	fixtureMarker(t, fixture, "disable-auto-merge-fails")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalAutoMergeStillOn {
		t.Fatalf("refusal = %q: %s", result.RefusalCode, result.Reason)
	}
	if result.SanctionedCommand != "gh api graphql -f query='mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){clientMutationId}}' -f id=\"$(gh api repos/acme/app/pulls/7 --jq .node_id)\" && wb pr land acme/app#7" {
		t.Fatalf("command = %q, want the command that turns it off", result.SanctionedCommand)
	}
	assertNothingMerged(t, fixture, result)
}

func assertLandLeavesAnAutoMergeSomeoneElseEnabled(t *testing.T, request, viewer string) {
	t.Helper()
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "auto-merge-request", request)
	if viewer != "" {
		fixture.writeState(t, "viewer-login", viewer)
	}

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if calls := fixture.readState(t, "auto-merge-disable-calls"); calls != "" {
		t.Fatalf("someone else's auto-merge was turned off: %q", calls)
	}
	if want := "on, enabled by maintainer; wb pr land does not rely on it and leaves it as it is"; result.Evidence["auto_merge"] != want {
		t.Fatalf("evidence = %q, want %q", result.Evidence["auto_merge"], want)
	}
	assertNeverArmed(t, fixture, result)
}

//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandReportsAndLeavesAnAutoMergeSomeoneElseEnabled(t *testing.T) {
	assertLandLeavesAnAutoMergeSomeoneElseEnabled(t, `{"enabled_by":{"login":"maintainer"},"merge_method":"squash","commit_title":"feat","commit_message":"* change go.sum"}`, "")
}

// A commit message in WB's shape does not make an auto-merge WB's: it must
// also have been enabled by the account WB acts as.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandLeavesAWBShapedAutoMergeAnotherAccountEnabled(t *testing.T) {
	assertLandLeavesAnAutoMergeSomeoneElseEnabled(t, `{"enabled_by":{"login":"maintainer"},"merge_method":"merge","commit_title":"feat","commit_message":"Pull request: acme/app#7\nReview: test\n"}`, "wb-operator")
}

// TestLandJudgesTheReviewOnTheHeadSomeoneElsesAutoMergeMerged: an
// auto-merge someone else enabled lands a push nobody reviewed during the
// wait. WB cannot stop that, but the receipt must name the head GitHub
// merged and never claim the review covered it.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandJudgesTheReviewOnTheHeadSomeoneElsesAutoMergeMerged(t *testing.T) {
	fixture := newLandFixture(t, "feature/merged-later-push", "main.go")
	fixture.writeState(t, "auto-merge-request", `{"enabled_by":{"login":"maintainer"},"merge_method":"merge","commit_title":"feat","commit_message":"theirs"}`)
	fixtureMarker(t, fixture, "foreign-push-on-checks")
	fixtureMarker(t, fixture, "github-merges-foreign-push")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Evidence["merged_by"] != "github auto-merge" {
		t.Fatalf("GitHub did not merge in this fixture: outcome = %s evidence = %v reason = %s", result.Outcome, result.Evidence, result.Reason)
	}
	if reviewBound(result) {
		t.Fatalf("review_bound = true for a merge of a head the review does not name; evidence = %q", result.Evidence["review"])
	}
	assertReceiptNamesTheHeadGitHubMerged(t, fixture, result)
	if result.Checks == nil || result.Checks.Head != fixture.headSHA || result.Checks.Status == githubchecks.PullRequestWaitPassed {
		t.Fatalf("checks = %+v, want WB's own observation of the head it waited for (%s), not a pass it never saw", result.Checks, fixture.headSHA)
	}
	assertNeverArmed(t, fixture, result)
}

// After the wait passed, an auto-merge someone else enabled merged a later
// push, so GitHub refuses WB's own merge write: that is a landing WB did not
// make, and the receipt says which head it was.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandNamesTheHeadSomeoneElsesAutoMergeMergedWhenGitHubRefusesWBsMerge(t *testing.T) {
	fixture := newLandFixture(t, "feature/merged-at-merge", "main.go")
	fixture.writeState(t, "auto-merge-request", `{"enabled_by":{"login":"maintainer"},"merge_method":"merge","commit_title":"feat","commit_message":"theirs"}`)
	fixtureMarker(t, fixture, "github-merges-foreign-push-at-merge")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Evidence["merged_by"] != "github auto-merge" {
		t.Fatalf("outcome = %s (%s) evidence = %v: %s", result.Outcome, result.RefusalCode, result.Evidence, result.Reason)
	}
	assertReceiptNamesTheHeadGitHubMerged(t, fixture, result)
	assertNeverArmed(t, fixture, result)
}

// A merge someone else's auto-merge made of a head the review does not name
// is reported on that head, and never as review-bound.
func assertReceiptNamesTheHeadGitHubMerged(t *testing.T, fixture *landFixture, result PullRequestLandResult) {
	t.Helper()
	if reviewBound(result) {
		t.Fatalf("review_bound = true for a merge of a head the review does not name; evidence = %q", result.Evidence["review"])
	}
	merged := fixture.readState(t, "head")
	if result.HeadSHA != merged || merged == fixture.headSHA {
		t.Fatalf("receipt head = %q, want the head GitHub merged %q (reviewed head %q)", result.HeadSHA, merged, fixture.headSHA)
	}
	if result.Evidence["head"] != shortMergeRevision(merged) {
		t.Fatalf("evidence.head = %q, want %q", result.Evidence["head"], shortMergeRevision(merged))
	}
}
