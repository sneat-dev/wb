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
		record: func(_ context.Context, _, _, _ string, cut worktrees.LaneCut) error {
			fixture.cuts = append(fixture.cuts, cut)
			return nil
		},
		recorded: func(string, string) ([]worktrees.LaneCut, error) { return fixture.cuts, nil },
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
	// Lane 5 is deleted from origin after it merged; the Work Log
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

// headMover runs move right after the git command containing after (by
// default the cut's fetch of the integration branch), moving HEAD or a ref
// away from what the cut captured.
type headMover struct {
	runner.Runner
	move    func()
	trigger string
}

func (mover headMover) Run(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
	result, err := mover.Runner.Run(ctx, dir, name, args...)
	mover.after(args)
	return result, err
}

// RunOpts moves like Run: fetches, pushes and yes/no questions go through
// RunOpts.
func (mover headMover) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	result, err := mover.Runner.RunOpts(ctx, dir, opts, name, args...)
	mover.after(args)
	return result, err
}

func (mover headMover) after(args []string) {
	after := mover.trigger
	if after == "" {
		after = "fetch --quiet origin +refs/heads/integration/d"
	}
	if strings.Contains(strings.Join(args, " "), after) {
		mover.move()
	}
}

// TestCutLaneParentsTheLaneOnTheIntegrationCommitItResolved moves
// origin/integration/d right after the cut resolved it (Opus m2): the lane's
// only parent is still the commit the cut resolved.
func TestCutLaneParentsTheLaneOnTheIntegrationCommitItResolved(t *testing.T) {
	t.Parallel()
	fixture := newCutFixture(t)
	elsewhere := gateGit(t, fixture.work, "commit-tree", fixture.base+"^{tree}", "-p", fixture.base, "-m", "elsewhere")
	options := fixture.options()
	options.run = headMover{Runner: runner.New(), trigger: "rev-parse refs/remotes/origin/integration/d^{commit}",
		move: func() { gateGit(t, fixture.work, "update-ref", "refs/remotes/origin/integration/d", elsewhere) }}
	cut := mustCut(t)(CutLane(context.Background(), options))
	if parents := strings.Fields(gateGit(t, fixture.work, "rev-list", "--parents", "-n", "1", cut.LaneSHA)); len(parents) != 2 || parents[1] != fixture.base {
		t.Fatalf("lane parents = %v, want only %s", parents, fixture.base)
	}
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

// RunOpts answers merge-tree like Run, whichever path asks.
func (conflict conflictRunner) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	if strings.Contains(strings.Join(args, " "), "merge-tree") {
		return runner.Result{Stdout: strings.Repeat("a", 40) + "\n", ExitCode: 1}, errors.New("exit status 1")
	}
	return conflict.Runner.RunOpts(ctx, dir, opts, name, args...)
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

// Astra M37: a merge-tree exit 1 whose output was cut short, or that came
// after the cut was stopped, is no conflict; nor is a stopped integration
// fetch a finding, nor an unfinished work-branch fetch "not pushed". Each is
// an error, with nothing published or recorded.
func TestCutLaneTreatsAnUnansweredMergeTreeOrFetchAsAnError(t *testing.T) {
	t.Parallel()
	conflicted := runner.Result{Stdout: strings.Repeat("a", 40) + "\nb.txt\n", ExitCode: 1}
	missingRef := runner.Result{Stderr: "fatal: couldn't find remote ref refs/heads/wb-task", ExitCode: 128}
	for name, run := range map[string]unansweredGit{
		"merge-tree cut short":      {match: "merge-tree", result: conflicted, err: exitedUnanswered(runner.ErrOutputIncomplete)},
		"merge-tree stopped":        {match: "merge-tree", result: conflicted, err: exitedUnanswered(context.Canceled)},
		"integration fetch stopped": {match: "+refs/heads/integration/d:", result: runner.Result{ExitCode: 1}, err: exitedUnanswered(context.Canceled)},
		// Even naming a missing ref, a work-branch fetch git did not finish
		// answering says nothing about origin: no "push it first".
		"work fetch cut short": {match: "+refs/heads/wb-task:", result: missingRef, err: exitedUnanswered(runner.ErrOutputIncomplete)},
		"work fetch stopped":   {match: "+refs/heads/wb-task:", result: missingRef, err: exitedUnanswered(context.Canceled)},
	} {
		fixture := newCutFixture(t)
		options := fixture.options()
		run.Runner = runner.New()
		options.run = run
		result, err := CutLane(context.Background(), options)
		if err == nil || result.Finding != "" || fixture.originLanes() != "" || len(fixture.cuts) != 0 {
			t.Errorf("%s: result = %+v err = %v", name, result, err)
		}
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
	options.record = func(context.Context, string, string, string, worktrees.LaneCut) error {
		return errors.New("journal locked")
	}
	if _, err := CutLane(ctx, options); err == nil || !strings.Contains(err.Error(), "published") {
		t.Fatalf("record failure = %v", err)
	}
}

func TestCutLaneSurfacesPortAndGitFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.recorded = func(string, string) ([]worktrees.LaneCut, error) { return nil, errors.New("journal unreadable") }
	if _, err := CutLane(ctx, options); err == nil {
		t.Fatal("an unreadable Work Log was ignored")
	}
	// M26: a recorded lane commit that is not a SHA-1 object ID is an
	// error, never a lane the integration branch merely lacks.
	options.recorded = func(string, string) ([]worktrees.LaneCut, error) {
		return []worktrees.LaneCut{{Lane: "lane/wb-task/1", LaneSHA: strings.Repeat("a", 64), WorkHead: fixture.base, Integration: "integration/d"}}, nil
	}
	if _, err := CutLane(ctx, options); err == nil || !strings.Contains(err.Error(), "not a SHA-1 object ID") {
		t.Fatalf("an unsupported recorded object ID read as absent: %v", err)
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
		{"ls-remote --symref origin HEAD", 0},
		{"fetch --quiet origin +refs/heads/main:", 0},
		{"--grep=^Wb-Lane", 0},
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
	cuts := []worktrees.LaneCut{{Lane: first.Lane, LaneSHA: first.LaneSHA, WorkHead: first.WorkHead}}
	// The lane is merged only into main, which is not the default (trunk).
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", fixture.base)
	gateGit(t, fixture.work, "merge", "--quiet", "--no-ff", "--no-edit", first.LaneSHA)
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/main", fixture.base+":refs/heads/trunk")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	gateGit(t, fixture.origin, "symbolic-ref", "HEAD", "refs/heads/trunk")
	trunk, err := fetchDefaultBranch(ctx, git)
	if err != nil || trunk != "refs/remotes/origin/trunk" {
		t.Fatalf("default branch = %q (%v)", trunk, err)
	}
	if reason, err := syncNeeded(ctx, git, cuts, fixture.base, trunk, "integration/d", "wb-task", first.WorkHead); err != nil || reason != "" {
		t.Fatalf("a lane outside the default branch needed a sync: %q %v", reason, err)
	}
	failing := batchGit{run: failOn("rev-parse --verify --quiet "+first.LaneSHA, 1), dir: fixture.work}
	if _, err := syncNeeded(ctx, failing, cuts, fixture.base, trunk, "integration/d", "wb-task", first.WorkHead); err == nil {
		t.Error("a failing read of the default branch was swallowed")
	}
	// An origin whose HEAD is detached names no default: nothing merged.
	gateGit(t, fixture.origin, "update-ref", "--no-deref", "HEAD", fixture.base)
	if trunk, err = fetchDefaultBranch(ctx, git); err != nil || trunk != "" {
		t.Fatalf("a detached origin HEAD named %q (%v)", trunk, err)
	}
	if reason, err := syncNeeded(ctx, git, cuts, fixture.base, trunk, "integration/d", "wb-task", first.WorkHead); err != nil || reason != "" {
		t.Fatalf("an origin without a default branch needed a sync: %q %v", reason, err)
	}
}

// TestCutLaneReadsMergedCutsFromHistoryWhenTheWorkLogMissedThem is Astra's
// journal-loss sequence (M21): lane 1 is published but its record fails, it
// merges, and the work branch moves on without syncing. The cut reads lane 1
// from the integration history, so the next cut is refused, and once lane
// 1's ref is deleted its number is still never reused.
func TestCutLaneReadsMergedCutsFromHistoryWhenTheWorkLogMissedThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.record = func(context.Context, string, string, string, worktrees.LaneCut) error {
		return errors.New("journal append failed")
	}
	first, err := CutLane(ctx, options)
	if err == nil || first.LaneSHA == "" || len(fixture.cuts) != 0 {
		t.Fatalf("a failed record: %+v %v, recorded %+v", first, err, fixture.cuts)
	}
	fixture.integrate(first.LaneSHA)
	gateGit(t, fixture.work, "rm", "--quiet", "b.txt")
	fixture.commit("g.txt", "g\n", "feat: g replaces b")
	fixture.push()
	lanes := fixture.originLanes()
	if result, err := CutLane(ctx, fixture.options()); err != nil || result.Finding != LaneCutSync || !strings.Contains(result.Reason, first.Lane) {
		t.Fatalf("a cut missing an unrecorded merged lane: %+v %v", result, err)
	}
	if got := fixture.originLanes(); got != lanes {
		t.Fatalf("a refused cut pushed: %s", got)
	}
	fixture.sync()
	gateGit(t, fixture.origin, "update-ref", "-d", "refs/heads/"+first.Lane)
	if result := mustCut(t)(CutLane(ctx, fixture.options())); result.Lane != "lane/wb-task/2" {
		t.Fatalf("a deleted, unrecorded lane's number was reused: %s", result.Lane)
	}

	// The unrecorded lane reached only origin's default branch (main).
	trunk := newCutFixture(t)
	options = trunk.options()
	options.record = func(context.Context, string, string, string, worktrees.LaneCut) error {
		return errors.New("journal append failed")
	}
	first, _ = CutLane(ctx, options)
	gateGit(t, trunk.work, "switch", "--quiet", "--detach", trunk.base)
	gateGit(t, trunk.work, "merge", "--quiet", "--no-ff", "--no-edit", first.LaneSHA)
	gateGit(t, trunk.work, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	gateGit(t, trunk.work, "switch", "--quiet", "wb-task")
	if result, err := CutLane(ctx, trunk.options()); err != nil || result.Finding != LaneCutSync || !strings.Contains(result.Reason, "reached origin/main") {
		t.Fatalf("a cut missing an unrecorded lane on the default branch: %+v %v", result, err)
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

// TestCutLaneRefusesARepositoryWhoseObjectsAreNotSHA1 is Astra M26: a cut
// the Work Log could not read back (a SHA-256 repository) is refused before
// anything is published or recorded.
func TestCutLaneRefusesARepositoryWhoseObjectsAreNotSHA1(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	origin, work := filepath.Join(root, "origin.git"), filepath.Join(root, "work")
	gateGit(t, root, "init", "--quiet", "--bare", "--object-format=sha256", origin)
	gateGit(t, root, "init", "--quiet", "--object-format=sha256", "-b", "wb-task", work)
	gateGit(t, work, "config", "user.name", "WB Test")
	gateGit(t, work, "config", "user.email", "wb@example.test")
	gateGit(t, work, "remote", "add", "origin", origin)
	for index, file := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(work, file), []byte(file+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		gateGit(t, work, "add", "-A")
		gateGit(t, work, "commit", "--quiet", "-m", "commit "+file)
		if index == 0 {
			gateGit(t, work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
		}
	}
	gateGit(t, work, "push", "--quiet", "origin", "HEAD:refs/heads/wb-task")
	options := LaneCutOptions{ProjectsRoot: "/projects", Worktree: work, Integration: "integration/d", run: runner.New(),
		resolve: func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
			return worktrees.LaneCutWorktree{Root: work, Task: "wb-task", Branch: "wb-task"}, nil
		},
		lock: func([]string, string) (func(), error) { return func() {}, nil },
		record: func(context.Context, string, string, string, worktrees.LaneCut) error {
			t.Error("a SHA-256 cut was recorded")
			return nil
		},
		recorded: func(string, string) ([]worktrees.LaneCut, error) { return nil, nil },
	}
	result, err := CutLane(context.Background(), options)
	if err != nil || result.Finding != LaneCutInvalid || !strings.Contains(result.Reason, "SHA-1") {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if lanes := gateGit(t, work, "ls-remote", "origin", "refs/heads/lane/*"); lanes != "" {
		t.Fatalf("a SHA-256 cut was published: %s", lanes)
	}
}
