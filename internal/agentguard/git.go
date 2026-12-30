package agentguard

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// gitInvocation is what survived parsing Git's global options.
type gitInvocation struct {
	// Directory is where Git starts: the shell's working directory, moved by -C.
	Directory string
	// WorkTree and GitDir are the values of --work-tree and --git-dir, empty
	// when they are not given. See workTree and gitCheckout.
	WorkTree string
	GitDir   string
	// Subcommand is the first non-option word, empty when there is none.
	Subcommand string
	// Arguments are everything after the subcommand.
	Arguments []string
	// HooksPathOverride records `-c core.hooksPath=...`, which disables the
	// repository's managed Git hooks for that one invocation.
	HooksPathOverride bool
}

// inspectGit judges one `git ...` invocation.
//
// Git is where nearly every observed canonical-clone violation came from, and
// it is also the one program a canonical clone legitimately runs all day, so
// the verb table below is the sharpest part of the guard. Read verbs are
// allowed by name; write verbs are refused by name; the handful of verbs that
// are read or write depending on their flags — checkout, merge, pull, apply,
// clean, stash, switch — are decided from those flags; and an unrecognised
// verb is allowed.
func inspectGit(arguments []string, workingDirectory, projectsRoot string) *finding {
	invocation := parseGitGlobals(arguments, workingDirectory)
	if invocation.Subcommand == "" {
		return nil
	}
	// A managed-hook bypass has no legitimate reading anywhere WB manages —
	// not only a canonical clone. This is the exact construct that let a
	// commit land on 2026-08-27 after WB's pre-commit block had already
	// refused it (see lesson work-preservation-is-never-grounds-to-bypass-a-hook,
	// rule:hooks-are-never-bypassed), and a linked worktree's pre-push hook is
	// exactly as bypassable the same way. `wb` itself is never inspected here
	// (see inspectCommand's "wb" case in bash.go), so the sanctioned recovery
	// path — `wb worktree rescue --push` — is unaffected.
	if bypassesManagedHooks(invocation) {
		if location, ok := managedGitLocation(invocation.gitCheckout(), projectsRoot); ok {
			return &finding{Message: hookBypassRefusal(location, invocation)}
		}
	}
	if invocation.Subcommand == "tag" || invocation.Subcommand == "push" {
		if result := inspectGitTagging(invocation.Subcommand, invocation.Arguments, invocation.gitCheckout(), projectsRoot); result != nil {
			return result
		}
	}
	if _, _, printsOnly := gitCommand(arguments); printsOnly {
		return nil
	}
	if !gitSubcommandWrites(invocation.Subcommand, invocation.Arguments) && !checkoutRestoresFiles(invocation) {
		return nil
	}
	for _, directory := range invocation.changedDirectories() {
		if location, ok := canonicalWorkingDirectory(directory, projectsRoot); ok {
			return &finding{Location: location, Detail: "git " + invocation.Subcommand, FastForward: invocation.fastForward(location.Root)}
		}
	}
	return nil
}

// workTree is the directory whose files the call reads and writes.
func (invocation gitInvocation) workTree() string {
	if invocation.WorkTree == "" {
		return invocation.Directory
	}
	resolved, _ := resolveAgainst(invocation.Directory, invocation.WorkTree)
	return resolved
}

// gitCheckout is the checkout whose index, branches and hooks the call uses. A
// --git-dir that is not a `.git` directory says nothing about a checkout, so the
// current directory stands in for it.
func (invocation gitInvocation) gitCheckout() string {
	if resolved, ok := resolveAgainst(invocation.Directory, invocation.GitDir); ok && filepath.Base(resolved) == ".git" {
		return filepath.Dir(resolved)
	}
	return invocation.Directory
}

