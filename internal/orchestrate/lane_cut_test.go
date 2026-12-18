package orchestrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// cutFixture is a bare origin with main and integration/d, and a work clone
// on the pushed work branch wb-task.
type cutFixture struct {
	*laneGateRepo
	base string
	cuts []worktrees.LaneCut
}

func newCutFixture(t *testing.T) *cutFixture {
	t.Helper()
	repo := newLaneGateRepo(t)
	gateGit(t, repo.work, "push", "--quiet", "origin", repo.base+":refs/heads/integration/d")
	gateGit(t, repo.work, "switch", "--quiet", "-c", "wb-task", repo.base)
	fixture := &cutFixture{laneGateRepo: repo, base: repo.base}
	fixture.commit("b.txt", "b\n", "feat: the first work commit")
	fixture.commit("c.txt", "c\n", "fix: a follow-up")
	fixture.push()
	return fixture
}

func (fixture *cutFixture) push() {
	gateGit(fixture.t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/wb-task")
}

func (fixture *cutFixture) options() LaneCutOptions {
	return LaneCutOptions{ProjectsRoot: "/projects", Worktree: fixture.work, Integration: "integration/d", run: runner.New(),
		resolve: func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
			return worktrees.LaneCutWorktree{Root: fixture.work, Task: "wb-task", Branch: "wb-task", BaseSHA: fixture.base}, nil
		},
		lock: func([]string, string) (func(), error) { return func() {}, nil },
		record: func(_ context.Context, _, _ string, cut worktrees.LaneCut) error {
			fixture.cuts = append(fixture.cuts, cut)
			return nil
		},
		recorded: func(string) ([]worktrees.LaneCut, error) { return fixture.cuts, nil },
	}
}

