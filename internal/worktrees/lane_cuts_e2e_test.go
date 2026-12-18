//go:build e2e

package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
