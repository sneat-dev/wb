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

func inspectInWorktree(t *testing.T, repositories fixture, command string) Decision {
	t.Helper()
	return Inspect(bashCall(command, repositories.Worktree), Options{ProjectsRoot: repositories.ProjectsRoot})
}

func TestGitHelpOrVersionBeforeTheVerbIsNeverRefused(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{
		"git --help push | head", "git -h push | head", "git --version push", "git -v commit",
		"git --help commit", "git -h add", "git -C /tmp/r --help push | head", "git -c color.ui=never -h commit",
	} {
		if decision := inspectInWorktree(t, repositories, command); decision.Deny {
			t.Errorf("Inspect(%q) refused a call that only prints git's help or version:\n%s", command, decision.Reason)
		}
	}
}

func TestACdThatDidNotMoveThisShellDoesNotPinTheGitWriteAfterIt(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{
		"cd /abs | cat; git push",
		"echo x | cd /abs; git push",
		"cd /abs & git push",
		"{ cd /abs; } | cat; git push",
		"{ cd /abs; } & git push",
		"f() { cd /abs; }; git push",
		"false && cd /abs; git push",
		"if false; then cd /abs; fi; git push",
		"cd /abs || git push",
		"test -d /abs && cd /abs || git push",
		"(cd /abs && true) && git push",
		"cd /tmp && pushd; git push",
		"cd /tmp && pushd +1; git push",
		"cd /tmp && cd -1; git push",
		"pushd -n /abs && git push",
		"pushd /abs && make && popd && git push",
		"pushd /abs; popd; git push",
		`x="$(cd /abs)"; git push`,
	} {
		if decision := inspectInWorktree(t, repositories, command); !decision.Deny {
			t.Errorf("Inspect(%q) treated a cd that never moved this shell as pinning the git write", command)
		}
	}
}

func TestACdThatCertainlyRanBeforeTheGitWritePinsIt(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{
		"test -f x && cd /abs && git commit -m x",
		"if true; then cd /abs && git push; fi",
		"cd /abs && if true; then cd sub; fi; git push",
		"{ cd /abs; }; git push",
		"{ cd /abs; git push; } 2>&1",
		"pushd /abs && git push",
		"cd /abs && pushd -n /other && git push",
		"cd -- /abs && git push",
	} {
		if decision := inspectInWorktree(t, repositories, command); decision.Deny {
			t.Errorf("Inspect(%q) refused a git write a cd had already pinned:\n%s", command, decision.Reason)
		}
	}
}

func TestAValueThatLooksLikeHelpOrADryRunDoesNotExemptAnUnpinnedWrite(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{
		"git add -- -newfile.txt",
		"git commit -m --help",
		"git commit -m -h",
		"git commit --message --dry-run",
		"git push -ono-ci origin task",
		"git push -o --dry-run origin task",
		"git push --push-option -n origin task",
	} {
		if decision := inspectInWorktree(t, repositories, command); !decision.Deny {
			t.Errorf("Inspect(%q) read an option's value as help or a dry run and let an unpinned write through", command)
		}
	}
}

func TestAGitWriteInsideAQuotedSubstitutionMustNameItsCheckout(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{
		`out="$(git push origin task 2>&1)"`,
		"msg=\"`git commit -m fix 2>&1`\"",
	} {
		if decision := inspectInWorktree(t, repositories, command); !decision.Deny {
			t.Errorf("Inspect(%q) allowed an unpinned git write inside a quoted substitution", command)
		}
	}
	for _, command := range []string{
		`out="$(cd /abs && git push origin task 2>&1)"`,
		`cd /abs && out="$(git push origin task 2>&1)"`,
	} {
		if decision := inspectInWorktree(t, repositories, command); decision.Deny {
			t.Errorf("Inspect(%q) refused a pinned git write inside a quoted substitution:\n%s", command, decision.Reason)
		}
	}
}

