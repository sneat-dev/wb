package taskcheck

import (
	"reflect"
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
	"~~~\ngo build ./...\n\n~~~\n- `  `\n\n" +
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

func TestParseBriefReadsSetextHeadings(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("Fix login\n=========\n\nAcceptance criteria\n-------------------\n\n1. one\n\nScope\n---\n\n- `a/`\n\n- not a heading\n---\n")
	if want := []string{"one"}; !reflect.DeepEqual(brief.Criteria, want) {
		t.Fatalf("criteria = %q", brief.Criteria)
	}
	if want := []string{"a/"}; !reflect.DeepEqual(brief.Scope, want) {
		t.Fatalf("scope = %q", brief.Scope)
	}
	if lines := scan("---\ntext\n"); lines[0].level != 0 {
		t.Fatalf("a rule with nothing above it is a heading: %+v", lines[0])
	}
}

func TestParseBriefKeepsAnUnindentedVerifyParagraphInItsItem(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Acceptance criteria\n\n1. The 403 is gone.\n\n*Verify:* a test logs in.\n\n2. The log says why.\n")
	if want := []string{"The 403 is gone.\n\n*Verify:* a test logs in.", "The log says why."}; !reflect.DeepEqual(brief.Criteria, want) {
		t.Fatalf("criteria = %q", brief.Criteria)
	}
}

func TestParseBriefReadsAListItemsCommandPastAThematicBreak(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Checks\n- Run this command:\n  `go test ./...`\n---\n\n" +
		"- `go build ./...`\n---\n\n" + // the list item itself
		"- `go vet ./...`\n\n  para\n---\n\n" + // an indented paragraph of the item
		"- `gofmt -l .`\n")
	if want := [][]string{{"go", "test", "./..."}, {"go", "build", "./..."}, {"go", "vet", "./..."}, {"gofmt", "-l", "."}}; !reflect.DeepEqual(brief.Checks, want) {
		t.Fatalf("checks = %q", brief.Checks)
	}
}

func TestParseBriefNamesAScopeOrChecksSectionThatNamesNothing(t *testing.T) {
	t.Parallel()
	brief := ParseBrief("## Scope\nThe login package.\n## Checks\nRun the tests, then `go vet ./...`.\n- `wb run --`\n")
	if want := []string{"Scope", "Checks"}; !reflect.DeepEqual(brief.Empty, want) || brief.Checks != nil {
		t.Fatalf("empty = %q, checks %q", brief.Empty, brief.Checks)
	}
	if empty := ParseBrief("# No sections\n").Empty; empty != nil {
		t.Fatalf("empty = %q without the sections", empty)
	}
}

func TestCommandArgvDropsOnlyALeadingWBRun(t *testing.T) {
	t.Parallel()
	for command, want := range map[string][]string{
		"wb run -- go vet ./...":                  {"go", "vet", "./..."},
		"wb run go vet":                           {"go", "vet"},
		"cd sub && wb run -- go vet":              {"cd", "sub", "&&", "go", "vet"},
		`go test -run 'TestA|TestB' ./x`:          {"go", "test", "-run", "TestA|TestB", "./x"},
		`echo "a \"b\" \$c \d" e\ f '' "unclosed`: {"echo", `a "b" $c \d`, "e f", "", "unclosed"},
		"trailing\\":                              {"trailing\\"},
		"go test  ./x":                            {"go", "test", "./x"},
		"wb run --":                               {},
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