// integrate merges a lane into the integration branch with its own merge
// commit, as wb integration merge does, and returns the new tip.
func (fixture *cutFixture) integrate(lane string) string {
	fixture.t.Helper()
	gateGit(fixture.t, fixture.work, "fetch", "--quiet", "origin", "+refs/heads/integration/d:refs/remotes/origin/integration/d")
	gateGit(fixture.t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	gateGit(fixture.t, fixture.work, "merge", "--quiet", "--no-ff", "--no-edit", lane)
	gateGit(fixture.t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	tip := gateGit(fixture.t, fixture.work, "rev-parse", "HEAD")
	gateGit(fixture.t, fixture.work, "switch", "--quiet", "wb-task")
	return tip
}

// sync merges origin/integration/d into the work branch, as REQ lane-cut
// asks after a lane merged, and pushes it.
func (fixture *cutFixture) sync() {
	fixture.t.Helper()
	gateGit(fixture.t, fixture.work, "fetch", "--quiet", "origin", "+refs/heads/integration/d:refs/remotes/origin/integration/d")
	gateGit(fixture.t, fixture.work, "merge", "--quiet", "--no-edit", "origin/integration/d")
	fixture.push()
}

func (fixture *cutFixture) originLanes() string {
	return gateGit(fixture.t, fixture.origin, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/lane/")
}

func mustCut(t *testing.T) func(LaneCutResult, error) LaneCutResult {
	t.Helper()
	return func(result LaneCutResult, err error) LaneCutResult {
		t.Helper()
		if err != nil || result.Outcome != LandSuccess || result.ExitCode() != 0 {
			t.Fatalf("cut = %+v err = %v", result, err)
		}
		return result
	}
}

func TestCutLaneMakesOneCommitOnTheIntegrationBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	result := mustCut(t)(CutLane(ctx, fixture.options()))
	head := gateGit(t, fixture.work, "rev-parse", "HEAD")
	if result.Lane != "lane/wb-task/1" || result.WorkHead != head || result.Task != "wb-task" {
		t.Fatalf("result = %+v", result)
	}
	if got := gateGit(t, fixture.origin, "rev-parse", "refs/heads/lane/wb-task/1"); got != result.LaneSHA {
		t.Fatalf("origin lane = %s, want %s", got, result.LaneSHA)
	}
	parents := strings.Fields(gateGit(t, fixture.origin, "rev-list", "--parents", "-n", "1", result.LaneSHA))
	integration := gateGit(t, fixture.origin, "rev-parse", "integration/d")
	if len(parents) != 2 || parents[1] != integration {
		t.Fatalf("lane parents = %v, want only %s", parents[1:], integration)
	}
	wantTree, _, _ := strings.Cut(gateGit(t, fixture.work, "merge-tree", "--write-tree", "origin/integration/d", head), "\n")
	if tree := gateGit(t, fixture.origin, "rev-parse", result.LaneSHA+"^{tree}"); tree != wantTree || result.Tree != wantTree {
		t.Fatalf("lane tree = %s (result %s), want %s", tree, result.Tree, wantTree)
	}
	message := gateGit(t, fixture.origin, "log", "-1", "--format=%B", result.LaneSHA)
	if !strings.HasPrefix(message, "feat: the first work commit\n") || !strings.Contains(message, "Wb-Work-Head: "+head) {
		t.Fatalf("lane message = %q", message)
	}
	if len(fixture.cuts) != 1 || fixture.cuts[0] != (worktrees.LaneCut{Lane: result.Lane, LaneSHA: result.LaneSHA, WorkHead: head, Integration: "integration/d"}) {
		t.Fatalf("recorded = %+v", fixture.cuts)
	}
	if text := LaneCutText(result); text != result.Lane+" "+result.LaneSHA+"\n" {
		t.Fatalf("text = %q", text)
	}
	raw, err := MarshalLaneCutResult(result)
	if err != nil || !strings.Contains(string(raw), `"lane_sha": "`+result.LaneSHA+`"`) {
		t.Fatalf("json = %s err = %v", raw, err)
	}
	if local := gateGit(t, fixture.work, "for-each-ref", "refs/heads/lane/"); local != "" {
		t.Fatalf("a cut created local refs: %s", local)
	}
}

func TestCutLaneRefusalsCreateNoRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, test := range map[string]struct {
		prepare func(*cutFixture)
		finding string
	}{
		"dirty tree": {func(fixture *cutFixture) {
			if err := os.WriteFile(filepath.Join(fixture.work, "dirty.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, LaneCutDirty},
		"unpushed head": {func(fixture *cutFixture) { fixture.commit("d.txt", "d\n", "local only") }, LaneCutUnpushed},
		"work branch absent on origin": {func(fixture *cutFixture) {
			gateGit(t, fixture.work, "push", "--quiet", "origin", ":refs/heads/wb-task")
		}, LaneCutUnpushed},
		"conflict": {func(fixture *cutFixture) {
			fixture.commit("a.txt", "work side\n", "change a")
			fixture.push()
			gateGit(t, fixture.work, "switch", "--quiet", "-c", "other", fixture.base)
			fixture.commit("a.txt", "integration side\n", "conflicting a")
			gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
			gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
		}, LaneCutConflict},
		"empty delta": {func(fixture *cutFixture) {
			gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
		}, LaneCutEmpty},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newCutFixture(t)
			test.prepare(fixture)
			result, err := CutLane(ctx, fixture.options())
			if err != nil || result.Finding != test.finding || result.ExitCode() != 1 {
				t.Fatalf("result = %+v err = %v, want %s", result, err, test.finding)
			}
			if test.finding == LaneCutConflict && strings.Join(result.Conflicts, ",") != "a.txt" {
				t.Fatalf("conflicts = %v", result.Conflicts)
			}
			if test.finding == LaneCutEmpty && !strings.Contains(result.Reason, "changes nothing") {
				t.Fatalf("empty reason = %q", result.Reason)
			}
			if !strings.Contains(LaneCutText(result), "finding: "+test.finding) {
				t.Fatalf("text = %q", LaneCutText(result))
			}
			if lanes := fixture.originLanes(); lanes != "" || len(fixture.cuts) != 0 {
				t.Fatalf("a refused cut left lanes %q or records %+v", lanes, fixture.cuts)
			}
		})
	}
}

func TestCutLaneRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.Integration = "-x"
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("bad integration: %+v %v", result, err)
	}
	options = fixture.options()
	options.resolve = func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
		return worktrees.LaneCutWorktree{}, errors.New("no claim")
	}
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("not a worktree: %+v %v", result, err)
	}
	options = fixture.options()
	options.resolve = func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
		return worktrees.LaneCutWorktree{Root: fixture.work, Task: "a/b", Branch: "wb-task"}, nil
	}
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("task with a slash: %+v %v", result, err)
	}
	options = fixture.options()
	options.Integration = "integration/missing"
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("missing integration branch: %+v %v", result, err)
	}
}

