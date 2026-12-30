package worktrees

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func TestPilotRootRequiresExplicitPrivateDisposableRoot(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root := newPilotTestRoot(t)
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	marker := filepath.Join(home, pilotDirectory)
	if got, err := PilotRoot(root, ""); err != nil || got != "" {
		t.Fatalf("ordinary root unexpectedly activated: %q, %v", got, err)
	}
	if _, err := PilotRoot(root, "/likely-not-a-wb-pilot"); err == nil {
		t.Fatal("invalid opt-in was accepted")
	}
	if _, err := PilotRoot(root, root); err == nil {
		t.Fatal("missing pilot marker was accepted")
	}
	if err := os.MkdirAll(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotRoot(root, ""); err == nil || !strings.Contains(err.Error(), PilotRootEnv) {
		t.Fatalf("known pilot fell through to ordinary authority: %v", err)
	}
	if got, err := PilotRoot(root, root); err != nil || got != root {
		t.Fatalf("private isolated pilot = %q, %v", got, err)
	}
	if err := os.Chmod(marker, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotRoot(root, root); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("insecure board permission accepted: %v", err)
	}
	if err := os.Chmod(marker, 0o700); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(home, "worktree-collaboration")
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "legacy.json"), []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotRoot(root, root); err == nil || !strings.Contains(err.Error(), "non-pilot") {
		t.Fatalf("existing operational snapshot accepted: %v", err)
	}
}

func TestPilotCheckoutFenceRequiresNewWorkbenchMetadataWithinRoot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := PilotCheckoutFence(root, worktreecollab.Checkout{Root: "/somewhere/else"}, "/somewhere/else"); err == nil {
		t.Fatal("out-of-root checkout became pilot")
	}
	checkout := worktreecollab.Checkout{
		Root: filepath.Join(root, "worktree"), GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common"),
	}
	if _, err := PilotCheckoutFence(root, checkout, checkout.Root); err == nil || !strings.Contains(err.Error(), "freshly created") {
		t.Fatalf("missing immutable Workbench creation metadata accepted: %v", err)
	}
}

func TestPilotMemberFenceBindsOSProcessGeneration(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "sessions")
	if _, err := PilotMemberFence(directory, "absent"); err == nil {
		t.Fatal("unregistered session gained a fence")
	}
	record, err := session.Register(directory, session.Record{PID: os.Getpid(), WBSessionID: "pilot-current"})
	if err != nil {
		t.Fatal(err)
	}
	if record.ProcessStartedAt.IsZero() {
		t.Skip("current platform does not corroborate native process generation")
	}
	fence, err := PilotMemberFence(directory, record.WBSessionID)
	if err != nil || !strings.HasPrefix(fence, "proc:") {
		t.Fatalf("verified session fence = %q, err=%v", fence, err)
	}
	if PilotPeerGone(record.WBSessionID, fence) {
		t.Fatal("live native generation was classified as gone")
	}
	older := record
	older.ProcessStartedAt = older.ProcessStartedAt.Add(-time.Millisecond)
	if !PilotPeerGone(record.WBSessionID, PilotSessionGeneration(record.WBSessionID, older)) {
		t.Fatal("PID reuse did not prove the older generation gone")
	}
	for _, rejected := range []string{"unstructured", "proc:0:1:wrong", "proc:1:bad:wrong"} {
		if PilotPeerGone(record.WBSessionID, rejected) {
			t.Fatalf("malformed evidence qualified a peer as dead")
		}
	}

	if err := os.Chmod(filepath.Join(directory, strconv.Itoa(record.PID)+".json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotMemberFence(directory, record.WBSessionID); err == nil || !strings.Contains(err.Error(), "generation is unavailable") {
		t.Fatalf("pilot accepted an unverifiable exact record: %v", err)
	}

}

