package agentguard

import (
	_ "embed"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// baseDecisions holds one command per line behind the two answers the guard gave
// before sneat-dev/wb#1186: started in a canonical clone, and in a managed
// worktree of it. @C is the clone, @W the worktree, @F a repository WB does not
// manage and <NL> a line break. The answers were recorded with a build whose
// guard is the one of 60ef4253. Do not edit them to make this test pass.
//
//go:embed testdata/base_decisions.tsv
var baseDecisions string

// liftedRefusals are the only answers that differ from the base: the checkout a
// command starts in, and the command. Each was refused, or sent to the
// heavy-work queue, by mistake, and is allowed now.
var liftedRefusals = []string{
	// The value of an attached commit option is no flag.
	"clone\tgit -C @W commit -m\"one line\"",
	"worktree\tgit -C @W commit -m\"one line\"",
	"clone\tgit -C @W commit -Fnotes.txt",
	"worktree\tgit -C @W commit -Fnotes.txt",
	"clone\tgit -C @W commit -uno -m x",
	"worktree\tgit -C @W commit -uno -m x",
	// Git that changes nothing.
	"clone\tgit add --dry-run .",
	"clone\tgit add -n .",
	"clone\tgit add -v -n -- README.md",
	"clone\tgit add -n -- -x --edit",
	"clone\tgit commit --help",
	"clone\tgit sparse-checkout list",
	"clone\tgit tag",
	// Commands that only print are no heavy work.
	"worktree\tgo doc build",
	"worktree\tgo doc build && echo ok",
	"worktree\tgolangci-lint --version",
	"worktree\tgolangci-lint --version && echo ok",
	"worktree\tpytest --version",
	"worktree\tnpx vitest --version",
	// A cd in parentheses ends with them.
	"worktree\t(cd @C && git log -1); touch notes",
	"worktree\t(cd @C && git log -1) && touch notes",
	"worktree\t(cd @C && git log -1)<NL>touch notes",
}

// TestGuardKeepsTheAnswersOfTheBase compares the guard with its recorded earlier
// answers. The one difference it accepts is a listed command that is allowed now.
func TestGuardKeepsTheAnswersOfTheBase(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	if err := os.MkdirAll(filepath.Join(repositories.Canonical, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repositories.Worktree, ".wb", "local", "manifest.yaml"), "schema_version: 1\n")
	checkouts := []struct{ name, path string }{{"clone", repositories.Canonical}, {"worktree", repositories.Worktree}}
	for _, checkout := range checkouts {
		writeFile(t, filepath.Join(checkout.path, ".wb", "hooks.yaml"), "version: 1\nagent:\n  autoTags: true\n")
	}
	places := strings.NewReplacer("@C", repositories.Canonical, "@W", repositories.Worktree, "@F", repositories.Foreign, "<NL>", "\n")
	expected := make(map[string]bool)
	for _, lifted := range liftedRefusals {
		expected[lifted] = true
	}
	for line := range strings.Lines(baseDecisions) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 3)
		for index, checkout := range checkouts {
			before, now, key := fields[index], "allow", checkout.name+"\t"+fields[2]
			decision := Inspect(bashCall(places.Replace(fields[2]), checkout.path), Options{ProjectsRoot: repositories.ProjectsRoot})
			switch {
			case decision.Deny:
				now = "deny"
			case decision.RewriteCommand != "":
				now = "rewrite"
			}
			if now != before && (now != "allow" || !expected[key]) {
				t.Errorf("%q: the base answered %s, now it is %s\n%s", key, before, now, decision.Reason)
			}
			if now != before {
				delete(expected, key)
			}
		}
	}
	for key := range expected {
		t.Errorf("%q is listed as lifted, but its answer is the one of the base", key)
	}
}

// TestParenthesesAreReadOnlyFromAKnownDirectory pins that a line keeps the
// base's refusal when nobody knows where it starts.
func TestParenthesesAreReadOnlyFromAKnownDirectory(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	command := "(cd " + repositories.Canonical + " && git log -1); touch notes"
	if !Inspect(bashCall(command, ""), Options{ProjectsRoot: repositories.ProjectsRoot}).Deny {
		t.Fatal("a line that starts in an unknown directory lost its refusal")
	}
}