func TestCutLaneLeavesEarlierLanesAndNeverReusesANumber(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	fixture.sync()
	// A foreign lane nobody recorded here, and a non-numeric one.
	gateGit(t, fixture.work, "push", "--quiet", "origin", fixture.base+":refs/heads/lane/wb-task/4", fixture.base+":refs/heads/lane/wb-task/x")
	fixture.commit("d.txt", "d\n", "fix: round two")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	if second.Lane != "lane/wb-task/5" {
		t.Fatalf("second = %+v", second)
	}
	lanes := fixture.originLanes()
	for _, want := range []string{"lane/wb-task/1 " + first.LaneSHA, "lane/wb-task/4 ", "lane/wb-task/x ", "lane/wb-task/5 " + second.LaneSHA} {
		if !strings.Contains(lanes, want) {
			t.Errorf("origin lanes lack %q:\n%s", want, lanes)
		}
	}
	// A cleanup retires lane 5 from origin after it merged; the Work Log
	// still records it, so the next number is 6.
	fixture.integrate(second.LaneSHA)
	fixture.sync()
	gateGit(t, fixture.work, "push", "--quiet", "origin", ":refs/heads/lane/wb-task/5")
	fixture.commit("e.txt", "e\n", "fix: round three")
	fixture.push()
	if third := mustCut(t)(CutLane(ctx, fixture.options())); third.Lane != "lane/wb-task/6" {
		t.Fatalf("third = %+v", third)
	}
}

func TestCutLaneAfterAnUnmergedCutCutsAgainstTheIntegrationBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	// Cut 1 is reviewed land=no and never merged; a fix follows.
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.commit("d.txt", "d\n", "fix: review round")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	if second.Lane != "lane/wb-task/2" {
		t.Fatalf("second = %+v", second)
	}
	integration := gateGit(t, fixture.origin, "rev-parse", "integration/d")
	if parents := strings.Fields(gateGit(t, fixture.origin, "rev-list", "--parents", "-n", "1", second.LaneSHA)); len(parents) != 2 || parents[1] != integration {
		t.Fatalf("lane parents = %v, want only %s", parents[1:], integration)
	}
	// It holds cut 1's content plus the fix.
	if diff := gateGit(t, fixture.origin, "diff", "--name-only", "integration/d", second.LaneSHA); diff != "b.txt\nc.txt\nd.txt" {
		t.Fatalf("the second lane changes %q", diff)
	}
	if lanes := fixture.originLanes(); !strings.Contains(lanes, first.Lane+" "+first.LaneSHA) {
		t.Fatalf("the unmerged lane was touched: %s", lanes)
	}
}

func TestCutLaneAfterAMergedLaneRefusesUntilTheWorkBranchSyncs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	fixture.commit("d.txt", "d\n", "fix: review round")
	fixture.push()
	result, err := CutLane(ctx, fixture.options())
	if err != nil || result.Finding != LaneCutSync || !strings.Contains(result.Reason, first.Lane) || !strings.Contains(result.Reason, "git merge origin/integration/d") {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if lanes := fixture.originLanes(); lanes != first.Lane+" "+first.LaneSHA || len(fixture.cuts) != 1 {
		t.Fatalf("a refused cut changed origin %q or records %+v", lanes, fixture.cuts)
	}
	// Once synced, git's own merge base carries the work branch's changes.
	fixture.sync()
	if second := mustCut(t)(CutLane(ctx, fixture.options())); second.Lane != "lane/wb-task/2" {
		t.Fatalf("second = %+v", second)
	}
}

