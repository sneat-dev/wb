package cmdcatalog

import (
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// ContentReport is the command-page lint's verdict. Errors fail CI; Stale
// lists translations whose English source changed since they were made, which
// is reported but never blocks an English edit.
type ContentReport struct {
	Errors []string
	Stale  []string
}

// LintContent checks the command pages in fsys (rooted at ContentRoot)
// against the command tree under root:
//
//   - every public command has an English page with every section filled,
//     unless pending lists it, and a pending command has no English page yet;
//   - no page exists for a command that is not public, and pending names only
//     public commands;
//   - every page is structurally valid, in every language;
//   - every `wb …` invocation in a page names a real command and only flags
//     that command accepts under policy;
//   - a translation names its English source digest; a mismatch is stale.
//
// specscore: feature/modern-cli-help-discovery#req:command-content-lint
func LintContent(root *cobra.Command, fsys fs.FS, pending map[string]bool, policy FlagPolicy) ContentReport {
	set := LoadContent(fsys)
	report := ContentReport{Errors: append([]string(nil), set.Problems...)}
	public := map[string]*cobra.Command{root.CommandPath(): root}
	VisitPublic(root, func(command *cobra.Command) { public[command.CommandPath()] = command })

	for dir, languages := range set.Pages {
		commandPath := commandPathForDir(root.Name(), dir)
		_, exists := public[commandPath]
		english, hasEnglish := languages[DefaultContentLanguage]
		for _, file := range languages {
			report.lintFile(root, file, commandPath, exists, policy)
			if file.Language == "" || file.Language == DefaultContentLanguage {
				continue
			}
			switch {
			case !hasEnglish:
				report.errorf("%s: a translation needs the English page %s/%s/index.en.md", file.RepoPath(), ContentRoot, dir)
			case file.SourceDigest == "":
				report.errorf("%s: missing source_digest; set it to the English digest %s", file.RepoPath(), ContentDigest(english.Sections))
			case file.SourceDigest != ContentDigest(english.Sections):
				report.Stale = append(report.Stale, fmt.Sprintf("%s: translated from %s, English is now %s", file.RepoPath(), file.SourceDigest, ContentDigest(english.Sections)))
			}
		}
	}
	for commandPath := range public {
		_, hasEnglish := set.Pages[ContentDir(commandPath)][DefaultContentLanguage]
		want := fmt.Sprintf("%s/%s/index.en.md", ContentRoot, ContentDir(commandPath))
		switch {
		case pending[commandPath] && hasEnglish:
			report.errorf("%s: has an English page at %s but is still listed as pending; remove it from the pending list", commandPath, want)
		case !pending[commandPath] && !hasEnglish:
			report.errorf("%s: missing %s (or list it as pending)", commandPath, want)
		}
	}
	for commandPath := range pending {
		if _, exists := public[commandPath]; !exists {
			report.errorf("%s: listed as pending but is not a public command; remove the stale entry", commandPath)
		}
	}
	sort.Strings(report.Errors)
	sort.Strings(report.Stale)
	return report
}

func (report *ContentReport) errorf(format string, args ...any) {
	report.Errors = append(report.Errors, fmt.Sprintf(format, args...))
}

func (report *ContentReport) lintFile(root *cobra.Command, file ContentFile, commandPath string, exists bool, policy FlagPolicy) {
	for _, problem := range file.Problems {
		report.errorf("%s: %s", file.RepoPath(), problem)
	}
	if !exists {
		report.errorf("%s: %s is not a public command; delete the page or restore the command", file.RepoPath(), commandPath)
		return
	}
	if file.Command != "" && file.Command != commandPath {
		report.errorf("%s: front matter names %q but the page belongs to %q", file.RepoPath(), file.Command, commandPath)
	}
	if file.Language == DefaultContentLanguage && file.SourceDigest != "" {
		report.errorf("%s: the English page is the source and carries no source_digest", file.RepoPath())
	}
	for _, section := range ContentSections {
		for _, words := range Invocations(file.Sections[section.ID]) {
			if problem := CheckInvocation(root, words, policy); problem != "" {
				report.errorf("%s: %s: %s", file.RepoPath(), section.ID, problem)
			}
		}
	}
}

var inlineCode = regexp.MustCompile("`([^`\n]+)`")

// Invocations extracts every `wb …` command from Markdown, as the words the
// shell would pass: from fenced and four-space-indented code blocks and from
// inline code spans, with continuation lines joined, a leading "$ " prompt
// dropped, and each line lexed as the shell lexes it (quotes, escapes,
// comments, control operators, redirections and $(…) substitutions). A
// command counts when its first word is wb or, on a command that starts with
// a NAME=value assignment or one of the wrappers command, env, exec, nohup,
// sudo and time, from its first word that is exactly wb. A wrapped command
// with more than one such word is returned whole, wrapper first, and
// CheckInvocation reports it as invocation-ambiguous.
func Invocations(markdown string) [][]string {
	var lines []string
	var prose []string
	fenced := false
	indented := false
	previousBlank := true
	continued := ""
	for _, line := range strings.Split(markdown, "\n") {
		switch {
		case isFence(line):
			fenced = !fenced
			previousBlank = false
			continue
		case !fenced && strings.TrimSpace(line) == "":
			indented = false
			previousBlank = true
			prose = append(prose, line)
			continue
		case !fenced && (strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t")) && (previousBlank || indented):
			indented = true
		case !fenced:
			indented = false
			previousBlank = false
			prose = append(prose, line)
			continue
		}
		previousBlank = false
		trimmed := strings.TrimSpace(line)
		if strings.HasSuffix(trimmed, "\\") {
			continued += strings.TrimSuffix(trimmed, "\\") + " "
			continue
		}
		lines = append(lines, continued+trimmed)
		continued = ""
	}
	for _, match := range inlineCode.FindAllStringSubmatch(strings.Join(prose, "\n"), -1) {
		lines = append(lines, match[1])
	}
	var invocations [][]string
	for _, line := range lines {
		line = strings.TrimPrefix(strings.TrimSpace(line), "$ ")
		for _, words := range shellCommands(line) {
			if unwrapped, ambiguous := unwrapCommand(words); ambiguous {
				invocations = append(invocations, words)
			} else if len(unwrapped) > 0 && unwrapped[0] == "wb" {
				invocations = append(invocations, unwrapped)
			}
		}
	}
	return invocations
}

var assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// commandWrappers run the command named later on their line.
var commandWrappers = map[string]bool{"command": true, "env": true, "exec": true, "nohup": true, "sudo": true, "time": true}

// unwrapCommand starts a command that begins with a NAME=value assignment or
// a wrapper at its first word that is exactly wb, so words starts with the
// command run. Wrapper options are not modelled: `sudo -u nobody wb …`,
// `env -u NAME wb …` and `env NAME=x wb …` all start at wb. A wrapped
// command without wb is returned as it is. A wrapped command that has more
// than one word exactly wb is ambiguous (`env -u wb wb version`: which wb
// runs depends on the wrapper's options), so the lint fails closed on it.
func unwrapCommand(words []string) (unwrapped []string, ambiguous bool) {
	if len(words) == 0 || !assignment.MatchString(words[0]) && !commandWrappers[words[0]] {
		return words, false
	}
	start := -1
	for i, word := range words {
		if word != "wb" {
			continue
		}
		if start >= 0 {
			return words, true
		}
		start = i
	}
	if start < 0 {
		return words, false
	}
	return words[start:], false
}

// InvocationAmbiguous names the problem CheckInvocation reports for a
// wrapped command that names wb more than once.
const InvocationAmbiguous = "invocation-ambiguous"

// shellCommands lexes a shell line into its simple commands, each a list of
// words with quotes removed. Single quotes are literal; double quotes keep
// backslash escapes of $, `, " and backslash; a backslash outside quotes
// escapes the next character. An unquoted # at the start of a word starts a comment. ;,
// &, &&, ||, | and newlines end a command; a redirection (<, >, >>, 2>, &>,
// 2>&1 …) and its target are dropped. The body of each $(…) is lexed as
// commands of its own, and the substitution stays one word of the command
// around it.
func shellCommands(line string) [][]string {
	var commands [][]string
	var words []string
	var word strings.Builder
	inWord := false
	redirect := false
	endWord := func() {
		if inWord {
			if redirect {
				redirect = false
			} else {
				words = append(words, word.String())
			}
		}
		word.Reset()
		inWord = false
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			commands = append(commands, words)
		}
		words = nil
	}
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '\\' && i+1 < len(runes):
			i++
			word.WriteRune(runes[i])
			inWord = true
		case r == '\'':
			end := indexRune(runes, i+1, '\'')
			word.WriteString(string(runes[i+1 : end]))
			i = end
			inWord = true
		case r == '"':
			i = readDoubleQuoted(runes, i+1, &word, &commands)
			inWord = true
		case r == '$' && i+1 < len(runes) && runes[i+1] == '(':
			end := matchingParen(runes, i+2)
			commands = append(commands, shellCommands(string(runes[i+2:end]))...)
			word.WriteString(string(runes[i:min(end+1, len(runes))]))
			i = end
			inWord = true
		case r == '#' && !inWord:
			endCommand()
			return commands
		case r == ' ' || r == '\t':
			endWord()
		case r == ';' || r == '|' || r == '&' || r == '\n':
			if r == '&' && i+1 < len(runes) && runes[i+1] == '>' {
				endWord()
				redirect = true
				i++
				if i+1 < len(runes) && runes[i+1] == '>' {
					i++
				}
				continue
			}
			endCommand()
			if i+1 < len(runes) && (runes[i+1] == r && r != ';') {
				i++
			}
		case r == '<' && !inWord && placeholderEnd(runes, i) > 0:
			// Documentation writes a value to supply as <name>; the shell
			// would read it as a redirection, a reader does not.
			end := placeholderEnd(runes, i)
			word.WriteString(string(runes[i : end+1]))
			i = end
			inWord = true
		case r == '<' || r == '>':
			// A redirection: drop an fd number written just before it
			// (2>), the operator, and the target word (or &1).
			if inWord && isDigits(word.String()) {
				word.Reset()
				inWord = false
			}
			endWord()
			for i+1 < len(runes) && (runes[i+1] == '>' || runes[i+1] == '<') {
				i++
			}
			if i+1 < len(runes) && runes[i+1] == '&' {
				i++
			}
			redirect = true
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	endCommand()
	return commands
}

// readDoubleQuoted appends a double-quoted string starting at runes[start]
// to word and returns the index of its closing quote. $(…) inside it is
// lexed as commands too.
func readDoubleQuoted(runes []rune, start int, word *strings.Builder, commands *[][]string) int {
	i := start
	for ; i < len(runes) && runes[i] != '"'; i++ {
		switch {
		case runes[i] == '\\' && i+1 < len(runes) && strings.ContainsRune("$`\"\\", runes[i+1]):
			i++
			word.WriteRune(runes[i])
		case runes[i] == '$' && i+1 < len(runes) && runes[i+1] == '(':
			end := matchingParen(runes, i+2)
			*commands = append(*commands, shellCommands(string(runes[i+2:end]))...)
			word.WriteString(string(runes[i:min(end+1, len(runes))]))
			i = end
		default:
			word.WriteRune(runes[i])
		}
	}
	return i
}

// matchingParen returns the index of the ) closing a substitution whose body
// starts at start, skipping quoted text and nested parentheses, or len(runes)
// when it is unclosed.
func matchingParen(runes []rune, start int) int {
	depth := 1
	for i := start; i < len(runes); i++ {
		switch runes[i] {
		case '\\':
			i++
		case '\'':
			i = indexRune(runes, i+1, '\'')
		case '"':
			for i++; i < len(runes) && runes[i] != '"'; i++ {
				if runes[i] == '\\' {
					i++
				}
			}
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(runes)
}

// indexRune returns the index of the first r at or after start, or
// len(runes) when there is none (an unclosed quote runs to the end).
func indexRune(runes []rune, start int, r rune) int {
	for i := start; i < len(runes); i++ {
		if runes[i] == r {
			return i
		}
	}
	return len(runes)
}

// placeholderEnd returns the index of the > closing a <name> placeholder
// that starts at runes[start], or 0 when the < is a redirection.
func placeholderEnd(runes []rune, start int) int {
	for i := start + 1; i < len(runes); i++ {
		switch runes[i] {
		case '>':
			if i > start+1 {
				return i
			}
			return 0
		case ' ', '\t', '<', ';', '|', '&':
			return 0
		}
	}
	return 0
}

func isDigits(text string) bool {
	return text != "" && strings.Trim(text, "0123456789") == ""
}

// isPlaceholder reports whether word stands for a value the reader supplies,
// such as <command> or <owner/repository>.
func isPlaceholder(word string) bool {
	return len(word) > 2 && strings.HasPrefix(word, "<") && strings.HasSuffix(word, ">")
}

// CheckInvocation reports why the words of a `wb …` invocation do not name a
// public command, or use a flag that command does not accept, or "" when
// they are valid. The command is resolved with Cobra's own Find over the
// tree under root, so it matches what wb would run, and nothing is executed.
// A placeholder such as <command> where a subcommand is expected is
// accepted, and stops the check. Any other word there is refused at a
// command that has subcommands and no Args validator of its own, as Cobra
// refuses it at the root; such a command passes extra words to nothing.
// Words that do not start with wb are an ambiguous wrapped command from
// Invocations, reported as invocation-ambiguous.
func CheckInvocation(root *cobra.Command, words []string, policy FlagPolicy) string {
	text := strings.Join(words, " ")
	if len(words) == 0 || words[0] != "wb" {
		return fmt.Sprintf("%s: `%s`: a wrapped command names wb more than once, so which wb runs depends on the wrapper's options; write the example without the wrapper, or so that wb appears once", InvocationAmbiguous, text)
	}
	args := words[1:]
	command, rest, err := root.Find(args)
	if err != nil {
		if isPlaceholder(firstPositional(root, args)) {
			return ""
		}
		return fmt.Sprintf("`%s`: %v", text, err)
	}
	if !IsPublic(command) {
		return fmt.Sprintf("`%s`: %s is not a public command", text, command.CommandPath())
	}
	if positional := firstPositional(command, rest); positional != "" && command.HasAvailableSubCommands() && command.Args == nil {
		if isPlaceholder(positional) {
			return ""
		}
		return fmt.Sprintf("`%s`: %q is not a subcommand of %s", text, positional, command.CommandPath())
	}
	accepted := acceptedFlagNames(command, policy)
	for i := 0; i < len(rest) && !endsOptions(rest[i]); i++ {
		token := rest[i]
		if !isFlag(token) {
			continue
		}
		for _, name := range flagNames(token) {
			if !accepted[name] {
				return fmt.Sprintf("`%s`: %s does not accept %s", text, command.CommandPath(), name)
			}
		}
		if flagTakesValue(command, token) {
			i++
		}
	}
	return ""
}

// firstPositional returns the first word of args that is neither a flag nor
// a flag's value, or "", looking no further than the end of options.
func firstPositional(command *cobra.Command, args []string) string {
	for i := 0; i < len(args) && !endsOptions(args[i]); i++ {
		if !isFlag(args[i]) {
			return args[i]
		}
		if flagTakesValue(command, args[i]) {
			i++
		}
	}
	return ""
}

func isFlag(token string) bool { return strings.HasPrefix(token, "-") && token != "-" }

// endsOptions reports whether a word in flag position ends the options, as
// pflag reads it. A "--" in a flag's value position is that value, quoted or
// not (the shell passes both alike): `--search -- --bogus` still sets
// --bogus, so the loops that call this skip values before asking.
func endsOptions(token string) bool { return token == "--" }

// flagNames spells a flag token as the names it sets: --name for a long flag,
// and one -x per letter of a shorthand group.
func flagNames(token string) []string {
	if strings.HasPrefix(token, "--") {
		name, _, _ := strings.Cut(token, "=")
		return []string{name}
	}
	letters, _, _ := strings.Cut(strings.TrimPrefix(token, "-"), "=")
	names := make([]string, 0, len(letters))
	for _, letter := range letters {
		names = append(names, "-"+string(letter))
	}
	return names
}

// flagTakesValue reports whether token is a flag that consumes the next word
// as its value.
func flagTakesValue(command *cobra.Command, token string) bool {
	if strings.Contains(token, "=") {
		return false
	}
	for _, flags := range []*pflag.FlagSet{command.Flags(), command.InheritedFlags()} {
		var flag *pflag.Flag
		if strings.HasPrefix(token, "--") {
			flag = flags.Lookup(strings.TrimPrefix(token, "--"))
		} else {
			flag = flags.ShorthandLookup(token[len(token)-1:])
		}
		if flag != nil {
			return flag.NoOptDefVal == ""
		}
	}
	return false
}

func acceptedFlagNames(command *cobra.Command, policy FlagPolicy) map[string]bool {
	accepted := map[string]bool{"--help": true, "-h": true}
	for _, documented := range policy.AcceptedFlags(command) {
		accepted["--"+documented.Flag.Name] = true
		if documented.Flag.Shorthand != "" {
			accepted["-"+documented.Flag.Shorthand] = true
		}
	}
	return accepted
}
