//go:build e2e

package canonicalrescue

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A file rewritten in the same second at the same size differs from its index
// entry only in content. `git status` marks such an entry in the index, but not
// while another Git process holds the index lock. The rescue must hold the
// rewrite then too, because Restore resets the clone afterwards.
func TestE2ECaptureHoldsARewriteInTheSameSecondAtTheSameSize(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	clone := repositories.Canonical
	// The test sets file times itself, and nobody can set a change time.
	gitIn(t, clone, "config", "core.trustctime", "false")
	at := time.Unix(1_700_000_000, 0)
	file, index := filepath.Join(clone, "task.txt"), filepath.Join(clone, ".git", "index")
	date := func(path string) {
		t.Helper()
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write(t, file, "at 12:00\n")
	date(file)
	gitIn(t, clone, "add", "task.txt")
	gitIn(t, clone, "commit", "-qm", "task")
	write(t, file, "at 13:00\n")
	date(file)
	date(index)
	write(t, index+".lock", "")

	report, err := Inspect(context.Background(), clone, options(repositories))
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if _, err := Capture(context.Background(), report); err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if got := gitIn(t, clone, "show", "rescue/test:task.txt"); got != "at 13:00" {
		t.Fatalf("the rescue holds task.txt = %q, want the rewrite", got)
	}
}
