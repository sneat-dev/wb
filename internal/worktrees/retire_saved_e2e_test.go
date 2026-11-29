//go:build e2e

package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreeretire"
)

// savedStack builds lane-one, then lane-two stacked on it, both pushed. The
// open-pull-request seam answers "open" so a test proves it never blocks.
func savedStack(t *testing.T) (*gitFixture, CreateResult, CreateResult, RetireOptions) {
	t.Helper()
	f := newGitFixture(t)
	ctx := context.Background()
	commit := func(c CreateResult, name string) {
		if err := os.WriteFile(filepath.Join(c.WorktreeDir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		gitTest(t, c.WorktreeDir, "add", name)
		gitTest(t, c.WorktreeDir, "commit", "-m", name)
		gitTest(t, c.WorktreeDir, "push", "-u", "origin", c.Branch)
	}
	one, err := Create(ctx, []string{"acme/app"}, CreateOptions{ProjectsRoot: f.projectsRoot, Operation: "lane-one", WorkLog: WorkLogOptions{Model: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	commit(one[0], "one.txt")
	two, err := Create(ctx, []string{"acme/app"}, CreateOptions{ProjectsRoot: f.projectsRoot, Operation: "lane-two", Base: "lane-one", WorkLog: WorkLogOptions{Model: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	commit(two[0], "two.txt")
	options := RetireOptions{ProjectsRoot: f.projectsRoot, Task: "lane-two", Apply: true, RemoteOwnership: retireAllowRemoteOwner,
		OpenPullRequests: func(context.Context, string, string, string) (bool, error) { return true, nil }}
	return f, one[0], two[0], options
}

func remoteRef(t *testing.T, f *gitFixture, ref string) string {
	t.Helper()
	return strings.Fields(gitTestOutput(t, f.canonical, "ls-remote", "origin", ref) + " ")[0]
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRemovesTheLocalCheckoutAndKeepsTheRemoteBranchAndPR(t *testing.T) {
	f, _, two, options := savedStack(t)
	// The stacked lane's recorded base disappears from origin; with an open
	// pull request this used to refuse retirement outright.
	gitTest(t, f.canonical, "push", "origin", ":lane-one")
	gitTest(t, f.canonical, "fetch", "--prune", "origin")
	head := gitTestOutput(t, two.WorktreeDir, "rev-parse", "HEAD")
	options.Saved = true

	planned := options
	planned.Apply = false
	plan, err := Retire(context.Background(), planned)
	if err != nil || plan.Phase != "planned" || plan.SavedProofRef != "refs/heads/lane-two" || plan.SavedProofSHA != head {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("plan removed the checkout: %v", err)
	}

	result, err := Retire(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Phase != "complete" || result.SavedProofRef != "refs/heads/lane-two" || result.PinTagRef != "" || result.Preserve != "saved" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(two.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got != "" {
		t.Fatalf("local branch remains: %q", got)
	}
	if got := remoteRef(t, f, "refs/heads/lane-two"); got != head {
		t.Fatalf("remote branch = %q, want %q", got, head)
	}
	receipt, err := worktreeretire.ReadReport(result.ReportPath)
	if err != nil || receipt.SavedProofRef != "refs/heads/lane-two" || receipt.SavedProofSHA != head || receipt.Phase != "complete" {
		t.Fatalf("receipt = %+v, %v", receipt, err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementContainedInPinsATagAtTheExactHead(t *testing.T) {
	f, one, _, _ := savedStack(t)
	head := gitTestOutput(t, one.WorktreeDir, "rev-parse", "HEAD")
	// lane-one's own remote branch is gone; only the stack top contains it.
	gitTest(t, f.canonical, "push", "origin", ":lane-one")
	options := RetireOptions{ProjectsRoot: f.projectsRoot, Task: "lane-one", Apply: true, RemoteOwnership: retireAllowRemoteOwner,
		OpenPullRequests: func(context.Context, string, string, string) (bool, error) { return true, nil }}

	own := options
	own.Saved = true
	if _, err := Retire(context.Background(), own); err == nil || !strings.Contains(err.Error(), "origin has no branch lane-one; name a remote branch that contains it with --contained-in") {
		t.Fatalf("own upstream refusal = %v", err)
	}
	if _, err := os.Stat(one.WorktreeDir); err != nil {
		t.Fatalf("a refused retirement removed the checkout: %v", err)
	}

	options.ContainedIn = "origin/lane-two"
	result, err := Retire(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	pin := "refs/tags/" + result.RetiredRef
	if !strings.HasPrefix(result.RetiredRef, "retired/") || !strings.HasSuffix(result.RetiredRef, "-lane-one-"+head[:12]) || result.PinTagRef != pin {
		t.Fatalf("pin naming = %+v", result)
	}
	if got := remoteRef(t, f, pin); got != head {
		t.Fatalf("pinned tag = %q, want %q", got, head)
	}
	if result.SavedProofRef != "refs/heads/lane-two" || result.SavedProofSHA != remoteRef(t, f, "refs/heads/lane-two") {
		t.Fatalf("proof = %s %s", result.SavedProofRef, result.SavedProofSHA)
	}
	if _, err := os.Stat(one.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
	// A branch that does not contain the head is refused by name.
	if _, err := Retire(context.Background(), RetireOptions{ProjectsRoot: f.projectsRoot, Task: "lane-two", Apply: true, ContainedIn: "main",
		RemoteOwnership: retireAllowRemoteOwner}); err == nil || !strings.Contains(err.Error(), "is not contained in the freshly fetched origin/main") {
		t.Fatalf("non-containing branch = %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesEveryUnsavedOrDirtyCheckout(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	refuse := func(name, want string) {
		t.Helper()
		_, err := Retire(context.Background(), options)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: error = %v, want %q", name, err, want)
		}
		if _, statErr := os.Stat(two.WorktreeDir); statErr != nil {
			t.Fatalf("%s: refused retirement removed the checkout: %v", name, statErr)
		}
		if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got == "" {
			t.Fatalf("%s: refused retirement deleted the local branch", name)
		}
	}
	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "local.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, two.WorktreeDir, "add", "local.txt")
	gitTest(t, two.WorktreeDir, "commit", "-m", "unpushed")
	refuse("unpushed commit", "is not contained in the freshly fetched origin/lane-two")
	gitTest(t, two.WorktreeDir, "push", "origin", two.Branch)

	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "two.txt"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	refuse("tracked change", "the checkout has tracked changes: two.txt")
	gitTest(t, two.WorktreeDir, "checkout", "--", "two.txt")

	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	refuse("untracked file", "outside the cache directories: notes.txt")
	if err := os.Remove(filepath.Join(two.WorktreeDir, "notes.txt")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "stashed.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, two.WorktreeDir, "add", "stashed.txt")
	gitTest(t, two.WorktreeDir, "stash", "push", "-m", "parked")
	refuse("own stash", "stash entry created from this worktree would be lost")
	gitTest(t, two.WorktreeDir, "stash", "drop")

	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" {
		t.Fatalf("clean retry = %+v, %v", result, err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementDiscardsCacheDirectoriesOnlyWhenTheRestIsClean(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	cache := filepath.Join(two.WorktreeDir, "pkg", "node_modules", "dep")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "index.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(two.WorktreeDir, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "dist", "bundle.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Real work beside the caches blocks the retirement and nothing is deleted.
	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "real.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "outside the cache directories: real.txt") {
		t.Fatalf("cache plus real work = %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "index.js")); err != nil {
		t.Fatalf("a refused retirement discarded a cache directory: %v", err)
	}
	if err := os.Remove(filepath.Join(two.WorktreeDir, "real.txt")); err != nil {
		t.Fatal(err)
	}
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" {
		t.Fatalf("cache-only retirement = %+v, %v", result, err)
	}
	if _, err := os.Stat(two.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementResumesAfterTheCheckoutWasRemoved(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	stop := errors.New("stopped after worktree removal")
	options.afterPhase = func(phase string) error {
		if phase == "worktree_removed" {
			return stop
		}
		return nil
	}
	if _, err := Retire(context.Background(), options); !errors.Is(err, stop) {
		t.Fatalf("interruption = %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got == "" {
		t.Fatal("local branch vanished before the resume")
	}
	options.afterPhase = nil
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" || result.Preserve != "saved" {
		t.Fatalf("resume = %+v, %v", result, err)
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got != "" {
		t.Fatalf("local branch remains after resume: %q", got)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementAcceptsAWorkLogSealedByWorktreeEnd(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	if _, err := LogFinalize(context.Background(), LogFinalizeOptions{ProjectsRoot: f.projectsRoot, Worktree: two.WorktreeDir, Result: "failure", Apply: true, Report: []byte("sealed")}); err != nil {
		t.Fatal(err)
	}
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" {
		t.Fatalf("retire after seal = %+v, %v", result, err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2EPreserveRetirementIgnoresAMissingRecordedBase(t *testing.T) {
	f, _, two, options := savedStack(t)
	gitTest(t, f.canonical, "push", "origin", ":lane-one")
	gitTest(t, f.canonical, "fetch", "--prune", "origin")
	archive := filepath.Join(t.TempDir(), "archive.git")
	gitTest(t, t.TempDir(), "init", "--bare", "--initial-branch=main", archive)
	options.ArchiveRemote = archive
	options.Preserve = "tag"
	options.OpenPullRequests = func(context.Context, string, string, string) (bool, error) { return false, nil }
	options.Inspect = func(_ context.Context, repo string) (RetiredArchiveInspection, error) {
		return RetiredArchiveInspection{Exists: true, Private: true, Repository: repo}, nil
	}
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" {
		t.Fatalf("preserve with a deleted base lane = %+v, %v", result, err)
	}
	if _, err := os.Stat(two.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
}
