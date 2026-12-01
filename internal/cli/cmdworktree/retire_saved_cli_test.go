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
	if !got.Saved || got.ContainedIn != "top" || !got.Apply || got.Task != "lane" {
		t.Fatalf("options = %+v", got)
	}
	if want := "lane acme/app lane saved on refs/heads/top at abc (pin refs/tags/retired/x, phase complete)\n"; out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
	deps = savedRetireDeps(func(_ context.Context, options worktrees.RetireOptions) (worktrees.RetireResult, error) {
		got = options
		return worktrees.RetireResult{Task: "lane", Phase: "planned", SavedProofRef: "refs/heads/lane"}, nil
	})
	out.Reset()
	if err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--saved"}, &out, io.Discard); err != nil || !strings.Contains(out.String(), "(pin none, phase planned)") || got.Apply {
		t.Fatalf("plan: out=%q err=%v options=%+v", out.String(), err, got)
	}
	out.Reset()
	if err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--saved", "--format", "json"}, &out, io.Discard); err != nil || !strings.Contains(out.String(), `"saved_proof_ref":"refs/heads/lane"`) {
		t.Fatalf("json: out=%q err=%v", out.String(), err)
	}
}

func TestRetireSavedRefusesConflictingModesAndMultipleTasks(t *testing.T) {
	t.Parallel()
	root := "projects"
	for _, args := range [][]string{
		{"lane", "--saved", "--remote"},
		{"lane", "--saved", "--resume-interrupted"},
		{"lane", "--saved", "--recover-stages"},
		{"lane", "--saved", "--absorbed-by", "1"},
		{"lane", "--saved", "--superseded-by", "r.json"},
		{"lane", "other", "--saved"},
		{"lane", "--recover-terminal-lock", "--merge-receipt", "r.json", "--saved"},
		{"lane", "--recover-terminal-lock", "--merge-receipt", "r.json", "--contained-in", "top"},
	} {
		if err := retirementExecute(NewRetire(retirementRuntime(&root), savedRetireDeps(nil)), args, io.Discard, io.Discard); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}

func TestRetireSavedRefusesAnEmptyContainedInBeforeAnyRetirementRuns(t *testing.T) {
	t.Parallel()
	root := "projects"
	ran := false
	deps := savedRetireDeps(func(context.Context, worktrees.RetireOptions) (worktrees.RetireResult, error) {
		ran = true
		return worktrees.RetireResult{}, nil
	})
	deps.Run = func(context.Context, worktrees.CleanupOptions) (worktrees.CleanupOutcome, error) {
		ran = true
		return worktrees.CleanupOutcome{}, nil
	}
	for _, value := range []string{"origin/", "", "  ", "origin/origin/"} {
		err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--contained-in=" + value, "--apply"}, io.Discard, io.Discard)
		if err == nil || err.Error() != "--contained-in needs a remote branch name" || ran {
			t.Fatalf("--contained-in=%q: err=%v ran=%v", value, err, ran)
		}
	}
}

func TestRetireSavedNormalizesTheSelectorOnceAndForcesSavedMode(t *testing.T) {
	t.Parallel()
	root := "projects"
	var got worktrees.RetireOptions
	deps := savedRetireDeps(func(_ context.Context, options worktrees.RetireOptions) (worktrees.RetireResult, error) {
		got = options
		return worktrees.RetireResult{}, nil
	})
	for value, want := range map[string]string{"origin/origin/topic": "origin/topic", "origin/topic": "topic", " topic ": "topic"} {
		if err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--contained-in", value}, io.Discard, io.Discard); err != nil || !got.Saved || got.ContainedIn != want {
			t.Fatalf("--contained-in %q: %+v, %v", value, got, err)
		}
	}
}

func TestRetireKeepRemotePassesTheReasonAndRefusesAReasonWithoutIt(t *testing.T) {
	t.Parallel()
	root := "projects"
	var got worktrees.RetireOptions
	deps := savedRetireDeps(func(_ context.Context, options worktrees.RetireOptions) (worktrees.RetireResult, error) {
		got = options
		return worktrees.RetireResult{Task: "lane", Phase: "complete", SavedProofRef: "refs/heads/lane", Reason: options.Reason}, nil
	})
	var out bytes.Buffer
	if err := retirementExecute(NewRetire(retirementRuntime(&root), deps), []string{"lane", "--keep-remote", "--reason", "kept as a reference", "--apply", "--json"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !got.KeepRemote || !got.Saved || got.Reason != "kept as a reference" || !got.Apply || !strings.Contains(out.String(), `"reason":"kept as a reference"`) {
		t.Fatalf("options = %+v, output = %q", got, out.String())
	}
	for _, args := range [][]string{
		{"lane", "--reason", "why"},
		{"lane", "--saved", "--reason", "why"},
		{"lane", "--keep-remote", "--reason", "why", "--remote"},
		{"lane", "other", "--keep-remote", "--reason", "why"},
		{"lane", "--recover-terminal-lock", "--merge-receipt", "r.json", "--keep-remote"},
	} {
		if err := retirementExecute(NewRetire(retirementRuntime(&root), savedRetireDeps(nil)), args, io.Discard, io.Discard); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
}