// TestCutLaneJudgesTheWorkHeadItCapturedWhenHEADMovesMidCut moves HEAD to a
// synced commit right after the cut captured the work head: the sync rule
// and the lane must still judge the captured head, which never merged the
// lane, so the cut is refused.
func TestCutLaneJudgesTheWorkHeadItCapturedWhenHEADMovesMidCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	fixture.commit("d.txt", "d\n", "fix: review round")
	fixture.push()
	options := fixture.options()
	options.run = headMover{Runner: runner.New(), move: func() { gateGit(t, fixture.work, "merge", "--quiet", "--no-edit", "origin/integration/d") }}
	result, err := CutLane(ctx, options)
	if err != nil || result.Finding != LaneCutSync || !strings.Contains(result.Reason, first.Lane) {
		t.Fatalf("a cut whose HEAD moved mid-cut: result = %+v err = %v", result, err)
	}
	if len(fixture.cuts) != 1 {
		t.Fatalf("a refused cut was recorded: %+v", fixture.cuts)
	}
	// HEAD moved back to the base: the lane is still named after the
	// captured work head's first commit.
	fresh := newCutFixture(t)
	options = fresh.options()
	options.run = headMover{Runner: runner.New(), move: func() { gateGit(t, fresh.work, "switch", "--quiet", "--detach", fresh.base) }}
	cut := mustCut(t)(CutLane(ctx, options))
	if subject := gateGit(t, fresh.work, "log", "-1", "--format=%s", cut.LaneSHA); subject != "feat: the first work commit" {
		t.Fatalf("lane subject = %q", subject)
	}
}

// headMover runs move right after the cut fetches the integration branch,
// moving HEAD away from the work head the cut captured.
type headMover struct {
	runner.Runner
	move func()
}

func (mover headMover) Run(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
	result, err := mover.Runner.Run(ctx, dir, name, args...)
	if strings.Contains(strings.Join(args, " "), "fetch --quiet origin +refs/heads/integration/d") {
		mover.move()
	}
	return result, err
}

func TestCutLaneAfterTheSyncCarriesAFixAndARevert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	fixture.sync()
	// A fix to a line the merged lane added, and a revert of a file it added.
	fixture.commit("b.txt", "b, fixed\n", "fix: review round")
	gateGit(t, fixture.work, "rm", "--quiet", "c.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "-m", "revert: drop c")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	if got := gateGit(t, fixture.origin, "show", second.LaneSHA+":b.txt"); got != "b, fixed" {
		t.Fatalf("lane b.txt = %q", got)
	}
	if diff := gateGit(t, fixture.origin, "diff", "--name-only", "integration/d", second.LaneSHA); diff != "b.txt\nc.txt" {
		t.Fatalf("the second lane changes %q, want the fix and the revert", diff)
	}
	if files := gateGit(t, fixture.origin, "ls-tree", "--name-only", second.LaneSHA); strings.Contains(files, "c.txt") {
		t.Fatalf("the revert was lost: lane files %q", files)
	}
}

func TestCutLaneChecksEveryMergedLaneNotOnlyTheNewest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.commit("d.txt", "d\n", "fix: round two")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	// Lane 2 merges and the work branch syncs; lane 1 merges after that.
	fixture.integrate(second.LaneSHA)
	fixture.sync()
	fixture.integrate(first.LaneSHA)
	fixture.commit("e.txt", "e\n", "fix: round three")
	fixture.push()
	if result, err := CutLane(ctx, fixture.options()); err != nil || result.Finding != LaneCutSync || !strings.Contains(result.Reason, first.Lane+" ") {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}

