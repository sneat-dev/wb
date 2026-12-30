package agentguard

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestGuardDecisions states the guard's answer for commands that a change of
// the rules has got wrong before, in one direction or the other. Two rules hold
// for the whole table: a dangerous command that was refused stays refused, and a
// harmless one that was allowed stays allowed.
func TestGuardDecisions(t *testing.T) {
	t.Parallel()
	repositories := newAutoTaggingFixture(t)
	clone, worktree := repositories.Canonical, repositories.Worktree
	scratch := filepath.Join(repositories.Foreign, ".git")
	cloneGit := filepath.Join(clone, ".git")
	writeFile(t, filepath.Join(clone, "v1"), "a file that shares its name with a tag\n")
	writeFile(t, filepath.Join(cloneGit, "refs", "tags", "v1"), strings.Repeat("a", 40)+"\n")
	runGuardCases(t, repositories.ProjectsRoot, []guardCase{
		// The Git directory and the working tree are two places. Without a
		// work-tree option Git changes files in the current directory.
		{"another git dir still changes the clone's files", "git --git-dir " + scratch + " reset --hard", clone, true},
		{"the same with =", "git --git-dir=" + scratch + " reset --hard", clone, true},
		{"the same with GIT_DIR", "GIT_DIR=" + scratch + " git reset --hard", clone, true},
		{"another git dir and work tree", "git --git-dir=" + scratch + " --work-tree=" + repositories.Foreign + " reset --hard", clone, false},
		{"another git dir only reads the clone's files to add them", "git --git-dir=" + scratch + " add -A", clone, false},
		{"a work tree elsewhere still moves the clone's branch", "git --work-tree /tmp/export reset --hard origin/main", clone, true},
		{"a work tree elsewhere, files of another commit go into the clone's index", "git --work-tree /tmp/export checkout origin/main -- .", clone, true},
		{"an export of HEAD to a work tree elsewhere", "git --work-tree=/tmp/export checkout HEAD -- .", clone, false},
		{"an export of the index to a work tree elsewhere", "git --work-tree=/tmp/export checkout -- .", clone, false},
		{"restore into a work tree elsewhere", "git --work-tree=/tmp/export restore .", clone, false},
		{"restore --staged with a work tree elsewhere", "git --work-tree=/tmp/export restore --staged .", clone, true},
		{"the clone's git dir from elsewhere", "git --git-dir=" + cloneGit + " reset", worktree, true},
		{"the clone's git dir, cleaning the current directory", "git --git-dir=" + cloneGit + " clean -fd", worktree, true},
		{"the clone as a work tree", "git --work-tree=" + clone + " add .", worktree, true},
		{"rm --cached with another git dir", "git --git-dir=" + scratch + " rm --cached x", clone, false},
		{"rm with another git dir", "git --git-dir=" + scratch + " rm x", clone, true},
		{"a hook bypass that merges into the clone's files", "git --git-dir " + scratch + " merge --no-verify topic", clone, true},
		{"a hook bypass of an unmanaged repository", "git --git-dir=" + scratch + " commit --no-verify -m x", worktree, false},
		{"a hook bypass through the worktree", "git commit --no-verify -m x", worktree, true},

		// zsh runs the last command of a pipe in the current shell, bash does not.
		{"zsh, a cd into the clone at the end of a pipe", "zsh -c 'true | cd " + clone + "; touch notes.txt'", worktree, true},
		{"zsh, a cd out of the clone at the end of a pipe", "zsh -c 'true | cd " + worktree + "; touch notes.txt'", clone, false},
		{"an unknown shell, a cd into the clone at the end of a pipe", "true | cd " + clone + "; touch notes.txt", worktree, true},
		{"a cd in front of a pipe moves no shell", "cd " + clone + " | cat; touch notes.txt", worktree, false},
		{"a cd in front of a pipe hides nothing", "cd /tmp | cat; touch notes.txt", clone, true},

		// A case pattern's ) does not close the group around it.
		{"a case inside parentheses", "(cd /tmp; case x in a) touch a;; b) touch b;; esac)", clone, false},
		{"a case with (patterns) inside parentheses", "(cd /tmp; case x in (a) touch a;; (b) touch b;; esac)", clone, false},
		{"a write after such a group", "(cd /tmp; if true; then case x in a) ls;; esac; fi); touch notes.txt", clone, true},

		// find reads its predicates' operands, and every -exec body, once.
		{"find with an operand that looks like an action", "find . -name '-delete' -print", clone, false},
		{"find with an operand that looks like -exec", "find . -name -exec -o -name rm", clone, false},
		{"find -newer names a file it only reads", "find /tmp/scratch -newer " + filepath.Join(clone, "README.md") + " -delete", worktree, false},
		{"find -fprintf takes two operands", "find . -fprintf /tmp/list -delete", clone, false},
		{"find -newermt", "find . -newermt -delete", clone, false},
		{"find -delete after an operand", "find . -name '*.orig' -delete", clone, true},
		{"find -exec without its end does not run", "find . -exec rm {}", clone, false},
		{"find -exec with a plus sign as an argument", "find . -exec echo + rm {} \\;", clone, false},
		{"a second -exec", "find . -exec grep -q x {} \\; -exec rm {} +", clone, true},
		{"-delete inside an -exec body is an argument", "find . -exec grep -- -delete {} \\;", clone, false},
		{"a nested find", "find . -type d -exec find {} -delete \\;", clone, true},
		{"find -exec that copies out of the clone", "find " + clone + " -name '*.go' -exec cp {} /tmp/copies \\;", worktree, false},
		{"find -exec that copies out of the clone with -t", "find " + clone + " -name '*.go' -exec cp -t /tmp/copies {} +", worktree, false},
		{"find -exec that copies into the clone", "find /tmp/scratch -name '*.go' -exec cp {} " + clone + " \\;", worktree, true},
		{"find -exec that copies into the clone with -t", "find /tmp/scratch -name '*.go' -exec cp --target-directory " + clone + " {} +", worktree, true},
		{"find -exec that copies into the clone with -t=", "find /tmp/scratch -exec cp --target-directory=" + clone + " {} +", worktree, true},
		{"find -exec that copies beside the file", "find " + clone + " -name '*.go' -exec cp {} {}.bak \\;", worktree, true},
		{"find -exec that moves out of the clone", "find " + clone + " -name '*.go' -exec mv {} /tmp/moved \\;", worktree, true},
		{"find -exec rsync that removes its source", "find " + clone + " -exec rsync --remove-source-files {} /tmp/moved \\;", worktree, true},
		{"find -execdir runs beside the file", "find " + clone + " -name '*.go' -execdir touch seen \\;", worktree, true},
		{"find -execdir elsewhere", "find /tmp/scratch -execdir touch seen \\;", clone, false},

		// A flag that is another option's value, or stands behind the operands,
		// asks for no dry run.
		{"go generate -skip -n", "go generate -skip -n ./...", clone, true},
		{"go generate -n", "go generate -n ./...", clone, false},
		{"go generate -run x -n", "go generate -run x -n ./...", clone, false},
		{"go generate with -n as an operand", "go generate ./... -n", clone, true},
		{"go generate -n=false", "go generate -n=false ./...", clone, true},
		{"go fmt -h", "go fmt -h", clone, false},
		{"go mod edit -module -json", "go mod edit -module -json", clone, true},
		{"go mod vendor into another directory", "go mod vendor -o /tmp/vendor", clone, false},
		{"go run of a generator", "go run ./cmd/tool generate", clone, true},
		{"go doc get", "go doc get", clone, false},
		{"go test -run get", "go test -run get ./...", clone, false},
		{"go -C with a variable", `go generate -C "$DIR"`, clone, true},
		{"git rm with a file list that is named -n", "git rm --pathspec-from-file -n", clone, true},
		{"npm ci --dry-run", "npm ci --dry-run", clone, false},
		{"golangci-lint fmt --stdin", "golangci-lint fmt --stdin", clone, false},
		{"golangci-lint fmt --help", "golangci-lint fmt --help", clone, false},
		{"git read-tree -u -n", "git read-tree -n -u HEAD", clone, false},

		// A directory option belongs to one tool.
		{"yarn does not know --prefix", "yarn install --prefix /tmp/x", clone, true},
		{"yarn --cwd", "yarn --cwd /tmp/x install", clone, false},
		{"a script's own --prefix", "npm install -- --prefix /tmp/x", clone, true},
		{"pnpm -C with a variable", `pnpm -C "$DIR" install`, clone, true},
		{"env -C with a variable", `env -C "$DIR" touch notes.txt`, clone, true},

		// In-place flags behind a flag that takes no value.
		{"perl -di", "perl -di -pe x README.md", clone, true},
		{"ruby -W0i", "ruby -W0i -pe x README.md", clone, true},
		{"dd into a file with = in its name", "dd if=/dev/zero of=a=b", clone, true},
		{"dd that only reads the clone", "dd if=README.md of=/tmp/x", clone, false},
		{"gcp out of the clone", "gcp " + filepath.Join(clone, "README.md") + " /tmp/x", worktree, false},
		{"gcp into the clone", "gcp a " + clone, worktree, true},
		{"gln in the clone", "gln -s /tmp/x", clone, true},

		// Tools run by npx.
		{"npx eslint --fix-dry-run", "npx eslint --fix-dry-run src", clone, false},
		{"npx biome format prints", "npx biome format src", clone, false},
		{"npx biome format --write", "npx biome format --write src", clone, true},
		{"npx prettier --write elsewhere", "npx prettier --write /tmp/x.json", clone, false},
		{"npx prettier --write into the clone", "npx prettier --write " + filepath.Join(clone, "README.md"), worktree, true},
		{"npx prettier --write of a variable", `npx prettier --write "$FILE"`, clone, true},
		{"pnpm exec cp out of the clone", "pnpm exec cp " + filepath.Join(clone, "README.md") + " /tmp/x", worktree, false},

		// The tag rule: an explicit branch ref is a branch, and in a linked
		// worktree deleting a ref is not judged.
		{"an explicit branch ref", "git -C " + worktree + " push origin refs/heads/release/1.2.3", worktree, false},
		{"an explicit branch ref from the clone", "git push origin refs/heads/release/1.2.3", clone, false},
		{"an explicit tag ref", "git -C " + worktree + " push origin refs/tags/v1.2.3", worktree, true},
		{"deleting a remote branch from a worktree", "git -C " + worktree + " push origin --delete release/1.2.3", worktree, false},
		{"deleting a remote tag from the clone", "git push origin --delete v1.2.3", clone, true},
		{"a tag beside --column", "git tag --column v1.2.3", clone, true},
		{"checkout of a tag that shares a file's name", "git checkout v1", clone, false},
	})
}

