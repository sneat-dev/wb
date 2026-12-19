//go:build e2e

package orchestrate

import (
	"context"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// TestContractRunCommandReturnsStdoutAlone pins runCommand's capture:
// stdout apart from stderr, so a descendant holding only stderr cannot cut
// the answer, and stdout alone is the answer: a stderr diagnostic never
// reaches what a caller parses (sneat-dev/wb#1127).
func TestContractRunCommandReturnsStdoutAlone(t *testing.T) {
	t.Parallel()
	fake := runnertest.New(t)
	fake.ExpectArgv([]string{"git", "status"}, runner.Result{Stdout: "out\n", Stderr: "err\n"}, nil)
	output, attempts, err := runCommand(context.Background(), fake, 0, 0, t.TempDir(), "git", "status")
	if err != nil || attempts != 1 || output != "out\n" {
		t.Fatalf("runCommand output=%q attempts=%d err=%v", output, attempts, err)
	}
	if calls := fake.Calls(); len(calls) != 1 || calls[0].Opts.CaptureCombined {
		t.Fatalf("runner calls = %d, want one with separate streams", len(calls))
	}
}
