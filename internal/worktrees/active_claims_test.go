package worktrees

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/wbhome"
)

// TestListActiveClaimSummariesIncludesLegacyHomeClaims proves the read set
// reviewer BLOCKING #1 named: a claim recorded under the retired default
// state directory ($HOME/.wb) must still be visible when a caller resolves
// active claims for a projects root that isn't that legacy home's root, so a
// migration refusal check (or any other safety gate) does not go blind to a
// live task simply because it predates the projects-root layout.
func TestListActiveClaimSummariesIncludesLegacyHomeClaims(t *testing.T) {
	userHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)

	projectsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(wbhome.EnvOverride, projectsRoot)

	// Establish the legacy home: $HOME/.wb, only recognised once it carries a
	// worktrees root (legacyUserLayout's gate).
	legacyHome := filepath.Join(userHome, ".wb")
	legacyWorktree, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitTest(t, legacyWorktree, "init")
	if err := os.MkdirAll(filepath.Join(legacyHome, "worktrees"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := recordWorkLogWithHooks(legacyHome, "legacy-claim", CreateResult{
		Repository: "acme/legacy", WorktreeDir: legacyWorktree, Branch: "legacy-claim", Base: "main", BaseSHA: strings.Repeat("a", 40),
	}, WorkLogOptions{
		EffortID: "legacy-claim", RunID: "run", AgentID: "codex-1", Model: "unknown",
		TaskSummary: "Predates the projects-root layout", WBSessionID: "wbs-legacy",
	}, workLogPublicationHooks{}); err != nil {
		t.Fatal(err)
	}

	listed, err := ListActiveClaimSummaries(projectsRoot, "acme/legacy")
	if err != nil {
		t.Fatalf("ListActiveClaimSummaries: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("expected the legacy-home claim to be visible, got %#v", listed)
	}
	if got := listed[0]; got.Task != "legacy-claim" || got.Repository != "acme/legacy" {
		t.Fatalf("legacy claim summary = %#v", got)
	}

	// A claim recorded in the write home for the same projects root must also
	// still be visible alongside the legacy one.
	writeHome := filepath.Join(projectsRoot, ".wb")
	writeWorktree, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitTest(t, writeWorktree, "init")
	if _, err := recordWorkLogWithHooks(writeHome, "current-claim", CreateResult{
		Repository: "acme/current", WorktreeDir: writeWorktree, Branch: "current-claim", Base: "main", BaseSHA: strings.Repeat("b", 40),
	}, WorkLogOptions{
		EffortID: "current-claim", RunID: "run", AgentID: "codex-1", Model: "unknown",
		TaskSummary: "Uses the projects-root layout", WBSessionID: "wbs-current",
	}, workLogPublicationHooks{}); err != nil {
		t.Fatal(err)
	}

	both, err := ListActiveClaimSummaries(projectsRoot, "")
	if err != nil {
		t.Fatalf("ListActiveClaimSummaries: %v", err)
	}
	if len(both) != 2 {
		t.Fatalf("expected claims from both homes, got %#v", both)
	}
}

func TestActiveTaskWorktreesFindsEveryActiveCheckoutOfATask(t *testing.T) {
	userHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)
	projectsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(wbhome.EnvOverride, projectsRoot)
	home := filepath.Join(projectsRoot, ".wb")
	record := func(task, repository string) string {
		worktree, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		gitTest(t, worktree, "init")
		if _, err := recordWorkLogWithHooks(home, task, CreateResult{
			Repository: repository, WorktreeDir: worktree, Branch: task, Base: "main", BaseSHA: strings.Repeat("a", 40),
		}, WorkLogOptions{EffortID: task, RunID: "run-" + repository[len("acme/"):], AgentID: "codex-1", Model: "unknown"}, workLogPublicationHooks{}); err != nil {
			t.Fatal(err)
		}
		return worktree
	}
	app := record("ship-it", "acme/app")
	lib := record("ship-it", "acme/lib")
	record("other-task", "acme/app")
	got, err := ActiveTaskWorktrees(projectsRoot, "ship-it")
	want := []string{app, lib}
	if lib < app {
		want = []string{lib, app}
	}
	if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("worktrees = %v, err = %v; want %v", got, err, want)
	}
	if got, err := ActiveTaskWorktrees(projectsRoot, "unknown-task"); err != nil || len(got) != 0 {
		t.Fatalf("unknown task = %v, %v", got, err)
	}
}

func TestActiveTaskWorktreesReportsAnUnreadableWorkLog(t *testing.T) {
	userHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)
	projectsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(wbhome.EnvOverride, projectsRoot)
	if err := os.MkdirAll(filepath.Join(projectsRoot, ".wb"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A file where the worklogs directory belongs cannot be walked.
	if err := os.WriteFile(filepath.Join(projectsRoot, ".wb", "worklogs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ActiveTaskWorktrees(projectsRoot, "ship-it"); err == nil {
		t.Fatalf("worktrees = %v from an unreadable work log", got)
	}
}

func TestActiveTaskWorktreesFollowsARelocationAndRefusesAnUnverifiableOne(t *testing.T) {
	userHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", userHome)
	projectsRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(wbhome.EnvOverride, projectsRoot)
	original, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitTest(t, original, "init")
	if _, err := recordWorkLogWithHooks(filepath.Join(projectsRoot, ".wb"), "moved-task", CreateResult{
		Repository: "acme/app", WorktreeDir: original, Branch: "moved-task", Base: "main", BaseSHA: strings.Repeat("a", 40),
	}, WorkLogOptions{EffortID: "moved-task", RunID: "run-app", AgentID: "codex-1", Model: "unknown"}, workLogPublicationHooks{}); err != nil {
		t.Fatal(err)
	}
	restore := resolveClaimRelocation
	t.Cleanup(func() { resolveClaimRelocation = restore })
	relocated := filepath.Join(t.TempDir(), "relocated")
	resolveClaimRelocation = func(_ string, claim workLogClaim) (settledRelocation, error) {
		if claim.Worktree != original {
			t.Fatalf("resolved claim at %s", claim.Worktree)
		}
		return settledRelocation{workLogRelocationResolution: workLogRelocationResolution{repository: claim.Repository, worktree: relocated}}, nil
	}
	if got, err := ActiveTaskWorktrees(projectsRoot, "moved-task"); err != nil || strings.Join(got, ",") != relocated {
		t.Fatalf("worktrees = %v, err = %v; want the relocated checkout", got, err)
	}
	resolveClaimRelocation = func(string, workLogClaim) (settledRelocation, error) {
		return settledRelocation{}, errors.New("relocation op-1 is pending")
	}
	if got, err := ActiveTaskWorktrees(projectsRoot, "moved-task"); err == nil || !strings.Contains(err.Error(), "relocation op-1 is pending") {
		t.Fatalf("worktrees = %v, err = %v; want the unverifiable chain refused", got, err)
	}
}
