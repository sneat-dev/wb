package worktrees

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//nolint:paralleltest // Real Git and fake gh isolate process-wide environment.
func TestCleanupRefusesUnreadableMatchingGCRecoveryRecord(t *testing.T) {
	fixture, result, head, _ := prepareMergedTask(t, "gc-invalid-recovery")
	installPerCommitPullRequestFixture(t, nil)
	entry := ListResult{Task: "gc-invalid-recovery", Repository: "acme/app", CanonicalDir: fixture.canonical, WorktreeDir: result.WorktreeDir, Branch: result.Branch, HeadSHA: head}
	directory := lifecycleBacklogDirectory(fixture.home)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, lifecycleBacklogID(entry, "removed")+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	outcome, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-invalid-recovery"}, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.Results) != 1 || outcome.Results[0].Eligible || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, "GC recovery policy unavailable") {
		t.Fatalf("unreadable matching GC recovery accepted: %+v", outcome.Results)
	}
	if _, err := os.Stat(result.WorktreeDir); err != nil {
		t.Fatalf("checkout changed: %v", err)
	}
}

//nolint:paralleltest // Multiple native tasks share an isolated HOME and fake gh.
func TestCleanupQuarantinesInvalidGCPolicyWithoutBlockingHealthySibling(t *testing.T) {
	fixture := newGitFixture(t)
	bad, head, _ := prepareMergedTaskInFixture(t, fixture, "gc-bad-policy")
	healthy, _, _ := prepareMergedTaskInFixture(t, fixture, "gc-healthy-sibling")
	installPerCommitPullRequestFixture(t, nil)
	directory := lifecycleBacklogDirectory(fixture.home)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	entry := ListResult{Task: "gc-bad-policy", Repository: "acme/app", CanonicalDir: fixture.canonical, WorktreeDir: bad.WorktreeDir, Branch: bad.Branch, HeadSHA: head}
	if err := os.WriteFile(filepath.Join(directory, lifecycleBacklogID(entry, "removed")+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	outcome, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, AllMerged: true, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	seenBad, seenHealthy := false, false
	for _, r := range outcome.Results {
		switch r.Task {
		case "gc-bad-policy":
			seenBad = true
			if r.Eligible || r.Applied || !strings.Contains(r.Reason, "GC recovery policy unavailable") {
				t.Fatalf("bad policy not held: %+v", r)
			}
		case "gc-healthy-sibling":
			seenHealthy = true
			if !r.Applied {
				t.Fatalf("healthy sibling blocked: %+v", r)
			}
		}
	}
	if !seenBad || !seenHealthy {
		t.Fatalf("missing siblings: %+v", outcome.Results)
	}
	if _, err := os.Stat(bad.WorktreeDir); err != nil {
		t.Fatalf("unsafe checkout changed: %v", err)
	}
	if _, err := os.Stat(healthy.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("healthy checkout not retired: %v", err)
	}
}
