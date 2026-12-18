package orchestrate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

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
		{options(failOn("rev-list "+tip+"^1", 0), listed, worktrees.CleanupOutcome{}, nil), "lane cleanup: the landing could not be read against origin/main: git rev-list"},
		{options(runner.New(), func(string, string) ([]worktrees.LaneCutTask, error) { return nil, errors.New("claims unreadable") }, worktrees.CleanupOutcome{}, nil), "lane cleanup: the lane-cut tasks could not be listed"},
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
	// The receipt it hands cleanup names origin's default branch and URL.
	var handed worktrees.CleanupOptions
	pinned := laneCleanupPorts{tasks: listed, cleanup: func(_ context.Context, options worktrees.CleanupOptions) (worktrees.CleanupOutcome, error) {
		handed = options
		return worktrees.CleanupOutcome{Results: []worktrees.CleanupResult{{Applied: true}}}, nil
	}}
	retireLandedLaneTasks(ctx, runner.New(), pinned, into("main"))
	if len(handed.LaneCutReceipts) != 1 || handed.LaneCutReceipts[0].DefaultBranch != "main" || handed.LaneCutReceipts[0].OriginURL != fixture.origin || handed.LaneCutReceipts[0].Cut != task.Cuts[0] {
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
	// A landing with no recorded server commit judges no task.
	unrecorded := into("main")
	unrecorded.landed = ""
	if judged := retireLandedLaneTasks(ctx, runner.New(), pinned, unrecorded); len(judged) != 1 || judged[0].Line() != "lane cleanup: the landing's exact server commit was not recorded; no lane-cut task was judged" {
		t.Errorf("an unrecorded landing judged %+v", judged)
	}
	// Only a task's last cut selects it: a task whose earlier cut landed but
	// whose last did not is not judged.
	recut := worktrees.LaneCutTask{Task: "wb-task", Worktree: fixture.work, Cuts: append(append([]worktrees.LaneCut{}, task.Cuts...), worktrees.LaneCut{Lane: "lane/wb-task/2", LaneSHA: fixture.base})}
	lastOnly := laneCleanupPorts{tasks: func(string, string) ([]worktrees.LaneCutTask, error) { return []worktrees.LaneCutTask{recut}, nil }, cleanup: pinned.cleanup}
	if judged := retireLandedLaneTasks(ctx, runner.New(), lastOnly, into("main")); len(judged) != 0 {
		t.Errorf("a task whose last cut did not land judged %+v", judged)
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
	missing := WorktreeMergeReceipt{Repository: "not a repository"}
	retireWorktreeLandLaneTasksFor(ctx, WorktreeMergeLandOptions{ProjectsRoot: t.TempDir(), laneCleanup: true}, &missing)
	if judged := missing.LaneCleanup; len(judged) != 1 || !strings.HasPrefix(judged[0].Line(), "lane cleanup: the canonical clone could not be found") {
		t.Errorf("a missing canonical clone judged %+v", judged)
	}
}
