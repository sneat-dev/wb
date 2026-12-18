package taskcheck

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/renderer/html"
	gmtext "github.com/yuin/goldmark/text"
)

const listBrief = "# Fix login\n\n" +
	"```sh\n## Scope\n`not/a/scope`\n```\n\n" +
	"## Acceptance criteria\n\n" +
	"1. The 403 is gone.\n" +
	"   *Verify:* a test.\n" +
	"   - nested detail\n\n" +
	"   continued after a blank line\n" +
	"2. The log says why.\n\n" +
	"## Scope\n\n- `./internal/login/` and `cmd/*.go`\n- `docs/**`\n\n```\n`not/a/scope`\n```\n" +
	"## Checks\n\n- `wb run -- go test ./internal/login/`\n- `gofmt -l .`\n" +
	"- Also run, with `prose` after it:\n  `go vet ./...` and `not a check`\n" +
	"~~~\n# build everything\ngo build ./...\n\n~~~\n- `  `\n\n" +
	"## Out of scope\n- anything else\n"

func TestParseBriefReadsTopLevelCriteriaScopeAndChecks(t *testing.T) {
	t.Parallel()
	brief := ParseBrief(listBrief)
	wantCriteria := []string{
		"The 403 is gone.\n   *Verify:* a test.\n   - nested detail\n\n   continued after a blank line",
		"The log says why.",
	}
	if !reflect.DeepEqual(brief.Criteria, wantCriteria) {
		t.Fatalf("criteria = %q", brief.Criteria)
	}
	// One entry per list item: its first code span; the second is prose.
	if want := []string{"internal/login/", "docs/**"}; !reflect.DeepEqual(brief.Scope, want) {
		t.Fatalf("scope = %q", brief.Scope)
	}
	if want := [][]string{{"go", "test", "./internal/login/"}, {"gofmt", "-l", "."}, {"prose"}, {"go", "build", "./..."}}; !reflect.DeepEqual(brief.Checks, want) {
		t.Fatalf("checks = %q", brief.Checks)
	}
}

func TestParseBriefTakesOneCriterionPerSubHeading(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("# Task\r\n## Acceptance criteria (all must hold)\r\nintro\r\n### AC1 Deterministic\r\nTwo runs agree:\r\n- on Linux\r\n- on macOS\r\n### AC2 Large diffs ###\r\n\r\n## Notes\r\nnone\r\n")
	if want := []string{"AC1 Deterministic\nTwo runs agree:\n- on Linux\n- on macOS", "AC2 Large diffs"}; !reflect.DeepEqual(brief.Criteria, want) {
		t.Fatalf("criteria = %q", brief.Criteria)
	}
	if brief.Scope != nil || brief.Checks != nil {
		t.Fatalf("scope %q checks %q from a brief without them", brief.Scope, brief.Checks)
	}
}

func TestParseBriefFindsNoCriteriaWithoutTheSection(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "# Task\nDo it.\n", "## Acceptance criteria\n\nJust prose.\n"} {
		if criteria := ParseBrief(text).Criteria; criteria != nil {
			t.Fatalf("%q: criteria = %q", text, criteria)
		}
	}
}

func TestParseBriefClosesAFenceOnlyOnALongEnoughFenceOfItsOwnCharacter(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("````md\n```\n## Acceptance criteria\n1. example\n```sh\n````\n" +
		"~~~\n```\n## Scope\n- `example/`\n~~~\n" +
		"## Acceptance criteria\n1. real\n## Scope\n- `real/`\n## Acceptance criteria\n1. later\n")
	if want := []string{"real"}; !reflect.DeepEqual(brief.Criteria, want) {
		t.Fatalf("criteria = %q", brief.Criteria)
	}
	if want := []string{"real/"}; !reflect.DeepEqual(brief.Scope, want) {
		t.Fatalf("scope = %q", brief.Scope)
	}
}

