package orchestrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// cutFixture is a bare origin with main and integration/d, and a work clone
// on the pushed work branch wb-task.
type cutFixture struct {
	*laneGateRepo
	base string
	cuts []worktrees.LaneCut
}

func newCutFixture(t *testing.T) *cutFixture {
	t.Helper()
	repo := newLaneGateRepo(t)
	gateGit(t, repo.work, "push", "--quiet", "origin", repo.base+":refs/heads/integration/d")
	gateGit(t, repo.work, "switch", "--quiet", "-c", "wb-task", repo.base)
	fixture := &cutFixture{laneGateRepo: repo, base: repo.base}
	fixture.commit("b.txt", "b\n", "feat: the first work commit")
	fixture.commit("c.txt", "c\n", "fix: a follow-up")
	fixture.push()
	return fixture
}

func (fixture *cutFixture) push() {
	gateGit(fixture.t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/wb-task")
}

func (fixture *cutFixture) options() LaneCutOptions {
	return LaneCutOptions{ProjectsRoot: "/projects", Worktree: fixture.work, Integration: "integration/d", run: runner.New(),
		resolve: func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
			return worktrees.LaneCutWorktree{Root: fixture.work, Task: "wb-task", Branch: "wb-task", BaseSHA: fixture.base}, nil
		},
		record: func(_ context.Context, _, _ string, cut worktrees.LaneCut) error {
			fixture.cuts = append(fixture.cuts, cut)
			return nil
		},
		recorded: func(string) ([]worktrees.LaneCut, error) { return fixture.cuts, nil },
	}
}

func (fixture *cutFixture) originLanes() string {
	return gateGit(fixture.t, fixture.origin, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/lane/")
}

func mustCut(t *testing.T) func(LaneCutResult, error) LaneCutResult {
	t.Helper()
	return func(result LaneCutResult, err error) LaneCutResult {
		t.Helper()
		if err != nil || result.Outcome != LandSuccess || result.ExitCode() != 0 {
			t.Fatalf("cut = %+v err = %v", result, err)
		}
		return result
	}
}

func TestCutLaneMakesOneCommitOnTheIntegrationBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	result := mustCut(t)(CutLane(ctx, fixture.options()))
	head := gateGit(t, fixture.work, "rev-parse", "HEAD")
	if result.Lane != "lane/wb-task/1" || result.WorkHead != head || result.Task != "wb-task" {
		t.Fatalf("result = %+v", result)
	}
	if got := gateGit(t, fixture.origin, "rev-parse", "refs/heads/lane/wb-task/1"); got != result.LaneSHA {
		t.Fatalf("origin lane = %s, want %s", got, result.LaneSHA)
	}
	parents := strings.Fields(gateGit(t, fixture.origin, "rev-list", "--parents", "-n", "1", result.LaneSHA))
	integration := gateGit(t, fixture.origin, "rev-parse", "integration/d")
	if len(parents) != 2 || parents[1] != integration {
		t.Fatalf("lane parents = %v, want only %s", parents[1:], integration)
	}
	wantTree, _, _ := strings.Cut(gateGit(t, fixture.work, "merge-tree", "--write-tree", "origin/integration/d", head), "\n")
	if tree := gateGit(t, fixture.origin, "rev-parse", result.LaneSHA+"^{tree}"); tree != wantTree || result.Tree != wantTree {
		t.Fatalf("lane tree = %s (result %s), want %s", tree, result.Tree, wantTree)
	}
	message := gateGit(t, fixture.origin, "log", "-1", "--format=%B", result.LaneSHA)
	if !strings.HasPrefix(message, "feat: the first work commit\n") || !strings.Contains(message, "Wb-Work-Head: "+head) {
		t.Fatalf("lane message = %q", message)
	}
	if len(fixture.cuts) != 1 || fixture.cuts[0] != (worktrees.LaneCut{Lane: result.Lane, LaneSHA: result.LaneSHA, WorkHead: head, Integration: "integration/d"}) {
		t.Fatalf("recorded = %+v", fixture.cuts)
	}
	if text := LaneCutText(result); text != result.Lane+" "+result.LaneSHA+"\n" {
		t.Fatalf("text = %q", text)
	}
	raw, err := MarshalLaneCutResult(result)
	if err != nil || !strings.Contains(string(raw), `"lane_sha": "`+result.LaneSHA+`"`) {
		t.Fatalf("json = %s err = %v", raw, err)
	}
	if local := gateGit(t, fixture.work, "for-each-ref", "refs/heads/lane/"); local != "" {
		t.Fatalf("a cut created local refs: %s", local)
	}
}

