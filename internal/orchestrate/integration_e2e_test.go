//go:build e2e

package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/checkoutmarker"
	"github.com/sneat-dev/wb/internal/quality"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// integrationFixture is an origin with main and an integration branch
// public-demo, lane branches pushed with no pull request, an integration
// worktree, and in-memory commit comments.
type integrationFixture struct {
	t        *testing.T
	origin   string
	work     string
	base     string
	gh       *fakeIntegrationGitHub
	verified int
	report   quality.VerificationReport
	nextLane int
	// recorded holds lane@sha of every cut a Work Log here records, as wb
	// lane cut would: only lane/<task>/<n> branches, never ordinary ones.
	recorded map[string]bool
}

type fakeIntegrationGitHub struct {
	comments map[int64]CommitComment
	failAt   int
	calls    int
}

func (gh *fakeIntegrationGitHub) DefaultBranch(context.Context, string) (string, error) {
	gh.calls++
	if gh.calls == gh.failAt {
		return "", errFakeGitHub
	}
	return "main", nil
}

var errFakeGitHub = errors.New("fake GitHub failure")

func (gh *fakeIntegrationGitHub) CommitComment(_ context.Context, _ string, id int64) (CommitComment, error) {
	gh.calls++
	if gh.calls == gh.failAt {
		return CommitComment{}, errFakeGitHub
	}
	comment, ok := gh.comments[id]
	if !ok {
		return CommitComment{}, fmt.Errorf("comment %d: 404", id)
	}
	return comment, nil
}

// passedChecks is a local-check report in which one check ran and passed.
func passedChecks() quality.VerificationReport {
	return quality.VerificationReport{Status: quality.StatusPassed, Results: []quality.VerificationEntry{{Check: quality.CheckLint, Status: quality.StatusPassed}}}
}

func igit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-c", "user.name=WB Test", "-c", "user.email=wb@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

func writeIntegrationFile(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

// identify gives a clone the verbs run git in its own committer identity:
// the CI runner has no global one.
func identify(t *testing.T, dir string) {
	t.Helper()
	igit(t, dir, "config", "user.name", "WB Test")
	igit(t, dir, "config", "user.email", "wb@example.test")
	igit(t, dir, "config", "commit.gpgsign", "false")
}

func newIntegrationFixture(t *testing.T) *integrationFixture {
	t.Helper()
	root := t.TempDir()
	origin, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	igit(t, root, "init", "--quiet", "--bare", "--initial-branch=main", origin)
	igit(t, origin, "config", "uploadpack.allowReachableSHA1InWant", "true")
	igit(t, root, "clone", "--quiet", origin, seed)
	writeIntegrationFile(t, seed, "a.go", "package a\n\nconst A = 1\n")
	igit(t, seed, "add", "-A")
	igit(t, seed, "commit", "--quiet", "-m", "base")
	igit(t, seed, "push", "--quiet", "origin", "HEAD:main", "HEAD:public-demo")
	fixture := &integrationFixture{t: t, origin: origin, work: filepath.Join(root, "work"),
		gh: &fakeIntegrationGitHub{comments: map[int64]CommitComment{}}, report: passedChecks(), recorded: map[string]bool{}}
	fixture.base = igit(t, seed, "rev-parse", "HEAD")
	igit(t, root, "clone", "--quiet", "--branch", "public-demo", origin, fixture.work)
	igit(t, fixture.work, "switch", "--quiet", "-c", "merge-1")
	identify(t, fixture.work)
	return fixture
}

func (fixture *integrationFixture) options(pins ...string) IntegrationOptions {
	return IntegrationOptions{
		Repository: "acme/app", Integration: "public-demo", Worktree: fixture.work, Pins: pins,
		GitHub: fixture.gh, run: runner.New(),
		checkout:    func(string) (string, error) { return "acme/app", nil },
		laneSession: func(string, string, string) string { return "lane-session" },
		// The production lookup's contract (worktrees.RecordedLaneCut) without
		// its read of the real $HOME/.wb: true only for a recorded cut.
		laneCut: func(_, _, lane, sha string) (bool, error) {
			_, _, ok := worktrees.ParseLaneBranch(lane)
			return ok && fixture.recorded[lane+"@"+sha], nil
		},
		operator: func() ReviewerIdentity {
			return ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
		},
		verify: func(context.Context, string, string, []quality.Check, time.Duration) quality.VerificationReport {
			fixture.verified++
			return fixture.report
		},
	}
}

// lane pushes a branch off from changing file and reviews its tip with a
// commit comment by reviewerSession; it returns the pin and the lane SHA.
func (fixture *integrationFixture) lane(from, file, contents, reviewerSession string) (string, string) {
	t := fixture.t
	fixture.nextLane++
	branch := "lane-" + strconv.Itoa(fixture.nextLane)
	dir := filepath.Join(t.TempDir(), "lane")
	igit(t, filepath.Dir(dir), "clone", "--quiet", fixture.origin, dir)
	igit(t, dir, "switch", "--quiet", "-c", branch, from)
	writeIntegrationFile(t, dir, file, contents)
	igit(t, dir, "add", "-A")
	igit(t, dir, "commit", "--quiet", "-m", branch)
	igit(t, dir, "push", "--quiet", "origin", "HEAD:"+branch)
	sha := igit(t, dir, "rev-parse", "HEAD")
	id := int64(100 + fixture.nextLane)
	fixture.gh.comments[id] = CommitComment{CommitID: sha, Body: fmt.Sprintf("**Review by opus@codex@%s**\n\nLGTM\n\nVERDICT: blockers=0 majors=0 minors=0 land=yes\nReviewed-Head: %s\n", reviewerSession, sha)}
	return pinFor(branch, sha, id), sha
}

func pinFor(branch, sha string, id int64) string {
	return fmt.Sprintf("%s@%s=https://github.com/acme/app/commit/%s#commitcomment-%d", branch, sha[:12], sha, id)
}

func (fixture *integrationFixture) advance(branch, file, contents string) string {
	t := fixture.t
	dir := filepath.Join(t.TempDir(), "advance")
	igit(t, filepath.Dir(dir), "clone", "--quiet", "--branch", branch, fixture.origin, dir)
	writeIntegrationFile(t, dir, file, contents)
	igit(t, dir, "add", "-A")
	igit(t, dir, "commit", "--quiet", "-m", "advance "+branch)
	igit(t, dir, "push", "--quiet", "origin", "HEAD:"+branch)
	return igit(t, dir, "rev-parse", "HEAD")
}

func mustIntegration(t *testing.T, want LandOutcome) func(IntegrationResult, error) IntegrationResult {
	t.Helper()
	return func(result IntegrationResult, err error) IntegrationResult {
		t.Helper()
		if err != nil {
			t.Fatalf("integration error: %v", err)
		}
		if result.Outcome != want {
			t.Fatalf("outcome = %s (%s: %s), want %s", result.Outcome, result.RefusalCode, result.Reason, want)
		}
		return result
	}
}

func TestE2EIntegrationMergeChecksAndPushesReviewedLanes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	first, firstSHA := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	second, secondSHA := fixture.lane(fixture.base, "c.go", "package a\n", "reviewer")
	result := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(first, second)))
	if !result.Pushed || fixture.verified != 1 || len(result.Lanes) != 2 || result.Lanes[1].State != LaneStateMerged {
		t.Fatalf("result = %+v verified = %d", result, fixture.verified)
	}
	pushed := igit(t, fixture.origin, "rev-parse", "public-demo")
	if pushed != result.Head {
		t.Fatalf("origin public-demo = %s, want %s", pushed, result.Head)
	}
	parents := strings.Fields(igit(t, fixture.origin, "rev-list", "--first-parent", "--parents", fixture.base+".."+pushed))
	// Two merge commits, newest first: <merge> <first parent> <second parent>.
	if len(parents) != 6 || parents[2] != secondSHA || parents[5] != firstSHA {
		t.Fatalf("first-parent history = %v", parents)
	}
	message := igit(t, fixture.origin, "log", "-1", "--format=%B", pushed)
	for _, want := range []string{"Merge lane-2 (" + secondSHA[:12] + ") into public-demo", "Wb-Lane: lane-2@" + secondSHA,
		"Wb-Review: https://github.com/acme/app/commit/" + secondSHA + "#commitcomment-102", "Wb-Review-Digest: ", "Wb-Reviewer: opus@codex@reviewer",
		"Wb-Merged-By: opus@claude-code@operator"} {
		if !strings.Contains(message, want) {
			t.Errorf("merge message lacks %q:\n%s", want, message)
		}
	}
	if trailers := igit(t, fixture.origin, "log", "-1", "--format=%(trailers:key=Wb-Lane,valueonly)", pushed); trailers != "lane-2@"+secondSHA {
		t.Fatalf("git does not read the Wb-Lane trailer: %q", trailers)
	}
	again := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(first, second)))
	if again.Changed || again.Pushed || fixture.verified != 1 || again.Lanes[0].State != LaneStateAlreadyMerged {
		t.Fatalf("rerun changed something: %+v verified = %d", again, fixture.verified)
	}
}

