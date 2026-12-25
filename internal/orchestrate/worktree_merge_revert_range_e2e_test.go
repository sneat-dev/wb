//go:build e2e

package orchestrate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/progress"
	"github.com/sneat-dev/wb/internal/worktrees"
)

const mixedRange = "may hold commits that are not from this landing"

func remoteMain(t *testing.T, fixture engineFixture) string {
	t.Helper()
	return strings.TrimSpace(runEngineGit(t, fixture.repository.CloneURL, "rev-parse", "refs/heads/main"))
}

// requireRevertOf prepares a revert and checks that it removes only what the
// landing brought: it restores or removes landed, and keeps others.
func requireRevertOf(t *testing.T, fixture engineFixture, receiptPath, landed, restored, others string) WorktreeMergeReceipt {
	t.Helper()
	reverted, err := PrepareWorktreeMergeRevert(t.Context(), fixture.githubDir, receiptPath, 5*time.Second, 0)
	if err != nil {
		t.Fatalf("a revert of this landing alone was refused: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(reverted.Candidate.Worktree, landed))
	if restored == "" && !errors.Is(err, os.ErrNotExist) || string(content) != restored {
		t.Fatalf("%s after the revert = %q, %v; want %q", landed, content, err, restored)
	}
	if _, err := os.Stat(filepath.Join(reverted.Candidate.Worktree, others)); others != "" && err != nil {
		t.Fatalf("the revert removed other people's work: %v", err)
	}
	return reverted
}

func requireMixedRangeRefused(t *testing.T, fixture engineFixture, receiptPath string) {
	t.Helper()
	before, err := os.ReadFile(receiptPath)
	if err != nil {
		t.Fatal(err)
	}
	reverted, err := PrepareWorktreeMergeRevert(t.Context(), fixture.githubDir, receiptPath, 5*time.Second, 0)
	after, readErr := os.ReadFile(receiptPath)
	if err == nil || !strings.Contains(err.Error(), mixedRange) || readErr != nil || string(after) != string(before) {
		t.Fatalf("revert of a range with other people's commits = %+v, %v", reverted, err)
	}
}

// Others change the same lines after the push, the operator merges that target
// into the candidate by hand, and the resolution lands.
//
//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EALandingOfAHandResolvedTargetIsRevertedAlone(t *testing.T) {
	for _, landedBy := range []string{"WB", "a merge by someone else", "a push by someone else"} {
		t.Run(landedBy, func(t *testing.T) {
			fixture, _, pushed, allow := pushedForRecovery(t)
			allow()
			published, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err != nil {
				t.Fatal(err)
			}
			writeEngineFile(t, filepath.Join(fixture.canonical, "others.txt"), "someone else\n")
			runEngineGit(t, fixture.canonical, "add", "others.txt")
			moveTarget(t, fixture, "pushed.txt")
			conflicting := remoteMain(t, fixture)
			land := func() (WorktreeMergeReceipt, error) {
				return LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
					ProjectsRoot: fixture.githubDir, Receipt: pushed.ReceiptPath, Route: WorktreeMergeRoutePullRequest,
					Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
				})
			}
			if stopped, err := land(); err == nil || stopped.Status != WorktreeMergeConflict {
				t.Fatalf("land over a conflicting target = %+v, %v", stopped, err)
			}
			candidate := published.Candidate.Worktree
			resolveByHand(t, candidate, "origin/main", "pushed.txt")
			resolved := strings.TrimSpace(runEngineGit(t, candidate, "rev-parse", "HEAD"))
			t.Setenv("WB_TEST_CANDIDATE_SHA", resolved)
			if landedBy != "WB" {
				runEngineGit(t, candidate, "push", "origin", "HEAD:refs/heads/"+published.Candidate.Branch)
				fastForward := "--ff-only"
				if landedBy == "a merge by someone else" {
					fastForward = "--no-ff"
				}
				runEngineGit(t, fixture.canonical, "merge", fastForward, "--no-edit", resolved)
				runEngineGit(t, fixture.canonical, "push", "origin", "HEAD:refs/heads/main")
				if landedBy == "a merge by someone else" {
					t.Setenv("WB_TEST_MERGE_COMMIT", remoteMain(t, fixture))
					if err := os.WriteFile(os.Getenv("WB_TEST_GH_LOG")+".state", []byte("MERGED"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if landedBy == "WB" {
				installWorktreeMergeEngineGH(t, fixture, resolved, published.Candidate.Branch)
			}
			// The other fixture's target has no checks, so only the recorded landing counts.
			landed, landErr := land()
			if landed.LandingSHA == "" || landed.LandingSHA != remoteMain(t, fixture) {
				t.Fatalf("land the resolution = %+v, %v", landed, landErr)
			}
			if landedBy != "WB" {
				requireMixedRangeRefused(t, fixture, pushed.ReceiptPath)
				return
			}
			if landed.PreviousTargetSHA != conflicting {
				t.Fatalf("recorded previous target %s; want %s", landed.PreviousTargetSHA, conflicting)
			}
			requireRevertOf(t, fixture, pushed.ReceiptPath, "pushed.txt", "someone else\n", "others.txt")
		})
	}
}

// WB merges a later target into its published candidate itself.
//
//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EALandingOfARefreshedCandidateIsRevertedAlone(t *testing.T) {
	fixture, _, pushed, allow := pushedForRecovery(t)
	allow()
	published, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
	if err != nil {
		t.Fatal(err)
	}
	moveTarget(t, fixture, "others.txt")
	installWorktreeMergeEngineGH(t, fixture, published.Candidate.SHA, published.Candidate.Branch)
	landed, err := LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
		ProjectsRoot: fixture.githubDir, Receipt: pushed.ReceiptPath, Route: WorktreeMergeRoutePullRequest,
		Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
	})
	if err != nil || landed.LandingSHA == "" || len(landed.TargetRefreshes) != 1 {
		t.Fatalf("land the refreshed candidate = %+v, %v", landed, err)
	}
	requireRevertOf(t, fixture, pushed.ReceiptPath, "pushed.txt", "", "others.txt")
}

