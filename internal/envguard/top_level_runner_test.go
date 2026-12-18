package envguard

import (
	"errors"
	"os/exec"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// The top level is git's trimmed output; a git exit means "not a
// repository" (empty, no error), and any other failure is returned.
func TestGitTopLevelReadsGitThroughTheRunner(t *testing.T) {
	t.Parallel()
	argv := []string{"git", "-C", "/repo/sub", "rev-parse", "--show-toplevel"}
	found := runnertest.New(t).ExpectArgv(argv, runner.Result{Stdout: "/repo\n"}, nil)
	if top, err := gitTopLevelWith(found, "/repo/sub"); err != nil || top != "/repo" {
		t.Fatalf("top = %q, err %v", top, err)
	}
	if opts := found.Calls()[0].Opts; !opts.DiscardStderr || opts.Env != nil || len(opts.Stdin) != 0 {
		t.Fatalf("options = %+v", opts)
	}
	outside := runnertest.New(t).ExpectArgv(argv, runner.Result{ExitCode: 128}, &exec.ExitError{})
	if top, err := gitTopLevelWith(outside, "/repo/sub"); err != nil || top != "" {
		t.Fatalf("outside a repository = %q, err %v", top, err)
	}
	failing := errors.New("git not found")
	broken := runnertest.New(t).ExpectArgv(argv, runner.Result{}, failing)
	if _, err := gitTopLevelWith(broken, "/repo/sub"); !errors.Is(err, failing) {
		t.Fatalf("err = %v", err)
	}
}

// cat-file -e is read by its exit status alone: success is present, any git
// exit is absent, and a failure to run git is an error.
func TestGitPathExistsAtHEADReadsOnlyTheExitStatus(t *testing.T) {
	t.Parallel()
	argv := []string{"git", "-C", "/repo", "cat-file", "-e", "HEAD:nested/go.work"}
	failing := errors.New("git not found")
	for _, test := range []struct {
		result runner.Result
		err    error
		want   bool
		fails  bool
	}{
		{runner.Result{}, nil, true, false},
		{runner.Result{ExitCode: 128}, &exec.ExitError{}, false, false},
		{runner.Result{}, failing, false, true},
	} {
		fake := runnertest.New(t).ExpectArgv(argv, test.result, test.err)
		got, err := gitPathExistsAtHEADWith(fake, "/repo", "nested/go.work")
		if got != test.want || (err != nil) != test.fails {
			t.Fatalf("%+v: got %v, err %v", test.result, got, err)
		}
		if opts := fake.Calls()[0].Opts; !opts.DiscardStderr || opts.Env != nil || len(opts.Stdin) != 0 {
			t.Fatalf("options = %+v", opts)
		}
	}
}

// diff --quiet is read by its exit status alone: zero is unchanged, one is
// changed, and any other status or failure is an error.
func TestGitPathUnchangedFromHEADReadsOnlyTheExitStatus(t *testing.T) {
	t.Parallel()
	argv := []string{"git", "-C", "/repo", "diff", "--quiet", "HEAD", "--", "go.work"}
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
	} {
		fake := runnertest.New(t).ExpectArgv(argv, test.result, test.err)
		got, err := gitPathUnchangedFromHEADWith(fake, "/repo", "go.work")
		if got != test.want || (err != nil) != test.fails {
			t.Fatalf("%+v: got %v, err %v", test.result, got, err)
		}
		if opts := fake.Calls()[0].Opts; !opts.DiscardStderr || opts.Env != nil || len(opts.Stdin) != 0 {
			t.Fatalf("options = %+v", opts)
		}
	}
}
