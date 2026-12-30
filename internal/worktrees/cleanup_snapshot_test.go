//go:build e2e

package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/session"
)

// TestE2ECleanupDeletesCollaborationSnapshotSoReusedGitNameResolves proves
// `wb clean --apply` deletes a removed checkout's snapshot, so a later worktree
// that Git gives the same linked-worktree name can read its coordination state.
//
//nolint:paralleltest // newGitFixture sets process-wide WB and Git configuration variables.
func TestE2ECleanupDeletesCollaborationSnapshotSoReusedGitNameResolves(t *testing.T) {
	//nolint:paralleltest // Each native fixture uses process-wide Git and WB configuration.
	t.Run("legacy", func(t *testing.T) { testSnapshotCleanup(t, true) })
	//nolint:paralleltest // Each native fixture uses process-wide Git and WB configuration.
	t.Run("messageboard", func(t *testing.T) { testSnapshotCleanup(t, false) })
}

func testSnapshotCleanup(t *testing.T, legacy bool) {
	t.Helper()
	fixture := newGitFixture(t)
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: "clean-snapshot-a", WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	worktree, branch := created[0].WorktreeDir, created[0].Branch
	if legacy {
		custodyFixtureLegacy(t, worktree)
	}
	requireCustodyFixtureMarker(t, worktree, legacy)
	directory := filepath.Join(fixture.home, session.DirName)
	current := custodyRegisterSession(t, directory, "wbs-clean-snapshot", os.Getpid())
	SetSessionResolver(func() (AgentIdentity, bool) { return custodyIdentity(current), true })
	t.Cleanup(func() { SetSessionResolver(nil) })
	state := custodyTakeover(t, fixture, worktree, current.WBSessionID, custodyLegacyExpected(t, fixture, worktree))
	if (state.Pilot != nil) != (localMessageBoardSupported() && !legacy) {
		t.Fatalf("wrong coordination layout for fixture: legacy=%t, state=%+v", legacy, state)
	}
	checkout, err := ResolveCollaborationCheckout(context.Background(), fixture.projectsRoot, worktree)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(fixture.home, "worktree-collaboration", checkout.ID+".json")
	if _, err := os.Stat(snapshot); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(worktree, "feature.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitTest(t, worktree, "add", "feature.txt")
	gitTest(t, worktree, "commit", "-m", "feature")
	gitTest(t, worktree, "push", "-u", "origin", branch)
	gitTest(t, fixture.canonical, "merge", "--no-ff", branch, "-m", "merge "+branch)
	gitTest(t, fixture.canonical, "push", "origin", "main")

	installMergedPullRequestFixtures(t, nil, time.Time{})
	applied, err := Cleanup(context.Background(), CleanupOptions{
		ProjectsRoot: fixture.projectsRoot, Task: "clean-snapshot-a", Base: "main", Apply: true, DeleteRemote: true,
		Now: func() time.Time { return time.Date(2026, time.July, 3, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil || len(applied.Results) != 1 || !applied.Results[0].WorktreeGone {
		t.Fatalf("cleanup = %+v, %v", applied, err)
	}
	if _, err := os.Stat(snapshot); !os.IsNotExist(err) {
		t.Fatalf("snapshot of the cleaned checkout remains: %v", err)
	}

	requireRetiredCustodyFixtureGone(t, worktree)

	next, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: "clean-snapshot-b", WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	requireCustodyFixtureMarker(t, next[0].WorktreeDir, false)
	reused, err := ResolveCollaborationCheckout(context.Background(), fixture.projectsRoot, next[0].WorktreeDir)
	if err != nil {
		t.Fatal(err)
	}
	if reused.ID != checkout.ID || reused.Root == checkout.Root {
		t.Fatalf("Git did not reuse the linked-worktree name: %+v vs %+v", reused, checkout)
	}
	if _, found, err := custodyFixtureStore(t, fixture.home).Load(reused); err != nil || found {
		t.Fatalf("coordination read of the reused name: found=%t, %v", found, err)
	}
}