// A rebase merge gives the candidate's commits new names, so its last commit
// does not start at the previous target.
func TestE2EARebaseMergeOfSeveralCommitsCanBeReverted(t *testing.T) {
	t.Parallel()
	f := newRevertHistoryFixture(t, "rebase-merged", false)
	receipt := f.receipt
	commit := func(tree, parent, message string) string {
		return strings.TrimSpace(runEngineGit(t, f.engine.canonical, "commit-tree", tree+"^{tree}", "-p", parent, "-m", message))
	}
	before, content := receipt.PreviousTargetSHA, receipt.LandingSHA
	receipt.Candidate.SHA = commit(content, commit(before, before, "first"), "second")
	receipt.LandingSHA = commit(content, commit(before, before, "first, rebased"), "second, rebased")
	runEngineGit(t, f.engine.canonical, "push", "--force", "origin", receipt.LandingSHA+":refs/heads/main")
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	requireRevertOf(t, f.engine, receipt.ReceiptPath, "landed.txt", "", "")
}

// A direct landing is cut off after its push, before WB records the landing.
//
//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EADirectLandingInterruptedAfterThePushCanBeReverted(t *testing.T) {
	for _, test := range []struct {
		name           string
		rebased, later bool // others landed before, or after, the push
	}{
		{name: "nothing else landed"},
		{name: "others landed before", rebased: true},
		{name: "others landed later", later: true},
		{name: "others landed before and later", rebased: true, later: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, receipt := landOwnerNativeFixture(t)
			installWorktreeMergeDirectGH(t)
			t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
			others := ""
			if test.rebased {
				others = "others.txt"
				moveTarget(t, fixture, others)
			}
			before := remoteMain(t, fixture)
			cut := errors.New("interrupted")
			_, err := landWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
				ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Route: WorktreeMergeRouteDirect,
				Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
			}, func(receipt WorktreeMergeReceipt) error {
				if receipt.LandingSHA != "" {
					return cut
				}
				return persistWorktreeMergeReceipt(receipt)
			})
			pushed := remoteMain(t, fixture)
			if !errors.Is(err, cut) || pushed == before {
				t.Fatalf("interrupted landing = %v, target %s", err, pushed)
			}
			if test.later {
				runEngineGit(t, fixture.canonical, "pull", "--ff-only", "origin", "main")
				moveTarget(t, fixture, "later.txt")
			}
			landed, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteDirect)
			if err != nil || landed.LandingSHA != remoteMain(t, fixture) || landed.PreviousTargetSHA != before {
				t.Fatalf("resume = %+v, %v; want previous target %s", landed, err, before)
			}
			if test.later {
				requireMixedRangeRefused(t, fixture, receipt.ReceiptPath)
				return
			}
			requireRevertOf(t, fixture, receipt.ReceiptPath, "land-owner.txt", "", others)
		})
	}
}

