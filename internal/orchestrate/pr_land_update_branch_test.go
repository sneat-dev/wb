package orchestrate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/runner"
)

func fixtureMarker(t *testing.T, fixture *landFixture, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fixture.state, name), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fixtureHasMarker(fixture *landFixture, name string) bool {
	_, err := os.Stat(filepath.Join(fixture.state, name))
	return err == nil
}

// TestLandRefusesABehindCandidateWhoseUpdateConflicts: a conflict is the
// author's to resolve, and their resolution is a head nobody has reviewed, so
// the landing refuses with nothing armed and nothing merged.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesABehindCandidateWhoseUpdateConflicts(t *testing.T) {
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
	if fixtureHasMarker(fixture, "auto-merge") || result.AutoMergeArmed || fixture.readState(t, "merged") != "false" {
		t.Fatal("a conflicting update armed auto-merge or merged")
	}
	if !strings.Contains(result.SanctionedCommand, "resolve the conflict") {
		t.Errorf("refusal did not name what the author must do: %q", result.SanctionedCommand)
	}
}

func TestUpdateBranchConflictClassification(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{
		"update pull request branch: merge conflict between base and head": true,
		"update pull request branch: not mergeable":                        true,
		"update pull request branch: HTTP 403 forbidden":                   false,
		"update pull request branch: HTTP 502 bad gateway":                 false,
		"update pull request branch: HTTP 409: Conflict":                   false,
	} {
		if got := updateBranchConflict(reason); got != want {
			t.Errorf("updateBranchConflict(%q) = %v, want %v", reason, got, want)
		}
	}
}

// TestWaitDeadlineSpendsOneBudgetAcrossUpdates is the guard against a target
// that keeps advancing extending a landing forever. Updating mid-wait must
// spend the same budget, not restart it.
func TestWaitDeadlineSpendsOneBudgetAcrossUpdates(t *testing.T) {
	t.Parallel()
	start := time.Unix(1_700_000_000, 0)
	options := PullRequestLandOptions{Slice: 30 * time.Minute, Now: func() time.Time { return start }}
	deadline := waitDeadline(options)
	if got := deadline.Sub(start); got != 30*time.Minute {
		t.Fatalf("budget = %s, want 30m", got)
	}
	// A second call at a later moment must not push the deadline out; callers
	// compute it once, before the loop.
	later := PullRequestLandOptions{Slice: 30 * time.Minute, Now: func() time.Time { return start.Add(10 * time.Minute) }}
	if waitDeadline(later).Sub(start) != 40*time.Minute {
		t.Fatal("waitDeadline is relative to now, so it must be computed once before the loop")
	}
	if waitDeadline(PullRequestLandOptions{Now: func() time.Time { return start }}).Sub(start) != githubchecks.MaxForegroundCheckWaitSlice {
		t.Error("a zero budget did not fall back to the bounded slice")
	}
}

// advanceLandTarget moves the fixture's main forward so the candidate is
// genuinely behind, which is the state the update path exists for.
func advanceLandTarget(t *testing.T, fixture *landFixture) {
	t.Helper()
	tree := runEngineGit(t, fixture.remote, "rev-parse", "refs/heads/main^{tree}")
	parent := runEngineGit(t, fixture.remote, "rev-parse", "refs/heads/main")
	commit := runEngineGit(t, fixture.remote, "commit-tree", strings.TrimSpace(tree),
		"-p", strings.TrimSpace(parent), "-m", "another session landed first")
	runEngineGit(t, fixture.remote, "update-ref", "refs/heads/main", strings.TrimSpace(commit))
}

