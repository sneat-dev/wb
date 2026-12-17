package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/testenv"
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
	t                         *testing.T
	origin, canonical, work   string
	journal                   string
	base, workHead, laneSHA   string
	laneTree                  string
	pullRequests              []byte
	pullRequestsErr           error
	pullRequestsForOtherHeads []byte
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
	repo.laneTree, _, _ = strings.Cut(landingGit(t, repo.work, "merge-tree", "--write-tree", "origin/integration/d", repo.workHead), "\n")
	repo.laneSHA = landingGit(t, repo.work, "commit-tree", repo.laneTree, "-p", repo.base, "-m", "lane")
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

// promote lands the lane on main with a merge commit (squash false) or one
// squash commit (squash true), and returns main's new head.
func (repo *landingRepo) promote(squash bool) string {
	repo.t.Helper()
	landingGit(repo.t, repo.canonical, "fetch", "--quiet", "origin", "lane/task/1")
	if squash {
		landingGit(repo.t, repo.canonical, "merge", "--quiet", "--squash", "FETCH_HEAD")
		landingGit(repo.t, repo.canonical, "commit", "--quiet", "-m", "promote")
	} else {
		landingGit(repo.t, repo.canonical, "merge", "--quiet", "--no-ff", "-m", "promote", "FETCH_HEAD")
	}
	landingGit(repo.t, repo.canonical, "push", "--quiet", "origin", "HEAD:main")
	return landingGit(repo.t, repo.canonical, "rev-parse", "HEAD")
}

func (repo *landingRepo) inspect(head, target string) (ListResult, error) {
	ctx := githubobserver.WithReader(context.Background(), githubobserver.Reader{
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			if strings.Contains(args[len(args)-1], repo.laneSHA) {
				return githubobserver.CommandResponse{Stdout: repo.pullRequests, Err: repo.pullRequestsErr}
			}
			return githubobserver.CommandResponse{Stdout: []byte("[]")}
		},
	})
	inspection := &lifecycleInspection{ctx: ctx, worktree: repo.journal, canonical: repo.canonical, head: head, base: "main",
		result: ListResult{Task: "task", RemoteTargetSHA: target}}
	inspection.inspectLaneCuts("acme/app")
	if rejection := inspection.result.LaneCutRejection; strings.HasPrefix(rejection, "lane cut evidence unreadable") {
		return inspection.result, errors.New(rejection)
	}
	return inspection.result, nil
}

func (repo *landingRepo) cut() LaneCut {
	return LaneCut{Lane: "lane/task/1", LaneSHA: repo.laneSHA, WorkHead: repo.workHead, Integration: "integration/d"}
}

