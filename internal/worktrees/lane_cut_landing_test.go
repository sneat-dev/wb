package worktrees

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

func landingGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=WB Test", "-c", "user.email=wb@example.test", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	command.Env = testenv.GitAutoMaintenanceOffEnv(os.Environ())
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

// landingRepo is an origin, a canonical clone on main, a work clone on the
// pushed work branch, and a journal directory standing in for the worktree.
type landingRepo struct {
	t                       *testing.T
	origin, canonical, work string
	journal                 string
	base, workHead, laneSHA string
}

func newLandingRepo(t *testing.T) *landingRepo {
	t.Helper()
	root := t.TempDir()
	repo := &landingRepo{t: t, origin: filepath.Join(root, "origin.git"), canonical: filepath.Join(root, "canonical"),
		work: filepath.Join(root, "work")}
	landingGit(t, root, "init", "--quiet", "--bare", repo.origin)
	landingGit(t, root, "clone", "--quiet", repo.origin, repo.canonical)
	repo.write(repo.canonical, "a.txt", "a\n")
	landingGit(t, repo.canonical, "add", "-A")
	landingGit(t, repo.canonical, "commit", "--quiet", "-m", "base")
	landingGit(t, repo.canonical, "push", "--quiet", "origin", "HEAD:main", "HEAD:integration/d")
	repo.base = landingGit(t, repo.canonical, "rev-parse", "HEAD")
	landingGit(t, root, "clone", "--quiet", repo.origin, repo.work)
	landingGit(t, repo.work, "switch", "--quiet", "-c", "task")
	repo.write(repo.work, "b.txt", "b\n")
	landingGit(t, repo.work, "add", "-A")
	landingGit(t, repo.work, "commit", "--quiet", "-m", "work")
	repo.workHead = landingGit(t, repo.work, "rev-parse", "HEAD")
	laneTree, _, _ := strings.Cut(landingGit(t, repo.work, "merge-tree", "--write-tree", "origin/integration/d", repo.workHead), "\n")
	repo.laneSHA = landingGit(t, repo.work, "commit-tree", laneTree, "-p", repo.base, "-m", "lane")
	landingGit(t, repo.work, "push", "--quiet", "origin", repo.workHead+":refs/heads/task", repo.laneSHA+":refs/heads/lane/task/1")
	// A linked worktree shares the canonical clone's objects.
	landingGit(t, repo.canonical, "fetch", "--quiet", "origin", "task")
	// The work clone stands in for the worktree that holds the Work Log.
	repo.journal = repo.work
	return repo
}

func (repo *landingRepo) write(dir, name, contents string) {
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
		repo.t.Fatal(err)
	}
}

func (repo *landingRepo) record(cuts ...LaneCut) {
	repo.t.Helper()
	for _, cut := range cuts {
		if _, _, err := appendLocalEventWithoutCustody(repo.journal, LocalWorkLogEvent{ID: "lane-cut-" + cut.LaneSHA, Type: LocalEventLaneCut,
			Extra: map[string]any{"lane": cut.Lane, "lane_sha": cut.LaneSHA, "work_head": cut.WorkHead, "integration": cut.Integration}}); err != nil {
			repo.t.Fatal(err)
		}
	}
}

// promote merges the lane into branch with a merge commit (squash false) or
// one squash commit (squash true); edit, when set, changes the merge before
// it is committed, as a conflict resolution would. It returns branch's head.
func (repo *landingRepo) promote(branch string, squash bool, edit func()) string {
	repo.t.Helper()
	landingGit(repo.t, repo.canonical, "fetch", "--quiet", "origin", branch, "lane/task/1")
	landingGit(repo.t, repo.canonical, "switch", "--quiet", "--detach", "origin/"+branch)
	if squash {
		landingGit(repo.t, repo.canonical, "merge", "--quiet", "--squash", repo.laneSHA)
	} else {
		landingGit(repo.t, repo.canonical, "merge", "--quiet", "--no-ff", "--no-commit", repo.laneSHA)
	}
	if edit != nil {
		edit()
		landingGit(repo.t, repo.canonical, "add", "-A")
	}
	landingGit(repo.t, repo.canonical, "commit", "--quiet", "-m", "promote")
	landingGit(repo.t, repo.canonical, "push", "--quiet", "origin", "HEAD:"+branch)
	return landingGit(repo.t, repo.canonical, "rev-parse", "HEAD")
}

// inspect runs the lane evidence for a checkout whose local and origin heads
// are head, against target as main's fetched head.
func (repo *landingRepo) inspect(head, target string) (ListResult, error) {
	return repo.inspectWith(&lifecycleInspection{head: head, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: head, RemoteTargetSHA: target}})
}

