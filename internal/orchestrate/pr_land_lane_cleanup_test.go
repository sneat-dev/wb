package orchestrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func TestExactLaneMergeFindsOnlyAnExactSecondParentMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	tip := fixture.integrate(first.LaneSHA)
	cut := worktrees.LaneCut{Lane: first.Lane, LaneSHA: first.LaneSHA, WorkHead: first.WorkHead}
	git := batchGit{run: runner.New(), dir: fixture.work}
	if merge, reason, err := exactLaneMerge(ctx, git, cut, tip); err != nil || reason != "" || merge != tip {
		t.Fatalf("merge %q reason %q err %v", merge, reason, err)
	}
	if _, reason, err := exactLaneMerge(ctx, batchGit{run: conflictRunner{runner.New()}, dir: fixture.work}, cut, tip); err != nil || !strings.Contains(reason, "a tree other than git merge-tree gives") {
		t.Fatalf("a conflicted merge-tree gave reason %q err %v", reason, err)
	}
	// A conflicted merge-tree never matches, even when the merge committed
	// exactly its conflicted tree.
	conflicted := treeConflictRunner{Runner: runner.New(), tree: gateGit(t, fixture.work, "rev-parse", tip+"^{tree}")}
	if _, reason, err := exactLaneMerge(ctx, batchGit{run: conflicted, dir: fixture.work}, cut, tip); err != nil || !strings.Contains(reason, "a tree other than git merge-tree gives") {
		t.Fatalf("a conflicted merge-tree with the merge's own tree gave reason %q err %v", reason, err)
	}
	// A merge that has the lane as its first parent did not bring it in.
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", fixture.base)
	if err := os.WriteFile(filepath.Join(fixture.work, "side.txt"), []byte("side\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gateGit(t, fixture.work, "add", "side.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "-m", "side")
	side := gateGit(t, fixture.work, "rev-parse", "HEAD")
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", first.LaneSHA)
	gateGit(t, fixture.work, "merge", "--quiet", "--no-ff", "--no-edit", side)
	firstParent := gateGit(t, fixture.work, "rev-parse", "HEAD")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	if _, reason, err := exactLaneMerge(ctx, git, cut, firstParent); err != nil || !strings.Contains(reason, "never entered") {
		t.Fatalf("a first-parent merge: reason %q err %v", reason, err)
	}
	// The lane itself is in history but entered by no merge.
	if _, reason, err := exactLaneMerge(ctx, git, cut, first.LaneSHA); err != nil || !strings.Contains(reason, "never entered") {
		t.Fatalf("reason %q err %v", reason, err)
	}
	for _, match := range []string{"merge-base --is-ancestor", "rev-list --parents", "merge-tree", tip + "^{tree}"} {
		if _, _, err := exactLaneMerge(ctx, batchGit{run: failOn(match, 0), dir: fixture.work}, cut, tip); err == nil {
			t.Errorf("a failing %q was swallowed", match)
		}
	}
}

