//go:build e2e

package savedrefs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktrees"
)

func TestE2EPlansAndBindings(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	o := f.options(t)
	bad := func(o Options) {
		t.Helper()
		if _, err := run(t.Context(), o, f.ops); err == nil {
			t.Fatal(o)
		}
	}
	bad(Options{})
	bad(Options{Root: "bad\x00", Repo: source})
	bad(Options{Root: f.root, Repo: source, Archive: "missing"})
	bad(Options{Root: f.root, Repo: source, Restore: strings.Repeat("a", 64)})
	write(t, o.Archive, []Tip{})
	bad(o)
	write(t, o.Archive, []Tip{f.tips[0], f.tips[0]})
	bad(o)
	o = f.options(t)
	o.Apply, o.Plan = true, "wrong"
	bad(o)
	o.Apply = false
	if got := f.preview(t, Options{Root: f.root, Repo: source, Target: "other", auto: true}); len(got.Rows) != 0 {
		t.Fatal(got)
	}
	if got := f.preview(t, Options{Root: f.root, Repo: source, Target: "other"}); got.Totals["blocked"] != 1 {
		t.Fatal(got)
	}
	f.holds["topic/000"] = "protected"
	if got := f.preview(t, o); got.Plan != "" {
		t.Fatal(got)
	}
	delete(f.holds, "topic/000")
	for _, verb := range []string{"init", "fetch"} {
		ops := f.ops
		ops.git = func(dir, input string, args ...string) (string, error) {
			if args[0] == verb {
				return "", errObservation
			}
			return f.ops.git(dir, input, args...)
		}
		if _, err := run(t.Context(), Options{Root: f.root, Repo: source}, ops); err == nil {
			t.Fatal(verb)
		}
	}
	id := f.apply(t, o).Recovery
	bad(Options{Root: f.root, Repo: source, Restore: id, Branch: "unknown"})
	_, err := f.ops.git(f.dest, "", "update-ref", "-d", archiveRef(receipt{Tips: f.tips}))
	must(t, err)
	bad(Options{Root: f.root, Repo: source, Restore: id})
}

func TestE2EAmbiguousReceipts(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	tip := f.tips[0]
	tr := saved(t, f.home, tip, true)
	tip.Run = "second"
	saved(t, f.home, tip, false)
	if bind(f.home, tr).bound {
		t.Fatal("ambiguous legacy terminal accepted")
	}
	tr.Phase = "planned"
	if bind(f.home, tr).bound {
		t.Fatal("incomplete transaction accepted")
	}
	tr.Phase = "complete"
	root := filepath.Join(f.home, "worklogs", tip.Task, "runs")
	write(t, filepath.Join(root, "second", "terminals", ".bad.json"), 1)
	write(t, filepath.Join(root, "-bad", "terminals", "valid.json"), 1)
	write(t, filepath.Join(root, "second", "terminals", "unrelated.json"), 1)
	_ = bind(f.home, tr)
	write(t, filepath.Join(filepath.Dir(tr.ReportPath), "notes"), 1)
	tr.Repository = "other/repo"
	write(t, tr.ReportPath, tr)
	rows, err := inventory(f.home, source, "")
	must(t, err)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	tr.Repository = source
	tr.Task = "misplaced"
	write(t, tr.ReportPath, tr)
	if _, err = inventory(f.home, source, ""); err == nil {
		t.Fatal("task identity mismatch")
	}
	h := t.TempDir()
	write(t, filepath.Join(h, "reports", "worktree-retire"), 1)
	if _, err = inventory(h, source, ""); err == nil {
		t.Fatal("non directory")
	}
}

