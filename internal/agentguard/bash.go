package agentguard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// finding is one reason a tool call was refused.
type finding struct {
	// Location is the canonical clone the call would have written into.
	Location Location
	// Detail names the specific construct that was recognised, in the words
	// an agent should read back — "git reset", "shell redirection", and so on.
	Detail string
	// GovernedCommand is the validation command an agent must submit through
	// `wb run --` so WB can measure, coalesce, and schedule it. It is set only
	// inside a managed worktree; ordinary human shells and foreign checkouts
	// remain outside this agent-hook policy.
	GovernedCommand []string
	// GovernedPrefix are the words in front of GovernedCommand that shape how it
	// runs: its environment and wrappers such as nice, without a time limit.
	GovernedPrefix []string
	// GovernedOffset is where GovernedCommand starts in the inspected command
	// line, so where `wb run -- ` goes. It is negative when that place cannot be
	// named, as in a -c payload that is put together from several quotes.
	GovernedOffset int
	// TimeLimit is the byte range of the timeout wrapper in front of
	// GovernedCommand, empty when there is none.
	TimeLimit [2]int
	// TimeLimited reports that GovernedCommand runs under a timeout.
	TimeLimited bool
	// Suggestion is the caller's whole command line with every governed
	// command sent through `wb run --`, empty when it is too long to repeat.
	Suggestion string
	// FastForward is what to do instead of a refused pull or merge.
	FastForward string
	// Message, when set, is the complete refusal text and bypasses every
	// other field's wording in refusal(). Policies that are not about a
	// canonical-clone write (hook bypass,
	// auto-tagging, a literal report path, a claimed repository) set this
	// instead of relying on the canonical-clone phrasing built from Location.
	Message string
}

// inspectBash reports whether a Bash command would write inside a canonical
// clone, or nil when it would not, when it cannot be told, or when the write
// lands anywhere else.
//
// # Detection strategy, and what it deliberately misses
//
// There is no general shell parser here and there must not be one. The scanner
// recognises a fixed set of high-frequency, unambiguous write constructs, and
// treats everything else as an allow:
//
//   - Git subcommands that mutate the working tree, index, or history.
//   - Output redirections (>, >>) whose target lands in a canonical clone.
//   - In-place editors: sed -i, perl -i, ruby -i.
//   - File mutators: rm, mv, cp, touch, mkdir, tee, patch, chmod, and friends,
//     when an argument resolves inside a canonical clone.
//   - Generators known to write into their working directory: specscore write
//     verbs, go mod tidy / go generate, gofmt -w, package-manager installs,
//     formatter --write / --fix runs.
//
// Every recogniser sees the program through two layers. stripCommandPrefixes
// reads past leading assignments, the shell keywords, and the wrapper programs
// named in transparentCommandPrefixes together with their own options.
// shellDashCPayloads reads the -c payload of bash, sh, zsh, dash and ksh. The
// body of a $( ) or backtick substitution is read as a command line of its own.
//
// Known blind spots, all of which fail open:
//
//   - An interpreter given an inline script (python3 -c, python3 - <<EOF,
//     node -e, a shell function) that writes files. The heredoc body is
//     skipped on purpose so it is never misread as shell, which also means
//     its contents are never inspected.
//   - A command the shell builds or reads at run time. That covers eval, a
//     here-string fed to a shell (bash <<< '...'), a script file (./land.sh,
//     bash script.sh), a command substitution's output used as a command
//     word, ANSI-C quoting ($'...') and env -S's split string.
//   - A wrapper program that is not in transparentCommandPrefixes (ssh, watch,
//     arch, script, ...), and an interpreter that is not in shellInterpreters
//     (fish, csh).
//   - A working directory established through a variable (cd "$REPO"), a
//     command substitution, or a shell function. The scanner does not expand,
//     so it marks the working directory unknown and allows what follows.
//   - Any binary not on the recognised list, including one that writes.
//   - A relative path whose base directory could not be resolved.
//
// The bias is deliberate. A guard that blocks legitimate work is a guard
// agents learn to route around, and a routed-around guard protects nothing.
func inspectBash(command, sessionCwd, projectsRoot string) *finding {
	workingDirectory := ""
	if absolute, ok := absolutePath(sessionCwd); ok {
		workingDirectory = absolute
	}
	return inspectBashDepth(command, workingDirectory, projectsRoot, 0, false, false)
}

// inspectBashDenyOnly scans command for every WB deny policy while ignoring
// any governed-validation match, so a real deny anywhere on the line is
// never hidden behind a governed command earlier in it.
//
// wb#645's review (Blocker 2) found `go test ./... && gh pr merge 5 --merge`
// allowed: inspectBash stops at the first governed-validation segment and
// hands the whole line to the rewrite, so the gh pr merge chained after it —
// and any other real deny later on the line — was never reached. This scan
// runs first and, if it finds anything, deny wins outright: inspectBashCall
// never even considers a rewrite. It also carries the masked-exit-status
// policy (pipeline.go) and the unpinned-git-write policy (pinned.go), which
// need the whole command line at once.
func inspectBashDenyOnly(command, sessionCwd, projectsRoot string) *finding {
	workingDirectory := ""
	if absolute, ok := absolutePath(sessionCwd); ok {
		workingDirectory = absolute
	}
	if result := inspectBashDepth(command, workingDirectory, projectsRoot, 0, false, true); result != nil {
		return result
	}
	if result := inspectMaskedPipelines(command); result != nil {
		return result
	}
	return inspectUnpinnedGitWrites(command, workingDirectory, projectsRoot)
}

// programName is the name every recogniser is keyed by: the last path
// element of the command word, lower-cased. macOS resolves a command through
// a case-insensitive file system, so `Gh pr merge 1` and `GH pr merge 1`
// run gh there exactly as `gh` does (confirmed against the real binary,
// wb#500 fifth review, S1). On a case-sensitive system the odd spelling
// simply fails to run, so lower-casing can only ever refuse a call that
// would not have merged anyway.
func programName(word string) string {
	return strings.ToLower(filepath.Base(word))
}

// maxShellUnwrapDepth bounds how many shell -c payloads this scanner recurses
// into (see shellInterpreters below). A real invocation is unwrapped once or
// twice. The bound exists only to guarantee termination against a
// pathological or adversarial chain, and hitting it fails open exactly like
// every other construct this scanner cannot model. See inspectBash's "known
// blind spots".
const maxShellUnwrapDepth = 8

// inspectBashDepth is inspectBash's recursive engine. depth counts how many
// -c payloads have already been unwrapped to reach command, so recursion into
// a nested `bash -c "bash -c '...'"` terminates. governed is true when command
// is a payload that `wb run --` runs, so the governed-validation gate never
// sends back to wb run what wb run is already running. ignoreGoverned, set
// only by inspectBashDenyOnly, skips the governed-validation match entirely
// so scanning continues past it to any real deny later on the line
// (wb#645 review Blocker 2, "deny wins").
func inspectBashDepth(command, workingDirectory, projectsRoot string, depth int, governed, ignoreGoverned bool) *finding {
	segments, starts := locateSegments(command)
	var open []openScope[string]
	shellDirectory := workingDirectory
	for index, current := range segments {
		// Leaving a subshell or a $( ) drops a cd made inside it.
		open, shellDirectory = syncScopes(open, current.Scope, shellDirectory)
		workingDirectory := shellDirectory
		if result := inspectRedirects(current, workingDirectory, projectsRoot); result != nil {
			return result
		}
		// The reader keeps a double-quoted or backtick substitution inside its
		// word, so its commands are read here, from where this command runs.
		// Heavy validation in one is left alone. `$(( ))` is arithmetic.
		for _, body := range current.Substitutions {
			if depth >= maxShellUnwrapDepth || strings.HasPrefix(body, "(") {
				continue
			}
			if result := inspectBashDepth(body, workingDirectory, projectsRoot, depth+1, governed, true); result != nil {
				return result
			}
		}
		stripped := stripCommandPrefixes(current.Words)
		words := stripped.Words
		if len(words) == 0 {
			continue
		}
		prefixLength := len(current.Words) - len(words)
		segmentGoverned := governed || stripped.Governed
		name := programName(words[0])
		if name == "cd" || name == "pushd" {
			// A command in front of a pipe and a backgrounded one run in a child
			// shell. zsh runs the last command of a pipe in this shell and bash
			// does not; the cd counts there, because which one runs is not known.
			if !current.Piped && !current.Background {
				shellDirectory = applyChangeDirectory(workingDirectory, words[1:])
			}
			continue
		}
		// `env -C <dir>` and `sudo -D <dir>` move only the command they run.
		for _, directory := range stripped.Directories {
			workingDirectory = namedDirectory(workingDirectory, directory)
		}
		// wb#500 review (Blocker 2): a `bash -c "gh pr merge 123"` payload
		// read as one opaque quoted word, so nothing inside it was ever
		// inspected. Recurse into the payload with the same inspector, so a
		// shape refused directly is refused the same way when wrapped,
		// including when the payload chains or nests another -c. The final
		// review (S2) showed the payload is not simply the word after -c; see
		// shellDashCPayloads.
		if readings, ok := shellInterpreters[name]; ok && depth < maxShellUnwrapDepth {
			if payloads := shellDashCPayloads(words, readings); len(payloads) > 0 {
				for _, payload := range payloads {
					if result := inspectBashDepth(payload, workingDirectory, projectsRoot, depth+1, segmentGoverned, ignoreGoverned); result != nil {
						if len(result.GovernedCommand) > 0 {
							payloadStart := starts[index][slices.Index(current.Words, payload)]
							result.liftFromPayload(command, payloadStart, payload, stripped, starts[index])
						}
						return result
					}
				}
				continue
			}
		}
		// wb#493: a read-only `--help`/`-h`/`help` invocation of an otherwise
		// guarded tool was refused the same as the write it was only asking
		// about — `specscore feature change-status --help` named a write verb
		// in its arguments and the verb scan does not know where in the
		// invocation that verb sits. requestsHelp recognises a shape that
		// differs by tool — specscore's own trailing --help/-h or `help`
		// subcommand always prints help no matter how many subcommand words
		// precede it, but go/npm/pnpm/yarn/bun get only their bare top-level
		// `--help`/`-h`/`help`, because a subcommand in front of --help/-h on
		// those five can run a script or program for real instead of printing
		// help — see requestsHelp's own doc for the real-binary findings that
		// forced the split. So skipping every write check for a recognised
		// shape never hides a real write. Any other flag mixed onto the line,
		// including one positioned to swallow --help/-h as its own value, is
		// inspected normally instead of bypassed; see requestsHelp's own doc.
		// The set is deliberately narrow — see helpBypassTools's own doc — so
		// this can never again turn into the wb#500 review's Blocker 1 (`rm -rf
		// <canonical-clone-file> -h`, `gh pr merge 123 --subject --help`), its
		// second-round Should-fix 1 (`specscore ... --caller --help --to
		// Approved`, `npm run build -- --help`), or its third-round finding
		// against the real binaries (`pnpm run build --help`, `bun run build
		// --help`, and `go run . --help` all actually ran instead of printing
		// help).
		if helpBypassTools[name] && requestsHelp(name, words) {
			continue
		}
		// `wb run -- <command>` is the gateway this gate sends heavy
		// validation to. The command it runs is still judged by every other
		// policy below (a gh pr merge, a canonical-clone write), but it is
		// never sent back to wb run.
		if !segmentGoverned && !ignoreGoverned && managedWorktree(workingDirectory) && isGovernedValidation(name, words) {
			return &finding{
				Detail:          strings.Join(words, " "),
				GovernedCommand: words,
				GovernedPrefix:  stripped.Prefix,
				GovernedOffset:  starts[index][prefixLength],
				TimeLimit:       stripped.timeLimitBytes(starts[index]),
				TimeLimited:     stripped.timeLimited(),
			}
		}
		if result := inspectCommand(name, words, current.Words, workingDirectory, projectsRoot); result != nil {
			return result
		}
	}
	return nil
}

