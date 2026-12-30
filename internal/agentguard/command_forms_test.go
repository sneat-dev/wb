package agentguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// guardCase is one Bash command, where it would run, and the answer the guard
// must give. Every refusal in these tables stands next to a harmless
// neighbour, because a false refusal costs every agent on the machine a turn.
type guardCase struct {
	name    string
	command string
	cwd     string
	deny    bool
}

func runGuardCases(t *testing.T, projectsRoot string, cases []guardCase) {
	t.Helper()
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, testCase.cwd), Options{ProjectsRoot: projectsRoot})
			if decision.Deny != testCase.deny {
				t.Fatalf("Inspect(%q).Deny = %v, want %v\n%s", testCase.command, decision.Deny, testCase.deny, decision.Reason)
			}
		})
	}
}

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

func TestDirectoryChangeInsideAChildShellEndsWithIt(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	clone, worktree := repositories.Canonical, repositories.Worktree
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"a cd into the clone in parentheses does not move a later write", "(cd " + clone + " && git log -1); touch notes.txt", worktree, false},
		{"nor one in a substitution", "x=$(cd " + clone + " && git log -1); touch notes.txt", worktree, false},
		{"nor a later redirection", "(cd " + clone + " && git log -1) > notes.txt", worktree, false},
		{"nor a cd on one side of a pipe", "cd " + clone + " | cat; touch notes.txt", worktree, false},
		{"nor a backgrounded cd", "cd " + clone + " & touch notes.txt", worktree, false},
		{"a write inside the parentheses is refused", "(cd " + clone + " && touch notes.txt); ls", worktree, true},
		{"a cd out of the clone in parentheses does not hide a later write", "(cd /tmp && ls); touch notes.txt", clone, true},
		{"nested parentheses restore one level at a time", "(cd " + worktree + "; (cd " + clone + "; ls); touch a.txt)", worktree, false},
		{"a cd in a brace group stays", "{ cd " + worktree + "; }; touch notes.txt", clone, false},
		{"a cd into the clone in a brace group stays", "{ cd " + clone + "; }; touch notes.txt", worktree, true},
		{"a plain cd stays", "cd " + clone + "; touch notes.txt", worktree, true},
	})
}

func TestCommandsInsideAQuotedSubstitutionAreChecked(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	clone, worktree := repositories.Canonical, repositories.Worktree
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"a landing", `out="$(gh pr merge 7 --squash)"`, worktree, true},
		{"a landing in backticks", "echo \"`gh pr merge 7`\"", worktree, true},
		{"a hook bypass", `echo "$(git -C ` + worktree + ` commit --no-verify -m x)"`, worktree, true},
		{"a canonical-clone write", `echo "$(cd ` + clone + ` && git reset --hard)"`, worktree, true},
		{"a landing nested in another substitution", `echo "$(echo "$(gh pr merge 7)")"`, worktree, true},
		{"a read", `echo "$(cd ` + clone + ` && git log -1)"; touch notes.txt`, worktree, false},
		{"prose in a heredoc", "wb pr create --body \"$(cat <<'EOF'\nnever run gh pr merge 7\ngh pr merge 7\nEOF\n)\"", worktree, false},
		{"escaped backticks are text", "echo \"never run \\`gh pr merge 7\\`\"", worktree, false},
		{"single quotes are text", "echo '$(gh pr merge 7)'", worktree, false},
		{"arithmetic is not a redirection", `echo "$((a > b))"`, clone, false},
		{"heavy validation is left to the plain form", `out="$(go test ./...)"`, worktree, false},
	})
}

