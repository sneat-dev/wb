package checkoutmarker

import "strings"

const (
	startTask       = "<task>"
	startRepository = "<owner/repo>"
)

// StartCommand is the one complete form of the command that starts work.
// Every text that sends a blocked agent to a new worktree prints it, so the
// command it copies names both mandatory inputs and is not refused in turn.
// The request goes in a private file or on stdin: as an argument it would end
// up in the shell history.
const StartCommand = "wb create " + startTask + " " + startRepository + " --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>"

// StartCommandFor is StartCommand for a known repository.
func StartCommandFor(repository string) string { return StartTaskCommand("", repository) }

// StartTaskCommand is StartCommand for a known task and repository; an empty
// value keeps its placeholder.
func StartTaskCommand(task, repository string) string {
	command := StartCommand
	if task != "" {
		command = strings.Replace(command, startTask, task, 1)
	}
	if repository != "" {
		command = strings.Replace(command, startRepository, repository, 1)
	}
	return command
}
