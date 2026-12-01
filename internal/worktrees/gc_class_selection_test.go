package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

//nolint:paralleltest // the Git fixture configures isolated HOME and fake gh with t.Setenv.
func TestGCOnlyLandedRetiresProvedWorkWithoutSweepingUnrelatedShells(t *testing.T) {
	fixture, landed, _, mergedAt := prepareMergedTask(t, "only-landed-complete")
	installPerCommitPullRequestFixture(t, nil)
	// The old layout requires a separate logical-member inventory per task shell.
	shell := filepath.Join(fixture.home, "worktrees", "unrelated-legacy-shell", "acme", "app")
	if err := os.MkdirAll(shell, 0o755); err != nil {
		t.Fatal(err)
	}
	var kept []CreateResult
	for _, task := range []string{"only-landed-dirty", "only-landed-unmerged"} {
		results, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{ProjectsRoot: fixture.projectsRoot, Operation: task, WorkLog: WorkLogOptions{Model: "unknown"}})
		if err != nil {
			t.Fatal(err)
		}
		result := results[0]
		if err = os.WriteFile(filepath.Join(result.WorktreeDir, "work.txt"), []byte(task), 0o644); err != nil {
			t.Fatal(err)
		}
		if task == "only-landed-unmerged" {
			gitTest(t, result.WorktreeDir, "add", "work.txt")
			gitTest(t, result.WorktreeDir, "commit", "-m", "unfinished work")
			gitTest(t, result.WorktreeDir, "push", "-u", "origin", result.Branch)
		}
		kept = append(kept, result)
	}
	for _, apply := range []bool{false, true} {
		swept := false
		outcome, err := gcObserved(context.Background(), GCOptions{ProjectsRoot: fixture.projectsRoot, Only: CleanOnlyLanded, Apply: apply, SkipSizes: true, SessionFreshness: DisableSessionFreshness, Now: func() time.Time { return mergedAt.Add(time.Hour) }}, func(phase string) {
			if phase == "sweep" {
				swept = true
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if swept || len(outcome.Shells) != 0 {
			t.Fatalf("class selection ran unrelated shell inventory: phase=%v shells=%v", swept, outcome.Shells)
		}
		if len(outcome.Entries) != 1 || outcome.Entries[0].Task != landed.Branch || !outcome.Entries[0].Eligible || outcome.Entries[0].Applied != apply {
			t.Fatalf("apply=%v: selected checkout = %+v", apply, outcome.Entries)
		}
		if _, err = os.Stat(shell); err != nil {
			t.Fatalf("unselected legacy shell changed: %v", err)
		}
		for _, result := range kept {
			if _, err = os.Stat(filepath.Join(result.WorktreeDir, "work.txt")); err != nil {
				t.Fatalf("unfinished work %s changed: %v", result.Branch, err)
			}
		}
	}
	if _, err := os.Stat(landed.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("proved checkout survived apply: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fixture.home, "worklogs")); err != nil {
		t.Fatalf("Work Logs changed: %v", err)
	}
}

//nolint:paralleltest // the Git fixture configures isolated HOME and fake gh with t.Setenv.
func TestGCOnlyLandedKeepsLiveLandedCheckoutAndDoesNotSweep(t *testing.T) {
	fixture, result, _, _ := prepareMergedTask(t, "only-landed-live")
	installPerCommitPullRequestFixture(t, nil)
	if err := RecordCustody(result.WorktreeDir, result.Branch, "test", AgentIdentity{AgentID: "active-owner", Model: "unknown", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	TouchHeartbeat(result.WorktreeDir, "review ongoing")
	for _, apply := range []bool{false, true} {
		swept := false
		outcome, err := gcObserved(context.Background(), GCOptions{ProjectsRoot: fixture.projectsRoot, Only: CleanOnlyLanded, Apply: apply, SkipSizes: true, Now: func() time.Time { return time.Now().Add(3 * time.Hour) }}, func(phase string) {
			if phase == "sweep" {
				swept = true
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if swept || len(outcome.Entries) != 0 {
			t.Fatalf("live checkout selected: %+v sweep=%v", outcome.Entries, swept)
		}
		if _, err = os.Stat(result.WorktreeDir); err != nil {
			t.Fatalf("live checkout changed: %v", err)
		}
	}
}

//nolint:paralleltest // the Git fixture configures isolated HOME and fake gh with t.Setenv.
func TestCleanOnlyLandedStillRetiresContainedBranches(t *testing.T) {
	fixture := newGitFixture(t)
	installPerCommitPullRequestFixture(t, nil)
	const branch = "landed-without-checkout"
	gitTest(t, fixture.canonical, "branch", branch, "main")
	gitTest(t, fixture.canonical, "push", "origin", branch)
	shell := filepath.Join(fixture.home, "worktrees", "unrelated-branch-shell", "acme", "app")
	if err := os.MkdirAll(shell, 0o755); err != nil {
		t.Fatal(err)
	}
	options := CleanOptions{ProjectsRoot: fixture.projectsRoot, Only: CleanOnlyLanded, Scope: CleanScopeAll, SkipSizes: true, SessionFreshness: DisableSessionFreshness}
	planned, err := Clean(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, result := range planned.Branches {
		if result.Branch == branch && result.Eligible {
			found = true
		}
	}
	if !found {
		t.Fatalf("contained branch absent from plan: %+v", planned.Branches)
	}
	options.Apply = true
	applied, err := Clean(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, result := range applied.Branches {
		if result.Branch == branch && result.Applied {
			found = true
		}
	}
	if !found {
		t.Fatalf("contained branch not retired: %+v", applied.Branches)
	}
	if remote, err := remoteBranchHead(context.Background(), fixture.canonical, branch); err != nil || remote != "" {
		t.Fatalf("retired remote branch remains: %q %v", remote, err)
	}
	if _, err = os.Stat(shell); err != nil {
		t.Fatalf("branch cleanup changed unrelated shell: %v", err)
	}
	if len(planned.Worktrees.Shells) != 0 || len(applied.Worktrees.Shells) != 0 {
		t.Fatal("class-filtered branch cleanup selected task shells")
	}
}
