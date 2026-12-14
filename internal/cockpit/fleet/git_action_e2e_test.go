//go:build e2e

package fleet

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestE2EActionStatusCannotExecuteRepositoryCleanOrProcessFilters(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	marker := filepath.Join(root, "executed")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture: %v %s", err, out)
		}
	}
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git("init")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "file.txt")
	git("commit", "-m", "fixture")
	if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("file.txt filter=hostile\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("config", "filter.hostile.clean", "touch "+marker+"; cat")
	git("config", "filter.hostile.process", "touch "+marker+"; cat")
	git("config", "filter.hostile.required", "true")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := ReadLocalGit(context.Background(), nil, "git", repo, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil || !strings.Contains(string(body), "file.txt") {
		t.Fatalf("status=%s %v", body, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("repository filter executed: %v", err)
	}
}