// shellOptionReading is one way a shell reads the option words in front of
// its -c payload. The shells agree on everything shellDashCPayloads relies on
// and differ only in which options take a value.
type shellOptionReading struct {
	// attachedO makes -o take the rest of its own word as its value when any
	// remains (`-oerrexit`), and the next word only when nothing remains.
	// zsh and ksh read it that way. bash and dash give every o in a word the
	// next word, so `bash -oerrexit -c ...` spends "-c" as the option name
	// and fails.
	attachedO bool
	// valueO makes -O/+O take the next word: bash's shopt names, as in
	// `-O extglob`. On zsh, -O is the one-letter CORRECT_ALL flag and takes
	// nothing.
	valueO bool
	// longValues are the long options that take the next word: bash's
	// --rcfile and --init-file.
	longValues map[string]bool
}

var (
	bashOptionReading = shellOptionReading{valueO: true, longValues: map[string]bool{"--rcfile": true, "--init-file": true}}
	zshOptionReading  = shellOptionReading{attachedO: true}
)

// shellInterpreters names the shells whose -c payload this guard recurses
// into with the same inspector, and how each reads its option words.
//
// sh gets both readings because it is a different shell on different
// machines: bash on macOS by default, zsh when /private/var/select/sh points
// there, dash on Debian. Inspecting a payload the actual sh would not run
// only ever refuses a call that fails anyway. dash reads -o the way bash
// does and rejects -O, so the bash reading covers it. See inspectBashDepth's
// wb#500 comment.
var shellInterpreters = map[string][]shellOptionReading{
	"bash": {bashOptionReading},
	"dash": {bashOptionReading},
	"sh":   {bashOptionReading, zshOptionReading},
	"zsh":  {zshOptionReading},
	"ksh":  {zshOptionReading},
}

// shellDashCPayloads reports every word that one of readings would run as the
// command string of a shell's -c flag. It returns none when the shell has no
// -c payload.
//
// The payload is not "the word after -c" (wb#500 final review, S2). The shell
// reads option words until the first word that is not one, and that word is
// the payload. Every shape below ran a marker payload on the real bash 3.2,
// sh, zsh 5.9, dash and ksh on macOS:
//
//   - -c anywhere among the option words, alone or inside a cluster (-lc, -ec,
//     -xc, -ceo pipefail), and +c as well.
//   - Option words after -c: -e, -x, +x, -o pipefail, +o errexit, and on bash
//     -O extglob.
//   - -- and a lone - end the option words, so the word after them is the
//     payload.
//
// Each o in a cluster takes a value; see shellOptionReading. Words after the
// payload become $0, $1, ... and never run. A word before -c that is not an
// option is a script file, so there is no payload: `bash script.sh -c x` runs
// script.sh.
func shellDashCPayloads(words []string, readings []shellOptionReading) []string {
	var payloads []string
	for _, reading := range readings {
		payload, ok := shellDashCPayload(words, reading)
		if ok && !containsWord(payloads, payload) {
			payloads = append(payloads, payload)
		}
	}
	return payloads
}

// shellDashCPayload is shellDashCPayloads for one reading.
func shellDashCPayload(words []string, reading shellOptionReading) (string, bool) {
	sawC := false
	for index := 1; index < len(words); index++ {
		word := words[index]
		switch {
		case word == "--" || word == "-":
			if sawC && index+1 < len(words) {
				return words[index+1], true
			}
			return "", false
		case strings.HasPrefix(word, "--"):
			if reading.longValues[word] {
				index++
			}
		case strings.HasPrefix(word, "-") || strings.HasPrefix(word, "+"):
			letters := word[1:]
		cluster:
			for position := 0; position < len(letters); position++ {
				switch letters[position] {
				case 'c':
					sawC = true
				case 'o':
					if reading.attachedO && position+1 < len(letters) {
						break cluster
					}
					index++
				case 'O':
					if reading.valueO {
						index++
					}
				}
			}
		default:
			if sawC {
				return word, true
			}
			return "", false
		}
	}
	return "", false
}

// managedWorktree reports whether directory is enclosed by a WB worktree
// manifest. This is intentionally a metadata-only walk: the PreToolUse hook
// runs before every agent command, so spawning Git or parsing the full manifest
// here would tax the entire fleet. An absent or unreadable marker fails open.
func managedWorktree(directory string) bool {
	if directory == "" {
		return false
	}
	current, ok := absolutePath(directory)
	if !ok {
		return false
	}
	for range maxAncestorWalk {
		info, err := os.Stat(filepath.Join(current, ".wb", "local", "manifest.yaml"))
		if err == nil && !info.IsDir() {
			return true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false
		}
		current = parent
	}
	return false
}

var validationScript = regexp.MustCompile(`^(test|build|lint|e2e|coverage)(:|$)`)

// isGovernedValidation names CPU-heavy validation that agents must submit
// through `wb run --`. Fast formatters stay direct and close to edits.
func isGovernedValidation(name string, words []string) bool {
	name = filepath.Base(name)
	switch name {
	case "go":
		verb, _, _ := goInvocation(words[1:])
		return !goReadVerbs[verb] && containsAnyWord(words[1:], "test", "vet", "build")
	case "golangci-lint", "staticcheck", "pytest", "vitest", "jest", "mocha":
		return !validationToolOnlyPrints(name, words[1:])
	case "nx":
		return !readsOnly(words[1:]) && containsAnyWord(words[1:], "test", "build", "lint", "e2e", "run-many", "affected")
	case "npm", "pnpm", "yarn", "bun":
		return packageManagerValidation(words[1:])
	case "npx":
		nested := firstNonFlag(words[1:])
		if len(nested) == 0 {
			return false
		}
		return isGovernedValidation(filepath.Base(nested[0]), nested)
	case "cargo":
		return !readsOnly(words[1:]) && containsAnyWord(words[1:], "test", "build", "check", "clippy")
	}
	return false
}

// goInvocation reads the arguments of the go command: its verb, the words after
// the verb, and the directory a -C names, in front of the verb or right after
// it.
func goInvocation(arguments []string) (verb string, rest []string, directory string) {
	directory, arguments = goChangeDirectory(arguments)
	if len(arguments) == 0 {
		return "", nil, directory
	}
	after, rest := goChangeDirectory(arguments[1:])
	if after != "" {
		directory = after
	}
	return arguments[0], rest, directory
}