// SpecScore spec files open with plain key: value front matter: its lines
// are no section; an unclosed first --- is ordinary Markdown.
func TestParseBriefSkipsLeadingFrontMatter(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("---\ntitle: Add Sub\nstatus: Draft\n---\n## Scope\n- `internal/foo/`\n")
	if len(brief.Findings) != 0 || !reflect.DeepEqual(brief.Scope, []string{"internal/foo/"}) {
		t.Fatalf("front matter: findings %q, scope %q", brief.Findings, brief.Scope)
	}
	if dots := ParseBrief("---\ntitle: Add Sub\n...\n## Scope\n- `internal/foo/`\n"); len(dots.Findings) != 0 || !reflect.DeepEqual(dots.Scope, []string{"internal/foo/"}) {
		t.Fatalf("front matter closed by ...: findings %q, scope %q", dots.Findings, dots.Scope)
	}
	if crlf := ParseBrief("---\r\nstatus: Draft\r\n---\r\n## Scope\r\n- `a/`\r\n"); len(crlf.Findings) != 0 {
		t.Fatalf("CRLF front matter = %q", crlf.Findings)
	}
	if late := ParseBrief("Title\n\n---\nkey: value\n---\n## Scope\n- `a/`\n"); len(late.Findings) != 0 || !reflect.DeepEqual(late.Scope, []string{"a/"}) {
		t.Fatalf("--- after line 1 is ordinary Markdown: %q, scope %q", late.Findings, late.Scope)
	}
	if open := ParseBrief("---\nkey: value\n"); len(open.Findings) != 0 {
		t.Fatalf("an unclosed first --- = %q", open.Findings)
	}
	// A leading --- block that is not plainly front matter could hide a
	// Scope or Checks section (a fence opened inside a YAML block value
	// swallows the rest), so the brief is refused.
	for name, text := range map[string]string{
		"dividers around sections":    "---\n\n## Scope\n- `docs/`\n\n## Checks\n- `go test ./...`\n\n---\n\n## Acceptance criteria\n- Add Sub\n",
		"headings inside":             "---\n## Scope\n- `docs/`\n---\n## Checks\n- `go test ./...`\n",
		"a YAML block value":          "---\ndescription: |\n  Example\n  ~~~sh\n---\n## Checks\n- `go test ./...`\n",
		"a block value closed by ...": "---\ndescription: |\n  ## Scope\n  - `internal/`\n...\n## Scope\n- `docs/`\n## Acceptance criteria\n- Add Sub\n",
	} {
		if brief := ParseBrief(text); !slices.Contains(brief.Findings, "front-matter-unsupported: the brief opens with a --- block holding more than plain key: value lines") {
			t.Fatalf("%s: findings %q", name, brief.Findings)
		}
	}
}

// Only the first matching heading counts, so a later one, even one written
// as an indented heading, is refused instead of silently shadowed.
func TestParseBriefRefusesARepeatedSectionHeading(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Scope\n  ## Scope\n- `internal/`\n## Scope\n- `docs/`\n## Checks\n- `go vet ./...`\n### Checks\n- `go test ./...`\n## Acceptance criteria\n1. One\n")
	want := []string{
		"duplicate-section: the brief has more than one Scope heading (lines 1, 2, 4)",
		"duplicate-section: the brief has more than one Checks heading (lines 6, 8)",
		emptySection("Scope"),
	}
	if !reflect.DeepEqual(brief.Findings, want) {
		t.Fatalf("findings = %q", brief.Findings)
	}
	// Two YAML documents in a row: the second is not front matter, and its
	// block value's indented heading would shadow the real Scope.
	documents := ParseBrief("---\ntitle: Add Sub\n...\n---\ndescription: |\n  ## Scope\n  - `internal/`\n...\n## Scope\n- `docs/`\n## Acceptance criteria\n- Add Sub\n")
	if !slices.Contains(documents.Findings, "duplicate-section: the brief has more than one Scope heading (lines 6, 9)") {
		t.Fatalf("consecutive documents = %q", documents.Findings)
	}
	if again := ParseBrief("## Acceptance criteria\n1. One\n# Acceptance criteria (cont.)\n2. Two\n"); len(again.Findings) != 1 || !strings.HasPrefix(again.Findings[0], "duplicate-section: the brief has more than one Acceptance criteria heading (lines 1, 3)") {
		t.Fatalf("criteria findings = %q", again.Findings)
	}
}

// Headings are counted by their rendered text, so an entity spelling of a
// section name is the same section, repeated or nested.
func TestParseBriefCountsHeadingsByTheirRenderedText(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Scope\n- `a/`\n\n## Sc&#111;pe\n- `b/`\n\n> ## Ch&#101;cks\n")
	want := []string{
		"nested-section: the Checks heading on line 7 is inside a list item or quote; task check reads only top-level sections",
		"duplicate-section: the brief has more than one Scope heading (lines 1, 4)",
	}
	if !reflect.DeepEqual(brief.Findings, want) || !reflect.DeepEqual(brief.Scope, []string{"a/"}) {
		t.Fatalf("findings = %q, scope %q", brief.Findings, brief.Scope)
	}
}

