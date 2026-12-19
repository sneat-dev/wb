//go:build e2e

package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

// TestE2ELaneCutsRecordAndResolveAgainstACreatedTask runs the lane-cut
// journal ports against a real WB task: the worktree resolves to its task,
// a recorded cut reads back, and only that exact lane at that SHA, of that
// task and repository, is a recorded cut.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutsRecordAndResolveAgainstACreatedTask(t *testing.T) {
	fixture := newGitFixture(t)
	ctx := context.Background()
	created, err := Create(ctx, []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: "lane-task", WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	worktree := created[0].WorktreeDir
	resolved, err := ResolveLaneCutWorktree(ctx, fixture.projectsRoot, worktree)
	if err != nil || resolved.Task != "lane-task" || resolved.Branch != created[0].Branch || resolved.BaseSHA != created[0].BaseSHA {
		t.Fatalf("resolved = %+v err = %v", resolved, err)
	}
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLaneCutWorktree(ctx, loop, worktree); err == nil {
		t.Fatal("a worktree resolved against an unresolvable projects root")
	}
	sha := gitTestOutput(t, worktree, "rev-parse", "HEAD")
	cut := LaneCut{Lane: "lane/lane-task/1", LaneSHA: sha, WorkHead: sha, Integration: "integration/d"}
	for range 2 {
		if err := RecordLaneCut(ctx, fixture.projectsRoot, worktree, "lane-task", cut); err != nil {
			t.Fatal(err)
		}
	}
	if cuts, err := LaneCuts(worktree, "lane-task"); err != nil || len(cuts) != 1 || cuts[0] != cut {
		t.Fatalf("cuts = %+v err = %v", cuts, err)
	}
	other := strings.Repeat("b", 40)
	for _, probe := range []struct {
		repository, lane, sha string
		want                  bool
	}{
		{"acme/app", cut.Lane, sha, true},
		{"ACME/App", cut.Lane, sha, true},
		{"acme/app", cut.Lane, other, false},
		{"acme/app", "lane/lane-task/2", sha, false},
		{"acme/app", "lane/other-task/1", sha, false},
		{"acme/other", cut.Lane, sha, false},
		{"acme/app", "alias", sha, false},
	} {
		if got, err := RecordedLaneCut(fixture.projectsRoot, probe.repository, probe.lane, probe.sha); err != nil || got != probe.want {
			t.Errorf("RecordedLaneCut(%s, %s, %s) = %v, %v; want %v", probe.repository, probe.lane, probe.sha[:7], got, err, probe.want)
		}
	}
	// A Work Log that cannot be read proves nothing and says so.
	journal, err := os.OpenFile(filepath.Join(worktree, ".wb", "local", "worklog", "events.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.WriteString("not json\n"); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := RecordedLaneCut(fixture.projectsRoot, "acme/app", cut.Lane, sha); err == nil {
		t.Fatal("an unreadable Work Log read as no cut")
	}
	// Only the named task's Work Log is read: another task's torn journal
	// does not stand in the way of verifying its lanes.
	second, err := Create(ctx, []string{"acme/app"}, CreateOptions{ProjectsRoot: fixture.projectsRoot, Operation: "other-task", WorkLog: WorkLogOptions{Model: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	otherCut := LaneCut{Lane: "lane/other-task/1", LaneSHA: sha, WorkHead: sha, Integration: "integration/d"}
	if err := RecordLaneCut(ctx, fixture.projectsRoot, second[0].WorktreeDir, "other-task", otherCut); err != nil {
		t.Fatal(err)
	}
	if got, err := RecordedLaneCut(fixture.projectsRoot, "acme/app", otherCut.Lane, sha); err != nil || !got {
		t.Fatalf("another task's torn Work Log hid a recorded cut: %v, %v", got, err)
	}
}

// TestE2ELaneCutTakesCleanupsTaskLockInEveryLayout is Astra M6: in the
// repository-local, central and shared-root layouts the cut holds the lock
// under the root cleanup selects for the task and under the root wb worktree
// retire selects (they differ in the central and shared stores), and each
// excludes the cut. The cut and cleanup both use cleanupTaskLockRoot on the
// task's listing, and the cut and retire both use lifecycleTaskLockRoot, so a
// checkout in a retired home's legacy layout follows by construction.
//
//nolint:paralleltest // the git fixture pins HOME, WB_PROJECTS_ROOT and XDG_CONFIG_HOME with t.Setenv.
func TestE2ELaneCutTakesCleanupsTaskLockInEveryLayout(t *testing.T) {
	for _, layout := range []string{"repository-local", "central", "shared"} {
		//nolint:paralleltest // each layout sets XDG_CONFIG_HOME with t.Setenv on the process-wide git fixture.
		t.Run(layout, func(t *testing.T) {
			fixture := newGitFixture(t)
			configHome := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", configHome)
			config := "version: 1\nworktrees:\n  store: " + layout + "\n"
			if layout == "shared" {
				config = "version: 1\nworktrees:\n  root: " + filepath.Join(t.TempDir(), "shared") + "\n"
			}
			mustWriteBranchConfig(t, filepath.Join(configHome, "wb", "worktrees.yaml"), config)
			ctx := context.Background()
			created, err := Create(ctx, []string{"acme/app"}, CreateOptions{
				ProjectsRoot: fixture.projectsRoot, Operation: "locked-task", WorkLog: WorkLogOptions{Model: "unknown"},
			})
			if err != nil {
				t.Fatal(err)
			}
			resolved, err := ResolveLaneCutWorktree(ctx, fixture.projectsRoot, created[0].WorktreeDir)
			if err != nil {
				t.Fatal(err)
			}
			listed, err := List(ctx, ListOptions{ProjectsRoot: fixture.projectsRoot, Task: "locked-task", Workers: 1})
			if err != nil || len(listed) != 1 {
				t.Fatalf("list = %+v err = %v", listed, err)
			}
			resolution, err := wbhome.Resolve(fixture.projectsRoot)
			if err != nil {
				t.Fatal(err)
			}
			selections := cleanupTaskSelections(CleanupOutcome{Results: []CleanupResult{{ListResult: listed[0]}}}, resolution.Write.Home)
			if len(selections) != 1 || selections[0].Task != "locked-task" {
				t.Fatalf("selections = %+v", selections)
			}
			// wb worktree retire locks the task where Retire does.
			retireRoot := lifecycleTaskLockRoot(resolution.Write.Home, wbhome.Layout{WorktreesRoot: listed[0].WorktreesRoot, Local: listed[0].Local})
			for _, other := range []string{selections[0].WorktreesRoot, retireRoot} {
				release, err := LockLaneCutTask(resolved.LockRoots, resolved.Task)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := acquireCleanupTaskAtOrCreate(other, "locked-task"); !errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
					t.Fatalf("a lock under %s took the task while a cut under %q held it: %v", other, resolved.LockRoots, err)
				}
				release()
				held, err := acquireCleanupTaskAtOrCreate(other, "locked-task")
				if err != nil {
					t.Fatalf("%s could not take the released task: %v", other, err)
				}
				if _, err := LockLaneCutTask(resolved.LockRoots, resolved.Task); !errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
					t.Fatalf("a cut took the task while %s held it: %v", other, err)
				}
				_ = held.lock.release()
				held.close()
			}
		})
	}
}

// TestE2ELaneCutTasksIsolatesEachTasksWorkLogAndFollowsRelocations lists a
// task's cuts at the checkout its settled relocation leads to, reports a task
// whose relocation or Work Log cannot be read without hiding the others,
// lists a claim seen in two homes once, and filters to one task on request.
func TestE2ELaneCutTasksIsolatesEachTasksWorkLogAndFollowsRelocations(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), ".wb")
	record := func(task string) string {
		worktree, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		gitTest(t, worktree, "init")
		if _, err := recordWorkLogWithHooks(home, task, CreateResult{
			Repository: "acme/app", WorktreeDir: worktree, Branch: task, Base: "main", BaseSHA: strings.Repeat("a", 40),
		}, WorkLogOptions{EffortID: task, RunID: "run-" + task, AgentID: "codex-1", Model: "unknown"}, workLogPublicationHooks{}); err != nil {
			t.Fatal(err)
		}
		return worktree
	}
	cut := func(worktree, lane string) {
		if _, _, err := appendLocalEvent(worktree, LocalWorkLogEvent{ID: "lane-cut-" + strings.ReplaceAll(lane, "/", "-"), Type: LocalEventLaneCut, Message: "cut " + lane,
			Extra: map[string]any{"lane": lane, "lane_sha": strings.Repeat("b", 40), "work_head": strings.Repeat("c", 40), "integration": "integration/d"}}); err != nil {
			t.Fatal(err)
		}
	}
	moved := record("moved-task")
	relocated := record("relocated-target")
	cut(relocated, "lane/moved-task/1")
	broken := record("broken-task")
	pending := record("pending-task")
	plain := record("plain-task")
	cut(plain, "lane/plain-task/1")
	record("uncut-task")
	resolve := func(_ string, claim workLogClaim) (settledRelocation, error) {
		switch claim.Worktree {
		case moved:
			return settledRelocation{workLogRelocationResolution: workLogRelocationResolution{repository: claim.Repository, worktree: relocated}}, nil
		case broken:
			return settledRelocation{workLogRelocationResolution: workLogRelocationResolution{repository: claim.Repository, worktree: filepath.Join(t.TempDir(), "gone")}}, nil
		case pending:
			return settledRelocation{}, errors.New("relocation op-1 is pending")
		}
		return settledRelocation{workLogRelocationResolution: workLogRelocationResolution{repository: claim.Repository, worktree: claim.Worktree}}, nil
	}
	twice := func(visit func(string) error) error {
		if err := visit(home); err != nil {
			return err
		}
		return visit(home)
	}
	tasks, err := laneCutTasks(twice, resolve, "acme/app", "")
	if err != nil {
		t.Fatal(err)
	}
	byTask := map[string]LaneCutTask{}
	for _, task := range tasks {
		if _, seen := byTask[task.Task]; seen {
			t.Fatalf("task %s listed twice", task.Task)
		}
		byTask[task.Task] = task
	}
	if got := byTask["moved-task"]; got.Err != nil || got.Worktree != relocated || len(got.Cuts) != 1 {
		t.Errorf("moved task = %+v", got)
	}
	if got := byTask["plain-task"]; got.Err != nil || len(got.Cuts) != 1 {
		t.Errorf("plain task = %+v", got)
	}
	if got := byTask["broken-task"]; got.Err == nil {
		t.Errorf("broken task = %+v", got)
	}
	if got := byTask["pending-task"]; got.Err == nil || !strings.Contains(got.Err.Error(), "relocation op-1 is pending") {
		t.Errorf("pending task = %+v", got)
	}
	if _, listed := byTask["uncut-task"]; listed || len(byTask) != 5 {
		t.Errorf("tasks = %+v", byTask)
	}
	if only, err := laneCutTasks(twice, resolve, "acme/app", "plain-task"); err != nil || len(only) != 1 || only[0].Task != "plain-task" {
		t.Errorf("filtered tasks = %+v, %v", only, err)
	}
	if other, err := laneCutTasks(twice, resolve, "acme/other", ""); err != nil || len(other) != 0 {
		t.Errorf("another repository's tasks = %+v, %v", other, err)
	}
}
