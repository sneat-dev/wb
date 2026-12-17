//go:build !darwin && !linux

package process

import (
	"context"
	"os/exec"
	"time"
)

// commandContext preserves normal exec semantics on platforms where WB has no
// process-group implementation. WB's supported local runners are Darwin and
// Linux, both of which use command_unix.go.
func commandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, name, args...)
}

func commandContextInteractive(ctx context.Context, interactive bool, name string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, name, args...)
	if !interactive {
		// `wb run` copies a non-terminal run's output through a pipe; a
		// process the command leaves running must not hold Wait open.
		command.WaitDelay = 250 * time.Millisecond
	}
	return command
}