func TestE2EBatchAddGivesAPinUnderAnEarlierPinNoMergeOfItsOwn(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	upper, upperSHA := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	// The same one-commit lane pushed under a second branch: the earlier pin
	// already brings it in.
	igit(t, fixture.work, "fetch", "--quiet", "origin", "lane-1")
	igit(t, fixture.work, "push", "--quiet", "origin", upperSHA+":refs/heads/lane-copy")
	lower := pinFor("lane-copy", upperSHA, 101)
	result := mustIntegration(t, LandSuccess)(AddToBatch(context.Background(), fixture.options(upper, lower)))
	if result.Lanes[0].State != LaneStateMerged || result.Lanes[0].SHA != upperSHA || result.Lanes[1].State != LaneStateAlreadyMerged {
		t.Fatalf("lanes = %+v", result.Lanes)
	}
	if !strings.Contains(result.Reason, "merged 1 lane(s), 1 already merged") {
		t.Fatalf("reason = %s", result.Reason)
	}
	// A rerun accepts the lower pin through the upper pin's recorded merge.
	again := mustIntegration(t, LandSuccess)(AddToBatch(context.Background(), fixture.options(lower)))
	if again.Lanes[0].State != LaneStateAlreadyMerged || again.Changed {
		t.Fatalf("rerun = %+v", again)
	}
}

func TestE2EUnknownMergerModelCreatesResumableReviewedProvenance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	pin, sha := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	options := fixture.options(pin)
	options.operator = func() ReviewerIdentity {
		return ReviewerIdentity{Model: "unknown", Harness: "codex", Session: "operator"}
	}
	added := mustIntegration(t, LandSuccess)(AddToBatch(ctx, options))
	message := igit(t, fixture.work, "log", "-1", "--format=%B")
	if !strings.Contains(message, "Wb-Merged-By: unknown@codex@operator") || added.Pushed {
		t.Fatalf("unknown merger was misrecorded: %+v\n%s", added, message)
	}
	again := mustIntegration(t, LandSuccess)(AddToBatch(ctx, options))
	if again.Changed || again.Head != added.Head || again.Lanes[0].State != LaneStateAlreadyMerged {
		t.Fatalf("record was not resumable: %+v", again)
	}
	options.Pins = nil
	merged := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, options))
	if !merged.Pushed || merged.Head != added.Head || fixture.verified != 1 {
		t.Fatalf("record did not survive pinless resume: %+v", merged)
	}
	github := &fakePromoteGitHub{fakeIntegrationGitHub: fixture.gh}
	mustPromote(t, LandSuccess)(PromoteIntegration(ctx, fixture.promoteOptions(github)))
	if github.creates != 1 || !strings.Contains(github.body, sha) {
		t.Fatalf("reviewed provenance was not promoted: %+v", github)
	}
	// Promotion must fetch the comment again, rather than trust the old record.
	delete(fixture.gh.comments, 101)
	refused := mustPromote(t, LandRefused)(PromoteIntegration(ctx, fixture.promoteOptions(github)))
	if refused.RefusalCode != BatchRefusalUnrecordedMerge || github.creates != 1 {
		t.Fatalf("missing fresh review was accepted: %+v", refused)
	}
}

func TestE2EBatchRefusesIncompleteMergerBeforeChangingHistory(t *testing.T) {
	t.Parallel()
	for name, operator := range map[string]ReviewerIdentity{
		"missing model":   {Harness: "codex", Session: "operator"},
		"missing harness": {Model: "unknown", Session: "operator"},
		"unknown harness": {Model: "unknown", Harness: "unknown", Session: "operator"},
		"missing session": {Model: "unknown", Harness: "codex"},
		"unknown session": {Model: "unknown", Harness: "codex", Session: "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newIntegrationFixture(t)
			pin, _ := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
			options := fixture.options(pin)
			options.operator = func() ReviewerIdentity { return operator }
			result := mustIntegration(t, LandRefused)(AddToBatch(context.Background(), options))
			if result.Changed || result.Pushed || igit(t, fixture.work, "rev-parse", "HEAD") != fixture.base || igit(t, fixture.work, "status", "--porcelain") != "" {
				t.Fatalf("incomplete merger changed history: %+v", result)
			}
			// A pinless invocation must also refuse before refreshing from main.
			fixture.advance("main", "main.go", "package a\n")
			options.Pins = nil
			mustIntegration(t, LandRefused)(MergeIntegration(context.Background(), options))
			if igit(t, fixture.work, "rev-parse", "HEAD") != fixture.base || fixture.verified != 0 {
				t.Fatal("incomplete merger refreshed or verified the integration branch")
			}
		})
	}
}

func TestE2EUnknownMergerModelStillRequiresKnownIndependentReviewer(t *testing.T) {
	t.Parallel()
	for name, reviewer := range map[string]string{"unknown model": "unknown@codex@reviewer", "operator session": "opus@codex@operator"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newIntegrationFixture(t)
			pin, sha := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
			comment := fixture.gh.comments[101]
			comment.Body = "**Review by " + reviewer + "**\nReviewed-Head: " + sha + "\n"
			fixture.gh.comments[101] = comment
			options := fixture.options(pin)
			options.operator = func() ReviewerIdentity {
				return ReviewerIdentity{Model: "unknown", Harness: "codex", Session: "operator"}
			}
			result := mustIntegration(t, LandRefused)(AddToBatch(context.Background(), options))
			if result.RefusalCode != BatchRefusalSourceSelfReview || igit(t, fixture.work, "rev-parse", "HEAD") != fixture.base {
				t.Fatalf("invalid reviewer was accepted: %+v", result)
			}
		})
	}
}

func TestE2EBatchRerunRefusesAResolutionThatLostItsTrailers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	first, _ := fixture.lane(fixture.base, "a.go", "package a\n\nconst A = 2\n", "reviewer")
	second, _ := fixture.lane(fixture.base, "a.go", "package a\n\nconst A = 3\n", "reviewer")
	options := fixture.options(first, second)
	mustIntegration(t, LandFindings)(AddToBatch(ctx, options))
	writeIntegrationFile(t, fixture.work, "a.go", "package a\n\nconst A = 5\n")
	igit(t, fixture.work, "commit", "--quiet", "-am", "resolve")
	refused := mustIntegration(t, LandRefused)(MergeIntegration(ctx, options))
	if refused.RefusalCode != BatchRefusalUnrecordedMerge || len(refused.Refusals) != 1 || refused.Pushed {
		t.Fatalf("refused = %+v", refused)
	}
}

func TestE2EIntegrationMergeRefusesWhenTheRecipeRanNoCheck(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	pin, _ := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	// quality calls a report of only skipped entries "passed".
	fixture.report = quality.VerificationReport{Status: quality.StatusPassed, Results: []quality.VerificationEntry{{Check: quality.CheckTypecheck, Status: quality.StatusSkipped}}}
	result := mustIntegration(t, LandRefused)(MergeIntegration(context.Background(), fixture.options(pin)))
	if result.RefusalCode != IntegrationRefusalCheckSkipped || igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
		t.Fatalf("result = %+v", result)
	}
}

func TestE2EBatchAddMergesWithoutPushingAndNamesTheNextCommand(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	pin, _ := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	result := mustIntegration(t, LandSuccess)(AddToBatch(context.Background(), fixture.options(pin)))
	if result.Pushed || igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base || !strings.Contains(result.Command, "wb integration merge acme/app public-demo") ||
		!strings.HasSuffix(result.Command, " "+shellSingleQuote(pin)) {
		t.Fatalf("result = %+v", result)
	}
	if fixture.verified != 0 {
		t.Fatal("batch add ran the local checks")
	}
}

