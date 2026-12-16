package orchestrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/sneat-dev/wb/internal/githubchecks"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/progress"
)

// mergedByGitHubAutoMergeDetail is the candidate_checks phase's progress
// detail when the wait ends because GitHub's own armed auto-merge landed the
// pull request mid-wait — every observed check was green, so this is a
// success to report, never the generic wait-result status string
// ("failed"), which every one of GitHub's checks contradicts. See #600/#614.
const mergedByGitHubAutoMergeDetail = "merged by GitHub auto-merge"

// awaitLandablePullRequest is the shared wait-and-arm engine both `wb pr
// land` and the worktree-merge PR route drive to reach a green, mergeable
// head. It loops bringing a candidate that is behind its target up to date
// and waiting for its checks, and arms GitHub auto-merge once, just before
// the first wait — after the update step, so a conflicting update refuses
// with nothing armed, and only where arming would not bypass a guard the
// caller enforces (see armAutoMergeBeforeWait). A GitHub merge that
// completes mid-wait (because auto-merge is on) is the success it is rather
// than a moved target. The engine never withdraws auto-merge: on a refusal
// or error the caller does, for an arming it owns.
//
// evidence is mutated in place with the same keys `wb pr land` has always
// recorded ("auto_merge", "head", "updated_onto_target"); callers that do not
// want those recorded pass a throwaway map.
//
// options.headUpdated, when non-nil, is called after every successful
// update-branch and re-read with the previous and the updated head SHA. A
// non-nil error aborts the wait immediately and is returned as err — the
// caller decided the update cannot be trusted to continue on.
func awaitLandablePullRequest(
	ctx context.Context,
	options PullRequestLandOptions,
	view githubchecks.PullRequestView,
	number, subject, body string,
	evidence map[string]string,
) (updatedView githubchecks.PullRequestView, waited githubchecks.PullRequestWaitResult, autoMergeArmed, mergedByGitHub bool, refusal *landRefusal, err error) {
	if evidence == nil {
		evidence = map[string]string{}
	}
	updatedView = view
	if options.mergeQueue != nil {
		// On a merge-queue target GitHub's auto-merge means "enqueue when
		// ready", an authorization WB would hand over before the pull request's
		// own checks were observed. WB enqueues itself once they pass.
		evidence["auto_merge"] = "not armed: " + updatedView.Base.Ref + " merges through its merge queue, which WB enqueues once the pull request's own checks pass"
	}

	// The merge queue builds its merge group on the current target, so a
	// candidate behind it needs no update-branch and no fresh CI cycle.
	updates := !options.NoUpdateBranch && len(options.KeepCommits) == 0 && options.mergeQueue == nil
	pollInterval := options.CheckPollInterval
	if pollInterval <= 0 {
		pollInterval = githubchecks.DefaultCheckPollInterval
	}
	deadline := waitDeadline(options)
	armStepDone := false
	for {
		remaining := remainingWaitBudget(options, deadline)
		// A budget no longer than one poll cannot observe anything; it is
		// spent, and spent is pending, not an error.
		if remaining <= pollInterval {
			waited = githubchecks.PendingResult(githubchecks.PullRequestWaitResult{
				Status: githubchecks.PullRequestWaitPending, Repository: options.Repository, PullRequest: number,
				Target: updatedView.Base.Ref, Head: updatedView.Head.SHA,
				Reason: "landing wait budget elapsed before checks settled",
			})
			return updatedView, waited, autoMergeArmed, false, nil, nil
		}

		freshnessUnknown := false
		if updates {
			behind, reason := candidateIsBehindTarget(ctx, options.Repository, updatedView.Base.Ref, updatedView.Head.SHA)
			// A transient read failure is not a passed precondition: wait,
			// but do not arm, until a later round proves the candidate fresh.
			freshnessUnknown = reason != ""
			if reason != "" && !githubobserver.IsTransientReadReason(reason) {
				return updatedView, waited, autoMergeArmed, false, nil, fmt.Errorf("determine whether %s#%s is behind %s: %s", options.Repository, number, updatedView.Base.Ref, reason)
			}
			if behind {
				reportPullRequestLandProgress(options.OperationProgress, "update_branch", progress.Started, shortMergeRevision(updatedView.Head.SHA), 0, 0)
				previousHead := updatedView.Head.SHA
				updatedHead, updateReason := updatePullRequestBranch(ctx, options.Repository, number, updatedView.Head.SHA, options.OperationProgress)
				if updateReason != "" {
					if updateBranchConflict(updateReason) {
						// A conflict is the author's to resolve, and their
						// resolution is a new head nobody has reviewed: the
						// caller withdraws any auto-merge this landing armed.
						return updatedView, waited, autoMergeArmed, false, &landRefusal{
							code:    LandRefusalUpdateConflict,
							reason:  "candidate is behind " + updatedView.Base.Ref + " and updating it conflicts; resolving that is a judgement WB does not make for you: " + updateReason,
							command: "resolve the conflict on " + updatedView.Head.Ref + ", push, then: wb pr land " + options.Repository + "#" + number,
						}, nil
					}
					if !updateBranchHeadMoved(updateReason) {
						return updatedView, waited, autoMergeArmed, false, nil, fmt.Errorf("update %s#%s onto %s: %s", options.Repository, number, updatedView.Base.Ref, updateReason)
					}
					// Someone pushed between the read and the update: the
					// compare-and-swap did its job. Re-read and go round.
				}
				updatedView, err = githubchecks.ReadPullRequest(ctx, options.Repository, number)
				if err != nil {
					return updatedView, waited, autoMergeArmed, false, nil, err
				}
				evidence["head"] = shortMergeRevision(updatedView.Head.SHA)
				if updateReason != "" {
					continue
				}
				// Red-team finding M3: the re-read head MUST match what the
				// update-branch write itself reported advancing to. Without
				// this check, a force-push landing a crafted head [P, X] in
				// the window between the update-branch write and this re-read
				// could be recorded as a trusted update-branch advance (via
				// options.headUpdated below) even though nothing here ever
				// verified X's shape - bypassing the M-A guard the hook
				// otherwise enforces. Refuse rather than adopt an untraced
				// head; CI still gates whatever eventually lands.
				if updatedView.Head.SHA != updatedHead {
					return updatedView, waited, autoMergeArmed, false, &landRefusal{
						code: LandRefusalHeadMoved,
						reason: fmt.Sprintf(
							"update-branch reported the new head as %s but the re-read pull request head is %s; refusing to adopt an untraced advance",
							shortMergeRevision(updatedHead), shortMergeRevision(updatedView.Head.SHA)),
						command: "wb pr land " + options.Repository + "#" + number,
					}, nil
				}
				evidence["updated_onto_target"] = shortMergeRevision(updatedHead)
				if options.headUpdated != nil {
					// The worktree-merge PR route's own hook (M3's
					// persist-first ordering) owns fast-forwarding its
					// candidate worktree; calling #611/#613's local-worktree
					// sync here too would double-fast-forward the same
					// branch through two independent code paths.
					if hookErr := options.headUpdated(previousHead, updatedHead); hookErr != nil {
						return updatedView, waited, autoMergeArmed, false, nil, hookErr
					}
				} else if syncNote := syncLocalWorktreeAfterUpdateBranch(ctx, options, updatedView.Head.Ref, updatedHead); syncNote != "" {
					// The plain `wb pr land` route (red-team finding #611,
					// #613): once a server-side update-branch has advanced
					// the pull request's head, bring the local WB worktree
					// that holds this branch (if any) up to it too, so a
					// follow-up commit and push from that worktree are not
					// rejected as non-fast-forward.
					evidence["local_sync"] = syncNote
					reportPullRequestLandProgress(options.OperationProgress, "sync_worktree", progress.Completed, syncNote, 0, 0)
				}
				reportPullRequestLandProgress(options.OperationProgress, "update_branch", progress.Completed, shortMergeRevision(updatedView.Head.SHA), 0, 0)
				continue
			}
		} else if !armStepDone && options.mergeQueue == nil && !options.NoAutoMerge {
			// --no-update-branch still never arms a candidate that is behind
			// its target, or whose freshness cannot be read: GitHub would
			// merge it unfenced on an --allow-unfenced target.
			behind, reason := candidateIsBehindTarget(ctx, options.Repository, updatedView.Base.Ref, updatedView.Head.SHA)
			freshnessUnknown = reason != "" || behind
		}

		// Arm auto-merge only now, once per call: after the candidate is up
		// to date with its target (a conflicting update refuses above with
		// nothing armed) and after the caller's beforeArm check of the exact
		// head GitHub would merge. Armed this late it still outlives a wait
		// that ends pending, which is what it is for.
		if !armStepDone && !freshnessUnknown {
			armStepDone = true
			var armRefusal *landRefusal
			autoMergeArmed, armRefusal = armAutoMergeBeforeWait(ctx, options, updatedView, number, subject, body, evidence)
			if armRefusal != nil {
				return updatedView, waited, false, false, armRefusal, nil
			}
		}

		waitOptions := githubchecks.PullRequestWaitOptions{
			Repository:        options.Repository,
			PullRequest:       number,
			Target:            updatedView.Base.Ref,
			Head:              updatedView.Head.SHA,
			AllowUnfenced:     options.AllowUnfenced,
			MergeQueue:        options.mergeQueue != nil,
			WaiveChecks:       options.waitWaivedChecks(),
			Slice:             remaining,
			CheckPollInterval: options.CheckPollInterval,
			Progress:          options.Progress,
			OperationProgress: options.OperationProgress,
		}
		reportPullRequestLandProgress(options.OperationProgress, "candidate_checks", progress.Waiting, shortMergeRevision(updatedView.Head.SHA), 0, 0)
		// This wait can run the remaining budget in one call: keep the lane's
		// heartbeat fresh throughout so it never goes stale out from under
		// this still-live session. See startLandingLaneHeartbeat. A no-op
		// when options.Lane was never populated.
		stopLaneHeartbeat := startLandingLaneHeartbeat(options.ProjectsRoot, options.Repository, updatedView.Base.Ref, options.Lane.Owner.WBSessionID, 0)
		observed, waitErr := waitForPullRequestLandChecks(ctx, waitOptions)
		stopLaneHeartbeat()
		if waitErr != nil {
			return updatedView, waited, autoMergeArmed, false, nil, waitErr
		}
		waited = observed
		if waited.Status == githubchecks.PullRequestWaitPassed {
			reportPullRequestLandProgress(options.OperationProgress, "candidate_checks", progress.Completed, string(waited.Status), len(waited.Checks), len(waited.Checks))
			return updatedView, waited, autoMergeArmed, false, nil, nil
		}

		// With auto-merge armed, GitHub normally merges within seconds of the
		// checks going green — usually before the confirming observation —
		// and the wait then sees the target move past the head and reports
		// failure. That is the success path, not a red check: find out
		// before judging - and, crucially, before reporting the phase's
		// progress line below. Red-team finding (the #600 auto-merge label):
		// reporting "failed" here first and only discovering the GitHub
		// auto-merge afterwards is exactly what produced
		// "candidate checks: 10/10: failed" on a pull request every one of
		// whose checks was green and that GitHub had already merged.
		if autoMergeArmed || updatedView.AutoMerge != nil {
			if merged, readErr := githubchecks.ReadPullRequest(ctx, options.Repository, number); readErr == nil && merged.Merged {
				reportPullRequestLandProgress(options.OperationProgress, "candidate_checks", progress.Completed, mergedByGitHubAutoMergeDetail, len(waited.Checks), len(waited.Checks))
				// Report the head GitHub merged, which a push during the
				// wait can have replaced: the receipt and the branch lease
				// must name it, not the head this wait started from.
				return merged, waited, autoMergeArmed, true, nil, nil
			}
		}
		reportPullRequestLandProgress(options.OperationProgress, "candidate_checks", progress.Completed, string(waited.Status), len(waited.Checks), len(waited.Checks))

		// The wait reports a target that moved under the head as a failure.
		// When updating is allowed that is not a verdict on the work: bring
		// it up to date and wait again.
		if updates && waited.Status == githubchecks.PullRequestWaitFailed && targetMovedUnderHead(waited.Reason) {
			if behind, reason := candidateIsBehindTarget(ctx, options.Repository, updatedView.Base.Ref, updatedView.Head.SHA); reason == "" && behind {
				reportPullRequestLandProgress(options.OperationProgress, "update_branch", progress.Started, "target advanced during the wait", 0, 0)
				continue
			}
		}
		return updatedView, waited, autoMergeArmed, false, nil, nil
	}
}

