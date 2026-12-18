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
		if err := RecordLaneCut(ctx, fixture.projectsRoot, worktree, cut); err != nil {
			t.Fatal(err)
		}
	}
	if cuts, err := LaneCuts(worktree); err != nil || len(cuts) != 1 || cuts[0] != cut {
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
}

// TestE2ELaneCutTakesCleanupsTaskLockInEveryLayout is Astra M6: in the
// repository-local, central and shared-root layouts the cut's lock root is
// the root cleanup selects for the task, and each excludes the other. Both
// use cleanupTaskLockRoot on the task's listing, so a checkout in a retired
// home's legacy layout follows by construction.
//
//nolint:paralleltest // the git fixture pins HOME, WB_PROJECTS_ROOT and XDG_CONFIG_HOME with t.Setenv.
func TestE2ELaneCutTakesCleanupsTaskLockInEveryLayout(t *testing.T) {
	for _, layout := range []string{"repository-local", "central", "shared"} {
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
			cleanupRoot := selections[0].WorktreesRoot
			release, err := LockLaneCutTask(resolved.LockRoot, resolved.Task)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := acquireCleanupTaskAtOrCreate(cleanupRoot, "locked-task"); !errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
				t.Fatalf("cleanup under %s took the task while a cut under %s held it: %v", cleanupRoot, resolved.LockRoot, err)
			}
			release()
			held, err := acquireCleanupTaskAtOrCreate(cleanupRoot, "locked-task")
			if err != nil {
				t.Fatalf("cleanup could not take the released task: %v", err)
			}
			if _, err := LockLaneCutTask(resolved.LockRoot, resolved.Task); !errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
				t.Fatalf("a cut took the task while cleanup held it: %v", err)
			}
			_ = held.lock.release()
			held.close()
		})
	}
}