// goChangeDirectory reads a -C at the start of arguments, if there is one. Go
// accepts it only there.
func goChangeDirectory(arguments []string) (directory string, rest []string) {
	if len(arguments) > 1 && arguments[0] == "-C" {
		return arguments[1], arguments[2:]
	}
	if len(arguments) > 0 && strings.HasPrefix(arguments[0], "-C=") {
		return strings.TrimPrefix(arguments[0], "-C="), arguments[1:]
	}
	return "", arguments
}

var (
	versionOrHelpFlags = setOf("-h", "-V", "-version", "--version", "--help")
	golangciReadVerbs  = setOf("version", "help", "linters", "formatters", "config", "cache", "completion")
	readOnlyVerbs      = setOf("help", "list", "report", "show", "tree")
)

// validationToolOnlyPrints reports whether a linter or test runner was asked
// for its version, its help or its settings, which is no heavy work. The first
// argument decides, because a later flag can be another option's value.
func validationToolOnlyPrints(name string, arguments []string) bool {
	if len(arguments) == 0 {
		return false
	}
	return versionOrHelpFlags[arguments[0]] ||
		name == "golangci-lint" && (golangciReadVerbs[arguments[0]] || cobraStyleHelp(arguments))
}

// readsOnly reports whether the first argument is a verb of nx or cargo that
// prints and runs no target: `nx show project build`.
func readsOnly(arguments []string) bool {
	return len(arguments) > 0 && readOnlyVerbs[arguments[0]]
}

func packageManagerValidation(arguments []string) bool {
	words := firstNonFlag(arguments)
	if len(words) == 0 {
		return false
	}
	if validationScript.MatchString(words[0]) {
		return true
	}
	switch words[0] {
	case "run":
		return len(words) > 1 && validationScript.MatchString(words[1])
	case "exec", "dlx":
		return len(words) > 1 && isGovernedValidation(filepath.Base(words[1]), words[1:])
	}
	return false
}

// helpBypassTools names the tools wb#493 exists for. Each treats
// --help/-h/help as terminal when requestsHelp recognises the invocation's
// shape as a genuine help request for that specific tool (see requestsHelp)
// — it prints help and does nothing else — so skipping their write-verb
// check for that shape never hides a real write.
//
// The set is deliberately narrow and must stay that way:
//
//   - It must never include a file mutator (rm, mv, cp, chmod, chown, rsync,
//     ...): -h means something else entirely on several of them (rsync's
//     human-readable sizes; BSD chmod/chown/cp's "operate on the symlink
//     itself"), so treating it as a help request there silently turns off
//     the canonical-clone guard for an ordinary, unrelated flag.
//   - It must never include gh: `gh pr merge`'s own -h/--help recognition
//     lives in gh.go's ghRequestsHelp, because a value-taking flag positioned
//     just before it (`gh pr merge 123 --subject --help`) makes --help the
//     VALUE of --subject, not a help request — pflag hands a value-taking
//     flag the very next token unconditionally, so that call really does
//     merge with the literal subject text "--help". A blind "--help anywhere"
//     scan, applied ahead of gh's own guard the way it once was, let that
//     merge through unrefused (wb#500 review, Blocker 1).
var helpBypassTools = map[string]bool{
	"specscore": true, "go": true,
	"npm": true, "pnpm": true, "yarn": true, "bun": true,
}

// requestsHelp reports whether a command's own words are shaped as a genuine
// help request, never merely whether --help/-h/help appears somewhere on the
// line. Which shape it trusts depends on name, because a subcommand
// positioned in front of --help/-h is safe on some of these tools and not on
// others:
//
//   - specscore is cobra-based: its own trailing --help/-h always prints help
//     no matter how many subcommand words precede it, and its own `help`
//     subcommand always prints help no matter what subcommand words follow
//     it. cobraStyleHelp recognises both shapes.
//   - go, npm, pnpm, and yarn and bun are NOT safe with a subcommand in front
//     of --help/-h: each has at least one subcommand that passes positional
//     arguments straight through to a script or program instead of stopping
//     at its own flag parser, so "<tool> <subcommand...> --help" can run
//     that script or program for real instead of printing help. Confirmed
//     against the real binaries (wb#500 third review): `pnpm run build
//     --help` and `bun run build --help` ran the build script; `go run .
//     --help` ran the program. pnpm, yarn, and bun also run a package.json
//     script when invoked WITHOUT "run" at all (`pnpm build --help` runs the
//     "build" script exactly like `pnpm run build --help` does), so no
//     denylist of pass-through verbs is safe for them either — the only
//     shape trusted for these five tools is the bare top-level invocation:
//     bareStyleHelp recognises only "<tool> --help"/"<tool> -h" with nothing
//     else after the program name, and "<tool> help" followed by zero or
//     more non-flag words.
//
// Either shape falls through to normal inspection — never bypassed — on any
// other flag mixed onto the line, --help/-h not the very last word (bare
// shape) or not the only trailing word (cobra shape), more than one
// --help/-h, or a `--` argument separator anywhere. This is deliberately
// conservative rather than value-flag aware per tool (contrast gh.go's
// ghPrMergeValueFlags, built for the one command this guard already knows
// every value-taking flag of): a flag positioned just before --help/-h can
// swallow it as that flag's own value instead of a genuine help request —
// pflag hands a value-taking flag the next token unconditionally, so
// `specscore feature change-status <id> --caller --help --to Approved`
// really calls change-status with --caller="--help", it does not print help
// (wb#500 second review, Should-fix 1) — and a `--` separator hands
// everything after it to the program being invoked, not to the wrapper, so
// `npm run build -- --help` really runs the build script with --help as ITS
// argument; npm never sees a help request at all (same review).
//
// See wb#493 and wb#500's second and third reviews. Callers must gate this
// on helpBypassTools first — see its doc for why.
func requestsHelp(name string, words []string) bool {
	arguments := words[1:]
	if name == "specscore" {
		return cobraStyleHelp(arguments)
	}
	return bareStyleHelp(arguments)
}

// cobraStyleHelp recognises the two help shapes safe for a cobra-based CLI —
// currently only specscore, see requestsHelp's own doc for why the other
// helpBypassTools tools get bareStyleHelp instead:
//
//   - Zero or more subcommand words, none of them starting with "-", followed
//     by exactly one final --help or -h with nothing after it. `specscore
//     feature change-status --help`.
//   - The literal word "help" first, with no word anywhere after it starting
//     with "-". `specscore help feature change-status`.
func cobraStyleHelp(arguments []string) bool {
	if len(arguments) == 0 {
		return false
	}
	if arguments[0] == "help" {
		return noWordStartsWithDash(arguments[1:])
	}
	last := len(arguments) - 1
	if arguments[last] != "--help" && arguments[last] != "-h" {
		return false
	}
	return noWordStartsWithDash(arguments[:last])
}

// bareStyleHelp recognises the two help shapes safe for go, npm, pnpm, yarn,
// and bun — see requestsHelp's own doc for the real-binary findings that
// forced this to be narrower than cobraStyleHelp:
//
//   - The bare program invocation with --help or -h and nothing else after
//     it: `go --help`, `pnpm -h`. A subcommand word in front of --help/-h is
//     never recognised here, unlike cobraStyleHelp.
//   - The literal word "help" first, with no word anywhere after it starting
//     with "-". `go help build`, `npm help install`.
func bareStyleHelp(arguments []string) bool {
	if len(arguments) == 0 {
		return false
	}
	if arguments[0] == "help" {
		return noWordStartsWithDash(arguments[1:])
	}
	return len(arguments) == 1 && (arguments[0] == "--help" || arguments[0] == "-h")
}

// noWordStartsWithDash reports whether none of words looks like a flag. Both
// help shapes use it to keep a stray flag anywhere in the trusted region from
// being waved through alongside a genuine --help/-h/help.
func noWordStartsWithDash(words []string) bool {
	for _, word := range words {
		if strings.HasPrefix(word, "-") {
			return false
		}
	}
	return true
}

func firstNonFlag(words []string) []string {
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		words = words[1:]
	}
	return words
}

func containsAnyWord(words []string, targets ...string) bool {
	for _, word := range words {
		for _, target := range targets {
			if word == target {
				return true
			}
		}
	}
	return false
}

// inspectRedirects refuses `... > <inside a canonical clone>`. This is the one
// construct that writes a file without naming a program that writes files, and
// `cat > file <<EOF` is how agents most often create one.
func inspectRedirects(current segment, workingDirectory, projectsRoot string) *finding {
	for _, target := range current.RedirectTargets {
		if target == "" || strings.HasPrefix(target, "/dev/") || isAllDigits(target) {
			continue
		}
		if location, ok := canonicalTarget(workingDirectory, target, projectsRoot); ok {
			return &finding{Location: location, Detail: "a shell redirection into " + target}
		}
	}
	return nil
}