// TestFindIsReadOnce bounds the work of the find rule by the number of commands
// it inspects, because the hook runs in front of every tool call.
func TestFindIsReadOnce(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	const repeats = 25
	for _, testCase := range []struct {
		name    string
		command string
		most    int
	}{
		{"nested", strings.Repeat("find . -exec ", repeats) + `true \;`, 1},
		{"nested, each with its own end", strings.Repeat("find . -exec ", repeats) + "true" + strings.Repeat(` \;`, repeats), 1},
		{"one after the other", "find ." + strings.Repeat(` -exec true \;`, repeats), repeats},
		{"many paths and braces", "find" + strings.Repeat(" .", repeats) + " -exec true" + strings.Repeat(" {}", repeats) + ` \;`, 1},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			inspected, longest := 0, 0
			var count commandInspector
			count = func(name string, words, rawWords []string, workingDirectory, projectsRoot string) *finding {
				inspected++
				longest = max(longest, len(words))
				if name == "find" {
					return inspectFind(words, workingDirectory, projectsRoot, count)
				}
				return inspectCommand(name, words, rawWords, workingDirectory, projectsRoot)
			}
			words := splitSegments(testCase.command)[0].Words
			if result := inspectFind(words, repositories.Canonical, repositories.ProjectsRoot, count); result != nil {
				t.Fatalf("a find that runs only true was refused: %+v", result)
			}
			if inspected > testCase.most || longest > len(words) {
				t.Fatalf("inspected %d commands of up to %d words for %d words, want at most %d", inspected, longest, len(words), testCase.most)
			}
		})
	}
}

