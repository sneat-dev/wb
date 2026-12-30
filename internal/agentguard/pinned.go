package agentguard

import (
	"strings"
)

// This file holds the unpinned-git-write policy, from lesson
// worktree-isolation-includes-ambient-resources (sneat-co/backstage).
//
// The shell's working directory is an ambient resource every tool call of a
// session shares. On 2026-09-10 a sibling call's `cd` took effect first, so a
// chain meant for one worktree ran in another: `git add` failed there, and the
// `;` after it let `git push` publish an empty branch from the wrong checkout.
// So `git add`, `git commit` and `git push` must name their checkout in the
// same command: `git -C <absolute path>`, or a `cd <absolute path>` earlier in
// the line.
//
// The hook payload's cwd cannot stand in for that. It says where the shell is,
// which in the recorded case was a writable WB worktree too, just not the one
// the command was meant for; only the command can say which checkout it means.
// The cwd does scope the policy: it applies only while the shell sits in a
// linked Git worktree (which WB worktrees are), where the recorded push ran
// and where the next call may mean a sibling worktree. A canonical clone keeps
// its own policy (add and commit there are refused outright; a push from it
// is routine).
//
// The policy refuses only a write that is provably unpinned: nothing on the
// git call names a place (-C, --git-dir, --work-tree, GIT_DIR, GIT_WORK_TREE)
// and no absolute cd or pushd has run earlier in the same shell scope, which
// is the top level or an enclosing { }, if, loop or && / || list. A cd inside
// a subshell or a $( ) that has closed, and a piped or backgrounded cd, do not
// count, because they never moved this shell. Every recorded occurrence had
// no pin at all, so a cd that may not have run (behind && or ||, inside an if
// or a loop, `cd /abs || exit 1`) counts as a pin: under the package's threat
// model an ambiguous shape fails open rather than growing parser state. Like
// the other policies it reads commands through shell.go and fails open: a
// target written as a variable (`cd "$WT"`, `git -C "$repo"`) or with `~`
// counts as pinned, a cd inside unquoted backticks is read as if it ran in
// this shell, and a git inside a shell -c payload is not read.

// unpinnedGitWrites are the git subcommands the lesson's occurrence ran in
// the wrong checkout.
var unpinnedGitWrites = setOf("add", "commit", "push")

// inspectUnpinnedGitWrites refuses the first `git add`, `git commit` or `git
// push` in command that runs where the shell happened to be, while the shell
// (workingDirectory, already absolute or empty) is in a linked WB worktree.
func inspectUnpinnedGitWrites(command, workingDirectory, projectsRoot string) *finding {
	location := Classify(projectsRoot, workingDirectory)
	if location.Kind != KindLinked {
		return nil
	}
	if subcommand, found := firstUnpinnedGitWrite(command, false); found {
		return &finding{Message: unpinnedGitRefusal(subcommand, location.Root)}
	}
	return nil
}

// firstUnpinnedGitWrite walks command's simple commands in order, keeping
// whether an absolute cd has run in the shell scope of each one, and returns
// the first watched git write that runs with none. pinned is the state at the
// start of command.
func firstUnpinnedGitWrite(command string, pinned bool) (string, bool) {
	var open []openScope[bool]
	for _, current := range splitSegments(command) {
		// Leaving a subshell or a $( ) drops a cd made inside it, the same
		// way it drops an option.
		open, pinned = syncScopes(open, current.Scope, pinned)
		// A substitution runs in a child shell that starts where this
		// command is, and a cd inside it never reaches this shell.
		for _, body := range current.Substitutions {
			if subcommand, found := firstUnpinnedGitWrite(body, pinned); found {
				return subcommand, true
			}
		}
		stripped := stripCommandPrefixes(current.Words)
		words := stripped.Words
		if len(words) == 0 {
			continue
		}
		switch name := programName(words[0]); name {
		case "cd", "pushd":
			// One side of a pipe, and a backgrounded command, run in a
			// child shell: their cd never moves this one.
			if !current.Piped && !current.Background && current.Separator != "|" && current.Separator != "|&" {
				pinned = pinned || changeDirectoryPins(name, words[1:])
			}
		case "git":
			if subcommand, unpinned := unpinnedGitWrite(words[1:], pinned || assignmentsPin(stripped.Assignments)); unpinned {
				return subcommand, true
			}
		}
	}
	return "", false
}

// pinsDirectory reports whether a directory word names one place whatever
// directory the shell is in: an absolute path, a home-relative one, or a
// variable the reader cannot expand and so trusts.
func pinsDirectory(word string) bool {
	return strings.HasPrefix(word, "/") || strings.HasPrefix(word, "~") || strings.HasPrefix(word, "$")
}

// changeDirectoryPins reports whether `cd` or `pushd <arguments>` names a
// place whatever directory the shell is in. A bare cd goes home; a bare
// pushd, `cd -` and a relative or stack-index target name no place. A word
// after `--` is the target.
func changeDirectoryPins(name string, arguments []string) bool {
	for index, argument := range arguments {
		switch {
		case argument == "--":
			if index+1 < len(arguments) {
				return pinsDirectory(arguments[index+1])
			}
			return name == "cd"
		case argument == "-":
			return false
		case strings.HasPrefix(argument, "-"):
		default:
			return pinsDirectory(argument)
		}
	}
	return name == "cd"
}

// assignmentsPin reports a GIT_DIR or GIT_WORK_TREE assignment on the call
// that names its place, the environment spelling of --git-dir and --work-tree.
func assignmentsPin(assignments []string) bool {
	for _, assignment := range assignments {
		name, value := splitAssignment(assignment)
		if (name == "GIT_DIR" || name == "GIT_WORK_TREE") && pinsDirectory(value) {
			return true
		}
	}
	return false
}

// unpinnedGitWrite reports the watched subcommand of `git <arguments>` when it
// would run in an unpinned directory. -C, --git-dir and --work-tree pin it
// when their value does. A call that only prints help or a version, or a dry
// run, writes nothing and is never refused.
func unpinnedGitWrite(arguments []string, pinned bool) (string, bool) {
	invocation, globals, printsOnly := gitCommand(arguments)
	if !unpinnedGitWrites[invocation.Subcommand] || printsOnly || gitWriteOnlyPrints(invocation.Subcommand, invocation.Arguments) {
		return "", false
	}
	for index, word := range globals {
		name, value, attached := strings.Cut(word, "=")
		switch {
		case attached && (name == "--git-dir" || name == "--work-tree"):
			pinned = pinned || pinsDirectory(value)
		case (word == "-C" || word == "--git-dir" || word == "--work-tree") && index+1 < len(globals):
			pinned = pinned || pinsDirectory(globals[index+1])
		}
	}
	return invocation.Subcommand, !pinned
}

// unpinnedGitRefusal is the message the agent reads: the hazard, the
// incident, then the exact fix.
func unpinnedGitRefusal(subcommand, checkout string) string {
	var message strings.Builder
	message.WriteString("`git " + subcommand + "` does not name its checkout, so it runs wherever the shell was left.\n")
	message.WriteString("The working directory is shared between tool calls (2026-09-10: a sibling call's `cd` moved it, and `git add …; git push` published an empty branch from the wrong worktree).\n\n")
	message.WriteString("Fix: pin the checkout in this same command: cd /absolute/path/to/checkout && git " + subcommand + " ...\n")
	message.WriteString("Or: git -C /absolute/path/to/checkout " + subcommand + " ...\n")
	message.WriteString("The shell is now in " + checkout + "; use that path only if it is the checkout you mean.\n")
	return message.String()
}