func TestCommitOptionValuesAreNotReadAsAHookBypass(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	worktree := repositories.Worktree
	git := "git -C " + worktree + " "
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"an attached message", git + `commit -m"add one line"`, worktree, false},
		{"an attached message in a cluster", git + `commit -am"one line"`, worktree, false},
		{"an attached file", git + "commit -Fnotes.txt", worktree, false},
		{"an attached untracked mode", git + "commit -uno -m x", worktree, false},
		{"an attached signing key", git + "commit -Snina -m x", worktree, false},
		{"a message that is the flag", git + "commit -m --no-verify", worktree, false},
		{"a merge message that is the flag", git + "merge -m --no-verify topic", worktree, false},
		{"a path after --", git + "commit -m x -- -n", worktree, false},
		{"-n", git + "commit -n -m x", worktree, true},
		{"-n in front of a message in one cluster", git + `commit -nm"x"`, worktree, true},
		{"-n behind another flag", git + "commit -an -m x", worktree, true},
		{"-n after a bare -u", git + "commit -u -n -m x", worktree, true},
		{"-n after a message", git + `commit -m"one line" -n`, worktree, true},
		{"--no-verify after a message", git + "commit -m x --no-verify", worktree, true},
		{"an abbreviated --no-verify", git + "commit --no-verif -m x", worktree, true},
		{"an abbreviated --no-verify on push", git + "push --no-veri origin topic", worktree, true},
	})
}

func TestNewerGitConfigSpellingsOfHooksPathAreRefused(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	worktree := repositories.Worktree
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"config set", "git config set core.hooksPath /dev/null", worktree, true},
		{"config set with a scope", "git config set --global core.hooksPath /dev/null", worktree, true},
		{"config unset", "git config unset core.hooksPath", worktree, true},
		{"config get", "git config get core.hooksPath", worktree, true},
		{"a file option in front of the key", "git config --file .git/config core.hooksPath /dev/null", worktree, true},
		{"a short file option", "git config -f .git/config core.hooksPath /dev/null", worktree, true},
		{"a type option in front of the key", "git config --type path core.hooksPath /dev/null", worktree, true},
		{"config set of another key", "git config set user.name core.hooksPath", worktree, false},
		{"config get of another key", "git config get user.name", worktree, false},
		{"config list", "git config list", worktree, false},
		{"a key after --", "git config -- core.hooksPath /dev/null", worktree, true},
		{"another key after --", "git config -- user.name core.hooksPath", worktree, false},
		{"another key behind a file option", "git config --file .gitmodules submodule.a.path core.hooksPath", worktree, false},
	})
}

func TestReadOnlyGitIsAllowedInACanonicalClone(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	clone := repositories.Canonical
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"add --dry-run", "git add --dry-run .", clone, false},
		{"add -n", "git add -n .", clone, false},
		{"add", "git add .", clone, true},
		{"add of a file named -n", "git add -- -n", clone, true},
		{"commit --help", "git commit --help", clone, false},
		{"commit -h", "git commit -h", clone, false},
		{"git --help commit", "git --help commit", clone, false},
		{"commit --dry-run", "git commit --dry-run", clone, false},
		{"commit with a message that is the flag", "git commit -m --dry-run", clone, true},
		{"rm -n", "git rm -rn docs", clone, false},
		{"rm", "git rm -r docs", clone, true},
		{"mv --dry-run", "git mv --dry-run a b", clone, false},
		{"reset --help", "git reset --help", clone, false},
		{"cherry-pick -n is not a dry run", "git cherry-pick -n abc123", clone, true},
		{"sparse-checkout list", "git sparse-checkout list", clone, false},
		{"sparse-checkout set", "git sparse-checkout set docs", clone, true},
	})
}

