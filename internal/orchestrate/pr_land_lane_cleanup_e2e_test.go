//go:build e2e

package orchestrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// laneCleanupFixture is a promotion pull request plus one WB task whose work
// branch was cut into a lane of the promotion's integration branch.
type laneCleanupFixture struct {
	*landFixture
	opts     PullRequestLandOptions
	worktree string
	branch   string
	cut      LaneCutResult
}

func newLaneCleanupFixture(t *testing.T) *laneCleanupFixture {
	t.Helper()
	land, opts := landPromotionFixture(t)
	opts.Keep = false
	// Lane cleanup binds origin to the task's repository: name it by a path
	// ending in acme/app.git.
	named := filepath.Join(land.root, "named", "acme", "app.git")
	if err := os.MkdirAll(filepath.Dir(named), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(land.remote, named); err != nil {
		t.Fatal(err)
	}
	runEngineGit(t, land.canonical, "remote", "set-url", "origin", named)
	created, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{
		ProjectsRoot: land.projects, Operation: "lane-task", WorkLog: worktrees.WorkLogOptions{Model: "unknown"},
	})
	if err != nil || len(created) != 1 {
		t.Fatal(created, err)
	}
	fixture := &laneCleanupFixture{landFixture: land, opts: opts, worktree: created[0].WorktreeDir, branch: created[0].Branch}
	fixture.commit(t, "feature.txt", "feature\n")
	fixture.cut = fixture.cutLane(t)
	return fixture
}

func (fixture *laneCleanupFixture) commit(t *testing.T, name, content string) {
	t.Helper()
	writeEngineFile(t, filepath.Join(fixture.worktree, name), content)
	runEngineGit(t, fixture.worktree, "add", "-A")
	runEngineGit(t, fixture.worktree, "commit", "-m", "work: "+name)
	runEngineGit(t, fixture.worktree, "push", "--quiet", "origin", "HEAD:refs/heads/"+fixture.branch)
}

func (fixture *laneCleanupFixture) cutLane(t *testing.T) LaneCutResult {
	t.Helper()
	cut, err := CutLane(context.Background(), LaneCutOptions{ProjectsRoot: fixture.projects, Worktree: fixture.worktree, Integration: "public-demo"})
	if err != nil || cut.ExitCode() != 0 {
		t.Fatalf("cut = %+v err = %v", cut, err)
	}
	return cut
}

