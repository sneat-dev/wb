package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/cmdcatalog"

	"github.com/spf13/cobra"
)

func TestRootHelpPromotesTheAgentWorktreeJourney(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	help := stdout.String()
	for _, want := range []string{
		"Start isolated work",
		"wb create <task>",
		"Inspect progress",
		"wb worktree summary",
		"Land and clean up",
		"wb land <worktree>",
		"Land an open PR",
		"wb pr land",
		"one wb land call per repository",
		"wb commands --search",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("root help does not contain %q\n%s", want, help)
		}
	}
}

func TestPrimaryWorktreeHelpContainsCopyableExamples(t *testing.T) {
	tests := []struct {
		args  []string
		wants []string
	}{
		{[]string{"worktree", "create", "--help"}, []string{
			"EXAMPLES",
			"wb worktree create improve-login owner/repository",
			"--original-prompt-file -",
			"wb worktree merge",
		}},
		{[]string{"worktree", "merge", "--help"}, []string{
			"EXAMPLES",
			"wb worktree merge . --route auto --cleanup",
			"wb worktree merge prepare",
			"wb worktree merge land",
		}},
	}
	for _, test := range tests {
		var stdout, stderr bytes.Buffer
		if code := run(test.args, &stdout, &stderr); code != exitOK {
			t.Fatalf("run(%q) exit = %d, stderr = %s", test.args, code, stderr.String())
		}
		for _, want := range test.wants {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("run(%q) help does not contain %q\n%s", test.args, want, stdout.String())
			}
		}
	}
}

func TestLeafHelpDoesNotAdvertiseRejectedPersistentFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"repo", "status", "--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "--projects-root") || strings.Contains(stdout.String(), "--filter") {
		t.Fatalf("repo status help advertises rejected root selectors:\n%s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "--non-interactive") {
		t.Fatalf("repo status help omitted supported global flag:\n%s", stdout.String())
	}
}

func TestParentHelpShowsOnlySelectorsSupportedByADescendant(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"worktree", "--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "--org") {
		t.Fatalf("worktree help advertises --org although no descendant supports it:\n%s", stdout.String())
	}
	for _, want := range []string{"--projects-root", "--filter", "--non-interactive"} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("worktree help omitted descendant-supported %s:\n%s", want, stdout.String())
		}
	}
}

func TestEveryRunnableHelpHidesRejectedRootSelectors(t *testing.T) {
	root := newRootCmd()
	cmdcatalog.VisitPublic(root, func(command *cobra.Command) {
		if !command.Runnable() {
			return
		}
		t.Run(strings.ReplaceAll(command.CommandPath(), " ", "/"), func(t *testing.T) {
			args := append(strings.Fields(strings.TrimPrefix(command.CommandPath(), "wb ")), "--help")
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != exitOK {
				t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
			}
			commandID := persistentCommandID(command)
			for flag, support := range persistentFlagSupport {
				if support[commandID] || support["*"] || command.LocalNonPersistentFlags().Lookup(flag) != nil {
					continue
				}
				if helpAdvertisesFlag(stdout.String(), flag) {
					t.Errorf("%s help advertises rejected --%s", command.CommandPath(), flag)
				}
			}
		})
	})
}

func helpAdvertisesFlag(help, name string) bool {
	want := "--" + name
	for _, line := range strings.Split(help, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == want || len(fields) > 1 && fields[1] == want {
			return true
		}
	}
	return false
}

func TestHelpResolvesAUniqueCommandNameAndUnknownTopicsFailUsage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"help", "prepare"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("help prepare exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "wb worktree merge prepare") {
		t.Fatalf("help prepare did not resolve the unique descendant:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"help", "definitely-not-a-command"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("unknown help topic exit = %d, want %d; stdout=%s stderr=%s", code, exitUsage, stdout.String(), stderr.String())
	}
}

func TestCommandSearchFindsTheFinishWorkCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"commands", "--search", "finish work", "--format", "json"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	var document struct {
		SchemaVersion int `json:"schema_version"`
		Commands      []struct {
			Path string `json:"path"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &document); err != nil {
		t.Fatalf("decode command catalog: %v\n%s", err, stdout.String())
	}
	if document.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", document.SchemaVersion)
	}
	if len(document.Commands) == 0 || document.Commands[0].Path != "wb worktree land" {
		t.Fatalf("first command = %+v, want wb worktree land", document.Commands)
	}
}

func TestRedirectedHelpHasNoANSIControlSequences(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("CLICOLOR_FORCE", "")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "\x1b[") {
		t.Fatalf("redirected help contains ANSI escapes: %q", stdout.String())
	}
}

func TestFangHelpSupportsAdaptiveColor(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("CLICOLOR_FORCE", "1")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "\x1b[") {
		t.Fatalf("Fang color-capable help contains no ANSI styling: %q", stdout.String())
	}
}

func TestAgentNonInteractiveModeStripsFangStylingEvenWhenColorIsForced(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("CLICOLOR_FORCE", "1")
	t.Setenv("WB_NON_INTERACTIVE", "1")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "\x1b[") {
		t.Fatalf("WB_NON_INTERACTIVE did not strip Fang styling: %q", stdout.String())
	}
	if got := trimTrailingSpaces(stdout.String()); got != stdout.String() {
		t.Fatalf("stripped help keeps trailing spaces: %q", stdout.String())
	}
}

// Fang pads every help line to a fixed width; in a pipe that was 40% of the
// bytes of a long page (sneat-dev/wb#1192).
func TestPipedHelpHasNoTrailingSpaces(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil,
		{"--help"},
		{"pr"},
		{"pr", "land", "--help"},
		{"worktree", "create", "-h"},
		{"help", "clean"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), "  DOCS\n") {
			t.Fatalf("wb %s: exit = %d, stderr = %s, stdout = %q", strings.Join(args, " "), code, stderr.String(), stdout.String())
		}
		if got := trimTrailingSpaces(stdout.String()); got != stdout.String() {
			t.Errorf("wb %s: piped help is %d bytes, %d of them trailing spaces", strings.Join(args, " "), stdout.Len(), stdout.Len()-len(got))
		}
	}
}

// The command is longer than a help line, which Fang wraps at 118 columns, so
// it is printed with a shell line continuation.
func TestRootHelpPrintsTheCompleteStartCommand(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--help"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	const start = "wb create <task> [owner/repo]... --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>"
	joined := strings.ReplaceAll(stdout.String(), "\\\n", " ")
	for _, line := range strings.Split(joined, "\n") {
		if strings.Join(strings.Fields(line), " ") == start {
			return
		}
	}
	t.Fatalf("root help does not print %q:\n%s", start, stdout.String())
}

func TestFangAdapterDoesNotDuplicateWBErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"definitely-not-a-command"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if count := strings.Count(stderr.String(), "unknown command"); count != 1 {
		t.Fatalf("unknown command rendered %d times, want once: %q", count, stderr.String())
	}
}

func TestUsageErrorsPointToTheNearestHelpPage(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"repo", "status", "--definitely-not-a-flag"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "wb repo status --help") {
		t.Fatalf("nested usage error did not name nearest help page: %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"definitely-not-a-command"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("exit = %d, stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "wb commands --search") {
		t.Fatalf("unknown command did not name intent search: %q", stderr.String())
	}
	if strings.Contains(stderr.String(), `--search "definitely-not-a-command"`) {
		t.Fatalf("unknown command suggests a search that finds nothing: %q", stderr.String())
	}
}

func TestAnUnknownHelpTopicDoesNotSuggestAnEmptySearch(t *testing.T) {
	t.Parallel()
	for topic, want := range map[string]string{
		"definitely-not-a-command": `no command matches "definitely-not-a-command"`,
		"cache":                    "wb commands --search \"cache\"",
	} {
		var stdout, stderr bytes.Buffer
		code := run([]string{"help", topic}, &stdout, &stderr)
		suggested := strings.Contains(stderr.String(), `--search "`+topic+`"`)
		if code != exitUsage || !strings.Contains(stderr.String(), want) || suggested != (topic == "cache") {
			t.Errorf("wb help %s: exit %d, stderr %q", topic, code, stderr.String())
		}
	}
}

// There is no wb cache command and no alias (founder, 2026-11-27): an agent
// that types wb cache prune gets the unknown-command hint, and the search the
// hint names lists wb disk prune first.
func TestCachePruneHintLeadsToDiskPrune(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"cache", "prune"}, &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), `wb commands --search "cache"`) {
		t.Fatalf("wb cache prune exit %d stderr %q", code, stderr.String())
	}
	stdout.Reset()
	if code := run([]string{"commands", "--search", "cache", "--format", "json"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("search exit = %d, stderr = %s", code, stderr.String())
	}
	var document struct {
		Commands []struct {
			Path string `json:"path"`
		} `json:"commands"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &document); err != nil || len(document.Commands) == 0 || document.Commands[0].Path != "wb disk prune" {
		t.Fatalf("search = %#v, %v", document.Commands, err)
	}
}