// TestCutLaneRefusesAstraM3UntilSynced is Astra's M3 scenario: the
// integration branch adds f.txt before the first cut, the work branch merges
// it, the integration branch merges the lane and reverts f.txt, and the work
// branch adds g.txt. The cut waits for the sync; after it the lane drops f.txt.
func TestCutLaneRefusesAstraM3UntilSynced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	fixture.commit("f.txt", "f\n", "integration adds f")
	withF := gateGit(t, fixture.work, "rev-parse", "HEAD")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	gateGit(t, fixture.work, "merge", "--quiet", "--no-edit", withF)
	fixture.integrate(first.LaneSHA)
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	gateGit(t, fixture.work, "rm", "--quiet", "f.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "-m", "integration reverts f")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	fixture.commit("g.txt", "g\n", "work adds g")
	fixture.push()
	if result, err := CutLane(ctx, fixture.options()); err != nil || result.Finding != LaneCutSync {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	fixture.sync()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	files := gateGit(t, fixture.origin, "ls-tree", "--name-only", second.LaneSHA)
	if strings.Contains(files, "f.txt") || !strings.Contains(files, "g.txt") {
		t.Fatalf("lane files %q: the revert of f.txt was lost", files)
	}
}

// TestCutLaneRefusesALaneOnlyTheDefaultBranchHolds is Astra's B7 scenario: a
// lane reached origin's default branch (trunk, not main) but the integration
// branch predates it. The cut waits until the integration branch is
// refreshed from trunk and the work branch synced; a revert of the lane's
// file and a new file made after the sync both reach the lane.
func TestCutLaneRefusesALaneOnlyTheDefaultBranchHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", fixture.base)
	gateGit(t, fixture.work, "merge", "--quiet", "--no-ff", "--no-edit", first.LaneSHA)
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/trunk", "HEAD:refs/heads/main")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	gateGit(t, fixture.origin, "symbolic-ref", "HEAD", "refs/heads/trunk")
	fixture.commit("d.txt", "d\n", "fix: review round")
	fixture.push()
	result, err := CutLane(ctx, fixture.options())
	if err != nil || result.Finding != LaneCutSync || !strings.Contains(result.Reason, "origin/trunk") || !strings.Contains(result.Reason, "refresh origin/integration/d") {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	// Refresh the integration branch from trunk, then sync the work branch.
	gateGit(t, fixture.work, "fetch", "--quiet", "origin")
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	gateGit(t, fixture.work, "merge", "--quiet", "--no-ff", "--no-edit", "origin/trunk")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	fixture.sync()
	gateGit(t, fixture.work, "rm", "--quiet", "c.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "-m", "revert: drop c")
	fixture.commit("g.txt", "g\n", "work adds g")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	files := gateGit(t, fixture.origin, "ls-tree", "--name-only", second.LaneSHA)
	if strings.Contains(files, "c.txt") || !strings.Contains(files, "g.txt") {
		t.Fatalf("lane files %q", files)
	}
}

func TestCutLaneAfterAnUnmergedCutWhereOriginHasNoMain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	gateGit(t, fixture.work, "push", "--quiet", "origin", fixture.base+":refs/heads/master")
	gateGit(t, fixture.origin, "symbolic-ref", "HEAD", "refs/heads/master")
	gateGit(t, fixture.work, "push", "--quiet", "origin", ":refs/heads/main")
	mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.commit("d.txt", "d\n", "fix: review round")
	fixture.push()
	if second := mustCut(t)(CutLane(ctx, fixture.options())); second.Lane != "lane/wb-task/2" {
		t.Fatalf("second = %+v", second)
	}
}

// conflictRunner answers merge-tree with a conflict that names no file.
type conflictRunner struct{ runner.Runner }

func (conflict conflictRunner) Run(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
	if strings.Contains(strings.Join(args, " "), "merge-tree") {
		return runner.Result{Stdout: strings.Repeat("a", 40) + "\n", ExitCode: 1}, errors.New("exit status 1")
	}
	return conflict.Runner.Run(ctx, dir, name, args...)
}

func TestCutLaneRefusesAConflictThatNamesNoFile(t *testing.T) {
	t.Parallel()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.run = conflictRunner{Runner: runner.New()}
	result, err := CutLane(context.Background(), options)
	if err != nil || result.Finding != LaneCutConflict || len(result.Conflicts) != 1 || fixture.originLanes() != "" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}

func TestCutLaneIsBusyWhileTheTaskIsLocked(t *testing.T) {
	t.Parallel()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.lock = func([]string, string) (func(), error) { return nil, worktreeclaims.ErrOperationLockHeld }
	if result, err := CutLane(context.Background(), options); err != nil || result.Finding != LaneCutBusy {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	options.lock = func([]string, string) (func(), error) { return nil, errors.New("home unwritable") }
	if _, err := CutLane(context.Background(), options); err == nil {
		t.Fatal("a lock failure was swallowed")
	}
}

func TestCutLaneRecordsOnlyAPublishedCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.run = failOn(":refs/heads/lane/", 0)
	if _, err := CutLane(ctx, options); err == nil || len(fixture.cuts) != 0 {
		t.Fatalf("a failed push was recorded: err %v, records %+v", err, fixture.cuts)
	}
	if first := mustCut(t)(CutLane(ctx, fixture.options())); first.Lane != "lane/wb-task/1" {
		t.Fatalf("first = %+v", first)
	}
	options = fixture.options()
	fixture.commit("d.txt", "d\n", "more")
	fixture.push()
	fixture.integrate(fixture.cuts[0].LaneSHA)
	fixture.sync()
	options.record = func(context.Context, string, string, worktrees.LaneCut) error { return errors.New("journal locked") }
	if _, err := CutLane(ctx, options); err == nil || !strings.Contains(err.Error(), "published") {
		t.Fatalf("record failure = %v", err)
	}
}

func TestCutLaneSurfacesPortAndGitFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.recorded = func(string) ([]worktrees.LaneCut, error) { return nil, errors.New("journal unreadable") }
	if _, err := CutLane(ctx, options); err == nil {
		t.Fatal("an unreadable Work Log was ignored")
	}
	options = fixture.options()
	options.resolve = func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
		return worktrees.LaneCutWorktree{Root: t.TempDir(), Task: "wb-task", Branch: "wb-task"}, nil
	}
	if _, err := CutLane(ctx, options); err == nil {
		t.Fatal("a directory that is not a repository cut a lane")
	}
}

func TestCutLaneSurfacesEachGitFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	tip := fixture.integrate(first.LaneSHA)
	fixture.sync()
	fixture.commit("b.txt", "b, fixed\n", "fix: review round")
	fixture.push()
	recorded := append([]worktrees.LaneCut(nil), fixture.cuts...)
	workHead := gateGit(t, fixture.work, "rev-parse", "HEAD")
	for _, failure := range []struct {
		match string
		nth   int
	}{
		{"rev-parse HEAD", 0},
		{"fetch --quiet origin +refs/heads/wb-task:", 0},
		{"^{commit}", 0},
		{"rev-parse --verify --quiet " + first.LaneSHA, 0},
		{"merge-base --is-ancestor " + first.LaneSHA + " " + tip, 0},
		{"rev-parse --verify --quiet " + first.LaneSHA, 1},
		{"merge-base --is-ancestor " + first.LaneSHA + " " + workHead, 0},
		{"merge-tree --write-tree", 0},
		{"^{tree}", 0},
		{"ls-remote origin refs/heads/lane/wb-task/*", 0},
		{"log -1 --format=%s", 0},
		{"commit-tree", 0},
	} {
		fixture.cuts = append([]worktrees.LaneCut(nil), recorded...)
		options := fixture.options()
		options.run = failOn(failure.match, failure.nth)
		if _, err := CutLane(ctx, options); err == nil || !strings.Contains(err.Error(), "git failed") {
			t.Errorf("a failing %q (call %d) was swallowed: %v", failure.match, failure.nth, err)
		}
	}
	fixture.cuts = recorded
	if result := mustCut(t)(CutLane(ctx, fixture.options())); result.Lane != "lane/wb-task/2" {
		t.Fatalf("result = %+v", result)
	}
}

