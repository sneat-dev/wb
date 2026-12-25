//go:build e2e

package orchestrate

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

//nolint:paralleltest // Native merge journey installs a process-wide GH/PATH fixture.
func TestE2EResumeKeepsALandingWhoseConflictCandidateHadAdvanced(t *testing.T) {
	fixture := newExplicitRootEngineFixture(t)
	first := createMergeSource(t, fixture, "elsewhere-first", "feature/elsewhere-first", "shared.txt", "first\n")
	second := createMergeSource(t, fixture, "elsewhere-second", "feature/elsewhere-second", "shared.txt", "second\n")
	receipt, err := PrepareWorktreeMerge(t.Context(), WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{first.WorktreeDir, second.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	})
	if err == nil || receipt.Status != WorktreeMergeConflict || receipt.Candidate.SHA == "" {
		t.Fatalf("prepare = %+v, %v; want a recorded conflict", receipt, err)
	}
	merge := exec.Command("git", "merge", "--no-commit", receipt.Sources[1].SHA)
	merge.Dir = receipt.Candidate.Worktree
	if output, mergeErr := merge.CombinedOutput(); mergeErr == nil {
		t.Fatalf("manual merge did not reproduce the conflict: %s", output)
	}
	writeEngineFile(t, filepath.Join(receipt.Candidate.Worktree, "shared.txt"), "resolved\n")
	runEngineGit(t, receipt.Candidate.Worktree, "add", "shared.txt")
	runEngineGit(t, receipt.Candidate.Worktree, "commit", "-m", "resolve conflict")
	resolved := strings.TrimSpace(runEngineGit(t, receipt.Candidate.Worktree, "rev-parse", "HEAD"))
	if advanced, advanceErr := advanceResolvedConflictWorktreeMergeCandidate(t.Context(), fixture.githubDir, &receipt, 5*time.Second, 0); advanceErr != nil || !advanced {
		t.Fatalf("advance = %t, %v", advanced, advanceErr)
	}
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	// The resolved work reaches the target by another route before resume runs.
	runEngineGit(t, fixture.canonical, "merge", "--no-ff", "-m", "land it elsewhere", resolved)
	runEngineGit(t, fixture.canonical, "push", "origin", "main")
	target := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)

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
