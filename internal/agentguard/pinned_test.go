package agentguard

import (
	"strings"
	"testing"
)

// unpinnedIncidentCommand is the 2026-09-10 occurrence of lesson
// worktree-isolation-includes-ambient-resources: a chain meant for one
// worktree ran in another after a sibling call's cd, `git add` failed there,
// and the `;` let `git push` publish an empty branch.
const unpinnedIncidentCommand = "git add apps/web/src/app.ts; git commit -m 'fix: app'; git push -u origin fix-app"

func TestBashRefusesAnUnpinnedGitWriteInALinkedWorktree(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	commands := []struct {
		name    string
		command string
		refused string
	}{
		{"the 2026-09-10 incident shape", unpinnedIncidentCommand, "git add"},
		{"commit alone", "git commit -m x", "git commit"},
		{"push alone", "git push origin task", "git push"},
		{"add then commit with &&", "git add -A && git commit -m x", "git add"},
		{"a relative cd does not pin", "cd backstage && git commit -m x", "git commit"},
		{"cd - goes back to an unknown place", "cd /tmp && cd - && git push", "git push"},
		{"a cd inside a subshell is gone after it", "(cd /tmp && make); git commit -m x", "git commit"},
		{"a relative -C does not pin", "git -C ../wb push", "git push"},
		{"a cd after the write is too late", "git push; cd /tmp", "git push"},
		{"environment prefix", "GIT_TRACE=1 git commit -m x", "git commit"},
		{"an assignment of its own does not pin", "msg=fix; git commit -m \"$msg\"", "git commit"},
		{"global options before the verb", "git -c color.ui=never commit -m x", "git commit"},
	}
	for _, testCase := range commands {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Worktree), Options{ProjectsRoot: repositories.ProjectsRoot})
			if !decision.Deny {
				t.Fatalf("Inspect(%q) allowed a git write that does not name its checkout", testCase.command)
			}
			if !strings.Contains(decision.Reason, "`"+testCase.refused+"`") {
				t.Errorf("refusal for %q does not name %q:\n%s", testCase.command, testCase.refused, decision.Reason)
			}
		})
	}
}

func TestBashAllowsAGitWriteThatNamesItsCheckout(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	commands := []struct {
		name    string
		command string
	}{
		{"leading absolute cd with &&", "cd " + repositories.Worktree + " && git add -A && git commit -m x && git push"},
		{"leading absolute cd with ;", "cd " + repositories.Worktree + "; git push"},
		{"cd through a variable", `cd "$WT" && git commit -m x`},
		{"cd to a home-relative path", "cd ~/projects/wb && git push"},
		{"bare cd goes home", "cd && git -C projects/wb push"},
		{"cd with an option", "cd -P " + repositories.Worktree + " && git push"},
		{"pushd", "pushd " + repositories.Worktree + " && git push"},
		{"relative cd after an absolute one", "cd /tmp && cd wb && git commit -m x"},
		{"cd inside the same subshell", "(cd " + repositories.Worktree + " && git push)"},
		{"git -C absolute", "git -C " + repositories.Worktree + " commit -m x"},
		{"git -C through a variable", `git -C "$WT" push`},
		{"git --git-dir= absolute", "git --git-dir=/tmp/wb/.git --work-tree=/tmp/wb add -A"},
		{"git --work-tree absolute as its own word", "git --work-tree /tmp/wb add -A"},
		{"help", "git commit --help"},
		{"push dry run", "git push -n origin task"},
		{"push dry run spelled out", "git push --dry-run origin task"},
		{"add dry run", "git add -n ."},
		{"reads are not watched", "git status && git log --oneline -3 && git diff"},
		{"fetch is not watched", "git fetch origin"},
		{"git as an argument", "echo git push"},
	}
	for _, testCase := range commands {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Worktree), Options{ProjectsRoot: repositories.ProjectsRoot})
			if decision.Deny {
				t.Fatalf("Inspect(%q) refused a git call that names its checkout or writes nothing:\n%s", testCase.command, decision.Reason)
			}
		})
	}
}

func TestUnpinnedGitWritesAreJudgedOnlyInALinkedWorktree(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for name, cwd := range map[string]string{
		"a canonical clone, whose own policy decides": repositories.Canonical,
		"a foreign primary checkout":                  repositories.Foreign,
		"a directory outside any checkout":            t.TempDir(),
		"no working directory":                        "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall("git push origin main", cwd), Options{ProjectsRoot: repositories.ProjectsRoot})
			if decision.Deny {
				t.Fatalf("an unpinned push from %s was refused:\n%s", name, decision.Reason)
			}
		})
	}
	decision := Inspect(bashCall("git push origin task", repositories.Nested), Options{ProjectsRoot: repositories.ProjectsRoot})
	if !decision.Deny {
		t.Fatal("an unpinned push from a nested linked worktree was allowed")
	}
}

func TestUnpinnedGitRefusalNamesTheFixAndTheCurrentCheckout(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	decision := Inspect(bashCall(unpinnedIncidentCommand, repositories.Worktree), Options{ProjectsRoot: repositories.ProjectsRoot})
	if !decision.Deny {
		t.Fatal("the incident command was allowed")
	}
	for _, want := range []string{
		"does not name its checkout",
		"shared between tool calls",
		"cd /absolute/path/to/checkout && git add ...",
		"git -C /absolute/path/to/checkout add ...",
		"The shell is now in " + repositories.Worktree,
	} {
		if !strings.Contains(decision.Reason, want) {
			t.Errorf("refusal does not say %q:\n%s", want, decision.Reason)
		}
	}
}
