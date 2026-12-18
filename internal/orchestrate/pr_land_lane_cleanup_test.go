package orchestrate

import (
	"context"
	"errors"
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
	task := worktrees.LaneCutTask{Task: "wb-task", Worktree: fixture.work, Cuts: []worktrees.LaneCut{{Lane: first.Lane, LaneSHA: first.LaneSHA, WorkHead: first.WorkHead}}}
	other := worktrees.LaneCutTask{Task: "other", Worktree: fixture.work, Cuts: []worktrees.LaneCut{{Lane: "lane/other/1", LaneSHA: fixture.base}}}
	options := func(run runner.Runner, tasks func(string, string) ([]worktrees.LaneCutTask, error), outcome worktrees.CleanupOutcome, err error) PullRequestLandOptions {
		return PullRequestLandOptions{Repository: "acme/app", run: run, laneCleanup: &laneCleanupPorts{tasks: tasks,
			cleanup: func(context.Context, worktrees.CleanupOptions) (worktrees.CleanupOutcome, error) { return outcome, err }}}
	}
	listed := func(string, string) ([]worktrees.LaneCutTask, error) {
		return []worktrees.LaneCutTask{other, task}, nil
	}
	for _, probe := range []struct {
		options PullRequestLandOptions
		want    string
	}{
		{options(failOn(tip+"^1", 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the promotion's commits could not be read"},
		{options(failOn("rev-list "+fixture.base, 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the promotion's commits could not be read"},
		{options(runner.New(), func(string, string) ([]worktrees.LaneCutTask, error) { return nil, errors.New("claims unreadable") }, worktrees.CleanupOutcome{}, nil), "lane cleanup: the lane-cut tasks could not be listed"},
		{options(failOn("merge-base --is-ancestor", 0), listed, worktrees.CleanupOutcome{}, nil), "kept lane-cut task wb-task: git merge-base"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Applied: true}}}, errors.New("report unwritable")), "retired lane-cut task wb-task; report unwritable"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{}, nil), "kept lane-cut task wb-task: cleanup retired no checkout of acme/app"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Reason: "worktree has local changes"}}}, nil), "kept lane-cut task wb-task: worktree has local changes"},
		{options(runner.New(), listed, worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Applied: true, LaneResidue: []string{"lane/wb-task/1: refused"}}}}, nil), "retired lane-cut task wb-task; left lane/wb-task/1: refused"},
	} {
		judged := retireLandedLaneTasks(ctx, probe.options, fixture.work, tip)
		if len(judged) != 1 || judged[0].Line() != probe.want && !strings.HasPrefix(judged[0].Line(), probe.want) {
			t.Errorf("judged %+v, want %q", judged, probe.want)
		}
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
