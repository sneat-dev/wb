//go:build e2e

package orchestrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
func TestE2ELandPromotionRetiresATaskWhoseLastCutLandedExactly(t *testing.T) {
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
	// Astra B3: the lane merge commits a tree other than merge-tree's.
	fixture.integrate(t, fixture.cut.LaneSHA, func() {
		writeEngineFile(t, filepath.Join(fixture.canonical, "feature.txt"), "feature, edited in the merge\n")
		runEngineGit(t, fixture.canonical, "commit", "--quiet", "--amend", "-a", "--no-edit")
	})
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), "a tree other than git merge-tree gives")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandPromotionKeepsATaskWhoseLastCutIsNotInIt(t *testing.T) {
	fixture := newLaneCleanupFixture(t)
	first := fixture.cut
	fixture.commit(t, "more.txt", "more\n")
	fixture.cut = fixture.cutLane(t)
	fixture.integrate(t, first.LaneSHA, nil)
	fixture.promote(t)
	fixture.assertKept(t, fixture.land(t), "its last cut "+fixture.cut.Lane+" at")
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
func TestE2ELandPromotionKeepsAnExactTaskWhoseCheckoutIsDirtyOrHasAnOpenPullRequest(t *testing.T) {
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
