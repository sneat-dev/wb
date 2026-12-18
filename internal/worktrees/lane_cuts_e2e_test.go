//go:build e2e

package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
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
	// Only the named task's Work Log is read: another task's torn journal
	// does not stand in the way of verifying its lanes.
	second, err := Create(ctx, []string{"acme/app"}, CreateOptions{ProjectsRoot: fixture.projectsRoot, Operation: "other-task", WorkLog: WorkLogOptions{Model: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	otherCut := LaneCut{Lane: "lane/other-task/1", LaneSHA: sha, WorkHead: sha}
	if err := RecordLaneCut(ctx, fixture.projectsRoot, second[0].WorktreeDir, otherCut); err != nil {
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

// laneReceiptFixture is a task checkout with one pushed work commit and
// recorded cuts of real lane commits carrying its work head, the last merged
// into origin's main, on an origin named by a path ending in acme/app.git.
type laneReceiptFixture struct {
	*gitFixture
	task, worktree, branch, head, base, origin string
	cuts                                       []LaneCut
}

// newLaneReceiptFixture builds a laneReceiptFixture with lanes cuts, each
// pushed; agentPID is the owner PID WB records for the checkout.
func newLaneReceiptFixture(t *testing.T, task string, lanes int, agentPID string) *laneReceiptFixture {
	t.Helper()
	t.Setenv(EnvAgentPID, agentPID)
	git := newGitFixture(t)
	origin := filepath.Join(filepath.Dir(git.remote), "named", "acme", "app.git")
	if err := os.MkdirAll(filepath.Dir(origin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(git.remote, origin); err != nil {
		t.Fatal(err)
	}
	gitTestOutput(t, git.canonical, "remote", "set-url", "origin", origin)
	ctx := context.Background()
	created, err := Create(ctx, []string{"acme/app"}, CreateOptions{ProjectsRoot: git.projectsRoot, Operation: task, WorkLog: WorkLogOptions{Model: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	fixture := &laneReceiptFixture{gitFixture: git, task: task, worktree: created[0].WorktreeDir, branch: created[0].Branch, base: created[0].BaseSHA, origin: origin}
	if err := os.WriteFile(filepath.Join(fixture.worktree, "feature.txt"), []byte("feature\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTestOutput(t, fixture.worktree, "add", "feature.txt")
	gitTestOutput(t, fixture.worktree, "commit", "--quiet", "-m", "feature")
	fixture.head = gitTestOutput(t, fixture.worktree, "rev-parse", "HEAD")
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "origin", "HEAD:refs/heads/"+fixture.branch)
	for n := 1; n <= lanes; n++ {
		cut := LaneCut{Lane: fmt.Sprintf("lane/%s/%d", task, n), LaneSHA: fixture.laneCommit(t, n, fixture.head), WorkHead: fixture.head}
		gitTestOutput(t, fixture.worktree, "push", "--quiet", "origin", cut.LaneSHA+":refs/heads/"+cut.Lane)
		if err := RecordLaneCut(ctx, git.projectsRoot, fixture.worktree, cut); err != nil {
			t.Fatal(err)
		}
		fixture.cuts = append(fixture.cuts, cut)
	}
	if lanes > 0 {
		gitTestOutput(t, git.canonical, "merge", "--quiet", "--no-ff", "--no-edit", fixture.cuts[lanes-1].LaneSHA)
		gitTestOutput(t, git.canonical, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	}
	installPullRequestResponses(t, "[]", "")
	return fixture
}

// laneCommit is a lane commit numbered n on the base, carrying the work
// head's tree, whose Wb-Work-Head trailer names workHead.
func (fixture *laneReceiptFixture) laneCommit(t *testing.T, n int, workHead string) string {
	t.Helper()
	return gitTestOutput(t, fixture.worktree, "commit-tree", fixture.head+"^{tree}", "-p", fixture.base, "-m", fmt.Sprintf("lane %d", n), "-m", "Wb-Work-Head: "+workHead)
}

// receipt is the receipt for the last cut.
func (fixture *laneReceiptFixture) receipt(t *testing.T) LaneCutReceipt {
	t.Helper()
	return LaneCutReceipt{Repository: "acme/app", Task: fixture.task, Worktree: fixture.worktree, Cut: fixture.cuts[len(fixture.cuts)-1],
		DefaultBranch: "main", OriginURL: fixture.origin}
}

// commit writes files in dir, deleting each whose content is "", commits
// them as message and returns the commit.
func (fixture *laneReceiptFixture) commit(t *testing.T, dir, message string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if content == "" {
			gitTestOutput(t, dir, "rm", "--quiet", "--", name)
			continue
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		gitTestOutput(t, dir, "add", "--", name)
	}
	gitTestOutput(t, dir, "commit", "--quiet", "--allow-empty", "-m", message)
	return gitTestOutput(t, dir, "rev-parse", "HEAD")
}

// land commits files on origin's main, as a lane merge or a later edit
// would leave it.
func (fixture *laneReceiptFixture) land(t *testing.T, message string, files map[string]string) {
	t.Helper()
	fixture.commit(t, fixture.canonical, message, files)
	gitTestOutput(t, fixture.canonical, "push", "--quiet", "origin", "HEAD:refs/heads/main")
}

// sync merges origin's main into the work branch.
func (fixture *laneReceiptFixture) sync(t *testing.T) {
	t.Helper()
	gitTestOutput(t, fixture.worktree, "fetch", "--quiet", "origin", "main")
	gitTestOutput(t, fixture.worktree, "merge", "--quiet", "--no-edit", "FETCH_HEAD")
}

// cut pushes the work branch and records one more cut of it.
func (fixture *laneReceiptFixture) cut(t *testing.T) LaneCutReceipt {
	t.Helper()
	fixture.head = gitTestOutput(t, fixture.worktree, "rev-parse", "HEAD")
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "--force", "origin", "HEAD:refs/heads/"+fixture.branch)
	n := len(fixture.cuts) + 1
	cut := LaneCut{Lane: fmt.Sprintf("lane/%s/%d", fixture.task, n), LaneSHA: fixture.laneCommit(t, n, fixture.head), WorkHead: fixture.head}
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "origin", cut.LaneSHA+":refs/heads/"+cut.Lane)
	if err := RecordLaneCut(context.Background(), fixture.projectsRoot, fixture.worktree, cut); err != nil {
		t.Fatal(err)
	}
	fixture.cuts = append(fixture.cuts, cut)
	return fixture.receipt(t)
}

func (fixture *laneReceiptFixture) originSHA(t *testing.T, branch string) string {
	t.Helper()
	fields := strings.Fields(gitTestOutput(t, fixture.canonical, "ls-remote", "origin", "refs/heads/"+branch))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func (fixture *laneReceiptFixture) cleanup(receipt LaneCutReceipt, adjust func(*CleanupOptions)) (CleanupOutcome, error) {
	options := CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{fixture.task}, ExactRepository: "acme/app",
		DeleteRemote: true, Apply: true, Workers: 1, LaneCutReceipts: []LaneCutReceipt{receipt}}
	if adjust != nil {
		adjust(&options)
	}
	return Cleanup(context.Background(), options)
}

// assertKept fails unless the checkout, its work branch on origin and every
// lane in lanes are still there.
func (fixture *laneReceiptFixture) assertKept(t *testing.T, lanes ...string) {
	t.Helper()
	if _, err := os.Stat(fixture.worktree); err != nil {
		t.Fatalf("the kept checkout is gone: %v", err)
	}
	if fixture.originSHA(t, fixture.branch) != fixture.head {
		t.Fatalf("origin/%s was deleted from a kept task", fixture.branch)
	}
	for _, lane := range lanes {
		if fixture.originSHA(t, lane) == "" {
			t.Fatalf("%s was deleted from a kept task", lane)
		}
	}
}

// TestE2ELaneCutReceiptRetiresUnderTheCutLock retires a task through a
// lane-cut receipt, deleting its lanes still on origin, and shows a cut
// attempted mid-retirement is refused and every rejected receipt keeps the
// checkout.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptRetiresUnderTheCutLock(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "receipt-task", 3, "")
	ctx := context.Background()
	// Lane 3 is already gone from origin.
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "origin", ":refs/heads/lane/receipt-task/3")
	resolved, err := ResolveLaneCutWorktree(ctx, fixture.projectsRoot, fixture.worktree)
	if err != nil {
		t.Fatal(err)
	}
	receipt := fixture.receipt(t)
	unpinned := receipt
	unpinned.DefaultBranch = ""
	other := receipt
	other.Repository = "acme/other"
	earlier := receipt
	earlier.Cut = fixture.cuts[1]
	for _, rejected := range []struct {
		receipt LaneCutReceipt
		reason  string
	}{
		{other, "not the receipt's task"},
		{earlier, "no longer the last cut"},
		{unpinned, "names no default branch"},
	} {
		outcome, err := fixture.cleanup(rejected.receipt, nil)
		if err != nil || len(outcome.Results) != 1 || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, rejected.reason) {
			t.Fatalf("receipt %+v: outcome %+v err %v", rejected.receipt, outcome.Results, err)
		}
	}
	fixture.assertKept(t, "lane/receipt-task/1", "lane/receipt-task/2")
	// The heads cleanup lists must both equal the last cut's work head.
	base := gitTestOutput(t, fixture.worktree, "rev-parse", fixture.head+"^")
	listed := ListResult{Repository: "acme/app", Task: "receipt-task", WorktreeDir: fixture.worktree, CanonicalDir: fixture.canonical, Branch: fixture.branch, HeadSHA: fixture.head, RemoteHeadSHA: fixture.head}
	for _, moved := range []struct {
		local, remote, reason string
	}{
		{base, fixture.head, "the work branch is at"},
		{fixture.head, base, "origin/" + fixture.branch + " is at"},
	} {
		entry := listed
		entry.HeadSHA, entry.RemoteHeadSHA = moved.local, moved.remote
		if _, rejection := laneCutReceiptRejection(ctx, receipt, entry); !strings.Contains(rejection, moved.reason) {
			t.Errorf("heads %s/%s: rejection %q", moved.local, moved.remote, rejection)
		}
	}
	if cuts, rejection := laneCutReceiptRejection(ctx, receipt, listed); rejection != "" || len(cuts) != 3 {
		t.Fatalf("an exact receipt was rejected: %q", rejection)
	}
	var midCut error
	outcome, err := fixture.cleanup(receipt, func(options *CleanupOptions) {
		options.beforeCleanupWorktreeRemoval = func(string) { _, midCut = LockLaneCutTask(resolved.LockRoots, resolved.Task) }
	})
	if err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("outcome %+v err %v", outcome.Results, err)
	}
	if !errors.Is(midCut, worktreeclaims.ErrOperationLockHeld) {
		t.Fatalf("a cut during retirement took the task lock: %v", midCut)
	}
	if got := strings.Join(outcome.Results[0].LanesRetired, " "); got != "lane/receipt-task/1 lane/receipt-task/2" {
		t.Fatalf("lanes retired %q", got)
	}
	if lanes := gitTestOutput(t, fixture.canonical, "ls-remote", "origin", "refs/heads/lane/*", "refs/heads/"+fixture.branch); lanes != "" {
		t.Fatalf("origin after retirement:\n%s", lanes)
	}
}

// TestE2ELaneCutReceiptKeepsTheTaskWhileAnyLaneCannotGo keeps the whole task,
// deleting nothing, while one lane moved and another heads an open pull
// request, naming each.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptKeepsTheTaskWhileAnyLaneCannotGo(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "kept-task", 3, "")
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "--force", "origin", fixture.head+":refs/heads/lane/kept-task/1")
	repo := `{"full_name":"acme/app"}`
	installPullRequestResponses(t, `[{"number":9,"html_url":"https://github.com/acme/app/pull/9","state":"open","head":{"ref":"lane/kept-task/2","sha":"`+fixture.cuts[1].LaneSHA+`","repo":`+repo+`},"base":{"ref":"main","repo":`+repo+`}}]`, "kept-task%2F2")
	_, err := fixture.cleanup(fixture.receipt(t), nil)
	if err == nil || !strings.Contains(err.Error(), "lane/kept-task/1 is at") || !strings.Contains(err.Error(), "lane/kept-task/2 heads open pull request https://github.com/acme/app/pull/9") {
		t.Fatalf("cleanup err = %v", err)
	}
	fixture.assertKept(t, "lane/kept-task/1", "lane/kept-task/2", "lane/kept-task/3")
}

// TestE2ELaneCutReceiptResumesAnInterruptedLaneCleanup interrupts lane
// deletion after the first lane (origin refuses the second), keeping the
// task, then retires it on a rerun; a rerun with every lane already gone, as
// after an interruption before the seal, retires it too.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptResumesAnInterruptedLaneCleanup(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "resume-task", 2, "")
	hookPath := filepath.Join(fixture.remote, "hooks", "pre-receive")
	hook := "#!/bin/sh\nwhile read old new ref; do [ \"$ref\" = refs/heads/lane/resume-task/2 ] && exit 1; done\nexit 0\n"
	if err := testenv.WriteExecutableFile(hookPath, []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	receipt := fixture.receipt(t)
	outcome, err := fixture.cleanup(receipt, nil)
	if err == nil || !strings.Contains(err.Error(), "delete lane lane/resume-task/2") {
		t.Fatalf("interrupted cleanup: outcome %+v err %v", outcome.Results, err)
	}
	fixture.assertKept(t, "lane/resume-task/2")
	if fixture.originSHA(t, "lane/resume-task/1") != "" {
		t.Fatal("the lane deleted before the interruption came back")
	}
	if err := os.Remove(hookPath); err != nil {
		t.Fatal(err)
	}
	outcome, err = fixture.cleanup(receipt, nil)
	if err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied || strings.Join(outcome.Results[0].LanesRetired, " ") != "lane/resume-task/2" {
		t.Fatalf("resumed cleanup: outcome %+v err %v", outcome.Results, err)
	}

	gone := newLaneReceiptFixture(t, "gone-task", 2, "")
	gitTestOutput(t, gone.worktree, "push", "--quiet", "origin", ":refs/heads/lane/gone-task/1", ":refs/heads/lane/gone-task/2")
	if outcome, err := gone.cleanup(gone.receipt(t), nil); err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied || len(outcome.Results[0].LanesRetired) != 0 {
		t.Fatalf("cleanup with every lane gone: outcome %+v err %v", outcome.Results, err)
	}
}

// TestE2ELaneCutReceiptBindsOriginBeforeDeleting keeps the task, deleting
// nothing, when origin's push URL diverges from the origin the landing was
// judged through and when the canonical clone is substituted at the lane
// deletion itself.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptBindsOriginBeforeDeleting(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "bound-task", 1, "")
	receipt := fixture.receipt(t)
	gitTestOutput(t, fixture.canonical, "config", "remote.origin.pushurl", fixture.remote)
	if _, err := fixture.cleanup(receipt, nil); err == nil || !strings.Contains(err.Error(), "origin "+fixture.remote+" is not "+fixture.origin) {
		t.Fatalf("a divergent push URL: err = %v", err)
	}
	gitTestOutput(t, fixture.canonical, "config", "--unset", "remote.origin.pushurl")
	fixture.assertKept(t, "lane/bound-task/1")
	moved, external := fixture.canonical+"-moved", t.TempDir()
	_, err := fixture.cleanup(receipt, func(options *CleanupOptions) {
		options.afterCleanupGitAuthorization = func(operation string) {
			if operation != "delete lane" {
				return
			}
			if err := os.Rename(fixture.canonical, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(external, fixture.canonical); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err == nil || !strings.Contains(err.Error(), "canonical repository path changed before Git operation") {
		t.Fatalf("a substituted canonical clone: err = %v", err)
	}
	if fields := strings.Fields(gitTestOutput(t, moved, "ls-remote", "origin", "refs/heads/lane/bound-task/1")); len(fields) == 0 {
		t.Fatal("the lane was deleted through a substituted canonical clone")
	}
}

// TestE2ELaneCutReceiptKeepsACheckoutALiveSessionHolds keeps a task whose
// checkout a live session owns.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptKeepsACheckoutALiveSessionHolds(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "live-task", 1, strconv.Itoa(os.Getpid()))
	// The landing runs in another session than the live owner's.
	t.Setenv(EnvAgentPID, strconv.Itoa(os.Getppid()))
	outcome, err := fixture.cleanup(fixture.receipt(t), nil)
	if err != nil || len(outcome.Results) != 1 || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, "a live session holds the checkout") {
		t.Fatalf("outcome %+v err %v", outcome.Results, err)
	}
	fixture.assertKept(t, "lane/live-task/1")
}

// TestE2ELaneCutReceiptTakesTheLandingSessionsOwnCheckoutAsConsent retires a
// task whose only live owner is the landing's own session: subagents and the
// merger share the harness PID the session registered (Opus M21).
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptTakesTheLandingSessionsOwnCheckoutAsConsent(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "own-task", 1, strconv.Itoa(os.Getpid()))
	outcome, err := fixture.cleanup(fixture.receipt(t), nil)
	if err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("outcome %+v err %v", outcome.Results, err)
	}
	if _, err := os.Stat(fixture.worktree); !os.IsNotExist(err) {
		t.Fatalf("the checkout was kept: %v", err)
	}
}

// TestE2ELaneCutReceiptRejectsAWorkLogRecordingAnythingButTheTasksLanes
// rejects the whole receipt, deleting nothing, when any recorded cut is not
// lane/<task>/<positive integer>, names a lane twice, or does not carry the
// recorded work head.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptRejectsAWorkLogRecordingAnythingButTheTasksLanes(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "named-task", 1, "")
	ctx := context.Background()
	good := fixture.cuts[0]
	with := func(change func(*LaneCut)) LaneCut {
		cut := good
		change(&cut)
		return cut
	}
	for _, probe := range []struct {
		cuts []LaneCut
		want string
	}{
		{[]LaneCut{with(func(cut *LaneCut) { cut.Lane = "lane/other-task/1" })}, "not one of task named-task's lanes"},
		{[]LaneCut{with(func(cut *LaneCut) { cut.Lane = "lane/named-task/0" })}, "not one of task named-task's lanes"},
		{[]LaneCut{with(func(cut *LaneCut) { cut.Lane = "lane/named-task/01" })}, "not one of task named-task's lanes"},
		{[]LaneCut{with(func(cut *LaneCut) { cut.Lane = "main" })}, "not one of task named-task's lanes"},
		{[]LaneCut{good, good}, "records lane/named-task/1 more than once"},
		{[]LaneCut{with(func(cut *LaneCut) { cut.WorkHead = gitTestOutput(t, fixture.worktree, "rev-parse", fixture.head+"^") })}, "does not carry the recorded work head"},
		{[]LaneCut{with(func(cut *LaneCut) { cut.LaneSHA = fixture.head })}, "does not carry the recorded work head"},
		{[]LaneCut{with(func(cut *LaneCut) { cut.LaneSHA = strings.Repeat("e", 40) })}, "does not carry the recorded work head"},
	} {
		if rejection := recordedLanesRejection(ctx, fixture.canonical, "named-task", probe.cuts); !strings.Contains(rejection, probe.want) {
			t.Errorf("cuts %+v: rejection %q, want %q", probe.cuts, rejection, probe.want)
		}
	}
	if rejection := recordedLanesRejection(ctx, fixture.canonical, "named-task", fixture.cuts); rejection != "" {
		t.Fatalf("the task's own lane was rejected: %q", rejection)
	}
	// Through cleanup: a foreign lane recorded before the last cut rejects
	// the whole receipt and deletes nothing.
	foreign := LaneCut{Lane: "lane/other-task/1", LaneSHA: fixture.laneCommit(t, 9, fixture.head), WorkHead: fixture.head}
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "origin", foreign.LaneSHA+":refs/heads/"+foreign.Lane)
	last := LaneCut{Lane: "lane/named-task/2", LaneSHA: fixture.laneCommit(t, 2, fixture.head), WorkHead: fixture.head}
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "origin", last.LaneSHA+":refs/heads/"+last.Lane)
	for _, cut := range []LaneCut{foreign, last} {
		if err := RecordLaneCut(ctx, fixture.projectsRoot, fixture.worktree, cut); err != nil {
			t.Fatal(err)
		}
	}
	fixture.cuts = append(fixture.cuts, foreign, last)
	outcome, err := fixture.cleanup(fixture.receipt(t), nil)
	if err != nil || len(outcome.Results) != 1 || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, `"lane/other-task/1", which is not one of task named-task's lanes`) {
		t.Fatalf("outcome %+v err %v", outcome.Results, err)
	}
	fixture.assertKept(t, "lane/named-task/1", "lane/other-task/1", "lane/named-task/2")
}