func TestE2EBatchAddRefusesEveryBadPinTogether(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	good, goodSHA := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	_, otherSHA := fixture.lane(fixture.base, "c.go", "package a\n", "reviewer")
	fixture.gh.comments[900] = CommitComment{CommitID: goodSHA, Body: "**Review by opus@codex@reviewer**\nReviewed-Head: " + otherSHA + "\n"}
	fixture.gh.comments[901] = CommitComment{CommitID: otherSHA, Body: "**Review by opus@codex@reviewer**\nReviewed-Head: " + goodSHA + "\n"}
	fixture.gh.comments[902] = CommitComment{CommitID: goodSHA, Body: "**Review by opus@codex@lane-session**\nReviewed-Head: " + goodSHA + "\n"}
	fixture.gh.comments[903] = CommitComment{CommitID: goodSHA, Body: "**Review by opus@codex@operator**\nReviewed-Head: " + goodSHA + "\n"}
	fixture.gh.comments[904] = CommitComment{CommitID: goodSHA, Body: "Reviewed-Head: " + goodSHA + "\n"}
	pins := []string{
		pinFor("lane-2", otherSHA, 102),                                             // valid; it fetches otherSHA for the next pin
		pinFor("lane-1", otherSHA, 102),                                             // the SHA is not on lane-1
		pinFor("missing", goodSHA, 101),                                             // no such branch
		pinFor("lane-1", goodSHA, 900),                                              // Reviewed-Head names another commit
		pinFor("lane-1", goodSHA, 901),                                              // the comment is on another commit
		pinFor("lane-1", goodSHA, 902),                                              // the lane author reviewed it
		pinFor("lane-1", goodSHA, 903),                                              // the operator reviewed it
		pinFor("lane-1", goodSHA, 904),                                              // no reviewer identity
		pinFor("lane-1", goodSHA, 999),                                              // the comment does not exist
		"lane-1@0000000=https://github.com/acme/app/commit/0000000#commitcomment-1", // no such commit
		good,
	}
	result := mustIntegration(t, LandRefused)(AddToBatch(context.Background(), fixture.options(pins...)))
	want := []string{BatchRefusalSourceNotOnBranch, BatchRefusalSourceNotOnBranch, BatchRefusalSourceUnreviewed, BatchRefusalSourceUnreviewed,
		BatchRefusalSourceSelfReview, BatchRefusalSourceSelfReview, BatchRefusalSourceSelfReview, BatchRefusalSourceUnreviewed, BatchRefusalSourceNotOnBranch}
	if len(result.Refusals) != len(want) {
		t.Fatalf("refusals = %+v", result.Refusals)
	}
	for i, code := range want {
		if result.Refusals[i].Code != code {
			t.Errorf("refusal %d = %s, want %s (%s)", i, result.Refusals[i].Code, code, result.Refusals[i].Reason)
		}
	}
	if head := igit(t, fixture.work, "rev-parse", "HEAD"); head != fixture.base {
		t.Fatalf("a refused add moved HEAD to %s", head)
	}
}

func TestE2EBatchConflictStopsAndARerunContinues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	first, _ := fixture.lane(fixture.base, "a.go", "package a\n\nconst A = 2\n", "reviewer")
	second, secondSHA := fixture.lane(fixture.base, "a.go", "package a\n\nconst A = 3\n", "reviewer")
	third, _ := fixture.lane(fixture.base, "d.go", "package a\n", "reviewer")
	options := fixture.options(first, second, third)
	stopped := mustIntegration(t, LandFindings)(AddToBatch(ctx, options))
	if stopped.RefusalCode != BatchRefusalConflict || stopped.Lanes[1].State != LaneStateConflicted || strings.Join(stopped.Lanes[1].ConflictPaths, ",") != "a.go" {
		t.Fatalf("stopped = %+v", stopped)
	}
	if !strings.Contains(stopped.Command, "wb pr batch add acme/app --target public-demo") || !strings.Contains(stopped.Command, "'"+second+"'") {
		t.Fatalf("rerun command = %s", stopped.Command)
	}
	// A rerun before the resolution is committed is refused.
	if refused := mustIntegration(t, LandRefused)(AddToBatch(ctx, options)); refused.RefusalCode != BatchRefusalWorktree {
		t.Fatalf("mid-merge rerun = %+v", refused)
	}
	writeIntegrationFile(t, fixture.work, "a.go", "package a\n\nconst A = 5\n")
	igit(t, fixture.work, "add", "a.go")
	igit(t, fixture.work, "commit", "--quiet", "--no-edit")
	if lane := igit(t, fixture.work, "log", "-1", "--format=%(trailers:key=Wb-Lane,valueonly)"); lane != "lane-2@"+secondSHA {
		t.Fatalf("the resolution lost its trailers: %q", lane)
	}
	resumed := mustIntegration(t, LandSuccess)(AddToBatch(ctx, options))
	states := []string{resumed.Lanes[0].State, resumed.Lanes[1].State, resumed.Lanes[2].State}
	if strings.Join(states, ",") != "already-merged,already-merged,merged" {
		t.Fatalf("states = %v", states)
	}
	// The resolved merge is not held to the conflict-free merge tree: the
	// pinless merge pushes all three.
	pushed := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options()))
	if !pushed.Pushed || igit(t, fixture.origin, "rev-parse", "public-demo") != resumed.Head {
		t.Fatalf("pushed = %+v", pushed)
	}
}

func TestE2EIntegrationMergeFailedCheckPushesNothing(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	pin, _ := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	fixture.report = quality.VerificationReport{Status: quality.StatusFailed, Results: []quality.VerificationEntry{{Check: quality.CheckTest, Status: quality.StatusFailed, Detail: "boom"}}}
	options := fixture.options(pin)
	options.Checks = []quality.Check{quality.CheckTest}
	result := mustIntegration(t, LandFindings)(MergeIntegration(context.Background(), options))
	if result.RefusalCode != IntegrationRefusalCheckFailed || result.Pushed || igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(IntegrationText(result), "check test failed: boom") {
		t.Fatalf("text = %s", IntegrationText(result))
	}
}

func TestE2EIntegrationMergeNeverForcePushesOverAMovedBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	pin, _ := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	mustIntegration(t, LandSuccess)(AddToBatch(ctx, fixture.options(pin)))
	moved := fixture.advance("public-demo", "z.go", "package a\n")
	// The pushed-without-pins path pushes what add merged; origin moved first.
	options := fixture.options()
	options.verify = func(context.Context, string, string, []quality.Check, time.Duration) quality.VerificationReport {
		return passedChecks()
	}
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	result, err := MergeIntegration(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	// HEAD no longer contains origin/public-demo, so the worktree is refused
	// before any push.
	if result.RefusalCode != BatchRefusalWorktree {
		t.Fatalf("result = %+v", result)
	}
	if want := checkoutmarker.StartCommandFor("acme/app") + " --base public-demo"; !strings.Contains(result.Reason, want) {
		t.Fatalf("reason %q does not carry the complete start command %q", result.Reason, want)
	}
	if igit(t, fixture.origin, "rev-parse", "public-demo") != moved {
		t.Fatal("origin was overwritten")
	}
	// A push race after the check: origin moves while the checks run.
	race := newIntegrationFixture(t)
	racePin, _ := race.lane(race.base, "b.go", "package a\n", "reviewer")
	raceOptions := race.options(racePin)
	raceOptions.verify = func(context.Context, string, string, []quality.Check, time.Duration) quality.VerificationReport {
		race.advance("public-demo", "z.go", "package a\n")
		return passedChecks()
	}
	raced := mustIntegration(t, LandRefused)(MergeIntegration(ctx, raceOptions))
	if raced.RefusalCode != IntegrationRefusalMoved || raced.Pushed {
		t.Fatalf("raced = %+v", raced)
	}
}

func TestE2EIntegrationMergeWithNothingNewRunsNoCheck(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	result := mustIntegration(t, LandSuccess)(MergeIntegration(context.Background(), fixture.options()))
	if result.Pushed || result.Changed || fixture.verified != 0 || !strings.Contains(result.Reason, "nothing to check or push") {
		t.Fatalf("result = %+v verified = %d", result, fixture.verified)
	}
}

func TestE2EIntegrationRefusesAnUnusableWorktree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	pin, _ := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	for name, mutate := range map[string]func(*IntegrationOptions){
		"no worktree": func(o *IntegrationOptions) { o.Worktree = "" },
		"not managed": func(o *IntegrationOptions) {
			o.checkout = func(string) (string, error) { return "", errors.New("no manifest") }
		},
		"other repository": func(o *IntegrationOptions) { o.checkout = func(string) (string, error) { return "acme/other", nil } },
		"not a checkout":   func(o *IntegrationOptions) { o.Worktree = t.TempDir() },
		"missing branch":   func(o *IntegrationOptions) { o.Integration = "nowhere" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, verb := range []func(context.Context, IntegrationOptions) (IntegrationResult, error){AddToBatch, MergeIntegration} {
				options := fixture.options(pin)
				mutate(&options)
				if refused := mustIntegration(t, LandRefused)(verb(ctx, options)); refused.RefusalCode != BatchRefusalWorktree {
					t.Fatalf("refusal = %s (%s)", refused.RefusalCode, refused.Reason)
				}
			}
		})
	}
	dirty := newIntegrationFixture(t)
	writeIntegrationFile(t, dirty.work, "dirty.go", "package a\n")
	if refused := mustIntegration(t, LandRefused)(MergeIntegration(ctx, dirty.options())); !strings.Contains(refused.Reason, "uncommitted") {
		t.Fatalf("dirty: %q", refused.Reason)
	}
}

