package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//nolint:paralleltest // Native Git fixture and fake gh isolate process-wide environment.
func TestGCCleanupRefusesActivityAfterItsPlan(t *testing.T) {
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
func TestGCCleanupRechecksActivityAtDestructiveBoundaries(t *testing.T) {
	for _, phase := range []string{"before seal", "before terminal", "before remote", "before remove"} {
		//nolint:paralleltest // Each case uses isolated native Git and global fixture environment.
		t.Run(phase, func(t *testing.T) {
			t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00Z")
			t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
			fixture, result, _, _ := prepareMergedTask(t, "gc-late-activity")
			installPerCommitPullRequestFixture(t, nil)
			backdateCleanupActivity(t, result.WorktreeDir)
			freshness := time.Hour
			options := CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-late-activity"}, Apply: true, DeleteRemote: phase == "before remote", gcFreshness: &freshness, Activity: true}
			touch := func(string) { TouchHeartbeat(result.WorktreeDir, "reader resumed at "+phase) }
			switch phase {
			case "before seal":
				options.beforeCleanupWorktreeRemoval = touch
			case "before terminal":
				options.beforeCleanupTerminalSeal = touch
			case "before remote":
				options.beforeCleanupNetworkBranchOperation = touch
			case "before remove":
				options.afterCleanupGitAuthorization = func(op string) {
					if op == "remove worktree" {
						touch("")
					}
				}
			}
			_, err := Cleanup(context.Background(), options)
			if err == nil || !strings.Contains(err.Error(), "activity") {
				t.Fatalf("late activity not refused: %v", err)
			}
			if _, err := os.Stat(filepath.Join(result.WorktreeDir, "feature.txt")); err != nil {
				t.Fatalf("checkout removed: %v", err)
			}
			if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got == "" {
				t.Fatal("remote deleted despite resumed reader")
			}
			if phase == "before seal" || phase == "before terminal" {
				projection, err := readWorkLogProjection(result.WorktreeDir)
				if err != nil || projection.Lifecycle != "active" || hasExistingWorkLogTerminal(fixture.home, projection) {
					t.Fatalf("pre-seal activity refusal changed authority: %+v %v", projection, err)
				}
			}
		})
	}
}

func backdateCleanupActivity(t *testing.T, path string) {
	t.Helper()
	events, err := readLocalEvents(path)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	for i := range events {
		events[i].At = old
		if events[i].Owner != nil {
			events[i].Owner.At = old
		}
	}
	directory, err := openLocalWorkLogDir(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := localJournalStore().RewriteLocalEventJournal(directory, events); err != nil {
		t.Fatal(err)
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	journal, err := openJournalDirectory(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomicAt(journal, heartbeatName, map[string]any{"at": old}, 0600); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	backdateTree(t, path, -48*time.Hour)
}

//nolint:paralleltest // Native Git fixture and fake gh isolate process-wide environment.
func TestGCCleanupStillRetiresAnInactiveCheckout(t *testing.T) {
	t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
	fixture, result, _, _ := prepareMergedTask(t, "gc-inactive-apply")
	installPerCommitPullRequestFixture(t, nil)
	backdateCleanupActivity(t, result.WorktreeDir)
	outcome, err := GC(t.Context(), GCOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-inactive-apply"}, Apply: true, SkipSizes: true})
	if err != nil {
		t.Fatal(err)
	}
	if entry := entryFor(t, outcome, "gc-inactive-apply"); !entry.Applied {
		t.Fatalf("inactive checkout refused: %+v", entry)
	}
	if _, err := os.Stat(result.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("inactive checkout remains: %v", err)
	}
}

func TestNamedCleanupDoesNotAcquireGCFreshnessPolicy(t *testing.T) {
	t.Parallel()
	current := ListResult{Repository: "acme/app", Clean: true, IntegratedAtOrigin: true, LastActivityAt: time.Now()}
	if eligible, reason := cleanupEligibility(current, CleanupOptions{}, time.Now()); !eligible {
		t.Fatalf("named retirement changed: %s", reason)
	}
	window := time.Hour
	if eligible, _ := cleanupEligibility(current, CleanupOptions{gcFreshness: &window}, time.Now()); eligible {
		t.Fatal("GC activity policy was not enforced")
	}
	if err := recheckGCCleanupActivity(t.Context(), CleanupOptions{gcFreshness: &window}, ListResult{Repository: "acme/app"}, time.Now()); err == nil {
		t.Fatal("unknown activity permitted")
	}
}

//nolint:paralleltest // Native Git fixture and fake gh isolate process-wide environment.
func TestGCCleanupRecoveryRetainsActivityFence(t *testing.T) {
	t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
	fixture, result, _, _ := prepareMergedTask(t, "gc-recovery-activity")
	installPerCommitPullRequestFixture(t, nil)
	backdateCleanupActivity(t, result.WorktreeDir)
	window := time.Hour
	_, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-recovery-activity"}, Apply: true, DeleteRemote: true, gcFreshness: &window, Activity: true, beforeCleanupNetworkBranchOperation: func(string) { TouchHeartbeat(result.WorktreeDir, "reader during network phase") }})
	if err == nil {
		t.Fatal("initial late activity did not refuse")
	}
	directory, err := openLifecycleBacklogDirectory(fixture.home, false)
	if err != nil {
		t.Fatal(err)
	}
	names, err := directory.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	var records []lifecycleBacklogRecord
	for _, name := range names {
		if strings.HasSuffix(name, ".json") {
			var record lifecycleBacklogRecord
			if err := readJSONAt(directory, name, &record); err != nil {
				t.Fatal(err)
			}
			records = append(records, record)
		}
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].GCFreshness == nil || *records[0].GCFreshness != window {
		t.Fatalf("GC recovery policy not persisted: %+v", records)
	}
	retry, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-recovery-activity"}, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(retry.Results) != 1 || retry.Results[0].Applied || retry.Results[0].Eligible || !strings.Contains(retry.Results[0].Reason, "activity") {
		t.Fatalf("recovery escaped activity fence: %+v", retry.Results)
	}
	if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got == "" {
		t.Fatal("recovery deleted remote during live activity")
	}
	if _, err := os.Stat(result.WorktreeDir); err != nil {
		t.Fatalf("recovery changed checkout: %v", err)
	}
	if err := productionCleanupBacklogPorts().RecheckGCActivity(t.Context(), &records[0]); err == nil {
		t.Fatal("present live GC recovery was not guarded")
	}
	backdateCleanupActivity(t, result.WorktreeDir)
	aged, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-recovery-activity"}, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(aged.Results) != 1 || !aged.Results[0].Applied {
		t.Fatalf("aged recovery pinned by own bookkeeping: %+v", aged.Results)
	}
	if err := productionCleanupBacklogPorts().RecheckGCActivity(t.Context(), &lifecycleBacklogRecord{}); err != nil {
		t.Fatalf("named recovery changed: %v", err)
	}
}

//nolint:paralleltest // Native Git fixture and fake gh isolate process-wide environment.
func TestNamedCleanupAfterNoOpGCRefusalRemainsExplicit(t *testing.T) {
	fixture, result, _, _ := prepareMergedTask(t, "gc-noop-then-named")
	installPerCommitPullRequestFixture(t, nil)
	outcome, err := GC(t.Context(), GCOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-noop-then-named"}, Apply: true, SkipSizes: true})
	if err != nil {
		t.Fatal(err)
	}
	if entry := entryFor(t, outcome, "gc-noop-then-named"); entry.Applied || entry.Class != GCClassClaimedLive {
		t.Fatalf("GC did not preserve recent task: %+v", entry)
	}
	named, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-noop-then-named"}, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(named.Results) != 1 || !named.Results[0].Applied {
		t.Fatalf("intentional named cleanup acquired an artificial wait: %+v", named.Results)
	}
	if _, err := os.Stat(result.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("named task remains: %v", err)
	}
}

//nolint:paralleltest // Nested real cleanup fixtures isolate process-wide HOME/PATH.
func TestNamedCleanupRechecksGCPolicyCreatedAfterItsPlan(t *testing.T) {
	t.Setenv("GIT_AUTHOR_DATE", "2020-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
	fixture, result, _, _ := prepareMergedTask(t, "gc-policy-after-plan")
	installPerCommitPullRequestFixture(t, nil)
	backdateCleanupActivity(t, result.WorktreeDir)
	window := time.Hour
	_, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-policy-after-plan"}, Apply: true, DeleteRemote: true, beforeCleanupLocks: func() {
		_, innerErr := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-policy-after-plan"}, Apply: true, DeleteRemote: true, gcFreshness: &window, Activity: true, beforeCleanupNetworkBranchOperation: func(string) { TouchHeartbeat(result.WorktreeDir, "reader during concurrent GC") }})
		if innerErr == nil || !strings.Contains(innerErr.Error(), "activity") {
			t.Fatalf("inner GC did not stop with retained authority: %v", innerErr)
		}
	}})
	if err == nil || !strings.Contains(err.Error(), "activity") {
		t.Fatalf("locked named recheck missed new GC policy: %v", err)
	}
	if _, err := os.Stat(result.WorktreeDir); err != nil {
		t.Fatalf("live checkout changed: %v", err)
	}
	if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got == "" {
		t.Fatal("newly active remote deleted")
	}
}

//nolint:paralleltest // Native Git fixture and fake gh isolate process-wide environment.
func TestGCCleanupRecoveryFinishesWhenOriginalCheckoutIsAbsent(t *testing.T) {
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
