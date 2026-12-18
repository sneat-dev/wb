// Package taskcheck builds the deterministic context of `wb task check`
// (spec/features/task-check): it reads the brief's acceptance criteria,
// declared scope and named checks, canonicalises the diff from base to head,
// collects the `wb run` telemetry at the head, runs the mechanical checks and
// renders the exact text each decision model is sent.
package taskcheck

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"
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
	// Findings are the brief's own mechanical findings: unsupported white
	// space or front matter, a repeated or nested section heading, a Scope
	// or Checks section that names nothing, and a check in shell syntax task
	// check does not read.
	Findings []string
}

var (
	// blanks are the only white space a check may hold.
	blanks            = " \t"
	assignmentPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// tagPattern is an HTML tag in goldmark's output, where every literal <
	// is escaped.
	tagPattern = regexp.MustCompile(`<[^>]*>`)
	// frontMatterPattern is the one line shape front matter may hold.
	frontMatterPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+:( .*)?$`)
)

// sections are the ones a task check reads, named as findings name them.
var sections = []string{"Acceptance criteria", "Scope", "Checks"}

// document is a brief parsed as CommonMark by goldmark, with its source.
type document struct {
	source []byte
	root   ast.Node
}

// entry is a Scope or Checks entry with the line it is on.
type entry struct {
	line int
	text string
}

func (doc document) line(pos int) int      { return bytes.Count(doc.source[:pos], []byte("\n")) + 1 }
func (doc document) lineStart(pos int) int { return bytes.LastIndexByte(doc.source[:pos], '\n') + 1 }

// text is a node's inline text: its text segments, line ends read as
// spaces, as CommonMark renders a code span.
func (doc document) text(node ast.Node) string {
	var text strings.Builder
	_ = ast.Walk(node, func(child ast.Node, entering bool) (ast.WalkStatus, error) {
		if piece, ok := child.(*ast.Text); ok && entering {
			text.WriteString(strings.ReplaceAll(string(piece.Segment.Value(doc.source)), "\n", " "))
		}
		return ast.WalkContinue, nil
	})
	return text.String()
}

// rendered is a node's text as CommonMark shows it: goldmark's HTML for it
// with the tags stripped, so `Ch&#101;cks` reads as the Checks heading a
// reader sees. goldmark decodes entities itself and escapes only & < > and ",
// none of which a section name holds, so nothing needs unescaping.
func (doc document) rendered(node ast.Node) string {
	var out bytes.Buffer
	_ = goldmark.New().Renderer().Render(&out, doc.source, node)
	return tagPattern.ReplaceAllString(out.String(), "")
}

// heading is a node's heading level, 0 for no heading, and the section it
// opens, "" for none.
func (doc document) heading(node ast.Node) (int, string) {
	heading, ok := node.(*ast.Heading)
	if !ok {
		return 0, ""
	}
	name := strings.ToLower(strings.TrimSpace(doc.rendered(heading)))
	if strings.HasPrefix(name, "acceptance criteria") {
		return heading.Level, sections[0]
	}
	return heading.Level, map[string]string{"scope": sections[1], "checks": sections[2]}[name]
}

// section returns the top-level blocks under the first top-level heading
// that matches, up to the next heading (of the same or a higher level for
// Acceptance criteria and Checks), and the byte offset where the section
// ends.
func (doc document) section(want string) ([]ast.Node, int, bool) {
	for node := doc.root.FirstChild(); node != nil; node = node.NextSibling() {
		level, name := doc.heading(node)
		if name != want {
			continue
		}
		var blocks []ast.Node
		for next := node.NextSibling(); next != nil; next = next.NextSibling() {
			// Scope ends at any heading, so a `### Out of scope`
			// sub-heading never widens it; Acceptance criteria and Checks
			// keep their sub-sections, which only add criteria or checks.
			if other, _ := doc.heading(next); other > 0 && (other <= level || want == sections[1]) {
				return blocks, next.Pos(), true
			}
			blocks = append(blocks, next)
		}
		return blocks, len(doc.source), true
	}
	return nil, 0, false
}

// entries reads a Scope or Checks section: the first code span of each list
// item, outside its nested lists and code, and, when fenced is set, each
// non-blank line of a fenced code block that is not a `#` comment.
func (doc document) entries(blocks []ast.Node, fenced bool) []entry {
	var entries []entry
	for _, block := range blocks {
		_ = ast.Walk(block, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
			if !entering {
				return ast.WalkContinue, nil
			}
			switch node := node.(type) {
			case *ast.FencedCodeBlock:
				for index := 0; fenced && index < node.Lines().Len(); index++ {
					segment := node.Lines().At(index)
					if text := strings.Trim(string(segment.Value(doc.source)), blanks+"\n"); text != "" && !strings.HasPrefix(text, "#") {
						entries = append(entries, entry{doc.line(segment.Start), text})
					}
				}
				return ast.WalkSkipChildren, nil
			case *ast.ListItem:
				if span := doc.firstSpan(node); span != nil {
					entries = append(entries, entry{doc.line(span.Pos()), doc.text(span)})
				}
			}
			return ast.WalkContinue, nil
		})
	}
	return entries
}