// changedDirectories are the places a write subcommand changes: the working
// tree, the repository, or both. They differ only under --work-tree or
// --git-dir. A place that an option names counts even when the subcommand only
// reads it.
func (invocation gitInvocation) changedDirectories() []string {
	arguments := invocation.Arguments
	filesOnly, repositoryOnly := false, false
	switch invocation.Subcommand {
	case "clean", "checkout-index":
		filesOnly = true
	case "restore":
		filesOnly = !optionSpec{shortValues: "sU"}.has(arguments, setOf("--staged"), "S")
	case "apply":
		filesOnly = !containsAny(arguments, "--index", "--cached", "--3way", "-3")
	case "checkout":
		filesOnly = checkoutLeavesIndex(arguments)
	case "add", "stage", "commit", "citool", "update-index":
		repositoryOnly = true
	case "reset":
		repositoryOnly = !containsAny(arguments, "--hard", "--merge", "--keep")
	case "rm":
		repositoryOnly = containsWord(arguments, "--cached")
	}
	var directories []string
	if !repositoryOnly || invocation.WorkTree != "" {
		directories = append(directories, invocation.workTree())
	}
	if !filesOnly || invocation.GitDir != "" {
		directories = append(directories, invocation.gitCheckout())
	}
	return directories
}

// checkoutLeavesIndex reports a `git checkout` that only writes files: from the
// index (`checkout -- .`, `checkout .`) or from HEAD (`checkout HEAD -- .`).
func checkoutLeavesIndex(arguments []string) bool {
	if gitCheckoutOptions.has(arguments, setOf("--orphan", "--detach"), "bBd") {
		return false
	}
	separator := slices.Index(arguments, "--")
	if separator >= 0 {
		sources := gitCheckoutOptions.operands(arguments[:separator])
		return len(sources) == 0 || sources[0] == "HEAD"
	}
	operands := gitCheckoutOptions.operands(arguments)
	return len(operands) > 0 && (operands[0] == "." || operands[0] == "HEAD" && len(operands) > 1)
}

// fastForward is what to say to an agent that wanted to update clone with a pull
// or a merge: the same call as a fast-forward, which the guard allows. It is
// empty for any other call.
func (invocation gitInvocation) fastForward(clone string) string {
	if invocation.Subcommand != "pull" && invocation.Subcommand != "merge" || invocation.WorkTree != "" || invocation.GitDir != "" {
		return ""
	}
	command := "git -C " + shellQuote(clone) + " " + invocation.Subcommand + " --ff-only"
	for _, operand := range gitWriteOptions[invocation.Subcommand].operands(invocation.Arguments) {
		if strings.ContainsAny(operand, "$`") {
			return "run the same command with --ff-only"
		}
		command += " " + shellQuote(operand)
	}
	return "run: " + command
}

// bypassesManagedHooks reports whether invocation disables Git's own hook
// mechanism, by any of the three constructs the lesson names:
//
//  1. `-c core.hooksPath=...` on the invocation itself (HooksPathOverride,
//     parsed in parseGitGlobals).
//  2. `--no-verify` on commit, push, or merge — the flag every version of
//     Git spells the same way for the hooks those three subcommands run.
//     `-n` is Git's short spelling of `--no-verify`, but only for `commit`:
//     `-n` means `--dry-run` on `push` and `--no-stat` on `merge`, and
//     treating those as a hook bypass would refuse a routine, safe dry run —
//     the false positive this guard exists to avoid. So the short flag is
//     checked for `commit` only; `push`/`merge` are covered by the long
//     `--no-verify` spelling alone. A word that is another option's value
//     (`commit -m"add one line"`, `merge -m --no-verify`) is not a flag.
//  3. `git config core.hooksPath ...` (get, set, or unset) — a standing
//     override that outlives the single invocation that made it, so reading
//     or writing it is refused outright rather than judged by intent.
func bypassesManagedHooks(invocation gitInvocation) bool {
	if invocation.HooksPathOverride {
		return true
	}
	switch invocation.Subcommand {
	case "commit":
		return gitWriteOptions["commit"].has(invocation.Arguments, noVerifyOptions, "n")
	case "push", "merge":
		return gitWriteOptions[invocation.Subcommand].has(invocation.Arguments, noVerifyOptions, "")
	case "config":
		if configNamesHooksPath(invocation.Arguments) {
			return true
		}
	}
	return false
}

// noVerifyOptions are --no-verify and the abbreviations of it that Git accepts.
var noVerifyOptions = setOf("--no-verify", "--no-verif", "--no-veri")

