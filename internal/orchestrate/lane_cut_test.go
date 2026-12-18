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
		lock: func(string, string) (func(), error) { return func() {}, nil },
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
	if result.Lane != "lane/wb-task/1" || result.WorkHead != head || result.Task != "wb-task" || result.MergeBase != "" {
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
	if second.Lane != "lane/wb-task/2" || second.MergeBase != "" {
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

func TestCutLaneUsesTheNewestMergedCutsWorkHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	// Cut 2 is never merged; a fix to a line cut 1 added follows.
	fixture.commit("d.txt", "d\n", "fix: round two")
	fixture.push()
	mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.commit("b.txt", "b, fixed\n", "fix: round three")
	fixture.push()
	third := mustCut(t)(CutLane(ctx, fixture.options()))
	if third.Lane != "lane/wb-task/3" || third.MergeBase != first.WorkHead {
		t.Fatalf("third = %+v, want merge base %s", third, first.WorkHead)
	}
	// The skipped cut 2's content is carried with the fix.
	if got := gateGit(t, fixture.origin, "show", third.LaneSHA+":d.txt"); got != "d" {
		t.Fatalf("lane 3 d.txt = %q", got)
	}
	if got := gateGit(t, fixture.origin, "show", third.LaneSHA+":b.txt"); got != "b, fixed" {
		t.Fatalf("lane 3 b.txt = %q", got)
	}
	// Once cut 3 merges too, the newest merged cut gives the base.
	fixture.integrate(third.LaneSHA)
	fixture.commit("e.txt", "e\n", "fix: round four")
	fixture.push()
	if fourth := mustCut(t)(CutLane(ctx, fixture.options())); fourth.MergeBase != third.WorkHead {
		t.Fatalf("fourth = %+v, want merge base %s", fourth, third.WorkHead)
	}
}

func TestCutLaneAfterAMergedLaneMergesFromThatCutsWorkHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	// A review fix to the very line the merged lane added: against the
	// integration branch alone the squashed lane and the work branch share no
	// history, so this would be an add/add conflict.
	fixture.commit("b.txt", "b, fixed\n", "fix: review round")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	if second.MergeBase != first.WorkHead {
		t.Fatalf("merge base = %s, want the merged cut's work head %s", second.MergeBase, first.WorkHead)
	}
	if got := gateGit(t, fixture.origin, "show", second.LaneSHA+":b.txt"); got != "b, fixed" {
		t.Fatalf("lane b.txt = %q", got)
	}
	if diff := gateGit(t, fixture.origin, "diff", "--name-only", "integration/d", second.LaneSHA); diff != "b.txt" {
		t.Fatalf("the second lane changes %q, want only b.txt", diff)
	}
}

func TestCutLaneKeepsARevertMadeAfterAMergedCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	gateGit(t, fixture.work, "rm", "--quiet", "c.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "-m", "revert: drop c")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	if files := gateGit(t, fixture.origin, "ls-tree", "--name-only", second.LaneSHA); strings.Contains(files, "c.txt") {
		t.Fatalf("the revert was lost: lane files %q", files)
	}
}

func TestCutLaneUsesTheRealMergeBaseOnceTheWorkBranchMergedTheLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.integrate(first.LaneSHA)
	// The integration branch adds f.txt, the work branch merges it, then the
	// integration branch reverts it and the work branch adds g.txt.
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	fixture.commit("f.txt", "f\n", "integration adds f")
	withF := gateGit(t, fixture.work, "rev-parse", "HEAD")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "rm", "--quiet", "f.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "-m", "integration reverts f")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	gateGit(t, fixture.work, "merge", "--quiet", "--no-edit", withF)
	fixture.commit("g.txt", "g\n", "work adds g")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	files := gateGit(t, fixture.origin, "ls-tree", "--name-only", second.LaneSHA)
	if second.MergeBase != "" || strings.Contains(files, "f.txt") || !strings.Contains(files, "g.txt") {
		t.Fatalf("merge base %q, lane files %q", second.MergeBase, files)
	}
}

