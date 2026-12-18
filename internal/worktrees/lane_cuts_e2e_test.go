//go:build e2e

package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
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

// TestE2ELaneCutReceiptRetiresUnderTheCutLock retires a task through a
// lane-cut receipt and shows a cut attempted mid-retirement is refused, then
// that every rejected receipt keeps the checkout.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptRetiresUnderTheCutLock(t *testing.T) {
	fixture := newGitFixture(t)
	ctx := context.Background()
	created, err := Create(ctx, []string{"acme/app"}, CreateOptions{ProjectsRoot: fixture.projectsRoot, Operation: "receipt-task", WorkLog: WorkLogOptions{Model: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	worktree, branch := created[0].WorktreeDir, created[0].Branch
	if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("feature\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTestOutput(t, worktree, "add", "feature.txt")
	gitTestOutput(t, worktree, "commit", "--quiet", "-m", "feature")
	head := gitTestOutput(t, worktree, "rev-parse", "HEAD")
	gitTestOutput(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch, "HEAD:refs/heads/lane/receipt-task/1", "HEAD:refs/heads/lane/receipt-task/2", "HEAD:refs/heads/lane/receipt-task/4")
	cuts := []LaneCut{
		{Lane: "lane/receipt-task/1", LaneSHA: head, WorkHead: head},
		{Lane: "lane/receipt-task/2", LaneSHA: head, WorkHead: head},
		{Lane: "lane/receipt-task/3", LaneSHA: head, WorkHead: head},
		{Lane: "lane/receipt-task/4", LaneSHA: head, WorkHead: head},
	}
	for _, cut := range cuts {
		if err := RecordLaneCut(ctx, fixture.projectsRoot, worktree, cut); err != nil {
			t.Fatal(err)
		}
	}
	// Lane 2 moved on origin after it was recorded, lane 3 is already gone
	// and origin refuses to delete lane 4.
	gitTestOutput(t, worktree, "push", "--quiet", "--force", "origin", created[0].BaseSHA+":refs/heads/lane/receipt-task/2")
	hook := "#!/bin/sh\nwhile read old new ref; do [ \"$ref\" = refs/heads/lane/receipt-task/4 ] && exit 1; done\nexit 0\n"
	if err := testenv.WriteExecutableFile(filepath.Join(fixture.remote, "hooks", "pre-receive"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	installPullRequestResponses(t, "[]", "")
	resolved, err := ResolveLaneCutWorktree(ctx, fixture.projectsRoot, worktree)
	if err != nil {
		t.Fatal(err)
	}
	receipt := LaneCutReceipt{Repository: "acme/app", Task: "receipt-task", Worktree: worktree, Cut: cuts[3], Merge: head}
	cleanup := func(receipt LaneCutReceipt, hook func(string)) (CleanupOutcome, error) {
		return Cleanup(ctx, CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"receipt-task"}, ExactRepository: "acme/app",
			DeleteRemote: true, Apply: true, Workers: 1, LaneCutReceipts: []LaneCutReceipt{receipt}, beforeCleanupWorktreeRemoval: hook})
	}
	for _, rejected := range []struct {
		receipt LaneCutReceipt
		reason  string
	}{
		{LaneCutReceipt{Repository: "acme/other", Task: "receipt-task", Worktree: worktree, Cut: cuts[3], Merge: head}, "not the receipt's task"},
		{LaneCutReceipt{Repository: "acme/app", Task: "receipt-task", Worktree: worktree, Cut: cuts[2], Merge: head}, "no longer the last cut"},
	} {
		outcome, err := cleanup(rejected.receipt, nil)
		if err != nil || len(outcome.Results) != 1 || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, rejected.reason) {
			t.Fatalf("receipt %+v: outcome %+v err %v", rejected.receipt, outcome.Results, err)
		}
	}
	// The heads cleanup lists must both equal the last cut's work head.
	listed := ListResult{Repository: "acme/app", Task: "receipt-task", WorktreeDir: worktree, Branch: branch, HeadSHA: head, RemoteHeadSHA: head}
	for _, moved := range []struct {
		local, remote, reason string
	}{
		{created[0].BaseSHA, head, "the work branch is at"},
		{head, created[0].BaseSHA, "origin/" + branch + " is at"},
	} {
		entry := listed
		entry.HeadSHA, entry.RemoteHeadSHA = moved.local, moved.remote
		if _, rejection := laneCutReceiptRejection(receipt, entry); !strings.Contains(rejection, moved.reason) {
			t.Errorf("heads %s/%s: rejection %q", moved.local, moved.remote, rejection)
		}
	}
	if cuts, rejection := laneCutReceiptRejection(receipt, listed); rejection != "" || len(cuts) != 4 {
		t.Fatalf("an exact receipt was rejected: %q", rejection)
	}
	var midCut error
	outcome, err := cleanup(receipt, func(string) {
		_, midCut = LockLaneCutTask(resolved.LockRoots, resolved.Task)
	})
	if err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("outcome %+v err %v", outcome.Results, err)
	}
	if !errors.Is(midCut, worktreeclaims.ErrOperationLockHeld) {
		t.Fatalf("a cut during retirement took the task lock: %v", midCut)
	}
	result := outcome.Results[0]
	if strings.Join(result.LanesRetired, " ") != "lane/receipt-task/1" || len(result.LaneResidue) != 2 ||
		!strings.Contains(result.LaneResidue[0], "lane/receipt-task/2 is at") || !strings.HasPrefix(result.LaneResidue[1], "lane/receipt-task/4: ") {
		t.Fatalf("lanes retired %v, residue %v", result.LanesRetired, result.LaneResidue)
	}
	if lanes := gitTestOutput(t, fixture.canonical, "ls-remote", "origin", "refs/heads/lane/*", "refs/heads/"+branch); strings.Contains(lanes, "lane/receipt-task/1") || strings.Contains(lanes, branch+"\n") || !strings.Contains(lanes, "lane/receipt-task/2") {
		t.Fatalf("origin after retirement:\n%s", lanes)
	}
}

func TestE2ELaneCutReceiptRejectsAnUnreadableWorkLogAndRetiresNoLaneUnreachable(t *testing.T) {
	t.Parallel()
	if _, rejection := laneCutReceiptRejection(LaneCutReceipt{}, ListResult{WorktreeDir: filepath.Join(t.TempDir(), "gone")}); !strings.Contains(rejection, "Work Log is unreadable") {
		t.Fatalf("rejection = %q", rejection)
	}
	// A receipt for another checkout leaves the entry's own evidence alone.
	entry := ListResult{WorktreeDir: t.TempDir(), IntegratedAtOrigin: true}
	applyLaneCutReceipts([]LaneCutReceipt{{Worktree: t.TempDir()}}, &entry)
	if !entry.IntegratedAtOrigin || entry.AbsorbedByRejection != "" {
		t.Fatalf("another checkout's receipt changed the entry: %+v", entry)
	}
	retired, residue := retireRecordedLanes(context.Background(), t.TempDir(), []LaneCut{{Lane: "lane/t/1", LaneSHA: strings.Repeat("a", 40)}})
	if len(retired) != 0 || len(residue) != 1 || !strings.HasPrefix(residue[0], "lane/t/1: ") {
		t.Fatalf("retired %v residue %v", retired, residue)
	}
}