// inspectCommand dispatches one simple command to whichever recogniser knows
// about it, and allows anything unrecognised. rawWords are the segment's
// words before stripCommandPrefixes removed any leading assignment or
// transparent prefix (sudo, env, ...). inspectGh needs them to read an inline
// WB_AGENTGUARD_ALLOW_GH_PR_MERGE="<reason>" on this exact call, the only
// place that override is honoured (see gh.go).
func inspectCommand(name string, words []string, rawWords []string, workingDirectory, projectsRoot string) *finding {
	switch name {
	case "git":
		options := gitEnvironmentOptions(stripCommandPrefixes(rawWords).Assignments)
		return inspectGit(append(options, words[1:]...), workingDirectory, projectsRoot)
	case "gh":
		override, _ := leadingAssignmentValue(rawWords, ghPrMergeOverrideEnv)
		return inspectGh(words, projectsRoot, override)
	case "wb":
		// WB is the remedy the refusal names, and the only tool authorised to
		// write into a canonical clone. Refusing it would make the guard's own
		// advice unfollowable.
		return nil
	case "sed", "gsed", "perl", "ruby":
		return inspectInPlaceEditor(name, words, workingDirectory, projectsRoot)
	case "specscore":
		return inspectGenerator(name, words, workingDirectory, projectsRoot, specscoreWriteVerbs, nil)
	case "go":
		return inspectGo(words, workingDirectory, projectsRoot)
	case "npm", "pnpm", "yarn", "bun":
		directory := packageManagerDirectory(name, words[1:], workingDirectory)
		if result := inspectGenerator(name, words, directory, projectsRoot, packageManagerWriteVerbs, installsFromLockfile); result != nil {
			return result
		}
		return inspectPackageRunner(words, directory, projectsRoot)
	case "npx", "bunx":
		return inspectPackageRunner(words, workingDirectory, projectsRoot)
	case "gcp", "gln", "ginstall":
		// Unlike cp, these were never refused for a source in the clone.
		return inspectFileMutator(name, copyDestination(words), workingDirectory, projectsRoot)
	case "golangci-lint":
		if golangciRewrites(words[1:]) {
			return inspectFormatter(name, []string{name, "--fix"}, workingDirectory, projectsRoot)
		}
		return nil
	case "find":
		return inspectFind(words, workingDirectory, projectsRoot, inspectCommand)
	}
	if formatters[name] {
		return inspectFormatter(name, words, workingDirectory, projectsRoot)
	}
	if fileMutators[name] {
		return inspectFileMutator(name, words, workingDirectory, projectsRoot)
	}
	return nil
}

// inspectGo refuses a go command that writes files into a canonical clone. A
// read verb stays a read whatever follows it (`go doc generate`). For every
// other verb a later word counts too, because `go run ./cmd/tool generate` runs
// a generator.
func inspectGo(words []string, workingDirectory, projectsRoot string) *finding {
	verb, rest, directory := goInvocation(words[1:])
	if directory != "" {
		workingDirectory = namedDirectory(workingDirectory, directory)
	}
	if verb == "mod" && len(rest) > 0 {
		verb, rest = "mod "+rest[0], rest[1:]
	}
	if goWriteVerbs[verb] {
		location, ok := canonicalWorkingDirectory(workingDirectory, projectsRoot)
		if !ok || goOnlyPrints(rest, goPrintOnlyFlags[verb]) {
			return nil
		}
		return &finding{Location: location, Detail: "go " + verb + " with the clone as the working directory"}
	}
	if verb != "run" && verb != "tool" {
		return nil
	}
	return inspectGenerator("go", words, workingDirectory, projectsRoot, goGeneratorVerbs, nil)
}

// goGeneratorVerbs are the words that say that a program run by `go run` or `go
// tool` writes files.
var goGeneratorVerbs = setOf("generate", "get", "work")

// namedDirectory is the directory a command moves to by an option, or
// workingDirectory when the option's value cannot be read (`-C "$DIR"`).
func namedDirectory(workingDirectory, value string) string {
	if resolved := applyChangeDirectory(workingDirectory, []string{value}); resolved != "" {
		return resolved
	}
	return workingDirectory
}

// packageManagerDirectoryFlags are the options by which each package manager
// names another working directory. The others ignore them.
var packageManagerDirectoryFlags = map[string]map[string]bool{
	"npm":  setOf("-C", "--prefix"),
	"pnpm": setOf("-C", "--dir"),
	"yarn": setOf("--cwd"),
	"bun":  setOf("--cwd"),
}

// packageManagerDirectory is the directory a package manager call works in. What
// stands behind -- belongs to a script.
func packageManagerDirectory(name string, arguments []string, workingDirectory string) string {
	for index, argument := range arguments {
		if argument == "--" {
			break
		}
		option, value, attached := strings.Cut(argument, "=")
		if !packageManagerDirectoryFlags[name][option] {
			continue
		}
		if !attached && index+1 < len(arguments) {
			value = arguments[index+1]
		}
		return namedDirectory(workingDirectory, value)
	}
	return workingDirectory
}

// installsFromLockfile reports `npm ci`. `npm run ci` runs a script.
func installsFromLockfile(words []string) bool {
	verb := firstNonFlag(words[1:])
	return len(verb) > 0 && verb[0] == "ci" && !containsAnyWord(verb, "--dry-run", "--help", "-h")
}

// formatters are the tools inspectFormatter judges.
var formatters = setOf("gofmt", "gofumpt", "goimports", "prettier", "eslint", "black", "ruff", "biome")

// inspectPackageRunner judges a formatter that npx, bunx, or a package manager's
// exec or dlx runs. Other tools were never refused behind a runner.
func inspectPackageRunner(words []string, workingDirectory, projectsRoot string) *finding {
	tool := firstNonFlag(words[1:])
	if name := programName(words[0]); name != "npx" && name != "bunx" {
		if len(tool) == 0 || tool[0] != "exec" && tool[0] != "dlx" {
			return nil
		}
		tool = firstNonFlag(tool[1:])
	}
	if len(tool) == 0 || !formatters[programName(tool[0])] || namesOnlyOtherFiles(tool[1:], projectsRoot) {
		return nil
	}
	return inspectFormatter(programName(tool[0]), tool, workingDirectory, projectsRoot)
}

// namesOnlyOtherFiles reports whether every word that is not a flag is an
// absolute path outside every canonical clone, and there is one.
func namesOnlyOtherFiles(arguments []string, projectsRoot string) bool {
	found := false
	for _, argument := range arguments {
		if strings.HasPrefix(argument, "-") {
			continue
		}
		if _, absolute := absolutePath(argument); !absolute {
			return false
		}
		if _, canonical := canonicalTarget("", argument, projectsRoot); canonical {
			return false
		}
		found = true
	}
	return found
}

// golangciRewrites reports `golangci-lint run --fix`, and `golangci-lint fmt`
// unless it only prints.
func golangciRewrites(arguments []string) bool {
	if containsAnyWord(arguments, "--help", "-h") {
		return false
	}
	if containsWord(arguments, "--fix") {
		return true
	}
	verb := firstNonFlag(arguments)
	return len(verb) > 0 && verb[0] == "fmt" && !containsAnyWord(arguments, "--diff", "-d", "--stdin")
}

// copyDestination is a copy command (cp, ln, install, rsync) reduced to the
// place it writes: the value of -t or --target-directory, or the last operand.
// With one operand that is the current directory.
func copyDestination(words []string) []string {
	var operands []string
	for index := 1; index < len(words); index++ {
		word := words[index]
		switch {
		case strings.HasPrefix(word, "--target-directory="):
			return []string{words[0], word}
		case (word == "-t" || word == "--target-directory") && index+1 < len(words):
			return []string{words[0], words[index+1]}
		case !strings.HasPrefix(word, "-"):
			operands = append(operands, word)
		}
	}
	if len(operands) < 2 {
		return []string{words[0], "."}
	}
	return []string{words[0], operands[len(operands)-1]}
}

var (
	// findOptions are the options find reads in front of its paths.
	findOptions = setOf("-H", "-L", "-P", "-E", "-X", "-d", "-s", "-x")
	// findOperands are the find predicates that take the next word.
	findOperands = setOf("-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename", "-lname", "-ilname",
		"-regex", "-iregex", "-regextype", "-type", "-xtype", "-size", "-perm", "-user", "-group", "-uid", "-gid",
		"-links", "-inum", "-samefile", "-anewer", "-cnewer", "-mtime", "-ctime", "-atime", "-Btime", "-mmin", "-cmin",
		"-amin", "-Bmin", "-used", "-maxdepth", "-mindepth", "-fstype", "-context", "-flags", "-xattrname", "-printf",
		"-fprint", "-fprint0", "-fls", "-files0-from")
	// findRunners are the find actions that run a command.
	findRunners = setOf("-exec", "-execdir", "-ok", "-okdir")
	// copyCommands read every operand but the last.
	copyCommands = setOf("cp", "ln", "install", "rsync")
)

// findCall is what a find command line does.
type findCall struct {
	Paths    []string
	Deletes  bool
	Commands []findCommand
}

// findCommand is one command that find runs, as written, with its {}.
type findCommand struct {
	Words []string
	// BesideFile is set when the command runs in the directory of the file.
	BesideFile bool
}

// parseFind reads the arguments of find once, from left to right. The operand of
// a predicate and the words of a command are never read as actions. A command
// without its end makes find fail, so it is left out.
func parseFind(arguments []string) findCall {
	index := 0
	for index < len(arguments) && findOptions[arguments[index]] {
		index++
	}
	start := index
	for index < len(arguments) && !strings.HasPrefix(arguments[index], "-") && arguments[index] != "(" && arguments[index] != "!" {
		index++
	}
	call := findCall{Paths: arguments[start:index]}
	for ; index < len(arguments); index++ {
		switch word := arguments[index]; {
		case word == "-delete":
			call.Deletes = true
		case word == "-fprintf":
			index += 2
		case findOperands[word] || strings.HasPrefix(word, "-newer"):
			index++
		case findRunners[word]:
			start := index + 1
			index = start
			for index < len(arguments) && !endsFindCommand(arguments[start:index], arguments[index]) {
				index++
			}
			if index > start && index < len(arguments) {
				call.Commands = append(call.Commands, findCommand{Words: arguments[start:index], BesideFile: strings.HasSuffix(word, "dir")})
			}
		}
	}
	return call
}

