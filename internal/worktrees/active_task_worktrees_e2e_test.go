//go:build e2e

package worktrees

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Publishing a Work Log claim resolves the checkout's Git exclude file, so
// these tests run real Git and live in the e2e tier.

func TestE2EActiveTaskWorktreesFindsEveryActiveCheckoutOfATask(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), ".wb")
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
	got, err := activeTaskWorktrees(onlyHome(home), resolveSettledRelocationChain, "ship-it")
	want := []string{app, lib}
	if lib < app {
		want = []string{lib, app}
	}
	if err != nil || strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("worktrees = %v, err = %v; want %v", got, err, want)
	}
	if got, err := activeTaskWorktrees(onlyHome(home), resolveSettledRelocationChain, "unknown-task"); err != nil || len(got) != 0 {
		t.Fatalf("unknown task = %v, %v", got, err)
	}
}

func TestE2EActiveTaskWorktreesFollowsARelocationAndRefusesAnUnverifiableOne(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), ".wb")
	original, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitTest(t, original, "init")
	if _, err := recordWorkLogWithHooks(home, "moved-task", CreateResult{
		Repository: "acme/app", WorktreeDir: original, Branch: "moved-task", Base: "main", BaseSHA: strings.Repeat("a", 40),
	}, WorkLogOptions{EffortID: "moved-task", RunID: "run-app", AgentID: "codex-1", Model: "unknown"}, workLogPublicationHooks{}); err != nil {
		t.Fatal(err)
	}
	relocated := filepath.Join(t.TempDir(), "relocated")
	follow := func(_ string, claim workLogClaim) (settledRelocation, error) {
		if claim.Worktree != original {
			t.Errorf("resolved claim at %s", claim.Worktree)
		}
		return settledRelocation{workLogRelocationResolution: workLogRelocationResolution{repository: claim.Repository, worktree: relocated}}, nil
	}
	if got, err := activeTaskWorktrees(onlyHome(home), follow, "moved-task"); err != nil || strings.Join(got, ",") != relocated {
		t.Fatalf("worktrees = %v, err = %v; want the relocated checkout", got, err)
	}
	pending := func(string, workLogClaim) (settledRelocation, error) {
		return settledRelocation{}, errors.New("relocation op-1 is pending")
	}
	if got, err := activeTaskWorktrees(onlyHome(home), pending, "moved-task"); err == nil || !strings.Contains(err.Error(), "relocation op-1 is pending") {
		t.Fatalf("worktrees = %v, err = %v; want the unverifiable chain refused", got, err)
	}
}