// The revert's own candidate took in a later target; that says nothing about
// the landing it reverses.
//
//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EARefreshedRevertThatWasLostCanBePreparedAgain(t *testing.T) {
	f := newRevertHistoryFixture(t, "refreshed-revert", false)
	receipt, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	pushed, _ := pushWithoutPullRequest(t, f.engine, receipt)
	pushRecoveryTarget(t, f, "later.txt", "later\n")
	refreshed, err := LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
		ProjectsRoot: f.engine.githubDir, Receipt: pushed.ReceiptPath, Route: WorktreeMergeRoutePullRequest,
		Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
	})
	if err == nil || len(refreshed.TargetRefreshes) != 1 || refreshed.PullRequest != "" {
		t.Fatalf("land over a later target = %+v, %v", refreshed, err)
	}
	discardRevertCandidate(t, f)
	again := requireRevertOf(t, f.engine, pushed.ReceiptPath, "landed.txt", "", "later.txt")
	if *again.RevertOf != *receipt.RevertOf {
		t.Fatalf("the second revert reverses %+v; want %+v", again.RevertOf, receipt.RevertOf)
	}
}

// GitHub lists a closed pull request forever, so it must not decide what
// happens to a later candidate on the same branch.
//
//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EAClosedPullRequestDoesNotHoldALaterCandidate(t *testing.T) {
	for _, next := range []string{"resume", "prepare"} {
		t.Run(next, func(t *testing.T) {
			fixture, options, pushed, allow := pushedForRecovery(t)
			requestPullRequestJSON(t, pushed, "closed", "")
			if stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest); err == nil || stopped.PullRequest == "" {
				t.Fatalf("resume with a closed pull request = %+v, %v", stopped, err)
			}
			loseCandidate(t, fixture, pushed, "wb worktree abort")
			again, err := PrepareWorktreeMerge(t.Context(), options)
			if err != nil || again.Candidate.SHA == pushed.Candidate.SHA {
				t.Fatalf("prepare again on purpose = %+v, %v", again, err)
			}
			t.Setenv("WB_TEST_CANDIDATE_SHA", again.Candidate.SHA)
			stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err == nil || !strings.Contains(err.Error(), "not permitted to create pull requests") || stopped.PublishedCandidateSHA != again.Candidate.SHA {
				t.Fatalf("failed pull-request creation = %+v, %v", stopped, err)
			}
			allow()
			if next == "prepare" {
				if _, err := worktrees.Abort(t.Context(), worktrees.AbortOptions{
					ProjectsRoot: fixture.githubDir, Task: again.Candidate.Task, Base: "main", Disposition: worktrees.AbortDiscarded, Apply: true, DeleteRemote: true,
				}); err != nil {
					t.Fatal(err)
				}
				if fresh, err := PrepareWorktreeMerge(t.Context(), options); err != nil || fresh.Status != WorktreeMergePrepared || fresh.PublishedCandidateSHA != "" {
					t.Fatalf("prepare a third time = %+v, %v", fresh, err)
				}
				return
			}
			published, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err != nil || published.Status != WorktreeMergePublished || published.PullRequest == "" {
				t.Fatalf("resume = %+v, %v", published, err)
			}
		})
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EAnAutomaticRevertNeverRemovesOtherPeoplesCommits(t *testing.T) {
	fixture, receipt := landOwnerNativeFixture(t)
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	moved := false
	got, err := LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
		ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Route: WorktreeMergeRouteDirect, OnFailure: "revert",
		ValidateLocally: true,
		Timeout:         5 * time.Second, CheckPollInterval: time.Millisecond, WaitSlice: 5 * time.Second,
		Progress: func(event progress.Event) {
			if event.Phase == "publish_target" && event.State == progress.Completed && !moved {
				moved = true
				// Someone pushes between WB's push and its look at the target.
				runEngineGit(t, fixture.canonical, "pull", "--ff-only", "origin", "main")
				moveTarget(t, fixture, "others.txt")
				installWorktreeMergeEngineGH(t, fixture, remoteMain(t, fixture), receipt.Candidate.Branch).writeState(t, "check-conclusion", "failure")
			}
		},
	})
	if err == nil || !strings.Contains(err.Error(), "--on-failure revert prepared nothing") || !strings.Contains(err.Error(), mixedRange) {
		t.Fatalf("automatic revert of a range with other people's commits = %+v, %v", got, err)
	}
	stored, readErr := readWorktreeMergeReceipt(receipt.ReceiptPath)
	if readErr != nil || stored.Phase != WorktreeMergePhaseLand || stored.Status != WorktreeMergePostTargetCIFailed || stored.LandingSHA != remoteMain(t, fixture) {
		t.Fatalf("the refused revert changed the receipt: %+v, %v", stored, readErr)
	}
	if left := runEngineGit(t, fixture.canonical, "branch", "--list", "wb/revert/*"); left != "" {
		t.Fatalf("the refused revert left %s", left)
	}
}