func TestSyncNeededReadsOnlyOriginsDefaultBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	git := batchGit{run: runner.New(), dir: fixture.work}
	cuts := []worktrees.LaneCut{{Lane: "lane/wb-task/0", LaneSHA: "short"}, {Lane: first.Lane, LaneSHA: first.LaneSHA, WorkHead: first.WorkHead}}
	// The lane is merged only into main, which is not the default (trunk).
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", fixture.base)
	gateGit(t, fixture.work, "merge", "--quiet", "--no-ff", "--no-edit", first.LaneSHA)
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/main", fixture.base+":refs/heads/trunk")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	gateGit(t, fixture.origin, "symbolic-ref", "HEAD", "refs/heads/trunk")
	if reason, err := syncNeeded(ctx, git, cuts, fixture.base, "integration/d", "wb-task", first.WorkHead); err != nil || reason != "" {
		t.Fatalf("a lane outside the default branch needed a sync: %q %v", reason, err)
	}
	for _, failure := range []struct {
		match string
		nth   int
	}{
		{"ls-remote --symref origin HEAD", 0},
		{"fetch --quiet origin +refs/heads/trunk", 0},
		{"rev-parse --verify --quiet " + first.LaneSHA, 1},
	} {
		failing := batchGit{run: failOn(failure.match, failure.nth), dir: fixture.work}
		if _, err := syncNeeded(ctx, failing, cuts, fixture.base, "integration/d", "wb-task", first.WorkHead); err == nil {
			t.Errorf("a failing %q was swallowed", failure.match)
		}
	}
	// An origin whose HEAD is detached names no default: nothing merged.
	gateGit(t, fixture.origin, "update-ref", "--no-deref", "HEAD", fixture.base)
	if reason, err := syncNeeded(ctx, git, cuts, fixture.base, "integration/d", "wb-task", first.WorkHead); err != nil || reason != "" {
		t.Fatalf("an origin without a default branch needed a sync: %q %v", reason, err)
	}
}

func TestFirstCommitSubjectFallsBackToTheMergeBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	git := batchGit{run: runner.New(), dir: fixture.work}
	head := gateGit(t, fixture.work, "rev-parse", "HEAD")
	for _, base := range []string{"", strings.Repeat("f", 40)} {
		subject, err := firstCommitSubject(ctx, git, base, "refs/remotes/origin/main", head)
		if err != nil || subject != "feat: the first work commit" {
			t.Fatalf("base %q: subject = %q err = %v", base, subject, err)
		}
	}
	if subject, err := firstCommitSubject(ctx, git, head, "refs/remotes/origin/main", head); err != nil || subject != "fix: a follow-up" {
		t.Fatalf("no commits after base: subject = %q err = %v", subject, err)
	}
	for _, failure := range []struct{ base, match string }{
		{head, "rev-parse --verify"},
		{"", "merge-base " + head},
		{"", "rev-list --reverse"},
	} {
		failing := batchGit{run: failOn(failure.match, 0), dir: fixture.work}
		if _, err := firstCommitSubject(ctx, failing, failure.base, "refs/remotes/origin/main", head); err == nil {
			t.Errorf("a failing %q was swallowed", failure.match)
		}
	}
}

func TestLaneCutDefaultPortsAreProduction(t *testing.T) {
	t.Parallel()
	options := LaneCutOptions{}.resolvePorts()
	if options.run == nil || options.resolve == nil || options.lock == nil || options.record == nil || options.recorded == nil {
		t.Fatal("a default port is nil")
	}
}

func TestNextLaneNumberNeverReusesARecordedLane(t *testing.T) {
	t.Parallel()
	cuts := []worktrees.LaneCut{{Lane: "lane/t/4"}, {Lane: "lane/other/9"}, {Lane: "lane/t/x"}}
	if next := nextLaneNumber("t", []int{2, 1}, cuts); next != 5 {
		t.Fatalf("next = %d, want 5 (after the recorded lane/t/4)", next)
	}
	if next := nextLaneNumber("t", nil, nil); next != 1 {
		t.Fatalf("first lane = %d", next)
	}
}