func TestE2ELaneCutReceiptRejectsAnUnreadableWorkLog(t *testing.T) {
	t.Parallel()
	pinned := LaneCutReceipt{DefaultBranch: "main", OriginURL: "/origin/acme/app.git"}
	if _, rejection := laneCutReceiptRejection(context.Background(), pinned, ListResult{WorktreeDir: filepath.Join(t.TempDir(), "gone")}); !strings.Contains(rejection, "Work Log is unreadable") {
		t.Fatalf("rejection = %q", rejection)
	}
	// A receipt for another checkout leaves the entry's own evidence alone.
	entry := ListResult{WorktreeDir: t.TempDir(), IntegratedAtOrigin: true}
	applyLaneCutReceipts(context.Background(), []LaneCutReceipt{{Worktree: t.TempDir()}}, &entry)
	if !entry.IntegratedAtOrigin || entry.AbsorbedByRejection != "" {
		t.Fatalf("another checkout's receipt changed the entry: %+v", entry)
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
			Extra: map[string]any{"lane": lane, "lane_sha": strings.Repeat("b", 40), "work_head": strings.Repeat("c", 40)}}); err != nil {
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

// TestE2ELaneCutReceiptKeepsATaskWhoseWorkTheDefaultBranchDoesNotHold keeps
// the task, naming the path, whenever origin's main lacks any byte of the
// work, whatever history put it there: the lane merge reverted, a later edit,
// a later merge that kept "ours", a revert an exact later cut concealed (with
// the work branch synced, as Astra's B11), a lane squashed in then removed on
// the work branch, and a path whose name ends in a space (B12).
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptKeepsATaskWhoseWorkTheDefaultBranchDoesNotHold(t *testing.T) {
	for _, probe := range []struct {
		name, want string
		shape      func(*laneReceiptFixture) LaneCutReceipt
	}{
		{"reverted", "feature.txt", func(fixture *laneReceiptFixture) LaneCutReceipt {
			receipt := fixture.cut(t)
			fixture.land(t, "L1", map[string]string{"feature.txt": "feature\n"})
			gitTestOutput(t, fixture.canonical, "revert", "--quiet", "--no-edit", "HEAD")
			gitTestOutput(t, fixture.canonical, "push", "--quiet", "origin", "HEAD:refs/heads/main")
			return receipt
		}},
		{"edited", "feature.txt", func(fixture *laneReceiptFixture) LaneCutReceipt {
			fixture.land(t, "L1", map[string]string{"feature.txt": "feature\n"})
			fixture.land(t, "edit", map[string]string{"feature.txt": "edited\n"})
			return fixture.cut(t)
		}},
		{"kept ours", "feature.txt", func(fixture *laneReceiptFixture) LaneCutReceipt {
			before := gitTestOutput(t, fixture.canonical, "rev-parse", "HEAD")
			fixture.land(t, "L1", map[string]string{"feature.txt": "feature\n"})
			landed := gitTestOutput(t, fixture.canonical, "rev-parse", "HEAD")
			gitTestOutput(t, fixture.canonical, "reset", "--quiet", "--hard", before)
			gitTestOutput(t, fixture.canonical, "merge", "--quiet", "-s", "ours", "--no-edit", landed)
			gitTestOutput(t, fixture.canonical, "push", "--quiet", "origin", "HEAD:refs/heads/main")
			return fixture.cut(t)
		}},
		{"concealed revert", "feature.txt", func(fixture *laneReceiptFixture) LaneCutReceipt {
			fixture.land(t, "L1", map[string]string{"feature.txt": "feature\n"})
			fixture.sync(t)
			fixture.land(t, "revert L1", map[string]string{"feature.txt": ""})
			fixture.commit(t, fixture.worktree, "G", map[string]string{"g.txt": "g\n"})
			fixture.land(t, "L2", map[string]string{"g.txt": "g\n"})
			return fixture.cut(t)
		}},
		{"squashed then removed", "feature.txt", func(fixture *laneReceiptFixture) LaneCutReceipt {
			fixture.land(t, "L1 squashed", map[string]string{"feature.txt": "feature\n"})
			fixture.commit(t, fixture.worktree, "remove F, add G", map[string]string{"feature.txt": "", "g.txt": "g\n"})
			fixture.land(t, "L2", map[string]string{"g.txt": "g\n"})
			return fixture.cut(t)
		}},
		{"trailing space", "report ", func(fixture *laneReceiptFixture) LaneCutReceipt {
			fixture.commit(t, fixture.worktree, "report", map[string]string{"report ": "r\n", "keep.txt": "k\n"})
			fixture.land(t, "L1", map[string]string{"feature.txt": "feature\n", "report ": "r\n", "keep.txt": "k\n"})
			fixture.land(t, "drop the report", map[string]string{"report ": ""})
			return fixture.cut(t)
		}},
	} {
		t.Run(probe.name, func(t *testing.T) { //nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
			fixture := newLaneReceiptFixture(t, "held-task", 0, "")
			receipt := probe.shape(fixture)
			want := fmt.Sprintf("does not hold the work's %q", probe.want)
			if _, err := fixture.cleanup(receipt, nil); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("cleanup err = %v, want %q", err, want)
			}
			fixture.assertKept(t, receipt.Cut.Lane)
		})
	}
}