func (repo *landingRepo) inspectWith(inspection *lifecycleInspection) (ListResult, error) {
	inspection.ctx, inspection.worktree, inspection.canonical = context.Background(), repo.journal, repo.canonical
	inspection.inspectLaneCuts()
	if rejection := inspection.result.LaneCutRejection; strings.HasPrefix(rejection, "lane cut evidence unreadable") {
		return inspection.result, errors.New(rejection)
	}
	return inspection.result, nil
}

func (repo *landingRepo) cut() LaneCut {
	return LaneCut{Lane: "lane/task/1", LaneSHA: repo.laneSHA, WorkHead: repo.workHead, Integration: "integration/d"}
}

func TestLaneCutLandingProvesALaneMergedUnchangedIntoMain(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	repo.record(LaneCut{Lane: "lane/task/9", LaneSHA: repo.base, WorkHead: repo.base}, repo.cut())
	target := repo.promote("main", false, nil)
	result, err := repo.inspect(repo.workHead, target)
	if err != nil || !result.IntegratedAtOrigin || !result.AbsorbedAtOrigin || result.AbsorbedBySHA != repo.laneSHA || result.MergedPullRequest != nil {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	// Only the lane origin holds at its recorded SHA is retired with the task.
	if len(result.LaneBranches) != 1 || result.LaneBranches[0] != (LaneCut{Lane: "lane/task/1", LaneSHA: repo.laneSHA}) {
		t.Fatalf("lane branches = %+v", result.LaneBranches)
	}
	if !strings.Contains(result.IntegrationProof, "lane/task/1") || !strings.Contains(result.IntegrationProof, shortSHA(target)) {
		t.Fatalf("proof = %q", result.IntegrationProof)
	}
}

func TestLaneCutLandingProvesALaneThatReachedMainThroughTheIntegrationBranch(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	repo.record(repo.cut())
	integration := repo.promote("integration/d", false, nil)
	landingGit(t, repo.canonical, "switch", "--quiet", "--detach", "origin/main")
	landingGit(t, repo.canonical, "merge", "--quiet", "--no-ff", "-m", "promote integration/d", integration)
	landingGit(t, repo.canonical, "push", "--quiet", "origin", "HEAD:main")
	// The work branch's base is the integration branch, so main is fetched.
	result, err := repo.inspectWith(&lifecycleInspection{head: repo.workHead, base: "integration/d",
		result: ListResult{Task: "task", RemoteHeadSHA: repo.workHead, RemoteTargetSHA: integration}})
	if err != nil || !result.IntegratedAtOrigin || !strings.Contains(result.IntegrationProof, shortSHA(integration)) {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	// On the integration branch only, it has not landed.
	repo2 := newLandingRepo(t)
	repo2.record(repo2.cut())
	integration = repo2.promote("integration/d", false, nil)
	result, err = repo2.inspectWith(&lifecycleInspection{head: repo2.workHead, base: "integration/d",
		result: ListResult{Task: "task", RemoteHeadSHA: repo2.workHead, RemoteTargetSHA: integration}})
	if err != nil || result.IntegratedAtOrigin || !strings.Contains(result.LaneCutRejection, "has not reached origin's default branch") {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}

func TestLaneCutLandingProvesALaneMergedAfterTheTrunkMovedInTheSameFile(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	lines := ""
	for i := 1; i <= 20; i++ {
		lines += "line " + string(rune('a'+i)) + "\n"
	}
	// The trunk grows a.txt; the work branch takes it and changes the last
	// line; the lane is cut against that trunk.
	repo.write(repo.canonical, "a.txt", lines)
	landingGit(t, repo.canonical, "commit", "--quiet", "-am", "grow a")
	landingGit(t, repo.canonical, "push", "--quiet", "origin", "HEAD:main")
	cutBase := landingGit(t, repo.canonical, "rev-parse", "HEAD")
	landingGit(t, repo.work, "fetch", "--quiet", "origin")
	landingGit(t, repo.work, "merge", "--quiet", "--no-edit", "origin/main")
	repo.write(repo.work, "a.txt", strings.Replace(lines, "line u\n", "line u, changed\n", 1))
	landingGit(t, repo.work, "commit", "--quiet", "-am", "change the last line")
	head := landingGit(t, repo.work, "rev-parse", "HEAD")
	tree, _, _ := strings.Cut(landingGit(t, repo.work, "merge-tree", "--write-tree", cutBase, head), "\n")
	lane := landingGit(t, repo.work, "commit-tree", tree, "-p", cutBase, "-m", "lane 2")
	landingGit(t, repo.work, "push", "--quiet", "origin", head+":refs/heads/task", lane+":refs/heads/lane/task/2")
	repo.record(LaneCut{Lane: "lane/task/2", LaneSHA: lane, WorkHead: head})
	// Another change inserts a line at the top of a.txt before the lane
	// merges: the lane's hunk moves and its blob ids differ, but the merge
	// carries exactly the lane's change.
	repo.write(repo.canonical, "a.txt", "top\n"+lines)
	landingGit(t, repo.canonical, "commit", "--quiet", "-am", "insert at the top")
	landingGit(t, repo.canonical, "fetch", "--quiet", "origin", "lane/task/2")
	landingGit(t, repo.canonical, "merge", "--quiet", "--no-ff", "-m", "merge lane 2", lane)
	landingGit(t, repo.canonical, "push", "--quiet", "origin", "HEAD:main")
	target := landingGit(t, repo.canonical, "rev-parse", "HEAD")
	result, err := repo.inspect(head, target)
	if err != nil || !result.IntegratedAtOrigin || result.AbsorbedBySHA != lane {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}

func TestLaneCutLandingRefusesWhatIsNotExactlyTheLastCut(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		prepare func(*landingRepo) *lifecycleInspection
		reason  string
	}{
		// A revert committed and pushed after the last cut (Opus sc5).
		"commits after the last cut": {func(repo *landingRepo) *lifecycleInspection {
			repo.record(repo.cut())
			target := repo.promote("main", false, nil)
			landingGit(repo.t, repo.work, "rm", "--quiet", "b.txt")
			landingGit(repo.t, repo.work, "commit", "--quiet", "-m", "revert b")
			head := landingGit(repo.t, repo.work, "rev-parse", "HEAD")
			return &lifecycleInspection{head: head, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: head, RemoteTargetSHA: target}}
		}, "not exactly the work head"},
		// Origin's work branch moved on even though this checkout did not.
		"origin head moved": {func(repo *landingRepo) *lifecycleInspection {
			repo.record(repo.cut())
			target := repo.promote("main", false, nil)
			return &lifecycleInspection{head: repo.workHead, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: repo.base, RemoteTargetSHA: target}}
		}, "not exactly the work head"},
		// A conflict resolution changed the lane while merging it.
		"merge changed the lane": {func(repo *landingRepo) *lifecycleInspection {
			repo.record(repo.cut())
			target := repo.promote("main", false, func() { repo.write(repo.canonical, "b.txt", "resolved differently\n") })
			return &lifecycleInspection{head: repo.workHead, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: repo.workHead, RemoteTargetSHA: target}}
		}, "does not carry the lane's own diff"},
		// Main fast-forwarded to the lane: no merge commit brought it in.
		"fast-forwarded": {func(repo *landingRepo) *lifecycleInspection {
			repo.record(repo.cut())
			landingGit(repo.t, repo.work, "push", "--quiet", "origin", repo.laneSHA+":refs/heads/main")
			return &lifecycleInspection{head: repo.workHead, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: repo.workHead, RemoteTargetSHA: repo.laneSHA}}
		}, "has not reached origin's default branch through a merge commit"},
		// A squashed promotion is not supported.
		"squashed": {func(repo *landingRepo) *lifecycleInspection {
			repo.record(repo.cut())
			target := repo.promote("main", true, nil)
			return &lifecycleInspection{head: repo.workHead, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: repo.workHead, RemoteTargetSHA: target}}
		}, "has not reached origin's default branch"},
		// The lane commit is gone from origin and was never fetched here.
		"lane gone": {func(repo *landingRepo) *lifecycleInspection {
			repo.record(repo.cut())
			landingGit(repo.t, repo.work, "push", "--quiet", "origin", ":refs/heads/lane/task/1")
			return &lifecycleInspection{head: repo.workHead, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: repo.workHead, RemoteTargetSHA: repo.base}}
		}, "has not reached"},
		// Origin's lane moved: the recorded commit is not what it serves.
		"lane moved": {func(repo *landingRepo) *lifecycleInspection {
			repo.record(repo.cut())
			landingGit(repo.t, repo.work, "push", "--quiet", "--force", "origin", repo.workHead+":refs/heads/lane/task/1")
			return &lifecycleInspection{head: repo.workHead, base: "main", result: ListResult{Task: "task", RemoteHeadSHA: repo.workHead, RemoteTargetSHA: repo.base}}
		}, "has not reached"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := newLandingRepo(t)
			result, err := repo.inspectWith(test.prepare(repo))
			if err != nil || result.IntegratedAtOrigin || !strings.Contains(result.LaneCutRejection, test.reason) {
				t.Fatalf("result = %+v err = %v, want %q", result, err, test.reason)
			}
			if detail := targetRefusalDetail(result); !strings.Contains(detail, test.reason) {
				t.Fatalf("refusal detail = %q", detail)
			}
		})
	}
}

