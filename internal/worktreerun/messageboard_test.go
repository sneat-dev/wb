package worktreerun

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sneat-dev/wb/internal/messageboard"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktrees"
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
	marker := filepath.Join(home, "messageboard")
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
	if _, err := worktrees.PilotCheckoutFence(root, worktreecollab.Checkout{Root: "/somewhere/else"}, "/somewhere/else"); err == nil {
		t.Fatal("out-of-root checkout became pilot")
	}
	checkout := worktreecollab.Checkout{
		Root: filepath.Join(root, "worktree"), GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common"),
	}
	if _, err := worktrees.PilotCheckoutFence(root, checkout, checkout.Root); err == nil || !strings.Contains(err.Error(), "freshly created") {
		t.Fatalf("missing immutable Workbench creation metadata accepted: %v", err)
	}
	journal := filepath.Join(checkout.Root, ".wb", "local")
	if err := os.MkdirAll(journal, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(claim string) {
		t.Helper()
		manifest := fmt.Sprintf("version: 1\neffort_id: test\neffort_kind: task\nrepository: acme/app\nbranch: test\nworktree: %q\ncreated_at: 2026-12-29T10:00:00Z\nrun_id: test-run\nclaim_id: %q\nprovenance: created\n", checkout.Root, claim)
		if err := os.WriteFile(filepath.Join(journal, "manifest.yaml"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checkout.ID = "test-checkout"
	write("first-claim")
	first, err := worktrees.PilotCheckoutFence(root, checkout, checkout.Root)
	if err != nil || len(first) != 64 {
		t.Fatalf("created checkout fence=%q err=%v", first, err)
	}
	write("replacement-claim")
	replacement, err := worktrees.PilotCheckoutFence(root, checkout, checkout.Root)
	if err != nil || replacement == first {
		t.Fatalf("same-path replacement did not rotate proof: %q err=%v", replacement, err)
	}
}

func TestPilotMemberFenceBindsOSProcessGeneration(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "sessions")
	if _, err := worktrees.PilotMemberFence(directory, "absent"); err == nil {
		t.Fatal("unregistered session gained a fence")
	}
	record, err := session.Register(directory, session.Record{PID: os.Getpid(), WBSessionID: "pilot-current"})
	if err != nil {
		t.Fatal(err)
	}
	if record.ProcessStartedAt.IsZero() {
		t.Skip("current platform does not corroborate native process generation")
	}
	fence, err := worktrees.PilotMemberFence(directory, record.WBSessionID)
	if err != nil || !strings.HasPrefix(fence, "proc:") {
		t.Fatalf("verified session fence = %q, err=%v", fence, err)
	}
}

func TestScopedPilotRosterKeepsHealthyCheckoutAccessibleWhenAnotherDisappears(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	first := worktreecollab.Checkout{ID: "first", Root: filepath.Join(root, "first"), GitDir: filepath.Join(root, "first-git"), CommonDir: filepath.Join(root, "common")}
	second := worktreecollab.Checkout{ID: "second", Root: filepath.Join(root, "second"), GitDir: filepath.Join(root, "second-git"), CommonDir: filepath.Join(root, "common")}
	stale := false
	missing := errors.New("retired checkout")
	store := worktreecollab.NewStore(filepath.Join(root, ".wb"))
	store.PilotFence = func(checkout worktreecollab.Checkout, _ string) (string, error) { return "fence-" + checkout.ID, nil }
	service := worktreecollab.Service{Store: store, Ports: worktreecollab.ServicePorts{
		Resolve: func(_ context.Context, selector string) (worktreecollab.Checkout, error) {
			if selector == first.ID || selector == first.Root {
				return first, nil
			}
			if !stale && (selector == second.ID || selector == second.Root) {
				return second, nil
			}
			return worktreecollab.Checkout{}, missing
		},
		Caller:      func() (string, error) { return "owner", nil },
		Live:        func(string) (bool, error) { return true, nil },
		OwnerStatus: func(string) (string, error) { return "live", nil },
		ObserveLegacy: func(worktreecollab.Checkout) (worktreecollab.ObservedOwner, error) {
			return worktreecollab.ObservedOwner{}, nil
		},
		ObserveLegacyForInspection: func(worktreecollab.Checkout) (worktreecollab.ObservedOwner, error) {
			return worktreecollab.ObservedOwner{}, nil
		},
		Now:              time.Now,
		NewMessageID:     func() (string, error) { return "unused", nil },
		PilotMemberFence: func(id string) (string, error) { return "registered-" + id, nil },
	}}
	ctx := context.Background()
	for _, checkout := range []worktreecollab.Checkout{first, second} {
		if _, err := service.Take(ctx, checkout.ID, worktreecollab.NoOwner, false, ""); err != nil {
			t.Fatal(err)
		}
	}
	authority := PilotAuthority{Service: service, Actor: "owner"}
	if ids, err := authority.Joined(ctx, "owner"); err != nil || len(ids) != 2 {
		t.Fatalf("known rosters=%q err=%v", ids, err)
	}
	if ids, err := authority.Joined(ctx, "unjoined"); err != nil || len(ids) != 0 {
		t.Fatalf("unjoined roster metadata=%q err=%v", ids, err)
	}
	stale = true
	if _, err := authority.Joined(ctx, "owner"); !errors.Is(err, missing) {
		t.Fatalf("unqualified listing guessed stale membership: %v", err)
	}
	if err := authority.Lock(ctx, first.ID, func(roster messageboard.Roster) error {
		if roster.CheckoutID != first.ID || roster.OwnerEpoch != 1 || roster.Members["owner"] == "" || roster.Notices["owner"].Current != "owner" {
			t.Fatalf("scoped lock returned incorrect roster: %+v", roster)
		}
		return nil
	}); err != nil {
		t.Fatalf("healthy scoped checkout unavailable: %v", err)
	}
	stale = false
	authority.Service.Store.Ports.Read = func(*os.File, string, any) error { return missing }
	if _, err := authority.Joined(ctx, "owner"); !errors.Is(err, messageboard.ErrResync) {
		t.Fatalf("joined enumeration used a snapshot that became unavailable: %v", err)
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

//nolint:paralleltest // Pilot opt-in is read from the process environment.
func TestLocalCollaborationServiceBindsPilotRootAndProcessAuthority(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root := newPilotTestRoot(t)
	if _, err := NewCollaborationService(root + "\x00"); err == nil {
		t.Fatal("invalid local projects root reached collaboration")
	}
	t.Setenv(PilotRootEnv, root)
	if _, err := NewCollaborationService(root); err == nil {
		t.Fatal("activated a markerless pilot root")
	}
	home := filepath.Join(root, ".wb")
	if err := os.MkdirAll(filepath.Join(home, "messageboard"), 0o700); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(home, session.DirName)
	record, err := session.Register(directory, session.Record{PID: os.Getpid(), WBSessionID: "pilot-bound-current"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewCollaborationService(root)
	if err != nil || service.Store.PilotFence == nil {
		t.Fatalf("pilot collaboration authority missing: %v", err)
	}
	if record.ProcessStartedAt.IsZero() {
		t.Skip("current platform does not corroborate native process generation")
	}
	fence, err := service.Ports.PilotMemberFence(record.WBSessionID)
	if err != nil || fence != worktrees.PilotSessionGeneration(record.WBSessionID, record) {
		t.Fatalf("pilot registration did not use native proof: %v", err)
	}
	if gone, err := service.Ports.PilotPeerGone(record.WBSessionID, fence); err != nil || gone {
		t.Fatalf("registered live actor qualified for removal: %t, %v", gone, err)
	}
}