// TestE2ELaneCutReceiptJudgesOnlyWhatTheWorkItselfChanged retires a task
// whose clean sync merge brought in a path origin's main later changed, and
// keeps one whose sync merge resolved a path to content main does not hold.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptJudgesOnlyWhatTheWorkItselfChanged(t *testing.T) {
	clean := newLaneReceiptFixture(t, "clean-task", 0, "")
	clean.land(t, "other work", map[string]string{"x.txt": "x\n"})
	clean.sync(t)
	clean.land(t, "L1 and a later edit", map[string]string{"feature.txt": "feature\n", "x.txt": "x edited\n"})
	if outcome, err := clean.cleanup(clean.cut(t), nil); err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("a clean sync merge: outcome %+v err %v", outcome.Results, err)
	}

	resolved := newLaneReceiptFixture(t, "resolved-task", 0, "")
	resolved.land(t, "other work", map[string]string{"x.txt": "x\n"})
	gitTestOutput(t, resolved.worktree, "fetch", "--quiet", "origin", "main")
	gitTestOutput(t, resolved.worktree, "merge", "--quiet", "--no-commit", "FETCH_HEAD")
	resolved.commit(t, resolved.worktree, "sync, resolving x.txt", map[string]string{"x.txt": "resolved\n"})
	resolved.land(t, "L1", map[string]string{"feature.txt": "feature\n"})
	receipt := resolved.cut(t)
	if _, err := resolved.cleanup(receipt, nil); err == nil || !strings.Contains(err.Error(), `does not hold the work's "x.txt"`) {
		t.Fatalf("a resolved sync merge: err = %v", err)
	}
	resolved.assertKept(t, receipt.Cut.Lane)
}

