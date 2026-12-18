// Package taskcheck builds the deterministic context of `wb task check`
// (spec/features/task-check): it reads the brief's acceptance criteria,
// declared scope and named checks, canonicalises the diff from base to head,
// collects the `wb run` telemetry at the head, runs the mechanical checks and
// renders the exact text each decision model is sent.
package taskcheck

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Brief is what a task check reads from a brief.
type Brief struct {
	// Criteria are the acceptance criteria, in order; criterion n is asked as
	// question AC<n>.
	Criteria []string
	// Scope are the path patterns the brief allows changes in; empty means
	// no declared scope.
	Scope []string
	// Checks are the commands the brief names, as `wb run --` argument
	// vectors.
	Checks [][]string
	// Findings are the brief's own mechanical findings: a Scope or Checks
	// section that names nothing, a check in shell syntax task check does
	// not read, and a setext heading.
	Findings []string
}

var (
	headingPattern = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	setextPattern  = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)
	// blanks are the only white space a check may hold.
	blanks            = " \t"
	assignmentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	fencePattern      = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	listItemPattern   = regexp.MustCompile(`^([ \t]*)(?:\d+[.)]|[-*+])[ \t]+`)
	inlineCodePattern = regexp.MustCompile("`([^`\n]+)`")
	// frontMatterPattern is the one line shape front matter may hold.
	frontMatterPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+:( .*)?$`)
)

// line is one line of the brief outside a fenced code block, or inside one.
type line struct {
	number  int // 1-based line number in the brief
	text    string
	fenced  bool
	fence   bool // the fence line that opens or closes a block
	level   int  // heading level, 0 when not a heading
	heading string
}

// scan splits a brief into lines, marking fenced code and ATX headings as
// CommonMark does: a fence closes only on a fence of its own character at
// least as long, with nothing after it, and no heading counts inside a
// fence. Setext headings are not read (see ParseBrief).
func scan(text string) []line {
	var lines []line
	fence := ""
	for index, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		current := line{number: index + 1, text: raw, fenced: fence != ""}
		marker := fencePattern.FindStringSubmatch(raw)
		switch {
		case fence == "" && marker != nil:
			fence, current.fenced, current.fence = marker[1], true, true
		case fence != "":
			if marker != nil && marker[1][0] == fence[0] && len(marker[1]) >= len(fence) && strings.TrimSpace(raw[len(marker[0]):]) == "" {
				fence, current.fence = "", true
			}
		default:
			if match := headingPattern.FindStringSubmatch(raw); match != nil {
				current.level, current.heading = len(match[1]), strings.TrimSpace(match[2])
			}
		}
		lines = append(lines, current)
	}
	return lines
}

// The sections a task check reads, by lower-cased heading.
func isCriteria(heading string) bool { return strings.HasPrefix(heading, "acceptance criteria") }
func isScope(heading string) bool    { return heading == "scope" }
func isChecks(heading string) bool   { return heading == "checks" }

// section returns the body of the first section whose heading matches, up to
// the next heading of the same or a higher level, and the heading's level.
func section(lines []line, matches func(heading string) bool) ([]line, int, bool) {
	for index, current := range lines {
		if current.level == 0 || !matches(strings.ToLower(current.heading)) {
			continue
		}
		end := len(lines)
		for next := index + 1; next < len(lines); next++ {
			if lines[next].level > 0 && lines[next].level <= current.level {
				end = next
				break
			}
		}
		return lines[index+1 : end], current.level, true
	}
	return nil, 0, false
}

// ParseBrief reads the acceptance criteria, scope and checks of a brief
// (spec/features/task-check#req:brief-parse).
func ParseBrief(text string) Brief {
	lines := scan(text)
	var brief Brief
	// Markdown and the shell treat Unicode white space differently from Go's
	// string trimming, so a brief holding any white space but spaces, tabs
	// and line ends, or any other control character, is refused rather than
	// read one way here and another way by its author.
	for _, current := range lines {
		if strings.ContainsFunc(strings.TrimRight(current.text, "\r"), unsupportedRune) {
			brief.Findings = append(brief.Findings, fmt.Sprintf("brief-unsupported-whitespace: line %d holds white space other than spaces and tabs, or a control character", current.number))
		}
	}
	lines, plain := withoutFrontMatter(lines)
	if !plain {
		brief.Findings = append(brief.Findings, "front-matter-unsupported: the brief opens with a --- block holding more than plain key: value lines")
	}
	// Only ATX headings count, so any setext heading would hide a section
	// boundary: it is refused rather than guessed at. A thematic break
	// directly under text is refused too, which fails safe.
	for index := 1; index < len(lines); index++ {
		if !lines[index].fenced && setextPattern.MatchString(lines[index].text) && strings.Trim(lines[index-1].text, blanks) != "" {
			brief.Findings = append(brief.Findings, fmt.Sprintf("setext-heading: line %d is underlined as a setext heading; write headings in ATX form such as ## Out of scope", lines[index-1].number))
		}
	}
	// Only the first matching heading counts, so a second one would be read
	// as nothing: it is refused rather than silently shadowed.
	for _, named := range []struct {
		name    string
		matches func(string) bool
	}{{"Acceptance criteria", isCriteria}, {"Scope", isScope}, {"Checks", isChecks}} {
		var numbers []string
		for _, current := range lines {
			if current.level > 0 && named.matches(strings.ToLower(current.heading)) {
				numbers = append(numbers, fmt.Sprint(current.number))
			}
		}
		if len(numbers) > 1 {
			brief.Findings = append(brief.Findings, fmt.Sprintf("duplicate-section: the brief has more than one %s heading (lines %s)", named.name, strings.Join(numbers, ", ")))
		}
	}
	if body, _, ok := section(lines, isCriteria); ok {
		brief.Criteria = criteria(body)
	}
	if body, _, ok := section(lines, isScope); ok {
		for _, span := range codeSpans(body) {
			brief.Scope = append(brief.Scope, strings.TrimPrefix(span, "./"))
		}
		if len(brief.Scope) == 0 {
			brief.Findings = append(brief.Findings, emptySection("Scope"))
		}
	}
	if body, _, ok := section(lines, isChecks); ok {
		named := len(brief.Findings)
		for _, command := range checkCommands(body) {
			if unsupported(command.text) {
				brief.Findings = append(brief.Findings, fmt.Sprintf("check-unsupported: the check on line %d uses shell syntax task check does not read (quotes, \\, $, ;, |, redirection, globs, ~, && after anything but a leading cd DIR, or a leading NAME=value)", command.number))
			} else if argv := CommandArgv(command.text); len(argv) > 0 {
				brief.Checks = append(brief.Checks, argv)
			}
		}
		if len(brief.Checks) == 0 && len(brief.Findings) == named {
			brief.Findings = append(brief.Findings, emptySection("Checks"))
		}
	}
	return brief
}

func emptySection(name string) string {
	return "brief-section-empty: the brief's " + name + " section names nothing; list each entry as a list item's first `code span`"
}

// unsupported reports whether a check uses syntax its split on spaces and
// tabs would misread: quoting, escapes, expansion, sequencing, pipes, an &&
// other than a leading `cd DIR &&`, or a leading environment assignment.
// Other white space never reaches here: the whole brief is refused for it.
func unsupported(command string) bool {
	if strings.ContainsAny(command, "'\"\\$;|<>*?~`") {
		return true
	}
	argv := CommandArgv(command)
	if len(argv) >= 4 && argv[0] == "cd" && argv[2] == "&&" {
		argv = argv[3:]
	}
	return slices.Contains(argv, "&&") || len(argv) > 0 && assignmentPattern.MatchString(argv[0])
}