func TestGitDirAndWorkTreeAssignmentsPinAGitWriteButWrapperChdirOptionsDoNot(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{
		"GIT_DIR=/abs/.git GIT_WORK_TREE=/abs git commit -m x",
		"GIT_WORK_TREE=$WT git add -A",
	} {
		if decision := inspectInWorktree(t, repositories, command); decision.Deny {
			t.Errorf("Inspect(%q) refused a git write whose environment or wrapper names its checkout:\n%s", command, decision.Reason)
		}
	}
	for _, command := range []string{
		"GIT_DIR=.git git commit -m x",
		"GIT_TRACE=1 git push",
		// env -C and sudo -D are not read: the refusal names the plain fix.
		"env -C /abs git push",
		"env -iC /abs git push",
		"env --chdir=/abs git push",
		"sudo -D /abs git push",
	} {
		if decision := inspectInWorktree(t, repositories, command); !decision.Deny {
			t.Errorf("Inspect(%q) treated a relative or unrelated prefix as pinning the git write", command)
		}
	}
}

func TestAHeredocCommitMessageIsTextEvenWithQuotesSubstitutionsAndBackticks(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	body := "$(cat <<'EOF'\nfix: refuse \"cd /tmp; git push origin v1 | tail\"\n\nRun `git push` or $(git commit) by hand; \"a | b\".\nEOF\n)"
	for _, command := range []string{
		"cd " + repositories.Worktree + " && git commit -m \"" + body + "\"",
		"git -C " + repositories.Worktree + " commit -m \"" + body + "\"",
	} {
		if decision := inspectInWorktree(t, repositories, command); decision.Deny {
			t.Errorf("Inspect(%q) read a heredoc commit message as commands:\n%s", command, decision.Reason)
		}
	}
	if decision := inspectInWorktree(t, repositories, `msg="$(echo "a; git push origin v1")"`); decision.Deny {
		t.Errorf("a quote inside a quoted substitution closed the outer string:\n%s", decision.Reason)
	}
	if decision := inspectInWorktree(t, repositories, `msg="$(echo "a; cd /abs; true")" && git push`); !decision.Deny {
		t.Error("a cd inside a quoted substitution pinned the git push after it")
	}
}

func TestAMultiLineChainKeepsItsOperatorsAndAFailedCdNeverPins(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{
		"cd /abs ||\ngit push",
		"cd /abs || true; git commit -m x",
		"cd /abs || exit 1; git push",
		"cd /abs || true\ngit commit -m x",
		"false && cd /abs && true || git push",
		"test -d /abs && cd /abs && make || git push",
		"cd /abs && false || git push",
		"cd /abs && { popd; } && git push",
		"cd /abs && { cd -; }; git push",
	} {
		if decision := inspectInWorktree(t, repositories, command); !decision.Deny {
			t.Errorf("Inspect(%q) allowed a git write that runs when the cd may have failed or been undone", command)
		}
	}
	for _, command := range []string{
		"test -f x && cd /abs &&\ngit commit -m x",
		"if true; then\n  cd /abs &&\n  git push\nfi",
		"cd /abs\ngit add -A\ngit commit -m x",
		"cd /abs\ngit diff --cached --quiet || git commit -m x",
		"cd /abs &&\n\n  git push",
	} {
		if decision := inspectInWorktree(t, repositories, command); decision.Deny {
			t.Errorf("Inspect(%q) refused a multi-line chain a cd had pinned:\n%s", command, decision.Reason)
		}
	}
}

func TestCdHelpAndAnOperandAfterDoubleDashAreReadAsTheyRun(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for _, command := range []string{"cd --help; git push", "cd -- -rel && git push"} {
		if decision := inspectInWorktree(t, repositories, command); !decision.Deny {
			t.Errorf("Inspect(%q) treated a cd that names no place as pinning", command)
		}
	}
	for _, command := range []string{"cd /abs && cd -- sub && git push", "cd -- /abs && git push", "cd -- && git -C projects/wb push"} {
		if decision := inspectInWorktree(t, repositories, command); decision.Deny {
			t.Errorf("Inspect(%q) refused a git write a cd had pinned:\n%s", command, decision.Reason)
		}
	}
}
