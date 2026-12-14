//go:build e2e

package worktrees

import (
	"os"
	"testing"
	"time"
)

//nolint:paralleltest // Native Git fixture and fake gh isolate process-wide environment.
func TestE2EGCCleanupRefusesActivityAfterItsPlan(t *testing.T) {
	for _, window := range []time.Duration{0, time.Hour} {
		//nolint:paralleltest // Native Git fixture configures HOME and fake gh.
		t.Run(window.String(), func(t *testing.T) {
			t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00Z")
			t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
			fixture, result, _, _ := prepareMergedTask(t, "gc-plan-then-reading")
			installPerCommitPullRequestFixture(t, nil)
			backdateCleanupActivity(t, result.WorktreeDir)
			options := GCOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-plan-then-reading"}, SkipSizes: true, SessionFreshness: window}
			planned, err := GC(t.Context(), options)
			if err != nil {
				t.Fatal(err)
			}
			entry := entryFor(t, planned, "gc-plan-then-reading")
			if !entry.Eligible {
				t.Fatalf("old checkout did not plan: %+v", entry)
			}
			TouchHeartbeat(result.WorktreeDir, "reader resumed after dry run")
			if applyGCEntry(t.Context(), options, t.TempDir(), &entry) {
				t.Fatalf("new activity was removed: %+v", entry)
			}
			projection, err := readWorkLogProjection(result.WorktreeDir)
			if err != nil || projection.Lifecycle != "active" || hasExistingWorkLogTerminal(fixture.home, projection) {
				t.Fatalf("initial activity refusal sealed authority: %+v %v", projection, err)
			}
			if _, err := os.Stat(result.WorktreeDir); err != nil {
				t.Fatalf("checkout changed: %v", err)
			}
			if got := gitTestOutput(t, fixture.canonical, "rev-parse", "refs/heads/"+result.Branch); got != entry.HeadSHA {
				t.Fatalf("local ref changed: %s", got)
			}
			if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got != entry.RemoteHeadSHA {
				t.Fatalf("remote ref changed: %s", got)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture and fake gh isolate process-wide environment.
func TestE2EGCCleanupRecoveryFinishesWhenOriginalCheckoutIsAbsent(t *testing.T) {
	t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
	fixture, result, _, _ := prepareMergedTask(t, "gc-absent-recovery")
	installPerCommitPullRequestFixture(t, nil)
	backdateCleanupActivity(t, result.WorktreeDir)
	window := time.Hour
	_, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-absent-recovery"}, Apply: true, DeleteRemote: true, gcFreshness: &window, Activity: true, beforeCleanupNetworkBranchOperation: func(string) { TouchHeartbeat(result.WorktreeDir, "interrupted GC reader") }})
	if err == nil {
		t.Fatal("late activity not refused")
	}
	// Simulate the original slot already removed before a retry; only exact
	// surviving refs remain. No present/unknown-age checkout is exempted.
	gitTest(t, fixture.canonical, "worktree", "remove", result.WorktreeDir)
	outcome, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-absent-recovery"}, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("absent recovery stranded: %+v", outcome.Results)
	}
	if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got != "" {
		t.Fatalf("exact remote ref remains: %s", got)
	}
}
