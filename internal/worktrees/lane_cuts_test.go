package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

func laneCutGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	result, err := runner.New().RunOpts(context.Background(), "", runner.RunOptions{CaptureCombined: true, Env: testenv.GitAutoMaintenanceOffEnv(os.Environ())}, "git",
		append([]string{"-C", dir, "-c", "user.name=WB Test", "-c", "user.email=wb@example.test", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, result.CombinedOutput)
	}
	return strings.TrimSpace(result.CombinedOutput)
}

func TestLaneCutsDecodeEveryRecordStrictly(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	good := map[string]any{"lane": "lane/t/1", "lane_sha": sha, "work_head": sha, "integration": "integration/d"}
	cuts, err := laneCutsIn([]LocalWorkLogEvent{{Type: LocalEventCheckpoint}, {Type: LocalEventLaneCut, Extra: good}}, "t")
	if err != nil || len(cuts) != 1 || cuts[0] != (LaneCut{Lane: "lane/t/1", LaneSHA: sha, WorkHead: sha, Integration: "integration/d"}) {
		t.Fatalf("cuts = %+v (%v)", cuts, err)
	}
	// M23, M26: any malformed lane_cut record, even before a good last one,
	// fails the whole read: every field is checked, the lane is this task's,
	// and object IDs are SHA-1.
	sha256 := strings.Repeat("a", 64)
	for _, bad := range []map[string]any{
		{"lane": "", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": " lane/t/2", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/other/2", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/0", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/02", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/+2", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/x", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "feature/t/2", "lane_sha": sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/2", "lane_sha": "short", "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/3", "lane_sha": 7.0, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/4", "lane_sha": sha, "integration": "integration/d"},
		{"lane": "lane/t/5", "lane_sha": " " + sha, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/6", "lane_sha": sha256, "work_head": sha, "integration": "integration/d"},
		{"lane": "lane/t/6", "lane_sha": sha, "work_head": sha256, "integration": "integration/d"},
		{"lane": "lane/t/7", "lane_sha": sha, "work_head": sha},
		{"lane": "lane/t/7", "lane_sha": sha, "work_head": sha, "integration": 7.0},
		{"lane": "lane/t/7", "lane_sha": sha, "work_head": sha, "integration": "-x"},
		{"lane": "lane/t/7", "lane_sha": sha, "work_head": sha, "integration": "a..b"},
		{"lane": "lane/t/7", "lane_sha": sha, "work_head": sha, "integration": "integration//demo"},
		{"lane": "lane/t/7", "lane_sha": sha, "work_head": sha, "integration": "a.lock/b"},
		{"lane": "lane/t/7", "lane_sha": sha, "work_head": sha, "integration": "integration/d."},
	} {
		if cuts, err := laneCutsIn([]LocalWorkLogEvent{{Seq: 3, Type: LocalEventLaneCut, Extra: bad}, {Type: LocalEventLaneCut, Extra: good}}, "t"); err == nil || !strings.Contains(err.Error(), "seq 3 is malformed") {
			t.Errorf("record %v: cuts %+v err %v", bad, cuts, err)
		}
	}
	empty := t.TempDir()
	laneCutGit(t, empty, "init", "--quiet")
	if got, err := LaneCuts(empty, "t"); err != nil || len(got) != 0 {
		t.Fatalf("an empty checkout has cuts %+v (%v)", got, err)
	}
	broken := t.TempDir()
	laneCutGit(t, broken, "init", "--quiet")
	if err := os.MkdirAll(filepath.Join(broken, ".wb", "local", "worklog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, ".wb", "local", "worklog", "events.jsonl"), []byte("not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LaneCuts(broken, "t"); err == nil {
		t.Fatal("a malformed journal read as no cuts")
	}
}

func TestValidBranchNameAcceptsExactlyWhatGitAcceptsAsABranch(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"main", "integration/d", "x/y.z", "a/HEAD", "_x", "1", "a+b", "refs/heads/x",
		"integration//demo", "a.lock/b", "integration/d.", "a/.b", "a.lock", "a/b.lock/",
		"a..b", "a/", "a.b.", "HEAD", "a/./b", "a/../b",
	} {
		result, err := runner.New().RunOpts(context.Background(), "", runner.RunOptions{CaptureCombined: true}, "git", "check-ref-format", "--branch", name)
		gitAccepts := err == nil && result.ExitCode == 0
		if got := ValidBranchName(name); got != gitAccepts {
			t.Errorf("ValidBranchName(%q) = %v, git check-ref-format --branch accepts it: %v", name, got, gitAccepts)
		}
	}
	// A name outside the pattern, which could reach git as an option or a
	// revision expression, stays refused whatever git says.
	for _, name := range []string{"-x", ".x", "a@{b", "a b", "a:b", "a~1", "a^"} {
		if ValidBranchName(name) {
			t.Errorf("ValidBranchName(%q) accepted a name outside the pattern", name)
		}
	}
}

func TestLaneCutWorktreeResolutionAndRecordingRefuseWhatIsNotATask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	projects := t.TempDir()
	plain := t.TempDir()
	if _, err := ResolveLaneCutWorktree(ctx, projects, plain); err == nil {
		t.Fatal("a directory that is not a repository resolved")
	}
	repository := t.TempDir()
	laneCutGit(t, repository, "init", "--quiet")
	if _, err := ResolveLaneCutWorktree(ctx, projects, repository); err == nil {
		t.Fatal("a repository with no WB manifest resolved")
	}
	if err := WriteManifest(repository, Manifest{Version: 1, EffortID: "task", EffortKind: EffortKindFeature, Provenance: ProvenanceCreated,
		Repository: "acme/app", Worktree: repository, Branch: "task"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveLaneCutWorktree(ctx, projects, repository); err == nil || !strings.Contains(err.Error(), "no active WB task") {
		t.Fatalf("a manifest without a Work Log claim resolved: %v", err)
	}
	sha := strings.Repeat("a", 40)
	valid := LaneCut{Lane: "lane/t/1", LaneSHA: sha, WorkHead: sha, Integration: "integration/d"}
	if err := RecordLaneCut(ctx, projects, plain, "t", valid); err == nil || strings.Contains(err.Error(), "lane/t/<positive number>") {
		t.Fatalf("a cut was recorded without a Work Log claim: %v", err)
	}
	// A cut that would not read back is never written.
	if err := RecordLaneCut(ctx, projects, plain, "other", valid); err == nil || !strings.Contains(err.Error(), "lane/other/<positive number>") {
		t.Fatalf("another task's lane was accepted for recording: %v", err)
	}
}

func TestLockLaneCutTaskAdmitsOneHolderAtATime(t *testing.T) {
	t.Parallel()
	cleanupRoot := filepath.Join(t.TempDir(), "store")
	retireRoot := filepath.Join(t.TempDir(), "home", "worktrees")
	roots := []string{cleanupRoot, retireRoot}
	release, err := LockLaneCutTask(roots, "task")
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range roots {
		if _, err := LockLaneCutTask([]string{root}, "task"); !errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
			t.Fatalf("a second holder under %s was admitted: %v", root, err)
		}
	}
	release()
	// A lock held under the second root fails the cut and frees the first.
	retire, err := LockLaneCutTask([]string{retireRoot}, "task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockLaneCutTask(roots, "task"); !errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
		t.Fatalf("a cut was admitted while retirement held the task: %v", err)
	}
	cleanup, err := LockLaneCutTask([]string{cleanupRoot}, "task")
	if err != nil {
		t.Fatalf("a refused cut kept the first root locked: %v", err)
	}
	cleanup()
	retire()
	again, err := LockLaneCutTask(roots, "task")
	if err != nil {
		t.Fatalf("the released locks were not free: %v", err)
	}
	again()
	// A home that is a file, and a projects root that is a symlink loop.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, ".wb"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LockLaneCutTask([]string{filepath.Join(blocked, ".wb", "worktrees")}, "task"); err == nil {
		t.Fatal("a home that is a file was locked")
	}
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if _, err := LockLaneCutTask([]string{filepath.Join(loop, "worktrees")}, "task"); err == nil {
		t.Fatal("an unresolvable worktrees root was locked")
	}
	if _, err := RecordedLaneCut(loop, "acme/app", "lane/task/1", strings.Repeat("a", 40)); err == nil {
		t.Fatal("an unresolvable projects root read as no cut")
	}
}

func TestLaneCutLockRootsRefusesWhatCleanupCannotList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	projects := t.TempDir()
	for _, probe := range []struct{ root, task string }{{loop, "task"}, {projects, "../escape"}, {projects, "task"}} {
		if roots, err := laneCutLockRoots(ctx, probe.root, probe.task, t.TempDir()); err == nil {
			t.Errorf("%+v gave lock roots %q", probe, roots)
		}
	}
}