// firstSpan is a list item's first code span outside its nested lists.
func (doc document) firstSpan(item *ast.ListItem) ast.Node {
	var span ast.Node
	_ = ast.Walk(item, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		switch node.(type) {
		case *ast.List:
			return ast.WalkSkipChildren, nil
		case *ast.CodeSpan:
			span = node
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return span
}

// criteria splits an acceptance-criteria section: one criterion per
// sub-heading when it has any, its title and the blocks up to the next;
// else one per item of its top-level lists, with every block up to the next
// item, so an unindented *Verify:* paragraph stays with its item.
func (doc document) criteria(blocks []ast.Node, end int) []string {
	type cut struct {
		title          string
		from, boundary int
	}
	headed := slices.ContainsFunc(blocks, func(block ast.Node) bool { level, _ := doc.heading(block); return level > 0 })
	var cuts []cut
	for index, block := range blocks {
		switch block := block.(type) {
		case *ast.Heading:
			from := end
			if index+1 < len(blocks) {
				from = doc.lineStart(blocks[index+1].Pos())
			}
			cuts = append(cuts, cut{doc.text(block), from, doc.lineStart(block.Pos())})
		case *ast.List:
			for item := block.FirstChild(); item != nil && !headed; item = item.NextSibling() {
				from := len(doc.source) // an empty item has no text, only its boundary
				if item.FirstChild() != nil {
					from = item.FirstChild().Pos()
				}
				cuts = append(cuts, cut{"", from, doc.lineStart(item.Pos())})
			}
		}
	}
	var texts []string
	for index, current := range cuts {
		to := end
		if index+1 < len(cuts) {
			to = cuts[index+1].boundary
		}
		if text := strings.TrimSpace(current.title + "\n" + string(doc.source[min(current.from, to):to])); text != "" {
			texts = append(texts, text)
		}
	}
	return texts
}

// ParseBrief reads the acceptance criteria, scope and checks of a brief,
// parsed as CommonMark by goldmark (spec/features/task-check#req:brief-parse).
func ParseBrief(text string) Brief {
	var brief Brief
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	// Markdown, the shell and Go disagree on Unicode white space, so a brief
	// holding any but spaces, tabs and line ends, or any other control
	// character, is refused rather than read one way here and another there.
	for index, current := range lines {
		if strings.ContainsFunc(current, unsupportedRune) {
			brief.Findings = append(brief.Findings, fmt.Sprintf("brief-unsupported-whitespace: line %d holds white space other than spaces and tabs, or a control character", index+1))
		}
	}
	if !blankFrontMatter(lines) {
		brief.Findings = append(brief.Findings, "front-matter-unsupported: the brief opens with a --- block holding more than plain key: value lines")
	}
	source := []byte(strings.Join(lines, "\n"))
	doc := document{source, goldmark.New().Parser().Parse(gmtext.NewReader(source))}
	// Only the first top-level heading of a section counts: a second one, or
	// one in a list item or quote, is refused rather than silently unread.
	numbers := map[string][]string{}
	_ = ast.Walk(doc.root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, name := doc.heading(node); entering && name != "" {
			numbers[name] = append(numbers[name], fmt.Sprint(doc.line(node.Pos())))
			if node.Parent() != doc.root {
				brief.Findings = append(brief.Findings, fmt.Sprintf("nested-section: the %s heading on line %d is inside a list item or quote; task check reads only top-level sections", name, doc.line(node.Pos())))
			}
		}
		return ast.WalkContinue, nil
	})
	for _, name := range sections {
		if len(numbers[name]) > 1 {
			brief.Findings = append(brief.Findings, fmt.Sprintf("duplicate-section: the brief has more than one %s heading (lines %s)", name, strings.Join(numbers[name], ", ")))
		}
	}
	if blocks, end, ok := doc.section(sections[0]); ok {
		brief.Criteria = doc.criteria(blocks, end)
	}
	if blocks, _, ok := doc.section("Scope"); ok {
		for _, scope := range doc.entries(blocks, false) {
			if pattern := strings.TrimSpace(scope.text); pattern != "" {
				brief.Scope = append(brief.Scope, strings.TrimPrefix(pattern, "./"))
			}
		}
		if len(brief.Scope) == 0 {
			brief.Findings = append(brief.Findings, emptySection("Scope"))
		}
	}
	if blocks, _, ok := doc.section("Checks"); ok {
		named := len(brief.Findings)
		for _, command := range doc.entries(blocks, true) {
			if unsupported(command.text) {
				brief.Findings = append(brief.Findings, fmt.Sprintf("check-unsupported: the check on line %d uses shell syntax task check does not read (quotes, \\, $, ;, |, redirection, globs, ~, && after anything but a leading cd DIR, or a leading NAME=value)", command.line))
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

// blankFrontMatter blanks, keeping line numbers, a leading front-matter
// block as SpecScore spec files carry: a `---` first line, only plain `key:
// value` lines, then `---` or `...`. Anything else in a closed leading `---`
// block could hide a section, so it reports false and blanks nothing. An
// unclosed first `---` is ordinary Markdown.
func blankFrontMatter(lines []string) bool {
	if lines[0] != "---" {
		return true
	}
	plain := true
	for index := 1; index < len(lines); index++ {
		switch text := lines[index]; {
		case text == "---" || text == "...":
			if plain {
				clear(lines[:index+1])
			}
			return plain
		case !frontMatterPattern.MatchString(text):
			plain = false
		}
	}
	return true
}
