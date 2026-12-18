package taskcheck

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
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
	if want := []string{"internal/login/", "cmd/*.go", "docs/**"}; !reflect.DeepEqual(brief.Scope, want) {
		t.Fatalf("scope = %q", brief.Scope)
	}
	if want := [][]string{{"go", "test", "./internal/login/"}, {"gofmt", "-l", "."}, {"prose"}, {"go", "build", "./..."}}; !reflect.DeepEqual(brief.Checks, want) {
		t.Fatalf("checks = %q", brief.Checks)
	}
}

func TestParseBriefTakesOneCriterionPerSubHeading(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("# Task\r\n## Acceptance criteria (all must hold)\r\nintro\r\n### AC1 Deterministic\r\nTwo runs agree.\r\n### AC2 Large diffs ###\r\n\r\n## Notes\r\nnone\r\n")
	if want := []string{"AC1 Deterministic\nTwo runs agree.", "AC2 Large diffs"}; !reflect.DeepEqual(brief.Criteria, want) {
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

// SpecScore spec files open with plain key: value front matter: its closing
// --- is not a setext underline and its lines are no section; an unclosed
// first --- is ordinary Markdown.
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
	if late := ParseBrief("Title\n\n---\nkey: value\n---\n"); len(late.Findings) != 1 || !strings.HasPrefix(late.Findings[0], "setext-heading: line 4") {
		t.Fatalf("--- after line 1 is not front matter: %q", late.Findings)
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

// A line that looks blank to Go but not to Markdown (here a lone no-break
// space between a heading and its underline) is refused for the whole brief,
// so the setext heading it would hide is never read as Scope.
func TestParseBriefRefusesUnicodeWhiteSpaceAnywhere(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Scope\n- `internal/login/`\n\nOut of scope\n\u00a0\n------------\n- `internal/admin/`\nend\x1b\r\n")
	want := []string{
		"brief-unsupported-whitespace: line 5 holds white space other than spaces and tabs, or a control character",
		"brief-unsupported-whitespace: line 8 holds white space other than spaces and tabs, or a control character",
		"setext-heading: line 5 is underlined as a setext heading; write headings in ATX form such as ## Out of scope",
	}
	if !reflect.DeepEqual(brief.Findings, want) {
		t.Fatalf("findings = %q", brief.Findings)
	}
	if clean := ParseBrief("## Scope\r\n- `a/`\r\n"); len(clean.Findings) != 0 {
		t.Fatalf("CRLF line ends are findings: %q", clean.Findings)
	}
}

// Only ATX headings count, so any setext heading would hide a section
// boundary (here, Scope would swallow internal/admin/): each is a finding,
// and a thematic break directly under text is refused too.
func TestParseBriefRefusesEverySetextHeading(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Scope\n- `internal/login/`\n\nOut of scope\n------------\n- `internal/admin/`\n\n" +
		"Title\n   ===\n\n---\n```\ntext\n---\n```\nindented\n    ---\n")
	want := []string{
		"setext-heading: line 4 is underlined as a setext heading; write headings in ATX form such as ## Out of scope",
		"setext-heading: line 8 is underlined as a setext heading; write headings in ATX form such as ## Out of scope",
	}
	if !reflect.DeepEqual(brief.Findings, want) {
		t.Fatalf("findings = %q", brief.Findings)
	}
}

func TestParseBriefKeepsAnUnindentedVerifyParagraphInItsItem(t *testing.T) {
	t.Parallel()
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