// A section heading inside a list item or quote opens no top-level
// section, so it is refused rather than leaving its entries unread.
func TestParseBriefRefusesASectionHeadingInsideAListItemOrQuote(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Acceptance criteria\n- It works.\n\n- ## Scope\n  - `docs/`\n\n> ## Checks\n> - `go test ./...`\n")
	want := []string{
		"nested-section: the Scope heading on line 4 is inside a list item or quote; task check reads only top-level sections",
		"nested-section: the Checks heading on line 7 is inside a list item or quote; task check reads only top-level sections",
	}
	if !reflect.DeepEqual(brief.Findings, want) || brief.Scope != nil || brief.Checks != nil {
		t.Fatalf("findings = %q, scope %q, checks %q", brief.Findings, brief.Scope, brief.Checks)
	}
}

// A line that looks blank to Go but not to Markdown (here a lone no-break
// space between a heading and its underline) is refused for the whole brief.
func TestParseBriefRefusesUnicodeWhiteSpaceAnywhere(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Scope\n- `internal/login/`\n\nOut of scope\n\u00a0\n------------\n- `internal/admin/`\nend\x1b\r\n")
	want := []string{
		"brief-unsupported-whitespace: line 5 holds white space other than spaces and tabs, or a control character",
		"brief-unsupported-whitespace: line 8 holds white space other than spaces and tabs, or a control character",
	}
	if !reflect.DeepEqual(brief.Findings, want) {
		t.Fatalf("findings = %q", brief.Findings)
	}
	if clean := ParseBrief("## Scope\r\n- `a/`\r\n"); len(clean.Findings) != 0 {
		t.Fatalf("CRLF line ends are findings: %q", clean.Findings)
	}
}

func TestParseBriefKeepsAnUnindentedVerifyParagraphInItsItem(t *testing.T) {
	t.Parallel()
	if empty := ParseBrief("## Acceptance criteria\n1. One\n2.\n3. Three\n").Criteria; !reflect.DeepEqual(empty, []string{"One", "Three"}) {
		t.Fatalf("criteria around an empty item = %q", empty)
	}
	brief := ParseBrief("## Acceptance criteria\n\n1. The 403 is gone.\n\n*Verify:* a test logs in.\n\n2. The log says why.\n")
	if want := []string{"The 403 is gone.\n\n*Verify:* a test logs in.", "The log says why."}; !reflect.DeepEqual(brief.Criteria, want) {
		t.Fatalf("criteria = %q", brief.Criteria)
	}
}

func TestParseBriefNamesAScopeOrChecksSectionThatNamesNothing(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Scope\nThe login package.\n## Checks\nRun the tests, then `go vet ./...`.\n- `wb run --`\n")
	want := []string{emptySection("Scope"), emptySection("Checks")}
	if !reflect.DeepEqual(brief.Findings, want) || brief.Checks != nil || want[1] != "brief-section-empty: the brief's Checks section names nothing; list each entry as a list item's first `code span`" {
		t.Fatalf("findings = %q, checks %q", brief.Findings, brief.Checks)
	}
	if findings := ParseBrief("# No sections\n").Findings; findings != nil {
		t.Fatalf("findings = %q without the sections", findings)
	}
}

