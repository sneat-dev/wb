//go:build e2e

package orchestrate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/worktrees"
)

// wb worktree land is the other verb that merges into the default branch: a
// landed branch that carries a lane merge retires the lane-cut task exactly as
// a promotion does (REQ lane-cut-cleanup).
//
//nolint:paralleltest // Engine fixture installs the process-wide GH/PATH shim with t.Setenv.
func TestE2ELandWorktreeMergeRetiresALaneCutTaskItCarriedInExactly(t *testing.T) {
	fixture := newEngineFixture(t)
	ctx := context.Background()
	runEngineGit(t, fixture.canonical, "push", "--quiet", "origin", "main:refs/heads/integration/d")
	created, err := worktrees.Create(ctx, []string{fixture.repository.Slug}, worktrees.CreateOptions{
		ProjectsRoot: fixture.githubDir, Operation: "lane-task", WorkLog: worktrees.WorkLogOptions{Model: "unknown"},
	})
	if err != nil || len(created) != 1 {
		t.Fatal(created, err)
	}
	work := created[0]
	writeEngineFile(t, filepath.Join(work.WorktreeDir, "feature.txt"), "feature\n")
	runEngineGit(t, work.WorktreeDir, "add", "feature.txt")
	runEngineGit(t, work.WorktreeDir, "commit", "--quiet", "-m", "feat: the lane's work")
	runEngineGit(t, work.WorktreeDir, "push", "--quiet", "origin", "HEAD:refs/heads/"+work.Branch)
	cut, err := CutLane(ctx, LaneCutOptions{ProjectsRoot: fixture.githubDir, Worktree: work.WorktreeDir, Integration: "integration/d"})
	if err != nil || cut.ExitCode() != 0 {
		t.Fatalf("cut = %+v err = %v", cut, err)
	}
	// The landed branch merges the lane with git's own merge.
	source := createMergeSource(t, fixture, "carrier", "feature/carrier", "carrier.txt", "carrier\n")
	runEngineGit(t, source.WorktreeDir, "fetch", "--quiet", "origin", cut.Lane)
	runEngineGit(t, source.WorktreeDir, "merge", "--quiet", "--no-ff", "--no-edit", cut.LaneSHA)
	receipt, err := PrepareWorktreeMerge(ctx, WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	landed, err := LandWorktreeMerge(ctx, WorktreeMergeLandOptions{
		ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Route: WorktreeMergeRouteAuto,
		Cleanup: true, Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if landed.Status != WorktreeMergeComplete || len(landed.LaneCleanup) != 1 || !landed.LaneCleanup[0].Retired || landed.LaneCleanup[0].Task != "lane-task" {
		t.Fatalf("status %s lane cleanup %+v", landed.Status, landed.LaneCleanup)
	}
	if _, err := os.Stat(work.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("the lane-cut checkout was kept: %v", err)
	}
	for _, branch := range []string{work.Branch, cut.Lane} {
		if strings.TrimSpace(runEngineGit(t, fixture.canonical, "ls-remote", "origin", "refs/heads/"+branch)) != "" {
			t.Errorf("origin still has %s", branch)
		}
	}
}