// mergeOrAdoptAutoMerge performs the merge write, or — when armed auto-merge
// already won the race to the same green head — adopts that as the landing
// instead of treating GitHub's refusal as an error.
//
// mergedByGitHub short-circuits straight to adopting: it means the caller's
// own wait already observed the pull request merged, so issuing a second
// merge write would only be refused for a reason that is not a finding.
func mergeOrAdoptAutoMerge(
	ctx context.Context,
	options PullRequestLandOptions,
	number, head, mergeMethod, subject, body string,
	autoMergeArmed, mergedByGitHub bool,
	evidence map[string]string,
) (mergeSHA string, refusal *landRefusal, err error) {
	if options.beforeMerge != nil {
		options.beforeMerge()
	}
	if mergedByGitHub {
		if evidence != nil {
			evidence["merged_by"] = "github auto-merge"
		}
		return "", nil, nil
	}
	reportPullRequestLandProgress(options.OperationProgress, "merge_pull_request", progress.Started, shortMergeRevision(head), 0, 0)
	merge, mergeRefused, mergeErr := mergePullRequest(ctx, options.Repository, number, head, mergeMethod, subject, body)
	if mergeErr != nil {
		if errors.Is(mergeErr, githubobserver.ErrTransientMutationOutcomeUnknown) {
			// The merge write may have succeeded before its response was lost.
			// Re-read instead of issuing a second mutation. Only an exact merged
			// head is safe to adopt; otherwise preserve the resumable unknown
			// outcome for a later invocation.
			merged, readErr := githubchecks.ReadPullRequest(ctx, options.Repository, number)
			if readErr == nil && merged.Merged && merged.Head.SHA == head {
				return "", nil, nil
			}
			if readErr != nil {
				return "", nil, fmt.Errorf("%w; verify merge outcome: %v", mergeErr, readErr)
			}
		}
		return "", nil, mergeErr
	}
	if mergeRefused != nil {
		// Armed auto-merge can win the race to the same green head; a
		// refusal then means GitHub merged it, which is a landing.
		merged, readErr := githubchecks.ReadPullRequest(ctx, options.Repository, number)
		if !autoMergeArmed || readErr != nil || !merged.Merged || merged.Head.SHA != head {
			return "", mergeRefused, nil
		}
		if evidence != nil {
			evidence["merged_by"] = "github auto-merge"
		}
		return "", nil, nil
	}
	reportPullRequestLandProgress(options.OperationProgress, "merge_pull_request", progress.Completed, shortMergeRevision(merge), 0, 0)
	return merge, nil, nil
}