// TestFastForwardSuggestionKeepsTheBranch pins that the way out of a refused
// pull or merge names the branch the agent named.
func TestFastForwardSuggestionKeepsTheBranch(t *testing.T) {
	t.Parallel()
	repositories := newFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	inClone := "git -C " + shellQuote(repositories.Canonical) + " "
	for command, want := range map[string]string{
		"git pull":                               inClone + "pull --ff-only",
		"git pull upstream release":              inClone + "pull --ff-only upstream release",
		"git pull --rebase -s ours origin main":  inClone + "pull --ff-only origin main",
		"git merge origin/release":               inClone + "merge --ff-only origin/release",
		"git merge --no-ff -m msg origin/topic":  inClone + "merge --ff-only origin/topic",
		`git merge "$BRANCH"`:                    "run the same command with --ff-only",
		"git --work-tree=/tmp/x merge origin/xy": "",
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(command, repositories.Canonical), options)
			if !decision.Deny {
				t.Fatalf("Inspect(%q) allowed the call", command)
			}
			if want == "" {
				if strings.Contains(decision.Reason, "--ff-only") {
					t.Fatalf("a call on two places got a fast-forward for one:\n%s", decision.Reason)
				}
				return
			}
			if !strings.Contains(decision.Reason, want+"\n") {
				t.Fatalf("the refusal of %q does not say %q:\n%s", command, want, decision.Reason)
			}
			if strings.HasPrefix(want, "git ") && Inspect(bashCall(want, repositories.Canonical), options).Deny {
				t.Fatalf("the suggested command %q is refused", want)
			}
		})
	}
}

