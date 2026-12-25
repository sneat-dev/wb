//go:build e2e

package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/progress"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func resumeForRecovery(t *testing.T, root, receipt string, route WorktreeMergeRoute) (WorktreeMergeReceipt, error) {
	t.Helper()
	return ResumeWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
		ProjectsRoot: root, Receipt: receipt, Route: route, StopBeforeMerge: route == WorktreeMergeRoutePullRequest,
		Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
	})
}

// refusePullRequestCreation makes `gh pr create` fail until the returned
// function is called. Every other gh command reaches the installed fixture.
func refusePullRequestCreation(t *testing.T) (allow func()) {
	t.Helper()
	real, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	marker := filepath.Join(bin, "refuse")
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("#!/bin/sh\nif [ \"$1 $2\" = 'pr create' ] && [ -f %q ]; then\n  echo 'GitHub Actions is not permitted to create pull requests' >&2\n  exit 1\nfi\nexec %q \"$@\"\n", marker, real)
	if err := testenv.WriteExecutableFile(filepath.Join(bin, "gh"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() {
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
	}
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EResumeOpensThePullRequestThatFailedToOpenAfterThePush(t *testing.T) {
	for _, targetAdvanced := range []bool{false, true} {
		t.Run(fmt.Sprintf("target advanced %t", targetAdvanced), func(t *testing.T) {
			fixture := newExplicitRootEngineFixture(t)
			source := createMergeSource(t, fixture, "pushed-source", "feature/pushed", "pushed.txt", "candidate\n")
			receipt, err := PrepareWorktreeMerge(t.Context(), WorktreeMergePrepareOptions{
				ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
			})
			if err != nil {
				t.Fatal(err)
			}
			installWorktreeMergePublishOnlyPRGH(t)
			t.Setenv("WB_TEST_CANDIDATE_SHA", receipt.Candidate.SHA)
			t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
			t.Setenv("WB_TEST_GH_LOG", filepath.Join(t.TempDir(), "gh.log"))
			allow := refusePullRequestCreation(t)

			stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err == nil || stopped.Status != WorktreeMergeConflict || stopped.PullRequest != "" || stopped.PublishedCandidateSHA != receipt.Candidate.SHA {
				t.Fatalf("failed pull-request creation = %+v, %v", stopped, err)
			}
			allow()
			if targetAdvanced {
				// StopBeforeMerge refuses to move a preserved candidate, so
				// refresh the pushed branch the way an ordinary land does. The
				// fixture then answers for the exact head WB pushes.
				writeEngineFile(t, filepath.Join(fixture.canonical, "later.txt"), "later\n")
				runEngineGit(t, fixture.canonical, "add", "later.txt")
				runEngineGit(t, fixture.canonical, "commit", "-m", "advance target")
				runEngineGit(t, fixture.canonical, "push", "origin", "main")
				landed, landErr := LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
					ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Route: WorktreeMergeRoutePullRequest,
					Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
				})
				if landed.PullRequest == "" || len(landed.TargetRefreshes) != 1 || landed.Rebase != nil || landed.PublishedCandidateSHA != landed.Candidate.SHA {
					t.Fatalf("pushed candidate was not refreshed without a rewrite = %+v, %v", landed, landErr)
				}
				runEngineGit(t, landed.Candidate.Worktree, "merge-base", "--is-ancestor", receipt.Candidate.SHA, landed.Candidate.SHA)
				return
			}
			published, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err != nil || published.Status != WorktreeMergePublished || published.PullRequest == "" || published.Candidate.SHA != receipt.Candidate.SHA {
				t.Fatalf("resume after the refusal was lifted = %+v, %v", published, err)
			}
		})
	}
}

// advancedConflictForRecovery prepares two sources that conflict, commits the
// resolution by hand, and records the candidate advance.
func advancedConflictForRecovery(t *testing.T) (engineFixture, WorktreeMergeReceipt) {
	t.Helper()
	fixture := newExplicitRootEngineFixture(t)
	first := createMergeSource(t, fixture, "elsewhere-first", "feature/elsewhere-first", "shared.txt", "first\n")
	second := createMergeSource(t, fixture, "elsewhere-second", "feature/elsewhere-second", "shared.txt", "second\n")
	receipt, err := PrepareWorktreeMerge(t.Context(), WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{first.WorktreeDir, second.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	})
	if err == nil || receipt.Status != WorktreeMergeConflict || receipt.Candidate.SHA == "" {
		t.Fatalf("prepare = %+v, %v; want a recorded conflict", receipt, err)
	}
	resolveByHand(t, receipt.Candidate.Worktree, receipt.Sources[1].SHA, "shared.txt")
	if advanced, advanceErr := advanceResolvedConflictWorktreeMergeCandidate(t.Context(), fixture.githubDir, &receipt, 5*time.Second, 0); advanceErr != nil || !advanced {
		t.Fatalf("advance = %t, %v", advanced, advanceErr)
	}
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	return fixture, receipt
}

// resolveByHand merges revision into worktree, resolves the conflict in name
// and commits, as an operator would.
func resolveByHand(t *testing.T, worktree, revision, name string) {
	t.Helper()
	merge := exec.Command("git", "merge", "--no-commit", revision)
	merge.Dir = worktree
	if output, err := merge.CombinedOutput(); err == nil {
		t.Fatalf("manual merge did not reproduce the conflict: %s", output)
	}
	writeEngineFile(t, filepath.Join(worktree, name), "resolved\n")
	runEngineGit(t, worktree, "add", name)
	runEngineGit(t, worktree, "commit", "-m", "resolve conflict")
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EResumeKeepsALandingWhoseConflictCandidateHadAdvanced(t *testing.T) {
	fixture, receipt := advancedConflictForRecovery(t)
	resolved := receipt.Candidate.SHA
	// The resolved work reaches the target by another route before resume runs.
	runEngineGit(t, fixture.canonical, "merge", "--no-ff", "-m", "land it elsewhere", resolved)
	runEngineGit(t, fixture.canonical, "push", "origin", "main")
	target := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))

	landed, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
	if err != nil || landed.Status != WorktreeMergeLanded || landed.LandingSHA != target {
		t.Fatalf("resume = %+v, %v; want a landed receipt at %s", landed, err, target)
	}

	// A receipt that an older WB already turned back into a conflict keeps its
	// recorded landing, and resume finishes from there.
	landed.Status, landed.Failure = WorktreeMergeConflict, "conflict-candidate advance does not match the current receipt"
	if err := persistWorktreeMergeReceipt(landed); err != nil {
		t.Fatal(err)
	}
	again, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
	if err != nil || again.Status != WorktreeMergeLanded || again.LandingSHA != target {
		t.Fatalf("resume of a landed conflict = %+v, %v", again, err)
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EALandingFromAResolvedConflictCanBeReverted(t *testing.T) {
	fixture, receipt := advancedConflictForRecovery(t)
	landed, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
	if err != nil || landed.Status != WorktreeMergeLanded {
		t.Fatalf("land the resolved conflict = %+v, %v", landed, err)
	}
	if _, err := os.Stat(conflictCandidateAdvancePath(receipt.ReceiptPath)); err != nil {
		t.Fatalf("the recorded advance is gone, so this proves nothing: %v", err)
	}
	if _, err := PrepareWorktreeMergeRevert(t.Context(), fixture.githubDir, receipt.ReceiptPath, 5*time.Second, 0); err != nil {
		t.Fatal(err)
	}
	reverted, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
	if err != nil || reverted.Status != WorktreeMergeLanded || reverted.RevertOf == nil || reverted.LandingSHA == landed.LandingSHA {
		t.Fatalf("land the revert = %+v, %v", reverted, err)
	}
	if _, err := os.Stat(filepath.Join(fixture.canonical, "shared.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the revert did not reach the canonical target: %v", err)
	}
}

func discardRevertCandidate(t *testing.T, f revertHistoryFixture) {
	t.Helper()
	if _, err := worktrees.Abort(t.Context(), worktrees.AbortOptions{
		ProjectsRoot: f.engine.githubDir, Task: "revert-" + f.receipt.ID, Base: "main", Disposition: worktrees.AbortDiscarded, Apply: true, DeleteRemote: true,
	}); err != nil {
		t.Fatalf("discard revert candidate: %v", err)
	}
}

func pushRecoveryTarget(t *testing.T, f revertHistoryFixture, name, contents string) {
	t.Helper()
	writeEngineFile(t, filepath.Join(f.engine.canonical, name), contents)
	runEngineGit(t, f.engine.canonical, "add", name)
	runEngineGit(t, f.engine.canonical, "commit", "-m", "advance target")
	runEngineGit(t, f.engine.canonical, "push", "origin", "HEAD:refs/heads/main")
}

func TestE2EConflictingRevertLeavesTheLandedReceiptAndCanRunAgain(t *testing.T) {
	t.Parallel()
	const id = "revert-again"
	f := newRevertHistoryFixture(t, id, false)
	pushRecoveryTarget(t, f, "landed.txt", "changed after the landing\n")
	before, err := os.ReadFile(f.receipt.ReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
	if err == nil || !strings.Contains(err.Error(), "wb worktree abort revert-"+id+" --disposition discarded --remote --apply") {
		t.Fatalf("conflicting revert = %v; want the command that clears the way", err)
	}
	after, err := os.ReadFile(f.receipt.ReceiptPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("a failed revert rewrote the landed receipt: %v\n%s", err, after)
	}

	discardRevertCandidate(t, f)
	pushRecoveryTarget(t, f, "landed.txt", "historical landing "+id+"\n")
	reverted, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
	if err != nil || reverted.Phase != WorktreeMergePhaseRevert || reverted.Status != WorktreeMergePrepared || reverted.RevertOf.LandingSHA != f.receipt.LandingSHA {
		t.Fatalf("revert after the conflict cleared = %+v, %v", reverted, err)
	}
}

func TestE2EARevertWithoutAPlaceForItsWorktreeKeepsTheLanding(t *testing.T) {
	t.Parallel()
	f := newRevertHistoryFixture(t, "no-place", false)
	before, err := os.ReadFile(f.receipt.ReceiptPath)
	if err != nil {
		t.Fatal(err)
	}
	task := filepath.Join(f.engine.githubDir, ".worktrees", "revert-"+f.receipt.ID)
	if err := os.MkdirAll(filepath.Dir(task), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(task, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
	after, readErr := os.ReadFile(f.receipt.ReceiptPath)
	if err == nil || !strings.Contains(err.Error(), task) || got.LandingSHA != f.receipt.LandingSHA || readErr != nil || string(after) != string(before) {
		t.Fatalf("revert without a place for its worktree = %+v, %v", got, err)
	}
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EStoppedRevertCanBeResumedOrPreparedAgain(t *testing.T) {
	for _, status := range []WorktreeMergeStatus{WorktreeMergePrepared, WorktreeMergeValidationFailed, WorktreeMergeConflict} {
		for _, change := range []string{"none", "candidate gone", "target advanced"} {
			t.Run(fmt.Sprintf("%s %s", status, change), func(t *testing.T) {
				f := newRevertHistoryFixture(t, "stopped-"+strings.ReplaceAll(string(status), "_", "-"), false)
				installWorktreeMergeDirectGH(t)
				t.Setenv("WB_TEST_REMOTE", f.engine.repository.CloneURL)
				receipt, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
				if err != nil {
					t.Fatal(err)
				}
				receipt.Status = status
				if err := persistWorktreeMergeReceipt(receipt); err != nil {
					t.Fatal(err)
				}
				switch change {
				case "candidate gone":
					discardRevertCandidate(t, f)
					if stopped, resumeErr := resumeForRecovery(t, f.engine.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto); resumeErr == nil || stopped.Status != WorktreeMergeConflict {
						t.Fatalf("resume without a candidate = %+v, %v", stopped, resumeErr)
					}
					again, revertErr := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, receipt.ReceiptPath, 5*time.Second, 0)
					if revertErr != nil || again.Status != WorktreeMergePrepared || *again.RevertOf != *receipt.RevertOf {
						t.Fatalf("revert prepared again = %+v, %v", again, revertErr)
					}
				case "target advanced":
					pushRecoveryTarget(t, f, "later.txt", "later\n")
				}
				landed, err := resumeForRecovery(t, f.engine.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
				if err != nil || landed.Status != WorktreeMergeLanded || landed.RevertOf == nil {
					t.Fatalf("resume of a stopped revert = %+v, %v", landed, err)
				}
				if _, statErr := os.Stat(filepath.Join(f.engine.canonical, "landed.txt")); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("the revert did not reach the canonical target: %v", statErr)
				}
			})
		}
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EResumeRetiresARevertTheTargetAlreadyHas(t *testing.T) {
	f := newRevertHistoryFixture(t, "already-reverted", false)
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", f.engine.repository.CloneURL)
	receipt, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	runEngineGit(t, f.engine.canonical, "rm", "landed.txt")
	runEngineGit(t, f.engine.canonical, "commit", "-m", "someone else reverted it")
	runEngineGit(t, f.engine.canonical, "push", "origin", "HEAD:refs/heads/main")
	target := strings.TrimSpace(runEngineGit(t, f.engine.canonical, "rev-parse", "HEAD"))

	landed, err := resumeForRecovery(t, f.engine.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
	if err != nil || landed.Status != WorktreeMergeLanded || landed.LandingSHA != target || landed.PushGate != nil {
		t.Fatalf("resume of an already present revert = %+v, %v; want %s without a push", landed, err, target)
	}
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2ELosingACheckoutLeavesAnUnpublishedReceiptAWayOut(t *testing.T) {
	for _, test := range []struct {
		phase  WorktreeMergePhase
		status WorktreeMergeStatus
		lost   string
	}{
		{WorktreeMergePhasePrepare, WorktreeMergePreparing, "candidate"},
		{WorktreeMergePhasePrepare, WorktreeMergePreparing, "source"},
		{WorktreeMergePhasePrepare, WorktreeMergePrepared, "candidate"},
		{WorktreeMergePhasePrepare, WorktreeMergePrepared, "source"},
		{WorktreeMergePhasePrepare, WorktreeMergeValidationFailed, "candidate"},
		{WorktreeMergePhasePrepare, WorktreeMergeValidationFailed, "source"},
		{WorktreeMergePhaseLand, WorktreeMergePrepared, "candidate"},
		{WorktreeMergePhaseLand, WorktreeMergeValidationFailed, "candidate"},
	} {
		t.Run(fmt.Sprintf("%s %s without its %s", test.phase, test.status, test.lost), func(t *testing.T) {
			fixture := newExplicitRootEngineFixture(t)
			installWorktreeMergeDirectGH(t)
			t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
			source := createMergeSource(t, fixture, "lost-source", "feature/lost", "lost.txt", "lost\n")
			other := createMergeSource(t, fixture, "other-source", "feature/other", "other.txt", "other\n")
			prepare := func(dir string) (WorktreeMergeReceipt, error) {
				return PrepareWorktreeMerge(t.Context(), WorktreeMergePrepareOptions{
					ProjectsRoot: fixture.githubDir, Sources: []string{dir}, Target: "main", Model: "test-model", AgentRuntime: "test",
				})
			}
			receipt, err := prepare(source.WorktreeDir)
			if err != nil {
				t.Fatal(err)
			}
			receipt.Phase, receipt.Status = test.phase, test.status
			if err := persistWorktreeMergeReceipt(receipt); err != nil {
				t.Fatal(err)
			}
			if test.lost == "candidate" {
				if _, err := worktrees.Abort(t.Context(), worktrees.AbortOptions{
					ProjectsRoot: fixture.githubDir, Task: receipt.Candidate.Task, Base: "main", Disposition: worktrees.AbortDiscarded, Apply: true, DeleteRemote: true,
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				runEngineGit(t, fixture.canonical, "worktree", "remove", "--force", source.WorktreeDir)
			}

			stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
			if err == nil || stopped.Phase != test.phase || stopped.Status != WorktreeMergeConflict {
				t.Fatalf("resume without its %s = %s/%s, %v; want a recorded conflict", test.lost, stopped.Phase, stopped.Status, err)
			}
			next := other.WorktreeDir
			if test.phase == WorktreeMergePhaseLand {
				next = source.WorktreeDir
			}
			fresh, err := prepare(next)
			if err != nil || fresh.Status != WorktreeMergePrepared {
				t.Fatalf("lane after the recorded conflict = %s/%s, %v", fresh.Phase, fresh.Status, err)
			}
		})
	}
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EResumeHandsAClosedPullRequestToItsAcknowledgement(t *testing.T) {
	for _, test := range []struct {
		phase  WorktreeMergePhase
		status WorktreeMergeStatus
	}{
		{WorktreeMergePhasePrepare, WorktreeMergePreparing},
		{WorktreeMergePhasePrepare, WorktreeMergePrepared},
		{WorktreeMergePhasePrepare, WorktreeMergeChecksPending},
		{WorktreeMergePhaseLand, WorktreeMergePrepared},
		{WorktreeMergePhaseLand, WorktreeMergePublished},
		{WorktreeMergePhaseLand, WorktreeMergeChecksPending},
	} {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s %s lost %t", test.phase, test.status, lost), func(t *testing.T) {
				fixture := newExplicitRootEngineFixture(t)
				source := createMergeSource(t, fixture, "closed-source", "feature/closed", "closed.txt", "closed\n")
				receipt, err := PrepareWorktreeMerge(t.Context(), WorktreeMergePrepareOptions{
					ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
				})
				if err != nil {
					t.Fatal(err)
				}
				state := filepath.Join(t.TempDir(), "state")
				installWorktreeMergePublishOnlyPRGH(t)
				t.Setenv("WB_TEST_CANDIDATE_SHA", receipt.Candidate.SHA)
				t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
				t.Setenv("WB_TEST_GH_LOG", filepath.Join(t.TempDir(), "gh.log"))
				t.Setenv("WB_TEST_PR_STATE_FILE", state)
				receipt, err = resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRoutePullRequest)
				if err != nil || receipt.Status != WorktreeMergePublished {
					t.Fatalf("publish = %+v, %v", receipt, err)
				}
				if err := os.WriteFile(state, []byte("CLOSED\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				receipt.Phase, receipt.Status = test.phase, test.status
				if err := persistWorktreeMergeReceipt(receipt); err != nil {
					t.Fatal(err)
				}
				if lost {
					runEngineGit(t, fixture.canonical, "worktree", "remove", "--force", receipt.Candidate.Worktree)
				}
				stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRoutePullRequest)
				if err == nil || stopped.Status != WorktreeMergeConflict {
					t.Fatalf("resume with a closed pull request = %s/%s, %v; want a recorded conflict", stopped.Phase, stopped.Status, err)
				}
				if err := validateRetiredPublicationReceipt(stopped, stopped.ReceiptPath); err != nil {
					t.Fatalf("acknowledge-retired-publication refuses the recorded conflict: %v", err)
				}
			})
		}
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EAcknowledgeRetiredPublicationReleasesARevertWithAClosedPullRequest(t *testing.T) {
	f := newRevertHistoryFixture(t, "closed-revert", false)
	receipt, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Phase, receipt.Status, receipt.Lane = WorktreeMergePhaseLand, WorktreeMergeConflict, worktreeMergeLaneID("acme/app", "main")
	receipt.PullRequest, receipt.PublishedCandidateSHA = "https://example.test/acme/app/pull/9", receipt.Candidate.SHA
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	installRetiredPublicationGH(t, "acme/app", receipt.PullRequest)
	t.Setenv("WB_TEST_PR_STATE", "CLOSED")
	t.Setenv("WB_TEST_PR_CLOSED_AT", "2026-09-01T00:00:00Z")
	t.Setenv("WB_TEST_PR_MERGED_AT", "")
	t.Setenv("WB_TEST_PR_HEAD_REF", receipt.Candidate.Branch)
	t.Setenv("WB_TEST_PR_HEAD_SHA", receipt.Candidate.SHA)
	t.Setenv("WB_TEST_PR_MERGE_COMMIT_SHA", "")
	if _, err := AcknowledgeRetiredPublication(t.Context(), WorktreeMergeRetiredPublicationAcknowledgementOptions{
		ProjectsRoot: f.engine.githubDir, Receipt: receipt.ReceiptPath, Apply: true, Actor: "reviewer", Reason: "the revert was closed unmerged",
	}); err != nil {
		t.Fatal(err)
	}
	active, err := activeWorktreeMergeLaneReceipt(t.Context(), f.engine.githubDir, filepath.Dir(receipt.ReceiptPath), receipt.Lane)
	if err != nil || active != nil {
		t.Fatalf("lane after the acknowledgement = %+v, %v; want it free", active, err)
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EPrepareRestartsAPushedCandidateThatWasDiscarded(t *testing.T) {
	fixture := newExplicitRootEngineFixture(t)
	source := createMergeSource(t, fixture, "restart-source", "feature/restart", "restart.txt", "restart\n")
	options := WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	}
	receipt, err := PrepareWorktreeMerge(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	installWorktreeMergePublishOnlyPRGH(t)
	t.Setenv("WB_TEST_CANDIDATE_SHA", receipt.Candidate.SHA)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	t.Setenv("WB_TEST_GH_LOG", filepath.Join(t.TempDir(), "gh.log"))
	refusePullRequestCreation(t)
	stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRoutePullRequest)
	if err == nil || stopped.PublishedCandidateSHA == "" || stopped.PullRequest != "" {
		t.Fatalf("failed pull-request creation = %+v, %v", stopped, err)
	}
	if _, err := worktrees.Abort(t.Context(), worktrees.AbortOptions{
		ProjectsRoot: fixture.githubDir, Task: receipt.Candidate.Task, Base: "main", Disposition: worktrees.AbortDiscarded, Apply: true, DeleteRemote: true,
	}); err != nil {
		t.Fatal(err)
	}
	fresh, err := PrepareWorktreeMerge(t.Context(), options)
	if err != nil || fresh.Status != WorktreeMergePrepared || fresh.PublishedCandidateSHA != "" || fresh.PullRequest != "" {
		t.Fatalf("prepare after the discard = %+v, %v", fresh, err)
	}
}

func requestPullRequestJSON(t *testing.T, receipt WorktreeMergeReceipt, state, mergedAt string) {
	t.Helper()
	t.Setenv("WB_TEST_BRANCH_PR_JSON", fmt.Sprintf(
		`[{"html_url":"https://example.test/acme/app/pull/41","state":%q,"merged_at":%q,"head":{"ref":%q,"sha":%q},"base":{"ref":"main"}}]`,
		state, mergedAt, receipt.Candidate.Branch, receipt.PublishedCandidateSHA))
}

// pushedForRecovery pushes a candidate whose pull request cannot be opened.
func pushedForRecovery(t *testing.T) (engineFixture, WorktreeMergePrepareOptions, WorktreeMergeReceipt, func()) {
	t.Helper()
	fixture := newExplicitRootEngineFixture(t)
	source := createMergeSource(t, fixture, "pushed-source", "feature/pushed", "pushed.txt", "candidate\n")
	options := WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	}
	receipt, err := PrepareWorktreeMerge(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	stopped, allow := pushWithoutPullRequest(t, fixture, receipt)
	return fixture, options, stopped, allow
}

func pushWithoutPullRequest(t *testing.T, fixture engineFixture, receipt WorktreeMergeReceipt) (WorktreeMergeReceipt, func()) {
	t.Helper()
	installWorktreeMergePublishOnlyPRGH(t)
	t.Setenv("WB_TEST_CANDIDATE_SHA", receipt.Candidate.SHA)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	t.Setenv("WB_TEST_GH_LOG", filepath.Join(t.TempDir(), "gh.log"))
	allow := refusePullRequestCreation(t)
	stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRoutePullRequest)
	if err == nil || stopped.Phase != WorktreeMergePhaseLand || stopped.Status != WorktreeMergeConflict || stopped.PullRequest != "" || stopped.PublishedCandidateSHA != receipt.Candidate.SHA {
		t.Fatalf("failed pull-request creation = %+v, %v", stopped, err)
	}
	return stopped, allow
}

func remoteCandidateHead(t *testing.T, fixture engineFixture, branch string) string {
	t.Helper()
	return strings.TrimSpace(runEngineGit(t, fixture.repository.CloneURL, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch))
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EResumeNeverPushesBackACandidateBranchThatMoved(t *testing.T) {
	for _, change := range []string{"deleted", "rewound"} {
		t.Run(change, func(t *testing.T) {
			fixture, options, pushed, allow := pushedForRecovery(t)
			allow()
			ref, want := "refs/heads/"+pushed.Candidate.Branch, ""
			if change == "deleted" {
				runEngineGit(t, fixture.repository.CloneURL, "update-ref", "-d", ref)
			} else {
				want = pushed.TargetSHA
				runEngineGit(t, fixture.repository.CloneURL, "update-ref", ref, want)
			}
			stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err == nil || !strings.Contains(err.Error(), "moved from recorded predecessor") || stopped.Status != WorktreeMergeConflict || stopped.PullRequest != "" {
				t.Fatalf("resume after the branch was %s = %+v, %v", change, stopped, err)
			}
			if got := remoteCandidateHead(t, fixture, pushed.Candidate.Branch); got != want {
				t.Fatalf("resume moved the %s branch back to %q; want %q", change, got, want)
			}
			// Preparing the same sources again is the explicit request to publish.
			again, err := PrepareWorktreeMerge(t.Context(), options)
			if err != nil || again.Status != WorktreeMergePrepared || again.PublishedCandidateSHA != "" {
				t.Fatalf("prepare again = %+v, %v", again, err)
			}
			t.Setenv("WB_TEST_CANDIDATE_SHA", again.Candidate.SHA)
			published, err := resumeForRecovery(t, fixture.githubDir, again.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err != nil || published.Status != WorktreeMergePublished {
				t.Fatalf("publish the new attempt = %+v, %v", published, err)
			}
		})
	}
}

// advanceSource commits once more on a source branch and returns its new head.
func advanceSource(t *testing.T, worktree string) string {
	t.Helper()
	writeEngineFile(t, filepath.Join(worktree, "later.txt"), "later\n")
	runEngineGit(t, worktree, "add", "later.txt")
	runEngineGit(t, worktree, "commit", "-m", "advance the source")
	return strings.TrimSpace(runEngineGit(t, worktree, "rev-parse", "HEAD"))
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EResumeRecordsThePullRequestSomeoneElseSettled(t *testing.T) {
	pullRequestLog := func(t *testing.T) string {
		t.Helper()
		log, err := os.ReadFile(os.Getenv("WB_TEST_GH_LOG"))
		if err != nil {
			t.Fatal(err)
		}
		return string(log)
	}
	//nolint:paralleltest // pushedForRecovery calls t.Setenv.
	t.Run("closed, then published again on purpose", func(t *testing.T) {
		fixture, options, pushed, allow := pushedForRecovery(t)
		allow()
		requestPullRequestJSON(t, pushed, "closed", "")
		if stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest); err == nil || !strings.Contains(err.Error(), "to publish the work again on purpose, run `wb worktree merge prepare`") || stopped.PullRequest == "" {
			t.Fatalf("resume with a closed pull request = %+v, %v", stopped, err)
		}
		if again, err := PrepareWorktreeMerge(t.Context(), options); err != nil || again.Status != WorktreeMergePrepared || again.PullRequest != "" {
			t.Fatalf("prepare again on purpose = %+v, %v", again, err)
		}
		published, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
		if err != nil || published.Status != WorktreeMergePublished || !strings.Contains(pullRequestLog(t), "pr create") {
			t.Fatalf("publish again on purpose = %+v, %v", published, err)
		}
	})
	//nolint:paralleltest // pushedForRecovery calls t.Setenv.
	t.Run("closed", func(t *testing.T) {
		fixture, options, pushed, allow := pushedForRecovery(t)
		allow()
		requestPullRequestJSON(t, pushed, "closed", "")
		if _, err := PrepareWorktreeMerge(t.Context(), options); err == nil || !strings.Contains(err.Error(), "was closed without merging; run") {
			t.Fatalf("prepare forgot a closed pull request: %v", err)
		}
		advanceSource(t, pushed.Sources[0].Worktree)
		if _, err := PrepareWorktreeMerge(t.Context(), options); err == nil || !strings.Contains(err.Error(), "was closed without merging; run") {
			t.Fatalf("prepare with an advanced source forgot a closed pull request: %v", err)
		}
		stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
		if err == nil || !strings.Contains(err.Error(), "acknowledge-retired-publication") || stopped.Status != WorktreeMergeConflict || stopped.PullRequest == "" {
			t.Fatalf("resume with a closed pull request = %+v, %v", stopped, err)
		}
		if strings.Contains(pullRequestLog(t), "pr create") {
			t.Fatal("resume opened another pull request after a person closed the first")
		}
		if err := validateRetiredPublicationReceipt(stopped, stopped.ReceiptPath); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("squash merged", func(t *testing.T) {
		fixture, _, pushed, allow := pushedForRecovery(t)
		allow()
		writeEngineFile(t, filepath.Join(fixture.canonical, "pushed.txt"), "candidate\n")
		runEngineGit(t, fixture.canonical, "add", "pushed.txt")
		runEngineGit(t, fixture.canonical, "commit", "-m", "squash merge")
		runEngineGit(t, fixture.canonical, "push", "origin", "main")
		squash := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))
		runEngineGit(t, fixture.repository.CloneURL, "update-ref", "-d", "refs/heads/"+pushed.Candidate.Branch)
		requestPullRequestJSON(t, pushed, "closed", "2026-09-01T00:00:00Z")
		t.Setenv("WB_TEST_MERGE_COMMIT", squash)
		if err := os.WriteFile(os.Getenv("WB_TEST_GH_LOG")+".state", []byte("MERGED"), 0o600); err != nil {
			t.Fatal(err)
		}
		// The fixture's target has no checks, so only the recorded landing counts.
		landed, _ := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
		if landed.LandingSHA != squash || landed.PullRequest == "" {
			t.Fatalf("resume after a squash merge = %+v; want landing %s", landed, squash)
		}
		if got := remoteCandidateHead(t, fixture, pushed.Candidate.Branch); got != "" {
			t.Fatalf("resume pushed the merged branch again: %s", got)
		}
		if strings.Contains(pullRequestLog(t), "pr create") {
			t.Fatal("resume opened an empty pull request for merged work")
		}
	})
	t.Run("unreadable or unsaved", func(t *testing.T) {
		fixture, _, pushed, allow := pushedForRecovery(t)
		allow()
		t.Setenv("WB_TEST_BRANCH_PR_JSON", "{")
		stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
		if err == nil || !strings.Contains(err.Error(), "decode pull requests") || stopped.Status != pushed.Status || stopped.PullRequest != "" {
			t.Fatalf("resume without an answer from GitHub = %+v, %v", stopped, err)
		}
		requestPullRequestJSON(t, pushed, "open", "")
		refused := errors.New("disk full")
		_, err = landWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
			ProjectsRoot: fixture.githubDir, Receipt: pushed.ReceiptPath, Route: WorktreeMergeRoutePullRequest, Timeout: 5 * time.Second,
		}, func(WorktreeMergeReceipt) error { return refused })
		if !errors.Is(err, refused) {
			t.Fatalf("resume that cannot record the pull request = %v", err)
		}
		if strings.Contains(pullRequestLog(t), "pr merge") {
			t.Fatal("resume went on without a recorded pull request")
		}
	})
	//nolint:paralleltest // pushedForRecovery calls t.Setenv.
	t.Run("opened by hand after the source advanced", func(t *testing.T) {
		fixture, options, pushed, _ := pushedForRecovery(t)
		advanceSource(t, pushed.Sources[0].Worktree)
		if stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest); err == nil || stopped.PullRequest != "" {
			t.Fatalf("resume with an advanced source = %+v, %v", stopped, err)
		}
		requestPullRequestJSON(t, pushed, "open", "")
		stopped, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
		if err == nil || stopped.Status != WorktreeMergeConflict || stopped.PullRequest == "" {
			t.Fatalf("resume with the pull request open = %+v, %v; want it recorded", stopped, err)
		}
		refreshed, err := PrepareWorktreeMerge(t.Context(), options)
		if err != nil || refreshed.Status != WorktreeMergePrepared || refreshed.PullRequest != stopped.PullRequest || refreshed.PublishedCandidateSHA != pushed.PublishedCandidateSHA {
			t.Fatalf("prepare the advanced source = %+v, %v", refreshed, err)
		}
	})
}

// loseCheckout removes a worktree without WB, which leaves its branch behind.
func loseCheckout(t *testing.T, fixture engineFixture, worktree, how string) {
	t.Helper()
	if how == "git worktree remove" {
		runEngineGit(t, fixture.canonical, "worktree", "remove", "--force", worktree)
	} else if err := os.RemoveAll(worktree); err != nil {
		t.Fatal(err)
	}
}

func requireCommitsSetAside(t *testing.T, fixture engineFixture, branch, head string) {
	t.Helper()
	if kept := runEngineGit(t, fixture.canonical, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/"); !strings.Contains(kept, branch+"-lost-") || !strings.Contains(kept, " "+head) {
		t.Fatalf("the old candidate %s was not kept: %s", head, kept)
	}
}

// loseCandidate removes a candidate the way how names, then moves the target,
// so that a fresh candidate starts from another commit than the lost one.
func loseCandidate(t *testing.T, fixture engineFixture, receipt WorktreeMergeReceipt, how string) {
	t.Helper()
	if how == "wb worktree abort" {
		if _, err := worktrees.Abort(t.Context(), worktrees.AbortOptions{
			ProjectsRoot: fixture.githubDir, Task: receipt.Candidate.Task, Base: "main", Disposition: worktrees.AbortDiscarded, Apply: true, DeleteRemote: true,
		}); err != nil {
			t.Fatal(err)
		}
	} else {
		loseCheckout(t, fixture, receipt.Candidate.Worktree, how)
	}
	moveTarget(t, fixture, "moved.txt")
}

func moveTarget(t *testing.T, fixture engineFixture, name string) {
	t.Helper()
	writeEngineFile(t, filepath.Join(fixture.canonical, name), "someone else\n")
	runEngineGit(t, fixture.canonical, "add", name)
	runEngineGit(t, fixture.canonical, "commit", "-m", "someone else's work")
	runEngineGit(t, fixture.canonical, "push", "origin", "HEAD:refs/heads/main")
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EALostCandidateCanBePreparedAgainOnANewerTarget(t *testing.T) {
	for _, how := range []string{"git worktree remove", "rm -rf", "wb worktree abort"} {
		for _, phase := range []WorktreeMergePhase{WorktreeMergePhasePrepare, WorktreeMergePhaseLand} {
			t.Run(fmt.Sprintf("%s %s", how, phase), func(t *testing.T) {
				fixture := newExplicitRootEngineFixture(t)
				installWorktreeMergeDirectGH(t)
				t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
				source := createMergeSource(t, fixture, "lost-source", "feature/lost", "lost.txt", "lost\n")
				options := WorktreeMergePrepareOptions{
					ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
				}
				receipt, err := PrepareWorktreeMerge(t.Context(), options)
				if err != nil {
					t.Fatal(err)
				}
				receipt.Phase = phase
				if err := persistWorktreeMergeReceipt(receipt); err != nil {
					t.Fatal(err)
				}
				loseCandidate(t, fixture, receipt, how)
				if stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto); err == nil || stopped.Status != WorktreeMergeConflict {
					t.Fatalf("resume without a candidate = %+v, %v", stopped, err)
				}
				again, err := PrepareWorktreeMerge(t.Context(), options)
				if err != nil || again.Status != WorktreeMergePrepared || again.TargetSHA == receipt.TargetSHA {
					t.Fatalf("prepare again = %+v, %v", again, err)
				}
				if same, err := PrepareWorktreeMerge(t.Context(), options); err != nil || same.Candidate != again.Candidate || !same.UpdatedAt.Equal(again.UpdatedAt) {
					t.Fatalf("a third prepare = %+v, %v; want the receipt of the second", same, err)
				}
				if how != "wb worktree abort" {
					requireCommitsSetAside(t, fixture, receipt.Candidate.Branch, receipt.Candidate.SHA)
				}
				if landed, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto); err != nil || landed.Status != WorktreeMergeLanded {
					t.Fatalf("land the new candidate = %+v, %v", landed, err)
				}
			})
		}
		//nolint:paralleltest // pushedForRecovery calls t.Setenv.
		t.Run(how+" pushed", func(t *testing.T) {
			fixture, options, pushed, _ := pushedForRecovery(t)
			loseCandidate(t, fixture, pushed, how)
			if how != "wb worktree abort" {
				remove := "push --force-with-lease=" + pushed.Candidate.Branch + ":" + pushed.PublishedCandidateSHA + " origin :" + pushed.Candidate.Branch
				if _, err := PrepareWorktreeMerge(t.Context(), options); err == nil || !strings.Contains(err.Error(), remove) {
					t.Fatalf("prepare over a pushed branch = %v; want the command that removes it", err)
				}
				runEngineGit(t, fixture.canonical, strings.Fields(remove)...)
			}
			again, err := PrepareWorktreeMerge(t.Context(), options)
			if err != nil || again.Status != WorktreeMergePrepared || again.PublishedCandidateSHA != "" || again.TargetSHA == pushed.TargetSHA {
				t.Fatalf("prepare again = %+v, %v", again, err)
			}
			if how != "wb worktree abort" {
				requireCommitsSetAside(t, fixture, pushed.Candidate.Branch, pushed.Candidate.SHA)
			}
		})
	}
}

// An interruption can leave a candidate worktree without a receipt, and even
// without the pointer from the worktree to its Work Log claim.
//
//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EAnInterruptedPrepareTakesOverItsCandidate(t *testing.T) {
	for _, lost := range []string{"receipt", "receipt and claim pointer"} {
		t.Run(lost, func(t *testing.T) {
			fixture := newExplicitRootEngineFixture(t)
			installWorktreeMergeDirectGH(t)
			t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
			source := createMergeSource(t, fixture, "cut-source", "feature/cut", "cut.txt", "cut\n")
			options := WorktreeMergePrepareOptions{
				ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
			}
			receipt, err := PrepareWorktreeMerge(t.Context(), options)
			if err != nil {
				t.Fatal(err)
			}
			runEngineGit(t, receipt.Candidate.Worktree, "reset", "--hard", receipt.TargetSHA)
			if err := os.Remove(receipt.ReceiptPath); err != nil {
				t.Fatal(err)
			}
			if lost != "receipt" {
				if err := os.Remove(filepath.Join(receipt.Candidate.Worktree, ".wb-worklog", "recovery.json")); err != nil {
					t.Fatal(err)
				}
			}
			moveTarget(t, fixture, "moved.txt")
			again, err := PrepareWorktreeMerge(t.Context(), options)
			if err != nil || again.Status != WorktreeMergePrepared || again.Candidate.Worktree != receipt.Candidate.Worktree {
				t.Fatalf("prepare after the interruption = %+v, %v", again, err)
			}
			landed, err := LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
				ProjectsRoot: fixture.githubDir, Receipt: again.ReceiptPath, Route: WorktreeMergeRouteAuto, Cleanup: true,
				Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
			})
			if err != nil || landed.Status != WorktreeMergeComplete {
				t.Fatalf("land and clean up = %+v, %v", landed, err)
			}
		})
	}
}

// Someone else merges the pushed candidate, and later work lands after it.
//
//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2ERevertNeverRemovesOtherPeoplesCommits(t *testing.T) {
	for _, merge := range []string{"merge commit", "squash merge", "unproved merge"} {
		for _, checkout := range []string{"candidate kept", "candidate gone"} {
			t.Run(merge+" "+checkout, func(t *testing.T) {
				fixture, _, pushed, allow := pushedForRecovery(t)
				allow()
				if merge != "squash merge" {
					moveTarget(t, fixture, "before.txt")
				}
				before := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))
				if merge == "merge commit" {
					runEngineGit(t, fixture.canonical, "merge", "--no-ff", "-m", "merge pull request", pushed.Candidate.SHA)
				} else {
					runEngineGit(t, fixture.canonical, "merge", "--squash", pushed.Candidate.SHA)
					if merge == "unproved merge" {
						runEngineGit(t, fixture.canonical, "rm", "-f", "before.txt") // the candidate's tree on another parent
					}
					runEngineGit(t, fixture.canonical, "commit", "-m", "squash pull request")
				}
				landing := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))
				moveTarget(t, fixture, "after.txt")
				requestPullRequestJSON(t, pushed, "closed", "2026-09-01T00:00:00Z")
				t.Setenv("WB_TEST_MERGE_COMMIT", landing)
				if err := os.WriteFile(os.Getenv("WB_TEST_GH_LOG")+".state", []byte("MERGED"), 0o600); err != nil {
					t.Fatal(err)
				}
				if checkout == "candidate gone" {
					loseCheckout(t, fixture, pushed.Candidate.Worktree, "git worktree remove")
				}
				// The fixture's target has no checks, so only the recorded landing counts.
				landed, landErr := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
				if checkout == "candidate gone" && merge == "unproved merge" {
					if landErr == nil || !strings.Contains(landErr.Error(), "acknowledge-stranded-landing") || landed.LandingSHA != "" {
						t.Fatalf("resume of a merge that proves no range = %+v, %v", landed, landErr)
					}
					if _, err := AcknowledgeStrandedPullRequestLanding(t.Context(), WorktreeMergeStrandedLandingAcknowledgementOptions{ProjectsRoot: fixture.githubDir, Receipt: pushed.ReceiptPath, Apply: true, Actor: "test", Reason: "merged by hand"}); err != nil {
						t.Fatalf("the named way out refused: %v", err)
					}
					return
				}
				if landed.LandingSHA == "" {
					t.Fatalf("resume recorded no landing: %+v, %v", landed, landErr)
				}
				stored, err := os.ReadFile(pushed.ReceiptPath)
				if err != nil {
					t.Fatal(err)
				}
				reverted, err := PrepareWorktreeMergeRevert(t.Context(), fixture.githubDir, pushed.ReceiptPath, 5*time.Second, 0)
				if checkout == "candidate kept" {
					// Resume recorded the target head, which holds the later work.
					after, readErr := os.ReadFile(pushed.ReceiptPath)
					if err == nil || !strings.Contains(err.Error(), "may hold commits that are not from this landing") || readErr != nil || string(after) != string(stored) {
						t.Fatalf("revert of a range with other people's commits = %+v, %v", reverted, err)
					}
					return
				}
				if landed.LandingSHA != landing || landed.PreviousTargetSHA != before {
					t.Fatalf("recorded %s..%s; want %s..%s", landed.PreviousTargetSHA, landed.LandingSHA, before, landing)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(reverted.Candidate.Worktree, "after.txt")); err != nil {
					t.Fatalf("the revert removed other people's work: %v", err)
				}
				if _, err := os.Stat(filepath.Join(reverted.Candidate.Worktree, "pushed.txt")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the revert kept the landed work: %v", err)
				}
			})
		}
	}
}

func TestE2EARevertDeletedOutsideWBCanBePreparedAgain(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"git worktree remove", "rm -rf"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			f := newRevertHistoryFixture(t, "lost-revert", false)
			receipt, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
			if err != nil {
				t.Fatal(err)
			}
			receipt.Status = WorktreeMergeConflict
			if err := persistWorktreeMergeReceipt(receipt); err != nil {
				t.Fatal(err)
			}
			loseCheckout(t, f.engine, receipt.Candidate.Worktree, how)
			// The receipt recorded no push, so a branch on the remote is not known to be WB's.
			runEngineGit(t, f.engine.canonical, "push", "origin", receipt.Candidate.Branch)
			nobody := githubobserver.WithReader(t.Context(), githubobserver.Reader{Read: func(context.Context, string, ...string) ([]byte, error) { return []byte("[]"), nil }})
			if _, err := PrepareWorktreeMergeRevert(nobody, f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0); err == nil || !strings.Contains(err.Error(), "recorded no push of that commit") {
				t.Fatalf("revert over an unrecorded remote branch = %v", err)
			}
			runEngineGit(t, f.engine.canonical, "push", "origin", ":"+receipt.Candidate.Branch)
			if again, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0); err != nil || again.Status != WorktreeMergePrepared {
				t.Fatalf("revert again = %+v, %v", again, err)
			}
			requireCommitsSetAside(t, f.engine, receipt.Candidate.Branch, receipt.Candidate.SHA)
		})
	}
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EAConflictingTargetLeavesAWayOut(t *testing.T) {
	conflict := func(t *testing.T, fixture engineFixture, name string) {
		t.Helper()
		writeEngineFile(t, filepath.Join(fixture.canonical, name), "someone else\n")
		runEngineGit(t, fixture.canonical, "add", name)
		runEngineGit(t, fixture.canonical, "commit", "-m", "conflicting edit")
		runEngineGit(t, fixture.canonical, "push", "origin", "main")
	}
	for _, phase := range []WorktreeMergePhase{WorktreeMergePhasePrepare, WorktreeMergePhaseLand} {
		t.Run("unpublished "+string(phase), func(t *testing.T) {
			fixture := newExplicitRootEngineFixture(t)
			installWorktreeMergeDirectGH(t)
			t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
			source := createMergeSource(t, fixture, "conflict-source", "feature/conflict", "conflict.txt", "ours\n")
			receipt, err := PrepareWorktreeMerge(t.Context(), WorktreeMergePrepareOptions{
				ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
			})
			if err != nil {
				t.Fatal(err)
			}
			receipt.Phase = phase
			if err := persistWorktreeMergeReceipt(receipt); err != nil {
				t.Fatal(err)
			}
			conflict(t, fixture, "conflict.txt")
			stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
			if err == nil || stopped.Phase != phase || stopped.Status != WorktreeMergeConflict {
				t.Fatalf("resume over a conflicting target = %+v, %v", stopped, err)
			}
			if phase == WorktreeMergePhaseLand {
				options := WorktreeMergeUnpublishedConflictOptions{
					ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Actor: "operator", Reason: "the target conflicts",
				}
				preview, err := AcknowledgeUnpublishedConflict(t.Context(), options)
				if err != nil {
					t.Fatal(err)
				}
				options.Apply, options.ExpectedProofID = true, preview.ID
				if _, err := AcknowledgeUnpublishedConflict(t.Context(), options); err != nil {
					t.Fatal(err)
				}
			}
			active, err := activeWorktreeMergeLaneReceipt(t.Context(), fixture.githubDir, filepath.Dir(receipt.ReceiptPath), receipt.Lane)
			if err != nil || active != nil {
				t.Fatalf("lane after the conflict = %+v, %v; want it free", active, err)
			}
		})
	}
	for _, opened := range []bool{false, true} {
		//nolint:paralleltest // pushedForRecovery calls t.Setenv.
		t.Run(fmt.Sprintf("pushed, pull request %t", opened), func(t *testing.T) {
			fixture, _, pushed, allow := pushedForRecovery(t)
			allow()
			if opened {
				published, err := resumeForRecovery(t, fixture.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
				if err != nil {
					t.Fatal(err)
				}
				pushed = published
			}
			conflict(t, fixture, "pushed.txt")
			land := func() (WorktreeMergeReceipt, error) {
				return LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
					ProjectsRoot: fixture.githubDir, Receipt: pushed.ReceiptPath, Route: WorktreeMergeRoutePullRequest,
					Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
				})
			}
			stopped, err := land()
			if err == nil || stopped.Status != WorktreeMergeConflict || stopped.Candidate.SHA != pushed.Candidate.SHA {
				t.Fatalf("land over a conflicting target = %+v, %v", stopped, err)
			}
			resolveByHand(t, pushed.Candidate.Worktree, "origin/main", "pushed.txt")
			resolved := strings.TrimSpace(runEngineGit(t, pushed.Candidate.Worktree, "rev-parse", "HEAD"))
			landed, err := land()
			if landed.PullRequest == "" || landed.PublishedCandidateSHA != resolved || remoteCandidateHead(t, fixture, pushed.Candidate.Branch) != resolved {
				t.Fatalf("land the resolution = %+v, %v; want %s pushed", landed, err, resolved)
			}
		})
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EARevertPushedWithoutAPullRequestCanBeResumedOrPreparedAgain(t *testing.T) {
	for _, change := range []string{"none", "candidate gone", "closed"} {
		t.Run(change, func(t *testing.T) {
			f := newRevertHistoryFixture(t, "pushed-revert", false)
			receipt, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, f.receipt.ReceiptPath, 5*time.Second, 0)
			if err != nil {
				t.Fatal(err)
			}
			pushed, allow := pushWithoutPullRequest(t, f.engine, receipt)
			allow()
			if change == "closed" {
				requestPullRequestJSON(t, pushed, "closed", "")
				if _, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, pushed.ReceiptPath, 5*time.Second, 0); err == nil || !strings.Contains(err.Error(), "was closed without merging; run") {
					t.Fatalf("revert forgot a closed pull request: %v", err)
				}
				return
			}
			if change == "candidate gone" {
				discardRevertCandidate(t, f)
				again, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, pushed.ReceiptPath, 5*time.Second, 0)
				if err != nil || again.Status != WorktreeMergePrepared || again.PublishedCandidateSHA != "" || *again.RevertOf != *receipt.RevertOf {
					t.Fatalf("revert again = %+v, %v", again, err)
				}
				t.Setenv("WB_TEST_CANDIDATE_SHA", again.Candidate.SHA)
			}
			published, err := resumeForRecovery(t, f.engine.githubDir, pushed.ReceiptPath, WorktreeMergeRoutePullRequest)
			if err != nil || published.Status != WorktreeMergePublished || published.PullRequest == "" {
				t.Fatalf("resume = %+v, %v", published, err)
			}
		})
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EAFailedAutomaticRevertIsReportedAndKeepsTheLanding(t *testing.T) {
	fixture, receipt := landOwnerNativeFixture(t)
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	changed := strings.Fields(runEngineGit(t, receipt.Candidate.Worktree, "diff", "--name-only", receipt.TargetSHA, receipt.Candidate.SHA))[0]
	options := WorktreeMergeLandOptions{
		ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Route: WorktreeMergeRouteDirect, OnFailure: "revert",
		Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond, WaitSlice: 5 * time.Second,
	}
	edited := false
	options.Progress = func(event progress.Event) {
		switch {
		case event.Phase == "publish_target" && event.State == progress.Completed:
			installWorktreeMergeEngineGH(t, fixture, receipt.Candidate.SHA, receipt.Candidate.Branch).writeState(t, "check-conclusion", "failure")
		case event.Phase == "target_checks" && !edited:
			edited = true
			// Someone edits the landed lines before the revert is prepared.
			clone := filepath.Join(t.TempDir(), "other")
			runEngineGit(t, fixture.canonical, "clone", "--branch", "main", fixture.repository.CloneURL, clone)
			writeEngineFile(t, filepath.Join(clone, changed), "edited after the landing\n")
			runEngineGit(t, clone, "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-am", "conflicting edit")
			runEngineGit(t, clone, "push", "origin", "main")
		}
	}
	got, err := LandWorktreeMerge(t.Context(), options)
	clean := "wb worktree abort revert-" + receipt.ID + " --disposition discarded --remote --apply"
	if err == nil || !strings.Contains(err.Error(), "--on-failure revert prepared nothing") || !strings.Contains(err.Error(), clean) {
		t.Fatalf("failed automatic revert = %v; want its reason and %q", err, clean)
	}
	stored, readErr := readWorktreeMergeReceipt(receipt.ReceiptPath)
	if readErr != nil || stored.Status != WorktreeMergePostTargetCIFailed || stored.LandingSHA == "" || stored.LandingSHA != got.LandingSHA || strings.Contains(stored.Failure, "--on-failure") {
		t.Fatalf("the failed revert rewrote the landed receipt: %+v, %v", stored, readErr)
	}
}

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EResumeValidatesACommitPushedBeforeAnyPullRequest(t *testing.T) {
	fixture, _, pushed, allow := pushedForRecovery(t)
	allow()
	writeEngineFile(t, filepath.Join(pushed.Candidate.Worktree, "repair.txt"), "repair\n")
	runEngineGit(t, pushed.Candidate.Worktree, "add", "repair.txt")
	runEngineGit(t, pushed.Candidate.Worktree, "commit", "-m", "repair the candidate")
	runEngineGit(t, pushed.Candidate.Worktree, "push", "origin", "HEAD:refs/heads/"+pushed.Candidate.Branch)
	repaired := strings.TrimSpace(runEngineGit(t, pushed.Candidate.Worktree, "rev-parse", "HEAD"))
	synced, err := SyncIntegrationReceiptPublishedSHA(pushed.ReceiptPath, pushed.PublishedCandidateSHA, repaired, time.Now())
	if err != nil || synced.Status != WorktreeMergeChecksPending || synced.PullRequest != "" {
		t.Fatalf("sync = %+v, %v", synced, err)
	}
	t.Setenv("WB_TEST_CANDIDATE_SHA", repaired)
	landed, err := LandWorktreeMerge(t.Context(), WorktreeMergeLandOptions{
		ProjectsRoot: fixture.githubDir, Receipt: pushed.ReceiptPath, Route: WorktreeMergeRoutePullRequest,
		Timeout: 5 * time.Second, CheckPollInterval: time.Millisecond,
	})
	if landed.PullRequest == "" || landed.Validation.Revision != repaired {
		t.Fatalf("resume = %+v, %v; want %s validated and its pull request open", landed, err, repaired)
	}
}