func TestLaneCutLandingNeverOverridesAnExplicitAbsorbedBy(t *testing.T) {
	t.Parallel()
	for name, inspection := range map[string]func(string, string) *lifecycleInspection{
		"pointer given": func(head, target string) *lifecycleInspection {
			return &lifecycleInspection{head: head, base: "main", absorbedBy: "https://github.com/acme/app/pull/1",
				result: ListResult{Task: "task", RemoteHeadSHA: head, RemoteTargetSHA: target}}
		},
		"pointer rejected": func(head, target string) *lifecycleInspection {
			return &lifecycleInspection{head: head, base: "main",
				result: ListResult{Task: "task", RemoteHeadSHA: head, RemoteTargetSHA: target, AbsorbedByRejection: "not merged"}}
		},
		"already proved": func(head, target string) *lifecycleInspection {
			return &lifecycleInspection{head: head, base: "main",
				result: ListResult{Task: "task", RemoteHeadSHA: head, RemoteTargetSHA: target, IntegratedAtOrigin: true}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := newLandingRepo(t)
			repo.record(repo.cut())
			target := repo.promote("main", false, nil)
			result, err := repo.inspectWith(inspection(repo.workHead, target))
			if err != nil || result.AbsorbedAtOrigin || result.LaneCutRejection != "" || len(result.LaneBranches) != 1 {
				t.Fatalf("result = %+v err = %v", result, err)
			}
		})
	}
}