func TestE2EIntegrationGHReportsAFailedCall(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := integrationGH(ctx, "api", "repos/acme/app/comments/1"); err == nil {
		t.Fatal("a cancelled gh call succeeded")
	}
}

type failingIntegrationRunner struct {
	runner.Runner
	failAt int
	calls  *int
}

func (failing failingIntegrationRunner) Run(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
	*failing.calls++
	if *failing.calls == failing.failAt {
		return runner.Result{ExitCode: 128, Stderr: "injected"}, errors.New("injected failure")
	}
	return failing.Runner.Run(ctx, dir, name, args...)
}

// RunOpts counts and fails like Run: the exit-status calls (git.test,
// git.mutate, git.push) go through RunOpts with stdout discarded, and each
// of them must be failed in turn too.
func (failing failingIntegrationRunner) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	*failing.calls++
	if *failing.calls == failing.failAt {
		return runner.Result{ExitCode: 128, Stderr: "injected"}, errors.New("injected failure")
	}
	return failing.Runner.RunOpts(ctx, dir, opts, name, args...)
}

// TestE2EIntegrationEveryGitOrGitHubFailureIsReportedNotSwallowed fails each
// git and GitHub call of a conflict, a rerun and a push in turn, and requires
// every failure to surface as an error or a refusal, never as success.
func TestE2EIntegrationEveryGitOrGitHubFailureIsReportedNotSwallowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	journey := func(fixture *integrationFixture) []func(IntegrationOptions) (IntegrationResult, error) {
		first, _ := fixture.lane(fixture.base, "a.go", "package a\n\nconst A = 2\n", "reviewer")
		second, _ := fixture.lane(fixture.base, "a.go", "package a\n\nconst A = 3\n", "reviewer")
		third, _ := fixture.lane(fixture.base, "d.go", "package a\n", "reviewer")
		return []func(IntegrationOptions) (IntegrationResult, error){
			func(o IntegrationOptions) (IntegrationResult, error) {
				o.Pins = []string{first, second}
				return AddToBatch(ctx, o)
			},
			func(o IntegrationOptions) (IntegrationResult, error) {
				writeIntegrationFile(fixture.t, fixture.work, "a.go", "package a\n\nconst A = 5\n")
				igit(fixture.t, fixture.work, "commit", "--quiet", "-a", "--no-edit")
				o.Pins = []string{first, second, third}
				return MergeIntegration(ctx, o)
			},
			func(o IntegrationOptions) (IntegrationResult, error) {
				return MergeIntegration(ctx, o)
			},
		}
	}
	for stepIndex := 0; stepIndex < 3; stepIndex++ {
		for _, failing := range []string{"git", "GitHub"} {
			for failAt := 1; ; failAt++ {
				fixture := newIntegrationFixture(t)
				steps := journey(fixture)
				options := fixture.options()
				for i := 0; i < stepIndex; i++ {
					if _, err := steps[i](options); err != nil {
						t.Fatalf("setup step %d: %v", i, err)
					}
				}
				calls := 0
				if failing == "GitHub" {
					fixture.gh.calls, fixture.gh.failAt = 0, failAt
				} else {
					options.run = failingIntegrationRunner{Runner: runner.New(), failAt: failAt, calls: &calls}
				}
				result, err := steps[stepIndex](options)
				reached := (failing == "git" && calls >= failAt) || (failing == "GitHub" && fixture.gh.calls >= failAt)
				if !reached {
					break
				}
				if err == nil && result.Outcome == LandSuccess {
					t.Errorf("step %d: %s failure at call %d was swallowed: %+v", stepIndex, failing, failAt, result)
				}
			}
		}
	}
}

// TestE2EIntegrationMergeRefusesUnrecordedAndAlteredLocalMerges is Astra B5
// and B6: a hand-made recorded merge naming a lane no Work Log records, and
// one that dropped a conflict-free lane with -s ours, are refused before any
// check runs or anything is pushed.
func TestE2EIntegrationMergeRefusesUnrecordedAndAlteredLocalMerges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		strategy []string
		recorded bool
		want     string
	}{
		{name: "unrecorded", recorded: false, want: BatchRefusalLaneUnrecorded},
		{name: "ours", strategy: []string{"-s", "ours"}, recorded: true, want: BatchRefusalMergeTreeMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := newIntegrationFixture(t)
			pin, sha := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
			_, review, _ := strings.Cut(pin, "=")
			comment := fixture.gh.comments[101]
			// Merged as a lane, so only a recorded cut may be staged.
			lane := LaneMerge{Branch: "lane/t/1", SHA: sha, Review: review, ReviewDigest: ReviewDigest(comment.Body), Reviewer: "opus@codex@reviewer"}
			trailers := laneTrailers(lane, ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"})
			igit(t, fixture.work, "fetch", "--quiet", "origin")
			igit(t, fixture.work, append(append([]string{"merge", "--quiet", "--no-ff"}, tc.strategy...), "-m", "Merge lane/t/1", "-m", trailers, sha)...)
			options := fixture.options()
			options.laneCut = func(string, string, string, string) (bool, error) { return tc.recorded, nil }
			refused := mustIntegration(t, LandRefused)(MergeIntegration(context.Background(), options))
			if refused.RefusalCode != tc.want || fixture.verified != 0 || refused.Pushed || igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
				t.Fatalf("refused = %+v", refused)
			}
		})
	}
}