// integrate merges lane into public-demo with git's own merge (then resolve,
// when set, may amend it) and publishes it.
func (fixture *laneCleanupFixture) integrate(t *testing.T, lane string, resolve func()) {
	t.Helper()
	canonical := fixture.canonical
	runEngineGit(t, canonical, "fetch", "--quiet", "origin")
	runEngineGit(t, canonical, "checkout", "--quiet", "-B", "public-demo", "origin/public-demo")
	runEngineGit(t, canonical, "merge", "--quiet", "--no-ff", "--no-edit", lane)
	if resolve != nil {
		resolve()
	}
	runEngineGit(t, canonical, "push", "--quiet", "origin", "public-demo")
	fixture.writeState(t, "head", strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD")))
	runEngineGit(t, canonical, "checkout", "--quiet", "main")
}

// promote merges public-demo into main, publishes it and marks the pull
// request merged, as a landed promotion leaves them.
func (fixture *laneCleanupFixture) promote(t *testing.T) {
	t.Helper()
	runEngineGit(t, fixture.canonical, "fetch", "--quiet", "origin")
	runEngineGit(t, fixture.canonical, "merge", "--quiet", "--no-ff", "--no-edit", "origin/public-demo")
	runEngineGit(t, fixture.canonical, "push", "--quiet", "origin", "main")
	fixture.writeState(t, "merged", "true")
}

// sync merges origin/public-demo into the work branch and pushes it.
func (fixture *laneCleanupFixture) sync(t *testing.T) {
	t.Helper()
	runEngineGit(t, fixture.worktree, "fetch", "--quiet", "origin")
	runEngineGit(t, fixture.worktree, "merge", "--quiet", "--no-edit", "origin/public-demo")
	runEngineGit(t, fixture.worktree, "push", "--quiet", "origin", "HEAD:refs/heads/"+fixture.branch)
}

func (fixture *laneCleanupFixture) land(t *testing.T) PullRequestLandResult {
	t.Helper()
	result, err := LandPullRequest(context.Background(), fixture.opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.HeadRetained == "" {
		t.Fatalf("outcome = %s (%s: %s) retained=%q", result.Outcome, result.RefusalCode, result.Reason, result.HeadRetained)
	}
	return result
}

func (fixture *laneCleanupFixture) originHas(t *testing.T, branch string) bool {
	t.Helper()
	return strings.TrimSpace(runEngineGit(t, fixture.canonical, "ls-remote", "origin", "refs/heads/"+branch)) != ""
}

func (fixture *laneCleanupFixture) assertKept(t *testing.T, result PullRequestLandResult, reason string) {
	t.Helper()
	if len(result.LaneCleanup) != 1 || result.LaneCleanup[0].Retired || !strings.Contains(result.LaneCleanup[0].Reason, reason) {
		t.Fatalf("lane cleanup = %+v, want the task kept because %q", result.LaneCleanup, reason)
	}
	if _, err := os.Stat(fixture.worktree); err != nil || !fixture.originHas(t, fixture.branch) || !fixture.originHas(t, fixture.cut.Lane) {
		t.Fatalf("a kept task lost its checkout (%v) or origin refs", err)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionRetiresATaskWhoseLastCutLanded(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	first := fixture.cut
	fixture.integrate(t, first.LaneSHA, nil)
	fixture.sync(t)
	fixture.commit(t, "feature.txt", "feature, fixed\n")
	fixture.cut = fixture.cutLane(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	result := fixture.land(t)
	if len(result.LaneCleanup) != 1 || !result.LaneCleanup[0].Retired || strings.Join(result.LaneCleanup[0].Lanes, " ") != first.Lane+" "+fixture.cut.Lane {
		t.Fatalf("lane cleanup = %+v", result.LaneCleanup)
	}
	if _, err := os.Stat(fixture.worktree); !os.IsNotExist(err) {
		t.Fatalf("the checkout was kept: %v", err)
	}
	for _, branch := range []string{fixture.branch, first.Lane, fixture.cut.Lane} {
		if fixture.originHas(t, branch) {
			t.Errorf("origin still has %s", branch)
		}
	}
	if line := result.LaneCleanup[0].Line(); !strings.HasPrefix(line, "retired lane-cut task lane-task and ") {
		t.Fatalf("line = %q", line)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWithACommitAfterItsLastCut(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Opus sc5: a revert after the cut that landed.
	runEngineGit(t, fixture.worktree, "rm", "--quiet", "feature.txt")
	runEngineGit(t, fixture.worktree, "commit", "--quiet", "-m", "revert: drop the feature")
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), "the work branch is at")
	// Pushed, origin's head moves too.
	runEngineGit(t, fixture.worktree, "push", "--quiet", "origin", "HEAD:refs/heads/"+fixture.branch)
	fixture.writeState(t, "merged", "true")
	fixture.assertKept(t, fixture.land(t), "the work branch is at")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWhoseOriginBranchMovedAlone(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	// Origin's work branch was rewound to an ancestor: cleanup's own
	// advanced-remote rule passes it, the receipt does not.
	runEngineGit(t, fixture.worktree, "push", "--quiet", "--force", "origin", "HEAD~1:refs/heads/"+fixture.branch)
	fixture.assertKept(t, fixture.land(t), "not the work head")
	// Moved past the work head, it is kept as well.
	runEngineGit(t, fixture.worktree, "commit", "--quiet", "--allow-empty", "-m", "pushed from elsewhere")
	runEngineGit(t, fixture.worktree, "push", "--quiet", "--force", "origin", "HEAD:refs/heads/"+fixture.branch)
	runEngineGit(t, fixture.worktree, "reset", "--quiet", "--hard", "HEAD~1")
	fixture.writeState(t, "merged", "true")
	fixture.assertKept(t, fixture.land(t), "origin/"+fixture.branch+" is at")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWhoseLaneMergeWasResolvedDifferently(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Astra B3: the lane merge commits a tree other than merge-tree's, so
	// the default branch does not hold what the work wrote.
	fixture.integrate(t, fixture.cut.LaneSHA, func() {
		writeEngineFile(t, filepath.Join(fixture.canonical, "feature.txt"), "feature, edited in the merge\n")
		runEngineGit(t, fixture.canonical, "commit", "--quiet", "--amend", "-a", "--no-edit")
	})
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), `does not hold the work's "feature.txt"`)
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionJudgesNoTaskWhoseLastCutIsNotInIt(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	first := fixture.cut
	fixture.commit(t, "more.txt", "more\n")
	fixture.cut = fixture.cutLane(t)
	fixture.integrate(t, first.LaneSHA, nil)
	fixture.promote(t)
	if result := fixture.land(t); len(result.LaneCleanup) != 0 {
		t.Fatalf("a promotion carrying only an earlier cut judged %+v", result.LaneCleanup)
	}
	if _, err := os.Stat(fixture.worktree); err != nil || !fixture.originHas(t, first.Lane) || !fixture.originHas(t, fixture.cut.Lane) {
		t.Fatalf("a task whose last cut did not land lost its checkout (%v) or lanes", err)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionJudgesNoTaskWhoseLaneIsNotInIt(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	fixture.promote(t)
	if result := fixture.land(t); len(result.LaneCleanup) != 0 {
		t.Fatalf("lane cleanup = %+v", result.LaneCleanup)
	}
	if _, err := os.Stat(fixture.worktree); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskACutHolds(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	resolved, err := worktrees.ResolveLaneCutWorktree(context.Background(), fixture.projects, fixture.worktree)
	if err != nil {
		t.Fatal(err)
	}
	release, err := worktrees.LockLaneCutTask(resolved.LockRoots, resolved.Task)
	if err != nil {
		t.Fatal(err)
	}
	result := fixture.land(t)
	release()
	if len(result.LaneCleanup) != 1 || result.LaneCleanup[0].Retired || result.LaneCleanup[0].Reason == "" {
		t.Fatalf("lane cleanup under a held cut lock = %+v", result.LaneCleanup)
	}
	// A cut that waits for the retirement finds the task busy or gone.
	if _, err := os.Stat(fixture.worktree); err != nil {
		t.Fatalf("a kept task lost its checkout: %v", err)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionIntoABranchOtherThanTheDefaultRetiresNothing(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	// Origin's default branch is trunk; the promotion landed in main.
	runEngineGit(t, fixture.canonical, "push", "--quiet", "origin", fixture.baseSHA+":refs/heads/trunk")
	runEngineGit(t, fixture.remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	result := fixture.land(t)
	if len(result.LaneCleanup) != 1 || result.LaneCleanup[0].Line() != "lane cleanup: the landing went into main, not origin's default branch trunk; no lane-cut task was judged" {
		t.Fatalf("lane cleanup = %+v", result.LaneCleanup)
	}
	if _, err := os.Stat(fixture.worktree); err != nil || !fixture.originHas(t, fixture.branch) || !fixture.originHas(t, fixture.cut.Lane) {
		t.Fatalf("a promotion outside the default branch retired the task (%v)", err)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsALandedTaskWhoseCheckoutIsDirtyOrHasAnOpenPullRequest(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	writeEngineFile(t, filepath.Join(fixture.worktree, "scratch.txt"), "unsaved\n")
	fixture.assertKept(t, fixture.land(t), "worktree has local changes")
	if err := os.Remove(filepath.Join(fixture.worktree, "scratch.txt")); err != nil {
		t.Fatal(err)
	}
	fixture.writeState(t, "open-pulls", `[{"number":9,"html_url":"https://example.test/9","state":"open","head":{"ref":"`+fixture.branch+`","sha":"`+fixture.cut.WorkHead+`","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}]`)
	fixture.writeState(t, "merged", "true")
	fixture.assertKept(t, fixture.land(t), "the head of open pull request https://example.test/9")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWhoseLaterLaneLostADeletionToAStaleLane(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Astra B8: lanes 1 and 2 cut from the same base, both merged outside
	// wb. Lane 2's work deletes the file lane 1 added; merged after lane 1,
	// the deletion is lost and the default branch keeps the file.
	first := fixture.cut
	runEngineGit(t, fixture.worktree, "rm", "--quiet", "feature.txt")
	fixture.commit(t, "more.txt", "more\n")
	fixture.cut = fixture.cutLane(t)
	fixture.integrate(t, first.LaneSHA, nil)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), `does not hold the work's "feature.txt"`)
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWhoseLaneMergeWasRevertedOnIntegration(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Astra B8 and Opus R1: the integration branch reverts the exact lane
	// merge before the promotion; the default branch no longer carries the
	// work.
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	runEngineGit(t, fixture.canonical, "fetch", "--quiet", "origin")
	runEngineGit(t, fixture.canonical, "checkout", "--quiet", "-B", "public-demo", "origin/public-demo")
	runEngineGit(t, fixture.canonical, "revert", "--no-edit", "-m", "1", "HEAD")
	runEngineGit(t, fixture.canonical, "push", "--quiet", "origin", "public-demo")
	fixture.writeState(t, "head", strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD")))
	runEngineGit(t, fixture.canonical, "checkout", "--quiet", "main")
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), `does not hold the work's "feature.txt"`)
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionResumedAfterMainRevertedItKeepsTheTask(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Opus R2: main reverted the promotion before wb pr land resumed it.
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	promotion := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))
	runEngineGit(t, fixture.canonical, "revert", "--no-edit", "-m", "1", "HEAD")
	runEngineGit(t, fixture.canonical, "push", "--quiet", "origin", "main")
	fixture.writeState(t, "merge-sha", promotion)
	fixture.assertKept(t, fixture.land(t), `does not hold the work's "feature.txt"`)
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskALaterMergeDroppedTheLaneContentFrom(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Opus R3: a later merge on the integration branch keeps "ours" from
	// before the lane, so the lane's content is gone.
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	canonical := fixture.canonical
	runEngineGit(t, canonical, "fetch", "--quiet", "origin")
	exact := strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "origin/public-demo"))
	runEngineGit(t, canonical, "checkout", "--quiet", "-B", "dropped", exact+"^1")
	runEngineGit(t, canonical, "merge", "--quiet", "-s", "ours", "--no-edit", exact)
	runEngineGit(t, canonical, "push", "--quiet", "origin", "dropped:public-demo")
	fixture.writeState(t, "head", strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD")))
	runEngineGit(t, canonical, "checkout", "--quiet", "main")
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), `does not hold the work's "feature.txt"`)
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionWithKeepJudgesNoTask(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	fixture.opts.Keep = true
	result, err := LandPullRequest(context.Background(), fixture.opts)
	if err != nil || result.Outcome != LandSuccess {
		t.Fatalf("result %+v err %v", result, err)
	}
	if len(result.LaneCleanup) != 0 {
		t.Fatalf("--keep judged %+v", result.LaneCleanup)
	}
	if _, err := os.Stat(fixture.worktree); err != nil || !fixture.originHas(t, fixture.branch) || !fixture.originHas(t, fixture.cut.Lane) {
		t.Fatalf("--keep retired the task (%v)", err)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionJudgesTheDefaultTipWhateverTheCanonicalCloneHasCheckedOut(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	// M16: the canonical clone has another branch checked out, and its
	// origin/main is stale; the content proof fetches origin's tip.
	runEngineGit(t, fixture.canonical, "checkout", "--quiet", "-B", "elsewhere", fixture.baseSHA)
	runEngineGit(t, fixture.canonical, "update-ref", "refs/remotes/origin/main", fixture.baseSHA)
	result := fixture.land(t)
	if len(result.LaneCleanup) != 1 || !result.LaneCleanup[0].Retired {
		t.Fatalf("lane cleanup = %+v", result.LaneCleanup)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWhoseSquashedFirstLaneWasRevertedAfterItsSecondMerged(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Opus B11: lane 1 (feature.txt) is squash-merged, the work adds g.txt
	// and cuts lane 2 (no sync is asked), lane 2 merges exactly, then the
	// squash is reverted: lane 2 carries only g.txt.
	canonical := fixture.canonical
	runEngineGit(t, canonical, "fetch", "--quiet", "origin")
	runEngineGit(t, canonical, "checkout", "--quiet", "-B", "public-demo", "origin/public-demo")
	runEngineGit(t, canonical, "merge", "--quiet", "--squash", fixture.cut.LaneSHA)
	runEngineGit(t, canonical, "commit", "--quiet", "-m", "squash lane 1")
	squash := strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD"))
	runEngineGit(t, canonical, "push", "--quiet", "origin", "public-demo")
	runEngineGit(t, canonical, "checkout", "--quiet", "main")
	fixture.commit(t, "g.txt", "g\n")
	fixture.cut = fixture.cutLane(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	runEngineGit(t, canonical, "fetch", "--quiet", "origin")
	runEngineGit(t, canonical, "checkout", "--quiet", "-B", "public-demo", "origin/public-demo")
	runEngineGit(t, canonical, "revert", "--no-edit", squash)
	runEngineGit(t, canonical, "push", "--quiet", "origin", "public-demo")
	fixture.writeState(t, "head", strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD")))
	runEngineGit(t, canonical, "checkout", "--quiet", "main")
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), `does not hold the work's "feature.txt"`)
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWhoseContentAnotherRevertedCommitAlsoCarried(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Opus B11: the integration branch gains k.txt from elsewhere, the work
	// adds the same k.txt (so the lane's diff lacks it), and the other
	// commit is reverted after the lane merged.
	canonical := fixture.canonical
	runEngineGit(t, canonical, "fetch", "--quiet", "origin")
	runEngineGit(t, canonical, "checkout", "--quiet", "-B", "public-demo", "origin/public-demo")
	writeEngineFile(t, filepath.Join(canonical, "k.txt"), "k\n")
	runEngineGit(t, canonical, "add", "k.txt")
	runEngineGit(t, canonical, "commit", "--quiet", "-m", "other: k")
	runEngineGit(t, canonical, "push", "--quiet", "origin", "public-demo")
	other := strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD"))
	runEngineGit(t, canonical, "checkout", "--quiet", "main")
	fixture.commit(t, "k.txt", "k\n")
	fixture.cut = fixture.cutLane(t)
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	runEngineGit(t, canonical, "fetch", "--quiet", "origin")
	runEngineGit(t, canonical, "checkout", "--quiet", "-B", "public-demo", "origin/public-demo")
	runEngineGit(t, canonical, "revert", "--no-edit", other)
	runEngineGit(t, canonical, "push", "--quiet", "origin", "public-demo")
	fixture.writeState(t, "head", strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD")))
	runEngineGit(t, canonical, "checkout", "--quiet", "main")
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), `does not hold the work's "k.txt"`)
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskJudgeableWhenOriginRefusesItsWorkBranchDeletion(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	// Opus m6: origin refuses the work-branch deletion after the lanes went.
	fixture.integrate(t, fixture.cut.LaneSHA, nil)
	fixture.promote(t)
	hook := filepath.Join(fixture.remote, "hooks", "pre-receive")
	script := "#!/bin/sh\nwhile read old new ref; do if [ \"$ref\" = refs/heads/" + fixture.branch + " ] && [ \"$new\" = 0000000000000000000000000000000000000000 ]; then echo refused >&2; exit 1; fi; done\nexit 0\n"
	if err := testenv.WriteExecutableFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	first := fixture.land(t)
	if len(first.LaneCleanup) != 1 || first.LaneCleanup[0].Retired || !strings.Contains(first.LaneCleanup[0].Reason, "delete remote branch "+fixture.branch) {
		t.Fatalf("lane cleanup = %+v", first.LaneCleanup)
	}
	if _, err := os.Stat(fixture.worktree); err != nil || !fixture.originHas(t, fixture.branch) || fixture.originHas(t, fixture.cut.Lane) {
		t.Fatalf("the refused deletion left the checkout (%v), work branch or lane wrong", err)
	}
	// Unsealed, the task is still listed and judged again.
	tasks, err := worktrees.LaneCutTasks(fixture.projects, "acme/app", "")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("the kept task is not listed: %+v %v", tasks, err)
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	fixture.writeState(t, "merged", "true")
	second := fixture.land(t)
	if len(second.LaneCleanup) != 1 || !second.LaneCleanup[0].Retired {
		t.Fatalf("the rerun judged %+v", second.LaneCleanup)
	}
	if _, err := os.Stat(fixture.worktree); !os.IsNotExist(err) || fixture.originHas(t, fixture.branch) {
		t.Fatalf("the rerun kept the checkout (%v) or work branch", err)
	}
}
