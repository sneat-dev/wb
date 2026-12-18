package qualityrun

import (
	"errors"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// The verification snapshot reads git's standard output through the runner,
// standard error discarded, and parses a revision and a clean status.
func TestGitOutputThroughFeedsTheVerificationSnapshot(t *testing.T) {
	t.Parallel()
	revision := "0123456789abcdef0123456789abcdef01234567"
	fake := runnertest.New(t).
		ExpectArgv([]string{"git", "-C", "/repo", "rev-parse", "--verify", "HEAD"}, runner.Result{Stdout: revision + "\n"}, nil).
		ExpectArgv([]string{"git", "-C", "/repo", "status", "--porcelain=v1", "--untracked-files=all"}, runner.Result{}, nil)
	if state := snapshotWith("/repo", gitOutputThrough(fake)); state.Err != nil || state.Revision != revision || !state.Clean {
		t.Fatalf("state = %+v", state)
	}
	for _, call := range fake.Calls() {
		if !call.Opts.DiscardStderr || call.Opts.Env != nil || len(call.Opts.Stdin) != 0 {
			t.Fatalf("options = %+v", call.Opts)
		}
	}
	failing := errors.New("exit status 128")
	broken := runnertest.New(t).ExpectArgv([]string{"git", "-C", "/repo", "rev-parse", "--verify", "HEAD"}, runner.Result{}, failing)
	if state := snapshotWith("/repo", gitOutputThrough(broken)); !errors.Is(state.Err, failing) {
		t.Fatalf("state = %+v", state)
	}
}