func TestCutLaneRefusalsCreateNoRef(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, test := range map[string]struct {
		prepare func(*cutFixture)
		finding string
	}{
		"dirty tree": {func(fixture *cutFixture) {
			if err := os.WriteFile(filepath.Join(fixture.work, "dirty.txt"), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, LaneCutDirty},
		"unpushed head": {func(fixture *cutFixture) { fixture.commit("d.txt", "d\n", "local only") }, LaneCutUnpushed},
		"work branch absent on origin": {func(fixture *cutFixture) {
			gateGit(t, fixture.work, "push", "--quiet", "origin", ":refs/heads/wb-task")
		}, LaneCutUnpushed},
		"conflict": {func(fixture *cutFixture) {
			fixture.commit("a.txt", "work side\n", "change a")
			fixture.push()
			gateGit(t, fixture.work, "switch", "--quiet", "-c", "other", fixture.base)
			fixture.commit("a.txt", "integration side\n", "conflicting a")
			gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
			gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
		}, LaneCutConflict},
		"empty delta": {func(fixture *cutFixture) {
			gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
		}, LaneCutEmpty},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newCutFixture(t)
			test.prepare(fixture)
			result, err := CutLane(ctx, fixture.options())
			if err != nil || result.Finding != test.finding || result.ExitCode() != 1 {
				t.Fatalf("result = %+v err = %v, want %s", result, err, test.finding)
			}
			if test.finding == LaneCutConflict && strings.Join(result.Conflicts, ",") != "a.txt" {
				t.Fatalf("conflicts = %v", result.Conflicts)
			}
			if !strings.Contains(LaneCutText(result), "finding: "+test.finding) {
				t.Fatalf("text = %q", LaneCutText(result))
			}
			if lanes := fixture.originLanes(); lanes != "" || len(fixture.cuts) != 0 {
				t.Fatalf("a refused cut left lanes %q or records %+v", lanes, fixture.cuts)
			}
		})
	}
}

func TestCutLaneRefusesInvalidInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.Integration = "-x"
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("bad integration: %+v %v", result, err)
	}
	options = fixture.options()
	options.resolve = func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
		return worktrees.LaneCutWorktree{}, errors.New("no claim")
	}
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("not a worktree: %+v %v", result, err)
	}
	options = fixture.options()
	options.resolve = func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
		return worktrees.LaneCutWorktree{Root: fixture.work, Task: "a/b", Branch: "wb-task"}, nil
	}
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("task with a slash: %+v %v", result, err)
	}
	options = fixture.options()
	options.Integration = "integration/missing"
	if result, err := CutLane(ctx, options); err != nil || result.Finding != LaneCutInvalid {
		t.Fatalf("missing integration branch: %+v %v", result, err)
	}
}

func TestCutLaneNumbersAfterTheHighestLaneAndReplacesUnmergedOnes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	// The first lane is merged into the integration branch, as
	// wb integration merge would.
	gateGit(t, fixture.work, "switch", "--quiet", "-c", "merge", "origin/integration/d")
	gateGit(t, fixture.work, "merge", "--quiet", "--no-ff", "--no-edit", first.LaneSHA)
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gateGit(t, fixture.work, "switch", "--quiet", "wb-task")
	// A foreign lane nobody recorded here, and a non-numeric one, are kept.
	gateGit(t, fixture.work, "push", "--quiet", "origin", fixture.base+":refs/heads/lane/wb-task/4", fixture.base+":refs/heads/lane/wb-task/x")
	fixture.commit("d.txt", "d\n", "fix: round two")
	fixture.push()
	second := mustCut(t)(CutLane(ctx, fixture.options()))
	if second.Lane != "lane/wb-task/5" || len(second.Replaced) != 0 || len(second.Kept) != 2 {
		t.Fatalf("second = %+v", second)
	}
	fixture.commit("e.txt", "e\n", "fix: round three")
	fixture.push()
	third := mustCut(t)(CutLane(ctx, fixture.options()))
	if third.Lane != "lane/wb-task/6" || strings.Join(third.Replaced, ",") != "lane/wb-task/5" {
		t.Fatalf("third = %+v", third)
	}
	lanes := fixture.originLanes()
	for _, want := range []string{"lane/wb-task/1 " + first.LaneSHA, "lane/wb-task/4 ", "lane/wb-task/6 " + third.LaneSHA} {
		if !strings.Contains(lanes, want) {
			t.Errorf("origin lanes lack %q:\n%s", want, lanes)
		}
	}
	if strings.Contains(lanes, "lane/wb-task/5") {
		t.Fatalf("the replaced unmerged lane is still on origin:\n%s", lanes)
	}
	text := LaneCutText(third)
	if !strings.Contains(text, "replaced: lane/wb-task/5") || !strings.Contains(text, "kept: lane/wb-task/1 (merged into origin/integration/d)") {
		t.Fatalf("text = %q", text)
	}
}

