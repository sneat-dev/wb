//go:build e2e

package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreeretire"
)

// savedStack builds lane-one, then lane-two stacked on it, both pushed. The
// open-pull-request seam answers "open" so a test proves it never blocks.
func savedStack(t *testing.T) (*gitFixture, CreateResult, CreateResult, RetireOptions) {
	t.Helper()
	f := newGitFixture(t)
	ctx := context.Background()
	// The checkout's recorded owner is this process, as with an agent session.
	t.Setenv(worktreeclaims.EnvAgentPID, strconv.Itoa(os.Getpid()))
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
	savedExclude(t, two.WorktreeDir, "node_modules/", "dist/")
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

// savedExclude ignores patterns in one checkout through .git/info/exclude.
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

func savedForcePush(t *testing.T, f *gitFixture, branch string) {
	t.Helper()
	tree := gitTestOutput(t, f.canonical, "hash-object", "-t", "tree", "/dev/null")
	rewritten := gitTestOutput(t, f.canonical, "commit-tree", tree, "-m", "unrelated")
	gitTest(t, f.canonical, "push", "--force", "origin", rewritten+":refs/heads/"+branch)
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementNeverDeletesAFileOrLinkNamedLikeACache(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	for _, name := range []string{"coverage", "dist"} {
		path := filepath.Join(two.WorktreeDir, name)
		if err := os.WriteFile(path, []byte("unique unpushed notes"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Retire(context.Background(), options); err == nil {
			t.Fatalf("%s as a file was retired", name)
		}
		if body, err := os.ReadFile(path); err != nil || string(body) != "unique unpushed notes" {
			t.Fatalf("%s was deleted or changed: %q %v", name, body, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementNeverFollowsASymlinkedAncestorSwappedInLate(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	outside := t.TempDir()
	precious := filepath.Join(outside, "node_modules", "precious")
	if err := os.MkdirAll(filepath.Dir(precious), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(precious, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	savedExclude(t, two.WorktreeDir, "node_modules/")
	nested := filepath.Join(two.WorktreeDir, "pkg", "node_modules")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	options.afterPhase = func(phase string) error {
		if phase != "worklog_sealed" {
			return nil
		}
		if err := os.RemoveAll(filepath.Join(two.WorktreeDir, "pkg")); err != nil {
			return err
		}
		return os.Symlink(outside, filepath.Join(two.WorktreeDir, "pkg"))
	}
	if _, err := Retire(context.Background(), options); err == nil {
		t.Fatal("retired through a swapped ancestor")
	}
	if _, err := os.Stat(precious); err != nil {
		t.Fatalf("the directory outside the checkout was deleted: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRechecksTheSaveAndTheIgnoredFilesAtTheDestructiveBoundary(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	savedExclude(t, two.WorktreeDir, ".env")
	env := filepath.Join(two.WorktreeDir, ".env")
	options.afterPhase = func(phase string) error {
		if phase == "worklog_sealed" {
			return os.WriteFile(env, []byte("SECRET=1"), 0o600)
		}
		return nil
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "outside the cache directories: .env") {
		t.Fatalf("late ignored file = %v", err)
	}
	if _, err := os.Stat(env); err != nil {
		t.Fatalf(".env was deleted: %v", err)
	}
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	options.afterPhase = func(phase string) error {
		if phase == "worklog_sealed" {
			savedForcePush(t, f, two.Branch)
		}
		return nil
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "is not contained in the freshly fetched origin/") {
		t.Fatalf("force-push after sealing = %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("the checkout was removed without a proof: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedResumeRefusesToDeleteTheBranchAfterTheSaveVanished(t *testing.T) {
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
	savedForcePush(t, f, two.Branch)
	options.afterPhase = nil
	if _, err := Retire(context.Background(), options); err == nil {
		t.Fatal("resume deleted the only copy of the work")
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got == "" {
		t.Fatal("the local branch was deleted")
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesAnOwnerItCannotProve(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	t.Setenv(worktreeclaims.EnvAgentPID, strconv.Itoa(os.Getpid()+1))
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "not the invoking session or provably exited") {
		t.Fatalf("foreign owner = %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("the checkout was removed: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementKeepsLeadingWhitespaceInIgnoredNames(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	savedExclude(t, two.WorktreeDir, " local/")
	notes := filepath.Join(two.WorktreeDir, " local", "notes.txt")
	if err := os.MkdirAll(filepath.Dir(notes), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notes, []byte("unique unpushed notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "outside the cache directories:  local/notes.txt") {
		t.Fatalf("ignored directory with a leading space = %v", err)
	}
	if body, err := os.ReadFile(notes); err != nil || string(body) != "unique unpushed notes" {
		t.Fatalf("the notes were deleted: %q %v", body, err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesACacheRootThatHoldsTrackedFilesBeforeSealing(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	manifest := filepath.Join(two.WorktreeDir, "dist", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, two.WorktreeDir, "add", "dist/manifest.json")
	gitTest(t, two.WorktreeDir, "commit", "-m", "track the manifest")
	gitTest(t, two.WorktreeDir, "push", "origin", two.Branch)
	savedExclude(t, two.WorktreeDir, "dist/*.js")
	generated := filepath.Join(two.WorktreeDir, "dist", "generated.js")
	if err := os.WriteFile(generated, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "cache directory dist holds tracked files") {
		t.Fatalf("tracked file in a cache root = %v", err)
	}
	for _, path := range []string{manifest, generated} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was deleted: %v", path, err)
		}
	}
	if terminal, err := readRetirementTerminal(f.home, two.WorktreeDir); err != nil || terminal != nil {
		t.Fatalf("the Work Log was sealed: %+v %v", terminal, err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesAnOwnerAppendedAfterTheProofs(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	options.afterPhase = func(phase string) error {
		if phase != "worklog_sealed" {
			return nil
		}
		// Another live process (this test's parent) takes custody late.
		_, err := recordOwner(two.WorktreeDir, "task", "late-agent", "model", os.Getppid())
		return err
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "custody") && !strings.Contains(err.Error(), "owner") {
		t.Fatalf("late custody append = %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("the checkout was removed under another owner: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementKeepsABranchAnotherCheckoutHolds(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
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
	gitTest(t, f.canonical, "worktree", "add", elsewhere, two.Branch)
	options.afterPhase = nil
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "is checked out at") {
		t.Fatalf("resume with the branch held elsewhere = %v", err)
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got == "" {
		t.Fatal("the branch was deleted under the other checkout")
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementResumesOnTheCheckpointAlternativeBesideAnOlderTerminal(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	// The Work Log is sealed at the current head, then the head moves: the
	// immutable terminal now names an older commit.
	if _, err := LogFinalize(context.Background(), LogFinalizeOptions{ProjectsRoot: f.projectsRoot, Worktree: two.WorktreeDir, Result: "failure", Apply: true, Report: []byte("sealed")}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(two.WorktreeDir, "later.txt"), []byte("later"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, two.WorktreeDir, "add", "later.txt")
	gitTest(t, two.WorktreeDir, "commit", "-m", "later")
	gitTest(t, two.WorktreeDir, "push", "origin", two.Branch)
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
	options.afterPhase = nil
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" || result.SavedLogProof != "checkpoint" {
		t.Fatalf("resume = %+v, %v", result, err)
	}
	if got := gitTestOutput(t, f.canonical, "branch", "--list", two.Branch); got != "" {
		t.Fatalf("local branch remains after resume: %q", got)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ERetireRefusesAnExternalPreserveSaved(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Preserve = "saved"
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "--preserve saved is not an option: use --saved") {
		t.Fatalf("external preserve saved = %v", err)
	}
	if _, err := os.Stat(two.WorktreeDir); err != nil {
		t.Fatalf("the checkout was touched: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementProvesTheQuarantinedCheckoutAfterTheFinalProof(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	savedExclude(t, two.WorktreeDir, ".env")
	env := filepath.Join(two.WorktreeDir, ".env")
	// A writer creates an ignored file after the last proof, before the move.
	options.afterPhase = func(phase string) error {
		if phase == "quarantine_ready" {
			return os.WriteFile(env, []byte("SECRET=1"), 0o600)
		}
		return nil
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "outside the cache directories: .env") {
		t.Fatalf("late ignored file after the final proof = %v", err)
	}
	if body, err := os.ReadFile(env); err != nil || string(body) != "SECRET=1" {
		t.Fatalf(".env did not survive at the checkout path: %q %v", body, err)
	}
	if entries, _ := filepath.Glob(filepath.Join(filepath.Dir(two.WorktreeDir), ".wb-retiring-*")); len(entries) != 0 {
		t.Fatalf("a refused retirement left a quarantine behind: %v", entries)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesAnImpostorSwappedInAfterTheFinalProof(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	moved := two.WorktreeDir + ".original"
	options.afterPhase = func(phase string) error {
		if phase != "quarantine_ready" {
			return nil
		}
		if err := os.Rename(two.WorktreeDir, moved); err != nil {
			return err
		}
		if err := os.Mkdir(two.WorktreeDir, 0o755); err != nil {
			return err
		}
		gitFile, err := os.ReadFile(filepath.Join(moved, ".git"))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(two.WorktreeDir, ".git"), gitFile, 0o600); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(two.WorktreeDir, "unsaved.txt"), []byte("impostor work"), 0o600)
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "changed after inspection") {
		t.Fatalf("impostor = %v", err)
	}
	for _, path := range []string{filepath.Join(two.WorktreeDir, "unsaved.txt"), filepath.Join(moved, "two.txt")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s did not survive: %v", path, err)
		}
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementRefusesIndexEntriesThatHideChanges(t *testing.T) {
	_, _, two, options := savedStack(t)
	options.Saved = true
	edited := filepath.Join(two.WorktreeDir, "two.txt")
	gitTest(t, two.WorktreeDir, "update-index", "--assume-unchanged", "two.txt")
	if err := os.WriteFile(edited, []byte("unsaved edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "the index hides changes (assume-unchanged or skip-worktree) for: two.txt") {
		t.Fatalf("assume-unchanged = %v", err)
	}
	if body, err := os.ReadFile(edited); err != nil || string(body) != "unsaved edit" {
		t.Fatalf("the edit did not survive: %q %v", body, err)
	}
	gitTest(t, two.WorktreeDir, "update-index", "--no-assume-unchanged", "two.txt")
	gitTest(t, two.WorktreeDir, "update-index", "--skip-worktree", "two.txt")
	if _, err := Retire(context.Background(), options); err == nil || !strings.Contains(err.Error(), "two.txt") {
		t.Fatalf("skip-worktree = %v", err)
	}
	if _, err := os.Stat(edited); err != nil {
		t.Fatalf("the file did not survive: %v", err)
	}
}

//nolint:paralleltest // The Git fixture configures process-local identity and paths.
func TestE2ESavedRetirementPreservesTheLocalWorkLogBeforeRemoval(t *testing.T) {
	f, _, two, options := savedStack(t)
	options.Saved = true
	if _, err := LogInit(context.Background(), LogInitOptions{ProjectsRoot: f.projectsRoot, Worktree: two.WorktreeDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := LogSteer(context.Background(), LogSteerOptions{ProjectsRoot: f.projectsRoot, Worktree: two.WorktreeDir,
		Body: []byte("a unique steered prompt"), Source: PromptSourceAgent}); err != nil {
		t.Fatal(err)
	}
	result, err := Retire(context.Background(), options)
	if err != nil || result.Phase != "complete" || result.LocalLogDir == "" || len(result.LocalLogDigest) != 64 {
		t.Fatalf("retire = %+v, %v", result, err)
	}
	if _, err := os.Stat(two.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains: %v", err)
	}
	var prompt, journal bool
	err = filepath.WalkDir(result.LocalLogDir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		body, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		prompt = prompt || strings.Contains(string(body), "a unique steered prompt")
		journal = journal || strings.Contains(string(body), "steer")
		return nil
	})
	if err != nil || !prompt || !journal {
		t.Fatalf("recovered prompt=%v journal=%v err=%v", prompt, journal, err)
	}
	receipt, err := worktreeretire.ReadReport(result.ReportPath)
	if err != nil || receipt.LocalLogDigest != result.LocalLogDigest || receipt.LocalLogDir != result.LocalLogDir {
		t.Fatalf("receipt = %+v, %v", receipt, err)
	}
}