func TestRetireLandedLaneTasksReportsWhatItCouldNotJudge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	tip := fixture.integrate(first.LaneSHA)
	gateGit(t, fixture.work, "push", "--quiet", "origin", tip+":refs/heads/main")
	task := worktrees.LaneCutTask{Task: "wb-task", Worktree: fixture.work, Cuts: []worktrees.LaneCut{{Lane: first.Lane, LaneSHA: first.LaneSHA, WorkHead: first.WorkHead}}}
	other := worktrees.LaneCutTask{Task: "other", Worktree: fixture.work, Cuts: []worktrees.LaneCut{{Lane: "lane/other/1", LaneSHA: fixture.base}}}
	type probeOptions struct {
		run   runner.Runner
		ports *laneCleanupPorts
	}
	options := func(run runner.Runner, tasks func(string, string) ([]worktrees.LaneCutTask, error), outcome worktrees.CleanupOutcome, err error) probeOptions {
		return probeOptions{run: run, ports: &laneCleanupPorts{tasks: tasks,
			cleanup: func(context.Context, worktrees.CleanupOptions) (worktrees.CleanupOutcome, error) { return outcome, err }}}
	}
	into := func(base string) landedRange {
		return landedRange{projectsRoot: "/projects", repository: "acme/app", canonical: fixture.work, base: base, landed: tip}
	}
	listed := func(string, string) ([]worktrees.LaneCutTask, error) {
		return []worktrees.LaneCutTask{other, task}, nil
	}
	for _, probe := range []struct {
		options probeOptions
		want    string
	}{
		{options(failOn("ls-remote --symref origin HEAD", 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: origin's default branch could not be read"},
		{options(failOn("remote get-url origin", 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the landing could not be read against origin/main: git remote"},
		{options(failOn("fetch --quiet origin +refs/heads/main:refs/remotes/origin/main", 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the landing could not be read against origin/main: git fetch"},
		{options(failOn("rev-parse --verify refs/remotes/origin/main", 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the landing could not be read against origin/main: git rev-parse"},
		{options(failOn("merge-base --is-ancestor "+tip, 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the landing could not be read against origin/main: git merge-base"},
		{options(failOn("rev-list "+tip+"^1", 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the landing could not be read against origin/main: git rev-list"},
		{options(runner.New(), func(string, string) ([]worktrees.LaneCutTask, error) { return nil, errors.New("claims unreadable") }, worktrees.CleanupOutcome{}, nil), "lane cleanup: the lane-cut tasks could not be listed"},
		{options(failOn("merge-base --is-ancestor "+first.LaneSHA, 0), listed, worktrees.CleanupOutcome{}, nil), "kept lane-cut task wb-task: git merge-base"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Applied: true}}}, errors.New("report unwritable")), "retired lane-cut task wb-task; report unwritable"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{}, nil), "kept lane-cut task wb-task: cleanup retired no checkout of acme/app"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Reason: "worktree has local changes"}}}, nil), "kept lane-cut task wb-task: worktree has local changes"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Applied: true, LanesRetired: []string{"lane/wb-task/1"}}}}, nil), "retired lane-cut task wb-task and lane/wb-task/1"},
	} {
		judged := retireLandedLaneTasks(ctx, probe.options.run, resolveLaneCleanupPorts(probe.options.ports), into("main"))
		if len(judged) != 1 || judged[0].Line() != probe.want && !strings.HasPrefix(judged[0].Line(), probe.want) {
			t.Errorf("judged %+v, want %q", judged, probe.want)
		}
	}
	// The receipt it hands cleanup pins origin's default tip and URL.
	var handed worktrees.CleanupOptions
	pinned := laneCleanupPorts{tasks: listed, cleanup: func(_ context.Context, options worktrees.CleanupOptions) (worktrees.CleanupOutcome, error) {
		handed = options
		return worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Applied: true}}}, nil
	}}
	retireLandedLaneTasks(ctx, runner.New(), pinned, into("main"))
	if len(handed.LaneCutReceipts) != 1 || handed.LaneCutReceipts[0].DefaultBranch != "main" || handed.LaneCutReceipts[0].DefaultTip != tip || handed.LaneCutReceipts[0].OriginURL != fixture.origin || handed.LaneCutReceipts[0].Merge != tip {
		t.Errorf("handed cleanup %+v", handed.LaneCutReceipts)
	}
	// A task whose Work Log cannot be read is kept and reported, and the
	// others are still judged.
	broken := func(string, string) ([]worktrees.LaneCutTask, error) {
		return []worktrees.LaneCutTask{{Task: "broken", Err: errors.New("journal torn")}, task}, nil
	}
	if judged := retireLandedLaneTasks(ctx, runner.New(), laneCleanupPorts{tasks: broken, cleanup: pinned.cleanup}, into("main")); len(judged) != 2 || judged[0].Line() != "kept lane-cut task broken: its Work Log could not be read: journal torn" || !judged[1].Retired {
		t.Errorf("a broken Work Log judged %+v", judged)
	}
	// A landing with no recorded server commit, or one origin's default
	// branch does not hold, judges no task.
	for landed, want := range map[string]string{
		"": "lane cleanup: the landing's exact server commit was not recorded; no lane-cut task was judged",
		gateGit(t, fixture.work, "rev-parse", "HEAD"): "lane cleanup: landing ",
	} {
		probe := into("main")
		probe.landed = landed
		if judged := retireLandedLaneTasks(ctx, runner.New(), pinned, probe); len(judged) != 1 || !strings.HasPrefix(judged[0].Line(), want) || judged[0].Task != "" {
			t.Errorf("landing %q judged %+v", landed, judged)
		}
	}
	// Only what the exact landing brought in is judged: a later landing on
	// top of the lane's judges nothing unless its recorded boundary reaches
	// back past the lane.
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", tip)
	later := fixture.commit("later.txt", "later\n", "chore: a later landing")
	gateGit(t, fixture.work, "push", "--quiet", "origin", later+":refs/heads/main")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	afterLane := into("main")
	afterLane.landed = later
	if judged := retireLandedLaneTasks(ctx, runner.New(), pinned, afterLane); len(judged) != 0 {
		t.Errorf("a later landing judged %+v", judged)
	}
	afterLane.boundary = fixture.base
	if judged := retireLandedLaneTasks(ctx, runner.New(), pinned, afterLane); len(judged) != 1 || judged[0].Task != "wb-task" {
		t.Errorf("a landing bounded before the lane judged %+v", judged)
	}
	// A promotion into a branch other than origin's default judges no task,
	// and neither does one when origin names no default.
	cleanupCalled := false
	never := laneCleanupPorts{tasks: listed,
		cleanup: func(context.Context, worktrees.CleanupOptions) (worktrees.CleanupOutcome, error) {
			cleanupCalled = true
			return worktrees.CleanupOutcome{}, nil
		}}
	judged := retireLandedLaneTasks(ctx, runner.New(), never, into("release"))
	if len(judged) != 1 || judged[0].Line() != "lane cleanup: the landing went into release, not origin's default branch main; no lane-cut task was judged" {
		t.Errorf("a promotion into release judged %+v", judged)
	}
	gateGit(t, fixture.origin, "update-ref", "--no-deref", "HEAD", fixture.base)
	if judged := retireLandedLaneTasks(ctx, runner.New(), never, into("main")); len(judged) != 1 || judged[0].Line() != "lane cleanup: origin names no default branch; no lane-cut task was judged" {
		t.Errorf("an origin with no default branch judged %+v", judged)
	}
	if cleanupCalled {
		t.Error("cleanup ran for a landing outside origin's default branch")
	}
	// wb worktree land without a canonical clone judges nothing.
	if judged := retireWorktreeLandLaneTasks(ctx, t.TempDir(), WorktreeMergeReceipt{Repository: "not a repository"}); len(judged) != 1 || !strings.HasPrefix(judged[0].Line(), "lane cleanup: the canonical clone could not be found") {
		t.Errorf("a missing canonical clone judged %+v", judged)
	}
}

// treeConflictRunner answers merge-tree with a conflict whose tree is tree.
type treeConflictRunner struct {
	runner.Runner
	tree string
}

func (conflict treeConflictRunner) Run(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
	if strings.Contains(strings.Join(args, " "), "merge-tree") {
		return runner.Result{Stdout: conflict.tree + "\nb.txt\n", ExitCode: 1}, errors.New("exit status 1")
	}
	return conflict.Runner.Run(ctx, dir, name, args...)
}
