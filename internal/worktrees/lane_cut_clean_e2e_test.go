//go:build e2e

package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// laneTask is a WB task whose work branch is pushed and cut into lanes
// against integration/d, as `wb lane cut` does.
type laneTask struct {
	t        *testing.T
	fixture  *gitFixture
	name     string
	result   CreateResult
	lanes    []LaneCut
	worktree string
}

func newLaneTask(t *testing.T, fixture *gitFixture, task string) *laneTask {
	t.Helper()
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: task, WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &laneTask{t: t, fixture: fixture, name: task, result: created[0], worktree: created[0].WorktreeDir}
}

// work commits contents to file on the work branch and pushes it.
func (task *laneTask) work(file, contents string) {
	t := task.t
	t.Helper()
	if err := os.WriteFile(filepath.Join(task.worktree, file), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, task.worktree, "add", file)
	gitTest(t, task.worktree, "commit", "-m", "work on "+file)
	gitTest(t, task.worktree, "push", "--quiet", "origin", "HEAD:refs/heads/"+task.result.Branch)
}

// cut makes lane/<task>/<n> from the work head onto origin/integration/d,
// records it in the Work Log and pushes it, then merges it into the
// integration branch as wb integration merge would.
func (task *laneTask) cut() LaneCut {
	t := task.t
	t.Helper()
	ctx := context.Background()
	gitTest(t, task.worktree, "fetch", "--quiet", "origin", "integration/d")
	head := gitTestOutput(t, task.worktree, "rev-parse", "HEAD")
	mergeTree := []string{"merge-tree", "--write-tree"}
	if len(task.lanes) > 0 {
		// The earlier lane is merged: its work head is the merge base.
		mergeTree = append(mergeTree, "--merge-base", task.lanes[len(task.lanes)-1].WorkHead)
	}
	tree, _, _ := strings.Cut(gitTestOutput(t, task.worktree, append(mergeTree, "FETCH_HEAD", head)...), "\n")
	sha := gitTestOutput(t, task.worktree, "commit-tree", tree, "-p", "FETCH_HEAD", "-m", "lane of "+task.result.Branch)
	cut := LaneCut{Lane: "lane/" + task.name + "/" + string(rune('1'+len(task.lanes))), LaneSHA: sha, WorkHead: head, Integration: "integration/d"}
	gitTest(t, task.worktree, "push", "--quiet", "origin", sha+":refs/heads/"+cut.Lane)
	if err := RecordLaneCut(ctx, task.fixture.projectsRoot, task.worktree, cut); err != nil {
		t.Fatal(err)
	}
	gitTest(t, task.fixture.canonical, "fetch", "--quiet", "origin", "integration/d")
	gitTest(t, task.fixture.canonical, "switch", "--quiet", "--detach", "FETCH_HEAD")
	gitTest(t, task.fixture.canonical, "merge", "--quiet", "--no-ff", "-m", "Merge "+cut.Lane, sha)
	gitTest(t, task.fixture.canonical, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gitTest(t, task.fixture.canonical, "switch", "--quiet", "main")
	task.lanes = append(task.lanes, cut)
	return cut
}

func originLanes(t *testing.T, fixture *gitFixture, task string) string {
	t.Helper()
	return gitTestOutput(t, fixture.remote, "for-each-ref", "--format=%(refname:short)", "refs/heads/lane/"+task+"/")
}

// TestE2ECleanRetiresALandedWorkBranchAndEveryLane covers both outcomes of
// REQ lane-cleanup in one sweep after integration/d is promoted to main with
// a merge commit: a task whose last cut is exactly its work head is retired
// with all its lanes; a task that reverted a change after its last cut
// (Opus sc5) is kept with its lane, and its row says why.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ECleanRetiresALandedWorkBranchAndEveryLane(t *testing.T) {
	fixture := newGitFixture(t)
	// A fake gh answers every read with no pull request, so nothing reaches
	// the network.
	installPullRequestResponses(t, "[]", "")
	gitTest(t, fixture.canonical, "push", "--quiet", "origin", "main:refs/heads/integration/d")

	landed := newLaneTask(t, fixture, "lane-landed")
	resolved, err := ResolveLaneCutWorktree(context.Background(), fixture.projectsRoot, landed.worktree)
	if err != nil || resolved.Task != "lane-landed" || resolved.Branch != landed.result.Branch || resolved.BaseSHA != landed.result.BaseSHA {
		t.Fatalf("resolved = %+v err = %v", resolved, err)
	}
	landed.work("feature.txt", "first\n")
	landed.cut()
	landed.work("feature.txt", "first, fixed\n")
	last := landed.cut()

	kept := newLaneTask(t, fixture, "lane-kept")
	kept.work("other.txt", "other\n")
	keptCut := kept.cut()

	gitTest(t, fixture.canonical, "fetch", "--quiet", "origin", "integration/d")
	gitTest(t, fixture.canonical, "merge", "--quiet", "--no-ff", "-m", "Promote integration/d (#9)", "FETCH_HEAD")
	gitTest(t, fixture.canonical, "push", "--quiet", "origin", "main")
	// The kept task reverts its change after the cut that landed.
	gitTest(t, kept.worktree, "rm", "--quiet", "other.txt")
	gitTest(t, kept.worktree, "commit", "--quiet", "-m", "revert other.txt")
	gitTest(t, kept.worktree, "push", "--quiet", "origin", "HEAD:refs/heads/"+kept.result.Branch)

	now := time.Date(2026, time.December, 19, 12, 0, 0, 0, time.UTC)
	options := CleanOptions{ProjectsRoot: fixture.projectsRoot, Repository: "acme/app", SkipSizes: true,
		SessionFreshness: DisableSessionFreshness, Now: func() time.Time { return now }}
	plan, err := Clean(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]GCEntry{}
	for _, entry := range plan.Worktrees.Entries {
		rows[entry.Task] = entry
	}
	if row := rows["lane-landed"]; !row.Eligible || row.Class != GCClassLandedClean || !strings.Contains(row.Reason, shortSHA(last.LaneSHA)) {
		t.Fatalf("landed row = %+v reason=%q", row, row.Reason)
	}
	if row := rows["lane-kept"]; row.Eligible || !strings.Contains(row.Reason, "not exactly the work head") {
		t.Fatalf("kept row = %+v", row)
	}

	// --scope all also retires the work branch's origin ref and the task's
	// lanes (the default local scope keeps them, as for every other landed
	// branch).
	options.Apply, options.Scope = true, CleanScopeAll
	if _, err := Clean(context.Background(), options); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(landed.worktree); !os.IsNotExist(err) {
		t.Fatalf("the landed checkout survived: %v", err)
	}
	if branch := gitTestOutput(t, fixture.canonical, "branch", "--list", landed.result.Branch); branch != "" {
		t.Fatalf("the landed work branch survived locally: %q", branch)
	}
	if branch := gitTestOutput(t, fixture.remote, "for-each-ref", "--format=%(refname:short)", "refs/heads/"+landed.result.Branch); branch != "" {
		t.Fatalf("the landed work branch survived on origin: %q", branch)
	}
	if lanes := originLanes(t, fixture, "lane-landed"); lanes != "" {
		t.Fatalf("lanes survived on origin: %q (last cut %s)", lanes, last.Lane)
	}
	if _, err := os.Stat(kept.worktree); err != nil {
		t.Fatalf("the kept checkout was removed: %v", err)
	}
	if branch := gitTestOutput(t, fixture.remote, "for-each-ref", "--format=%(refname:short)", "refs/heads/"+kept.result.Branch); branch != kept.result.Branch {
		t.Fatalf("the kept work branch on origin = %q", branch)
	}
	// The kept task's lane landed too, but the branch sweep never deletes a
	// lane: it goes only with its task.
	if lanes := originLanes(t, fixture, "lane-kept"); lanes != keptCut.Lane {
		t.Fatalf("the kept task's lanes on origin = %q", lanes)
	}
}
