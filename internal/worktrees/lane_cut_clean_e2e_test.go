//go:build e2e

package worktrees

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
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
	if err := RecordLaneCut(ctx, task.fixture.projectsRoot, task.worktree, cut); err != nil {
		t.Fatal(err)
	}
	gitTest(t, task.worktree, "push", "--quiet", "origin", sha+":refs/heads/"+cut.Lane)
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
// REQ lane-cleanup in one sweep: a task whose last cut reached main through a
// squashed promotion pull request (answered through the GitHub observer
// seam) is retired with all its lanes; a task with a commit after its last
// cut is kept and its row says why.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ECleanRetiresALandedWorkBranchAndEveryLane(t *testing.T) {
	fixture := newGitFixture(t)
	// A fake gh answers every other read with no pull request, so nothing
	// reaches the network.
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

	// The promotion lands integration/d on main as one squash commit, so no
	// lane is an ancestor of main: only the merged pull request proves it.
	gitTest(t, fixture.canonical, "fetch", "--quiet", "origin", "integration/d")
	gitTest(t, fixture.canonical, "merge", "--quiet", "--squash", "FETCH_HEAD")
	gitTest(t, fixture.canonical, "commit", "--quiet", "-m", "Promote integration/d (#9)")
	gitTest(t, fixture.canonical, "push", "--quiet", "origin", "main")
	squash := gitTestOutput(t, fixture.canonical, "rev-parse", "HEAD")
	kept.work("other.txt", "other, after the cut\n")

	mergedAt := time.Date(2026, time.December, 17, 12, 0, 0, 0, time.UTC)
	promotion, err := json.Marshal([]map[string]any{{
		"number": 9, "html_url": "https://github.com/acme/app/pull/9", "state": "closed", "merged_at": mergedAt.Format(time.RFC3339),
		"head": map[string]any{"ref": "integration/d", "sha": strings.Repeat("e", 40)}, "base": map[string]any{"ref": "main", "sha": ""},
		"merge_commit_sha": squash,
	}})
	if err != nil {
		t.Fatal(err)
	}
	laneCommits := map[string]bool{keptCut.LaneSHA: true}
	for _, cut := range landed.lanes {
		laneCommits[cut.LaneSHA] = true
	}
	var asked []string
	ctx := githubobserver.WithReader(context.Background(), githubobserver.Reader{
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			endpoint := args[len(args)-1]
			asked = append(asked, endpoint)
			sha := strings.TrimSuffix(strings.TrimPrefix(endpoint, "repos/acme/app/commits/"), "/pulls")
			if laneCommits[sha] {
				return githubobserver.CommandResponse{Stdout: promotion}
			}
			return githubobserver.CommandResponse{Stdout: []byte("[]")}
		},
	})

	options := CleanOptions{ProjectsRoot: fixture.projectsRoot, Repository: "acme/app", SkipSizes: true,
		SessionFreshness: DisableSessionFreshness, Now: func() time.Time { return mergedAt.Add(48 * time.Hour) }}
	plan, err := Clean(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]GCEntry{}
	for _, entry := range plan.Worktrees.Entries {
		rows[entry.Task] = entry
	}
	if row := rows["lane-landed"]; !row.Eligible || row.Class != GCClassLandedClean || !strings.Contains(row.Reason, shortSHA(squash)) {
		t.Fatalf("landed row = %+v (asked %v)", row, asked)
	}
	if row := rows["lane-kept"]; row.Eligible || !strings.Contains(row.Reason, "commits after last cut "+keptCut.Lane) {
		t.Fatalf("kept row = %+v", row)
	}

	// --scope all also retires the work branch's origin ref (the default
	// local scope keeps it, as for every other landed branch).
	options.Apply, options.Scope = true, CleanScopeAll
	if _, err := Clean(ctx, options); err != nil {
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
	if branch := gitTestOutput(t, fixture.remote, "for-each-ref", "--format=%(refname:short)", "refs/heads/"+kept.result.Branch); branch != kept.result.Branch {
		t.Fatalf("the kept work branch on origin = %q", branch)
	}
	if lanes := originLanes(t, fixture, "lane-landed"); lanes != "" {
		t.Fatalf("lanes survived on origin: %q (last cut %s)", lanes, last.Lane)
	}
	if _, err := os.Stat(kept.worktree); err != nil {
		t.Fatalf("the kept checkout was removed: %v", err)
	}
	// The kept task's own lane landed with the promotion, so --scope all's
	// sweep of landed origin branches may retire it; its checkout and work
	// branch stay, and its Work Log still records the cut.
	if cuts, err := LaneCuts(kept.worktree); err != nil || len(cuts) != 1 || cuts[0].Lane != keptCut.Lane {
		t.Fatalf("the kept task's recorded cuts = %+v (%v)", cuts, err)
	}
}