func TestE2ERecheckFailures(t *testing.T) {
	t.Parallel()
	for _, failurePoint := range []string{"target", "missing", "invalid", "handoff", "archive", "guard", "all held", "marker", "final", "race", "upload receipt", "drift"} {
		t.Run(failurePoint, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, 1)
			o := f.options(t)
			tip := f.tips[0]
			tr := saved(t, f.home, tip, true)
			r := &Result{Rows: []Row{bind(f.home, tr)}, Archive: archive, Recovery: "recovery"}
			observe := f.ops.observe
			switch failurePoint {
			case "target":
				r.TargetSHA = "other"
				o.Target = "main"
			case "missing":
				must(t, os.Remove(tr.ReportPath))
			case "invalid":
				write(t, tr.ReportPath, 1)
			case "handoff":
				f.hook = func(int) {
					tr.RemoteOutcome, tr.HandoffReason, tr.RemoteOwner = "handed_off", "seed", "receiver"
					write(t, tr.ReportPath, tr)
				}
			case "archive":
				f.ops.preflight = func(context.Context, string, worktrees.RetiredArchiveInspector) (worktrees.RetiredArchivePlan, error) {
					return worktrees.RetiredArchivePlan{}, errObservation
				}
			case "guard", "final":
				f.ops.observe = func(ctx context.Context, root, repo string, g gitRun) (evidence, error) {
					if failurePoint == "guard" || f.reads == 1 {
						return evidence{}, errObservation
					}
					return observe(ctx, root, repo, g)
				}
			case "all held":
				f.holds["topic/000"] = "claimed"
			case "marker":
				write(t, filepath.Join(f.home, "reports", "saved-refs", r.Rows[0].attempt()+".json"), true)
			case "race":
				g := f.ops.git
				f.ops.git = func(dir, input string, args ...string) (string, error) {
					if args[0] == "push" {
						_, err := g(f.origin, "", "update-ref", tip.Ref, f.heads(t)["main"])
						must(t, err)
					}
					return g(dir, input, args...)
				}
			case "upload receipt":
				o.Plan, o.Apply = f.preview(t, o).Plan, true
				g := f.ops.git
				f.ops.git = func(dir, input string, args ...string) (string, error) {
					if args[0] == "fsck" {
						write(t, filepath.Join(f.home, "reports", "saved-refs"), true)
					}
					return g(dir, input, args...)
				}
				if _, err := run(t.Context(), o, f.ops); err == nil || len(f.heads(t)) != 2 {
					t.Fatal("missing recovery receipt")
				}
				return
			case "drift":
				f.hook = func(i int) {
					if i == 1 {
						f.tasks[tip.Task] = "new claim"
					}
				}
			}
			err := apply(t.Context(), o, f.ops, f.home, f.origin, r, f.tips)
			if failurePoint == "all held" || failurePoint == "drift" {
				must(t, err)
			} else if err == nil {
				t.Fatal("expected safe refusal")
			}
			if failurePoint != "final" && len(f.heads(t)) != 2 {
				t.Fatal("unexpected delete")
			}
		})
	}
}

func TestE2EAutoLandingAndHolds(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	_, err := f.ops.git(f.origin, "", "update-ref", "refs/heads/main", f.tips[0].SHA)
	must(t, err)
	got := f.preview(t, Options{Root: f.root, Repo: source, Target: "main", expected: f.tips[0].SHA, auto: true})
	if got.Totals["landed"] != 1 {
		t.Fatal(got)
	}
	r := Row{Tip: f.tips[0]}
	e := evidence{base: "main", heads: map[string]string{"topic/000": r.SHA}}
	r.classify(e, false, nil)
	if r.Outcome != "blocked" {
		t.Fatal(r)
	}
	r.bound = true
	r.classify(e, false, errObservation)
	if r.Outcome != "blocked" {
		t.Fatal(r)
	}
	e.base = r.branch()
	r.classify(e, false, nil)
	if r.Outcome != "blocked" {
		t.Fatal(r)
	}
}

func TestE2EInventoryLossAndUnsafeRef(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	if rows, err := inventory(f.home, source, "another"); err != nil || len(rows) > 0 {
		t.Fatal(rows, err)
	}
	if _, err := list(f.home, source, "", func(path string) ([]os.DirEntry, error) {
		if strings.HasSuffix(path, "worktree-retire") {
			return os.ReadDir(path)
		}
		return nil, errObservation
	}); err == nil {
		t.Fatal("unreadable task directory")
	}
	f.ops.temp = func(string, string) (string, error) { return "", errObservation }
	if _, err := run(t.Context(), f.options(t), f.ops); err == nil {
		t.Fatal("no scratch space")
	}
	f.ops.temp = os.MkdirTemp
	r := &Result{Rows: []Row{{Tip: f.tips[0], bound: true}}}
	must(t, execute(t.Context(), Options{Repo: source, Target: "topic/000"}, f.ops, f.home, f.root, r, receipt{}))
	if r.Rows[0].Outcome != "blocked" {
		t.Fatal("target selected")
	}
}