// TestE2EIntegrationMergeGatesAHandMadeRecordedMerge is Opus M3: a merge made
// by hand with valid Wb-Lane trailers, whose review says land=no, is refused
// before any check runs or anything is pushed.
func TestE2EIntegrationMergeGatesAHandMadeRecordedMerge(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	pin, sha := fixture.lane(fixture.base, "b.go", "package a\n", "reviewer")
	comment := fixture.gh.comments[101]
	comment.Body = strings.Replace(comment.Body, "land=yes", "land=no", 1)
	fixture.gh.comments[101] = comment
	_, review, _ := strings.Cut(pin, "=")
	lane := LaneMerge{Branch: "lane-1", SHA: sha, Review: review, ReviewDigest: ReviewDigest(comment.Body), Reviewer: "opus@codex@reviewer"}
	trailers := laneTrailers(lane, ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"})
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	igit(t, fixture.work, "merge", "--quiet", "--no-ff", "-m", "Merge lane-1", "-m", trailers, sha)
	before := igit(t, fixture.origin, "rev-parse", "refs/heads/public-demo")
	refused := mustIntegration(t, LandRefused)(MergeIntegration(context.Background(), fixture.options()))
	if refused.RefusalCode != BatchRefusalSourceNotLandable || len(refused.Refusals) != 1 || fixture.verified != 0 || refused.Pushed {
		t.Fatalf("refused = %+v", refused)
	}
	if after := igit(t, fixture.origin, "rev-parse", "refs/heads/public-demo"); after != before {
		t.Fatalf("the gated merge was pushed: %s -> %s", before, after)
	}
}

// namedLane pushes branch off base changing file and reviews it; it returns
// the pin.
func (fixture *integrationFixture) namedLane(branch, file string) string {
	t := fixture.t
	fixture.nextLane++
	dir := filepath.Join(t.TempDir(), "lane")
	igit(t, filepath.Dir(dir), "clone", "--quiet", fixture.origin, dir)
	igit(t, dir, "switch", "--quiet", "--detach", fixture.base)
	writeIntegrationFile(t, dir, file, "package a\n")
	igit(t, dir, "add", "-A")
	igit(t, dir, "commit", "--quiet", "-m", branch)
	igit(t, dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	sha := igit(t, dir, "rev-parse", "HEAD")
	fixture.recorded[branch+"@"+sha] = true
	id := int64(100 + fixture.nextLane)
	fixture.gh.comments[id] = CommitComment{CommitID: sha, Body: fmt.Sprintf("**Review by opus@codex@reviewer**\n\nLGTM\n\nVERDICT: blockers=0 majors=0 minors=0 land=yes\nReviewed-Head: %s\n", sha)}
	return pinFor(branch, sha, id)
}

// Astra M21: a later lane of the task cut while the checks ran supersedes the
// lane being merged, so nothing is pushed; a supersession read that fails
// pushes nothing either.
func TestE2EIntegrationMergeRechecksSupersessionBeforeItPushes(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	options := fixture.options(fixture.namedLane("lane/t/1", "b.go"))
	options.verify = func(context.Context, string, string, []quality.Check, time.Duration) quality.VerificationReport {
		igit(t, fixture.work, "push", "--quiet", "origin", fixture.base+":refs/heads/lane/t/2")
		return passedChecks()
	}
	refused := mustIntegration(t, LandRefused)(MergeIntegration(context.Background(), options))
	if refused.RefusalCode != IntegrationRefusalLaneSuperseded || refused.Pushed || !strings.Contains(refused.Reason, "superseded by lane/t/2") || !strings.Contains(refused.Reason, "nothing was pushed") {
		t.Fatalf("refused = %+v", refused)
	}
	if igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
		t.Fatal("a superseded lane was pushed")
	}

	unread := newIntegrationFixture(t)
	options = unread.options(unread.namedLane("lane/u/1", "b.go"))
	options.verify = func(context.Context, string, string, []quality.Check, time.Duration) quality.VerificationReport {
		if err := os.Rename(unread.origin, unread.origin+".gone"); err != nil {
			t.Error(err)
		}
		return passedChecks()
	}
	if result, err := MergeIntegration(context.Background(), options); err == nil || result.Pushed {
		t.Fatalf("an unreadable supersession check: result %+v err %v", result, err)
	}
}

// Astra M21 (pinless route): a lane staged by an earlier `wb pr batch add`
// passes the merge's first inspection; when a later lane of its task is
// published during the checks, the final recheck refuses, and nothing is
// pushed. Without that later lane the same run publishes the staged merge.
func TestE2EIntegrationMergeRechecksAStagedLaneBeforeAPinlessPush(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{true, false} {
		fixture := newIntegrationFixture(t)
		mustIntegration(t, LandSuccess)(AddToBatch(context.Background(), fixture.options(fixture.namedLane("lane/s/1", "b.go"))))
		options := fixture.options()
		options.verify = func(context.Context, string, string, []quality.Check, time.Duration) quality.VerificationReport {
			if superseded {
				igit(t, fixture.work, "push", "--quiet", "origin", fixture.base+":refs/heads/lane/s/2")
			}
			return passedChecks()
		}
		result, err := MergeIntegration(context.Background(), options)
		if err != nil {
			t.Fatal(err)
		}
		if !superseded {
			if result.Outcome != LandSuccess || !result.Pushed {
				t.Fatalf("the staged lane was not published: %+v", result)
			}
			continue
		}
		if result.Outcome != LandRefused || result.RefusalCode != IntegrationRefusalLaneSuperseded || result.Pushed ||
			!strings.Contains(result.Reason, "superseded by lane/s/2") || !strings.Contains(result.Reason, "nothing was pushed") {
			t.Fatalf("refused = %+v", result)
		}
		if igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
			t.Fatal("a superseded staged lane was pushed")
		}
	}
}

// laneCommit is one reviewed commit cutFrom pushed.
type laneCommit struct {
	pin, sha string
	id       int64
}

// cutFrom pushes branch as one commit on from changing file, its message
// carrying the Wb-Lane-Cut trailer wb lane cut writes, and reviews it.
func (fixture *integrationFixture) cutFrom(branch, from, file string) laneCommit {
	t := fixture.t
	fixture.nextLane++
	dir := filepath.Join(t.TempDir(), "cut")
	igit(t, filepath.Dir(dir), "clone", "--quiet", fixture.origin, dir)
	igit(t, dir, "switch", "--quiet", "--detach", from)
	writeIntegrationFile(t, dir, file, "package a\n")
	igit(t, dir, "add", "-A")
	igit(t, dir, "commit", "--quiet", "-m", "cut "+branch, "-m", laneCutTrailer+" "+branch)
	igit(t, dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	sha := igit(t, dir, "rev-parse", "HEAD")
	fixture.recorded[branch+"@"+sha] = true
	id := int64(100 + fixture.nextLane)
	fixture.gh.comments[id] = CommitComment{CommitID: sha, Body: fmt.Sprintf("**Review by opus@codex@reviewer**\n\nLGTM\n\nVERDICT: blockers=0 majors=0 minors=0 land=yes\nReviewed-Head: %s\n", sha)}
	return laneCommit{pin: pinFor(branch, sha, id), sha: sha, id: id}
}

// stageByHand merges lane into the work checkout with the trailers WB writes,
// as an earlier invocation, or a merge that slipped past a check, would.
func (fixture *integrationFixture) stageByHand(branch string, lane laneCommit, merger string) {
	t := fixture.t
	_, review, _ := strings.Cut(lane.pin, "=")
	merge := LaneMerge{Branch: branch, SHA: lane.sha, Review: review, ReviewDigest: ReviewDigest(fixture.gh.comments[lane.id].Body), Reviewer: "opus@codex@reviewer"}
	trailers := laneTrailers(merge, ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: merger})
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	igit(t, fixture.work, "merge", "--quiet", "--no-ff", "-m", "Merge "+branch, "-m", trailers, lane.sha)
}

// Astra M21, reverse order: lane/t/2, cut from the integration branch before
// lane/t/1 merged into it, would bring back what its work branch removed
// since. Once lane/t/1 has merged it is refused, whichever was published
// first; cut again from the merged tip, the task's next lane enters.
func TestE2EIntegrationMergeRefusesALaneCutBeforeAnEarlierLaneMerged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	unsynced := func(t *testing.T, result IntegrationResult) {
		t.Helper()
		refusals := append(result.Refusals, BatchIssue{Code: result.RefusalCode, Reason: result.Reason})
		if result.Outcome != LandRefused || result.Pushed || !slices.ContainsFunc(refusals, func(issue BatchIssue) bool {
			return issue.Code == IntegrationRefusalLaneUnsynced && strings.Contains(issue.Reason, "lane/t/2 was cut before lane/t/1 merged") && strings.Contains(issue.Reason, "cut again")
		}) {
			t.Fatalf("result = %+v", result)
		}
	}

	// lane/t/1 merges and is published, then lane/t/2 arrives.
	fixture := newIntegrationFixture(t)
	mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(fixture.cutFrom("lane/t/1", fixture.base, "f.go").pin)))
	published := igit(t, fixture.origin, "rev-parse", "public-demo")
	stale := fixture.cutFrom("lane/t/2", fixture.base, "g.go")
	unsynced(t, mustIntegration(t, LandRefused)(MergeIntegration(ctx, fixture.options(stale.pin))))
	if igit(t, fixture.origin, "rev-parse", "public-demo") != published {
		t.Fatal("a lane cut before its task's merged lane was pushed")
	}
	mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(fixture.cutFrom("lane/t/3", published, "g.go").pin)))
	// Another task's lane cut from the base is not held to lane/t/1.
	mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(fixture.cutFrom("lane/u/2", fixture.base, "u.go").pin)))

	// lane/t/2 is published first, and lane/t/1's merge still reaches the
	// integration branch (the read-to-push window): lane/t/2 is refused,
	// pinned or staged.
	fixture = newIntegrationFixture(t)
	first := fixture.cutFrom("lane/t/1", fixture.base, "f.go")
	stale = fixture.cutFrom("lane/t/2", fixture.base, "g.go")
	fixture.stageByHand("lane/t/1", first, "operator")
	unsynced(t, mustIntegration(t, LandRefused)(MergeIntegration(ctx, fixture.options(stale.pin))))
	fixture.stageByHand("lane/t/2", stale, "operator")
	unsynced(t, mustIntegration(t, LandRefused)(MergeIntegration(ctx, fixture.options())))
	if igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
		t.Fatal("a staged lane cut before its task's merged lane was pushed")
	}
}