// checkCommands reads a Checks section: the first inline code span of each
// list item (its continuation lines included), and each non-blank line of a
// fenced block that is not a `#` comment. Any other code span is prose.
// Each keeps its line number.
func checkCommands(body []line) []line {
	var commands []line
	open := false // inside a list item that has not yet named its command
	for _, current := range body {
		text := strings.Trim(current.text, blanks)
		switch {
		case current.fence:
		case current.fenced:
			if text != "" && !strings.HasPrefix(text, "#") {
				commands = append(commands, line{number: current.number, text: text})
			}
		default:
			open = open || listItemPattern.MatchString(current.text)
			if match := inlineCodePattern.FindStringSubmatch(current.text); open && match != nil {
				commands, open = append(commands, line{number: current.number, text: match[1]}), false
			}
		}
	}
	return commands
}

// CommandArgv is the argument vector `wb run --` receives for a command the
// brief names: split on white space, a leading `wb run` or `wb run --`
// dropped, also after a leading `cd DIR &&`. A brief holding white space
// other than spaces and tabs is refused before any check is read.
func CommandArgv(command string) []string {
	words := strings.Fields(command)
	if len(words) >= 4 && words[0] == "cd" && words[2] == "&&" {
		return append(words[:3:3], withoutWBRun(words[3:])...)
	}
	return withoutWBRun(words)
}

