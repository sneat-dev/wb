package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// show-ref --verify --quiet is read by its exit status alone: zero is
// present, one is absent, and anything else is an error.
func TestLocalBranchExistsReadsOnlyTheExitStatus(t *testing.T) {
	t.Parallel()
	argv := []string{"git", "-C", "/repo", "show-ref", "--verify", "--quiet", "refs/heads/topic"}
	for _, test := range []struct {
		result runner.Result
		err    error
		want   bool
		fails  bool
	}{
		{runner.Result{}, nil, true, false},
		{runner.Result{ExitCode: 1}, &exec.ExitError{}, false, false},
		{runner.Result{ExitCode: 128}, &exec.ExitError{}, false, true},
		{runner.Result{}, errors.New("git not found"), false, true},
		// Exit 1 after the context ended is no answer.
		{runner.Result{ExitCode: 1}, fmt.Errorf("%w: %w", &exec.ExitError{}, context.DeadlineExceeded), false, true},
	} {
		fake := runnertest.New(t).ExpectArgv(argv, test.result, test.err)
		got, err := localBranchExistsWith(context.Background(), fake, "/repo", "topic")
		if got != test.want || (err != nil) != test.fails {
			t.Fatalf("%+v: got %v, err %v", test.result, got, err)
		}
		if opts := fake.Calls()[0].Opts; !opts.DiscardStdout || !opts.DiscardStderr || !reflect.DeepEqual(opts.Env, console.Env()) || len(opts.Stdin) != 0 {
			t.Fatalf("options = %+v", opts)
		}
	}
}

// check-ref-format --branch is read by its exit status alone, from a stable
// directory: a valid name is remembered, and a failure is retried, never
// remembered.
func TestValidBranchReadsOnlyTheExitStatus(t *testing.T) {
	t.Parallel()
	gitPath := validBranchGit()
	if gitPath == "" {
		t.Skip("no trusted git")
	}
	valid := "exit-status-valid-" + strings.ReplaceAll(t.Name(), "/", "-")
	fake := runnertest.New(t).Expect(func(call runnertest.Call) bool {
		return reflect.DeepEqual(call.Argv(), []string{gitPath, "check-ref-format", "--branch", valid}) && call.Dir == os.TempDir()
	}, runner.Result{}, nil)
	for range 2 {
		if !validBranchWith(context.Background(), fake, valid) {
			t.Fatal("a valid name was refused")
		}
	}
	if fake.CallCount() != 1 {
		t.Fatalf("a valid name was not remembered after one call: %d calls", fake.CallCount())
	}
	if opts := fake.Calls()[0].Opts; !opts.DiscardStdout || !opts.DiscardStderr || !reflect.DeepEqual(opts.Env, console.Env()) || len(opts.Stdin) != 0 {
		t.Fatalf("options = %+v", opts)
	}
	invalid := "exit-status-invalid-" + strings.ReplaceAll(t.Name(), "/", "-")
	refused := runnertest.New(t)
	for range 3 {
		refused.Expect(func(runnertest.Call) bool { return true }, runner.Result{ExitCode: 1}, &exec.ExitError{})
	}
	if validBranchWith(context.Background(), refused, invalid) || refused.CallCount() != 3 {
		t.Fatalf("an invalid name was accepted, or not retried: %d calls", refused.CallCount())
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	stopped := runnertest.New(t).Expect(func(runnertest.Call) bool { return true }, runner.Result{}, context.Canceled)
	if validBranchWith(cancelled, stopped, invalid+"-cancelled") || stopped.CallCount() != 1 {
		t.Fatalf("a cancelled check was retried or accepted: %d calls", stopped.CallCount())
	}
}