// endsFindCommand reports whether word ends the command read so far: a ;, or a
// + right behind {}.
func endsFindCommand(command []string, word string) bool {
	return word == ";" || word == "+" && len(command) > 0 && command[len(command)-1] == "{}"
}

// commandInspector is inspectCommand, as a parameter for tests that count calls.
type commandInspector func(name string, words, rawWords []string, workingDirectory, projectsRoot string) *finding

// inspectFind judges `find <paths> -delete`, and every command find runs. One
// path stands for all in the place of {}: the first one in a canonical clone.
func inspectFind(words []string, workingDirectory, projectsRoot string, inspect commandInspector) *finding {
	call := parseFind(words[1:])
	path := "."
	if len(call.Paths) > 0 {
		path = call.Paths[0]
	}
	for _, candidate := range call.Paths {
		if _, canonical := canonicalTarget(workingDirectory, candidate, projectsRoot); canonical {
			path = candidate
			break
		}
	}
	if call.Deletes {
		if result := inspectFileMutator("find -delete", []string{"find", path}, workingDirectory, projectsRoot); result != nil {
			return result
		}
	}
	for _, command := range call.Commands {
		directory := workingDirectory
		if command.BesideFile {
			directory = namedDirectory(workingDirectory, path)
		}
		placed := command.placed(path)
		name := programName(placed[0])
		if copyCommands[name] && !containsWord(placed, "--remove-source-files") {
			placed = copyDestination(placed)
		}
		if result := inspect(name, placed, placed, directory, projectsRoot); result != nil {
			return result
		}
	}
	return nil
}

// placed is the command with path in the place of {}. Inside the last word, where
// a copy names its target (`cp {} {}.bak`), {} stands for a file below path.
func (command findCommand) placed(path string) []string {
	words := slices.Clone(command.Words)
	for index, word := range words {
		if word == "{}" {
			words[index] = path
		}
	}
	last := len(words) - 1
	words[last] = strings.Replace(words[last], "{}", path+"/file", 1)
	return words
}

// commandPrefix describes one word that runs the command written after it,
// so the guard has to read past it to reach the real program. It is either a
// shell reserved word or a wrapper program. The fields say which of the
// following words belong to the prefix rather than to the command it runs.
type commandPrefix struct {
	// keyword marks a shell reserved word. It has no options of its own, so
	// the very next word starts the command.
	keyword bool
	// shortValues are the option letters that take a value: the rest of
	// their word when any remains (-n10, -oL, -I{}), otherwise the next word
	// (-n 10, -o L, -I {}). Every other letter is a flag. The first word
	// that does not start with "-" ends the options, and so does "--".
	shortValues string
	// longValues are the long options that take the next word when written
	// without "=" (sudo --user alex).
	longValues map[string]bool
	// directoryShort and directoryLong are the option by which a wrapper names
	// the directory its command runs in.
	directoryShort rune
	directoryLong  string
	// timeLimit marks a wrapper that stops its command after a while.
	timeLimit bool
	// operands counts the positional words between the options and the
	// command, such as timeout's DURATION.
	operands int
	// exportsAssignments marks a prefix after which a VAR=value word still
	// reaches the program's environment: the shell keywords, time, env and
	// sudo. After any other wrapper, the shell or the wrapper tries to run
	// VAR=value itself as the program and fails ("nice: VAR=x: No such file
	// or directory"). Confirmed against bash 3.2 and zsh 5.9 on macOS.
	exportsAssignments bool
	// arguments, when set, replaces the option walk. It returns the command
	// words, or false when the invocation runs no command of the caller's.
	arguments func(arguments []string) ([]string, bool)
	// governed marks a prefix that runs the command through WB's governed
	// gateway, so the governed-validation gate must not refuse it again.
	governed bool
}

// transparentCommandPrefixes is the one table stripCommandPrefixes reads.
// Both walks use it: the program-name walk that every recogniser sees the
// program through, and the override walk inspectGh needs
// (leadingAssignmentValue). One table means the two can never drift apart
// (wb#500 second review, Nit 2).
//
// Each wrapper also lists its own options. A wrapper is only transparent once
// its options and their values are skipped too: `sudo -u alex gh pr merge 1`
// has to reach gh instead of stopping at "alex" (wb#500 final review, S3).
// The option letters are the union of the macOS (BSD) and GNU spellings, from
// each program's manual.
//
// The reader splits segments at ; && || | & newline ( ) { }. So a loop or
// conditional body reaches here as `do gh pr merge "$n"` or
// `then gh pr merge 1`, and the reserved words below are stripped so the body
// is inspected. A wrapper that is not in this table (ssh, watch, arch, script,
// ...) is not seen through.
var transparentCommandPrefixes = map[string]commandPrefix{
	"!":      {keyword: true, exportsAssignments: true},
	"if":     {keyword: true, exportsAssignments: true},
	"then":   {keyword: true, exportsAssignments: true},
	"else":   {keyword: true, exportsAssignments: true},
	"elif":   {keyword: true, exportsAssignments: true},
	"while":  {keyword: true, exportsAssignments: true},
	"until":  {keyword: true, exportsAssignments: true},
	"do":     {keyword: true, exportsAssignments: true},
	"coproc": {keyword: true, exportsAssignments: true},
	// time is a reserved word in bash (time -p) and in zsh. /usr/bin/time
	// takes -o file, and GNU's also takes -f format.
	"time": {shortValues: "fo", longValues: setOf("--format", "--output"), exportsAssignments: true},
	"sudo": {
		shortValues: "aCcDgpRrTtUu",
		longValues: setOf("--auth-type", "--chdir", "--chroot", "--close-from", "--command-timeout", "--group",
			"--host", "--login-class", "--other-user", "--prompt", "--role", "--type", "--user"),
		directoryShort:     'D',
		directoryLong:      "--chdir",
		exportsAssignments: true,
	},
	// env -S's value is a whole command line that env splits itself. It is
	// skipped as a value here, not read as the command.
	"env":        envPrefix,
	"genv":       envPrefix,
	"nice":       nicePrefix,
	"gnice":      nicePrefix,
	"nohup":      {},
	"gnohup":     {},
	"stdbuf":     stdbufPrefix,
	"gstdbuf":    stdbufPrefix,
	"exec":       {shortValues: "a"},
	"command":    {},
	"builtin":    {},
	"noglob":     {},
	"nocorrect":  {},
	"timeout":    timeoutPrefix,
	"gtimeout":   timeoutPrefix,
	"caffeinate": {shortValues: "tw"},
	"xargs": {
		shortValues: "EIJLPRSadns",
		longValues:  setOf("--arg-file", "--delimiter", "--max-args", "--max-chars", "--max-procs", "--process-slot-var"),
	},
	"wb": {arguments: wbRunCommand, governed: true},
}

// These wrappers come from GNU coreutils, which Homebrew installs with a g in
// front of the name.
var (
	envPrefix = commandPrefix{
		shortValues: "CLPSUau", longValues: setOf("--argv0", "--chdir", "--split-string", "--unset"),
		directoryShort: 'C', directoryLong: "--chdir", exportsAssignments: true,
	}
	nicePrefix    = commandPrefix{shortValues: "n", longValues: setOf("--adjustment")}
	stdbufPrefix  = commandPrefix{shortValues: "eio", longValues: setOf("--error", "--input", "--output")}
	timeoutPrefix = commandPrefix{shortValues: "ks", longValues: setOf("--kill-after", "--signal"), operands: 1, timeLimit: true}
)

func setOf(words ...string) map[string]bool {
	set := make(map[string]bool, len(words))
	for _, word := range words {
		set[word] = true
	}
	return set
}

// strippedCommand is one segment's words with every leading assignment and
// transparent prefix removed.
type strippedCommand struct {
	// Words start at the real program name.
	Words []string
	// Assignments are the VAR=value words that the shell, env or sudo really
	// puts into the program's environment. Those are the ones at the start of
	// the segment, or right after a prefix with exportsAssignments set.
	Assignments []string
	// Directories are the directories the wrappers change to before they run
	// the command, in order.
	Directories []string
	// Prefix are the assignments and wrappers in front of Words, without shell
	// keywords and time limits.
	Prefix []string
	// TimeLimits are the ranges of the words that belong to a timeout wrapper,
	// counted in the words that were stripped.
	TimeLimits [][2]int
	// Governed is set when a prefix runs the command through `wb run --`.
	Governed bool
}