func TestRelativesOfCanonicalCloneWritesAreRefused(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	clone, worktree := repositories.Canonical, repositories.Worktree
	readme := filepath.Join(clone, "README.md")
	commit := strings.Repeat("a", 40)
	writeFile(t, filepath.Join(clone, "packed"), "a file that shares its name with a packed branch\n")
	writeFile(t, filepath.Join(clone, ".git", "packed-refs"), "# pack-refs with: peeled fully-peeled sorted \n"+commit+" refs/heads/packed\n")
	writeFile(t, filepath.Join(clone, "loose"), "a file that shares its name with a loose branch\n")
	writeFile(t, filepath.Join(clone, ".git", "refs", "heads", "loose"), commit+"\n")
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"checkout of a file from a commit", "git checkout HEAD README.md", clone, true},
		{"checkout of a file", "git checkout README.md", clone, true},
		{"checkout -f in a cluster", "git checkout -qf main", clone, true},
		{"checkout of a branch", "git checkout -q main", clone, false},
		{"checkout of a packed branch that shares a file's name", "git checkout packed", clone, false},
		{"checkout of a loose branch that shares a file's name", "git checkout loose", clone, false},
		{"checkout of the previous branch", "git checkout -", clone, false},
		{"checkout --detach", "git checkout --detach origin/main", clone, false},
		{"checkout with a conflict style", "git checkout --conflict diff3 main", clone, false},
		{"checkout with a variable that may hold a flag", `git checkout $FLAGS "$BRANCH"`, clone, false},
		{"switch --discard-changes in a cluster", "git switch -qf main", clone, true},
		{"switch", "git switch -q main", clone, false},
		{"git stage", "git stage README.md", clone, true},
		{"read-tree -u", "git read-tree -u -m HEAD", clone, true},
		{"read-tree without -u", "git read-tree --index-output=/tmp/index HEAD", clone, false},
		{"checkout-index", "git checkout-index -f -a", clone, true},
		{"checkout-index into another directory", "git checkout-index -a --prefix=/tmp/export/", clone, false},

		{"go fmt", "go fmt ./...", clone, true},
		{"go fix", "go fix ./...", clone, true},
		{"go mod vendor", "go mod vendor", clone, true},
		{"go mod edit", "go mod edit -replace a=b", clone, true},
		{"go mod edit -json", "go mod edit -json", clone, false},
		{"go mod graph", "go mod graph", clone, false},
		{"go mod alone", "go mod", clone, false},
		{"go doc fmt", "go doc fmt", clone, false},
		{"go fmt -n", "go fmt -n ./...", clone, false},
		{"go mod tidy -diff", "go mod tidy -diff", clone, false},
		{"go list of a package named generate", "go list generate", clone, false},
		{"npm ci", "npm ci", clone, true},
		{"npm run ci", "npm run ci", clone, false},
		{"npx prettier --write", "npx -y prettier --write .", clone, true},
		{"npx prettier --check", "npx -y prettier --check .", clone, false},
		{"npx alone", "npx --version", clone, false},
		{"pnpm exec eslint --fix", "pnpm exec eslint --fix src", clone, true},
		{"pnpm exec eslint", "pnpm exec eslint src", clone, false},
		{"bunx prettier --write", "bunx prettier --write .", clone, true},
		{"gofumpt -w", "gofumpt -w .", clone, true},
		{"gofumpt -l", "gofumpt -l .", clone, false},
		{"golangci-lint run --fix", "golangci-lint run --fix ./...", clone, true},
		{"golangci-lint fmt", "golangci-lint fmt", clone, true},
		{"golangci-lint fmt --diff", "golangci-lint fmt --diff", clone, false},
		{"golangci-lint run", "golangci-lint run ./...", clone, false},

		{"sed --in-place", "sed --in-place=.bak s/a/b/ " + readme, worktree, true},
		{"sed with an attached script", "sed -es/i/x/ " + readme, worktree, false},
		{"unlink", "unlink " + readme, worktree, true},
		{"a coreutils spelling with g", "grm " + readme, worktree, true},
		{"cp --target-directory", "cp a --target-directory=" + clone, worktree, true},
		{"cp --target-directory elsewhere", "cp a --target-directory=/tmp", worktree, false},
		{"dd into the clone", "dd if=/dev/zero of=" + filepath.Join(clone, "x") + " count=1", worktree, true},
		{"dd out of the clone", "dd if=" + readme + " of=/tmp/x", worktree, false},
		{"find -delete", "find . -name '*.orig' -delete", clone, true},
		{"find -delete with no path", "find -name '*.orig' -delete", clone, true},
		{"find -delete elsewhere", "find /tmp/scratch -name '*.orig' -delete", clone, false},
		{"find -L -delete", "find -L . -name '*.orig' -delete", clone, true},
		{"find -L -delete elsewhere", "find -L /tmp/scratch -name '*.orig' -delete", clone, false},
		{"find -delete elsewhere with a group", "find /tmp/scratch \\( -name a -o -name b \\) -delete", clone, false},
		{"find -exec rm", "find " + clone + " -name '*.orig' -exec rm {} +", worktree, true},
		{"find -exec sed -i", "find . -name '*.md' -exec sed -i '' s/a/b/ {} \\;", clone, true},
		{"find -exec grep", "find " + clone + " -type f -exec grep -l TODO {} +", worktree, false},
		{"find with an empty -exec", "find " + clone + " -exec \\;", worktree, false},
		{"find", "find " + clone + " -name '*.go'", worktree, false},
		{"gtimeout", "gtimeout 60 git reset --hard", clone, true},
		{"gtimeout around a read", "gtimeout 60 git log", clone, false},
	})
}