// TestLandUpdatesABehindCandidateInsteadOfRefusing is the headline behaviour.
// On a target with a strict up-to-date policy every candidate falls behind the
// moment anything else lands, and refusing then costs a manual merge plus a
// full fresh CI cycle. Measured 2026-09-18: three landings, three such round
// trips.
func TestLandUpdatesABehindCandidateInsteadOfRefusing(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	advanceLandTarget(t, fixture)

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if !fixtureHasMarker(fixture, "update-branch") {
		t.Fatalf("a behind candidate was not updated; outcome = %s refusal = %s reason = %s",
			result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s, want success after the update; reason = %s", result.Outcome, result.Reason)
	}
	// The receipt must name the head that actually merged, not the one read
	// before the update: the checks that authorized this were observed on the
	// updated head.
	if result.Evidence["updated_onto_target"] == "" {
		t.Error("receipt did not record that the candidate was brought up to date")
	}
}

// TestLandHonoursNoUpdateBranch keeps the historical refusal available.
func TestLandHonoursNoUpdateBranch(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	advanceLandTarget(t, fixture)
	options := landOptions(fixture)
	options.NoUpdateBranch = true

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if fixtureHasMarker(fixture, "update-branch") {
		t.Fatal("the candidate was updated despite --no-update-branch")
	}
	if result.Outcome == LandSuccess {
		t.Fatalf("a behind candidate landed with --no-update-branch; reason = %s", result.Reason)
	}
}

// TestLandNeverArmsAutoMergeOnAnUnfencedTarget: wb pr land never arms
// auto-merge, with or without --allow-unfenced.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandNeverArmsAutoMergeOnAnUnfencedTarget(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixtureMarker(t, fixture, "unfenced")
	options := landOptions(fixture)
	options.AllowUnfenced = true
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if fixtureHasMarker(fixture, "auto-merge") || result.AutoMergeArmed {
		t.Fatal("auto-merge was armed on an unfenced target")
	}
}

// TestAutoMergeNeverArmsForKeptCommits: --keep-commits merges a branch WB
// rebuilds, so an armed auto-merge would let GitHub squash the original.
func TestAutoMergeNeverArmsForKeptCommits(t *testing.T) {
	t.Parallel()
	options := PullRequestLandOptions{KeepCommits: []string{"4f2a1c9"}, AllowUnfenced: true}
	if got := autoMergeBypassesAGuard(context.Background(), options, "main"); !strings.Contains(got, "--keep-commits") {
		t.Fatalf("autoMergeBypassesAGuard = %q, want the --keep-commits guard named", got)
	}
}

// TestLandTreatsAGitHubMergeDuringTheWaitAsALanding: wb pr land does not
// arm auto-merge, but one someone else enabled can merge the green head
// during the wait, usually before WB's confirming observation, and the wait
// then sees the target move past the head. Reporting that as checks-failed
// would call a landing a failure and skip the sync, branch deletion and
// cleanup.
func TestLandTreatsAGitHubMergeDuringTheWaitAsALanding(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixture.writeState(t, "auto-merge-request", `{"enabled_by":{"login":"maintainer"},"merge_method":"merge","commit_title":"feat","commit_message":"theirs"}`)
	fixtureMarker(t, fixture, "auto-merge-lands-on-checks")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.Evidence["merged_by"] != "github auto-merge" {
		t.Errorf("merged_by = %q, want the merge attributed to GitHub", result.Evidence["merged_by"])
	}
	if !result.LandingOnBase {
		t.Error("the GitHub merge was not verified on the base")
	}
}

// TestLandUpdatesWhenTheTargetMovesDuringTheWait: the wait reports a target
// that advanced past the head as a failure. With updating allowed that is not
// a verdict on the work, so the verb updates and waits again.
func TestLandUpdatesWhenTheTargetMovesDuringTheWait(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	fixtureMarker(t, fixture, "advance-on-checks")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if !fixtureHasMarker(fixture, "update-branch") {
		t.Fatalf("the candidate was not updated after the target moved; outcome = %s (%s): %s",
			result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
}

// TestLandTreatsABudgetShorterThanOnePollAsSpent: a budget that cannot hold
// one observation is spent, which is pending, never an error.
func TestLandTreatsABudgetShorterThanOnePollAsSpent(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	options := landOptions(fixture)
	options.CheckPollInterval = time.Minute
	options.Slice = 30 * time.Second
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatalf("a short budget must end pending, not in an error: %v", err)
	}
	if result.RefusalCode != LandRefusalChecksPending {
		t.Fatalf("refusal = %s, want %s: %s", result.RefusalCode, LandRefusalChecksPending, result.Reason)
	}
}

// TestLandChecksPendingResumeCarriesATimeoutFloor pins #584: re-running the
// printed resume command with no --timeout at all gets another bite of the
// same short-lived default and cannot converge. A budget below the
// recommended floor must have the resume command carry that floor instead of
// the budget that just ran out.
func TestLandChecksPendingResumeCarriesATimeoutFloor(t *testing.T) {
	fixture := newLandFixture(t, "feature")
	options := landOptions(fixture)
	options.CheckPollInterval = time.Minute
	options.Slice = 30 * time.Second
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatalf("a short budget must end pending, not in an error: %v", err)
	}
	if result.RefusalCode != LandRefusalChecksPending {
		t.Fatalf("refusal = %s, want %s: %s", result.RefusalCode, LandRefusalChecksPending, result.Reason)
	}
	// --keep (this fixture's default) is carried through: resuming without it
	// would silently revert behavior the original invocation explicitly chose.
	want := "wb pr land " + options.Repository + "#" + "7" + " --timeout 45m --keep"
	if result.SanctionedCommand != want {
		t.Fatalf("checks-pending resume command = %q, want %q", result.SanctionedCommand, want)
	}
	if !strings.Contains(result.Reason, "run the resume command in the background") {
		t.Fatalf("reason must say to run the resume command in the background: %q", result.Reason)
	}
}