// TestE2ELaneCutReceiptKeepsATaskNothingBounds keeps a task whose checkout
// records no base, whose work head does not descend from its base, or whose
// work changes nothing since it.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptKeepsATaskNothingBounds(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "unbound-task", 1, "")
	receipt := fixture.receipt(t)
	read := laneTestReader(fixture.canonical)
	entry := ListResult{WorktreeDir: fixture.worktree, CanonicalDir: fixture.canonical, laneReceipt: &receipt}
	orphan := gitTestOutput(t, fixture.worktree, "commit-tree", fixture.head+"^{tree}", "-m", "orphan")
	baseless := laneCopyWithoutBase(t, fixture.worktree)
	for _, probe := range []struct {
		name, workHead, worktree, want string
	}{
		{"no manifest", fixture.head, t.TempDir(), "manifest"},
		{"no base", fixture.head, baseless, "records no base"},
		{"not descended", orphan, fixture.worktree, "does not descend from its base"},
		{"unchanged", fixture.base, fixture.worktree, "changes nothing since its base"},
	} {
		probed := receipt
		probed.Cut.WorkHead = probe.workHead
		probedEntry := entry
		probedEntry.WorktreeDir, probedEntry.laneReceipt = probe.worktree, &probed
		if _, err := laneWorkInTip(context.Background(), probedEntry, read); err == nil || !strings.Contains(err.Error(), probe.want) {
			t.Errorf("%s: err = %v, want %q", probe.name, err, probe.want)
		}
	}
	if tip, err := laneWorkInTip(context.Background(), entry, read); err != nil || tip != fixture.originSHA(t, "main") {
		t.Fatalf("work main holds: tip %s err %v", tip, err)
	}
}