// gitConfigOptions are the value-taking options of `git config`.
var gitConfigOptions = optionSpec{
	shortValues: "f",
	longValues:  setOf("--file", "--blob", "--type", "--default", "--comment", "--value", "--url"),
}

// gitConfigKeyVerbs are the subcommands of `git config` (Git 2.46 and later)
// that take the key as their first operand.
var gitConfigKeyVerbs = setOf("get", "set", "unset")

// configNamesHooksPath reports whether a `git config` invocation names
// core.hooksPath as the key it reads, sets, or removes — case-insensitively,
// matching Git's own comparison (see isHooksPathOverride).
func configNamesHooksPath(arguments []string) bool {
	operands := gitConfigOptions.operands(arguments)
	if len(operands) > 1 && gitConfigKeyVerbs[operands[0]] {
		operands = operands[1:]
	}
	// The key is the first operand; later ones are the value being set.
	return len(operands) > 0 && isHooksPathOverride(operands[0])
}

// managedGitLocation reports the WB-managed checkout — canonical clone or
// linked worktree, nested or not — that directory sits in, or false for
// anywhere else: a foreign checkout, an unresolved directory, or a location
// this guard cannot classify. A hook bypass is refused in any of them.
func managedGitLocation(directory, projectsRoot string) (Location, bool) {
	if directory == "" {
		return Location{}, false
	}
	location := Classify(projectsRoot, directory)
	if location.Kind == KindCanonical || location.Kind == KindLinked {
		return location, true
	}
	return Location{}, false
}

// hookBypassRefusal writes the message for a construct that disables Git's
// own managed hooks. It is deliberately distinct from the canonical-clone
// wording: the construct is refused everywhere WB manages, not because the
// location must "stay clean" but because the hook it disables is the safety
// signal itself (see work-preservation-is-never-grounds-to-bypass-a-hook).
func hookBypassRefusal(location Location, invocation gitInvocation) string {
	root := location.Root
	if root == "" {
		root = "this checkout"
	}
	var message strings.Builder
	fmt.Fprintf(&message, "git %s disables this checkout's managed hooks.\n", invocation.Subcommand)
	fmt.Fprintf(&message, "Refused in: %s\n\n", root)
	message.WriteString("rule: hooks-are-never-bypassed\n")
	message.WriteString("(lesson work-preservation-is-never-grounds-to-bypass-a-hook)\n\n")
	message.WriteString("A red hook is informational output about real risk, never an obstacle. Work\n")
	message.WriteString("already committed in a WB worktree survives agent and session death on its\n")
	message.WriteString("own — a push only protects against losing the machine — so \"preserve this\"\n")
	message.WriteString("is never a reason to disable the hook that is telling you something is wrong.\n\n")
	message.WriteString("Remedy: fix the failure the hook reported and run the same command again without the bypass,\n")
	message.WriteString("or escalate.\n")
	if location.Kind == KindCanonical {
		message.WriteString("To save uncommitted work of this canonical clone on a pushed branch, run:\n")
		message.WriteString("  wb worktree rescue " + shellQuote(location.Root) + " --apply --push\n")
	}
	return message.String()
}

// parseGitGlobals consumes Git's own options — the ones that come before the
// subcommand — so `git -C dir -c key=value checkout` is read as a checkout in
// dir and not as an unrecognised command.
func parseGitGlobals(arguments []string, workingDirectory string) gitInvocation {
	invocation := gitInvocation{Directory: workingDirectory}
	index := 0
	for index < len(arguments) {
		argument := arguments[index]
		switch {
		case argument == "-C":
			if index+1 < len(arguments) {
				if resolved, ok := resolveAgainst(invocation.Directory, arguments[index+1]); ok {
					invocation.Directory = resolved
				} else {
					invocation.Directory = ""
				}
			}
			index += 2
		case argument == "-c":
			if index+1 < len(arguments) && isHooksPathOverride(arguments[index+1]) {
				invocation.HooksPathOverride = true
			}
			index += 2
		case strings.HasPrefix(argument, "-c") && len(argument) > 2:
			if isHooksPathOverride(argument[2:]) {
				invocation.HooksPathOverride = true
			}
			index++
		case strings.HasPrefix(argument, "--work-tree="):
			invocation.WorkTree = strings.TrimPrefix(argument, "--work-tree=")
			index++
		case strings.HasPrefix(argument, "--git-dir="):
			invocation.GitDir = strings.TrimPrefix(argument, "--git-dir=")
			index++
		case argument == "--work-tree" && index+1 < len(arguments):
			invocation.WorkTree = arguments[index+1]
			index += 2
		case argument == "--git-dir" && index+1 < len(arguments):
			invocation.GitDir = arguments[index+1]
			index += 2
		case argument == "--exec-path", argument == "--namespace":
			index += 2
		case strings.HasPrefix(argument, "-"):
			index++
		default:
			invocation.Subcommand = argument
			invocation.Arguments = arguments[index+1:]
			return invocation
		}
	}
	return invocation
}