// stripCommandPrefixes walks past leading assignments and the prefixes in
// transparentCommandPrefixes, in any order and any number
// (`if ! sudo -u alex nice -n 5 gh ...`), so every recogniser sees the real
// program name.
//
// It skips every VAR=value word on the way, even one that no shell would
// export (`nice VAR=x gh ...` fails, because nice tries to run "VAR=x"), so
// the program name never hides behind a word the guard misjudged. Only the
// exported ones are reported in Assignments, because only those can carry an
// override to the program; see leadingAssignmentValue.
func stripCommandPrefixes(words []string) strippedCommand {
	var stripped strippedCommand
	total := len(words)
	exported := true
	for len(words) > 0 {
		before := words
		word := words[0]
		if isEnvironmentAssignment(word) {
			if exported {
				stripped.Assignments = append(stripped.Assignments, word)
			}
			stripped.Prefix = append(stripped.Prefix, word)
			words = words[1:]
			continue
		}
		prefix, ok := transparentCommandPrefixes[programName(word)]
		if !ok {
			break
		}
		switch {
		case prefix.arguments != nil:
			command, runs := prefix.arguments(words[1:])
			if !runs {
				stripped.Words = words
				return stripped
			}
			words = command
		case prefix.keyword:
			words = words[1:]
		default:
			var directories []string
			words, directories = skipPrefixOptions(words[1:], prefix)
			stripped.Directories = append(stripped.Directories, directories...)
		}
		switch {
		case prefix.timeLimit:
			stripped.TimeLimits = append(stripped.TimeLimits, [2]int{total - len(before), total - len(words)})
		case !prefix.keyword:
			stripped.Prefix = append(stripped.Prefix, before[:len(before)-len(words)]...)
		}
		exported = prefix.exportsAssignments
		stripped.Governed = stripped.Governed || prefix.governed
	}
	stripped.Words = words
	return stripped
}

// timeLimited reports whether a timeout stands in front of the command.
func (stripped strippedCommand) timeLimited() bool {
	return len(stripped.TimeLimits) > 0
}

// timeLimitBytes is the byte range of the timeouts, for words that start at
// starts. Several timeouts count as one when they follow each other.
func (stripped strippedCommand) timeLimitBytes(starts []int) [2]int {
	if !stripped.timeLimited() {
		return [2]int{}
	}
	first, last := stripped.TimeLimits[0], stripped.TimeLimits[len(stripped.TimeLimits)-1]
	return [2]int{starts[first[0]], starts[last[1]]}
}

// liftFromPayload turns a finding in the -c payload of a shell into one about
// command, the line that runs the shell. outer is that shell's command, whose
// words start at starts, and payloadStart is where the payload's word starts.
func (result *finding) liftFromPayload(command string, payloadStart int, payload string, outer strippedCommand, starts []int) {
	result.GovernedPrefix = append(slices.Clone(outer.Prefix), result.GovernedPrefix...)
	inner := result.TimeLimit
	result.GovernedOffset = quotedOffset(command, payloadStart, payload, result.GovernedOffset)
	result.TimeLimit = outer.timeLimitBytes(starts)
	switch {
	case inner[0] == inner[1]:
	case outer.timeLimited():
		// Two ranges in two places: too much for one edit of the line.
		result.GovernedOffset = -1
	default:
		result.TimeLimit = [2]int{quotedOffset(command, payloadStart, payload, inner[0]), quotedOffset(command, payloadStart, payload, inner[1])}
	}
	result.TimeLimited = result.TimeLimited || outer.timeLimited()
}

// quotedOffset is where the byte at offset in payload stands in command. payload
// is the word that starts at start, and the byte has to be inside the quotes the
// word starts with. The result is negative for any other byte, and for a
// negative offset.
func quotedOffset(command string, start int, payload string, offset int) int {
	quote := command[start]
	if offset < 0 || quote != '\'' && quote != '"' {
		return -1
	}
	position := start + 1
	for index := 0; ; index++ {
		at := position
		if quote == '"' && position < len(command) && command[position] == '\\' {
			position++
		}
		if position >= len(command) || command[position] != payload[index] {
			return -1
		}
		if index == offset {
			return at
		}
		position++
	}
}

// skipPrefixOptions drops a wrapper's own options, their values and its
// operands from arguments, the words after the wrapper's name, and returns
// the words of the command it runs, and the directories its options name for
// that command. See commandPrefix for the rules.
func skipPrefixOptions(arguments []string, prefix commandPrefix) (command, directories []string) {
	for len(arguments) > 0 {
		word := arguments[0]
		if word == "--" {
			arguments = arguments[1:]
			break
		}
		if !strings.HasPrefix(word, "-") {
			break
		}
		arguments = arguments[1:]
		isDirectory, value, takesNext := prefix.option(word)
		if takesNext && len(arguments) > 0 {
			value = arguments[0]
			arguments = arguments[1:]
		}
		if isDirectory && value != "" {
			directories = append(directories, value)
		}
	}
	for range prefix.operands {
		if len(arguments) > 0 {
			arguments = arguments[1:]
		}
	}
	return arguments, directories
}

// option reads one option word of a wrapper: whether it names the directory the
// command runs in, the value attached to it, and whether its value is the next
// word instead.
func (prefix commandPrefix) option(word string) (isDirectory bool, value string, takesNext bool) {
	if strings.HasPrefix(word, "--") {
		name, value, attached := strings.Cut(word, "=")
		return name == prefix.directoryLong, value, !attached && prefix.longValues[name]
	}
	for position, letter := range word {
		if strings.ContainsRune(prefix.shortValues, letter) {
			value := word[position+1:]
			return letter == prefix.directoryShort, value, value == ""
		}
	}
	return false, "", false
}

// clusterTakesNextWord reports whether a getopt-style short-option cluster
// (the letters after "-") takes the next word as a value. It does when the
// cluster's first value-taking letter is also its last letter: the n in
// `-n 10`, or in `-in 10` when i is a flag. Letters after the value-taking
// letter are its value (`-n10`, `-oL`, `-I{}`), and nothing more is consumed.
func clusterTakesNextWord(letters, valueLetters string) bool {
	for position, letter := range letters {
		if strings.ContainsRune(valueLetters, letter) {
			return position == len(letters)-1
		}
	}
	return false
}

// wbRootNoValueFlags are wb's root flags that take no value, for
// cobraSubcommandIndex. Every other root flag (--projects-root, --filter,
// --org) takes one.
var wbRootNoValueFlags = map[string]bool{"--non-interactive": true, "--help": true, "-h": true}

// wbRunCommand returns the command that `wb [flags] run [flags] -- <command>`
// runs. It returns false for every other wb invocation, including
// `wb run <recipe>`, which runs no command of the caller's. wb itself is
// otherwise exempt from this guard (see inspectCommand), so this is the only
// wb shape that is unwrapped.
func wbRunCommand(arguments []string) ([]string, bool) {
	index := cobraSubcommandIndex(arguments, wbRootNoValueFlags)
	if index < 0 || arguments[index] != "run" {
		return nil, false
	}
	for position := index + 1; position < len(arguments); position++ {
		if arguments[position] == "--" {
			return arguments[position+1:], true
		}
	}
	return nil, false
}

func isEnvironmentAssignment(word string) bool {
	index := strings.IndexByte(word, '=')
	if index <= 0 {
		return false
	}
	for position, character := range word[:index] {
		if !isVariableNameCharacter(character, position) {
			return false
		}
	}
	return true
}

// splitAssignment splits a word already known to be a `VAR=value` assignment
// (see isEnvironmentAssignment) into its name and value.
func splitAssignment(word string) (name, value string) {
	index := strings.IndexByte(word, '=')
	return word[:index], word[index+1:]
}

// leadingAssignmentValue reports the value that an exported VAR=value word
// on words assigns to variable. Exported means written where the shell
// really puts it into the program's environment: at the start of the call
// (`VAR=value gh ...`), through env (`env -u X VAR=value gh ...`) or sudo, or
// after a shell keyword (`do VAR=value gh ...`); see stripCommandPrefixes.
// The last matching assignment wins, mirroring a shell's own "last one wins"
// for a repeated variable.
//
// This exists for inspectGh's escape hatch (wb#500 review, Should-fix 3). It
// is read from the words of the exact call it prefixes, never from the hook
// process's own ambient environment, which would silently cover every gh pr
// merge for the rest of a session instead of the one call an operator meant
// to allow. An assignment no shell would export (`nice VAR=value gh ...`,
// which fails because nice tries to run "VAR=value") is not honoured: the
// guard refuses that call and records nothing (wb#500 final review, Nit 3).
func leadingAssignmentValue(words []string, variable string) (string, bool) {
	value, found := "", false
	for _, assignment := range stripCommandPrefixes(words).Assignments {
		if name, assigned := splitAssignment(assignment); name == variable {
			value, found = assigned, true
		}
	}
	return value, found
}

// isVariableNameCharacter reports whether a rune may appear at position in a
// shell variable name. A digit is legal anywhere but the first position.
func isVariableNameCharacter(character rune, position int) bool {
	switch {
	case character == '_':
		return true
	case character >= 'a' && character <= 'z', character >= 'A' && character <= 'Z':
		return true
	case character >= '0' && character <= '9':
		return position > 0
	default:
		return false
	}
}

// applyChangeDirectory follows a `cd`. A target the scanner cannot resolve
// without expanding the shell — anything holding $, `, or * — makes the
// working directory unknown, which allows everything after it. Guessing there
// would be worse than allowing: a wrong guess refuses correct work.
func applyChangeDirectory(workingDirectory string, arguments []string) string {
	target := ""
	for _, argument := range arguments {
		if strings.HasPrefix(argument, "-") {
			continue
		}
		target = argument
		break
	}
	if target == "" || strings.ContainsAny(target, "$`*?") {
		return ""
	}
	resolved, ok := resolveAgainst(workingDirectory, target)
	if !ok {
		return ""
	}
	return resolved
}

