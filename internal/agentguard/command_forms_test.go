package agentguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newManagedFixture is newFixture with WB's manifest in the linked worktree,
// which puts it under the governed-validation policy.
func newManagedFixture(t *testing.T) fixture {
	t.Helper()
	repositories := newFixture(t)
	manifest := filepath.Join(repositories.Worktree, ".wb", "local", "manifest.yaml")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, manifest, "schema_version: 1\n")
	return repositories
}

func TestCheckoutOfABranchOrTagThatSharesAFilesNameIsAllowed(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	clone, commit := repositories.Canonical, strings.Repeat("a", 40)
	for _, name := range []string{"loose", "packed", "v1", "plain"} {
		writeFile(t, filepath.Join(clone, name), "a file\n")
	}
	writeFile(t, filepath.Join(clone, ".git", "refs", "heads", "loose"), commit+"\n")
	writeFile(t, filepath.Join(clone, ".git", "refs", "tags", "v1"), commit+"\n")
	writeFile(t, filepath.Join(clone, ".git", "packed-refs"), "# pack-refs with: peeled fully-peeled sorted \n"+commit+" refs/heads/packed\n")
	for name, deny := range map[string]bool{"loose": false, "packed": false, "v1": false, "plain": true} {
		if decision := Inspect(bashCall("git checkout "+name, clone), Options{ProjectsRoot: repositories.ProjectsRoot}); decision.Deny != deny {
			t.Errorf("Inspect(git checkout %s).Deny = %v, want %v\n%s", name, decision.Deny, deny, decision.Reason)
		}
	}
}

func TestTagRuleNeedsAWorktreeOfAManagedRepository(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	writeFile(t, filepath.Join(repositories.Worktree, ".wb", "hooks.yaml"), "version: 1\nagent:\n  autoTags: true\n")
	call := bashCall("git tag v1.2.3", repositories.Worktree)
	if decision := Inspect(call, Options{ProjectsRoot: repositories.ProjectsRoot}); !decision.Deny || !strings.Contains(decision.Reason, "sneat-co/backstage") {
		t.Fatalf("a hand tag in a linked worktree is not refused with the name of the repository: %+v", decision)
	}
	if decision := Inspect(call, Options{ProjectsRoot: t.TempDir()}); decision.Deny {
		t.Fatalf("a worktree of a repository outside the projects root was judged:\n%s", decision.Reason)
	}
	writeFile(t, filepath.Join(repositories.Worktree, ".git"), "gitdir: /elsewhere/.git/modules/x\n")
	if decision := Inspect(call, Options{ProjectsRoot: repositories.ProjectsRoot}); decision.Deny {
		t.Fatalf("a submodule was judged as a worktree:\n%s", decision.Reason)
	}
}

func TestMonitorCommandsAreJudgedLikeBash(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	for input, deny := range map[string]bool{
		`{"command":"git reset --hard"}`:             true,
		`{"command":"tail -f app.log | grep ERROR"}`: false,
		`{"ws":{"url":"wss://events.example.test"}}`: false,
	} {
		call := ToolCall{HookEventName: "PreToolUse", ToolName: "Monitor", CWD: repositories.Canonical, ToolInput: []byte(input)}
		if decision := Inspect(call, Options{ProjectsRoot: repositories.ProjectsRoot}); decision.Deny != deny || decision.RewriteCommand != "" {
			t.Errorf("Monitor %s = %+v, want deny %v", input, decision, deny)
		}
	}
}

// TestHeavyValidationRefusalSaysWhereWBRunGoes pins that a refusal prints no
// rewritten line, and that the line is allowed once its advice is followed.
func TestHeavyValidationRefusalSaysWhereWBRunGoes(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	for _, testCase := range []struct {
		command, validation string
		limited             bool
	}{
		{"GOOS=windows go build ./... && echo ok", "go build ./...", false},
		{"GOWORK=off go test ./... 2>&1 | tail -5", "go test ./...", false},
		{"go vet ./... || true", "go vet ./...", false},
		{"bash -c 'cd x && go vet ./...'", "go vet ./...", false},
		{"gtimeout 30 env GOWORK=off timeout 20 go test ./...; timeout 9 go vet .", "go vet .", true},
	} {
		t.Run(testCase.command, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Worktree), options)
			if !decision.Deny || !strings.Contains(decision.Reason, "Put `wb run --` in front of that command") ||
				!strings.Contains(decision.Reason, "... wb run -- "+testCase.validation+" ...\n") {
				t.Fatalf("the refusal does not say where `wb run --` goes:\n%s", decision.Reason)
			}
			if strings.Contains(decision.Reason, "wb run --timeout 5m") != testCase.limited {
				t.Fatalf("the refusal speaks of a time limit: want %v\n%s", testCase.limited, decision.Reason)
			}
			followed := strings.Replace(testCase.command, testCase.validation, "wb run -- "+testCase.validation, 1)
			if again := Inspect(bashCall(followed, repositories.Worktree), options); again.Deny || again.RewriteCommand != "" {
				t.Fatalf("%q follows the advice and is not allowed as it is: %+v", followed, again)
			}
		})
	}
	long := Inspect(bashCall("true; go test "+strings.Repeat("./é ", 5000), repositories.Worktree), options)
	if !long.Deny || len(long.Reason) > 2000 || !strings.Contains(long.Reason, "./é") {
		t.Fatalf("the refusal of a long command has %d bytes", len(long.Reason))
	}
}

func TestCanonicalCloneRefusalPrintsACompleteNextCommand(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	start := "Run: wb create <task> sneat-co/backstage --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>\n"
	for command, updates := range map[string]bool{
		"git pull --no-tags upstream release": true,
		"git merge origin/release":            true,
		"git reset --hard":                    false,
	} {
		decision := Inspect(bashCall(command, repositories.Canonical), options)
		if !decision.Deny || !strings.Contains(decision.Reason, start) {
			t.Errorf("the refusal of %q does not print the start command:\n%s", command, decision.Reason)
		}
		if strings.Contains(decision.Reason, "add --ff-only to your command") != updates {
			t.Errorf("the refusal of %q speaks of an update: want %v\n%s", command, updates, decision.Reason)
		}
		if updates && Inspect(bashCall(command+" --ff-only", repositories.Canonical), options).Deny {
			t.Errorf("%q is refused with --ff-only", command)
		}
	}
}

func TestHookBypassRefusalNamesARemedyThatFitsTheCheckout(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	rescue := "wb worktree rescue " + shellQuote(repositories.Canonical) + " --apply --push"
	for cwd, inClone := range map[string]bool{repositories.Canonical: true, repositories.Worktree: false} {
		decision := Inspect(bashCall("git commit --no-verify -m x", cwd), Options{ProjectsRoot: repositories.ProjectsRoot})
		if !decision.Deny || !strings.Contains(decision.Reason, "again without the bypass") || strings.Contains(decision.Reason, rescue) != inClone {
			t.Errorf("the refusal in %s names the rescue of a clone: want %v\n%s", cwd, inClone, decision.Reason)
		}
	}
}

func TestGhPrMergeRefusalPutsTheCommandFirst(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	decision := Inspect(bashCall("gh pr merge 7", repositories.Worktree), Options{ProjectsRoot: repositories.ProjectsRoot})
	lines := strings.Split(decision.Reason, "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[1], "  wb pr land <owner/repo#n>") || !strings.HasPrefix(lines[2], "  wb worktree land <worktree>") {
		t.Fatalf("the commands to run are not directly below the headline:\n%s", decision.Reason)
	}
}
