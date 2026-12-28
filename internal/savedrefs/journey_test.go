package savedrefs

import (
	"context"
	"errors"
	"fmt"
	"github.com/sneat-dev/wb/internal/worktrees"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSavedRecovery146(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 146)
	original := f.heads(t)
	f.holds["topic/000"] = "protected"
	f.holds["topic/001"] = "open PR base"
	f.tasks["task-002"] = "peer claim"
	f.holds["topic/003"] = "local branch"
	f.holds["topic/004"] = "open PR head"
	// Reuse a task and ref with different run, claim and head.
	old := f.tips[0]
	old.Run, old.Claim, old.SHA = "older", strings.Repeat("a", 64), original["main"]
	saved(t, f.home, old, false)
	inventory := f.preview(t, Options{Root: f.root, Repo: source})
	if len(inventory.Rows) != 147 || len(inventory.Manifest) != 141 || f.reads != 1 || !strings.Contains(inventory.String(), "name reused") {
		t.Fatalf("%v manifest=%d reads=%d first=%+v", inventory.Totals, len(inventory.Manifest), f.reads, inventory.Rows[:2])
	}
	f.reads = 0
	f.hook = func(i int) {
		if i == 3 {
			_, err := f.ops.git(f.origin, "", "update-ref", f.tips[5].Ref, original["main"])
			must(t, err)
			original["topic/005"] = original["main"]
		}
	}
	o := f.options(t)
	result := f.apply(t, o)
	if f.reads != 4 || result.Totals["archived"] != 140 || result.Totals["blocked"] != 6 || len(f.heads(t)) != 7 || result.Recovery == "" {
		t.Fatalf("reads %d %v recovery %s", f.reads, result.Totals, result.Recovery)
	}
	if got := f.preview(t, o); got.Totals["archived"] != 140 || got.Plan != "" {
		t.Fatal(got.Totals)
	}
	restore := Options{Root: f.root, Repo: source, Restore: result.Recovery, Branch: "topic/006"}
	if got := f.apply(t, restore); got.Totals["restored"] != 1 {
		t.Fatal(got)
	}
	if got := f.preview(t, restore); got.Plan != "" || got.Totals["blocked"] != 1 {
		t.Fatal(got)
	}
	restore.Branch = ""
	if got := f.apply(t, restore); got.Totals["restored"] != 139 || !maps.Equal(original, f.heads(t)) {
		t.Fatal(got.Totals)
	}
	if got := f.preview(t, o); got.Plan != "" {
		t.Fatal("reclaimed ref became eligible")
	}
}

func TestInterruptions(t *testing.T) {
	t.Parallel()
	for _, where := range []string{"upload", "verify", "delete"} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, 2)
			o := f.options(t)
			o.Plan, o.Apply = f.preview(t, o).Plan, true
			g := f.ops.git
			f.ops.git = func(dir, input string, args ...string) (string, error) {
				out, err := g(dir, input, args...)
				if where == "upload" && args[0] == "push" && args[1] != "--atomic" || where == "verify" && args[0] == "fsck" || where == "delete" && args[0] == "push" && args[1] == "--atomic" {
					return "", errors.New("interrupted")
				}
				return out, err
			}
			if _, err := run(t.Context(), o, f.ops); err == nil {
				t.Fatal("expected interruption")
			}
			f.ops.git = g
			if where != "delete" && len(f.heads(t)) != 3 {
				t.Fatal("deleted before verification")
			}
			if got := f.preview(t, o); got.Totals["archived"] != 2 {
				t.Fatal(got)
			}
		})
	}
}

func TestLandedAndGuarded(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 3)
	tr := saved(t, f.home, f.tips[1], false)
	tr.RemoteOutcome, tr.HandoffReason, tr.RemoteOwner = "handed_off", "stack", "next"
	write(t, tr.ReportPath, tr)
	_, err := f.ops.git(f.origin, "", "update-ref", "refs/heads/main", f.tips[0].SHA)
	must(t, err)
	o := Options{Root: f.root, Repo: source}
	got := f.apply(t, o)
	if got.Totals["landed"] != 1 || got.Totals["handed_off"] != 1 || got.Totals["blocked"] != 1 {
		t.Fatal(got)
	}
	if next := f.preview(t, o); next.Plan != "" || next.Totals["landed"] != 1 {
		t.Fatal(next)
	}
}

func TestPrivateFailures(t *testing.T) {
	t.Parallel()
	f := newFixture(t, 1)
	o := f.options(t)
	o.Plan, o.Apply = f.preview(t, o).Plan, true
	fail := func(ops operations) {
		t.Helper()
		if _, err := run(t.Context(), o, ops); err == nil || len(f.heads(t)) != 2 {
			t.Fatal("expected safe refusal")
		}
	}
	for _, reason := range []string{"missing", "public", "unavailable", "mismatched", "error"} {
		ops := f.ops
		ops.preflight = func(context.Context, string, worktrees.RetiredArchiveInspector) (worktrees.RetiredArchivePlan, error) {
			if reason == "error" {
				return worktrees.RetiredArchivePlan{}, errors.New(reason)
			}
			return worktrees.RetiredArchivePlan{Refusal: reason}, nil
		}
		fail(ops)
	}
	for _, command := range []string{"init", "fetch", "hash-object", "mktree", "commit-tree", "push", "rev-parse", "show", "fsck", "-s", "verify", "corrupt", "parents", "restore"} {
		ops := f.ops
		ops.git = func(dir, input string, args ...string) (string, error) {
			if command == args[0] || command == "-s" && args[0] == "show" && args[1] == "-s" || command == "verify" && args[0] == "init" && strings.HasSuffix(args[3], "verify") || command == "restore" && args[0] == "fetch" && strings.HasSuffix(dir, "verify") {
				return "", fmt.Errorf("failed %s", command)
			}
			if command == "corrupt" && args[0] == "show" || command == "parents" && args[0] == "show" && args[1] == "-s" {
				return "bad", nil
			}
			return f.ops.git(dir, input, args...)
		}
		fail(ops)
	}
	must(t, os.WriteFile(filepath.Join(f.home, "reports", "saved-refs"), nil, 0600))
	fail(f.ops)
}