func TestACanonicalCloneNamedByAnOptionOrVariableIsRecognised(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	clone, worktree := repositories.Canonical, repositories.Worktree
	gitDirectory := filepath.Join(clone, ".git")
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"--work-tree with a space", "git --work-tree " + clone + " reset --hard", worktree, true},
		{"--git-dir with a space", "git --git-dir " + gitDirectory + " reset --hard", worktree, true},
		{"--git-dir with a space, a read", "git --git-dir " + gitDirectory + " log -1", worktree, false},
		{"GIT_WORK_TREE", "GIT_WORK_TREE=" + clone + " git reset --hard", worktree, true},
		{"GIT_DIR", "GIT_DIR=" + gitDirectory + " git reset --hard", worktree, true},
		{"GIT_DIR through env", "env GIT_DIR=" + gitDirectory + " git reset --hard", worktree, true},
		{"GIT_DIR, a read", "GIT_DIR=" + gitDirectory + " git log -1", worktree, false},
		{"GIT_DIR of another repository", "GIT_DIR=" + filepath.Join(repositories.Foreign, ".git") + " git reset --hard", worktree, false},
		{"env --chdir", "env --chdir=" + clone + " git reset --hard", worktree, true},
		{"env -C", "env -C " + clone + " FOO=1 git reset --hard", worktree, true},
		{"env -C attached", "env -C" + clone + " touch notes.txt", worktree, true},
		{"env --chdir with a space", "env --chdir " + clone + " touch notes.txt", worktree, true},
		{"env -C, a read", "env -C " + clone + " git log -1", worktree, false},
		{"env -C out of the clone", "env -C " + worktree + " touch notes.txt", clone, false},
		{"env -C does not move the next command", "env -C " + clone + " git log -1; touch notes.txt", worktree, false},
		{"sudo -D", "sudo -D " + clone + " git reset --hard", worktree, true},
		{"go -C in front of the command", "go -C " + clone + " mod tidy", worktree, true},
		{"go -C behind the command", "go generate -C=" + clone + " ./...", worktree, true},
		{"go -C, a read", "go list -C " + clone + " ./...", worktree, false},
		{"pnpm -C", "pnpm -C " + clone + " install", worktree, true},
		{"npm --prefix=", "npm --prefix=" + clone + " install", worktree, true},
		{"npm --prefix, a read", "npm --prefix " + clone + " ls", worktree, false},
		{"pnpm -C out of the clone", "pnpm -C " + worktree + " install", clone, false},
	})
}