// gitEnvironmentOptions spells the GIT_WORK_TREE and GIT_DIR assignments of a
// call as the options they stand for. An option on the call itself comes later
// and wins, as it does for Git.
func gitEnvironmentOptions(assignments []string) []string {
	var options []string
	for _, assignment := range assignments {
		switch name, value := splitAssignment(assignment); name {
		case "GIT_WORK_TREE":
			options = append(options, "--work-tree="+value)
		case "GIT_DIR":
			options = append(options, "--git-dir="+value)
		}
	}
	return options
}

// isHooksPathOverride reports whether a `-c` value disables managed hooks.
// Git treats the section and key of a configuration name case-insensitively.
func isHooksPathOverride(setting string) bool {
	name, _, found := strings.Cut(setting, "=")
	if !found {
		name = setting
	}
	return strings.EqualFold(strings.TrimSpace(name), "core.hooksPath")
}

// gitWriteSubcommands mutate the working tree, the index, or history. Every
// one of them leaves a canonical clone in a state WB's own guard already
// refuses; refusing them here simply moves the refusal ahead of the damage.
var gitWriteSubcommands = map[string]bool{
	"add": true, "am": true, "cherry-pick": true, "commit": true,
	"mv": true, "rebase": true, "reset": true, "restore": true,
	"revert": true, "rm": true, "sparse-checkout": true, "stage": true,
	"update-index": true, "filter-branch": true, "citool": true,
}

// gitDryRunSubcommands are the write subcommands that have a dry run.
var gitDryRunSubcommands = setOf("add", "commit", "mv", "rm", "stage")

// gitWriteOnlyReports reports whether a write subcommand was asked only to
// print: its help, a dry run, or the current sparse-checkout patterns.
func gitWriteOnlyReports(subcommand string, arguments []string) bool {
	if len(arguments) == 0 {
		return false
	}
	switch {
	case arguments[0] == "--help", len(arguments) == 1 && arguments[0] == "-h":
		return true
	case subcommand == "sparse-checkout":
		return arguments[0] == "list" || arguments[0] == "check-rules"
	}
	return gitDryRunSubcommands[subcommand] && gitWriteOnlyPrints(subcommand, arguments)
}

// gitCheckoutOptions are the value-taking options of `git checkout`.
var gitCheckoutOptions = optionSpec{
	shortValues: "bBU",
	longValues:  setOf("--orphan", "--conflict", "--pathspec-from-file", "--unified", "--inter-hunk-context"),
}

// checkoutRestoresFiles reports a `git checkout` without `--` that overwrites
// files, which gitSubcommandWrites cannot tell from its flags: a second operand
// is always a path (`git checkout HEAD README.md`), and a single one is when
// it names a file of the checkout and no local branch or tag. Git reads a word
// that is both as the branch or tag.
func checkoutRestoresFiles(invocation gitInvocation) bool {
	if invocation.Subcommand != "checkout" {
		return false
	}
	operands := gitCheckoutOptions.operands(invocation.Arguments)
	if strings.ContainsAny(strings.Join(operands, " "), "$`") {
		// A variable can hold a flag, or nothing at all.
		return false
	}
	if len(operands) != 1 {
		return len(operands) > 1
	}
	path, _ := resolveAgainst(invocation.workTree(), operands[0])
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	clone, _, _ := enclosingCheckout(invocation.gitCheckout())
	return !hasRef(clone, "refs/heads/"+operands[0]) && !hasRef(clone, "refs/tags/"+operands[0])
}