// laneCopyWithoutBase copies worktree's Work Log journal into a new
// directory with the manifest's base SHA blanked.
func laneCopyWithoutBase(t *testing.T, worktree string) string {
	t.Helper()
	copied := t.TempDir()
	if err := os.CopyFS(copied, os.DirFS(worktree)); err != nil {
		t.Fatal(err)
	}
	found := 0
	if err := filepath.WalkDir(copied, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.Name() != "manifest.yaml" {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found++
		return os.WriteFile(path, regexp.MustCompile(`(?m)^base_sha: .*$`).ReplaceAll(content, []byte(`base_sha: ""`)), 0o600)
	}); err != nil || found != 1 {
		t.Fatalf("manifests found %d: %v", found, err)
	}
	return copied
}

// retireAbsorbedBy runs wb worktree retire's cleanup for the task with
// --absorbed-by landing and requires the checkout gone.
func (fixture *laneReceiptFixture) retireAbsorbedBy(t *testing.T, landing string) {
	t.Helper()
	outcome, err := Cleanup(context.Background(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{fixture.task}, AbsorbedBy: landing, DeleteRemote: true, Apply: true, Workers: 1})
	if err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("retire --absorbed-by %s: outcome %+v err %v", landing, outcome.Results, err)
	}
	if _, err := os.Stat(fixture.worktree); !os.IsNotExist(err) {
		t.Fatalf("retire --absorbed-by kept the checkout: %v", err)
	}
}