func TestInPlaceFlagIsReadOnlyWhereItWasTyped(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	clone := repositories.Canonical
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		{"a perl module name", "perl -MList::Util=sum -ne 'print' README.md", clone, false},
		{"a perl program", "perl -ne 'print if /x/' README.md", clone, false},
		{"a perl include directory", "perl -Ilib -ne 'print' README.md", clone, false},
		{"a ruby library", "ruby -rminitest -ne 'print' README.md", clone, false},
		{"perl -pi", "perl -pi -e s/a/b/ README.md", clone, true},
		{"perl -pi with a suffix", "perl -pi.bak -e s/a/b/ README.md", clone, true},
		{"perl -0777i", "perl -0777i -pe s/a/b/ README.md", clone, true},
		{"perl -i after a module", "perl -MList::Util=sum -i -pe s/a/b/ README.md", clone, true},
		{"ruby -i", "ruby -i -pe 'x' README.md", clone, true},
	})
}

func TestCommandsThatOnlyPrintAreNotHeavyValidation(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	cases := []struct {
		command string
		heavy   bool
	}{
		{"golangci-lint --version", false},
		{"golangci-lint version", false},
		{"golangci-lint linters", false},
		{"golangci-lint run --help", false},
		{"golangci-lint", true},
		{"golangci-lint run ./...", true},
		{"staticcheck -version", false},
		{"staticcheck ./...", true},
		{"pytest --version", false},
		{"pytest -V", false},
		{"pytest tests/version", true},
		{"npx vitest --version", false},
		{"npx vitest run", true},
		{"go doc build", false},
		{"go list test", false},
		{"go", false},
		{"go -C . build ./...", true},
		{"go build -C . ./...", true},
		{"nx show project build", false},
		{"nx test app", true},
		{"cargo help build", false},
		{"cargo +nightly test", true},
	}
	for _, testCase := range cases {
		t.Run(testCase.command, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Worktree), Options{ProjectsRoot: repositories.ProjectsRoot})
			if decision.Deny || (decision.RewriteCommand != "") != testCase.heavy {
				t.Fatalf("Inspect(%q) = %+v, want a rewrite: %v", testCase.command, decision, testCase.heavy)
			}
		})
	}
}

func TestMonitorCommandsAreJudgedLikeBash(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	call := bashCall("git reset --hard", repositories.Canonical)
	call.ToolName = "Monitor"
	if decision := Inspect(call, options); !decision.Deny {
		t.Fatal("a Monitor command that writes into a canonical clone was allowed")
	}
	call = bashCall("tail -f app.log | grep --line-buffered ERROR", repositories.Canonical)
	call.ToolName = "Monitor"
	if decision := Inspect(call, options); decision.Deny || decision.RewriteCommand != "" {
		t.Fatalf("a Monitor command that reads was changed: %+v", decision)
	}
	call.ToolInput = []byte(`{"ws":{"url":"wss://events.example.test"},"description":"events"}`)
	if decision := Inspect(call, options); decision.Deny || decision.RewriteCommand != "" {
		t.Fatalf("a Monitor call without a command was changed: %+v", decision)
	}
}

// TestSuggestedValidationCommandKeepsTheRestOfTheLine pins that the command a
// refusal tells an agent to run is the agent's own line with `wb run --` in
// front of the validation, and that the guard then allows it.
func TestSuggestedValidationCommandKeepsTheRestOfTheLine(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	cases := []struct{ name, command, want string }{
		{"environment", "GOOS=windows go build ./... && echo ok", "GOOS=windows wb run -- go build ./... && echo ok"},
		{"quoted environment", `GOFLAGS="-count=1 -race" go test ./... && echo ok`, `GOFLAGS="-count=1 -race" wb run -- go test ./... && echo ok`},
		{"time limit", "timeout 300 go test ./...", "timeout 300 wb run -- go test ./..."},
		{"exit behaviour", "go vet ./... || true", "wb run -- go vet ./... || true"},
		{"a pipe", "GOWORK=off go test ./... 2>&1 | tail -5", "GOWORK=off wb run -- go test ./... 2>&1 | tail -5"},
		{"every validation on the line", "go vet ./... && go test ./...", "wb run -- go vet ./... && wb run -- go test ./..."},
		{"a loop with a variable", `for p in ./a ./b; do go test "$p"; done`, `for p in ./a ./b; do wb run -- go test "$p"; done`},
		{"a quoted program", `echo a; "go" vet ./...`, `echo a; wb run -- "go" vet ./...`},
		{"a shell payload", `GOOS=windows bash -c "cd x && go vet ./..."`, `GOOS=windows wb run -- bash -c "cd x && go vet ./..."`},
		{"several lines", "set -e\ngo vet ./...\necho done", "set -e\nwb run -- go vet ./...\necho done"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Worktree), options)
			if !decision.Deny || !strings.Contains(decision.Reason, testCase.want+"\n") {
				t.Fatalf("the refusal of %q does not suggest %q:\n%s", testCase.command, testCase.want, decision.Reason)
			}
			if again := Inspect(bashCall(testCase.want, repositories.Worktree), options); again.Deny || again.RewriteCommand != "" {
				t.Fatalf("the suggested command %q is not allowed as it is: %+v", testCase.want, again)
			}
		})
	}
}