// TestSuggestionLeavesOutATimeLimitAroundWB pins the text for a command under
// timeout: a limit around wb stops wb and leaves the tests running
// (sneat-dev/wb#1176), so it is left out and the refusal says so.
func TestSuggestionLeavesOutATimeLimitAroundWB(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	long := "; echo " + strings.Repeat("x", maxSuggestionLength)
	for _, testCase := range []struct {
		name, command, want string
		dropped             bool
	}{
		{"a limit", "timeout 300 go test ./...", "wb run -- go test ./...", true},
		{"a limit with options, behind the environment", "GOWORK=off gtimeout -k 5 300 go test ./... | tail -5", "GOWORK=off wb run -- go test ./... | tail -5", true},
		{"a limit in front of another wrapper", "timeout 300 nice -n 5 go vet ./...", "nice -n 5 wb run -- go vet ./...", true},
		{"a limit around a shell", "timeout 300 bash -c 'go vet ./...'", "bash -c 'wb run -- go vet ./...'", true},
		{"a limit inside a shell", "bash -c 'timeout 300 go vet ./...'", "bash -c 'wb run -- go vet ./...'", true},
		{"one of two commands", "timeout 9 go vet ./...; go test ./...", "wb run -- go vet ./...; wb run -- go test ./...", true},
		{"two limits", "timeout 300 timeout 200 go vet ./...", "wb run -- go vet ./...", true},
		{"limits around and inside a shell", "timeout 300 bash -c 'timeout 200 go vet ./...'", "wb run -- go vet ./...", true},
		{"a long line", "GOWORK=off timeout 300 nice go test ./..." + long, "GOWORK=off nice wb run -- go test ./...", true},
		{"a limit on something else", "timeout 9 true; go vet ./...", "timeout 9 true; wb run -- go vet ./...", false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Worktree), options)
			if !decision.Deny || !strings.Contains(decision.Reason, "Run: "+testCase.want+"\n") {
				t.Fatalf("the refusal of %q does not suggest %q:\n%s", testCase.command, testCase.want, decision.Reason)
			}
			if strings.Contains(decision.Reason, "time limit was left out") != testCase.dropped {
				t.Fatalf("the refusal of %q speaks of a left-out limit: want %v\n%s", testCase.command, testCase.dropped, decision.Reason)
			}
			if again := Inspect(bashCall(testCase.want, repositories.Worktree), options); again.Deny || again.RewriteCommand != "" {
				t.Fatalf("the suggested command %q is not allowed as it is: %+v", testCase.want, again)
			}
		})
	}
}

