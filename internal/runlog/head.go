package runlog

import (
	"context"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
)

// RecordHead samples the worktree's HEAD commit into the run's events. Call
// it immediately before starting the child, after CPU admission: a command
// queued while the checkout moved is tied to the commit it actually ran
// against.
func (recorder *Recorder) RecordHead() {
	if recorder.root != "" {
		recorder.event.HeadSHA = headSHA(runner.New(), recorder.root)
	}
}

// headSHA is the HEAD commit of the repository at root, or empty.
func headSHA(run runner.Runner, root string) string {
	result, err := run.Run(context.Background(), "", "git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(result.Stdout)
}