// armAutoMergeBeforeWait arms GitHub auto-merge on view's exact head, unless
// the target merges through a queue, --no-auto-merge is set, arming would skip
// one of this verb's guards, or auto-merge is already on. armed reports only
// an arming this call performed. A non-nil refusal comes from the caller's
// beforeArm check and means nothing was armed.
//
// An auto-merge that is already on is left exactly as it is: re-arming it
// would replace someone else's merge method and message, and the caller, not
// this engine, decides whether it may withdraw it.
func armAutoMergeBeforeWait(ctx context.Context, options PullRequestLandOptions, view githubchecks.PullRequestView, number, subject, body string, evidence map[string]string) (armed bool, refusal *landRefusal) {
	if options.mergeQueue != nil || options.NoAutoMerge {
		return false, nil
	}
	if options.beforeArm != nil {
		refusal, skip := options.beforeArm(view)
		if refusal != nil {
			return false, refusal
		}
		if skip != "" {
			evidence["auto_merge"] = "not armed: " + skip
			return false, nil
		}
	}
	if view.AutoMerge != nil {
		if _, recorded := evidence["auto_merge"]; !recorded {
			evidence["auto_merge"] = "already on before this invocation; left as it is"
		}
		return false, nil
	}
	reportPullRequestLandProgress(options.OperationProgress, "arm_auto_merge", progress.Started, options.Repository+"#"+number, 0, 0)
	if bypassed := autoMergeBypassesAGuard(ctx, options, view.Base.Ref); bypassed != "" {
		evidence["auto_merge"] = "not armed: " + bypassed
		reportPullRequestLandProgress(options.OperationProgress, "arm_auto_merge", progress.Completed, "skipped: "+bypassed, 0, 0)
		return false, nil
	}
	if armReason := enablePullRequestAutoMerge(ctx, options.Repository, number, options.MergeMethod, view.Head.SHA, subject, body); armReason != "" {
		// The request can take effect although its response was lost. It
		// was off a moment ago, so an auto-merge on now is this arming's,
		// and the caller must be able to withdraw it.
		fresh, readErr := githubchecks.ReadPullRequest(ctx, options.Repository, number)
		if readErr != nil {
			// Neither the request nor the re-read can say whether GitHub
			// applied it: treat it as armed, so a refusal tries to turn it
			// off and says so if it cannot.
			evidence["auto_merge"] = "possibly armed: the request reported " + armReason + " and the pull request could not be re-read"
			reportPullRequestLandProgress(options.OperationProgress, "arm_auto_merge", progress.Completed, "possibly armed", 0, 0)
			return true, nil
		}
		if fresh.AutoMerge != nil && !fresh.Merged && !autoMergeReplacedByAnother(ctx, fresh.AutoMerge, autoMergeTitled(subject)) {
			evidence["auto_merge"] = "armed before waiting (GitHub applied it although the request reported: " + armReason + ")"
			reportPullRequestLandProgress(options.OperationProgress, "arm_auto_merge", progress.Completed, "armed", 0, 0)
			return true, nil
		}
		evidence["auto_merge"] = "not armed: " + armReason
		reportPullRequestLandProgress(options.OperationProgress, "arm_auto_merge", progress.Failed, armReason, 0, 0)
		return false, nil
	}
	evidence["auto_merge"] = "armed before waiting"
	reportPullRequestLandProgress(options.OperationProgress, "arm_auto_merge", progress.Completed, "armed", 0, 0)
	return true, nil
}
