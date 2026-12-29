package worktrees

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func TestRetireSnapshotRemoverDeletesTheResolvedCheckoutsSnapshot(t *testing.T) {
	t.Parallel()
	checkout := worktreecollab.Checkout{ID: "wt-a", Root: "/r", GitDir: "/g", CommonDir: "/c"}
	boom := errors.New("boom")
	for _, tc := range []struct {
		name       string
		resolveErr error
		prepareErr error
		removeErr  error
		wantRemove bool
		wantWarn   string
	}{
		{name: "removes the snapshot", wantRemove: true},
		{name: "unresolved identity warns", resolveErr: boom, wantWarn: "coordination snapshot of /wt not removed"},
		{name: "verification failure warns", prepareErr: boom, wantWarn: "wt-a not removed"},
		{name: "snapshot failure warns", removeErr: boom, wantRemove: true, wantWarn: "wt-a not removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var removed bool
			var warning string
			begin := retireSnapshotRemoverWith("/home",
				func(_ context.Context, root, path string) (worktreecollab.Checkout, error) {
					if root != "" || path != "/wt" {
						t.Fatalf("resolve(%q, %q)", root, path)
					}
					return checkout, tc.resolveErr
				},
				func(_ context.Context, home string, got worktreecollab.Checkout) (func() error, error) {
					return func() error {
						removed = home == "/home" && got == checkout
						return tc.removeErr
					}, tc.prepareErr
				},
				func(format string, args ...any) {
					warning = fmt.Sprintf(format, args...)
				})
			finish := begin(context.Background(), "/wt")
			if removed {
				t.Fatal("snapshot removed before the checkout removal was confirmed")
			}
			finish()
			if removed != tc.wantRemove || (tc.wantWarn == "") != (warning == "") || !strings.Contains(warning, tc.wantWarn) {
				t.Fatalf("removed=%t warning=%q want %q", removed, warning, tc.wantWarn)
			}
		})
	}
}

func TestRetireSnapshotRemoverProductionWiring(t *testing.T) {
	t.Parallel()
	finish := retireSnapshotRemover(t.TempDir()+"/.wb")(context.Background(), t.TempDir())
	finish() // not a linked worktree: warns on stderr and returns
}
