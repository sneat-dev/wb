package cmdworktree

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

func savedRetireDeps(run func(context.Context, worktrees.RetireOptions) (worktrees.RetireResult, error)) RetireDependencies {
	return RetireDependencies{Preserve: PreserveDependencies{
		Admit: func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error) {
			return worktrees.AgentIdentity{}, func() {}, nil
		},
		CheckOwnership:      func(context.Context, string, string) error { return nil },
		ReleaseWhenComplete: func(*cobra.Command, string, string) bool { return false },
		Run:                 run,
	}}
}

func TestRetireSavedPassesTheSavedOptionsAndPrintsTheProofRef(t *testing.T) {
	t.Parallel()
	root := "projects"
	var got worktrees.RetireOptions
	deps := savedRetireDeps(func(_ context.Context, options worktrees.RetireOptions) (worktrees.RetireResult, error) {
		got = options
		return worktrees.RetireResult{Task: "lane", Repository: "acme/app", Branch: "lane", Phase: "complete",
			SavedProofRef: "refs/heads/top", SavedProofSHA: "abc", PinTagRef: "refs/tags/retired/x"}, nil
	})
	var out bytes.Buffer
	if err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--saved", "--contained-in", "top", "--apply"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !got.Saved || got.ContainedIn != "top" || got.Preserve != "" || !got.Apply || got.Task != "lane" || got.Repository != "only" {
		t.Fatalf("options = %+v", got)
	}
	if want := "lane acme/app lane saved on refs/heads/top at abc (pin refs/tags/retired/x, phase complete)\n"; out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	// --contained-in alone implies the saved mode; no pin prints "none".
	deps = savedRetireDeps(func(_ context.Context, options worktrees.RetireOptions) (worktrees.RetireResult, error) {
		got = options
		return worktrees.RetireResult{Task: "lane", Phase: "planned"}, nil
	})
	out.Reset()
	if err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--contained-in", "top"}, &out, io.Discard); err != nil || !strings.Contains(out.String(), "(pin none, phase planned)") || got.Apply {
		t.Fatalf("plan: out=%q err=%v options=%+v", out.String(), err, got)
	}
}

func TestRetireSavedRefusesConflictingModesAndMultipleTasks(t *testing.T) {
	t.Parallel()
	root := "projects"
	for _, args := range [][]string{
		{"lane", "--saved", "--preserve", "tag"},
		{"lane", "--saved", "--remote"},
		{"lane", "--saved", "--resume-interrupted"},
		{"lane", "--saved", "--recover-stages"},
		{"lane", "--saved", "--absorbed-by", "1"},
		{"lane", "--saved", "--superseded-by", "r.json"},
		{"lane", "other", "--saved"},
	} {
		err := retirementExecute(NewRetire(retirementRuntime(&root), savedRetireDeps(nil)), args, io.Discard, io.Discard)
		if err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

func TestRetireSavedSurfacesEngineRefusalsExactly(t *testing.T) {
	t.Parallel()
	root := "projects"
	deps := savedRetireDeps(func(context.Context, worktrees.RetireOptions) (worktrees.RetireResult, error) {
		return worktrees.RetireResult{}, io.ErrUnexpectedEOF
	})
	if err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--saved"}, io.Discard, io.Discard); err != io.ErrUnexpectedEOF {
		t.Fatalf("error = %v", err)
	}
}

func TestRetirePreserveSavedPointsToTheSavedFlag(t *testing.T) {
	t.Parallel()
	root := "projects"
	called := false
	deps := savedRetireDeps(func(context.Context, worktrees.RetireOptions) (worktrees.RetireResult, error) {
		called = true
		return worktrees.RetireResult{}, nil
	})
	err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--preserve", "saved", "--apply"}, io.Discard, io.Discard)
	if err == nil || err.Error() != "--preserve saved is not an option: use --saved to retire a checkout whose work is saved remotely" || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

func TestRetireTerminalLockRecoveryRefusesSavedModes(t *testing.T) {
	t.Parallel()
	root := "projects"
	called := false
	deps := savedRetireDeps(func(context.Context, worktrees.RetireOptions) (worktrees.RetireResult, error) {
		called = true
		return worktrees.RetireResult{}, nil
	})
	for _, extra := range [][]string{{"--saved"}, {"--contained-in", "top"}} {
		args := append([]string{"lane", "--recover-terminal-lock", "--merge-receipt", "receipt.json", "--apply"}, extra...)
		err := retirementExecute(NewRetire(retirementRuntime(&root), deps), args, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "--recover-terminal-lock requires one operation task") || called {
			t.Fatalf("%v: err=%v called=%v", extra, err, called)
		}
	}
}
