//go:build e2e

package orchestrate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// A commit that ran and failed is a failure even when the index is empty
// afterwards: the no-op is decided from the staged paths before the commit
// runs, never read back from a clean index after it failed.
func TestE2ECreateCommitOwnerPropagatesEveryFailureOfACommitThatRan(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]struct {
		result runner.Result
		cause  error
	}{
		"exit 2":        {runner.Result{ExitCode: 2}, errors.New("exit status 2")},
		"start failure": {runner.Result{}, errors.New(`exec: "git": executable file not found in $PATH`)},
	} {
		for _, mode := range []string{"add", "all"} {
			t.Run(name+" "+mode, func(t *testing.T) {
				t.Parallel()
				dir := createCommitOwnerRepository(t)
				writeEngineFile(t, filepath.Join(dir, "tracked.txt"), "changed\n")
				run := &createCommitOwnerFailAfterRunner{Runner: defaultRunner, result: fault.result, cause: fault.cause}
				options := PullRequestCreateOptions{Message: "change", run: run}
				if mode == "add" {
					options.Add = []string{"tracked.txt"}
				} else {
					options.CommitAll = true
				}
				refusal, committed, err := performPullRequestCreateCommit(t.Context(), dir, options)
				if refusal != nil || committed != nil || err == nil || !strings.Contains(err.Error(), fault.cause.Error()) || run.consumed != 1 {
					t.Fatalf("refusal=%+v committed=%v err=%v consumed=%d, want the commit's failure", refusal, committed, err, run.consumed)
				}
				if staged := strings.TrimSpace(runEngineGit(t, dir, "diff", "--cached", "--name-only")); staged != "" {
					t.Fatalf("index = %q, want it empty so only the commit's own status decides", staged)
				}
			})
		}
	}
}

// An empty staged diff is "nothing to commit" only in an ordinary state. A
// merge resolved by keeping the current tree stages nothing yet still needs
// its merge commit: --commit-all writes the two-parent commit and clears the
// merge state, and --add meets git's own refusal of a partial commit during
// a merge.
func TestE2ECreateCommitOwnerCommitsATreeIdenticalMerge(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"all", "add"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dir := createCommitOwnerRepository(t)
			runEngineGit(t, dir, "checkout", "-q", "-b", "side")
			writeEngineFile(t, filepath.Join(dir, "side.txt"), "side\n")
			runEngineGit(t, dir, "add", "side.txt")
			runEngineGit(t, dir, "commit", "-q", "-m", "side")
			runEngineGit(t, dir, "checkout", "-q", "main")
			before := strings.TrimSpace(runEngineGit(t, dir, "rev-parse", "HEAD"))
			runEngineGit(t, dir, "merge", "--no-commit", "-s", "ours", "side")
			if staged := strings.TrimSpace(runEngineGit(t, dir, "diff", "--cached", "--name-only")); staged != "" {
				t.Fatalf("fixture staged %q, want a tree-identical merge", staged)
			}
			options := PullRequestCreateOptions{Message: "merge side", run: defaultRunner}
			if mode == "add" {
				options.Add = []string{"tracked.txt"}
			} else {
				options.CommitAll = true
			}
			refusal, _, err := performPullRequestCreateCommit(t.Context(), dir, options)
			mergeHead := filepath.Join(dir, ".git", "MERGE_HEAD")
			if mode == "add" {
				if refusal != nil || err == nil || !strings.Contains(err.Error(), "partial commit during a merge") {
					t.Fatalf("--add during a merge = refusal %+v err %v, want git's partial-commit refusal", refusal, err)
				}
				if _, statErr := os.Stat(mergeHead); statErr != nil {
					t.Fatalf("merge state lost after the refusal: %v", statErr)
				}
				return
			}
			if refusal != nil || err != nil {
				t.Fatalf("--commit-all during a merge = refusal %+v err %v", refusal, err)
			}
			if parents := strings.Fields(runEngineGit(t, dir, "rev-list", "--parents", "-n", "1", "HEAD")); len(parents) != 3 || parents[1] != before {
				t.Fatalf("HEAD parents = %v, want a two-parent merge commit on %s", parents, before)
			}
			if _, statErr := os.Stat(mergeHead); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("merge state not cleared: %v", statErr)
			}
		})
	}
}

