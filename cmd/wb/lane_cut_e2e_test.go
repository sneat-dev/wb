//go:build e2e

package main

import (
	"encoding/json"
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
	recorded, err := worktrees.LaneCuts(worktree)
	if err != nil || len(recorded) != 1 || recorded[0] != (worktrees.LaneCut{Lane: cut.Lane, LaneSHA: cut.LaneSHA, WorkHead: head, Integration: "integration/d"}) {
		t.Fatalf("Work Log cuts = %+v err = %v", recorded, err)
	}

	// A fix on the work branch and a second cut: the unmerged lane 2 is
	// replaced under its recorded lease, the merged lane 1 is kept.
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
	if !strings.HasPrefix(stdout, "lane/gc-cli/3 "+third+"\n") || !strings.Contains(stdout, "replaced: lane/gc-cli/2") {
		t.Fatalf("second cut stdout = %q", stdout)
	}
	if lanes := laneGitOutput(t, remote, "for-each-ref", "--format=%(refname:short)", "refs/heads/lane/"); lanes != "lane/gc-cli/1\nlane/gc-cli/3" {
		t.Fatalf("origin lanes = %q", lanes)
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
