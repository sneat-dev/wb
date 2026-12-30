package cmdcatalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func runCommandsSearch(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	root, _ := commandsTestRoot()
	root.SilenceUsage, root.SilenceErrors = true, true
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(append([]string{"commands"}, args...))
	err = root.Execute()
	return out.String(), errOut.String(), err
}

func TestASearchThatFindsNothingSaysSo(t *testing.T) {
	t.Parallel()
	stdout, stderr, err := runCommandsSearch(t, "--search", "doctor fleet")
	if err != nil || stdout != "" || !strings.Contains(stderr, `no command matches "doctor fleet"`) {
		t.Fatalf("empty search: stdout %q, stderr %q, err %v", stdout, stderr, err)
	}
	stdout, stderr, err = runCommandsSearch(t, "--search", "doctor", "--format", "json")
	var catalog Catalog
	if err != nil || stderr != "" || json.Unmarshal([]byte(stdout), &catalog) != nil || catalog.Commands == nil || len(catalog.Commands) != 0 {
		t.Fatalf("empty JSON search: stdout %q, stderr %q, err %v", stdout, stderr, err)
	}
	if _, stderr, err = runCommandsSearch(t, "--search", "ping"); err != nil || stderr != "" {
		t.Fatalf("a search with a match: stderr %q, err %v", stderr, err)
	}
}

func TestSearchLimitKeepsTheBestMatches(t *testing.T) {
	t.Parallel()
	all, _, err := runCommandsSearch(t, "--search", "p")
	if err != nil || strings.Count(all, "\n") != 2 {
		t.Fatalf("search without a limit = %q, %v; want both commands", all, err)
	}
	first := strings.SplitAfter(all, "\n")[0]
	for _, args := range [][]string{{"--limit", "1"}, {"--limit", "2"}, {"--limit", "3"}} {
		want := all
		if args[1] == "1" {
			want = first
		}
		if got, _, err := runCommandsSearch(t, append(args, "--search", "p")...); err != nil || got != want {
			t.Errorf("%v = %q, %v; want %q", args, got, err, want)
		}
	}
	document, _, err := runCommandsSearch(t, "--search", "p", "--limit", "1", "--format", "json")
	var catalog Catalog
	if err != nil || json.Unmarshal([]byte(document), &catalog) != nil || len(catalog.Commands) != 1 {
		t.Fatalf("limited JSON search = %q, %v", document, err)
	}
}

func TestALimitWithoutASearchOrBelowOneIsRejected(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--limit", "5"},
		{"--search", "p", "--limit", "0"},
		{"--search", "p", "--limit", "-1"},
	} {
		if stdout, _, err := runCommandsSearch(t, args...); !errors.Is(err, errSearchLimit) || stdout != "" {
			t.Errorf("%v: stdout %q, err %v", args, stdout, err)
		}
	}
}
