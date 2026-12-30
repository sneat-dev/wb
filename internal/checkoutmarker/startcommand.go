package checkoutmarker

import "strings"

// StartCommand is the one complete form of the command that starts work.
// Every text that sends a blocked agent to a new worktree prints it, so the
// command it copies names both mandatory inputs and is not refused in turn.
// The request goes in a private file or on stdin: as an argument it would end
// up in the shell history.
const StartCommand = "wb create <task> " + startRepository + " --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>"

const startRepository = "<owner/repo>"

// StartCommandFor is StartCommand for a known repository; an empty one keeps
// the placeholder.
func StartCommandFor(repository string) string {
	if repository == "" {
		return StartCommand
	}
	return strings.Replace(StartCommand, startRepository, repository, 1)
}