// canonicalTarget resolves one path argument and reports the canonical clone
// it lands in, if any.
func canonicalTarget(workingDirectory, path, projectsRoot string) (Location, bool) {
	if strings.ContainsAny(path, "$`") {
		return Location{}, false
	}
	resolved, ok := resolveAgainst(workingDirectory, path)
	if !ok {
		return Location{}, false
	}
	location := Classify(projectsRoot, resolved)
	if location.Kind != KindCanonical {
		return Location{}, false
	}
	return location, true
}

// canonicalWorkingDirectory reports the canonical clone a command would run
// in, if any.
func canonicalWorkingDirectory(workingDirectory, projectsRoot string) (Location, bool) {
	if workingDirectory == "" {
		return Location{}, false
	}
	location := Classify(projectsRoot, workingDirectory)
	if location.Kind != KindCanonical {
		return Location{}, false
	}
	return location, true
}

var fileMutators = map[string]bool{
	"rm": true, "mv": true, "cp": true, "touch": true, "mkdir": true,
	"rmdir": true, "tee": true, "patch": true, "chmod": true, "chown": true,
	"truncate": true, "install": true, "ln": true, "dd": true, "rsync": true,
	"unzip": true, "shred": true, "unlink": true,
	// The names Homebrew gives to GNU coreutils and GNU patch.
	// See inspectCommand for the ones that copy.
	"grm": true, "gmv": true, "gtouch": true, "gmkdir": true, "grmdir": true,
	"gtee": true, "gpatch": true, "gchmod": true, "gchown": true,
	"gtruncate": true, "gdd": true, "gshred": true, "gunlink": true,
}

// inspectFileMutator refuses a file-touching utility whose arguments name a
// path inside a canonical clone. Flags are skipped; a bare `rm` in a canonical
// working directory with no path argument is not refused, because without a
// path there is nothing to judge.
func inspectFileMutator(name string, words []string, workingDirectory, projectsRoot string) *finding {
	for _, argument := range words[1:] {
		argument = strings.TrimPrefix(argument, "--target-directory=")
		if name == "dd" || name == "gdd" {
			// dd names every file as key=value and writes only to of=.
			output, writes := strings.CutPrefix(argument, "of=")
			if !writes {
				continue
			}
			argument = output
		}
		if strings.HasPrefix(argument, "-") {
			continue
		}
		if location, ok := canonicalTarget(workingDirectory, argument, projectsRoot); ok {
			return &finding{Location: location, Detail: name + " " + argument}
		}
	}
	return nil
}

// inPlaceEditorOptions are the options of the in-place editors that take a
// value, so an i inside one (`perl -MList::Util=sum`, `sed -es/i/x/`) is not
// read as -i.
var inPlaceEditorOptions = map[string]optionSpec{
	"sed":  {shortValues: "ef"},
	"gsed": {shortValues: "ef"},
	"perl": {shortValues: "eEI", shortAttached: "MmFxCDV"},
	"ruby": {shortValues: "eErIC", shortAttached: "Fx"},
}

// inspectInPlaceEditor refuses sed/perl/ruby only when they were asked to edit
// in place. Without -i they read, and reading a canonical clone is fine.
func inspectInPlaceEditor(name string, words []string, workingDirectory, projectsRoot string) *finding {
	if !inPlaceEditorOptions[name].has(words[1:], setOf("--in-place"), "i") {
		return nil
	}
	for _, argument := range words[1:] {
		if strings.HasPrefix(argument, "-") {
			continue
		}
		if location, ok := canonicalTarget(workingDirectory, argument, projectsRoot); ok {
			return &finding{Location: location, Detail: name + " -i " + argument}
		}
	}
	return nil
}

var specscoreWriteVerbs = map[string]bool{
	"new": true, "init": true, "create": true, "change-status": true,
	"archive": true, "recur": true, "relocate": true, "promote": true,
	"scaffold": true, "capture": true, "close": true, "repair": true,
}

var goWriteVerbs = setOf("generate", "get", "work", "fmt", "fix", "mod tidy", "mod vendor", "mod init", "mod edit")

// goReadVerbs print and never write into the working directory or run a test.
var goReadVerbs = setOf("doc", "env", "help", "list", "version")

// goPrintOnlyFlags are the flags that make a go write verb only print, or, for
// `go mod vendor -o`, write to a directory of the caller's choice.
var goPrintOnlyFlags = map[string]map[string]bool{
	"generate": setOf("-n"), "fmt": setOf("-n"), "fix": setOf("-diff"),
	"mod tidy": setOf("-diff"), "mod edit": setOf("-json", "-print"), "mod vendor": setOf("-o"),
}

// goValueFlags are the flags of the go write verbs that take a value, which may
// be the next word: `go generate -skip -n` skips what matches "-n".
var goValueFlags = setOf("-run", "-skip", "-mod", "-modfile", "-overlay", "-tags", "-p", "-exec", "-fix", "-fixtool",
	"-toolexec", "-ldflags", "-gcflags", "-asmflags", "-gccgoflags", "-installsuffix", "-pkgdir", "-pgo", "-buildmode",
	"-compiler", "-covermode", "-coverpkg", "-go", "-compat", "-module", "-toolchain", "-godebug", "-dropgodebug",
	"-require", "-droprequire", "-exclude", "-dropexclude", "-replace", "-dropreplace", "-retract", "-dropretract",
	"-tool", "-droptool", "-ignore", "-dropignore", "-use", "-dropuse")

// goOnlyPrints reports whether one of a go verb's flags asks only for help, or
// is in printing. The go command reads flags up to the first operand.
func goOnlyPrints(arguments []string, printing map[string]bool) bool {
	for index := 0; index < len(arguments); index++ {
		word := arguments[index]
		if !strings.HasPrefix(word, "-") || word == "--" {
			return false
		}
		name, value, attached := strings.Cut(strings.TrimPrefix(word, "-"), "=")
		name = "-" + strings.TrimPrefix(name, "-")
		// Help counts only as the first flag, as in requestsHelp.
		if printing[name] && value != "false" || index == 0 && (name == "-h" || name == "-help") {
			return true
		}
		if !attached && goValueFlags[name] {
			index++
		}
	}
	return false
}

var packageManagerWriteVerbs = map[string]bool{
	"install": true, "i": true, "add": true, "remove": true, "rm": true,
	"uninstall": true, "update": true, "up": true, "link": true, "dedupe": true,
	"prune": true,
}

// inspectGenerator refuses a tool that writes into its own working directory
// when that directory is a canonical clone and the invocation names a verb
// known to write. A read verb — `specscore lesson list`, `go build` — is
// allowed, because reading a canonical clone is exactly what it is for.
func inspectGenerator(
	name string,
	words []string,
	workingDirectory, projectsRoot string,
	writeVerbs map[string]bool,
	extra func(words []string) bool,
) *finding {
	location, ok := canonicalWorkingDirectory(workingDirectory, projectsRoot)
	if !ok {
		return nil
	}
	verb := ""
	for _, argument := range words[1:] {
		if strings.HasPrefix(argument, "-") {
			continue
		}
		if writeVerbs[argument] {
			verb = argument
			break
		}
	}
	if verb == "" {
		if extra != nil && extra(words) {
			verb = words[1]
		} else {
			return nil
		}
	}
	return &finding{Location: location, Detail: name + " " + verb + " with the clone as the working directory"}
}

// inspectFormatter refuses a formatter or linter asked to rewrite files while
// the canonical clone is its working directory or its target.
func inspectFormatter(name string, words []string, workingDirectory, projectsRoot string) *finding {
	rewrites := false
	for _, argument := range words[1:] {
		switch argument {
		case "-w", "--write", "--fix", "-i":
			rewrites = true
		case "format":
			// `biome format` prints unless it gets --write.
			rewrites = rewrites || name != "biome"
		}
		if strings.HasPrefix(argument, "--fix") && argument != "--fix-dry-run" || strings.HasPrefix(argument, "--write") {
			rewrites = true
		}
	}
	if !rewrites {
		return nil
	}
	for _, argument := range words[1:] {
		if strings.HasPrefix(argument, "-") {
			continue
		}
		if location, ok := canonicalTarget(workingDirectory, argument, projectsRoot); ok {
			return &finding{Location: location, Detail: name + " rewriting " + argument}
		}
	}
	if location, ok := canonicalWorkingDirectory(workingDirectory, projectsRoot); ok {
		return &finding{Location: location, Detail: name + " rewriting files in the clone"}
	}
	return nil
}

func containsWord(words []string, target string) bool {
	for _, word := range words {
		if word == target {
			return true
		}
	}
	return false
}

// spliceWord is one word a spliceCandidate walk read, paired with its exact
// byte range in the original, untouched command text.
type spliceWord struct {
	Text  string
	Start int
	End   int
}

