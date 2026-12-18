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
	cuts, err := laneCutsIn([]LocalWorkLogEvent{{Type: LocalEventCheckpoint}, {Type: LocalEventLaneCut, Extra: good}})
	if err != nil || len(cuts) != 1 || cuts[0] != (LaneCut{Lane: "lane/t/1", LaneSHA: sha, WorkHead: sha, Integration: "integration/d"}) {
		t.Fatalf("cuts = %+v (%v)", cuts, err)
	}
	// M23: any malformed lane_cut record, even before a good last one,
	// fails the whole read.
	for _, bad := range []map[string]any{
		{"lane": "", "lane_sha": sha, "work_head": sha},
		{"lane": " lane/t/2", "lane_sha": sha, "work_head": sha},
		{"lane": "lane/t/2", "lane_sha": "short", "work_head": sha},
		{"lane": "lane/t/3", "lane_sha": 7.0, "work_head": sha},
		{"lane": "lane/t/4", "lane_sha": sha},
		{"lane": "lane/t/5", "lane_sha": " " + sha, "work_head": sha},
	} {
		if cuts, err := laneCutsIn([]LocalWorkLogEvent{{Seq: 3, Type: LocalEventLaneCut, Extra: bad}, {Type: LocalEventLaneCut, Extra: good}}); err == nil || !strings.Contains(err.Error(), "seq 3 is malformed") {
			t.Errorf("record %v: cuts %+v err %v", bad, cuts, err)
		}
	}
	empty := t.TempDir()
	laneCutGit(t, empty, "init", "--quiet")
	if got, err := LaneCuts(empty); err != nil || len(got) != 0 {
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
	if _, err := LaneCuts(broken); err == nil {
		t.Fatal("a malformed journal read as no cuts")
	}
}

func TestLaneOriginMatchesTheJudgedRepositoryAcrossInsteadOfRewrites(t *testing.T) {
	t.Parallel()
	pin := "git@github.com:acme/app.git"
	for raw, accepted := range map[string]bool{
		pin:                                 true,
		"https://github.com/acme/app.git":   true,
		"ssh://git@github.com/acme/app":     true,
		"https://github.com/acme/other.git": false,
		"https://gitlab.com/acme/app.git":   false,
		"/srv/git/acme/app.git":             false,
		"not a url":                         false,
	} {
		if err := laneOriginURL("acme/app", pin, raw); (err == nil) != accepted {
			t.Errorf("origin %s: err %v, want accepted %t", raw, err, accepted)
		}
	}
	if err := laneOriginURL("acme/app", "/srv/git/acme/app.git", "/srv/decoy/acme/app.git"); err == nil {
		t.Error("another local path ending in acme/app.git was accepted")
	}
	// Opus m5: a configured HTTPS URL that url.<ssh>.insteadOf rewrites agrees
	// with the SSH origin the landing read.
	dir := t.TempDir()
	laneCutGit(t, dir, "init", "--quiet")
	laneCutGit(t, dir, "remote", "add", "origin", "https://github.com/acme/app.git")
	laneCutGit(t, dir, "config", "url.git@github.com:.insteadOf", "https://github.com/")
	if effective := laneCutGit(t, dir, "remote", "get-url", "origin"); effective != pin {
		t.Fatalf("insteadOf did not apply: %s", effective)
	}
	if err := originsAgree(context.Background(), dir, "lane cleanup origin", func(raw string) error {
		return laneOriginURL("acme/app", pin, raw)
	}); err != nil {
		t.Fatalf("an insteadOf origin was refused: %v", err)
	}
}

func TestLaneCustodyFreeKeepsACheckoutWhoseOwnersCannotBeRead(t *testing.T) {
	t.Parallel()
	broken := t.TempDir()
	if err := os.MkdirAll(filepath.Join(broken, ".wb", "local", "worklog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, ".wb", "local", "worklog", "events.jsonl"), []byte("not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := laneCustodyFree(t.TempDir(), broken); err == nil {
		t.Fatal("an unreadable owner journal read as free custody")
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
	if err := RecordLaneCut(ctx, projects, plain, LaneCut{Lane: "lane/t/1", LaneSHA: strings.Repeat("a", 40)}); err == nil {
		t.Fatal("a cut was recorded without a Work Log claim")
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
