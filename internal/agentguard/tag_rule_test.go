package agentguard

import (
	"path/filepath"
	"strings"
	"testing"
)

// newAutoTaggingFixture is newFixture with `agent.autoTags: true` in the
// clone and in its linked worktree. The repository's own setting decides, so
// the machine's global hooks policy is never read.
func newAutoTaggingFixture(t *testing.T) fixture {
	t.Helper()
	repositories := newFixture(t)
	for _, checkout := range []string{repositories.Canonical, repositories.Worktree} {
		writeFile(t, filepath.Join(checkout, ".wb", "hooks.yaml"), "version: 1\nagent:\n  autoTags: true\n")
	}
	return repositories
}

func TestTagRuleAppliesInALinkedWorktree(t *testing.T) {
	t.Parallel()
	repositories := newAutoTaggingFixture(t)
	worktree := repositories.Worktree
	writeFile(t, filepath.Join(repositories.Canonical, ".git", "refs", "heads", "release", "1.2"), strings.Repeat("a", 40)+"\n")
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"creating a tag", "git tag v1.2.3", worktree, true},
		{"pushing a tag", "git -C " + worktree + " push origin v1.2.3", worktree, true},
		{"listing tags", "git tag --sort=-v:refname", worktree, false},
		{"pushing a branch", "git -C " + worktree + " push origin task", worktree, false},
		{"pushing a branch that looks like a version", "git -C " + worktree + " push origin release/1.2", worktree, false},
		{"pushing a tag beside such a branch", "git -C " + worktree + " push origin release/1.2 v1.2.3", worktree, true},
	})
}

func TestTagRuleIgnoresAWorktreeOfAnUnmanagedRepository(t *testing.T) {
	t.Parallel()
	repositories := newAutoTaggingFixture(t)
	call := bashCall("git tag v1.2.3", repositories.Worktree)
	if decision := Inspect(call, Options{ProjectsRoot: t.TempDir()}); decision.Deny {
		t.Fatalf("a worktree of a repository outside the projects root was judged:\n%s", decision.Reason)
	}
	for name, pointer := range map[string]string{
		"a submodule":   "gitdir: /elsewhere/.git/modules/x\n",
		"not a pointer": "x\n",
	} {
		writeFile(t, filepath.Join(repositories.Worktree, ".git"), pointer)
		if decision := Inspect(call, Options{ProjectsRoot: repositories.ProjectsRoot}); decision.Deny {
			t.Fatalf("%s: a checkout with no known repository was judged:\n%s", name, decision.Reason)
		}
	}
}

func TestListingTagsIsNotTagging(t *testing.T) {
	t.Parallel()
	repositories := newAutoTaggingFixture(t)
	clone := repositories.Canonical
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"no arguments", "git tag", clone, false},
		{"--sort", "git tag --sort=-v:refname", clone, false},
		{"--sort with a space", "git tag --sort -v:refname", clone, false},
		{"--contains", "git tag --contains HEAD", clone, false},
		{"-v", "git tag -v v1.2.3", clone, false},
		{"--help", "git tag --help", clone, false},
		{"deleting", "git tag -d v1.2.3", clone, false},
		{"a dry run of a push", "git push --dry-run --tags", clone, false},
		{"an annotated tag", "git tag -a v1.2.3 -m x", clone, true},
		{"moving a tag", "git tag -f v1.2.3", clone, true},
		{"a message that holds a listing flag", "git tag -a -m --list v1.2.3", clone, true},
		{"pushing all tags", "git push --tags", clone, true},
		{"pushing a full tag ref", "git push origin refs/tags/v1.2.3", clone, true},
	})
}