// parseSpliceCandidate tokenizes command the way a conservative POSIX-ish
// reader would split it into words, recording each word's own byte range in
// the ORIGINAL text — not a re-quoted reconstruction of it — so a caller can
// splice new text into the line without touching a single byte the caller
// wrote elsewhere on it.
//
// This exists because rebuilding a command from splitSegments' already
// unquoted Words and re-quoting them with shellQuote silently changes what
// the command does (wb#645 review r2, NB1): `go build -o $TMPDIR/x` became
// `go build -o '$TMPDIR/x'`, turning off variable expansion and writing to a
// literal `$TMPDIR` directory; `GOFLAGS="-count=1 -race" go test` became
// `'GOFLAGS=-count=1 -race' wb run -- go test`, which is no longer a
// VAR=value assignment at all and fails with "command not found". Splicing
// `wbExecutable run -- ` in front of the governed command's own start offset,
// and leaving every byte before and after that point exactly as written,
// cannot have either failure mode: nothing this function reads is ever
// written back out.
//
// ok is false the moment the walk sees any of & (except the one && directly
// after a leading "cd <dir>", the only compounding the simple-command shape
// allows), ;, |, <, >, (, ), {, }, a backtick, a newline, or an unterminated
// quote or trailing backslash — the same construct list wb#645's review
// requires this rewrite to refuse rather than paper over (a lost `&`
// backgrounding, a subshell's `cd` silently escaping into the next Bash
// call, a swallowed `< /dev/null`, and so on). A false here always means
// "fall back to the pre-PR refusal", never "guess and rewrite anyway".
func parseSpliceCandidate(command string) (words []spliceWord, hadCdPrefix bool, ok bool) {
	index := 0
	length := len(command)
	for index < length {
		for index < length && isSpliceSpace(command[index]) {
			index++
		}
		if index >= length {
			break
		}
		if command[index] == '&' && index+1 < length && command[index+1] == '&' {
			if !hadCdPrefix && len(words) == 2 && words[0].Text == "cd" {
				index += 2
				hadCdPrefix = true
				continue
			}
			return nil, false, false
		}
		text, end, wordOK := readSpliceWord(command, index)
		if !wordOK {
			return nil, false, false
		}
		words = append(words, spliceWord{Text: text, Start: index, End: end})
		index = end
	}
	return words, hadCdPrefix, true
}

func isSpliceSpace(character byte) bool {
	return character == ' ' || character == '\t'
}

// readSpliceWord reads one quote-aware word starting at index (already
// known not to be whitespace), stopping at the first unquoted whitespace.
// ok is false on an unterminated quote, a trailing backslash, or any of the
// forbidden shell constructs parseSpliceCandidate's own doc lists.
func readSpliceWord(command string, index int) (text string, end int, ok bool) {
	var word strings.Builder
	length := len(command)
	for index < length {
		character := command[index]
		switch {
		case isSpliceSpace(character):
			return word.String(), index, true
		case character == '\'':
			index++
			closing := strings.IndexByte(command[index:], '\'')
			if closing < 0 {
				return "", 0, false
			}
			word.WriteString(command[index : index+closing])
			index += closing + 1
		case character == '"':
			index++
			for index < length && command[index] != '"' {
				if command[index] == '\\' && index+1 < length {
					index++
					word.WriteByte(command[index])
					index++
					continue
				}
				word.WriteByte(command[index])
				index++
			}
			if index >= length {
				return "", 0, false
			}
			index++
		case character == '\\':
			index++
			if index >= length {
				return "", 0, false
			}
			word.WriteByte(command[index])
			index++
		case character == '&' || character == ';' || character == '|' ||
			character == '<' || character == '>' || character == '(' || character == ')' ||
			character == '{' || character == '}' || character == '`' || character == '\n':
			return "", 0, false
		default:
			word.WriteByte(character)
			index++
		}
	}
	return word.String(), index, true
}

// simpleGovernedRewrite splices `wbExecutable run -- ` into the ORIGINAL
// command text at the byte offset where the governed command's own first
// word starts — after a leading `cd <dir> &&` and any `VAR=value`
// assignments, neither of which is rewritten or re-quoted, only skipped over
// (wb#645 review r2, NB1: "splice, don't rebuild"). It succeeds only for the
// narrow shape wb#645's review (fix 2, founder decision) allows a rewrite at
// all — a single governed-validation command, optionally prefixed by
// `VAR=value` assignments and/or a leading `cd <dir> &&` — and refuses
// (ok=false) the moment parseSpliceCandidate finds any other shell
// construct on the line; the caller then falls back to the pre-PR
// governedCommandRefusal. There is no `sh -c` wrapping anywhere in this
// package any more: that wrap hid the inner command from the user's own
// Bash permission rules, changed semantics under dash, and (combined with
// the guard's old auto-allow) let a governed command hide a chained deny
// (wb#645 review Blockers 1, 2, 4, Major 1).
//
// wbExecutable is the absolute path the hook is registered with, already
// decided by the caller against exec.LookPath("wb") (wb#645 review r2,
// NM1/m5): "" means bare "wb" resolves to the identical binary and is used
// unquoted so a rewrite still matches a user's own `Bash(wb run:*)`
// permission rule, and any other value is shell-quoted before use, since it
// is a filesystem path this function does not control the contents of.
func simpleGovernedRewrite(command, wbExecutable string) (string, bool) {
	executable := "wb"
	if wbExecutable != "" {
		executable = shellQuote(wbExecutable)
	}

	words, hadCdPrefix, ok := parseSpliceCandidate(command)
	if !ok || len(words) == 0 {
		return "", false
	}

	commandWords := words
	if hadCdPrefix {
		// parseSpliceCandidate sets hadCdPrefix only after exactly cd + directory.
		commandWords = words[2:]
	}

	assignmentCount := 0
	for assignmentCount < len(commandWords) && isEnvironmentAssignment(commandWords[assignmentCount].Text) {
		assignmentCount++
	}
	programWords := commandWords[assignmentCount:]
	if len(programWords) == 0 {
		return "", false
	}
	rawWords := make([]string, len(programWords))
	for index, word := range programWords {
		rawWords[index] = word.Text
	}
	if !isGovernedValidation(programName(rawWords[0]), rawWords) {
		return "", false
	}

	spliceOffset := programWords[0].Start
	return command[:spliceOffset] + executable + " run -- " + command[spliceOffset:], true
}

// safeProvenanceID is the charset WB_SUBAGENT_ID/WB_SUBAGENT_TOOL_USE_ID must
// clear before stampSubagentID interpolates either into a rewritten shell
// command. It matches internal/provenance.SafeID; duplicated here rather than
// imported so this scanner keeps its own dependency-free, independently
// auditable read path (see claimOwnerFile's doc for the same reasoning) and
// so a value this guard will shell out is validated by code this package
// alone owns.
var safeProvenanceID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// simpleWBInvocation reports whether command is, entirely on its own, a
// direct invocation of the wb binary: a single segment, no redirects,
// optionally prefixed by leading `VAR=value` assignments, whose program is
// "wb". Anything else — a second command chained with `&&`/`;`/`|`, a
// redirect, a wrapper such as sudo — is not a simple wb invocation, so the
// ID stamp is never added: stamping a compound line would export the
// subagent identity to every other command it happens to chain with, not
// only wb (wb#645 review Blocker 1's `wb status && rm -rf /tmp/zzz` shape).
func simpleWBInvocation(command string) bool {
	segments := splitSegments(strings.TrimSpace(command))
	if len(segments) != 1 {
		return false
	}
	current := segments[0]
	if len(current.RedirectTargets) > 0 {
		return false
	}
	rest := current.Words
	for len(rest) > 0 && isEnvironmentAssignment(rest[0]) {
		rest = rest[1:]
	}
	return len(rest) > 0 && programName(rest[0]) == "wb"
}

// stampSubagentID prefixes command with an export of the subagent identity a
// PreToolUse payload declared, so every wb call the command makes can
// attribute the WB record it writes to the exact subagent and tool call that
// ran it (wb#631's provenance fields). It only ever adds the prefix when
// command is, entirely on its own, a simple wb invocation (see
// simpleWBInvocation): stamping a compound line would export the identity to
// every other command on it, not only wb (wb#645 review Blocker 1).
//
// The variable names are WB_SUBAGENT_ID and WB_SUBAGENT_TOOL_USE_ID,
// deliberately outside the WB_AGENT_* family: WB_AGENT_ID already exists as
// the owner-identity variable a session declares to claim a worktree
// (internal/worktrees.EnvAgentID), and reusing that name made a declared
// subagent identity look like a live owner declaration, which flipped
// `--mode auto` to agent mode and then failed admission for any subagent
// that never separately registered a session (wb#645 review Blocker 3).
//
// Both IDs are validated against safeProvenanceID before they are ever
// interpolated into a shell command. An unsafe or absent agentID drops the
// whole prefix — a record this guard cannot trust is safer omitted than
// quoted. An unsafe toolUseID drops only itself; agentID alone is still
// useful provenance.
func stampSubagentID(command, agentID, toolUseID string) string {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" || !safeProvenanceID.MatchString(agentID) || !simpleWBInvocation(command) {
		return command
	}
	prefix := "export WB_SUBAGENT_ID=" + agentID
	if toolUseID = strings.TrimSpace(toolUseID); toolUseID != "" && safeProvenanceID.MatchString(toolUseID) {
		prefix += " WB_SUBAGENT_TOOL_USE_ID=" + toolUseID
	}
	return prefix + "; " + command
}
