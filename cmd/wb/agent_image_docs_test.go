package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readRepoFile(t *testing.T, elements ...string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, elements...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestAC_docs_and_website_match_the_release checks the wb side of the AC: the
// docs page, the README, the capability rows and the flag matrix. The website
// side is checked by sneat-dev/workbench-web (scripts/check-agent-containers.mjs
// and its redirect test), because the page lives in that repository.
func TestAC_docs_and_website_match_the_release(t *testing.T) {
	docs := readRepoFile(t, "docs", "agent-container-image.md")
	text := strings.Join(strings.Fields(strings.ToLower(docs)), " ")
	for _, want := range []string{
		"credentials", "host home", "only the worktree", "cgroup limits", // the four differences
		"shared build host", "mounted content is readable", "not network-isolated", // the example and both limits
		"https://sneat.dev/workbench/agent-containers/", // the link to the website page
		"does not prove an image is secret-free", "no registry",
		"the receipt", "docker-buildx", "container.env-unexpected", "`missing`", "`stale`", "`invalid`",
		"agents.providers", "profiles:", "task_types:", "agents.execution",
	} {
		if !strings.Contains(text, strings.ToLower(want)) {
			t.Errorf("docs/agent-container-image.md does not mention %q", want)
		}
	}
	for _, banned := range []string{"only one credential", "the worker sees only"} {
		if strings.Contains(text, banned) {
			t.Errorf("docs/agent-container-image.md claims %q", banned)
		}
	}
	// The published page uses an anonymised example host: no real fleet host,
	// address, user home or secret file.
	for _, private := range []string{"cup1ai", "62.83.103.112", "/home/ai", "secrets/deepseek"} {
		if strings.Contains(text, private) {
			t.Errorf("docs/agent-container-image.md names private host detail %q", private)
		}
	}

	readme := readRepoFile(t, "README.md")
	if strings.Contains(readme, "there are no image-build steps") {
		t.Error("the README still says WB has no image-build steps")
	}
	if !strings.Contains(readme, "docs/agent-container-image.md") || !strings.Contains(readme, "wb agent image build") {
		t.Error("the README's Mandatory Linux-container execution section does not link the docs page")
	}

	for _, id := range []string{"wb.agent.image.build", "wb.agent.image.verify"} {
		if !strings.Contains(readRepoFile(t, "ai", "capabilities.json"), `"id": "`+id+`"`) {
			t.Errorf("ai/capabilities.json has no row %s", id)
		}
	}
	matrix := readRepoFile(t, "docs", "cli-flag-matrix.md")
	if !strings.Contains(matrix, "`agent image build`, `agent image verify`") {
		t.Error("docs/cli-flag-matrix.md has no line for both leaves")
	}

	// Every wb command in the docs parses against this binary's command tree,
	// with only flags the leaf really has.
	root := newRootCmd()
	commandLine := regexp.MustCompile("(?m)^\\s*(wb (?:agent|[a-z]+)[^`#\\n]*?)\\s*(?:#.*)?$")
	checked := 0
	for _, match := range commandLine.FindAllStringSubmatch(docs, -1) {
		line := strings.TrimSpace(match[1])
		if strings.ContainsAny(line, "<") && !strings.Contains(line, "sha256:<64 hex>") && !strings.Contains(line, "<run-id>") && !strings.Contains(line, "<a small real change>") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "wb "))
		var args []string
		for _, field := range fields {
			args = append(args, strings.Trim(field, `"`))
		}
		command, remaining, err := root.Find(args)
		if err != nil || command == root || (command.HasSubCommands() && len(remaining) == 0 && !command.Runnable()) {
			t.Errorf("docs command %q does not resolve to a leaf: %v", line, err)
			continue
		}
		for _, arg := range remaining {
			if flag, ok := strings.CutPrefix(arg, "--"); ok && command.Flags().Lookup(strings.SplitN(flag, "=", 2)[0]) == nil && command.InheritedFlags().Lookup(strings.SplitN(flag, "=", 2)[0]) == nil {
				t.Errorf("docs command %q uses --%s, which %s does not have", line, flag, command.CommandPath())
			}
		}
		checked++
	}
	if checked < 6 {
		t.Fatalf("only %d docs commands were checked", checked)
	}
	for _, leaf := range [][]string{{"agent", "image", "build"}, {"agent", "image", "verify"}} {
		command, _, err := root.Find(leaf)
		if err != nil || command.Name() != leaf[2] {
			t.Fatalf("%v is not a command: %v", leaf, err)
		}
		if command.Flags().Lookup("to") != nil {
			t.Errorf("%s has a --to flag", command.CommandPath())
		}
	}
}