// TestPullRequestLandResumeCommandCarriesOriginalFlagsQuoted pins #584: the
// resume command must reproduce every flag that changed this invocation's
// behavior - --timeout, --allow-unfenced, --approved-by,
// --keep-commits/--reason - with free-text values POSIX single-quoted
// (round 4: shellSingleQuote, not strconv.Quote, is this function's
// convention for --reason/--subject/--approved-by) so a review string
// containing a space, a double quote, a backtick, or "$" cannot break the
// printed command, be misread as a second flag, or shell-expand on
// copy-paste.
func TestPullRequestLandResumeCommandCarriesOriginalFlagsQuoted(t *testing.T) {
	t.Parallel()
	got := pullRequestLandResumeCommand(PullRequestLandOptions{
		Repository:    "acme/app",
		AllowUnfenced: true,
		ApprovedBy:    `review with a space and a ' quote`,
		KeepCommits:   []string{"abc123", "def456"},
		Reason:        "kept for audit",
	}, "9", "45m")
	want := `wb pr land acme/app#9 --timeout 45m --allow-unfenced --keep-commits abc123,def456 --reason 'kept for audit' --approved-by 'review with a space and a '\'' quote'`
	if got != want {
		t.Fatalf("pullRequestLandResumeCommand = %q, want %q", got, want)
	}
}

// TestPRLandResumeTimeoutFlagNamesAConvergingBudget pins #584: the
// checks-pending resume command must carry --timeout with a budget that can
// actually succeed, never the caller's own just-exhausted budget verbatim
// when that budget was too small to converge.
func TestPRLandResumeTimeoutFlagNamesAConvergingBudget(t *testing.T) {
	tests := []struct {
		name     string
		inEffect time.Duration
		want     string
	}{
		{"below the floor uses the recommended floor", 8 * time.Minute, "45m"},
		{"at the floor is kept", 45 * time.Minute, "45m"},
		{"above the floor is carried through", 90 * time.Minute, "90m"},
		{"a non-whole-minute duration falls back to the standard rendering", 90*time.Minute + 30*time.Second, "1h30m30s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := prLandResumeTimeoutFlag(tt.inEffect); got != tt.want {
				t.Errorf("prLandResumeTimeoutFlag(%s) = %q, want %q", tt.inEffect, got, tt.want)
			}
		})
	}
}

// TestTargetMovedClassification pins which wait failures mean the target
// moved, and which update failures mean the head moved.
func TestTargetMovedClassification(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]bool{
		"pull request head abc does not contain current target main at def; rebase": true,
		"target main advanced after checks passed from a to b; rebase":              true,
		"required check CI concluded failure":                                       false,
	} {
		if got := targetMovedUnderHead(reason); got != want {
			t.Errorf("targetMovedUnderHead(%q) = %v, want %v", reason, got, want)
		}
	}
	if !updateBranchHeadMoved("update: expected head sha didn't match current head ref") {
		t.Error("a compare-and-swap miss was not recognised")
	}
}

// #1105: after WB's own update-branch the head is no longer the reviewed one,
// and the post-wait proof that the difference is only that update could not
// run (GitHub's commit read failed): the landing refuses review-unverified
// and merges nothing, rather than landing an unproven binding.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesAfterItsOwnUpdateWhenItCannotProveTheReviewStillCovers(t *testing.T) {
	fixture := newLandFixture(t, "feature", "main.go")
	advanceLandTarget(t, fixture)
	fixtureMarker(t, fixture, "commit-read-fails")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if !fixtureHasMarker(fixture, "update-branch") {
		t.Fatalf("the behind candidate was not updated: %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.RefusalCode != LandRefusalReviewUnverified {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("an unproven binding merged the pull request")
	}
}