func TestCutLaneUsesTheRealMergeBaseWhenTheMergedCutPredatesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	// The integration branch adds f.txt (I) before the first cut, so that
	// cut's work head W does not hold I.
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	fixture.commit("f.txt", "f\n", "integration adds f")
	withF := gateGit(t, fixture.work, "rev-parse", "HEAD")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	// The work branch merges I; the integration branch merges the lane and
	// then reverts f.txt; the work branch adds g.txt.
	gateGit(t, fixture.work, "merge", "--quiet", "--no-edit", withF)
	fixture.integrate(first.LaneSHA)
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	gateGit(t, fixture.work, "rm", "--quiet", "f.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "-m", "integration reverts f")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	fixture.commit("g.txt", "g\n", "work adds g")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	files := gateGit(t, fixture.origin, "ls-tree", "--name-only", second.LaneSHA)
	if second.MergeBase != "" || strings.Contains(files, "f.txt") || !strings.Contains(files, "g.txt") {
		t.Fatalf("merge base %q, lane files %q: the revert of f.txt was lost", second.MergeBase, files)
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
	if second := mustCut(t)(CutLane(ctx, fixture.options())); second.Lane != "lane/wb-task/2" || second.MergeBase != "" {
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
	options.lock = func(string, string) (func(), error) { return nil, worktreeclaims.ErrOperationLockHeld }
	if result, err := CutLane(context.Background(), options); err != nil || result.Finding != LaneCutBusy {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	options.lock = func(string, string) (func(), error) { return nil, errors.New("home unwritable") }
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
	fixture.commit("b.txt", "b, fixed\n", "fix: review round")
	fixture.push()
	recorded := append([]worktrees.LaneCut(nil), fixture.cuts...)
	for _, failure := range []struct {
		match string
		nth   int
	}{
		{"rev-parse HEAD", 0},
		{"fetch --quiet origin +refs/heads/wb-task:", 0},
		{"^{commit}", 0},
		{"rev-parse --verify --quiet " + first.LaneSHA, 0},
		{"merge-base --is-ancestor " + first.LaneSHA, 0},
		{"rev-parse --verify --quiet " + first.WorkHead, 0},
		{"merge-base --is-ancestor " + first.WorkHead + " HEAD", 0},
		{"merge-base " + tip + " HEAD", 0},
		{"merge-base --is-ancestor " + fixture.base + " " + first.WorkHead, 0},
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

func TestMergedCutBaseSkipsCutsThatCannotBeTheBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	tip := fixture.integrate(first.LaneSHA)
	git := batchGit{run: runner.New(), dir: fixture.work}
	// A newer malformed record, and a newer merged lane whose work head HEAD
	// lacks, are skipped for the older merged cut.
	valid := worktrees.LaneCut{Lane: "lane/wb-task/1", LaneSHA: first.LaneSHA, WorkHead: first.WorkHead}
	for _, newer := range []worktrees.LaneCut{
		{Lane: "lane/wb-task/2", LaneSHA: "short", WorkHead: first.WorkHead},
		{Lane: "lane/wb-task/2", LaneSHA: first.LaneSHA, WorkHead: tip},
	} {
		if base, err := mergedCutBase(ctx, git, []worktrees.LaneCut{valid, newer}, tip); err != nil || base != first.WorkHead {
			t.Fatalf("newer %+v gave base %q (%v)", newer, base, err)
		}
	}
	// Against the base commit the lane is unmerged, so origin's default
	// branch is consulted: trunk, not main.
	unmerged := []worktrees.LaneCut{{Lane: "lane/wb-task/1", LaneSHA: first.LaneSHA, WorkHead: first.WorkHead}}
	gateGit(t, fixture.work, "push", "--quiet", "origin", fixture.base+":refs/heads/trunk", tip+":refs/heads/main")
	gateGit(t, fixture.origin, "symbolic-ref", "HEAD", "refs/heads/trunk")
	if base, err := mergedCutBase(ctx, git, unmerged, fixture.base); err != nil || base != "" {
		t.Fatalf("a lane merged only into a branch that is not the default gave base %q (%v)", base, err)
	}
	gateGit(t, fixture.work, "push", "--quiet", "origin", tip+":refs/heads/trunk")
	if base, err := mergedCutBase(ctx, git, unmerged, fixture.base); err != nil || base != first.WorkHead {
		t.Fatalf("a lane merged into the default branch gave base %q (%v)", base, err)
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
		if _, err := mergedCutBase(ctx, failing, unmerged, fixture.base); err == nil {
			t.Errorf("a failing %q was swallowed", failure.match)
		}
	}
	// An origin whose HEAD is detached names no default: nothing merged.
	gateGit(t, fixture.origin, "update-ref", "--no-deref", "HEAD", fixture.base)
	if base, err := mergedCutBase(ctx, git, unmerged, fixture.base); err != nil || base != "" {
		t.Fatalf("an origin without a default branch gave base %q (%v)", base, err)
	}
}

func TestFirstCommitSubjectFallsBackToTheMergeBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	git := batchGit{run: runner.New(), dir: fixture.work}
	for _, base := range []string{"", strings.Repeat("f", 40)} {
		subject, err := firstCommitSubject(ctx, git, base, "refs/remotes/origin/main")
		if err != nil || subject != "feat: the first work commit" {
			t.Fatalf("base %q: subject = %q err = %v", base, subject, err)
		}
	}
	head := gateGit(t, fixture.work, "rev-parse", "HEAD")
	if subject, err := firstCommitSubject(ctx, git, head, "refs/remotes/origin/main"); err != nil || subject != "fix: a follow-up" {
		t.Fatalf("no commits after base: subject = %q err = %v", subject, err)
	}
	for _, failure := range []struct{ base, match string }{
		{head, "rev-parse --verify"},
		{"", "merge-base HEAD"},
		{"", "rev-list --reverse"},
	} {
		failing := batchGit{run: failOn(failure.match, 0), dir: fixture.work}
		if _, err := firstCommitSubject(ctx, failing, failure.base, "refs/remotes/origin/main"); err == nil {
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