// A check split on white space must mean what the shell would run, so shell
// syntax that split would misread is named by line, never echoed.
func TestParseBriefRefusesAShellCheckItCannotSplitByLine(t *testing.T) {
	t.Parallel()
	refused := []string{`go test -run 'A|B'`, `echo "x"`, `a\ b`, `go test $PKG`, `go vet; go test`, `go test | tee`, `go vet && go test`, `cd a && go vet && go test`, `GOFLAGS=-v go test`, `cd a && CGO=0 go test`, `go test ./... > out.txt`, `go test < in`, `ls *.go`, `go test ./pkg?`, `ls ~/x`}
	body := "## Checks\n"
	for _, command := range refused {
		body += "- `" + command + "`\n"
	}
	brief := ParseBrief(body + "- `cd sub && wb run -- go test ./...`\n- `go test -run=A ./...`\n")
	if want := [][]string{{"cd", "sub", "&&", "go", "test", "./..."}, {"go", "test", "-run=A", "./..."}}; !reflect.DeepEqual(brief.Checks, want) {
		t.Fatalf("checks = %q", brief.Checks)
	}
	if len(brief.Findings) != len(refused) {
		t.Fatalf("findings = %q", brief.Findings)
	}
	for index, finding := range brief.Findings {
		if want := fmt.Sprintf("check-unsupported: the check on line %d uses shell syntax", index+2); !strings.HasPrefix(finding, want) || strings.Contains(finding, refused[index]) {
			t.Fatalf("finding %d = %q", index, finding)
		}
	}
	if fenced := ParseBrief("## Checks\n```\n\tgo test\u00a0\n```\n- `python scripts/check\u00a0all.py`\n"); len(fenced.Findings) != 2 || !strings.HasPrefix(fenced.Findings[0], "brief-unsupported-whitespace: line 3") || !strings.HasPrefix(fenced.Findings[1], "brief-unsupported-whitespace: line 5") {
		t.Fatalf("checks holding a non-breaking space = %q, checks %q", fenced.Findings, fenced.Checks)
	}
	if findings := ParseBrief("## Checks\n- `go vet; go test`\n").Findings; len(findings) != 1 || strings.HasPrefix(findings[0], "brief-section-empty") {
		t.Fatalf("an unsupported check alone = %q", findings)
	}
}

func TestCommandArgvDropsOnlyALeadingWBRun(t *testing.T) {
	t.Parallel()
	for command, want := range map[string][]string{
		"wb run -- go vet ./...":     {"go", "vet", "./..."},
		"wb run go vet":              {"go", "vet"},
		"cd sub && wb run -- go vet": {"cd", "sub", "&&", "go", "vet"},
		"go test  ./x":               {"go", "test", "./x"},
		"wb run --":                  {},
	} {
		if got := CommandArgv(command); !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: argv = %q", command, got)
		}
	}
}

func TestInScopeMatchesDirectoriesAndGlobs(t *testing.T) {
	t.Parallel()
	patterns := []string{"internal/login/", "docs/**", "cmd/*.go"}
	for file, want := range map[string]bool{
		"internal/login/a.go":     true,
		"internal/login/x/b.go":   true,
		"docs/a/b.md":             true,
		"cmd/main.go":             true,
		"cmd/sub/main.go":         false,
		"internal/loginx/a.go":    false,
		"README.md":               false,
		"internal/login":          false,
		"docsextra/whatever.md":   false,
		"cmd/main_test.go.backup": false,
	} {
		if got := InScope(patterns, file); got != want {
			t.Fatalf("%s: in scope = %t", file, got)
		}
	}
}

