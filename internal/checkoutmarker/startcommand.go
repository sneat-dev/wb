package checkoutmarker

import (
	"regexp"
	"strings"
)

// The mandatory parts of the start command, as a refusal asks for them.
const (
	StartTask       = "<task>"
	StartModel      = "--model <exact model, or unknown>"
	StartPrompt     = "--original-prompt-file <private file, or - for stdin>"
	startRepository = "<owner/repo>"
)

// StartCommand is the one complete form of the command that starts work.
// Every text that sends a blocked agent to a new worktree prints it, so the
// command it copies names both mandatory inputs and is not refused in turn.
// The request goes in a private file or on stdin: as an argument it would end
// up in the shell history.
const StartCommand = "wb create " + StartTask + " " + startRepository + " " + StartModel + " " + StartPrompt

// StartCommandFor is StartCommand for a known repository.
func StartCommandFor(repository string) string { return StartTaskCommand("", repository) }

// StartTaskCommand is StartCommand for a known task and repository; an empty
// value keeps its placeholder.
func StartTaskCommand(task, repository string) string {
	command := StartCommand
	if task != "" {
		command = strings.Replace(command, StartTask, task, 1)
	}
	if repository != "" {
		command = strings.Replace(command, startRepository, repository, 1)
	}
	return command
}

var shellSafeBranch = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// WithTypedBranches adds the base and the branch that the caller typed to the
// start command that another verb prints: without them the worktree would be
// cut from main.
func WithTypedBranches(command, base, branch string) string {
	for _, typed := range []struct{ flag, value string }{{"--base", base}, {"--branch", branch}} {
		value := strings.TrimSpace(typed.value)
		if value == "" {
			continue
		}
		if !shellSafeBranch.MatchString(value) {
			value = "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
		}
		command += " " + typed.flag + " " + value
	}
	return command
}