// withoutWBRun is words without a leading `wb run` or `wb run --`.
func withoutWBRun(words []string) []string {
	if len(words) >= 2 && words[0] == "wb" && words[1] == "run" {
		words = words[2:]
		if len(words) > 0 && words[0] == "--" {
			words = words[1:]
		}
	}
	return words
}

func codeSpans(body []line) []string {
	var spans []string
	for _, current := range body {
		if current.fenced {
			continue
		}
		for _, match := range inlineCodePattern.FindAllStringSubmatch(current.text, -1) {
			if span := strings.TrimSpace(match[1]); span != "" {
				spans = append(spans, span)
			}
		}
	}
	return spans
}

// criteria splits an acceptance-criteria section: one criterion per
// sub-heading when it has any, else one per top-level list item.
func criteria(body []line) []string {
	var items [][]string
	for _, current := range body {
		if current.level > 0 {
			items = append(items, []string{current.heading})
			continue
		}
		if len(items) > 0 {
			items[len(items)-1] = append(items[len(items)-1], current.text)
		}
	}
	if len(items) == 0 {
		items = listItems(body)
	}
	var texts []string
	for _, item := range items {
		if text := strings.TrimSpace(strings.Join(item, "\n")); text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

// listItems groups a section's lines into its top-level list items: items at
// the smallest list indentation, each with every line up to the next
// top-level item, blank-line-separated paragraphs included.
func listItems(body []line) [][]string {
	top := -1
	for _, current := range body {
		if match := listItemPattern.FindStringSubmatch(current.text); match != nil && !current.fenced {
			if indent := len(match[1]); top < 0 || indent < top {
				top = indent
			}
		}
	}
	var items [][]string
	for _, current := range body {
		match := listItemPattern.FindStringSubmatch(current.text)
		switch {
		case match != nil && !current.fenced && len(match[1]) == top:
			items = append(items, []string{current.text[len(match[0]):]})
		case len(items) > 0:
			items[len(items)-1] = append(items[len(items)-1], current.text)
		}
	}
	return items
}

// InScope reports whether a repository-relative path matches a scope
// pattern: a directory pattern ending in "/" or "/**" matches every path
// below it; any other pattern is a path.Match glob on the whole path.
func InScope(patterns []string, file string) bool {
	for _, pattern := range patterns {
		if prefix, ok := directoryPrefix(pattern); ok {
			if strings.HasPrefix(file, prefix) {
				return true
			}
			continue
		}
		if matched, _ := path.Match(pattern, file); matched {
			return true
		}
	}
	return false
}

// directoryPrefix is the directory a "dir/" or "dir/**" pattern names, with
// its trailing slash.
func directoryPrefix(pattern string) (string, bool) {
	if dir, ok := strings.CutSuffix(pattern, "/**"); ok {
		return dir + "/", true
	}
	return pattern, strings.HasSuffix(pattern, "/")
}

// unsupportedRune reports white space other than a space or a tab, and any
// other control character.
func unsupportedRune(r rune) bool {
	return (unicode.IsSpace(r) || unicode.IsControl(r)) && !strings.ContainsRune(blanks, r)
}

// withoutFrontMatter drops a leading front-matter block as SpecScore spec
// files carry: a `---` first line, then only plain `key: value` lines, then
// a `---` or `...` line. Its closing `---` is not a setext underline and its
// lines are not brief sections. Every skipped line is a plain key line, so
// none of them opened a fence or a heading in scan. Any other content
// between a leading `---` and its closing line (a blank line, a heading, a list, a fence,
// a YAML block value) reports plain false: such a block could hide a Scope
// or Checks section, so the brief is refused rather than read. A first
// `---` that is never closed is ordinary Markdown.
func withoutFrontMatter(lines []line) ([]line, bool) {
	if len(lines) == 0 || lines[0].text != "---" {
		return lines, true
	}
	plain := true
	for index := 1; index < len(lines); index++ {
		switch text := lines[index].text; {
		case text == "---" || text == "...":
			if plain {
				return lines[index+1:], true
			}
			return lines, false
		case !frontMatterPattern.MatchString(text):
			plain = false
		}
	}
	return lines, true
}
