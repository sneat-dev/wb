package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// commandGroups returns the path of every command below root that only groups
// subcommands: it has no action of its own.
func commandGroups(root *cobra.Command) [][]string {
	root.InitDefaultCompletionCmd()
	var groups [][]string
	var walk func(*cobra.Command)
	walk = func(parent *cobra.Command) {
		for _, command := range parent.Commands() {
			if command.HasSubCommands() && !command.Runnable() {
				groups = append(groups, strings.Fields(persistentCommandID(command)))
			}
			walk(command)
		}
	}
	walk(root)
	return groups
}

// An unknown subcommand used to print the group's help and exit 0, so
// `wb pr merge 5 && next-step` ran next-step (sneat-dev/wb#1168).
func TestEveryCommandGroupRejectsAnUnknownSubcommand(t *testing.T) {
	t.Parallel()
	groups := commandGroups(newRootCmd())
	if len(groups) < 30 {
		t.Fatalf("found %d command groups, want the whole tree", len(groups))
	}
	for _, group := range groups {
		path := strings.Join(group, " ")
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			want := exitUsage
			if path == "hooks agent" {
				// Exit 2 blocks an agent's tool call.
				want = exitFindings
			}
			var stdout, stderr bytes.Buffer
			code := run(append(append([]string(nil), group...), "no-such-subcommand", "5"), &stdout, &stderr)
			if code != want || stdout.Len() != 0 {
				t.Errorf("unknown subcommand: exit %d, want %d; stdout %q", code, want, stdout.String())
			}
			for _, text := range []string{`unknown command "no-such-subcommand" for "wb ` + path + `"`, "run `wb " + path + " --help`"} {
				if !strings.Contains(stderr.String(), text) {
					t.Errorf("stderr lacks %q: %q", text, stderr.String())
				}
			}

			stdout.Reset()
			stderr.Reset()
			if code := run(group, &stdout, &stderr); code != exitOK || !strings.Contains(stdout.String(), "USAGE") || stderr.Len() != 0 {
				t.Errorf("bare group: exit %d, stdout %q, stderr %q; want its help and exit 0", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestAnUnknownSubcommandIsRejectedBehindAnAliasOrARootFlag(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"streams", "no-such-subcommand"},
		{"--non-interactive", "pr", "merge", "5"},
		{"pr", "--non-interactive", "merge", "5"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "unknown command") {
			t.Errorf("wb %s: exit %d, stderr %q", strings.Join(args, " "), code, stderr.String())
		}
	}
}

// An agent harness reads exit 2 from a tool-call hook as "block this call", so
// a mistyped hook command must not stop every tool call on the machine.
func TestNothingOnTheAgentHookPathExitsWithTheUsageCode(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"hooks", "agent", "pre-tool-used"},
		{"hooks", "agent", "--no-such-flag"},
		{"hooks", "agent", "pre-tool-use", "--no-such-flag"},
		{"hooks", "agent", "pre-tool-use", "unexpected"},
		{"--filter", "x", "hooks", "agent", "pre-tool-use"},
		{"hooks", "agent", "install", "--no-such-flag"},
		// Cobra reads the word after an unknown flag as its value, so for
		// these it finds another command than the hook that was meant.
		{"hooks", "--non-interactiv", "agent", "pre-tool-use"},
		{"hooks", "agent", "--non-interactiv", "pre-tool-use"},
		{"hooks", "--filte", "x", "agent", "pre-tool-use"},
		{"--non-interactiv", "hooks", "agent", "pre-tool-use"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != exitFindings || !strings.Contains(stderr.String(), "error: ") {
			t.Errorf("wb %s: exit %d, want %d; stderr %q", strings.Join(args, " "), code, exitFindings, stderr.String())
		}
	}
}

func TestOtherCommandsKeepTheUsageCodeNextToTheWordsOfTheAgentHook(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"hooks", "no-such-subcommand", "agent"},
		{"hooks", "lint", "agent", "--no-such-flag"},
		{"commands", "--search", "hooks", "agent"},
		{"agent", "--no-such-flag"},
		{"no-such-command", "agent"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != exitUsage {
			t.Errorf("wb %s: exit %d, want %d; stderr %q", strings.Join(args, " "), code, exitUsage, stderr.String())
		}
	}
}

// A rejected --format value exited 1, the code for findings, wherever the
// command itself checked it.
func TestARejectedFormatIsAUsageError(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"commands", "--format", "xml"},
		{"worktree", "list", "--format", "xml"},
		{"session", "list", "--format", "xml"},
		{"dashboard", "--json", "--format", "xml"},
		{"deps", "set", "go", "example.com/lib@v1.0.0", "--format", "xml"},
		{"deps", "bump", "go", "--fleet", "--format", "xml"},
		{"deps", "drift", "--format", "xml"},
		{"deps", "graph", "--format", "xml"},
		{"deps", "peers", "@acme/lib", "--format", "xml"},
		{"migrate", "spec.hcl", "root", "--apply", "--format", "xml"},
		{"layout", "audit", "--format", "xml"},
		{"layout", "clean", "--apply", "--format", "xml"},
		{"fleet", "--format", "xml"},
		{"fleet", "overview", "--format", "xml"},
		{"fleet", "stats", "--format", "xml"},
		{"fleet", "prs", "--format", "xml"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != exitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), "xml") {
			t.Errorf("wb %s: exit %d, stdout %q, stderr %q", strings.Join(args, " "), code, stdout.String(), stderr.String())
		}
	}
}