// laneTestReader reads git's stdout in dir byte for byte.
func laneTestReader(dir string) func(...string) ([]byte, error) {
	return func(args ...string) ([]byte, error) {
		return exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	}
}

// TestE2ELaneCutReceiptStopsWhenTheProofFailsBetweenStages keeps the task,
// its origin work branch and its checkout, when origin's main drops the work
// after the lanes went (B13), and keeps the checkout when a live session takes
// custody mid-cleanup (M19).
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptStopsWhenTheProofFailsBetweenStages(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "racing-task", 1, "")
	dropped := false
	_, err := fixture.cleanup(fixture.receipt(t), func(options *CleanupOptions) {
		options.afterCleanupGitAuthorization = func(operation string) {
			if operation == "delete lane" && !dropped {
				dropped = true
				fixture.land(t, "drop the work", map[string]string{"feature.txt": ""})
			}
		}
	})
	if err == nil || !strings.Contains(err.Error(), `does not hold the work's "feature.txt"`) {
		t.Fatalf("main dropping the work mid-cleanup: err = %v", err)
	}
	fixture.assertKept(t)

	owned := newLaneReceiptFixture(t, "owned-task", 1, "")
	_, err = owned.cleanup(owned.receipt(t), func(options *CleanupOptions) {
		options.afterCleanupGitAuthorization = func(operation string) {
			if operation == "delete lane" {
				if _, err := recordOwner(owned.worktree, "", "racing-agent", "unknown", os.Getpid()); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	if err == nil || !strings.Contains(err.Error(), "a live session took custody") {
		t.Fatalf("custody taken mid-cleanup: err = %v", err)
	}
	if _, err := os.Stat(owned.worktree); err != nil {
		t.Fatalf("the checkout a live session took was removed: %v", err)
	}
}

// TestE2ELaneCutReceiptPushesEveryDeletionToTheJudgedOrigin deletes every
// lane and the work branch at the origin URL the landing was judged through
// even when origin's push URL changes after authorization (B9).
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptPushesEveryDeletionToTheJudgedOrigin(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "pinned-task", 2, "")
	decoy := filepath.Join(t.TempDir(), "decoy.git")
	gitTestOutput(t, fixture.canonical, "clone", "--quiet", "--mirror", fixture.origin, decoy)
	outcome, err := fixture.cleanup(fixture.receipt(t), func(options *CleanupOptions) {
		options.afterCleanupGitAuthorization = func(operation string) {
			if operation == "delete lane" {
				gitTestOutput(t, fixture.canonical, "config", "remote.origin.pushurl", decoy)
			}
		}
	})
	if err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("outcome %+v err %v", outcome.Results, err)
	}
	if listed := gitTestOutput(t, fixture.canonical, "ls-remote", fixture.origin, "refs/heads/lane/*", "refs/heads/"+fixture.branch); listed != "" {
		t.Fatalf("the judged origin still has:\n%s", listed)
	}
	for _, branch := range []string{"lane/pinned-task/1", "lane/pinned-task/2", fixture.branch} {
		if gitTestOutput(t, decoy, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch) == "" {
			t.Errorf("a deletion reached the substituted push URL: %s", branch)
		}
	}
}

// TestE2ELaneCutReceiptResumesAfterAnInterruptionAtEachStage retires a task
// whose cleanup stopped after its origin work branch deletion failed, and one
// whose lanes and origin work branch were already gone before the seal.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptResumesAfterAnInterruptionAtEachStage(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "stage-task", 1, "")
	hookPath := filepath.Join(fixture.remote, "hooks", "pre-receive")
	hook := "#!/bin/sh\nwhile read old new ref; do [ \"$ref\" = refs/heads/" + fixture.branch + " ] && exit 1; done\nexit 0\n"
	if err := testenv.WriteExecutableFile(hookPath, []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	receipt := fixture.receipt(t)
	if _, err := fixture.cleanup(receipt, nil); err == nil || !strings.Contains(err.Error(), "delete remote branch "+fixture.branch) {
		t.Fatalf("a refused work branch deletion: err = %v", err)
	}
	fixture.assertKept(t)
	if fixture.originSHA(t, "lane/stage-task/1") != "" {
		t.Fatal("the lane deleted before the interruption came back")
	}
	if err := os.Remove(hookPath); err != nil {
		t.Fatal(err)
	}
	if outcome, err := fixture.cleanup(receipt, nil); err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied || !outcome.Results[0].RemoteDeleted {
		t.Fatalf("resumed cleanup: outcome %+v err %v", outcome.Results, err)
	}

	gone := newLaneReceiptFixture(t, "unsealed-task", 1, "")
	gitTestOutput(t, gone.worktree, "push", "--quiet", "origin", ":refs/heads/lane/unsealed-task/1", ":refs/heads/"+gone.branch)
	if outcome, err := gone.cleanup(gone.receipt(t), nil); err != nil || len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("cleanup with every remote already gone: outcome %+v err %v", outcome.Results, err)
	}
	if _, err := os.Stat(gone.worktree); !os.IsNotExist(err) {
		t.Fatalf("the checkout was kept: %v", err)
	}
}

