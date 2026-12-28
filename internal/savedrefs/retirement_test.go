//go:build e2e

package savedrefs

import (
	"context"
	"github.com/sneat-dev/wb/internal/worktrees"
	"os"
	"path/filepath"
	"testing"
)

func TestE2ERealSavedRetirementAheadAndRecovery(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 0)
	canonical := filepath.Join(f.root, source)
	must(t, os.MkdirAll(filepath.Dir(canonical), 0700))
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := f.ops.git(dir, "", args...)
		must(t, err)
		return out
	}
	git(f.root, "clone", "--branch", "main", f.origin, canonical)
	git(f.origin, "symbolic-ref", "HEAD", "refs/heads/main")
	git(canonical, "remote", "set-head", "origin", "main")
	created, err := worktrees.Create(t.Context(), []string{source}, worktrees.CreateOptions{ProjectsRoot: f.root, Operation: "seed", Base: "main", WorkLog: worktrees.WorkLogOptions{Model: "unknown"}})
	must(t, err)
	dir := created[0].WorktreeDir
	git(dir, "commit", "--allow-empty", "-m", "original")
	local := git(dir, "rev-parse", "HEAD")
	ahead, err := f.ops.git(dir, "remote\n", "commit-tree", git(dir, "rev-parse", "HEAD^{tree}"), "-p", local)
	must(t, err)
	git(dir, "push", "origin", ahead+":refs/heads/"+created[0].Branch)
	tr, err := worktrees.Retire(t.Context(), worktrees.RetireOptions{ProjectsRoot: f.root, Task: "seed", Apply: true, Saved: true, RemoteOwnership: func(context.Context, string) error { return nil }})
	must(t, err)
	if tr.SourceSHA != local || tr.SavedProofSHA != ahead {
		t.Fatal(tr)
	}
	for _, phase := range []string{"complete", "removing_local"} {
		tr.Phase = phase
		write(t, tr.ReportPath, tr)
		rows, err := inventory(f.home, source, "seed")
		must(t, err)
		if len(rows) != 1 || !rows[0].bound || rows[0].LocalSHA != local || rows[0].SHA != ahead {
			t.Fatal(rows)
		}
		f.tips = []Tip{rows[0].Tip}
	}
	result := f.apply(t, f.options(t))
	f.apply(t, Options{Root: f.root, Repo: source, Restore: result.Recovery})
	if f.heads(t)[created[0].Branch] != ahead {
		t.Fatal("incomplete restore")
	}
}
