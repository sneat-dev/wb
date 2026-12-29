package worktreerun

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func TestPilotRootRequiresExplicitPrivateDisposableRoot(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
	if _, err := pilotCheckoutFence(root, worktreecollab.Checkout{Root: "/somewhere/else"}); err == nil {
		t.Fatal("out-of-root checkout became pilot")
	}
	checkout := worktreecollab.Checkout{
		Root: filepath.Join(root, "worktree"), GitDir: filepath.Join(root, "git"), CommonDir: filepath.Join(root, "common"),
	}
	if _, err := pilotCheckoutFence(root, checkout); err == nil || !strings.Contains(err.Error(), "freshly created") {
		t.Fatalf("missing immutable Workbench creation metadata accepted: %v", err)
	}
}

func TestPilotMemberFenceBindsOSProcessGeneration(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "sessions")
	if _, err := pilotMemberFence(directory, "absent"); err == nil {
		t.Fatal("unregistered session gained a fence")
	}
	record, err := session.Register(directory, session.Record{PID: os.Getpid(), WBSessionID: "pilot-current"})
	if err != nil {
		t.Fatal(err)
	}
	if record.ProcessStartedAt.IsZero() {
		t.Skip("current platform does not corroborate native process generation")
	}
	fence, err := pilotMemberFence(directory, record.WBSessionID)
	if err != nil || len(fence) != 64 {
		t.Fatalf("verified session fence = %q, err=%v", fence, err)
	}
}