func TestPilotRootRefusesUnreadableCheckoutAuthority(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root := newPilotTestRoot(t)
	if _, err := PilotRoot(root+"\x00", root); err == nil {
		t.Fatal("invalid projects root became an eligible pilot")
	}
	if IsPilotTemporaryRoot(filepath.VolumeName(root) + string(filepath.Separator)) {
		t.Fatal("filesystem root became an eligible pilot")
	}
	home := filepath.Join(root, ".wb")
	if err := os.WriteFile(home, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotRoot(root, ""); err == nil {
		t.Fatal("unreadable pilot marker was treated as absent")
	}
}

func TestPilotSnapshotVisitorPreservesDirectoryAndReadFailures(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	snapshots := filepath.Join(home, "worktree-collaboration")
	if err := os.Symlink(home, snapshots); err != nil {
		t.Fatal(err)
	}
	if err := VisitPilotSnapshots(home, nil); err == nil {
		t.Fatal("visitor followed a symlinked coordination directory")
	}
	if err := os.Remove(snapshots); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snapshots, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(snapshots)
	if err != nil {
		t.Fatal(err)
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if err := visitPilotSnapshotDirectory(directory, nil, false); err == nil {
		t.Fatal("visitor accepted an unreadable directory descriptor")
	}

	path := filepath.Join(snapshots, "pilot.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VisitPilotSnapshots(home, nil); err == nil {
		t.Fatal("visitor skipped an unreadable snapshot")
	}
	if err := os.WriteFile(path, []byte(`{"checkout":{"id":"pilot"},"messageboard_pilot":{"checkout_id":"incarnation"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(snapshots, "legacy.json")
	if err := os.WriteFile(legacy, []byte(`{"checkout":{"id":"legacy"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VisitPilotSnapshots(home, nil); err == nil {
		t.Fatal("isolated pilot accepted a legacy snapshot")
	}
	var visited []string
	if err := VisitLocalBoardSnapshots(home, func(state worktreecollab.State) error {
		visited = append(visited, state.Checkout.ID)
		return nil
	}); err != nil || len(visited) != 1 || visited[0] != "pilot" {
		t.Fatalf("mixed workspace visited %v, error %v", visited, err)
	}
	if err := os.Remove(legacy); err != nil {
		t.Fatal(err)
	}
	refusal := errors.New("roster inspection refused")
	if err := VisitPilotSnapshots(home, func(state worktreecollab.State) error {
		if state.Checkout.ID != "pilot" || state.Pilot.CheckoutID != "incarnation" {
			t.Fatalf("visitor got the wrong snapshot: %+v", state)
		}
		return refusal
	}); !errors.Is(err, refusal) {
		t.Fatalf("visitor swallowed callback failure: %v", err)
	}
}

//nolint:paralleltest // Pilot opt-in is a process-wide environment variable.
func TestPilotSnapshotRemovalRequiresIntactVerifiedEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root := newPilotTestRoot(t)
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	if err := os.MkdirAll(filepath.Join(home, pilotDirectory), 0o700); err != nil {
		t.Fatal(err)
	}
	checkout := worktreecollab.Checkout{ID: "pilot", Root: filepath.Join(root, "checkout"),
		GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common")}
	t.Setenv(PilotRootEnv, "")
	if _, err := prepareRetireSnapshotRemoval(t.Context(), home, checkout); err == nil {
		t.Fatal("pilot snapshot removal accepted missing explicit opt-in")
	}
	t.Setenv(PilotRootEnv, root)
	finish, err := prepareRetireSnapshotRemoval(t.Context(), home, checkout)
	if err != nil || finish() != nil {
		t.Fatalf("no snapshot to remove: %v", err)
	}
	snapshots := filepath.Join(home, "worktree-collaboration")
	if err := os.Mkdir(snapshots, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(snapshots, "pilot.json")
	raw := []byte(`{"checkout":{"id":"pilot"},"messageboard_pilot":{"checkout_id":"invalid-envelope"}}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareRetireSnapshotRemoval(t.Context(), home, checkout); err == nil {
		t.Fatal("pilot snapshot removal accepted invalid authority")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(raw) {
		t.Fatalf("refusal changed snapshot: %s, %v", got, err)
	}
}

// newPilotTestRoot uses the real system temporary directory. Caller-selected
// TMPDIR is not an authority for the pilot's isolation boundary.
func newPilotTestRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "wb-messageboard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove isolated pilot test root: %v", err)
		}
	})
	actual, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return actual
}

func TestBoardCreationClaimBindsTheExactWorkspaceAndCheckout(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{EffortID: "feature", RunID: "run", ClaimID: "claim",
		Worktree: filepath.Join(home, "checkout"), Repository: "example/app", Branch: "feature", BaseSHA: "base"}
	if err := verifyBoardCreationClaim(home, manifest); err == nil {
		t.Fatal("workspace without a claim run was accepted")
	}
	directory := filepath.Join(home, "worklogs", "feature", "runs", "run", "claims")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verifyBoardCreationClaim(home, manifest); err == nil {
		t.Fatal("workspace without the exact claim was accepted")
	}
	data := []byte(`{"effort_id":"feature","run_id":"run","claim_id":"claim","repository":"example/app","branch":"feature","base_sha":"base","worktree":` +
		strconv.Quote(manifest.Worktree) + `}`)
	if err := os.WriteFile(filepath.Join(directory, "claim.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := verifyBoardCreationClaim(home, manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Worktree = filepath.Join(home, "mismatched-checkout")
	if err := verifyBoardCreationClaim(home, manifest); err == nil {
		t.Fatal("claim from another checkout was accepted")
	}
}

func TestPendingCreationCannotInitializeALegacySnapshot(t *testing.T) {
	t.Parallel()
	if !localMessageBoardSupported() {
		t.Skip("default MessageBoard requires native POSIX coordination")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	taskDirectory := filepath.Join(home, "worktrees", "sample")
	worktree := filepath.Join(root, ".worktrees", "sample", "github.com", "example", "repo")
	for _, path := range []string{taskDirectory, worktree} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	directory, err := os.Open(taskDirectory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	store := localMessageCollaborationStore(home, rejectCheckoutCreationInProgress)
	checkout := worktreecollab.Checkout{ID: "checkout", Root: worktree,
		GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common")}
	// Establish the manifest-less legacy state before a task lock exists.
	if _, err := store.WithLocked(t.Context(), checkout, func(state *worktreecollab.State, _ bool) error {
		return state.Take(worktreecollab.TakeRequest{Caller: "owner", ExpectedOwner: worktreecollab.NoOwner, At: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireLockAt(directory, "sample")
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceValue(lock.release)
	t.Cleanup(func() { _ = release() })

	_, err = store.WithLocked(t.Context(), checkout, func(*worktreecollab.State, bool) error {
		t.Fatal("a checkout being published reached the legacy mutation")
		return nil
	})
	if !errors.Is(err, errOperationLockHeld) {
		t.Fatalf("pending creation was not fenced: %v", err)
	}
	remove, err := prepareRetireSnapshotRemoval(t.Context(), home, checkout)
	if err != nil {
		t.Fatal(err)
	}
	if err := remove(); err != nil {
		t.Fatalf("retirement under task lock: %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	// A dead creator can leave the task's lock entry behind. An unlocked
	// stale entry and an absent immutable manifest do not prove creation.
	if err := os.WriteFile(filepath.Join(taskDirectory, ".lock"), []byte("interrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.WithLocked(t.Context(), checkout, func(state *worktreecollab.State, found bool) error {
		if found || state.Pilot != nil {
			t.Fatalf("legacy worktree with no snapshot = %+v, %v", state, found)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckoutFinishingManifestPublicationDoesNotFallBackToLegacy(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	worktree := filepath.Join(root, "checkout")
	directory := filepath.Join(worktree, ".wb", "local")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	checked := false
	store := localMessageCollaborationStore(home, func(string, string) error {
		checked = true
		return os.WriteFile(filepath.Join(directory, "manifest.yaml"), []byte(
			"version: 1\neffort_id: sample\neffort_kind: task\nrepository: example/repo\nbranch: sample\nprovenance: created\nmessageboard: true\n"), 0o600)
	})
	checkout := worktreecollab.Checkout{ID: "checkout", Root: worktree,
		GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common")}
	_, err = store.WithLocked(t.Context(), checkout, func(*worktreecollab.State, bool) error {
		t.Fatal("late creation manifest was ignored and legacy mutation began")
		return nil
	})
	if !checked || err == nil || !strings.Contains(err.Error(), "MessageBoard creation claim run") {
		t.Fatalf("late manifest result: lock checked %t, %v", checked, err)
	}
}

func TestLocalBoardBindsExternalSharedCheckoutToItsCreationWorkspace(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "projects")
	home := filepath.Join(root, ".wb")
	worktree := filepath.Join(base, "shared", "sample", "github.com", "example", "repo")
	journal := filepath.Join(worktree, ".wb", "local")
	claims := filepath.Join(home, "worklogs", "sample", "runs", "run", "claims")
	for _, path := range []string{journal, claims} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	manifest := "version: 1\neffort_id: sample\neffort_kind: task\nrepository: example/repo\nbranch: sample\nbase_sha: base\n" +
		"provenance: created\nmessageboard: true\nrun_id: run\nclaim_id: claim\ncreated_at: 2026-12-30T00:00:00Z\nworktree: " +
		strconv.Quote(worktree) + "\n"
	if err := os.WriteFile(filepath.Join(journal, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	claim := `{"effort_id":"sample","run_id":"run","claim_id":"claim","repository":"example/repo","branch":"sample","base_sha":"base","worktree":` +
		strconv.Quote(worktree) + `}`
	if err := os.WriteFile(filepath.Join(claims, "claim.json"), []byte(claim), 0o600); err != nil {
		t.Fatal(err)
	}
	checkout := worktreecollab.Checkout{ID: "checkout", Root: worktree,
		GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common")}
	store := localMessageCollaborationStore(home, nil)
	if enabled, _, err := store.MessageBoardSelection(checkout); err != nil || !enabled {
		t.Fatalf("shared checkout board authority: %t, %v", enabled, err)
	}
	if _, _, err := localMessageCollaborationStore(filepath.Join(base, ".wb"), nil).MessageBoardSelection(checkout); err == nil {
		t.Fatal("ancestor workspace selected another workspace's shared checkout")
	}
	checkout.GitDir = filepath.Join(base, "other-git")
	if _, _, err := store.MessageBoardSelection(checkout); err == nil {
		t.Fatal("authorized claim admitted Git metadata outside the workspace")
	}
}

func TestDefaultBoardWithMissingKeyCannotBecomeAnIsolatedPilot(t *testing.T) {
	t.Parallel()
	if !localMessageBoardSupported() {
		t.Skip("default MessageBoard requires native POSIX coordination")
	}
	root := newPilotTestRoot(t)
	home := filepath.Join(root, ".wb")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := messageboard.LocalKey(root, true); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotRoot(root, root); err == nil {
		t.Fatal("explicit pilot reopened a default workspace")
	}
	key := filepath.Join(home, pilotDirectory, "cursor.key")
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotRoot(root, root); err == nil {
		t.Fatal("explicit pilot reopened a default workspace with missing key")
	}
	if store, err := MessageCollaborationStore(home, ""); err != nil || !store.AllowLegacy {
		t.Fatalf("default board header failed to preserve workspace scope: %+v, %v", store, err)
	}
	if err := os.Chmod(filepath.Join(home, pilotDirectory, "board.sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := PilotRoot(root, root); err == nil {
		t.Fatal("explicit pilot reopened an unreadable workspace format")
	}
}

func TestWorkspaceBoardAdmissionReportsUnsafeCoordinationPaths(t *testing.T) {
	t.Parallel()
	if !localMessageBoardSupported() {
		t.Skip("default MessageBoard requires native POSIX coordination")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	if store, err := messageCollaborationStore(home, "", false, nil); err != nil || store.PilotFence != nil {
		t.Fatalf("unsupported native platform did not preserve legacy scope: %+v, %v", store, err)
	}
	if err := os.Symlink(home, home); err != nil {
		t.Fatal(err)
	}
	if _, err := MessageCollaborationStore(home, ""); err == nil {
		t.Fatal("cyclic workspace home accepted")
	}
	if err := os.Remove(home); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, pilotDirectory), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MessageCollaborationStore(home, ""); err == nil {
		t.Fatal("regular file accepted as board directory")
	}
	worktree := filepath.Join(root, "org", "repo", ".worktrees", "sample")
	if err := rejectCheckoutCreationInProgress(home, worktree); err != nil {
		t.Fatalf("absent task directory treated as active creation: %v", err)
	}
	if err := rejectCheckoutCreationInProgress(home, filepath.Join(root, "unmanaged")); err != nil {
		t.Fatal(err)
	}
	task := filepath.Join(home, "worktrees", "sample")
	if err := os.MkdirAll(filepath.Dir(task), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(task, task); err != nil {
		t.Fatal(err)
	}
	if err := rejectCheckoutCreationInProgress(home, worktree); err == nil {
		t.Fatal("symlinked task directory accepted")
	}
	if err := os.Remove(task); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(task, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(task, filepath.Join(task, ".lock")); err != nil {
		t.Fatal(err)
	}
	if err := rejectCheckoutCreationInProgress(home, worktree); err == nil {
		t.Fatal("symlinked task lock accepted")
	}
	checkout := worktreecollab.Checkout{ID: "checkout", Root: worktree,
		GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common")}
	manifestDir := filepath.Join(worktree, ".wb", "local")
	if err := os.MkdirAll(manifestDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestDir, "manifest.yaml"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := localMessageCollaborationStore(home, nil)
	if _, _, err := store.MessageBoardSelection(checkout); err == nil {
		t.Fatal("corrupt durable manifest selected legacy scope")
	}
	if _, err := messageBoardCheckoutFence(checkout, worktree, Manifest{}); err == nil {
		t.Fatal("missing creation generation accepted")
	}
}

//nolint:paralleltest // Configured placement is selected through XDG_CONFIG_HOME.
func TestPendingCreationRefusesInvalidSharedPlacementPolicy(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config", "wb")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "worktrees.yaml"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(config))
	if err := rejectCheckoutCreationInProgress(filepath.Join(root, "projects", ".wb"), filepath.Join(root, "shared", "sample", "org", "repo")); err == nil {
		t.Fatal("invalid placement policy allowed legacy fallback")
	}
}