//nolint:paralleltest // Native merge journeys install process-wide GH/PATH fixtures.
func TestE2EAnAdvancedSourceLeavesAnUnpublishedReceiptAWayOut(t *testing.T) {
	for _, test := range []struct {
		phase  WorktreeMergePhase
		status WorktreeMergeStatus
		noSHA  bool
		resume bool // resume first records the conflict that prepare accepts
	}{
		{phase: WorktreeMergePhasePrepare, status: WorktreeMergePreparing},
		{phase: WorktreeMergePhasePrepare, status: WorktreeMergePrepared},
		{phase: WorktreeMergePhasePrepare, status: WorktreeMergeConflict},
		{phase: WorktreeMergePhasePrepare, status: WorktreeMergeValidationFailed, noSHA: true, resume: true},
		{phase: WorktreeMergePhaseLand, status: WorktreeMergePrepared},
		{phase: WorktreeMergePhaseLand, status: WorktreeMergeConflict},
		{phase: WorktreeMergePhaseLand, status: WorktreeMergeValidationFailed, resume: true},
	} {
		t.Run(fmt.Sprintf("%s %s recorded %t", test.phase, test.status, !test.noSHA), func(t *testing.T) {
			fixture := newExplicitRootEngineFixture(t)
			installWorktreeMergeDirectGH(t)
			t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
			source := createMergeSource(t, fixture, "moving-source", "feature/moving", "first.txt", "first\n")
			options := WorktreeMergePrepareOptions{
				ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
			}
			receipt, err := PrepareWorktreeMerge(t.Context(), options)
			if err != nil {
				t.Fatal(err)
			}
			receipt.Phase, receipt.Status = test.phase, test.status
			if test.noSHA {
				receipt.Candidate.SHA = ""
			}
			if err := persistWorktreeMergeReceipt(receipt); err != nil {
				t.Fatal(err)
			}
			advanced := advanceSource(t, source.WorktreeDir)
			if test.resume {
				stopped, err := resumeForRecovery(t, fixture.githubDir, receipt.ReceiptPath, WorktreeMergeRouteAuto)
				if err == nil || stopped.Status != WorktreeMergeConflict {
					t.Fatalf("resume with an advanced source = %+v, %v", stopped, err)
				}
			}
			refreshed, err := PrepareWorktreeMerge(t.Context(), options)
			if err != nil || refreshed.Status != WorktreeMergePrepared || refreshed.Sources[0].SHA != advanced {
				t.Fatalf("prepare with an advanced source = %+v, %v", refreshed, err)
			}
		})
	}
}