// sectionCases are every brief-parser regression so far, Astra's three
// CommonMark divergences included. Each names the Scope and Checks entries a
// reader of the rendered Markdown sees; no case puts an indented code block
// in Checks, which renders like a fenced one but is no check.
var sectionCases = []struct {
	name   string
	brief  string
	scope  []string
	checks [][]string
}{
	{"fence inside a list item", "## Acceptance criteria\n- Add Sub\n\n## Examples\n- ```md\n  ## Scope\n  - `internal/`\n  ```\n\n## Scope\n- `docs/`\n", []string{"docs/"}, nil},
	{"fence inside a list item, real Scope first", "## Scope\n- `docs/`\n\n## Examples\n- ```md\n  ## Scope\n  - `internal/`\n  ```\n", []string{"docs/"}, nil},
	{"triple backticks as inline code", "## Acceptance criteria\n- Add Sub\n\n```example```\n\n## Scope\n- `docs/`\n", []string{"docs/"}, nil},
	{"a bare ## heading ends the section", "## Scope\n- `docs/`\n\n##\n- `internal/`\n", []string{"docs/"}, nil},
	{"setext Out of scope ends Scope", "## Scope\n- `internal/login/`\n\nOut of scope\n------------\n- `internal/admin/`\n", []string{"internal/login/"}, nil},
	{"setext Checks after another heading", "## Acceptance criteria\n- It works.\n\n## Notes\nChecks\n------\n- `go test ./...`\n", nil, [][]string{{"go", "test", "./..."}}},
	{"thematic break after a list item", "## Checks\n- Run this command:\n  `go test ./...`\n\n---\n\n- `go vet ./...`\n", nil, [][]string{{"go", "test", "./..."}, {"go", "vet", "./..."}}},
	{"long fences of their own character", "````md\n```\n## Scope\n- `example/`\n````\n~~~\n```\n## Checks\n- `go vet`\n~~~\n## Scope\n- `real/`\n## Checks\n~~~sh\n# comment\ngo test ./...\n~~~\n", []string{"real/"}, [][]string{{"go", "test", "./..."}}},
	{"first span per item, nested items too", "## Checks\n- Also run `go vet ./...` and `not a check`\n  - `gofmt -l .`\n", nil, [][]string{{"go", "vet", "./..."}, {"gofmt", "-l", "."}}},
	{"an item whose only span is in its nested item", "## Checks\n- Run these:\n  - `gofmt -l .`\n", nil, [][]string{{"gofmt", "-l", "."}}},
	{"a code span split over lines", "## Checks\n- `go\n  test`\n", nil, [][]string{{"go", "test"}}},
	{"prose spans outside list items", "## Scope\nSee `elsewhere/`.\n- `a/`\n", []string{"a/"}, nil},
	{"a criterion holding a fence of fake items", "## Acceptance criteria\n- One:\n  ```\n  - fake\n  - fake\n  ```\n- Two\n", nil, nil},
	{"a sub-section of Checks adds its checks", "## Checks\n- `wb run -- go test ./...`\n\n### Lint\n- `make lint`\n\n## Notes\n- `not a check`\n", nil, [][]string{{"go", "test", "./..."}, {"make", "lint"}}},
	{"a sub-heading ends Scope", "## Scope\n- `docs/`\n\n### Out of scope\n- `internal/`\n", []string{"docs/"}, nil},
	{"an entity in a setext Checks heading", "## Acceptance criteria\n- Add Sub\n\nCh&#101;cks\n----------\n- `go test ./...`\n", nil, [][]string{{"go", "test", "./..."}}},
	{"an entity in an ATX Scope heading", "## Sc&#111;pe\n- `docs/`\n", []string{"docs/"}, nil},
	{"an escaped closing # keeps a heading from being Checks", "## Checks \\#\n- `go vet ./...`\n\n## Checks #\n- `go test ./...`\n", nil, [][]string{{"go", "test", "./..."}}},
	{"setext sub-headings in criteria", "# Acceptance criteria\nAC1 Fast\n--------\nIt is fast.\n\n### AC2 Small\n- tiny\n- lean\n", nil, nil},
	{"ordered criteria and a lazy paragraph", "## Acceptance criteria\n1) First\n2) Second\n\n*Verify:* a test.\n\n# Next\n- not a criterion\n", nil, nil},
}

func TestParseBriefReadsSectionsAsCommonMarkDoes(t *testing.T) {
	t.Parallel()
	for _, test := range sectionCases {
		brief := ParseBrief(test.brief)
		if !reflect.DeepEqual(brief.Scope, test.scope) || !reflect.DeepEqual(brief.Checks, test.checks) {
			t.Fatalf("%s: scope %q, checks %q, findings %q", test.name, brief.Scope, brief.Checks, brief.Findings)
		}
		if test.name != "long fences of their own character" && len(brief.Findings) != 0 {
			t.Fatalf("%s: findings %q", test.name, brief.Findings)
		}
	}
}

// htmlNode is an element of goldmark's rendered HTML, or its text.
type htmlNode struct {
	name     string
	text     string
	children []*htmlNode
}

func renderTree(t *testing.T, source string) *htmlNode {
	t.Helper()
	var out bytes.Buffer
	if err := goldmark.New(goldmark.WithRendererOptions(html.WithXHTML())).Convert([]byte(source), &out); err != nil {
		t.Fatal(err)
	}
	decoder := xml.NewDecoder(strings.NewReader("<root>" + out.String() + "</root>"))
	decoder.Strict, decoder.Entity = false, xml.HTMLEntity
	stack := []*htmlNode{{name: "doc"}}
	for {
		token, err := decoder.Token()
		if err != nil {
			return stack[0].children[0]
		}
		top := stack[len(stack)-1]
		switch token := token.(type) {
		case xml.StartElement:
			node := &htmlNode{name: token.Name.Local}
			top.children = append(top.children, node)
			stack = append(stack, node)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top.children = append(top.children, &htmlNode{text: string(token)})
		}
	}
}

// elements names a node's child elements, so a list item holding only a
// rule or raw HTML counts as holding something.
func (node *htmlNode) elements() string {
	var names string
	for _, child := range node.children {
		names += child.name
	}
	return names
}

func (node *htmlNode) textContent() string {
	text := node.text
	for _, child := range node.children {
		text += child.textContent()
	}
	return text
}