// laneGitFault fails the git calls whose arguments contain match and runs
// every other one.
type laneGitFault struct {
	runner.Runner
	match string
}

func (fault laneGitFault) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	if name == "git" && strings.Contains(strings.Join(args, " "), fault.match) {
		return runner.Result{ExitCode: 128}, errors.New("injected git failure")
	}
	return fault.Runner.RunOpts(ctx, dir, opts, name, args...)
}

// TestE2ELaneCutReceiptKeepsTheTaskWhenAnyProofCannotBeRead fails each read
// retireLaneCutRemotes makes, and each recheck of the canonical clone, and
// requires the task kept with nothing deleted.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptKeepsTheTaskWhenAnyProofCannotBeRead(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "unread-task", 1, "")
	receipt := fixture.receipt(t)
	entry := ListResult{Task: fixture.task, Repository: "acme/app", CanonicalDir: fixture.canonical, WorktreeDir: fixture.worktree,
		Branch: fixture.branch, HeadSHA: fixture.head, RemoteHeadSHA: fixture.head, laneReceipt: &receipt, laneCuts: fixture.cuts}
	deleted := 0
	denied := errors.New("canonical clone changed")
	// fault fails the check'th canonical check, the logCall'th work-path
	// read, every read whose command is read, or the pull request and
	// custody re-checks.
	type fault struct {
		check, logCall int
		read           string
		pulls, owned   error
	}
	cleanup := func(f fault) laneCleanup {
		checks, logs := 0, 0
		read := laneTestReader(fixture.canonical)
		return laneCleanup{
			validate: func() error {
				if checks++; checks == f.check {
					return denied
				}
				return nil
			},
			read: func(args ...string) ([]byte, error) {
				if args[0] == "log" {
					logs++
				}
				if args[0] == f.read || args[0] == "log" && logs == f.logCall {
					return nil, errors.New("injected read failure")
				}
				return read(args...)
			},
			deleteRef:    func(...string) error { deleted++; return nil },
			pullRequests: func() error { return f.pulls },
			owned:        func() error { return f.owned },
		}
	}
	for _, probe := range []struct {
		name, match string
		fault       fault
	}{
		{name: "first check", fault: fault{check: 1}},
		{name: "default tip", match: "fetch"},
		{name: "lane tip", match: "ls-remote origin refs/heads/lane/"},
		{name: "work paths", fault: fault{read: "log"}},
		{name: "tip paths", fault: fault{read: "diff"}},
		{name: "second check", fault: fault{check: 2}},
	} {
		ctx := context.Background()
		if probe.match != "" {
			ctx = withGitRunner(ctx, laneGitFault{Runner: runner.Real{}, match: probe.match})
		}
		probed := entry
		if retired, _, err := retireLaneCutRemotes(ctx, &probed, cleanup(probe.fault)); err == nil || retired != nil {
			t.Errorf("%s: retired %v err %v", probe.name, retired, err)
		}
	}
	if deleted != 0 {
		t.Fatalf("%d refs deleted before the lanes were judged", deleted)
	}
	// After the lanes go, a failed proof or re-check keeps the origin work
	// branch (or, after it, the checkout) and reports what went.
	for _, probe := range []struct {
		name          string
		fault         fault
		remoteDeleted bool
	}{
		{name: "proof before the work branch", fault: fault{logCall: 2}},
		{name: "pull requests", fault: fault{pulls: errors.New("listing unreadable")}},
		{name: "third check", fault: fault{check: 3}},
		{name: "proof before the seal", fault: fault{logCall: 3}, remoteDeleted: true},
		{name: "custody", fault: fault{owned: errors.New("taken")}, remoteDeleted: true},
	} {
		probed := entry
		retired, remoteDeleted, err := retireLaneCutRemotes(context.Background(), &probed, cleanup(probe.fault))
		if err == nil || len(retired) != 1 || remoteDeleted != probe.remoteDeleted || probed.RemoteHeadSHA == "" == !probe.remoteDeleted {
			t.Errorf("%s: retired %v remote deleted %t (%q) err %v", probe.name, retired, remoteDeleted, probed.RemoteHeadSHA, err)
		}
	}
	deleted = 0
	// A lane origin moved, and an unreadable pull request listing, keep it.
	moved := gitTestOutput(t, fixture.worktree, "commit-tree", fixture.head+"^{tree}", "-p", fixture.head, "-m", "moved")
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "--force", "origin", moved+":refs/heads/"+fixture.cuts[0].Lane)
	probed := entry
	if _, _, err := retireLaneCutRemotes(context.Background(), &probed, cleanup(fault{})); err == nil || !strings.Contains(err.Error(), "not the recorded") {
		t.Errorf("a moved lane: %v", err)
	}
	gitTestOutput(t, fixture.worktree, "push", "--quiet", "--force", "origin", fixture.cuts[0].LaneSHA+":refs/heads/"+fixture.cuts[0].Lane)
	installPullRequestResponses(t, "not json", "")
	probed = entry
	if _, _, err := retireLaneCutRemotes(context.Background(), &probed, cleanup(fault{})); err == nil {
		t.Error("an unreadable pull request listing retired the lanes")
	}
	repo := `{"full_name":"acme/app"}`
	installPullRequestResponses(t, `[{"number":8,"html_url":"https://github.com/acme/app/pull/8","state":"open","head":{"ref":"feature/next","sha":"`+fixture.head+`","repo":`+repo+`},"base":{"ref":"`+fixture.cuts[0].Lane+`","repo":`+repo+`}}]`, "base=lane")
	probed = entry
	if _, _, err := retireLaneCutRemotes(context.Background(), &probed, cleanup(fault{})); err == nil || !strings.Contains(err.Error(), "is the base of open pull request") {
		t.Errorf("a lane an open pull request is based on: %v", err)
	}
	// An origin that is not the pinned one, or names another repository.
	for _, raw := range []string{fixture.origin + ".other", "https://github.com/acme/other.git", "https://github.com/acme/app.git"} {
		if err := laneOriginURL("acme/app", fixture.origin, raw); err == nil {
			t.Errorf("origin %s was accepted", raw)
		}
	}
	if deleted != 0 {
		t.Fatalf("%d refs deleted from a task that was kept", deleted)
	}
}

