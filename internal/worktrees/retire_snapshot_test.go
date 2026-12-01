package worktrees

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func TestRetireRemoveLocalAndSnapshotDeletesSnapshotOnlyAfterWorktreeRemoval(t *testing.T) {
	t.Parallel()
	checkout := worktreecollab.Checkout{ID: "wt-a", Root: "/r", GitDir: "/g", CommonDir: "/c"}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name        string
		resolveErr  error
		localErr    error
		removeErr   error
		wantErr     error
		wantRemoved bool
		wantWarning string
	}{
		{name: "removes the snapshot", wantRemoved: true},
		{name: "worktree removal failure keeps the snapshot", localErr: boom, wantErr: boom},
		{name: "unresolved identity warns", resolveErr: boom, wantWarning: "not removed"},
		{name: "snapshot failure warns without failing", removeErr: boom, wantRemoved: true, wantWarning: "wt-a not removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var removed bool
			var warning string
			var order []string
			ports := retireSnapshotPorts{
				resolve: func(_ context.Context, root, path string) (worktreecollab.Checkout, error) {
					order = append(order, "resolve")
					if root != "/projects" || path != "/wt" {
						t.Fatalf("resolve(%q, %q)", root, path)
					}
					return checkout, tc.resolveErr
				},
				remove: func(_ context.Context, home string, got worktreecollab.Checkout) error {
					order = append(order, "remove")
					removed = home == "/home" && got == checkout
					return tc.removeErr
				},
				removeLocal: func() error { order = append(order, "local"); return tc.localErr },
				warn:        func(format string, args ...any) { warning = format + " " + args[len(args)-2].(string) },
			}
			if tc.resolveErr != nil {
				ports.warn = func(format string, args ...any) { warning = format }
			}
			err := retireRemoveLocalAndSnapshot(context.Background(), "/projects", "/home", ListResult{WorktreeDir: "/wt"}, ports)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if removed != tc.wantRemoved || order[0] != "resolve" || order[1] != "local" {
				t.Fatalf("removed=%t order=%v", removed, order)
			}
			if tc.wantWarning == "" != (warning == "") || !strings.Contains(warning, "not removed") && tc.wantWarning != "" {
				t.Fatalf("warning = %q, want %q", warning, tc.wantWarning)
			}
		})
	}
}

func TestProductionRetireSnapshotPortsAreWired(t *testing.T) {
	t.Parallel()
	called := false
	ports := productionRetireSnapshotPorts(func() error { called = true; return nil })
	if err := ports.removeLocal(); err != nil || !called {
		t.Fatalf("removeLocal = %v, called %t", err, called)
	}
	ports.warn("coordination %s", "x")
	if err := ports.remove(context.Background(), t.TempDir()+"/.wb", worktreecollab.Checkout{ID: "wt-none", Root: "/r", GitDir: "/g", CommonDir: "/c"}); err != nil {
		t.Fatalf("remove of absent snapshot = %v", err)
	}
	if _, err := ports.resolve(context.Background(), t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("resolve of a non-checkout succeeded")
	}
}