func pullRequestPayload(t *testing.T, entries ...map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestLaneCutLandingProvesAMergeCommitPromotionByAncestry(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	repo.record(LaneCut{Lane: "lane/task/9", LaneSHA: repo.base, WorkHead: repo.base}, repo.cut())
	target := repo.promote(false)
	result, err := repo.inspect(repo.workHead, target)
	if err != nil || !result.IntegratedAtOrigin || !result.AbsorbedAtOrigin || result.AbsorbedBySHA != repo.laneSHA || result.MergedPullRequest != nil {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	// Only the lane origin holds at its recorded SHA is retired with the task.
	if len(result.LaneBranches) != 1 || result.LaneBranches[0] != (LaneCut{Lane: "lane/task/1", LaneSHA: repo.laneSHA}) {
		t.Fatalf("lane branches = %+v", result.LaneBranches)
	}
	if !strings.Contains(result.IntegrationProof, "lane/task/1") {
		t.Fatalf("proof = %q", result.IntegrationProof)
	}
}

func TestLaneCutLandingProvesASquashedPromotionThroughItsPullRequest(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	repo.record(repo.cut())
	target := repo.promote(true)
	merged := time.Date(2026, time.December, 17, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	pr := func(number int, base, mergeSHA string, mergedAt any) map[string]any {
		return map[string]any{"number": number, "html_url": "https://github.com/acme/app/pull/1", "state": "closed", "merged_at": mergedAt,
			"head": map[string]any{"ref": "integration/d", "sha": strings.Repeat("e", 40)}, "base": map[string]any{"ref": base, "sha": ""}, "merge_commit_sha": mergeSHA}
	}
	repo.pullRequests = pullRequestPayload(t,
		pr(1, "main", target, nil),                     // not merged
		pr(2, "release", target, merged),               // another target
		pr(3, "main", "not-a-sha", merged),             // no merge commit
		pr(4, "main", strings.Repeat("d", 40), merged), // a merge commit this clone cannot place
		pr(5, "main", repo.base, merged),               // on the target, but without the lane
		pr(6, "main", target, merged))
	result, err := repo.inspect(repo.workHead, target)
	if err != nil || !result.IntegratedAtOrigin || result.AbsorbedBySHA != target || result.MergedPullRequest == nil || result.MergedPullRequest.Number != 6 {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}

func TestLaneCutLandingKeepsAWorkBranchWithCommitsAfterItsLastCut(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	repo.record(repo.cut())
	target := repo.promote(false)
	repo.write(repo.work, "c.txt", "c\n")
	landingGit(t, repo.work, "add", "-A")
	landingGit(t, repo.work, "commit", "--quiet", "-m", "after the cut")
	result, err := repo.inspect(landingGit(t, repo.work, "rev-parse", "HEAD"), target)
	if err != nil || result.IntegratedAtOrigin || !strings.Contains(result.LaneCutRejection, "commits after last cut lane/task/1") {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if detail := targetRefusalDetail(result); !strings.Contains(detail, "commits after last cut") {
		t.Fatalf("refusal detail = %q", detail)
	}
}

func TestLaneCutLandingLeavesUnprovedWorkAlone(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*landingRepo) (string, string){
		// No pull request and no ancestry: the lane has not landed.
		"lane not landed": func(repo *landingRepo) (string, string) {
			repo.record(repo.cut())
			repo.pullRequests = []byte("[]")
			return repo.workHead, repo.base
		},
		// No fetched target: nothing can be proved.
		"no target": func(repo *landingRepo) (string, string) {
			repo.record(repo.cut())
			return repo.workHead, ""
		},
		// The lane commit is gone from origin and was never fetched here.
		"lane gone": func(repo *landingRepo) (string, string) {
			repo.record(repo.cut())
			landingGit(repo.t, repo.work, "push", "--quiet", "origin", ":refs/heads/lane/task/1")
			return repo.workHead, repo.base
		},
		// Origin's lane moved: the recorded commit is not what it serves.
		"lane moved": func(repo *landingRepo) (string, string) {
			repo.record(repo.cut())
			landingGit(repo.t, repo.work, "push", "--quiet", "--force", "origin", repo.workHead+":refs/heads/lane/task/1")
			return repo.workHead, repo.base
		},
		// No recorded cut at all.
		"no cuts": func(*landingRepo) (string, string) { return "", "" },
		// A journal that cannot be read gives no lane evidence.
		"unreadable journal": func(repo *landingRepo) (string, string) {
			if err := os.MkdirAll(filepath.Join(repo.journal, ".wb", "local", "worklog"), 0o755); err != nil {
				repo.t.Fatal(err)
			}
			repo.write(filepath.Join(repo.journal, ".wb", "local", "worklog"), "events.jsonl", "not json\n")
			return repo.workHead, repo.base
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := newLandingRepo(t)
			head, target := prepare(repo)
			result, err := repo.inspect(head, target)
			if err != nil || result.IntegratedAtOrigin || result.LaneCutRejection != "" {
				t.Fatalf("result = %+v err = %v", result, err)
			}
		})
	}
}

func TestLaneCutLandingSurfacesGitAndGitHubFailures(t *testing.T) {
	t.Parallel()
	repo := newLandingRepo(t)
	repo.record(repo.cut())
	repo.pullRequests, repo.pullRequestsErr = []byte("boom"), errors.New("gh failed")
	if result, err := repo.inspect(repo.workHead, repo.base); err == nil || !strings.Contains(err.Error(), "gh failed") ||
		result.IntegratedAtOrigin || !strings.Contains(result.LaneCutRejection, "lane cut evidence unreadable") {
		t.Fatalf("a GitHub failure was swallowed: %+v %v", result, err)
	}
	target := repo.promote(false)
	if _, err := repo.inspect(repo.workHead, strings.Repeat("f", 40)); err == nil {
		t.Fatal("a target this clone does not have was accepted")
	}
	// The canonical clone has no origin to list lanes from.
	landingGit(t, repo.canonical, "remote", "remove", "origin")
	if _, err := repo.inspect(repo.workHead, target); err == nil {
		t.Fatal("a failed ls-remote was swallowed")
	}
	// A result already proved landed lists its lanes and changes nothing else.
	other := newLandingRepo(t)
	other.record(other.cut())
	inspection := &lifecycleInspection{ctx: context.Background(), worktree: other.journal, canonical: other.canonical, head: other.workHead, base: "main",
		result: ListResult{Task: "task", IntegratedAtOrigin: true}}
	if err := inspection.laneCutEvidence("acme/app"); err != nil || len(inspection.result.LaneBranches) != 1 || inspection.result.AbsorbedAtOrigin {
		t.Fatalf("result = %+v err = %v", inspection.result, err)
	}
	inspection.result = ListResult{}
	if err := inspection.laneCutEvidence("acme/app"); err != nil || len(inspection.result.LaneBranches) != 0 {
		t.Fatalf("a result with no task listed lanes: %+v %v", inspection.result, err)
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

func TestRetireLaneBranchesDeletesOnlyALandedCheckoutsLanesUnderTheirLeases(t *testing.T) {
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
	if err := run.retireLaneBranches(0, ListResult{LaneBranches: lanes}, nil, push); err != nil || len(pushed) != 0 {
		t.Fatalf("an unlanded checkout's lanes were touched: %v %v", pushed, err)
	}
	err := run.retireLaneBranches(0, ListResult{IntegratedAtOrigin: true, LaneBranches: lanes}, nil, push)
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