// Astra M24: a cut pinned under another branch name is judged as the lane
// its own Wb-Lane-Cut trailer names, so an alias cannot carry a superseded
// lane past the refusal.
func TestE2EIntegrationMergeJudgesAnAliasedCutAsItsLane(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	cut := fixture.cutFrom("lane/t/1", fixture.base, "b.go")
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	igit(t, fixture.work, "push", "--quiet", "origin", cut.sha+":refs/heads/alias")
	fixture.cutFrom("lane/t/2", fixture.base, "c.go")
	refused := mustIntegration(t, LandRefused)(MergeIntegration(context.Background(), fixture.options(pinFor("alias", cut.sha, cut.id))))
	if refused.RefusalCode != IntegrationRefusalLaneSuperseded || !strings.Contains(refused.Reason+fmt.Sprint(refused.Refusals), "lane/t/1 is superseded by lane/t/2") || refused.Pushed {
		t.Fatalf("refused = %+v", refused)
	}

	// The cut's task is its author under the alias too.
	fixture = newIntegrationFixture(t)
	cut = fixture.cutFrom("lane/v/1", fixture.base, "b.go")
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	igit(t, fixture.work, "push", "--quiet", "origin", cut.sha+":refs/heads/alias")
	options := fixture.options(pinFor("alias", cut.sha, cut.id))
	options.laneSession = func(_, _, branch string) string {
		if branch == "lane/v/1" {
			return "reviewer"
		}
		return ""
	}
	if refused := mustIntegration(t, LandRefused)(MergeIntegration(context.Background(), options)); refused.RefusalCode != BatchRefusalSourceSelfReview {
		t.Fatalf("a self-reviewed cut passed under an alias: %+v", refused)
	}
}

// Opus m1: a newer lane merged into the integration branch and then deleted
// from origin still supersedes an older lane of its task.
func TestE2EIntegrationMergeRefusesAnOlderLaneAfterANewerMergedAndDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(fixture.namedLane("lane/t/2", "b.go"))))
	older := fixture.namedLane("lane/t/1", "c.go")
	igit(t, fixture.work, "push", "--quiet", "origin", ":refs/heads/lane/t/2")
	published := igit(t, fixture.origin, "rev-parse", "public-demo")
	refused := mustIntegration(t, LandRefused)(MergeIntegration(ctx, fixture.options(older)))
	if refused.RefusalCode != IntegrationRefusalLaneSuperseded || refused.Pushed || !strings.Contains(refused.Reason+fmt.Sprint(refused.Refusals), "lane/t/1 is superseded by lane/t/2") {
		t.Fatalf("refused = %+v", refused)
	}
	if igit(t, fixture.origin, "rev-parse", "public-demo") != published {
		t.Fatal("an older lane was pushed after a newer one merged")
	}
}

// Astra M25: a staged merge publishes only while its review still binds as
// promotion will judge it. A review edited after staging, SHA and verdict
// unchanged, and a review by the merge's own merger are refused by a pinless
// merge, with nothing pushed.
func TestE2EIntegrationMergeRefusesAStagedMergeWhoseReviewNoLongerBinds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refused := func(t *testing.T, fixture *integrationFixture) {
		t.Helper()
		result := mustIntegration(t, LandRefused)(MergeIntegration(ctx, fixture.options()))
		if result.RefusalCode != BatchRefusalSourceUnreviewed || result.Pushed || !strings.Contains(fmt.Sprint(result.Refusals), "Wb-Review-Digest") {
			t.Fatalf("result = %+v", result)
		}
		if igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
			t.Fatal("a staged merge whose review no longer binds was pushed")
		}
	}

	edited := newIntegrationFixture(t)
	lane := edited.cutFrom("lane/t/1", edited.base, "b.go")
	mustIntegration(t, LandSuccess)(AddToBatch(ctx, edited.options(lane.pin)))
	comment := edited.gh.comments[lane.id]
	comment.Body = strings.Replace(comment.Body, "LGTM", "LGTM, on reflection", 1)
	edited.gh.comments[lane.id] = comment
	refused(t, edited)

	self := newIntegrationFixture(t)
	lane = self.cutFrom("lane/t/1", self.base, "b.go")
	self.stageByHand("lane/t/1", lane, "reviewer")
	refused(t, self)
}

// refusedWithNothingPushed asserts a refusal under code naming want, with
// nothing pushed to the integration branch.
func (fixture *integrationFixture) refusedWithNothingPushed(result IntegrationResult, err error, code, want string) {
	t := fixture.t
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.Pushed || result.RefusalCode != code || !strings.Contains(result.Reason+fmt.Sprint(result.Refusals), want) {
		t.Fatalf("result = %+v", result)
	}
	if igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
		t.Fatal("a refused lane was pushed")
	}
}

// Astra M29: lane/t/1 reached main through another integration branch while
// lane/t/2 was cut from this one, which lacked it. Merging lane/t/2 and then
// refreshing from main brings lane/t/1 in through the refresh's second
// parent; the one ordering rule, run on the complete candidate, refuses.
func TestE2EIntegrationMergeRefusesACutWhoseEarlierSiblingArrivesByRefresh(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	first := fixture.cutFrom("lane/t/1", fixture.base, "f.go")
	second := fixture.cutFrom("lane/t/2", fixture.base, "g.go")
	promoted := filepath.Join(t.TempDir(), "promoted")
	igit(t, filepath.Dir(promoted), "clone", "--quiet", "--branch", "main", fixture.origin, promoted)
	igit(t, promoted, "merge", "--quiet", "--no-ff", "--no-edit", first.sha)
	igit(t, promoted, "push", "--quiet", "origin", "HEAD:main")
	result, err := MergeIntegration(context.Background(), fixture.options(second.pin))
	fixture.refusedWithNothingPushed(result, err, IntegrationRefusalLaneUnsynced, "lane/t/2 was cut before lane/t/1 merged")
	if result.Refreshed == "" {
		t.Fatalf("the candidate was not refreshed from main: %+v", result)
	}
}

// Astra M30: lane/t/2 is staged by wb pr batch add and its origin ref
// deleted, its Work Log record kept; lane/t/1, pinned in the same checkout,
// is superseded by the staged lane/t/2, and nothing is pushed.
func TestE2EIntegrationMergeRefusesAnOlderCutAfterANewerStagedOneLostItsRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	newer := fixture.cutFrom("lane/t/2", fixture.base, "g.go")
	mustIntegration(t, LandSuccess)(AddToBatch(ctx, fixture.options(newer.pin)))
	older := fixture.cutFrom("lane/t/1", fixture.base, "f.go")
	igit(t, fixture.work, "push", "--quiet", "origin", ":refs/heads/lane/t/2")
	result, err := MergeIntegration(ctx, fixture.options(older.pin))
	fixture.refusedWithNothingPushed(result, err, IntegrationRefusalLaneSuperseded, "lane/t/1 is superseded by lane/t/2")
}

// Astra M28: an ordinary reviewed branch, which no Work Log records as a
// cut, resumes after its merge conflicted and publishes after wb pr batch
// add, as on main; so does a real cut staged under an alias.
func TestE2EIntegrationMergeResumesOrdinaryAndAliasedLanes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Conflict, resolve with --no-edit, rerun the same pins: an ordinary
	// branch, and a cut this machine's Work Log does not record (cut
	// elsewhere), each already merged through its recorded merge.
	conflicted := newIntegrationFixture(t)
	first, _ := conflicted.lane(conflicted.base, "a.go", "package a\n\nconst A = 2\n", "reviewer")
	cut := conflicted.cutFrom("lane/t/1", conflicted.base, "a.go")
	delete(conflicted.recorded, "lane/t/1@"+cut.sha)
	options := conflicted.options(first, cut.pin)
	if stopped := mustIntegration(t, LandFindings)(MergeIntegration(ctx, options)); stopped.RefusalCode != BatchRefusalConflict {
		t.Fatalf("stopped = %+v", stopped)
	}
	writeIntegrationFile(t, conflicted.work, "a.go", "package a\n\nconst A = 5\n")
	igit(t, conflicted.work, "add", "a.go")
	igit(t, conflicted.work, "commit", "--quiet", "--no-edit")
	resumed := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, options))
	if !resumed.Pushed || igit(t, conflicted.origin, "rev-parse", "public-demo") != resumed.Head {
		t.Fatalf("resumed = %+v", resumed)
	}

	// wb pr batch add, then the publication command it prints: an ordinary
	// branch, and a recorded cut pinned under an alias.
	for _, aliased := range []bool{false, true} {
		staged := newIntegrationFixture(t)
		pin, _ := staged.lane(staged.base, "b.go", "package a\n", "reviewer")
		if aliased {
			recorded := staged.cutFrom("lane/t/1", staged.base, "c.go")
			igit(t, staged.work, "fetch", "--quiet", "origin")
			igit(t, staged.work, "push", "--quiet", "origin", recorded.sha+":refs/heads/alias")
			pin = pinFor("alias", recorded.sha, recorded.id)
		}
		mustIntegration(t, LandSuccess)(AddToBatch(ctx, staged.options(pin)))
		published := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, staged.options()))
		if !published.Pushed || igit(t, staged.origin, "rev-parse", "public-demo") != published.Head {
			t.Fatalf("aliased %v: published = %+v", aliased, published)
		}
	}
}

