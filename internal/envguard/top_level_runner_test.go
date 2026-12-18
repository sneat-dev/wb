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