func TestE2ERevertRefusesALandingRangeItCannotProve(t *testing.T) {
	t.Parallel()
	const missing = "1111111111111111111111111111111111111111"
	for _, test := range []struct {
		name, want string
		change     func(t *testing.T, f revertHistoryFixture, receipt *WorktreeMergeReceipt)
	}{
		{"landing unreadable", "the landing cannot be read", func(_ *testing.T, _ revertHistoryFixture, receipt *WorktreeMergeReceipt) {
			receipt.LandingSHA = missing
		}},
		{"landing without a tree", "the landing cannot be read", func(t *testing.T, f revertHistoryFixture, receipt *WorktreeMergeReceipt) {
			broken := "tree " + missing + "\nparent " + receipt.PreviousTargetSHA + "\nauthor T <t@example.test> 1 +0000\ncommitter T <t@example.test> 1 +0000\n\nbroken\n"
			path := filepath.Join(t.TempDir(), "commit")
			if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
				t.Fatal(err)
			}
			receipt.LandingSHA = strings.TrimSpace(runEngineGit(t, f.engine.canonical, "hash-object", "-t", "commit", "-w", "--literally", path))
		}},
		{"candidate unreadable", "the candidate cannot be read", func(_ *testing.T, _ revertHistoryFixture, receipt *WorktreeMergeReceipt) {
			receipt.Candidate.SHA = missing
		}},
		{"other content", "its content is not the candidate's", func(_ *testing.T, _ revertHistoryFixture, receipt *WorktreeMergeReceipt) {
			receipt.Candidate.SHA = receipt.PreviousTargetSHA
		}},
		{"nothing before the landing", "the target before the landing cannot be read", func(t *testing.T, f revertHistoryFixture, receipt *WorktreeMergeReceipt) {
			receipt.LandingSHA = strings.TrimSpace(runEngineGit(t, f.engine.canonical, "commit-tree", receipt.LandingSHA+"^{tree}", "-m", "no parent"))
		}},
		{"target taken in later", "the candidate took in target", func(_ *testing.T, _ revertHistoryFixture, receipt *WorktreeMergeReceipt) {
			receipt.TargetSHA = receipt.LandingSHA
		}},
		{"target refreshed later", "the candidate took in target", func(_ *testing.T, _ revertHistoryFixture, receipt *WorktreeMergeReceipt) {
			receipt.TargetSHA = receipt.PreviousTargetSHA
			receipt.TargetRefreshes = []WorktreeMergeTargetRefresh{{NewTargetSHA: receipt.LandingSHA}}
		}},
		{"remote unreadable", "fetch exact remote target main", func(t *testing.T, f revertHistoryFixture, _ *WorktreeMergeReceipt) {
			runEngineGit(t, f.engine.canonical, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newRevertHistoryFixture(t, "range", false)
			receipt := f.receipt
			test.change(t, f, &receipt)
			if err := persistWorktreeMergeReceipt(receipt); err != nil {
				t.Fatal(err)
			}
			got, err := PrepareWorktreeMergeRevert(t.Context(), f.engine.githubDir, receipt.ReceiptPath, 5*time.Second, 0)
			if err == nil || !strings.Contains(err.Error(), test.want) || got.Phase != receipt.Phase {
				t.Fatalf("revert = %+v, %v; want %q", got, err, test.want)
			}
			if left := runEngineGit(t, f.engine.canonical, "branch", "--list", "wb/revert/*"); left != "" {
				t.Fatalf("the refused revert left %s", left)
			}
		})
	}
}