// gitSubcommandWrites decides one Git subcommand, including the flag-dependent
// cases.
func gitSubcommandWrites(subcommand string, arguments []string) bool {
	if gitWriteOnlyReports(subcommand, arguments) {
		return false
	}
	if gitWriteSubcommands[subcommand] {
		return true
	}
	switch subcommand {
	case "read-tree":
		// Without -u it changes only an index, often a private one.
		return containsShortFlag(arguments, 'u') && !containsShortFlag(arguments, 'n') && !containsWord(arguments, "--dry-run")
	case "checkout-index":
		// --prefix exports the files to another directory.
		return !strings.Contains(" "+strings.Join(arguments, " "), " --prefix=")
	case "apply":
		// `git apply --check` and the reporting flags only inspect a patch.
		return !containsAny(arguments, "--check", "--stat", "--numstat", "--summary")
	case "clean":
		return !containsShortFlag(arguments, 'n') && !containsWord(arguments, "--dry-run")
	case "stash":
		if len(arguments) > 0 && (arguments[0] == "list" || arguments[0] == "show") {
			return false
		}
		return true
	case "checkout":
		// A bare `git checkout <branch>` is left alone: it is ambiguous with
		// the recovery a stale canonical clone needs, and the post-checkout
		// hook already reports it. A pathspec checkout is the construct that
		// destroys uncommitted work, and `-b` is how a canonical clone leaves
		// its base branch.
		if containsWord(arguments, "--") {
			return true
		}
		if gitCheckoutOptions.has(arguments, setOf("--force", "--patch", "--ours", "--theirs", "--pathspec-from-file"), "bBfp") {
			return true
		}
		return containsAny(arguments, ".", "*", "./")
	case "switch":
		return optionSpec{}.has(arguments, setOf("--create", "--force-create", "--force", "--discard-changes"), "cCf")
	case "merge":
		// Fetch and fast-forward is precisely what a canonical clone is for.
		// Anything that can create a commit or leave conflict markers is not.
		return !containsAny(arguments, "--ff-only", "--abort", "--continue", "--quit")
	case "pull":
		return !containsAny(arguments, "--ff-only")
	case "bisect":
		return len(arguments) > 0 && arguments[0] != "log" && arguments[0] != "view"
	}
	return false
}

// containsShortFlag reports whether a short option letter appears, including
// inside a bundle: `git clean -nd` is a dry run just as much as `git clean -n`.
func containsShortFlag(words []string, letter byte) bool {
	for _, word := range words {
		if len(word) < 2 || word[0] != '-' || word[1] == '-' {
			continue
		}
		if strings.IndexByte(word[1:], letter) >= 0 {
			return true
		}
	}
	return false
}

func containsAny(words []string, targets ...string) bool {
	for _, word := range words {
		for _, target := range targets {
			if word == target {
				return true
			}
		}
	}
	return false
}

// gitCommand is parseGitGlobals for a policy that must also see git's own
// option words, which come before the subcommand. printsOnly reports that
// they ask git only for its help or version (`git --help push`, `git -h add`,
// `git --version`), which runs no subcommand at all.
func gitCommand(arguments []string) (invocation gitInvocation, globals []string, printsOnly bool) {
	invocation = parseGitGlobals(arguments, "")
	if invocation.Subcommand == "" {
		return invocation, nil, false
	}
	globals = arguments[:len(arguments)-len(invocation.Arguments)-1]
	for index := 0; index < len(globals); index++ {
		switch globals[index] {
		case "-C", "-c", "--exec-path", "--namespace", "--work-tree", "--git-dir":
			index++
		case "--help", "-h", "--version", "-v":
			printsOnly = true
		}
	}
	return invocation, globals, printsOnly
}