func TestCutLaneRefusesALaneThatMovedOnOrigin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	moved := gateGit(t, fixture.work, "rev-parse", "HEAD~1")
	gateGit(t, fixture.work, "push", "--quiet", "--force", "origin", moved+":refs/heads/"+first.Lane)
	fixture.commit("d.txt", "d\n", "fix: round two")
	fixture.push()
	result, err := CutLane(ctx, fixture.options())
	if err != nil || result.Finding != LaneCutLeaseMismatch || result.ExitCode() != 1 || result.Lane != "" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if lanes := fixture.originLanes(); lanes != "lane/wb-task/1 "+moved || len(fixture.cuts) != 1 {
		t.Fatalf("a refused cut changed origin %q or records %+v", lanes, fixture.cuts)
	}
}

func TestCutLaneReportsALeaseLostAfterThePush(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	first := mustCut(t)(CutLane(ctx, fixture.options()))
	fixture.commit("d.txt", "d\n", "fix: round two")
	fixture.push()
	options := fixture.options()
	// The earlier lane moves between the read and the delete.
	options.record = func(_ context.Context, _, _ string, cut worktrees.LaneCut) error {
		gateGit(t, fixture.work, "push", "--quiet", "--force", "origin", fixture.base+":refs/heads/"+first.Lane)
		fixture.cuts = append(fixture.cuts, cut)
		return nil
	}
	result, err := CutLane(ctx, options)
	if err != nil || result.Finding != LaneCutLeaseMismatch || result.Lane != "lane/wb-task/2" || len(result.Kept) != 1 {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if lanes := fixture.originLanes(); !strings.Contains(lanes, "lane/wb-task/1 "+fixture.base) {
		t.Fatalf("the moved lane was deleted: %s", lanes)
	}
}

func TestCutLaneSurfacesPortAndGitFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	options := fixture.options()
	options.record = func(context.Context, string, string, worktrees.LaneCut) error { return errors.New("journal locked") }
	if _, err := CutLane(ctx, options); err == nil || !strings.Contains(err.Error(), "journal locked") {
		t.Fatalf("record failure = %v", err)
	}
	if lanes := fixture.originLanes(); lanes != "" {
		t.Fatalf("an unrecorded cut was pushed: %s", lanes)
	}
	options = fixture.options()
	options.recorded = func(string) ([]worktrees.LaneCut, error) { return nil, errors.New("journal unreadable") }
	if _, err := CutLane(ctx, options); err == nil {
		t.Fatal("an unreadable Work Log was ignored")
	}
	options = fixture.options()
	options.resolve = func(context.Context, string, string) (worktrees.LaneCutWorktree, error) {
		return worktrees.LaneCutWorktree{Root: t.TempDir(), Task: "wb-task", Branch: "wb-task"}, nil
	}
	if _, err := CutLane(ctx, options); err == nil {
		t.Fatal("a directory that is not a repository cut a lane")
	}
}

func TestFirstCommitSubjectFallsBackToTheMergeBase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newCutFixture(t)
	git := batchGit{run: runner.New(), dir: fixture.work}
	for _, base := range []string{"", strings.Repeat("f", 40)} {
		subject, err := firstCommitSubject(ctx, git, base, "refs/remotes/origin/main")
		if err != nil || subject != "feat: the first work commit" {
			t.Fatalf("base %q: subject = %q err = %v", base, subject, err)
		}
	}
	head := gateGit(t, fixture.work, "rev-parse", "HEAD")
	if subject, err := firstCommitSubject(ctx, git, head, "refs/remotes/origin/main"); err != nil || subject != "fix: a follow-up" {
		t.Fatalf("no commits after base: subject = %q err = %v", subject, err)
	}
}

func TestLaneCutDefaultPortsAreProduction(t *testing.T) {
	t.Parallel()
	options := LaneCutOptions{}.resolvePorts()
	if options.run == nil || options.resolve == nil || options.record == nil || options.recorded == nil {
		t.Fatal("a default port is nil")
	}
}