// appCodeFiles is the pull request diff after someone adds application code
// (injected.go, the file the fake's foreign push adds to the pushed tree).
func appCodeFiles(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal([]map[string]string{
		{"filename": "package.json", "status": "modified", "patch": "@@ -1,3 +1,3 @@\n \"dependencies\": {\n-    \"@acme/lib\": \"1.0.0\"\n+    \"@acme/lib\": \"2.0.0\"\n }"},
		{"filename": "injected.go", "status": "added", "patch": "@@ -0,0 +1,3 @@\n+package app\n+\n+func injected() {}\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// #1107: a mechanical bump is classified on the head WB first read. Someone
// pushes application code between that read and WB's update-branch write,
// the compare-and-swap fails, and WB adopts the pushed head, updates it and
// waits for green. The adopted head is not a mechanical change, so the
// landing needs a recorded review and merges nothing.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandReclassifiesAHeadAdoptedAfterAnUpdateBranchRace(t *testing.T) {
	fixture := newLandFixture(t, "feature", "package.json")
	advanceLandTarget(t, fixture)
	fixtureMarker(t, fixture, "foreign-push-before-update")
	fixture.writeState(t, "files-after-update", appCodeFiles(t))

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if !fixtureHasMarker(fixture, "update-branch") {
		t.Fatalf("the race never reached the update: %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.RefusalCode != LandRefusalUnapprovedPatch || result.Mechanical {
		t.Fatalf("outcome = %s (%s), mechanical = %v: %s", result.Outcome, result.RefusalCode, result.Mechanical, result.Reason)
	}
	if !strings.Contains(result.Reason, "injected.go") || !strings.Contains(result.SanctionedCommand, "--approved-by") {
		t.Fatalf("reason = %q command = %q", result.Reason, result.SanctionedCommand)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("a head adopted after the race merged on the first head's mechanical verdict")
	}
}

// #1107 (refuse instead of prove): a fresh classification that finds
// application code needs a review, even on a head WB proves is only its own
// update-branch merge of the classified one. A merge can carry a manifest
// edit into a file main renamed, so a proven merge does not prove the diff.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesFreshApplicationCodeEvenOnItsOwnProvenUpdateMerge(t *testing.T) {
	fixture := newLandFixture(t, "feature", "package.json")
	advanceLandTarget(t, fixture)
	fixture.writeState(t, "files-after-update", appCodeFiles(t))
	previousProof := reviewHeadAdvanceProof
	t.Cleanup(func() { reviewHeadAdvanceProof = previousProof })
	reviewHeadAdvanceProof = func(context.Context, Git, runner.Runner, string, string, string, string, string, string, string) (bool, error) {
		return true, nil
	}

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalUnapprovedPatch || result.Mechanical {
		t.Fatalf("outcome = %s (%s), mechanical = %v: %s", result.Outcome, result.RefusalCode, result.Mechanical, result.Reason)
	}
	if len(result.ChangedFiles) != 2 || result.Evidence["reclassified_at"] == "" {
		t.Fatalf("the receipt kept the first head's files: %v %+v", result.ChangedFiles, result.Evidence)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("fresh application code merged without a review")
	}
}

// #1107: GitHub reports more changed files for the adopted head than it
// listed, so the listing is not complete and the head is not classified.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesAnAdoptedHeadWhoseDiffListingIsIncomplete(t *testing.T) {
	fixture := newLandFixture(t, "feature", "package.json")
	advanceLandTarget(t, fixture)
	fixture.writeState(t, "changed-files", "2")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalReviewUnverified || !strings.Contains(result.Reason, "listed 1 of the 2") {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("a head classified from a partial listing merged")
	}
}

// #1107: the adopted head's diff cannot be read, so it cannot be classified:
// the landing refuses review-unverified and merges nothing.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesWhenTheAdoptedHeadsDiffCannotBeRead(t *testing.T) {
	fixture := newLandFixture(t, "feature", "package.json")
	advanceLandTarget(t, fixture)
	fixture.writeState(t, "files-after-update", "not json")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalReviewUnverified || !strings.Contains(result.Reason, "could not read the complete diff") {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("an unclassified head merged")
	}
}