func TestLaneCutLandingLeavesWorkWithoutCutsAlone(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*landingRepo){
		"no cuts": func(*landingRepo) {},
		// A journal that cannot be read gives no lane evidence.
		"unreadable journal": func(repo *landingRepo) {
			if err := os.MkdirAll(filepath.Join(repo.journal, ".wb", "local", "worklog"), 0o755); err != nil {
				repo.t.Fatal(err)
			}
			repo.write(filepath.Join(repo.journal, ".wb", "local", "worklog"), "events.jsonl", "not json\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := newLandingRepo(t)
			prepare(repo)
			result, err := repo.inspect(repo.workHead, repo.base)
			if err != nil || result.IntegratedAtOrigin || result.LaneCutRejection != "" || len(result.LaneBranches) != 0 {
				t.Fatalf("result = %+v err = %v", result, err)
			}
		})
	}
	repo := newLandingRepo(t)
	repo.record(repo.cut())
	if result, err := repo.inspectWith(&lifecycleInspection{head: repo.workHead}); err != nil || len(result.LaneBranches) != 0 {
		t.Fatalf("a result with no task listed lanes: %+v %v", result, err)
	}
}

func TestLaneCutLandingSurfacesGitFailures(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	repo.record(repo.cut())
	target := repo.promote("main", false, nil)
	// A work branch based on another branch fetches main, which fails here.
	repo2 := newLandingRepo(t)
	repo2.record(repo2.cut())
	landingGit(t, repo2.canonical, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	if _, err := repo2.inspectWith(&lifecycleInspection{head: repo2.workHead, base: "integration/d",
		result: ListResult{Task: "task", RemoteHeadSHA: repo2.workHead}}); err == nil {
		t.Fatal("a failed ls-remote was swallowed")
	}
	if _, err := repo.inspect(repo.workHead, strings.Repeat("f", 40)); err == nil {
		t.Fatal("a target this clone does not have was accepted")
	}
	// A recorded lane with no parent has no diff of its own to compare.
	root := newLandingRepo(t)
	root.record(LaneCut{Lane: "lane/task/1", LaneSHA: root.base, WorkHead: root.workHead})
	if _, err := root.inspect(root.workHead, root.base); err == nil {
		t.Fatal("a lane diff that cannot be read was swallowed")
	}
	// Origin's HEAD names no branch, so its default branch is unknown.
	headless := newLandingRepo(t)
	headless.record(headless.cut())
	landingGit(t, headless.origin, "symbolic-ref", "HEAD", "refs/heads/trunk")
	if _, err := headless.inspect(headless.workHead, headless.base); err == nil {
		t.Fatal("an unknown default branch was swallowed")
	}
	// The canonical clone has no origin to read main's name from.
	landingGit(t, repo.canonical, "remote", "set-head", "origin", "--delete")
	landingGit(t, repo.canonical, "remote", "rename", "origin", "elsewhere")
	if _, err := repo.inspect(repo.workHead, target); err == nil {
		t.Fatal("a failed ls-remote was swallowed")
	}
}

func TestLaneCutsReadOnlyWellFormedRecords(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	cuts := laneCutsIn([]LocalWorkLogEvent{
		{Type: LocalEventCheckpoint},
		{Type: LocalEventLaneCut, Extra: map[string]any{"lane": "lane/t/1", "lane_sha": sha, "work_head": sha, "integration": "integration/d"}},
		{Type: LocalEventLaneCut, Extra: map[string]any{"lane": "", "lane_sha": sha}},
		{Type: LocalEventLaneCut, Extra: map[string]any{"lane": "lane/t/2", "lane_sha": "short"}},
		{Type: LocalEventLaneCut, Extra: map[string]any{"lane": "lane/t/3", "lane_sha": 7.0}},
	})
	if len(cuts) != 1 || cuts[0] != (LaneCut{Lane: "lane/t/1", LaneSHA: sha, WorkHead: sha, Integration: "integration/d"}) {
		t.Fatalf("cuts = %+v", cuts)
	}
	empty := t.TempDir()
	landingGit(t, empty, "init", "--quiet")
	if got, err := LaneCuts(empty); err != nil || len(got) != 0 {
		t.Fatalf("an empty checkout has cuts %+v (%v)", got, err)
	}
	broken := t.TempDir()
	landingGit(t, broken, "init", "--quiet")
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

func TestLaneCutWorktreeResolutionAndRecordingRefuseWhatIsNotATask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	projects := t.TempDir()
	plain := t.TempDir()
	if _, err := ResolveLaneCutWorktree(ctx, projects, plain); err == nil {
		t.Fatal("a directory that is not a repository resolved")
	}
	repository := t.TempDir()
	landingGit(t, repository, "init", "--quiet")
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

func TestRetireLaneBranchesDeletesEveryLaneUnderItsLeaseOnlyWithRemoteScope(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	lanes := []LaneCut{{Lane: "lane/t/1", LaneSHA: sha}, {Lane: "lane/t/2", LaneSHA: sha}}
	var pushed [][]string
	push := func(args ...string) error {
		pushed = append(pushed, args)
		if strings.Contains(strings.Join(args, " "), "lane/t/2") {
			return errors.New("stale info")
		}
		return nil
	}
	run := &cleanupRun{}
	run.outcome.Results = []CleanupResult{{}}
	if err := run.retireLaneBranches(0, ListResult{IntegratedAtOrigin: true, LaneBranches: lanes}, nil, push); err != nil || len(pushed) != 0 {
		t.Fatalf("a cleanup that keeps remote branches touched lanes: %v %v", pushed, err)
	}
	run.normalized.DeleteLanes = true
	// A retiring task's lanes go whether or not they landed, even when its
	// own origin branch is not deleted.
	err := run.retireLaneBranches(0, ListResult{LaneBranches: lanes}, nil, push)
	if err == nil || !strings.Contains(err.Error(), "delete lane branch lane/t/2") {
		t.Fatalf("a lost lease was swallowed: %v", err)
	}
	if want := "push --force-with-lease=refs/heads/lane/t/1:" + sha + " origin :refs/heads/lane/t/1"; strings.Join(pushed[0], " ") != want {
		t.Fatalf("delete = %q, want %q", strings.Join(pushed[0], " "), want)
	}
	if got := run.outcome.Results[0].LanesDeleted; len(got) != 1 || got[0] != "lane/t/1" {
		t.Fatalf("lanes deleted = %v", got)
	}
}

func TestLockLaneCutTaskAdmitsOneHolderAtATime(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	release, err := LockLaneCutTask(projects, "task")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockLaneCutTask(projects, "task"); !errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
		t.Fatalf("a second holder was admitted: %v", err)
	}
	release()
	again, err := LockLaneCutTask(projects, "task")
	if err != nil {
		t.Fatalf("the released lock was not free: %v", err)
	}
	again()
	// A home that is a file, and a projects root that is a symlink loop.
	blocked := t.TempDir()
	if err := os.WriteFile(filepath.Join(blocked, ".wb"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LockLaneCutTask(blocked, "task"); err == nil {
		t.Fatal("a home that is a file was locked")
	}
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if _, err := LockLaneCutTask(loop, "task"); err == nil {
		t.Fatal("an unresolvable projects root was locked")
	}
}