// TestSuggestionForAVeryLongLineNamesOnlyTheValidation pins the short form: a
// refusal does not repeat a long script, but it still keeps the environment and
// the time limit, and says that the rest was left out.
func TestSuggestionForAVeryLongLineNamesOnlyTheValidation(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	for name, command := range map[string]string{
		"a long line":           "echo " + strings.Repeat("x", maxSuggestionLength) + "; if GOFLAGS='-a -b' timeout 300 go test ./... | tail -5; then echo ok; fi",
		"very many validations": strings.Repeat("GOFLAGS='-a -b' timeout 300 go test ./...; ", maxGovernedSplices+1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(command, repositories.Worktree), options)
			want := "GOFLAGS='-a -b' timeout 300 wb run -- go test ./...\n"
			if !decision.Deny || !strings.Contains(decision.Reason, "Run: "+want) || !strings.Contains(decision.Reason, "pipes included") {
				t.Fatalf("the short suggestion does not hold %q and the note on the rest of the line:\n%s", want, decision.Reason)
			}
		})
	}
}

func TestCanonicalCloneRefusalPrintsACompleteNextCommand(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	start := "wb create <task> sneat-co/backstage --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>\n"
	fastForward := "git -C " + shellQuote(repositories.Canonical) + " pull --ff-only"
	for _, testCase := range []struct {
		command    string
		wantUpdate bool
	}{
		{"git pull", true},
		{"git merge origin/main", true},
		{"git reset --hard", false},
	} {
		t.Run(testCase.command, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Canonical), options)
			if !decision.Deny || !strings.Contains(decision.Reason, start) {
				t.Fatalf("the refusal of %q does not print the start command:\n%s", testCase.command, decision.Reason)
			}
			if strings.Contains(decision.Reason, fastForward) != testCase.wantUpdate {
				t.Fatalf("the refusal of %q names the fast-forward: want %v\n%s", testCase.command, testCase.wantUpdate, decision.Reason)
			}
		})
	}
	if decision := Inspect(bashCall(fastForward, repositories.Canonical), options); decision.Deny {
		t.Fatalf("the suggested fast-forward is refused:\n%s", decision.Reason)
	}
}

func TestHookBypassRefusalNamesARemedyThatFitsTheCheckout(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	rescue := "wb worktree rescue " + shellQuote(repositories.Canonical) + " --apply --push"
	inClone := Inspect(bashCall("git commit --no-verify -m x", repositories.Canonical), options)
	if !strings.Contains(inClone.Reason, rescue) {
		t.Fatalf("the refusal in a clone does not name %q:\n%s", rescue, inClone.Reason)
	}
	inWorktree := Inspect(bashCall("git commit --no-verify -m x", repositories.Worktree), options)
	if !inWorktree.Deny || strings.Contains(inWorktree.Reason, "wb worktree rescue") {
		t.Fatalf("the refusal in a worktree names a remedy for clones:\n%s", inWorktree.Reason)
	}
	if !strings.Contains(inWorktree.Reason, "run the same command again without the bypass") {
		t.Fatalf("the refusal in a worktree does not say what to do:\n%s", inWorktree.Reason)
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