// TestSuggestionGoesInsideAShellPayload pins that `wb run --` stands in front of
// the validation itself: wb does not see heavy work in `bash -c`.
func TestSuggestionGoesInsideAShellPayload(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	options := Options{ProjectsRoot: repositories.ProjectsRoot}
	for _, testCase := range []struct{ name, command, want string }{
		{"single quotes", "bash -c 'go test ./...'", "bash -c 'wb run -- go test ./...'"},
		{"double quotes with an escape", `bash -c "for p in a; do go vet \"\$p\"; done"`, `bash -c "for p in a; do wb run -- go vet \"\$p\"; done"`},
		{"an escaped program", `bash -c "\"go\" vet ./..."`, `bash -c "wb run -- \"go\" vet ./..."`},
		{"every validation", "bash -lc 'go vet ./... && go test ./...'", "bash -lc 'wb run -- go vet ./... && wb run -- go test ./...'"},
		{"a shell in a shell", `sh -c "bash -c 'go vet ./...'"`, `sh -c "bash -c 'wb run -- go vet ./...'"`},
		{"a payload in two quotes, in the first one", `bash -c 'go vet '"./..."`, `bash -c 'wb run -- go vet '"./..."`},
		{"a payload in two quotes, in the second one", `GOOS=windows bash -c 'GOWORK=off '"go vet ./..."`, "GOOS=windows GOWORK=off wb run -- go vet ./..."},
		{"a payload without quotes", `bash -c go\ vet`, "wb run -- go vet"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(testCase.command, repositories.Worktree), options)
			if !decision.Deny || !strings.Contains(decision.Reason, "Run: "+testCase.want+"\n") {
				t.Fatalf("the refusal of %q does not suggest %q:\n%s", testCase.command, testCase.want, decision.Reason)
			}
			if again := Inspect(bashCall(testCase.want, repositories.Worktree), options); again.Deny || again.RewriteCommand != "" {
				t.Fatalf("the suggested command %q is not allowed as it is: %+v", testCase.want, again)
			}
		})
	}
}

// TestAFlagInsideAValueDoesNotMakeAValidationLight pins that only a call that
// certainly prints leaves the heavy-work queue.
func TestAFlagInsideAValueDoesNotMakeAValidationLight(t *testing.T) {
	t.Parallel()
	repositories := newManagedFixture(t)
	for command, heavy := range map[string]bool{
		"pytest -k --version tests":            true,
		"nx --configuration list test app":     true,
		"golangci-lint run --config --version": true,
		"go tool gotestsum -- test":            true,
		"golangci-lint run -h":                 false,
		"go env build":                         false,
	} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			decision := Inspect(bashCall(command, repositories.Worktree), Options{ProjectsRoot: repositories.ProjectsRoot})
			if decision.Deny || (decision.RewriteCommand != "") != heavy {
				t.Fatalf("Inspect(%q) = %+v, want a rewrite: %v", command, decision, heavy)
			}
		})
	}
}
