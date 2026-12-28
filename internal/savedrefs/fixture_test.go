//go:build e2e

package savedrefs

import (
	"context"
	"fmt"
	"github.com/sneat-dev/wb/internal/githubobserver"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreeretire"
	"github.com/sneat-dev/wb/internal/worktrees"
)

type fixture struct {
	root, home, origin, dest string
	ops                      operations
	tips                     []Tip
	reads                    int
	holds, tasks             map[string]string
	hook                     func(int)
}

func saved(t *testing.T, home string, tip Tip, legacy bool) worktreeretire.Transaction {
	t.Helper()
	b := strings.TrimPrefix(tip.Ref, "refs/heads/")
	claim := worktreeclaims.Claim{Version: 1, Task: tip.Task, EffortID: tip.Task, RunID: tip.Run, ClaimID: tip.Claim, Repository: tip.Repository, Branch: b, Base: tip.Base, Worktree: "/old/checkout"}
	term := worktreeclaims.TerminalRecord{Claim: claim, Disposition: "retired", FinalCommit: tip.SHA}
	write(t, filepath.Join(home, "worklogs", tip.Task, "runs", tip.Run, "terminals", tip.Claim+".json"), term)
	tr := worktreeretire.Transaction{Version: 1, Task: tip.Task, Repository: tip.Repository, Branch: b, Worktree: claim.Worktree, SourceSHA: tip.SHA, SavedProofSHA: tip.SHA, SavedProofRef: tip.Ref, Preserve: "saved", Phase: "complete"}
	tr.ReportPath = worktreeretire.ReportPath(home, tr)
	if !legacy {
		tr.RunID, tr.ClaimID, tr.EffortID = tip.Run, tip.Claim, tip.Task
		tr.ReportPath = strings.TrimSuffix(tr.ReportPath, ".json") + ".saved-" + tip.Run + ".json"
	}
	write(t, tr.ReportPath, tr)
	return tr
}

func newFixture(t *testing.T, n int) *fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	g := isolatedGit(t.Context())
	f := &fixture{root: root, home: filepath.Join(root, ".wb"), holds: map[string]string{}, tasks: map[string]string{}}
	f.origin, err = initBare(g, root, "origin")
	must(t, err)
	f.dest, err = initBare(g, root, "private")
	must(t, err)
	// A single shared ancestor, then n independent commits and slash branches.
	var stream strings.Builder
	stream.WriteString("commit refs/heads/main\nmark :1\ncommitter WB <wb@example.org> 1000000000 +0000\ndata 4\nmain\n\n")
	for i := range n {
		fmt.Fprintf(&stream, "commit refs/heads/topic/%03d\ncommitter WB <wb@example.org> %d +0000\ndata 3\n%03d\nfrom :1\nM 100644 inline file\ndata 3\n%03d\n\n", i, 1000000001+i, i, i)
	}
	_, err = g(f.origin, stream.String(), "fast-import", "--quiet")
	must(t, err)
	f.ops.release = worktreeretire.HandoffReleased
	f.ops.temp = os.MkdirTemp
	f.ops.git = func(dir, input string, args ...string) (string, error) {
		for i, arg := range args {
			switch arg {
			case github(source):
				args[i] = f.origin
			case github(archive):
				args[i] = f.dest
			default:
				if strings.Contains(arg, "://") {
					t.Fatalf("unexpected network: %s", arg)
				}
			}
		}
		return g(dir, input, args...)
	}
	f.ops.preflight = func(context.Context, string, worktrees.RetiredArchiveInspector) (worktrees.RetiredArchivePlan, error) {
		return worktrees.RetiredArchivePlan{ArchiveRepository: archive, Outcome: "planned"}, nil
	}
	f.ops.observe = func(context.Context, string, string, gitRun) (evidence, error) {
		f.reads++
		if f.hook != nil {
			f.hook(f.reads)
		}
		return evidence{heads: f.heads(t), base: "main", holds: f.holds, tasks: f.tasks}, nil
	}
	heads := f.heads(t)
	for i := range n {
		name := fmt.Sprintf("topic/%03d", i)
		tip := Tip{source, "refs/heads/" + name, heads[name], fmt.Sprintf("task-%03d", i), fmt.Sprintf("run-%03d", i), fmt.Sprintf("%064x", i+1), "main", ""}
		saved(t, f.home, tip, i%2 == 0)
		f.tips = append(f.tips, tip)
	}
	return f
}
func (f *fixture) heads(t *testing.T) map[string]string {
	t.Helper()
	data, err := f.ops.git(f.origin, "", "for-each-ref", "--format=%(refname:strip=2) %(objectname)", "refs/heads")
	must(t, err)
	heads := map[string]string{}
	for _, line := range strings.Split(data, "\n") {
		b, sha, _ := strings.Cut(line, " ")
		heads[b] = sha
	}
	return heads
}
func (f *fixture) options(t *testing.T) Options {
	t.Helper()
	path := filepath.Join(f.root, "manifest.json")
	write(t, path, f.tips)
	return Options{Root: f.root, Repo: source, Archive: path}
}
func (f *fixture) preview(t *testing.T, o Options) Result {
	t.Helper()
	result, err := run(t.Context(), o, f.ops)
	must(t, err)
	return result
}
func (f *fixture) apply(t *testing.T, o Options) Result {
	t.Helper()
	o.Plan = f.preview(t, o).Plan
	o.Apply = true
	return f.preview(t, o)
}

func TestE2ECloseRestart(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 2)
	ctx := githubobserver.WithReader(t.Context(), githubobserver.Reader{Read: githubPages("meta")})
	if s, b := Check(ctx, f.root, source, "", "other", "", false); s != "" || b {
		t.Fatal(s)
	}
	if s, b := Check(ctx, f.root, source, "", "main", "", false); !b || !strings.Contains(s, "topic/000") {
		t.Fatal(s)
	}
	if _, b := Check(ctx, "bad\x00", source, "", "", "", false); !b {
		t.Fatal("bad root")
	}
	write(t, filepath.Join(f.home, "reports", "worktree-retire", "task-000", "acme-app.bad.json"), true)
	if _, b := Check(ctx, f.root, source, "task-000", "", "", false); !b {
		t.Fatal("bad receipt")
	}
	if _, err := Run(ctx, Options{Root: f.root, Repo: source}); err == nil {
		t.Fatal("corrupt inventory")
	}
	if err := os.WriteFile(filepath.Join(f.home, "reports", "worktree-retire", "unrelated"), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

const archive = "acme/private"
