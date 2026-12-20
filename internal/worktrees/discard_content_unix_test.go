//go:build !windows

package worktrees

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
)

// A FIFO is bound by its kind, never opened: reading one would block.
func TestDiscardContentDigestRecordsASpecialFileWithoutOpeningIt(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(worktree, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := discardContentDigest(context.Background(), contentPorts(worktree, ""), worktree, []discardStatusEntry{{"??", "pipe"}}); err != nil {
		t.Fatalf("digest with a FIFO = %v", err)
	}
}
