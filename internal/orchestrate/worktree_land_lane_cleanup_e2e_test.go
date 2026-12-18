//go:build e2e

package orchestrate

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/worktrees"
)

// laneCarrier is a WB task whose work branch was cut into a lane, and a
// prepared wb worktree land receipt of a branch that merged that lane with
// git's own merge.
type laneCarrier struct {
	fixture engineFixture
	work    worktrees.CreateResult
	cut     LaneCutResult
	receipt WorktreeMergeReceipt
	before  string
	source  string
}

// newLaneCarrier builds a laneCarrier; revert makes the carrier revert the
// lane merge after it.
func newLaneCarrier(t *testing.T, revert bool) *laneCarrier {
	t.Helper()
	fixture := newEngineFixture(t)
	ctx := context.Background()
	runEngineGit(t, fixture.canonical, "push", "--quiet", "origin", "main:refs/heads/integration/d")
	// Lane cleanup binds origin to the task's repository: name it by a path
	// ending in acme/app.git.
	named := filepath.Join(filepath.Dir(fixture.repository.CloneURL), "named", "acme", "app.git")
	if err := os.MkdirAll(filepath.Dir(named), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fixture.repository.CloneURL, named); err != nil {
		t.Fatal(err)
	}
	runEngineGit(t, fixture.canonical, "remote", "set-url", "origin", named)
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
	source := createMergeSource(t, fixture, "carrier", "feature/carrier", "carrier.txt", "carrier\n")
	runEngineGit(t, source.WorktreeDir, "fetch", "--quiet", "origin", cut.Lane)
	runEngineGit(t, source.WorktreeDir, "merge", "--quiet", "--no-ff", "--no-edit", cut.LaneSHA)
	if revert {
		runEngineGit(t, source.WorktreeDir, "revert", "--no-edit", "-m", "1", "HEAD")
	}
	receipt, err := PrepareWorktreeMerge(ctx, WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	before := strings.Fields(runEngineGit(t, fixture.canonical, "ls-remote", "origin", "refs/heads/main"))[0]
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	return &laneCarrier{fixture: fixture, work: work, cut: cut, receipt: receipt, before: before, source: source.WorktreeDir}
}

func (carrier *laneCarrier) land(t *testing.T, cleanup bool) WorktreeMergeReceipt {
	t.Helper()
	landed, err := carrier.try(cleanup)
	if err != nil {
		t.Fatal(err)
	}
	return landed
}

func (carrier *laneCarrier) try(cleanup bool) (WorktreeMergeReceipt, error) {
	return LandWorktreeMerge(context.Background(), WorktreeMergeLandOptions{
		ProjectsRoot: carrier.fixture.githubDir, Receipt: carrier.receipt.ReceiptPath, Route: WorktreeMergeRouteAuto,
		Cleanup: cleanup, Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
	})
}

func (carrier *laneCarrier) originHas(t *testing.T, branch string) bool {
	t.Helper()
	return strings.TrimSpace(runEngineGit(t, carrier.fixture.canonical, "ls-remote", "origin", "refs/heads/"+branch)) != ""
}

// assertKept fails unless the task's checkout, work branch and lane remain.
func (carrier *laneCarrier) assertKept(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(carrier.work.WorktreeDir); err != nil || !carrier.originHas(t, carrier.work.Branch) || !carrier.originHas(t, carrier.cut.Lane) {
		t.Fatalf("a kept task lost its checkout (%v) or origin refs", err)
	}
}

// wb worktree land is the other verb that merges into the default branch: a
// landed branch that carries a lane merge retires the lane-cut task exactly as
// a promotion does (REQ lane-cut-cleanup).
//
//nolint:paralleltest // Engine fixture installs the process-wide GH/PATH shim with t.Setenv.
func TestE2ELandWorktreeMergeRetiresALaneCutTaskItCarriedIn(t *testing.T) {
	carrier := newLaneCarrier(t, false)
	landed := carrier.land(t, true)
	if landed.Status != WorktreeMergeComplete || len(landed.LaneCleanup) != 1 || !landed.LaneCleanup[0].Retired || landed.LaneCleanup[0].Task != "lane-task" {
		t.Fatalf("status %s lane cleanup %+v", landed.Status, landed.LaneCleanup)
	}
	// The receipt records the exact server landing and the tip it replaced.
	if landed.ServerLandingBase != carrier.before || landed.ServerLandingSHA != carrier.receipt.Candidate.SHA {
		t.Fatalf("server landing %s over %s, want %s over %s", landed.ServerLandingSHA, landed.ServerLandingBase, carrier.receipt.Candidate.SHA, carrier.before)
	}
	if _, err := os.Stat(carrier.work.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("the lane-cut checkout was kept: %v", err)
	}
	for _, branch := range []string{carrier.work.Branch, carrier.cut.Lane} {
		if carrier.originHas(t, branch) {
			t.Errorf("origin still has %s", branch)
		}
	}
}

// Opus R5: the carrier merged the lane exactly, then reverted it.
//
//nolint:paralleltest // Engine fixture installs the process-wide GH/PATH shim with t.Setenv.
func TestE2ELandWorktreeMergeKeepsALaneCutTaskItsCarrierReverted(t *testing.T) {
	carrier := newLaneCarrier(t, true)
	landed := carrier.land(t, true)
	if len(landed.LaneCleanup) != 1 || landed.LaneCleanup[0].Retired || !strings.Contains(landed.LaneCleanup[0].Reason, `does not hold the work's "feature.txt"`) {
		t.Fatalf("lane cleanup %+v", landed.LaneCleanup)
	}
	carrier.assertKept(t)
}

// Opus m1: --cleanup=false skips lane cleanup on that call, even resuming a
// receipt an earlier call asked to clean up, and a later call that asks for
// cleanup runs it, also on a receipt already complete (Astra m6).
//
//nolint:paralleltest // Engine fixture installs the process-wide GH/PATH shim with t.Setenv.
func TestE2ELandWorktreeMergeRunsLaneCleanupOnlyOnACallThatAsksForIt(t *testing.T) {
	carrier := newLaneCarrier(t, false)
	if landed := carrier.land(t, false); len(landed.LaneCleanup) != 0 {
		t.Fatalf("--cleanup=false judged %+v", landed.LaneCleanup)
	}
	carrier.assertKept(t)
	landed := carrier.land(t, true)
	if len(landed.LaneCleanup) != 1 || !landed.LaneCleanup[0].Retired {
		t.Fatalf("the resume with cleanup judged %+v (status %s, failure %q)", landed.LaneCleanup, landed.Status, landed.Failure)
	}

	sticky := newLaneCarrier(t, false)
	// The first call asks for cleanup, then stops on the carrier's dirt; the
	// receipt retains that cleanup intent.
	dirt := filepath.Join(sticky.source, "dirt.txt")
	writeEngineFile(t, dirt, "dirt\n")
	if first, err := sticky.try(true); err == nil || first.Status == WorktreeMergeComplete {
		t.Fatalf("a dirty carrier landed: %+v", first)
	}
	if err := os.Remove(dirt); err != nil {
		t.Fatal(err)
	}
	if resumed := sticky.land(t, false); len(resumed.LaneCleanup) != 0 {
		t.Fatalf("a --cleanup=false resume judged %+v", resumed.LaneCleanup)
	}
	sticky.assertKept(t)
	// Astra m6: a third call that asks for cleanup still judges the
	// complete receipt that never ran lane cleanup.
	if third := sticky.land(t, true); len(third.LaneCleanup) != 1 || !third.LaneCleanup[0].Retired {
		t.Fatalf("the third call with cleanup judged %+v (status %s)", third.LaneCleanup, third.Status)
	}
}

// Opus m2: a resume that finds the landing's own cleanup already terminal
// still runs lane cleanup.
//
//nolint:paralleltest // Engine fixture installs the process-wide GH/PATH shim with t.Setenv.
func TestE2ELandWorktreeMergeRunsLaneCleanupOnAResumeWhoseCleanupWasAlreadyTerminal(t *testing.T) {
	carrier := newLaneCarrier(t, false)
	carrier.land(t, false)
	landedReceipt, err := os.ReadFile(carrier.receipt.ReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	// The landing's cleanup finishes while a dirty checkout keeps the lane
	// task, then the receipt is back at its landed checkpoint.
	dirt := filepath.Join(carrier.work.WorktreeDir, "dirt.txt")
	writeEngineFile(t, dirt, "dirt\n")
	if cleaned := carrier.land(t, true); cleaned.Status != WorktreeMergeComplete || len(cleaned.LaneCleanup) != 1 || cleaned.LaneCleanup[0].Retired {
		t.Fatalf("status %s lane cleanup %+v", cleaned.Status, cleaned.LaneCleanup)
	}
	if err := os.Remove(dirt); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(carrier.receipt.ReceiptPath, landedReceipt, 0o600); err != nil {
		t.Fatal(err)
	}
	resumed := carrier.land(t, true)
	if resumed.Status != WorktreeMergeComplete || len(resumed.LaneCleanup) != 1 || !resumed.LaneCleanup[0].Retired {
		t.Fatalf("status %s failure %q lane cleanup %+v", resumed.Status, resumed.Failure, resumed.LaneCleanup)
	}
}

// Opus M21: the owner wb worktree create recorded is the harness PID that
// subagents and the merger share, so the landing session's own live owner
// is consent and the task retires.
//
//nolint:paralleltest // Engine fixture installs the process-wide GH/PATH shim with t.Setenv.
func TestE2ELandWorktreeMergeRetiresALaneCutTaskItsOwnSessionHolds(t *testing.T) {
	t.Setenv(worktrees.EnvAgentPID, strconv.Itoa(os.Getpid()))
	carrier := newLaneCarrier(t, false)
	landed := carrier.land(t, true)
	if len(landed.LaneCleanup) != 1 || !landed.LaneCleanup[0].Retired {
		t.Fatalf("lane cleanup %+v", landed.LaneCleanup)
	}
	if _, err := os.Stat(carrier.work.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("the checkout was kept: %v", err)
	}
}
