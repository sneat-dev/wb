//go:build e2e

package worktrees

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

// savedStack builds lane-one, then lane-two stacked on it, both pushed, and
// makes this process the checkout's owner, as an agent session would be.
func savedStack(t *testing.T) (*gitFixture, CreateResult, RetireOptions) {
	t.Helper()
	f := newGitFixture(t)
	ctx := context.Background()
	t.Setenv(worktreeclaims.EnvAgentPID, strconv.Itoa(os.Getpid()))
	create := func(name, base string) CreateResult {
		created, err := Create(ctx, []string{"acme/app"}, CreateOptions{ProjectsRoot: f.projectsRoot, Operation: name, Base: base, WorkLog: WorkLogOptions{Model: "unknown"}})
		if err != nil {
			t.Fatal(err)
		}
		c := created[0]
		if err := os.WriteFile(filepath.Join(c.WorktreeDir, name+".txt"), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		gitTest(t, c.WorktreeDir, "add", name+".txt")
		gitTest(t, c.WorktreeDir, "commit", "-m", name)
		gitTest(t, c.WorktreeDir, "push", "-u", "origin", c.Branch)
		return c
	}
	create("lane-one", "")
	two := create("lane-two", "lane-one")
	options := RetireOptions{ProjectsRoot: f.projectsRoot, Task: "lane-two", Apply: true, Saved: true, RemoteOwnership: retireAllowRemoteOwner,
		OpenPullRequests: func(context.Context, string, string, string) (bool, error) { return true, nil }}
	return f, two, options
}

func savedExclude(t *testing.T, worktree string, patterns ...string) {
	t.Helper()
	exclude := strings.TrimSpace(gitTestOutput(t, worktree, "rev-parse", "--path-format=absolute", "--git-path", "info/exclude"))
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte(strings.Join(patterns, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func remoteRef(t *testing.T, f *gitFixture, ref string) string {
	t.Helper()
	return strings.Fields(gitTestOutput(t, f.canonical, "ls-remote", "origin", ref) + " ")[0]
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRemovesTheLocalCheckoutAndKeepsTheRemoteAndItsPR(t *testing.T) {
	f, two, options := savedStack(t)
	head := gitTestOutput(t, two.WorktreeDir, "rev-parse", "HEAD")
	savedExclude(t, two.WorktreeDir, "node_modules/", "dist/*.js")
	for _, file := range []string{"pkg/node_modules/dep/index.js", "node_modules/x.js"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(two.WorktreeDir, file)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(two.WorktreeDir, file), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plan := options
	plan.Apply = false
	if planned, err := Retire(context.Background(), plan); err != nil || planned.Phase != "planned" || planned.SavedProofSHA != head {
		t.Fatalf("plan = %+v, %v", planned, err)
	}
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" || result.Preserve != "saved" || result.SavedProofRef != "refs/heads/"+two.Branch || result.SavedProofSHA != head {
		t.Fatalf("retire = %+v, %v", result, err)
	}
	if _, err := os.Stat(two.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got != "" {
		t.Fatalf("local branch remains: %q", got)
	}
	if got := remoteRef(t, f, "refs/heads/"+two.Branch); got != head {
		t.Fatalf("remote branch = %q, want %q", got, head)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementContainedInPinsATagAtTheExactHead(t *testing.T) {
	f, two, options := savedStack(t)
	head := gitTestOutput(t, two.WorktreeDir, "rev-parse", "HEAD")
	options.ContainedIn = "lane-one"
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "is not contained in the freshly fetched origin/lane-one") {
		t.Fatalf("lane-two is not in lane-one: %v", err)
	}
	options.ContainedIn = two.Branch
	result, err := Retire(context.Background(), options)
	if err != nil || !strings.HasPrefix(result.PinTagRef, "refs/tags/retired/") {
		t.Fatalf("retire = %+v, %v", result, err)
	}
	if got := remoteRef(t, f, result.PinTagRef); got != head {
		t.Fatalf("pin tag = %q, want %q", got, head)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesWhatTheRemovalCouldLose(t *testing.T) {
	f, two, options := savedStack(t)
	write := func(name, body string) string {
		path := filepath.Join(two.WorktreeDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	savedExclude(t, two.WorktreeDir, ".env", " local/", "dist/*.js")
	file := func(name string) string { return filepath.Join(two.WorktreeDir, name) }
	cases := []struct {
		name, want, survives string
		setup, undo          func()
	}{
		{"unpushed commit", "is not contained in the freshly fetched origin/lane-two", "later.txt",
			func() {
				write("later.txt", "unpushed")
				gitTest(t, two.WorktreeDir, "add", "later.txt")
				gitTest(t, two.WorktreeDir, "commit", "-m", "unpushed commit")
			},
			func() { gitTest(t, two.WorktreeDir, "push", "origin", two.Branch) }},
		{"tracked edit", "tracked changes: lane-two.txt", "lane-two.txt", func() { write("lane-two.txt", "edit") },
			func() { gitTest(t, two.WorktreeDir, "checkout", "--", "lane-two.txt") }},
		{"assume-unchanged edit", "assume-unchanged or skip-worktree) for: lane-two.txt", "lane-two.txt",
			func() {
				gitTest(t, two.WorktreeDir, "update-index", "--assume-unchanged", "lane-two.txt")
				write("lane-two.txt", "hidden edit")
			},
			func() {
				gitTest(t, two.WorktreeDir, "update-index", "--no-assume-unchanged", "lane-two.txt")
				gitTest(t, two.WorktreeDir, "checkout", "--", "lane-two.txt")
			}},
		{"untracked file", "outside the cache directories: notes.txt", "notes.txt", func() { write("notes.txt", "n") },
			func() { _ = os.Remove(file("notes.txt")) }},
		{"ignored file", "outside the cache directories: .env", ".env", func() { write(".env", "SECRET=1") },
			func() { _ = os.Remove(file(".env")) }},
		{"ignored directory with a leading space", "outside the cache directories:  local/notes.txt", " local/notes.txt", func() { write(" local/notes.txt", "n") },
			func() { _ = os.RemoveAll(file(" local")) }},
		{"tracked file in a cache directory", "cache directory dist holds tracked files", "dist/generated.js",
			func() {
				write("dist/manifest.json", "{}")
				gitTest(t, two.WorktreeDir, "add", "dist/manifest.json")
				gitTest(t, two.WorktreeDir, "commit", "-m", "track")
				gitTest(t, two.WorktreeDir, "push", "origin", two.Branch)
				write("dist/generated.js", "x")
			}, func() {}},
	}
	for _, tc := range cases {
		tc.setup()
		if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v, want %q", tc.name, err, tc.want)
		}
		if _, err := os.Stat(file(tc.survives)); err != nil {
			t.Fatalf("%s: %s did not survive: %v", tc.name, tc.survives, err)
		}
		tc.undo()
	}
	// The branch held by another checkout is refused too.
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	gitTest(t, f.canonical, "worktree", "add", "--detach", elsewhere)
	gitTest(t, elsewhere, "checkout", "--ignore-other-worktrees", two.Branch)
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "is also checked out at") {
		t.Fatalf("branch held elsewhere = %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesAnOwnerThatIsNotThisSession(t *testing.T) {
	_, two, options := savedStack(t)
	t.Setenv(worktreeclaims.EnvAgentPID, strconv.Itoa(os.Getpid()+1))
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "the owner condition is not met") {
		t.Fatalf("foreign owner = %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("the checkout was removed: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ERetireRefusesAnExternalPreserveSaved(t *testing.T) {
	_, two, options := savedStack(t)
	options.Saved, options.Preserve = false, "saved"
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "--preserve saved is not an option: use --saved") {
		t.Fatalf("external preserve saved = %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("the checkout was touched: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementIgnoresLocalReplacementHistory(t *testing.T) {
	f, two, options := savedStack(t)
	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "local.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, two.WorktreeDir, "add", "local.txt")
	gitTest(t, two.WorktreeDir, "commit", "-m", "unpushed")
	head := gitTestOutput(t, two.WorktreeDir, "rev-parse", "HEAD")
	gitTest(t, f.canonical, "replace", "--graft", remoteRef(t, f, "refs/heads/"+two.Branch), head)
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "is not contained in the freshly fetched") {
		t.Fatalf("a local graft forged containment: %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("checkout was removed: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementDoesNotNeedTheBaseBranch(t *testing.T) {
	f, two, options := savedStack(t)
	gitTest(t, f.canonical, "update-ref", "-d", "refs/remotes/origin/main")
	options.Task = "lane-one"
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" {
		t.Fatalf("retire without origin/main = %+v, %v", result, err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatal(err)
	}
}

// It runs real git, so it belongs to the e2e tier (internal/runner refuses a
// real process in a strict unit-tier run).
func TestE2ERetireGitRawKeepsLeadingWhitespaceAndLiteralPathspecs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := retireGitRaw(context.Background(), root, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{" lead/f", "star1"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, file)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, file), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := retireGitRaw(context.Background(), root, "ls-files", "--others", "-z")
	if err != nil || out != " lead/f\x00star1\x00" {
		t.Fatalf("raw listing = %q, %v", out, err)
	}
	if out, err := retireGitRaw(context.Background(), root, "ls-files", "--others", "-z", "--", "star*"); err != nil || out != "" {
		t.Fatalf("a glob matched with literal pathspecs: %q, %v", out, err)
	}
	if _, err := retireGitRaw(context.Background(), filepath.Join(root, "absent"), "status"); err == nil {
		t.Fatal("a git failure was ignored")
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2EKeepRemoteRetirementRefusesUntilTheCleanHeadEqualsOriginThenKeepsTheRemote(t *testing.T) {
	f, two, options := savedStack(t)
	options.Saved, options.KeepRemote, options.Reason = false, true, "PR closed on purpose; branch kept as a reference"
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(two.WorktreeDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(name string) {
		write(name, name)
		gitTest(t, two.WorktreeDir, "add", name)
		gitTest(t, two.WorktreeDir, "commit", "-m", name)
	}
	cases := []struct {
		name, want  string
		setup, undo func()
	}{
		{"dirty", "tracked changes: lane-two.txt", func() { write("lane-two.txt", "edit") },
			func() { gitTest(t, two.WorktreeDir, "checkout", "--", "lane-two.txt") }},
		{"untracked", "outside the cache directories: notes.txt", func() { write("notes.txt", "n") },
			func() { _ = os.Remove(filepath.Join(two.WorktreeDir, "notes.txt")) }},
		{"head ahead of origin", "is not contained in the freshly fetched origin/lane-two", func() { commit("ahead.txt") },
			func() { gitTest(t, two.WorktreeDir, "push", "origin", two.Branch) }},
		{"head behind origin", "is behind the freshly fetched origin/lane-two", func() {
			commit("behind.txt")
			gitTest(t, two.WorktreeDir, "push", "origin", two.Branch)
			gitTest(t, two.WorktreeDir, "reset", "--hard", "HEAD~1")
		}, func() { gitTest(t, two.WorktreeDir, "merge", "--ff-only", "origin/"+two.Branch) }},
		{"origin branch missing", "origin has no branch lane-two", func() {
			gitTest(t, two.WorktreeDir, "push", "origin", "--delete", two.Branch)
		}, func() { gitTest(t, two.WorktreeDir, "push", "origin", two.Branch) }},
	}
	for _, tc := range cases {
		tc.setup()
		for _, apply := range []bool{false, true} {
			attempt := options
			attempt.Apply = apply
			if _, err := Retire(context.Background(), attempt); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s (apply=%v): %v, want %q", tc.name, apply, err, tc.want)
			}
		}
		if _, err := os.Stat(two.WorktreeDir); err != nil {
			t.Fatalf("%s: the checkout was removed: %v", tc.name, err)
		}
		tc.undo()
	}
	head := gitTestOutput(t, two.WorktreeDir, "rev-parse", "HEAD")
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" || result.Reason != options.Reason || result.SavedProofSHA != head {
		t.Fatalf("retire = %+v, %v", result, err)
	}
	if _, err := os.Stat(two.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got != "" {
		t.Fatalf("local branch remains: %q", got)
	}
	if got := remoteRef(t, f, "refs/heads/"+two.Branch); got != head {
		t.Fatalf("remote branch = %q, want it kept at %q", got, head)
	}
	if receipt, err := readRetireReport(result.ReportPath); err != nil || receipt.Reason != options.Reason {
		t.Fatalf("receipt = %+v, %v", receipt, err)
	}
	terminals, _ := filepath.Glob(filepath.Join(f.home, "worklogs", "*", "runs", "*", "terminals", "*.json"))
	sealed := false
	for _, path := range terminals {
		var terminal workLogTerminalRecord
		if data, err := os.ReadFile(path); err == nil && json.Unmarshal(data, &terminal) == nil &&
			terminal.FinalCommit == head && terminal.Disposition == "retired" && terminal.Reason == options.Reason {
			sealed = true
		}
	}
	if !sealed {
		t.Fatalf("no retired terminal at %s carries the reason among %v", head, terminals)
	}
}
