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

func scan(text string) []line {
	var lines []line
	fence := ""
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimLeft(raw, " ")
		if marker := fenceMarker(trimmed); marker != "" && (fence == "" || strings.HasPrefix(trimmed, fence)) {
			if fence == "" {
				fence = marker
			} else {
				fence = ""
			}
			lines = append(lines, line{text: raw, fenced: true})
			continue
		}
		current := line{text: raw, fenced: fence != ""}
		if !current.fenced {
			if match := headingPattern.FindStringSubmatch(raw); match != nil {
				current.level, current.heading = len(match[1]), strings.TrimSpace(match[2])
			}
		}
		lines = append(lines, current)
	}
	return lines
}

func fenceMarker(trimmed string) string {
	for _, marker := range []string{"```", "~~~"} {
		if strings.HasPrefix(trimmed, marker) {
			return marker
		}
	}
	return ""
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
// the smallest list indentation, each with its continuation lines. After a
// blank line, a line indented no deeper than the items that is not an item
// ends the list.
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
	open, blank := false, false
	for _, current := range body {
		match := listItemPattern.FindStringSubmatch(current.text)
		indent := len(current.text) - len(strings.TrimLeft(current.text, " \t"))
		switch {
		case match != nil && !current.fenced && len(match[1]) == top:
			items = append(items, []string{current.text[len(match[0]):]})
			open, blank = true, false
		case !open:
		case strings.TrimSpace(current.text) == "":
			blank = true
			items[len(items)-1] = append(items[len(items)-1], "")
		case blank && indent <= top && !current.fenced:
			open = false
		default:
			blank = false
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
