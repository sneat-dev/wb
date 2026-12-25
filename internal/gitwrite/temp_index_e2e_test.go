//go:build e2e

package gitwrite

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// `wb git commit --all` runs the pre-commit hook on a copy of the index and
// then commits with the real one, so both must see the same content. A file
// rewritten in the same second at the same size differs from its index entry
// only in content.
func TestE2EHookIndexHoldsARewriteInTheSameSecondAtTheSameSize(t *testing.T) {
	t.Parallel()
	repoDir, _ := initTestRepoWithOrigin(t, "feature")
	// The test sets file times itself, and nobody can set a change time.
	runGitTest(t, repoDir, "config", "core.trustctime", "false")
	at := time.Unix(1_700_000_000, 0)
	file, index := filepath.Join(repoDir, "README.md"), filepath.Join(repoDir, ".git", "index")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("good\n")
	runGitTest(t, repoDir, "commit", "--all", "-m", "good")
	write("BAD!\n")
	if err := os.Chtimes(index, at, at); err != nil {
		t.Fatal(err)
	}

	hookIndex, cleanup, err := NewService(Dependencies{}).prepareTempAllIndex(context.Background(), repoDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	seen, err := defaultCommandRunner(context.Background(), repoDir, []string{"GIT_INDEX_FILE=" + hookIndex}, nil, "git", "show", ":README.md")
	if err != nil {
		t.Fatal(err)
	}
	if seen.Stdout != "BAD!\n" {
		t.Fatalf("the hook would check README.md = %q, but the commit holds the rewrite", seen.Stdout)
	}
}

func TestE2EHookIndexReportsWhatItCannotRead(t *testing.T) {
	t.Parallel()
	repoDir, _ := initTestRepoWithOrigin(t, "feature")
	gone := NewService(Dependencies{WriteTempFile: func(string, []byte) (string, error) {
		return filepath.Join(repoDir, "gone"), nil
	}})
	if _, _, err := gone.prepareTempAllIndex(context.Background(), repoDir); err == nil || !strings.Contains(err.Error(), "date temporary index") {
		t.Fatalf("a copy that cannot be dated = %v, want an error", err)
	}

	index := filepath.Join(repoDir, ".git", "index")
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(index, 0o755); err != nil {
		t.Fatal(err)
	}
	path, cleanup, err := NewService(Dependencies{}).prepareTempAllIndex(context.Background(), repoDir)
	cleanup()
	if path != "" || err != nil {
		t.Fatalf("an unreadable index = (%q, %v), want no copy and no error", path, err)
	}
}
