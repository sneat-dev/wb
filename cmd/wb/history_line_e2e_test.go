//go:build e2e

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sneat-dev/wb/internal/orchestrate"
)

// TestE2EHistoryLineNamesTheLaneTaskAndReview builds the founder's flow with
// real git: a lane commit cut onto integration/d, merged there by a lane merge
// carrying its Wb-Lane trailers, and integration/d promoted into main with a
// merge commit. `wb history line` on main then names that lane, its task and
// its review; a line no lane brought in is a finding.
//
//nolint:paralleltest // cwCovExec isolates HOME with t.Setenv.
func TestE2EHistoryLineNamesTheLaneTaskAndReview(t *testing.T) {
	root := t.TempDir()
	origin, work := filepath.Join(root, "origin.git"), filepath.Join(root, "work")
	git := func(args ...string) string {
		t.Helper()
		return laneGitOutput(t, work, append([]string{"-c", "user.name=WB Test", "-c", "user.email=wb@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	}
	laneGitOutput(t, root, "init", "--quiet", "--bare", "--initial-branch=main", origin)
	laneGitOutput(t, root, "clone", "--quiet", origin, work)
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "service.go"), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
	}
	write("package service\n\nconst Limit = 10\n")
	git("commit", "--quiet", "-m", "base")
	git("push", "--quiet", "origin", "HEAD:main", "HEAD:integration/d")

	// The lane: one commit on integration/d changing line 3.
	write("package service\n\nconst Limit = 20\n")
	git("commit", "--quiet", "-m", "feat: raise the limit")
	lane := git("rev-parse", "HEAD")
	git("push", "--quiet", "origin", "HEAD:refs/heads/lane/raise-limit/1")
	review := fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-42", lane)
	git("switch", "--quiet", "--detach", "origin/integration/d")
	git("merge", "--quiet", "--no-ff", lane, "-m", "Merge lane/raise-limit/1 into integration/d", "-m",
		"Wb-Lane: lane/raise-limit/1@"+lane+"\nWb-Review: "+review+"\nWb-Review-Digest: sha256:abc\nWb-Reviewer: opus@codex@reviewer\nWb-Merged-By: opus@claude-code@s1")
	merge := git("rev-parse", "HEAD")
	git("push", "--quiet", "origin", "HEAD:integration/d")
	// The promotion: integration/d merged into main.
	git("switch", "--quiet", "--detach", "origin/main")
	git("merge", "--quiet", "--no-ff", "-m", "Promote integration/d", merge)
	git("push", "--quiet", "origin", "HEAD:main")

	history := func(args ...string) (string, error) {
		stdout, _, err := cwCovExec(t, root, func() *cobra.Command { return newHistoryCmd() }, append([]string{"line"}, args...)...)
		return stdout, err
	}
	stdout, err := history("service.go:3", "--worktree", work)
	if code := exitCodeOf(t, err); code != exitOK {
		t.Fatalf("exit %d: %s", code, stdout)
	}
	for _, want := range []string{"lane: lane/raise-limit/1\n", "task: raise-limit\n", "lane commit: " + lane + "\n", "merge: " + merge + "\n", "review: " + review + "\n", "reviewer: opus@codex@reviewer\n"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stdout %q lacks %q", stdout, want)
		}
	}
	stdout, err = history("service.go:1", "--worktree", work, "--json")
	if code := exitCodeOf(t, err); code != exitFindings || !strings.Contains(stdout, `"finding": "`+orchestrate.HistoryLineNoLane+`"`) {
		t.Fatalf("a line no lane changed: exit %d %s", code, stdout)
	}
}
