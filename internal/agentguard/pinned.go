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
// A cd counts only when it moves the shell the git runs in: not one side of a
// pipe, a backgrounded command, or a subshell or child-shell group after it
// closes. A cd behind && or inside an if or a loop pins only the rest of its
// && chain. A || anywhere after a cd in the same && / || list unpins the rest
// of the line, because it may be running because the cd failed (`cd /abs ||
// true; git commit`); that refuses the careful `cd /abs || exit 1; git push`
// too, and the refusal names the `cd /abs && git push` fix. A `;` or newline
// after a cd keeps the pin. `cd -`, popd, a bare pushd and a stack index name
// no place. GIT_DIR/GIT_WORK_TREE pin too; env -C and sudo -D are not read, so
// they draw the refusal and its fix. A cd inside unquoted backticks is read as
// if it ran in this shell (a known limitation; agents write `$( )`). Like the
// other policies it reads commands through shell.go and fails open: a target
// written as a variable (`cd "$WT"`, `git -C "$repo"`) or with `~` counts as
// pinned, and a git inside a shell -c payload is not read.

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

// pinWalk is the state of a walk over one command line's simple commands.
type pinWalk struct {
	// open are the groups the walk is inside, each with the state it began in.
	open []openScope
	// compounds counts the if, case, for, while, until and select compound
	// commands the walk is inside, whose bodies may or may not run.
	compounds int
	// pinned is the shell's own state: whether a cd that certainly ran has
	// moved it to a named place.
	pinned bool
	// chain, when set, is the state for the rest of an && chain: a cd that
	// may not have run pins only the commands that run because it did.
	chain *bool
	// listCd records a cd in the current and-or list (commands joined by &&
	// and ||). A || after it may be running because that cd failed, so it
	// unpins the rest of the line: ambiguity reads as unpinned.
	listCd bool
}

// firstUnpinnedGitWrite walks command's simple commands in order, keeping
// whether the shell is pinned at each one, and returns the first watched git
// write that runs unpinned. pinned is the state at the start of command.
func firstUnpinnedGitWrite(command string, pinned bool) (string, bool) {
	walk := &pinWalk{pinned: pinned}
	for _, current := range splitSegments(command) {
		if subcommand, found := walk.segment(current); found {
			return subcommand, true
		}
	}
	return "", false
}

// segment reads one simple command.
func (w *pinWalk) segment(current segment) (string, bool) {
	var closed bool
	w.open, w.pinned, closed = syncPinScopes(w.open, current.Scope, w.pinned)
	if closed {
		w.chain = nil
	}
	switch current.Separator {
	case "&&":
	case "||":
		if w.listCd {
			unpinned := false
			w.chain, w.pinned = &unpinned, false
		}
	default:
		w.chain, w.listCd = nil, false
	}
	state := w.pinned
	if w.chain != nil {
		state = *w.chain
	}
	// A substitution runs in a child shell that starts where this command
	// is, and a cd inside it never reaches this shell.
	for _, body := range current.Substitutions {
		if subcommand, found := firstUnpinnedGitWrite(body, state); found {
			return subcommand, true
		}
	}
	w.trackCompounds(current.Words)
	stripped := stripCommandPrefixes(current.Words)
	words := stripped.Words
	if len(words) == 0 {
		return "", false
	}
	switch name := programName(words[0]); name {
	case "cd", "pushd", "popd":
		// One side of a pipe, and a backgrounded command, run in a child
		// shell: their cd never moves this one.
		if current.Piped || current.Background || current.Separator == "|" || current.Separator == "|&" {
			return "", false
		}
		next := directoryAfter(name, words[1:], state)
		w.listCd = true
		if current.Separator == "&&" || current.Separator == "||" || current.Behind || w.compounds > 0 {
			// It may or may not have run, so once its chain ends the shell
			// is pinned only if it is either way.
			w.chain = &next
			w.pinned = w.pinned && next
			return "", false
		}
		w.pinned, w.chain = next, nil
	case "git":
		state = state || assignmentsPin(stripped.Assignments)
		return unpinnedGitWrite(words[1:], state)
	}
	return "", false
}

// trackCompounds counts the compound commands the walk is inside, read the
// way trackCompound reads them for the pipeline policy.
func (w *pinWalk) trackCompounds(words []string) {
	for len(words) > 1 && compoundLeaders[words[0]] {
		words = words[1:]
	}
	switch {
	case len(words) == 0:
	case compoundOpeners[words[0]]:
		w.compounds++
	case compoundClosers[words[0]] && w.compounds > 0:
		w.compounds--
	}
}

// syncPinScopes is syncScopes for the pinned state, which a group loses on
// exit when it ran in a child shell (a subshell, or a piped or backgrounded
// group). A conditional group or a function body may or may not have run, so
// after it the shell is pinned only if it is either way.
// closed reports that the command is outside a group the previous one was in.
func syncPinScopes(open []openScope, scope []*scopeFrame, pinned bool) ([]openScope, bool, bool) {
	keep := 0
	for keep < len(open) && keep < len(scope) && open[keep].frame == scope[keep] {
		keep++
	}
	closed := keep < len(open)
	for index := len(open) - 1; index >= keep; index-- {
		frame, before := open[index].frame, open[index].before
		switch {
		case frame.Subshell || frame.Piped || frame.Background:
			pinned = before
		case frame.Conditional:
			pinned = before && pinned
		}
	}
	open = open[:keep]
	for _, frame := range scope[keep:] {
		open = append(open, openScope{frame: frame, before: pinned})
	}
	return open, pinned, closed
}

// pinsDirectory reports whether a directory word names one place whatever
// directory the shell is in: an absolute path, a home-relative one, or a
// variable the reader cannot expand and so trusts.
func pinsDirectory(word string) bool {
	return strings.HasPrefix(word, "/") || strings.HasPrefix(word, "~") || strings.HasPrefix(word, "$")
}

// isStackEntry reports a `+N` or `-N` directory-stack index.
func isStackEntry(word string) bool {
	return len(word) > 1 && (word[0] == '+' || word[0] == '-') && isAllDigits(word[1:])
}

// directoryAfter reports whether the shell is pinned after a cd, pushd or
// popd. A bare cd goes home. `cd -`, a stack index, a bare pushd (which swaps
// the top two entries) and popd go to a place the command does not name.
// `pushd -n` and `cd --help` change no directory. A relative target keeps
// the state it is relative to, and a word after `--` is a target.
func directoryAfter(name string, arguments []string, pinned bool) bool {
	switch {
	case name == "popd":
		return false
	case name == "pushd" && containsWord(arguments, "-n"):
		return pinned
	}
	for index, argument := range arguments {
		switch {
		case argument == "--":
			if index+1 < len(arguments) {
				return pinned || pinsDirectory(arguments[index+1])
			}
			return name == "cd"
		case argument == "--help":
			return pinned
		case argument == "-" || isStackEntry(argument):
			return false
		case strings.HasPrefix(argument, "-"):
		default:
			return pinned || pinsDirectory(argument)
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