// headingLevel is an <h1> to <h6> element's level, else 0.
func headingLevel(node *htmlNode) int {
	if len(node.name) == 2 && node.name[0] == 'h' && node.name[1] >= '1' && node.name[1] <= '6' {
		return int(node.name[1] - '0')
	}
	return 0
}

// renderedSection is the top-level rendered blocks under the first heading
// whose text is name (or starts with it, with prefix set, as criteria are
// matched), up to the next heading of the same or a higher level, or, without
// subsections, the next heading of any level.
func renderedSection(root *htmlNode, name string, prefix, subsections bool) []*htmlNode {
	var blocks []*htmlNode
	level := 0
	for _, node := range root.children {
		if current := headingLevel(node); current > 0 {
			if level > 0 && (current <= level || !subsections) {
				break
			}
			if text := strings.ToLower(strings.TrimSpace(node.textContent())); level == 0 && (text == name || prefix && strings.HasPrefix(text, name)) {
				level = current
				continue
			}
		}
		if level > 0 {
			blocks = append(blocks, node)
		}
	}
	return blocks
}

// renderedCriteria counts a criteria section's criteria as the rendered
// HTML shows them: its sub-headings when it has any, else the items of its
// top-level lists that hold anything.
func renderedCriteria(root *htmlNode) int {
	headings, items := 0, 0
	for _, node := range renderedSection(root, "acceptance criteria", true, true) {
		switch {
		case headingLevel(node) > 0:
			headings++
		case node.name == "ul" || node.name == "ol":
			for _, item := range node.children {
				if item.name == "li" && strings.TrimSpace(item.textContent()+item.elements()) != "" {
					items++
				}
			}
		}
	}
	if headings > 0 {
		return headings
	}
	return items
}

// renderedEntries are a section's entries as the rendered HTML shows them:
// per <li>, its first <code> outside nested lists and code blocks, and, for
// Checks, each non-comment line of each <pre>.
func renderedEntries(root *htmlNode, name string, fenced bool) []string {
	var entries []string
	var firstCode func(node *htmlNode) *htmlNode
	firstCode = func(node *htmlNode) *htmlNode {
		for _, child := range node.children {
			switch child.name {
			case "code":
				return child
			case "ul", "ol", "pre":
				continue
			}
			if code := firstCode(child); code != nil {
				return code
			}
		}
		return nil
	}
	var walk func(node *htmlNode)
	walk = func(node *htmlNode) {
		switch node.name {
		case "pre":
			for _, line := range strings.Split(node.textContent(), "\n") {
				if line = strings.Trim(line, " \t"); fenced && line != "" && !strings.HasPrefix(line, "#") {
					entries = append(entries, line)
				}
			}
			return
		case "li":
			if code := firstCode(node); code != nil {
				entries = append(entries, code.textContent())
			}
		}
		for _, child := range node.children {
			walk(child)
		}
	}
	for _, node := range renderedSection(root, name, false, name == "checks") {
		walk(node)
	}
	return entries
}

// The sections ParseBrief reads are the ones goldmark's HTML renderer puts
// under the same headings: this is what "parsed as CommonMark" means.
func TestBriefSectionsMatchTheRenderedHTML(t *testing.T) {
	t.Parallel()
	for _, test := range append(sectionCases, struct {
		name   string
		brief  string
		scope  []string
		checks [][]string
	}{name: "list brief", brief: listBrief}) {
		doc := document{[]byte(test.brief), goldmark.New().Parser().Parse(gmtext.NewReader([]byte(test.brief)))}
		root := renderTree(t, test.brief)
		if ours, rendered := len(ParseBrief(test.brief).Criteria), renderedCriteria(root); ours != rendered {
			t.Fatalf("%s: %d criteria, rendered %d", test.name, ours, rendered)
		}
		for _, named := range []struct {
			name   string
			fenced bool
		}{{"scope", false}, {"checks", true}} {
			var ours []string
			if blocks, _, ok := doc.section(strings.ToUpper(named.name[:1]) + named.name[1:]); ok {
				for _, entry := range doc.entries(blocks, named.fenced) {
					ours = append(ours, entry.text)
				}
			}
			if rendered := renderedEntries(root, named.name, named.fenced); !reflect.DeepEqual(ours, rendered) {
				t.Fatalf("%s %s: ours %q, rendered %q", test.name, named.name, ours, rendered)
			}
		}
	}
}
