//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/orchestrate"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func laneGitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

func laneCutCLI(t *testing.T, projects string, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := cwCovExec(t, projects, func() *cobra.Command { return newLaneCmd(&invocation{projectsRoot: projects}) }, append([]string{"cut"}, args...)...)
	return stdout, err
}

//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2ELaneCutPushesARecordedOneCommitLane(t *testing.T) {
	projects, _, worktree := initGCFixture(t)
	if err := os.Remove(filepath.Join(worktree, "wip.txt")); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(filepath.Dir(projects), "remote.git")
	// The integration branch, and an earlier lane of this task that is
	// already integration history (merged), which a cut keeps.
	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d", "HEAD:refs/heads/lane/gc-cli/1")
	if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gcGit(t, worktree, "add", "feature.txt")
	gcGit(t, worktree, "commit", "--quiet", "-m", "feat: lane cut journey")

	// An unpushed head refuses with exit 1 and creates no lane.
	stdout, err := laneCutCLI(t, projects, "--integration", "integration/d", "--worktree", worktree)
	if code := exitCodeOf(t, err); code != exitFindings || !strings.Contains(stdout, "finding: "+orchestrate.LaneCutUnpushed) {
		t.Fatalf("unpushed cut exit = %d stdout = %s", code, stdout)
	}
	if lanes := laneGitOutput(t, remote, "for-each-ref", "--format=%(refname:short)", "refs/heads/lane/"); lanes != "lane/gc-cli/1" {
		t.Fatalf("a refused cut changed the lanes: %q", lanes)
	}

	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/gc-cli")
	stdout, err = laneCutCLI(t, projects, "--integration", "integration/d", "--worktree", worktree, "--json")
	if err != nil {
		t.Fatalf("cut: %v\n%s", err, stdout)
	}
	var cut orchestrate.LaneCutResult
	if err := json.Unmarshal([]byte(stdout), &cut); err != nil {
		t.Fatalf("json: %v\n%s", err, stdout)
	}
	head := laneGitOutput(t, worktree, "rev-parse", "HEAD")
	integration := laneGitOutput(t, remote, "rev-parse", "refs/heads/integration/d")
	if cut.Lane != "lane/gc-cli/2" || cut.WorkHead != head || cut.Task != "gc-cli" {
		t.Fatalf("cut = %+v", cut)
	}
	if got := laneGitOutput(t, remote, "rev-parse", "refs/heads/"+cut.Lane); got != cut.LaneSHA {
		t.Fatalf("origin %s = %s, want %s", cut.Lane, got, cut.LaneSHA)
	}
	if parents := strings.Fields(laneGitOutput(t, remote, "rev-list", "--parents", "-n", "1", cut.LaneSHA)); len(parents) != 2 || parents[1] != integration {
		t.Fatalf("lane parents = %v, want only %s", parents, integration)
	}
	mergeTree, _, _ := strings.Cut(laneGitOutput(t, worktree, "merge-tree", "--write-tree", "origin/integration/d", head), "\n")
	if tree := laneGitOutput(t, remote, "rev-parse", cut.LaneSHA+"^{tree}"); tree != mergeTree {
		t.Fatalf("lane tree = %s, want merge-tree %s", tree, mergeTree)
	}
	if message := laneGitOutput(t, remote, "log", "-1", "--format=%B", cut.LaneSHA); !strings.HasPrefix(message, "feat: lane cut journey\n") || !strings.Contains(message, head) {
		t.Fatalf("lane message = %q", message)
	}
	recorded, err := worktrees.LaneCuts(worktree, "gc-cli")
	if err != nil || len(recorded) != 1 || recorded[0] != (worktrees.LaneCut{Lane: cut.Lane, LaneSHA: cut.LaneSHA, WorkHead: head, Integration: "integration/d"}) {
		t.Fatalf("Work Log cuts = %+v err = %v", recorded, err)
	}

	// A fix on the work branch while lane 2 is unmerged (reviewed
	// land=no): the next cut skips it and leaves every earlier lane.
	if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("feature, fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gcGit(t, worktree, "commit", "--quiet", "-am", "fix: review round")
	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/gc-cli")
	stdout, err = laneCutCLI(t, projects, "--integration", "integration/d", "--worktree", worktree)
	if err != nil {
		t.Fatalf("second cut: %v\n%s", err, stdout)
	}
	third := laneGitOutput(t, remote, "rev-parse", "refs/heads/lane/gc-cli/3")
	if stdout != "lane/gc-cli/3 "+third+"\n" {
		t.Fatalf("second cut stdout = %q", stdout)
	}
	if lanes := laneGitOutput(t, remote, "for-each-ref", "--format=%(refname:short)", "refs/heads/lane/"); lanes != "lane/gc-cli/1\nlane/gc-cli/2\nlane/gc-cli/3" {
		t.Fatalf("origin lanes = %q", lanes)
	}
	// After lane 3 merges, a cut waits for the work branch to sync; after
	// the sync a revert stays reverted in the next lane.
	laneMergeIntoIntegration(t, worktree, third)
	stdout, err = laneCutCLI(t, projects, "--integration", "integration/d", "--worktree", worktree)
	if exitCodeOf(t, err) != exitFindings || !strings.Contains(stdout, orchestrate.LaneCutSync) || !strings.Contains(stdout, "lane/gc-cli/3") {
		t.Fatalf("unsynced cut: %v\n%s", err, stdout)
	}
	gcGit(t, worktree, "fetch", "--quiet", "origin")
	gcGit(t, worktree, "merge", "--quiet", "--no-edit", "origin/integration/d")
	gcGit(t, worktree, "rm", "--quiet", "feature.txt")
	gcGit(t, worktree, "commit", "--quiet", "-m", "revert: drop the feature")
	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/gc-cli")
	if stdout, err = laneCutCLI(t, projects, "--integration", "integration/d", "--worktree", worktree); err != nil {
		t.Fatalf("revert cut: %v\n%s", err, stdout)
	}
	if files := laneGitOutput(t, remote, "ls-tree", "--name-only", "refs/heads/lane/gc-cli/4"); strings.Contains(files, "feature.txt") {
		t.Fatalf("the revert was lost: lane 4 holds %q", files)
	}

	// A dirty tree refuses before anything else; bad usage is exit 2.
	if err := os.WriteFile(filepath.Join(worktree, "dirty.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := laneCutCLI(t, projects, "--integration", "integration/d", "--worktree", worktree, "--format", "json"); exitCodeOf(t, err) != exitFindings {
		t.Fatalf("dirty cut err = %v", err)
	}
	if _, err := laneCutCLI(t, projects, "--worktree", worktree); exitCodeOf(t, err) != exitUsage {
		t.Fatalf("missing --integration err = %v", err)
	}
}

// laneMergeIntoIntegration merges lane into origin's integration/d with a
// merge commit, as wb integration merge does, from a detached checkout.
func laneMergeIntoIntegration(t *testing.T, worktree, lane string) {
	t.Helper()
	branch := laneGitOutput(t, worktree, "rev-parse", "--abbrev-ref", "HEAD")
	gcGit(t, worktree, "fetch", "--quiet", "origin", "+refs/heads/integration/d:refs/remotes/origin/integration/d")
	gcGit(t, worktree, "switch", "--quiet", "--detach", "origin/integration/d")
	gcGit(t, worktree, "merge", "--quiet", "--no-ff", "--no-edit", lane)
	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	gcGit(t, worktree, "switch", "--quiet", branch)
}

// TestE2EConcurrentLaneCutsNeverWedgeTheTask runs two cuts of one task at
// once through the production ports: the task lock serialises them, every
// published lane is recorded and nothing else is, and a later cut succeeds.
//
//nolint:paralleltest // the git fixture pins HOME and WB_PROJECTS_ROOT with t.Setenv.
func TestE2EConcurrentLaneCutsNeverWedgeTheTask(t *testing.T) {
	projects, _, worktree := initGCFixture(t)
	if err := os.Remove(filepath.Join(worktree, "wip.txt")); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(filepath.Dir(projects), "remote.git")
	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/integration/d")
	if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gcGit(t, worktree, "add", "feature.txt")
	gcGit(t, worktree, "commit", "--quiet", "-m", "feat: concurrent cuts")
	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/gc-cli")

	options := orchestrate.LaneCutOptions{ProjectsRoot: projects, Worktree: worktree, Integration: "integration/d"}
	type outcome struct {
		result orchestrate.LaneCutResult
		err    error
	}
	outcomes := make(chan outcome, 2)
	for range 2 {
		go func() {
			result, err := orchestrate.CutLane(context.Background(), options)
			outcomes <- outcome{result, err}
		}()
	}
	var published []orchestrate.LaneCutResult
	for range 2 {
		got := <-outcomes
		if got.err != nil {
			t.Fatalf("a concurrent cut failed: %v", got.err)
		}
		switch {
		case got.result.ExitCode() == 0:
			published = append(published, got.result)
		case got.result.Finding != orchestrate.LaneCutBusy:
			t.Fatalf("the losing cut = %+v", got.result)
		}
	}
	// Either the lock turned one away, or the two ran one after the other
	// and published distinct lanes; each published lane is on origin and
	// recorded, and nothing else is.
	if len(published) == 0 || (len(published) == 2 && published[0].Lane == published[1].Lane) {
		t.Fatalf("published = %+v", published)
	}
	recorded, err := worktrees.LaneCuts(worktree, "gc-cli")
	if err != nil || len(recorded) != len(published) {
		t.Fatalf("Work Log cuts = %+v err = %v, published %+v", recorded, err, published)
	}
	want := map[string]bool{}
	for _, cut := range published {
		want[cut.Lane+" "+cut.LaneSHA] = true
	}
	lanes := strings.Split(laneGitOutput(t, remote, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/lane/"), "\n")
	if len(lanes) != len(published) {
		t.Fatalf("origin lanes = %q, published %+v", lanes, published)
	}
	for _, lane := range lanes {
		if !want[lane] {
			t.Fatalf("origin lane %q was not published by a cut", lane)
		}
	}

	laneMergeIntoIntegration(t, worktree, published[0].LaneSHA)
	gcGit(t, worktree, "merge", "--quiet", "--no-edit", "origin/integration/d")
	if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("feature, fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gcGit(t, worktree, "commit", "--quiet", "-am", "fix: after the race")
	gcGit(t, worktree, "push", "--quiet", "origin", "HEAD:refs/heads/gc-cli")
	third, err := orchestrate.CutLane(context.Background(), options)
	if err != nil || third.ExitCode() != 0 || third.Lane != fmt.Sprintf("lane/gc-cli/%d", len(published)+1) {
		t.Fatalf("the cut after the race = %+v err = %v", third, err)
	}
}
