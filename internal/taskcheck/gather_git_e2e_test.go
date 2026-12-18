//go:build e2e

package taskcheck

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// These tests run the real git, so they live in the e2e tier.

func TestE2EDefaultDepsRunTheRealGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	deps := DefaultDeps()
	dir := t.TempDir()
	if _, err := deps.Git(context.Background(), dir, "init", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if out, err := deps.Git(context.Background(), dir, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
	if events, err := deps.ReadEvents(dir); err != nil || len(events) != 0 {
		t.Fatalf("events %v, err %v", events, err)
	}
}

// The canonical diff of a real repository is the same whatever the diff
// environment and configuration say: GIT_DIFF_OPTS, an external diff,
// injected configuration, a tiny core.bigFileThreshold, an order file and no
// prefixes. A path whose type changed has two patches.
// gitRepository is a new repository, a git runner in it and a file writer.
func gitRepository(t *testing.T) (string, func(...string) string, func(string, string)) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	setup := func(args ...string) string {
		t.Helper()
		output, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=T"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setup("init", "-q", "-b", "main")
	return dir, setup, write
}

// No attribute source changes the canonical diff: not $GIT_DIR/info/attributes
// (-diff, a diff driver with binary, textconv, command and algorithm set),
// not a worktree .gitattributes (binary), not core.attributesFile (-diff),
// not GIT_ATTR_SOURCE. Binary content is still summarised by name.
func TestE2ECanonicalDiffIgnoresEveryAttributeSource(t *testing.T) {
	t.Parallel()
	dir, setup, write := gitRepository(t)
	for _, name := range []string{"a.go", "b.txt", "c.md", "d.go"} {
		write(name, "1\n2\n3\n")
	}
	write("bin.dat", "x\x00y\n")
	setup("add", ".")
	setup("commit", "-q", "-m", "base")
	base := setup("rev-parse", "HEAD")
	for _, name := range []string{"a.go", "b.txt", "c.md", "d.go"} {
		write(name, "1\nTWO\n3\n")
	}
	write("bin.dat", "x\x00z\n")
	setup("commit", "-q", "-am", "head")
	head := setup("rev-parse", "HEAD")
	deps := Deps{Git: func(ctx context.Context, dir string, args ...string) (string, error) {
		return canonicalGit(ctx, runner.New(), append(os.Environ(), "GIT_ATTR_SOURCE="+base), dir, args...)
	}}
	clean, err := canonicalDiff(context.Background(), deps, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(clean.Text(), "[binary file bin.dat:") || !strings.Contains(clean.Text(), "--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@\n 1\n-2\n+TWO\n 3\n") {
		t.Fatalf("clean diff =\n%s", clean.Text())
	}
	write(".git/info/attributes", "a.go diff=hide\nd.go -diff\n")
	write(".gitattributes", "b.txt binary\n")
	write("global-attributes", "c.md -diff\n")
	setup("config", "core.attributesFile", filepath.Join(dir, "global-attributes"))
	for key, value := range map[string]string{"binary": "true", "textconv": "false", "command": "false", "algorithm": "patience", "xfuncname": "^(.*)$"} {
		setup("config", "diff.hide."+key, value)
	}
	attributed, err := canonicalDiff(context.Background(), deps, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if attributed.Text() != clean.Text() {
		t.Fatalf("attributes changed the diff:\n%s\nwant\n%s", attributed.Text(), clean.Text())
	}
}

func TestE2ECanonicalDiffIgnoresTheDiffEnvironmentAndConfiguration(t *testing.T) {
	t.Parallel()
	dir, setup, write := gitRepository(t)
	write("a.txt", "1\n2\n3\n4\n5\n6\n7\n8\n9\n")
	write("z.txt", "old\n")
	write("link", "a regular file\n")
	setup("add", ".")
	setup("commit", "-q", "-m", "base")
	base := setup("rev-parse", "HEAD")
	write("a.txt", "1\n2\n3\n4\nfive\n6\n7\n8\n9\n")
	write("z.txt", "new\n")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	write("order", "z.txt\nlink\na.txt\n")
	setup("add", "a.txt", "z.txt", "link")
	setup("commit", "-q", "-m", "head")
	head := setup("rev-parse", "HEAD")
	setup("config", "core.bigFileThreshold", "1")
	setup("config", "diff.orderFile", "order")
	setup("config", "diff.noprefix", "true")
	setup("config", "diff.context", "0")
	environ := append(os.Environ(), "GIT_DIFF_OPTS=--unified=0", "GIT_EXTERNAL_DIFF=false",
		"GIT_CONFIG_PARAMETERS='diff.context'='0'", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.bigFileThreshold", "GIT_CONFIG_VALUE_0=1")
	deps := Deps{Git: func(ctx context.Context, dir string, args ...string) (string, error) {
		return canonicalGit(ctx, runner.New(), environ, dir, args...)
	}}
	diff, err := canonicalDiff(context.Background(), deps, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	text := diff.Text()
	if !strings.Contains(text, "@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+five\n 6\n 7\n 8\n") || strings.Contains(text, "Binary") || !strings.Contains(text, "--- a/z.txt\n+++ b/z.txt\n") {
		t.Fatalf("diff =\n%s", text)
	}
	if paths := diff.Paths(); !reflect.DeepEqual(paths, []string{"a.txt", "link", "z.txt"}) || len(diff.Files) != 4 {
		t.Fatalf("paths %q, %d patches", paths, len(diff.Files))
	}
}