// Opus lcc2 minor: a cut's subject is the author's first commit subject, so
// a Wb-Lane-Cut: line there is not its identity; only the trailer block is.
// A task-t cut whose subject names lane/other/99 merges as lane/t/1 alone,
// and task other still integrates afterwards. A lane branch whose trailer
// names another lane, or a commit with two cut trailers, is an error.
func TestE2ECraftedSubjectNamesNoOtherTasksLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	commit := func(branch string, messages ...string) (string, int64) {
		dir := filepath.Join(t.TempDir(), "cut")
		igit(t, filepath.Dir(dir), "clone", "--quiet", fixture.origin, dir)
		igit(t, dir, "switch", "--quiet", "--detach", fixture.base)
		writeIntegrationFile(t, dir, strings.ReplaceAll(branch, "/", "-")+".go", "package a\n")
		igit(t, dir, "add", "-A")
		args := []string{"commit", "--quiet"}
		for _, message := range messages {
			args = append(args, "-m", message)
		}
		igit(t, dir, args...)
		igit(t, dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
		sha := igit(t, dir, "rev-parse", "HEAD")
		fixture.nextLane++
		id := int64(100 + fixture.nextLane)
		fixture.gh.comments[id] = CommitComment{CommitID: sha, Body: fmt.Sprintf("**Review by opus@codex@reviewer**\n\nLGTM\n\nVERDICT: blockers=0 majors=0 minors=0 land=yes\nReviewed-Head: %s\n", sha)}
		return sha, id
	}
	sha, id := commit("lane/t/1", laneCutTrailer+" lane/other/99", "Cut from work branch t.", laneCutTrailer+" lane/t/1")
	git := batchGit{run: runner.New(), dir: fixture.work}
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	if names, err := laneNames(ctx, git, "lane/t/1", sha); err != nil || strings.Join(names, ",") != "lane/t/1" {
		t.Fatalf("names = %v (%v)", names, err)
	}
	mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(pinFor("lane/t/1", sha, id))))
	published := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(fixture.namedLane("lane/other/1", "o.go"))))
	if !published.Pushed {
		t.Fatalf("task other could not integrate: %+v", published)
	}

	mismatched, _ := commit("lane/t/2", "cut", laneCutTrailer+" lane/t/1")
	twice, _ := commit("alias", "cut", laneCutTrailer+" lane/t/3\n"+laneCutTrailer+" lane/t/4")
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	emptyDuplicate, _ := commit("alias-empty", "cut", laneCutTrailer+" lane/t/3\n"+laneCutTrailer)
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	for branch, sha := range map[string]string{"lane/t/2": mismatched, "alias": twice, "alias-empty": emptyDuplicate} {
		if names, err := laneNames(ctx, git, branch, sha); err == nil {
			t.Errorf("%s: names %v, want an error", branch, names)
		}
	}

	// A Wb-Lane line outside a merge's trailer block names no merged lane.
	merged, mergedID := commit("lane/other/5", "lane/other/5")
	igit(t, fixture.work, "fetch", "--quiet", "origin")
	trailers := laneTrailers(LaneMerge{Branch: "lane/other/9", SHA: merged, Review: fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-%d", merged, mergedID),
		ReviewDigest: "digest", Reviewer: "opus@codex@reviewer"}, ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"})
	for _, last := range []bool{false, true} {
		igit(t, fixture.work, "reset", "--quiet", "--hard", published.Head)
		messages := []string{"merge", "--quiet", "--no-ff", "-m", "Merge", "-m", trailers, "-m", "a closing paragraph that is no trailer", merged}
		if last {
			messages = []string{"merge", "--quiet", "--no-ff", "-m", "Merge", "-m", trailers, merged}
		}
		igit(t, fixture.work, append([]string{"-c", "core.editor=true"}, messages...)...)
		reached, err := lanesReachable(ctx, git, "other", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		if found := slices.ContainsFunc(reached, func(lane reachedLane) bool { return lane.name == "lane/other/9" }); found != last {
			t.Errorf("trailer block last %v: lane/other/9 found %v in %+v", last, found, reached)
		}
	}
	// A repository configured with another trailer separator hides neither
	// lookup.
	igit(t, fixture.work, "config", "trailer.separators", "=")
	if names, err := laneNames(ctx, git, "alias", sha); err != nil || strings.Join(names, ",") != "lane/t/1" {
		t.Errorf("with trailer.separators '=': names %v (%v)", names, err)
	}
	if reached, err := lanesReachable(ctx, git, "other", "HEAD"); err != nil || !slices.ContainsFunc(reached, func(lane reachedLane) bool { return lane.name == "lane/other/9" }) {
		t.Errorf("with trailer.separators '=': reached %+v (%v)", reached, err)
	}
}

// Astra M28 with the production recorded-cut lookup (worktrees.RecordedLaneCut)
// over an empty temporary home: an ordinary branch resumes after a resolved
// conflict and publishes after wb pr batch add, needing no record, while a
// staged cut no Work Log records is refused.
//
//nolint:paralleltest // pins HOME and WB_PROJECTS_ROOT with t.Setenv so the production lookup reads only an empty temporary home.
func TestE2EIntegrationMergeWithTheProductionRecordedCutLookup(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WB_PROJECTS_ROOT", root)
	ctx := context.Background()
	production := func(fixture *integrationFixture, pins ...string) IntegrationOptions {
		options := fixture.options(pins...)
		options.laneCut, options.ProjectsRoot = nil, root
		return options
	}

	conflicted := newIntegrationFixture(t)
	first, _ := conflicted.lane(conflicted.base, "a.go", "package a\n\nconst A = 2\n", "reviewer")
	second, _ := conflicted.lane(conflicted.base, "a.go", "package a\n\nconst A = 3\n", "reviewer")
	if stopped := mustIntegration(t, LandFindings)(MergeIntegration(ctx, production(conflicted, first, second))); stopped.RefusalCode != BatchRefusalConflict {
		t.Fatalf("stopped = %+v", stopped)
	}
	writeIntegrationFile(t, conflicted.work, "a.go", "package a\n\nconst A = 5\n")
	igit(t, conflicted.work, "add", "a.go")
	igit(t, conflicted.work, "commit", "--quiet", "--no-edit")
	if resumed := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, production(conflicted, first, second))); !resumed.Pushed {
		t.Fatalf("resumed = %+v", resumed)
	}

	staged := newIntegrationFixture(t)
	pin, _ := staged.lane(staged.base, "b.go", "package a\n", "reviewer")
	mustIntegration(t, LandSuccess)(AddToBatch(ctx, production(staged, pin)))
	if published := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, production(staged))); !published.Pushed {
		t.Fatalf("published = %+v", published)
	}

	unrecorded := newIntegrationFixture(t)
	cut := unrecorded.cutFrom("lane/t/1", unrecorded.base, "b.go")
	unrecorded.stageByHand("lane/t/1", cut, "operator")
	refused := mustIntegration(t, LandRefused)(MergeIntegration(ctx, production(unrecorded)))
	if refused.RefusalCode != BatchRefusalLaneUnrecorded || refused.Pushed || unrecorded.verified != 0 {
		t.Fatalf("refused = %+v", refused)
	}
	// The correction names the real positional pin, and running it publishes.
	_, review, _ := strings.Cut(cut.pin, "=")
	pin = "lane/t/1@" + cut.sha + "=" + review
	if !strings.HasPrefix(refused.Command, "wb integration merge acme/app public-demo --worktree ") || !strings.HasSuffix(refused.Command, " "+shellSingleQuote(pin)) ||
		!strings.Contains(fmt.Sprint(refused.Refusals), shellSingleQuote(pin)) {
		t.Fatalf("correction = %s (%+v)", refused.Command, refused.Refusals)
	}
	if published := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, production(unrecorded, pin))); !published.Pushed {
		t.Fatalf("the printed pin did not publish: %+v", published)
	}
}

