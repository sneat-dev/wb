// Package taskcheck builds the deterministic context of `wb task check`
// (spec/features/task-check): it reads the brief's acceptance criteria,
// declared scope and named checks, canonicalises the diff from base to head,
// collects the `wb run` telemetry at the head, runs the mechanical checks and
// renders the exact text each decision model is sent.
package taskcheck

import (
	"path"
	"regexp"
	"strings"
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
}

var (
	headingPattern    = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	setextPattern     = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)
	fencePattern      = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	listItemPattern   = regexp.MustCompile(`^([ \t]*)(?:\d+[.)]|[-*+])[ \t]+`)
	inlineCodePattern = regexp.MustCompile("`([^`\n]+)`")
)

// line is one line of the brief outside a fenced code block, or inside one.
type line struct {
	text    string
	fenced  bool
	level   int // heading level, 0 when not a heading
	heading string
}

// scan splits a brief into lines, marking fenced code and headings as
// CommonMark does: a fence closes only on a fence of its own character at
// least as long, with nothing after it; ATX and setext headings count, and
// neither inside a fence.
func scan(text string) []line {
	var lines []line
	fence := ""
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		current := line{text: raw, fenced: fence != ""}
		marker := fencePattern.FindStringSubmatch(raw)
		switch {
		case fence == "" && marker != nil:
			fence, current.fenced = marker[1], true
		case fence != "":
			if marker != nil && marker[1][0] == fence[0] && len(marker[1]) >= len(fence) && strings.TrimSpace(raw[len(marker[0]):]) == "" {
				fence = ""
			}
		default:
			if match := headingPattern.FindStringSubmatch(raw); match != nil {
				current.level, current.heading = len(match[1]), strings.TrimSpace(match[2])
			} else if match := setextPattern.FindStringSubmatch(raw); match != nil && setextText(lines) {
				previous := &lines[len(lines)-1]
				previous.level, previous.heading = 2, strings.TrimSpace(previous.text)
				if match[1][0] == '=' {
					previous.level = 1
				}
				current.text = ""
			}
		}
		lines = append(lines, current)
	}
	return lines
}

// setextText reports whether the last line can be the text of a setext
// heading: a plain paragraph line, not a list item or code.
func setextText(lines []line) bool {
	if len(lines) == 0 {
		return false
	}
	previous := lines[len(lines)-1]
	text := previous.text
	return !previous.fenced && previous.level == 0 && strings.TrimSpace(text) != "" &&
		!strings.HasPrefix(text, "    ") && !strings.HasPrefix(text, "\t") && !listItemPattern.MatchString(text)
}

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
	if body, _, ok := section(lines, func(heading string) bool { return strings.HasPrefix(heading, "acceptance criteria") }); ok {
		brief.Criteria = criteria(body)
	}
	if body, _, ok := section(lines, func(heading string) bool { return heading == "scope" }); ok {
		for _, span := range codeSpans(body) {
			brief.Scope = append(brief.Scope, strings.TrimPrefix(span, "./"))
		}
	}
	if body, _, ok := section(lines, func(heading string) bool { return heading == "checks" }); ok {
		for _, span := range codeSpans(body) {
			if argv := CommandArgv(span); len(argv) > 0 {
				brief.Checks = append(brief.Checks, argv)
			}
		}
	}
	return brief
}

// CommandArgv is the argument vector `wb run --` receives for a command the
// brief names: split on white space, a leading `wb run --` dropped.
func CommandArgv(command string) []string {
	fields := strings.Fields(command)
	if len(fields) >= 3 && fields[0] == "wb" && fields[1] == "run" && fields[2] == "--" {
		fields = fields[3:]
	}
	return fields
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
