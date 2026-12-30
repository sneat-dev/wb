package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func TestScopedMessageRefusesReusedCheckoutNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	checkout := worktreecollab.Checkout{ID: "checkout", Root: filepath.Join(base, "root"), GitDir: filepath.Join(base, "git"), CommonDir: filepath.Join(base, "common")}
	create := func() {
		t.Helper()
		for _, path := range []string{checkout.Root, checkout.GitDir} {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	create()
	store := worktreecollab.NewStore(filepath.Join(base, "wb"))
	store.AllowLegacy = true
	store.PilotFence = func(worktreecollab.Checkout, string) (string, error) { return "", nil }
	resolve := func(_ context.Context, selector string) (worktreecollab.Checkout, error) {
		if selector != checkout.Root {
			t.Fatalf("explicit path changed to discovery selector %q", selector)
		}
		return checkout, nil
	}
	service := worktreecollab.Service{Store: store, Ports: worktreecollab.ServicePorts{Resolve: resolve}}
	board, closeSelection, err := selectMessageCheckout(ctx, &service, checkout.Root)
	if err != nil || board {
		t.Fatalf("legacy selection without a snapshot = %v, %v", board, err)
	}
	t.Cleanup(closeSelection)
	other := checkout
	other.Root = filepath.Join(base, "other")
	if err := service.Store.CheckSelection(other, worktreecollab.State{}, false); err == nil {
		t.Fatal("selection admitted a different checkout path")
	}
	attach := func() {
		t.Helper()
		_, err := store.WithLocked(ctx, checkout, func(state *worktreecollab.State, _ bool) error {
			if err := state.Take(worktreecollab.TakeRequest{Caller: "sender", ExpectedOwner: worktreecollab.NoOwner, At: time.Now()}); err != nil {
				return err
			}
			return state.Join("recipient", time.Now())
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	attach()
	send := func() error {
		actual, err := service.Ports.Resolve(ctx, checkout.Root)
		if err != nil {
			return err
		}
		_, err = service.Store.WithLocked(ctx, actual, func(state *worktreecollab.State, _ bool) error {
			_, _, err := state.Send(worktreecollab.SendRequest{Sender: "sender", Recipients: []string{"recipient"},
				IdempotencyKey: "test-key", MessageID: "test-message", Kind: "text", Body: "selected generation", At: time.Now()})
			return err
		})
		return err
	}
	if err := send(); err != nil {
		t.Fatalf("exact checkout rejected: %v", err)
	}
	if err := store.Remove(ctx, checkout); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{checkout.Root, checkout.GitDir} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	create()
	attach()
	if err := send(); err == nil || !strings.Contains(err.Error(), "changed after authority selection") {
		t.Fatalf("replacement checkout send = %v", err)
	}
	state, found, err := store.Load(checkout)
	if err != nil || !found || len(state.Inboxes["recipient"]) != 0 {
		t.Fatalf("replacement inbox received the stale send: %+v, %v", state.Inboxes, err)
	}
}

func TestScopedMessageSelectionRejectsUnavailableCheckoutEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	refusal := errors.New("unavailable checkout")
	service := worktreecollab.Service{Ports: worktreecollab.ServicePorts{
		Resolve: func(context.Context, string) (worktreecollab.Checkout, error) {
			return worktreecollab.Checkout{}, refusal
		},
	}}
	if _, _, err := selectMessageCheckout(ctx, &service, "."); !errors.Is(err, refusal) {
		t.Fatalf("resolution error = %v", err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service.Ports.Resolve = func(context.Context, string) (worktreecollab.Checkout, error) {
		return worktreecollab.Checkout{Root: root, GitDir: filepath.Join(root, "absent")}, nil
	}
	if _, _, err := selectMessageCheckout(ctx, &service, "."); err == nil {
		t.Fatal("missing Git directory accepted")
	}
	service.Ports.Resolve = func(context.Context, string) (worktreecollab.Checkout, error) {
		return worktreecollab.Checkout{Root: root, GitDir: root}, nil
	}
	service.Store.AllowLegacy = true
	if _, _, err := selectMessageCheckout(ctx, &service, "."); err == nil {
		t.Fatal("invalid checkout accepted")
	}
}

func TestScopedLegacyCommandKeepsAnUnregisteredPathSelector(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(root, "git")
	if err := os.Mkdir(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	checkout := worktreecollab.Checkout{ID: "checkout", Root: root, GitDir: gitDir, CommonDir: filepath.Join(root, "common")}
	service := worktreecollab.Service{Store: worktreecollab.NewStore(filepath.Join(root, "wb"))}
	service.Store.AllowLegacy = true
	service.Store.PilotFence = func(worktreecollab.Checkout, string) (string, error) { return "", nil }
	resolveCalls := 0
	selectionRefusal := errors.New("initial resolution refused")
	service.Ports = worktreecollab.ServicePorts{
		Resolve: func(_ context.Context, selector string) (worktreecollab.Checkout, error) {
			if selector != root {
				t.Fatalf("path scope changed to discovery selector %q", selector)
			}
			resolveCalls++
			return checkout, nil
		},
		Caller:      func() (string, error) { return "caller", nil },
		Live:        func(string) (bool, error) { return true, nil },
		OwnerStatus: func(string) (string, error) { return "live", nil },
		ObserveLegacy: func(worktreecollab.Checkout) (worktreecollab.ObservedOwner, error) {
			return worktreecollab.ObservedOwner{}, nil
		},
		ObserveLegacyForInspection: func(worktreecollab.Checkout) (worktreecollab.ObservedOwner, error) {
			return worktreecollab.ObservedOwner{}, nil
		},
		Now: time.Now, NewMessageID: func() (string, error) { return "message", nil },
	}
	run := func() error {
		cmd := newMsgCmdWithService(&invocation{}, func(string) (worktreecollab.Service, error) { return service, nil })
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs([]string{"inbox", "--worktree", root})
		return cmd.Execute()
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), "coordination is not initialized") || resolveCalls != 2 {
		t.Fatalf("legacy inbox = %v, resolve calls %d", err, resolveCalls)
	}
	service.Ports.Resolve = func(context.Context, string) (worktreecollab.Checkout, error) {
		return worktreecollab.Checkout{}, selectionRefusal
	}
	if err := run(); !errors.Is(err, selectionRefusal) {
		t.Fatalf("checkout selection failure = %v", err)
	}
}

func TestLocalMessageCommandReportsMissingBoardWithoutRecreatingIt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("default MessageBoard requires native POSIX coordination")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := messageboard.LocalKey(root, true); err != nil {
		t.Fatal(err)
	}
	database := filepath.Join(home, "messageboard", "board.sqlite")
	if err := os.Remove(database); err != nil {
		t.Fatal(err)
	}
	service := worktreecollab.Service{Store: worktreecollab.NewStore(home)}
	service.Store.AllowLegacy = true
	service.Store.PilotFence = func(worktreecollab.Checkout, string) (string, error) { return "", nil }
	service.Ports.Caller = func() (string, error) { return "caller", nil }
	cmd := newMsgCmdWithService(&invocation{}, func(string) (worktreecollab.Service, error) { return service, nil })
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs([]string{"inbox"})
	if err := cmd.Execute(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local inbox missing database error = %v", err)
	}
	if _, err := os.Stat(database); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local inbox recreated the missing database: %v", err)
	}
}
