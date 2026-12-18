package runlog

import (
	"os/exec"
	"strings"
)

// RecordHead samples the worktree's HEAD commit into the run's events. Call
// it immediately before starting the child, after CPU admission: a command
// queued while the checkout moved is tied to the commit it actually ran
// against.
func (recorder *Recorder) RecordHead() {
	if recorder.root != "" {
		recorder.event.HeadSHA = headSHA(recorder.root)
	}
}

// headSHA is the HEAD commit of the repository at root, or empty.
func headSHA(root string) string {
	output, err := exec.Command("git", "-C", root, "rev-parse", "--verify", "--quiet", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}