// optionSpec names the options of one command that take a value, so a walk
// over its arguments never reads a value as an option of its own.
type optionSpec struct {
	// shortValues are the letters whose value is the rest of their cluster,
	// or the next word when they end it.
	shortValues string
	// shortAttached are the letters whose optional value is only ever the rest
	// of their cluster (`-uno`), never the next word.
	shortAttached string
	// longValues take the next word as their value when written without "=".
	longValues map[string]bool
}

// operands are the words of arguments that are neither an option nor an
// option's value. Every word after "--" is one.
func (spec optionSpec) operands(arguments []string) []string {
	var operands []string
	for index := 0; index < len(arguments); index++ {
		word := arguments[index]
		switch {
		case word == "--":
			return append(operands, arguments[index+1:]...)
		case strings.HasPrefix(word, "--"):
			if spec.longValues[word] {
				index++
			}
		case strings.HasPrefix(word, "-") && len(word) > 1:
			if clusterTakesNextWord(word[1:], spec.shortValues) {
				index++
			}
		default:
			operands = append(operands, word)
		}
	}
	return operands
}

// has reports whether arguments carry, as an option, one of longs or one of
// the short letters in shorts. The walk stops at "--", after which every word
// is an operand, steps over the value of a long option in longValues, and
// reads a short cluster only up to its first value letter: `-ono-ci` is -o
// with the value "no-ci", not -n, and `-m -h` is a message of "-h".
func (spec optionSpec) has(arguments []string, longs map[string]bool, shorts string) bool {
	for index := 0; index < len(arguments); index++ {
		word := arguments[index]
		switch {
		case word == "--":
			return false
		case strings.HasPrefix(word, "--"):
			name, _, attached := strings.Cut(word, "=")
			if longs[name] {
				return true
			}
			if !attached && spec.longValues[name] {
				index++
			}
		case strings.HasPrefix(word, "-") && len(word) > 1:
			for position, letter := range word[1:] {
				if strings.ContainsRune(shorts, letter) {
					return true
				}
				if strings.ContainsRune(spec.shortAttached, letter) {
					break
				}
				if strings.ContainsRune(spec.shortValues, letter) {
					if position == len(word)-2 {
						index++
					}
					break
				}
			}
		}
	}
	return false
}

// gitWriteOptions are the value-taking options of the git writes the
// policies watch (git add, rm, commit, merge, pull and push --help, git 2.43).
var gitWriteOptions = map[string]optionSpec{
	"add":   {longValues: setOf("--chmod", "--pathspec-from-file")},
	"stage": {longValues: setOf("--chmod", "--pathspec-from-file")},
	"rm":    {longValues: setOf("--pathspec-from-file")},
	"commit": {shortValues: "mFcCt", shortAttached: "uS", longValues: setOf("--message", "--file", "--reuse-message", "--reedit-message",
		"--template", "--author", "--date", "--cleanup", "--fixup", "--squash", "--trailer", "--pathspec-from-file")},
	"merge": {shortValues: "mFsX", shortAttached: "S", longValues: setOf("--message", "--file", "--strategy",
		"--strategy-option", "--into-name", "--cleanup")},
	"pull": {shortValues: "sXjo", shortAttached: "rS", longValues: setOf("--strategy", "--strategy-option", "--cleanup",
		"--jobs", "--depth", "--deepen", "--shallow-since", "--shallow-exclude", "--upload-pack", "--server-option",
		"--refmap", "--negotiation-tip")},
	"push": {shortValues: "o", longValues: setOf("--push-option", "--repo", "--receive-pack", "--exec")},
}

// printOnlyOptions are the options that make add, commit or push print
// instead of write: help, and a dry run.
var printOnlyOptions = setOf("--help", "--dry-run")

// gitWriteOnlyPrints reports whether `git <subcommand> <arguments>` only asks
// for help or a dry run. -n is a dry run for add, mv, rm and push; for commit it is
// --no-verify, which the hook-bypass policy refuses on its own.
func gitWriteOnlyPrints(subcommand string, arguments []string) bool {
	shorts := "hn"
	if subcommand == "commit" {
		shorts = "h"
	}
	return gitWriteOptions[subcommand].has(arguments, printOnlyOptions, shorts)
}
