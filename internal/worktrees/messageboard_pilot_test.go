package worktrees

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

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