// An unreadable commit state is a failure, never a no-op: the empty staged
// diff is not trusted when the merge-state markers cannot be read.
func TestE2ECreateCommitOwnerRefusesAnUnreadableCommitState(t *testing.T) {
	t.Parallel()
	stateArgs := []string{"rev-parse", "--git-path", "MERGE_HEAD"}
	for _, mode := range []string{"add", "all"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			dir := createCommitOwnerRepository(t)
			cause := errors.New("exit status 128")
			run := &createCommitOwnerFaultRunner{Runner: defaultRunner, args: stateArgs, cause: cause}
			options := PullRequestCreateOptions{Message: "change", run: run}
			if mode == "add" {
				options.Add = []string{"tracked.txt"}
			} else {
				options.CommitAll = true
			}
			refusal, committed, err := performPullRequestCreateCommit(t.Context(), dir, options)
			if refusal != nil || committed != nil || !errors.Is(err, cause) || run.consumed != 1 {
				t.Fatalf("refusal=%+v committed=%v err=%v consumed=%d, want the state read's failure", refusal, committed, err, run.consumed)
			}
		})
	}
}

// A linked worktree of a repository whose path contains a newline answers
// marker paths that contain it too. Each marker is read on its own and only
// git's trailing newline is removed, so clean reruns stay no-ops.
func TestE2ECreateCommitOwnerReadsMarkersUnderANewlinePath(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "line\nbreak")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Skipf("filesystem refuses a newline in a path: %v", err)
	}
	canonical := createCommitOwnerRepository(t)
	repo := filepath.Join(parent, "repo")
	if err := os.Rename(canonical, repo); err != nil {
		t.Fatal(err)
	}
	worktree := filepath.Join(t.TempDir(), "linked")
	runEngineGit(t, repo, "worktree", "add", "-q", "-b", "linked", worktree)
	if path := runEngineGit(t, worktree, "rev-parse", "--git-path", "MERGE_HEAD"); !strings.Contains(path, "\n") {
		t.Skipf("git answered %q without the newline", path)
	}
	for _, mode := range []string{"add", "all"} {
		options := PullRequestCreateOptions{Message: "rerun", run: defaultRunner}
		if mode == "add" {
			options.Add = []string{"tracked.txt"}
		} else {
			options.CommitAll = true
		}
		refusal, committed, err := performPullRequestCreateCommit(t.Context(), worktree, options)
		if refusal != nil || committed != nil || err != nil {
			t.Fatalf("clean %s rerun = refusal %+v committed %v err %v, want a no-op", mode, refusal, committed, err)
		}
	}
	// The marker under the newline path is found, so a tree-identical merge
	// there still gets its merge commit.
	writeEngineFile(t, filepath.Join(repo, "main-only.txt"), "x\n")
	runEngineGit(t, repo, "add", "main-only.txt")
	runEngineGit(t, repo, "commit", "-q", "-m", "main moves on")
	before := strings.TrimSpace(runEngineGit(t, worktree, "rev-parse", "HEAD"))
	runEngineGit(t, worktree, "merge", "--no-commit", "-s", "ours", "main")
	if refusal, _, err := performPullRequestCreateCommit(t.Context(), worktree, PullRequestCreateOptions{Message: "merge", run: defaultRunner, CommitAll: true}); refusal != nil || err != nil {
		t.Fatalf("merge under a newline path = refusal %+v err %v", refusal, err)
	}
	if parents := strings.Fields(runEngineGit(t, worktree, "rev-list", "--parents", "-n", "1", "HEAD")); len(parents) != 3 || parents[1] != before {
		t.Fatalf("HEAD parents = %v, want a two-parent merge commit on %s", parents, before)
	}
}