// Astra M31: with --to naming a branch other than origin's default, a lane
// merged into the default and deleted from origin still supersedes an older
// lane of its task, and nothing is pushed.
func TestE2EIntegrationMergeToAnotherTargetCountsTheDefaultBranchsLanes(t *testing.T) {
	t.Parallel()
	prepare := func() (*integrationFixture, IntegrationOptions) {
		fixture := newIntegrationFixture(t)
		older := fixture.cutFrom("lane/t/1", fixture.base, "f.go")
		newer := fixture.cutFrom("lane/t/2", fixture.base, "g.go")
		promoted := filepath.Join(t.TempDir(), "promoted")
		igit(t, filepath.Dir(promoted), "clone", "--quiet", "--branch", "main", fixture.origin, promoted)
		igit(t, promoted, "merge", "--quiet", "--no-ff", "--no-edit", newer.sha)
		igit(t, promoted, "push", "--quiet", "origin", "HEAD:main", fixture.base+":refs/heads/release", ":refs/heads/lane/t/2")
		options := fixture.options(older.pin)
		options.To = "release"
		return fixture, options
	}
	fixture, options := prepare()
	result, err := MergeIntegration(context.Background(), options)
	fixture.refusedWithNothingPushed(result, err, IntegrationRefusalLaneSuperseded, "lane/t/1 is superseded by lane/t/2")
	// A failing read of the default branch, or of its cuts, pushes nothing.
	for _, failure := range []string{"ls-remote --symref origin HEAD", "^Wb-Lane refs/remotes/origin/main --"} {
		fixture, options := prepare()
		options.run = failOn(failure, 0)
		if result, err := MergeIntegration(context.Background(), options); err == nil || result.Pushed || igit(t, fixture.origin, "rev-parse", "public-demo") != fixture.base {
			t.Errorf("a failing %q: %+v %v", failure, result, err)
		}
	}
}

// Astra M33: lane/t/1 reached main and its ref was deleted, so a later cut
// of the task was numbered 1 again; the refresh that brings both together is
// refused, and nothing is pushed.
func TestE2EIntegrationMergeRefusesTwoCutsUnderOneLaneNumber(t *testing.T) {
	t.Parallel()
	fixture := newIntegrationFixture(t)
	first := fixture.cutFrom("lane/t/1", fixture.base, "f.go")
	promoted := filepath.Join(t.TempDir(), "promoted")
	igit(t, filepath.Dir(promoted), "clone", "--quiet", "--branch", "main", fixture.origin, promoted)
	igit(t, promoted, "merge", "--quiet", "--no-ff", "--no-edit", first.sha)
	igit(t, promoted, "push", "--quiet", "origin", "HEAD:main", ":refs/heads/lane/t/1")
	reused := fixture.cutFrom("lane/t/1", fixture.base, "g.go")
	result, err := MergeIntegration(context.Background(), fixture.options(reused.pin))
	fixture.refusedWithNothingPushed(result, err, IntegrationRefusalLaneUnsynced, "lane/t/1 names two cuts")
}

// Astra M36: the correction for staged cuts no Work Log here records is this
// invocation again -- its --to and its pins -- with every missing pin added.
// Run as printed, it publishes against release, whose history differs from
// main's, and brings in nothing of main.
func TestE2EIntegrationMergeCorrectionKeepsTheTargetAndAddsEveryMissingPin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	igit(t, fixture.work, "push", "--quiet", "origin", fixture.base+":refs/heads/release")
	mainOnly := fixture.advance("main", "m.go", "package a\n")
	pins := map[string]string{}
	for _, branch := range []string{"lane/t/1", "lane/u/1"} {
		cut := fixture.cutFrom(branch, fixture.base, strings.ReplaceAll(branch, "/", "-")+".go")
		fixture.stageByHand(branch, cut, "operator")
		delete(fixture.recorded, branch+"@"+cut.sha)
		_, review, _ := strings.Cut(cut.pin, "=")
		pins[branch] = branch + "@" + cut.sha + "=" + review
	}
	existing, _ := fixture.lane(fixture.base, "h.go", "package a\n", "reviewer")
	options := fixture.options(existing)
	options.To = "release"
	refused := mustIntegration(t, LandRefused)(MergeIntegration(ctx, options))
	if refused.RefusalCode != BatchRefusalLaneUnrecorded || refused.Pushed || len(refused.Refusals) != 2 || fixture.verified != 0 {
		t.Fatalf("refused = %+v", refused)
	}
	rerun := "wb integration merge acme/app public-demo --worktree " + shellSingleQuote(fixture.work) + " --to " + shellSingleQuote("release") + " " + shellSingleQuote(existing)
	if !strings.HasPrefix(refused.Command, rerun) || !strings.Contains(refused.Command, " "+shellSingleQuote(pins["lane/t/1"])) || !strings.Contains(refused.Command, " "+shellSingleQuote(pins["lane/u/1"])) {
		t.Fatalf("correction = %s", refused.Command)
	}
	options.Pins = append(options.Pins, pins["lane/t/1"], pins["lane/u/1"])
	if published := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, options)); !published.Pushed {
		t.Fatalf("the printed correction did not publish: %+v", published)
	}
	head := igit(t, fixture.origin, "rev-parse", "public-demo")
	if exec.Command("git", "-C", fixture.origin, "merge-base", "--is-ancestor", mainOnly, head).Run() == nil {
		t.Fatal("the correction merged main into an integration branch bound for release")
	}
}

// Astra M37: a gate question git did not answer -- a merge-tree exit 1 whose
// output was cut short or that came after the run was stopped, an
// interrupted ancestry test behind "unsynced", a cut-short listing of the
// task's lanes on origin -- is an error, never a pass: nothing is checked or
// pushed. Each run then publishes once git answers.
func TestE2EIntegrationMergePushesNothingWhenAGateQuestionGoesUnanswered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	unanswered := func(fixture *integrationFixture, options IntegrationOptions, run unansweredGit) {
		t.Helper()
		before := igit(t, fixture.origin, "rev-parse", "public-demo")
		run.Runner = runner.New()
		faked := options
		faked.run = run
		if result, err := MergeIntegration(ctx, faked); err == nil || result.Pushed || fixture.verified != 0 || igit(t, fixture.origin, "rev-parse", "public-demo") != before {
			t.Errorf("unanswered %q: result %+v err %v", run.match, result, err)
		}
		if published := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, options)); !published.Pushed {
			t.Errorf("answered %q: %+v", run.match, published)
		}
	}
	conflicted := runner.Result{Stdout: strings.Repeat("a", 40) + "\nb.go\n", ExitCode: 1}
	for _, cause := range []error{runner.ErrOutputIncomplete, context.Canceled} {
		staged := newIntegrationFixture(t)
		mustIntegration(t, LandSuccess)(AddToBatch(ctx, staged.options(staged.cutFrom("lane/t/1", staged.base, "b.go").pin)))
		unanswered(staged, staged.options(), unansweredGit{match: "merge-tree", result: conflicted, err: exitedUnanswered(cause)})
	}
	for _, question := range []string{"ancestry", "origin lanes"} {
		fixture := newIntegrationFixture(t)
		first := fixture.cutFrom("lane/t/1", fixture.base, "f.go")
		mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(first.pin)))
		fixture.verified = 0
		second := fixture.cutFrom("lane/t/2", igit(t, fixture.origin, "rev-parse", "public-demo"), "g.go")
		run := unansweredGit{match: "merge-base --is-ancestor " + first.sha + " " + second.sha, result: runner.Result{ExitCode: 1}, err: exitedUnanswered(context.Canceled)}
		if question == "origin lanes" {
			run = unansweredGit{match: "ls-remote origin refs/heads/lane/t/", err: runner.ErrOutputIncomplete}
		}
		unanswered(fixture, fixture.options(second.pin), run)
	}
}

// Opus lcc5: a repository with merge.log=true would append a shortlog after
// the trailers WB writes, so neither git nor WB would find them in the
// trailer block. WB's lane and refresh merges pass --no-log, so each keeps
// its trailer block last.
func TestE2EIntegrationMergeKeepsItsTrailersLastUnderMergeLog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newIntegrationFixture(t)
	igit(t, fixture.work, "config", "merge.log", "true")
	fixture.advance("main", "m.go", "package a\n")
	cut := fixture.cutFrom("lane/t/1", fixture.base, "b.go")
	published := mustIntegration(t, LandSuccess)(MergeIntegration(ctx, fixture.options(cut.pin)))
	if published.Refreshed == "" {
		t.Fatalf("no refresh merge: %+v", published)
	}
	for key, want := range map[string]string{trailerLane: "lane/t/1@" + cut.sha, trailerRefresh: "main@"} {
		found := false
		for _, merge := range strings.Fields(igit(t, fixture.work, "log", "--first-parent", "--merges", "--format=%H", published.Head)) {
			for _, value := range trailerValues(igit(t, fixture.work, "log", "-1", "--format=%B", merge)+"\n", key) {
				found = found || strings.HasPrefix(value, want)
			}
		}
		if !found {
			t.Errorf("no merge's trailer block carries %s: %s", key, want)
		}
	}
}
