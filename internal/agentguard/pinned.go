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
// linked Git worktree (which WB worktrees are), where the recorded push ran and where the next call may
// mean a sibling worktree. A canonical clone keeps its own policy (add and
// commit there are refused outright; a push from it is routine).
//
// Like the other policies it reads commands through shell.go and fails open:
// a target written as a variable (`cd "$WT"`, `git -C "$repo"`) or with `~`
// counts as pinned, and a git inside a shell -c payload is not read.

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
	var open []openScope
	pinned := false
	for _, current := range splitSegments(command) {
		// Leaving a subshell drops a cd made inside it, the same way it
		// drops an option (see syncScopes).
		open, pinned = syncScopes(open, current.Scope, pinned)
		words := stripCommandPrefixes(current.Words).Words
		if len(words) == 0 {
			continue
		}
		switch programName(words[0]) {
		case "cd", "pushd":
			pinned = changeDirectoryPins(words[1:], pinned)
		case "git":
			if subcommand, unpinned := unpinnedGitWrite(words[1:], pinned); unpinned {
				return &finding{Message: unpinnedGitRefusal(subcommand, location.Root)}
			}
		}
	}
	return nil
}

// pinsDirectory reports whether a directory word names one place whatever
// directory the shell is in: an absolute path, a home-relative one, or a
// variable the reader cannot expand and so trusts.
func pinsDirectory(word string) bool {
	return strings.HasPrefix(word, "/") || strings.HasPrefix(word, "~") || strings.HasPrefix(word, "$")
}

// changeDirectoryPins reports whether the shell is pinned after `cd
// <arguments>`. A bare cd goes home. `cd -` goes back to wherever the shell
// was before, which is not known. A relative target keeps the state it is
// relative to.
func changeDirectoryPins(arguments []string, pinned bool) bool {
	for _, argument := range arguments {
		if argument == "-" {
			return false
		}
		if strings.HasPrefix(argument, "-") {
			continue
		}
		return pinned || pinsDirectory(argument)
	}
	return true
}

// unpinnedGitWrite reports the watched subcommand of `git <arguments>` when it
// would run in an unpinned directory. -C, --git-dir and --work-tree pin it
// when their value does.
func unpinnedGitWrite(arguments []string, pinned bool) (string, bool) {
	invocation := parseGitGlobals(arguments, "")
	rest := invocation.Arguments
	if !unpinnedGitWrites[invocation.Subcommand] || containsAny(rest, "--help", "-h", "--dry-run") {
		return "", false
	}
	// -n is a dry run for add and push; for commit it is --no-verify, which
	// the hook-bypass policy refuses before this one runs.
	if invocation.Subcommand != "commit" && containsShortFlag(rest, 'n') {
		return "", false
	}
	globals := arguments[:len(arguments)-len(rest)-1]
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