// TestE2ELaneCutReceiptLeavesAPostSealInterruptionToWbClean interrupts a
// lane cleanup after the seal and the checkout removal, and plain wb clean,
// with no lane-cut proof, finishes it from the cleanup backlog. A kill in the
// window between the seal and that backlog record (ordinary cleanup has the
// same window) leaves a clean checkout no landing lists again and plain wb
// clean keeps, since its history is not on origin's main; wb worktree retire
// --absorbed-by <landing> retires it. That remedy refuses a task the content
// proof kept because main changed the work's path after the landing.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutReceiptLeavesAPostSealInterruptionToWbClean(t *testing.T) {
	fixture := newLaneReceiptFixture(t, "sealed-task", 1, "")
	_, err := fixture.cleanup(fixture.receipt(t), func(options *CleanupOptions) {
		options.afterCleanupWorktreeRemoval = func(string) error { return errors.New("killed after the checkout went") }
	})
	if err == nil {
		t.Fatal("the interrupted cleanup reported success")
	}
	if fixture.originSHA(t, "lane/sealed-task/1") != "" || fixture.originSHA(t, fixture.branch) != "" {
		t.Fatal("a remote outlived the seal")
	}
	if gitTestOutput(t, fixture.canonical, "branch", "--list", fixture.branch) == "" {
		t.Fatal("the interruption did not leave the local branch")
	}
	if _, err := Cleanup(context.Background(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, AllMerged: true, DeleteRemote: true, Apply: true, Workers: 1}); err != nil {
		t.Fatalf("wb clean: %v", err)
	}
	if listed := gitTestOutput(t, fixture.canonical, "branch", "--list", fixture.branch); listed != "" {
		t.Fatalf("wb clean left the local branch: %s", listed)
	}

	window := newLaneReceiptFixture(t, "window-task", 1, "")
	gitTestOutput(t, window.worktree, "push", "--quiet", "origin", ":refs/heads/lane/window-task/1", ":refs/heads/"+window.branch)
	if err := sealWorkLogForCleanup(window.home, window.worktree, window.head, nil); err != nil {
		t.Fatal(err)
	}
	outcome, err := Cleanup(context.Background(), CleanupOptions{ProjectsRoot: window.projectsRoot, AllMerged: true, DeleteRemote: true, Apply: true, Workers: 1})
	if err != nil || len(outcome.Results) != 1 || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, "is not integrated") {
		t.Fatalf("wb clean: outcome %+v err %v", outcome.Results, err)
	}
	if _, err := os.Stat(window.worktree); err != nil {
		t.Fatalf("wb clean removed the post-seal checkout: %v", err)
	}
	// A person retires it naming the landing (wb worktree retire <task>
	// --absorbed-by <landing commit> --apply).
	window.retireAbsorbedBy(t, window.originSHA(t, "main"))

	// It does not retire a task the content proof keeps because main changed
	// the work's path after the landing: that work no longer survives there.
	edited := newLaneReceiptFixture(t, "edited-task", 0, "")
	edited.land(t, "L1", map[string]string{"feature.txt": "feature\n"})
	landing := edited.originSHA(t, "main")
	edited.land(t, "a later edit", map[string]string{"feature.txt": "edited\n"})
	if _, err := edited.cleanup(edited.cut(t), nil); err == nil {
		t.Fatal("a task main edited after the landing was retired")
	}
	outcome, err = Cleanup(context.Background(), CleanupOptions{ProjectsRoot: edited.projectsRoot, Tasks: []string{edited.task}, AbsorbedBy: landing, DeleteRemote: true, Apply: true, Workers: 1})
	if err != nil || len(outcome.Results) != 1 || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, "no longer survives") {
		t.Fatalf("retire --absorbed-by a false-kept task: outcome %+v err %v", outcome.Results, err)
	}
}
