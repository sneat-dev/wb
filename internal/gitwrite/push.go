package gitwrite

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/landinglane"
	"github.com/sneat-dev/wb/internal/locallink"
	"github.com/sneat-dev/wb/internal/runlog"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/sneat-dev/wb/internal/wbhome"
)

const (
	zeroGitSHA               = "0000000000000000000000000000000000000000"
	defaultCIWaitSliceWindow = 8 * time.Minute
)

// PushRequest describes one governed `wb git push` invocation.
type PushRequest struct {
	WorkDir        string
	ProjectsRoot   string
	ConfigPath     string
	Remote         string
	ForceWithLease bool
	Reason         string
	SkipPreflight  bool
	Wait           bool
	Progress       func(githubchecks.PullRequestWaitProgress)
}

// CIWaitSummary holds the exact-head CI wait handoff outcome when --wait is used.
type CIWaitSummary struct {
	Status     string                              `json:"status"`
	Summary    string                              `json:"summary,omitempty"`
	DurationMS int64                               `json:"duration_ms"`
	ResumeArgs []string                            `json:"resume_args,omitempty"`
	Result     *githubchecks.PullRequestWaitResult `json:"result,omitempty"`
}

// PushResult is the structured, privacy-safe result of `wb git push`.
type PushResult struct {
	SchemaVersion       int                    `json:"schema_version"`
	OperationID         string                 `json:"operation_id,omitempty"`
	Repository          string                 `json:"repository,omitempty"`
	Worktree            string                 `json:"worktree"`
	Branch              string                 `json:"branch,omitempty"`
	TargetBranch        string                 `json:"target_branch,omitempty"`
	Remote              string                 `json:"remote"`
	CommitSHA           string                 `json:"commit_sha,omitempty"`
	PreviousRemoteSHA   string                 `json:"previous_remote_sha,omitempty"`
	SetUpstream         bool                   `json:"set_upstream,omitempty"`
	ForceWithLease      bool                   `json:"force_with_lease,omitempty"`
	Reason              string                 `json:"reason,omitempty"`
	PreflightSkipped    bool                   `json:"preflight_skipped,omitempty"`
	PreflightPassed     bool                   `json:"preflight_passed,omitempty"`
	PreflightDurationMS int64                  `json:"preflight_duration_ms,omitempty"`
	PreflightChecks     []PreflightCheckResult `json:"preflight_checks,omitempty"`
	HookRan             bool                   `json:"hook_ran,omitempty"`
	HookPassed          bool                   `json:"hook_passed,omitempty"`
	HookDurationMS      int64                  `json:"hook_duration_ms,omitempty"`
	QueueWaitMS         int64                  `json:"queue_wait_ms,omitempty"`
	CPUUnits            int                    `json:"cpu_units,omitempty"`
	MergeReceiptUpdated bool                   `json:"merge_receipt_updated,omitempty"`
	MergeReceiptID      string                 `json:"merge_receipt_id,omitempty"`
	MergeReceiptPath    string                 `json:"merge_receipt_path,omitempty"`
	PRNumber            int                    `json:"pr_number,omitempty"`
	PRURL               string                 `json:"pr_url,omitempty"`
	CIWait              *CIWaitSummary         `json:"ci_wait,omitempty"`
	DurationMS          int64                  `json:"duration_ms"`
	Refusal             *RefusalError          `json:"refusal,omitempty"`
}

// Push executes a governed Git push with protected-branch guards, live-link
// checks, lane/lease ownership verification, merge-receipt CAS consistency,
// CI-parity preflight checks, CPU-admitted pre-push hooks, automatic upstream
// tracking, optional `--wait` CI handoff, and privacy-safe telemetry.
func (s *Service) Push(ctx context.Context, req PushRequest) (PushResult, error) {
	started := s.deps.Now()
	remote := strings.TrimSpace(req.Remote)
	if remote == "" {
		remote = "origin"
	}
	result := PushResult{
		SchemaVersion:    ResultSchemaVersion,
		Remote:           remote,
		ForceWithLease:   req.ForceWithLease,
		Reason:           strings.TrimSpace(req.Reason),
		PreflightSkipped: req.SkipPreflight,
	}

	info, err := s.inspectCheckout(ctx, req.WorkDir, req.ProjectsRoot)
	if err != nil {
		if ref, ok := err.(*RefusalError); ok {
			result.Refusal = ref
		}
		return result, err
	}
	result.Worktree = info.RepoRoot
	result.Repository = info.Repository
	result.Branch = info.Branch
	result.TargetBranch = info.BaseBranch

	actor := s.resolveActorProvenance(info)

	// Live local link guard (fail-closed on unreadable state; exitUsage=2 to match WB's landing surface contract).
	links, linkErr := s.deps.CheckLiveLinks(req.ProjectsRoot, info.RepoRoot)
	if linkErr != nil {
		return result, fmt.Errorf("check live local links: %w", linkErr)
	}
	if len(links) > 0 {
		refusal := &RefusalError{
			Code:   RefusalLiveLocalLink,
			Reason: locallink.RefusalMessage(info.RepoRoot, links),
			Usage:  true,
		}
		result.Refusal = refusal
		return result, refusal
	}

	configPath := req.ConfigPath
	if strings.TrimSpace(configPath) == "" {
		configPath = wbconfig.DefaultPath()
	}
	policy, err := s.deps.ResolvePolicy(configPath, info.RepoRoot, info.Repository)
	if err != nil {
		return result, err
	}

	recordFailure := func(refusal *RefusalError, pf PreflightReport, pfRan bool, hookOut hookExecutionOutcome) (PushResult, error) {
		result.Refusal = refusal
		result.DurationMS = nonNegMS(s.deps.Now().Sub(started).Milliseconds())
		_ = s.deps.AppendTelemetry(req.ProjectsRoot, TelemetryEvent{
			Timestamp:             s.deps.Now(),
			OperationID:           result.OperationID,
			EventType:             EventTypePush,
			SessionID:             actor.SessionID,
			HarnessSessionID:      actor.HarnessSessionID,
			Harness:               actor.Harness,
			Model:                 actor.Model,
			AgentID:               actor.AgentID,
			Repository:            info.Repository,
			EffortID:              actor.EffortID,
			Task:                  actor.Task,
			RunID:                 actor.RunID,
			Branch:                info.Branch,
			CommitSHA:             result.CommitSHA,
			PreviousRemoteSHA:     result.PreviousRemoteSHA,
			MergeReceiptID:        result.MergeReceiptID,
			Success:               false,
			RefusalCode:           refusal.Code,
			PreflightRan:          pfRan,
			PreflightSkipped:      req.SkipPreflight,
			PreflightPassed:       pf.Passed,
			PreflightDurationMS:   pf.DurationMS,
			PreflightFailedChecks: pf.FailedChecks,
			HookRan:               hookOut.Ran,
			HookPassed:            hookOut.Passed,
			HookDurationMS:        hookOut.DurationMS,
			QueueWaitMS:           hookOut.QueueWait.Milliseconds(),
			CPUUnits:              hookOut.CPUUnits,
			ForceWithLease:        req.ForceWithLease,
			DurationMS:            result.DurationMS,
		})
		return result, refusal
	}

	if info.Branch == "" {
		return recordFailure(&RefusalError{
			Code:   RefusalDetachedHead,
			Reason: "HEAD is detached; cannot push without a named branch",
			Remedy: "check out a feature worktree branch before pushing",
		}, PreflightReport{}, false, hookExecutionOutcome{})
	}

	// Refuse pushing directly to protected/default branches.
	if isProtectedBranch(info.Branch, info.DefaultBranch) {
		return recordFailure(&RefusalError{
			Code:   RefusalProtectedBranch,
			Reason: fmt.Sprintf("refusing to push directly to protected/default branch %q", info.Branch),
			Remedy: "push a feature branch and land via `wb worktree land` or `wb pr create`",
		}, PreflightReport{}, false, hookExecutionOutcome{})
	}

	headRes, err := s.deps.RunCommand(ctx, info.RepoRoot, nil, nil, "git", "rev-parse", "HEAD")
	if err != nil {
		return result, fmt.Errorf("resolve HEAD commit SHA: %w", err)
	}
	headSHA := strings.TrimSpace(headRes.Stdout)
	result.CommitSHA = headSHA

	// Check active integration receipt for this candidate branch (origin only: non-origin forks must never mutate origin's merge receipt).
	var integrationReceipt *IntegrationReceiptView
	if remote == "origin" && s.deps.FindIntegrationReceipt != nil && info.Repository != "" {
		matched, findErr := s.deps.FindIntegrationReceipt(req.ProjectsRoot, info.Repository, info.Branch)
		if findErr != nil {
			return result, fmt.Errorf("inspect merge receipts: %w", findErr)
		}
		integrationReceipt = matched
		if integrationReceipt != nil {
			result.MergeReceiptID = integrationReceipt.ReceiptID
			result.MergeReceiptPath = integrationReceipt.ReceiptPath
			if integrationReceipt.Target != "" {
				result.TargetBranch = integrationReceipt.Target
			}
		}
	}

	// Shared / integration branch force-push requires --reason.
	sharedBranch := isSharedOrIntegrationBranch(info.Branch) || integrationReceipt != nil
	if req.ForceWithLease && sharedBranch && strings.TrimSpace(req.Reason) == "" {
		return recordFailure(&RefusalError{
			Code:   RefusalForceReasonRequired,
			Reason: fmt.Sprintf("refusing `--force-with-lease` on shared/integration branch %q without `--reason`", info.Branch),
			Remedy: "pass `--reason \"<why history rewrite is safe>\"`",
			Usage:  true,
		}, PreflightReport{}, false, hookExecutionOutcome{})
	}

	// Lane/lease ownership check (fail-closed on unreadable/corrupt lane records).
	if info.Repository != "" && req.ProjectsRoot != "" {
		home, homeErr := wbhome.Root(req.ProjectsRoot)
		if homeErr != nil {
			return result, fmt.Errorf("resolve WB home for lane ownership check: %w", homeErr)
		}
		laneRec, exists, readErr := s.deps.ReadLandingLane(home, info.Repository, result.TargetBranch)
		if readErr != nil {
			return result, fmt.Errorf("read landing lane %s/%s: %w", info.Repository, result.TargetBranch, readErr)
		}
		if exists && isForeignLiveLaneOwner(laneRec, actor.SessionID) {
			return recordFailure(&RefusalError{
				Code:   RefusalLaneConflict,
				Reason: fmt.Sprintf("landing lane %s/%s is currently owned by live session %s (pid %d)", info.Repository, result.TargetBranch, laneRec.Owner.WBSessionID, laneRec.Owner.PID),
				Remedy: fmt.Sprintf("coordinate with session %s or wait until it releases the lane (`wb lane release %s --target %s`)", laneRec.Owner.WBSessionID, info.Repository, result.TargetBranch),
			}, PreflightReport{}, false, hookExecutionOutcome{})
		}
	}

	// Active merge-lane source claim check (when pushing a source branch owned by an active batch).
	if integrationReceipt == nil && s.deps.ActiveMergeLaneClaim != nil && info.Repository != "" {
		claim, claimErr := s.deps.ActiveMergeLaneClaim(req.ProjectsRoot, info.Repository, info.Branch)
		if claimErr != nil {
			return result, fmt.Errorf("check merge lane claims: %w", claimErr)
		}
		if claim != nil {
			return recordFailure(&RefusalError{
				Code:   RefusalBranchClaimedByLane,
				Reason: fmt.Sprintf("branch %q is claimed by active merge lane %s (status %s, receipt %s)", info.Branch, claim.Lane, claim.Status, claim.ReceiptPath),
				Remedy: fmt.Sprintf("inspect or resume the merge receipt (`wb worktree merge land %s`) instead of pushing out-of-band", claim.ReceiptPath),
			}, PreflightReport{}, false, hookExecutionOutcome{})
		}
	}

	// Query remote ref SHA for CAS checks, pre-push hook stdin, and force-with-lease.
	remoteRef := "refs/heads/" + info.Branch
	remoteSHA, err := s.lookupRemoteBranchSHA(ctx, info.RepoRoot, remote, info.Branch)
	if err != nil {
		return result, err
	}
	if remoteSHA == "" {
		result.PreviousRemoteSHA = zeroGitSHA
	} else {
		result.PreviousRemoteSHA = remoteSHA
	}

	// Integration receipt consistency check before pushing (includes deleted remote branch detection).
	if integrationReceipt != nil && integrationReceipt.PublishedCandidateSHA != "" {
		if remoteSHA != integrationReceipt.PublishedCandidateSHA {
			observed := firstNonEmpty(remoteSHA, "<absent>")
			return recordFailure(&RefusalError{
				Code: RefusalReceiptOutOfSync,
				Reason: fmt.Sprintf(
					"integration branch %q remote HEAD (%s) does not match merge receipt %s published_candidate_sha (%s)",
					info.Branch, observed, integrationReceipt.ReceiptID, integrationReceipt.PublishedCandidateSHA,
				),
				Remedy: fmt.Sprintf("fetch %s/%s and reconcile with receipt %s before pushing", remote, info.Branch, integrationReceipt.ReceiptPath),
			}, PreflightReport{}, false, hookExecutionOutcome{})
		}
		if !req.ForceWithLease {
			if !s.isAncestor(ctx, info.RepoRoot, integrationReceipt.PublishedCandidateSHA, headSHA) {
				return recordFailure(&RefusalError{
					Code: RefusalNonFastForward,
					Reason: fmt.Sprintf(
						"local HEAD (%s) is not a fast-forward descendant of receipt %s published_candidate_sha (%s)",
						headSHA, integrationReceipt.ReceiptID, integrationReceipt.PublishedCandidateSHA,
					),
					Remedy: "merge/rebase on top of the published candidate, or pass `--force-with-lease --reason \"...\"`",
				}, PreflightReport{}, false, hookExecutionOutcome{})
			}
		}
	}

	// Start runlog recorder for `wb run --history`.
	recorder, _ := s.deps.BeginRunLog(info.RepoRoot, []string{"wb", "git", "push"}, started)
	result.OperationID = recorder.OperationID

	// Run preflight CI-parity checks unless --skip-preflight is set.
	var preflight PreflightReport
	preflightRan := false
	if !req.SkipPreflight {
		preflightRan = true
		preflight = s.RunPreflight(ctx, info.RepoRoot, policy.Preflight)
		result.PreflightPassed = preflight.Passed
		result.PreflightDurationMS = preflight.DurationMS
		result.PreflightChecks = preflight.Checks
		if !preflight.Passed {
			recorder.RecordGitWorkflow(runlog.GitWorkflowTelemetry{
				CommitSHA:           headSHA,
				Branch:              info.Branch,
				PreflightDurationMS: preflight.DurationMS,
				PreflightCaught:     true,
			})
			_ = recorder.Finish(1, 0, 0, s.deps.Now())
			var msgs, remedies []string
			for _, c := range preflight.Checks {
				if c.Status == "failed" {
					msgs = append(msgs, fmt.Sprintf("%s: %s", c.Name, c.Message))
					if c.Remedy != "" {
						remedies = append(remedies, c.Remedy)
					}
				}
			}
			return recordFailure(&RefusalError{
				Code:   RefusalPreflightFailed,
				Reason: "preflight CI-parity check failed: " + strings.Join(msgs, "; "),
				Remedy: strings.Join(remedies, "; "),
			}, preflight, preflightRan, hookExecutionOutcome{})
		}
	}

	// Run pre-push hooks through WB's CPU admission queue.
	remoteURL := remote
	if urlRes, uErr := s.deps.RunCommand(ctx, info.RepoRoot, nil, nil, "git", "remote", "get-url", remote); uErr == nil {
		if trimmed := strings.TrimSpace(urlRes.Stdout); trimmed != "" {
			remoteURL = trimmed
		}
	}
	hookStdin := fmt.Sprintf("refs/heads/%s %s %s %s\n", info.Branch, headSHA, remoteRef, result.PreviousRemoteSHA)
	hookOut, err := s.runGovernedHook(ctx, info.RepoRoot, req.ProjectsRoot, configPath, "pre-push", 2, nil, strings.NewReader(hookStdin), remote, remoteURL)
	result.HookRan = hookOut.Ran
	result.HookPassed = hookOut.Passed
	result.HookDurationMS = hookOut.DurationMS
	result.QueueWaitMS = hookOut.QueueWait.Milliseconds()
	result.CPUUnits = hookOut.CPUUnits
	recorder.RecordAdmission(hookOut.CPUUnits, hookOut.QueueWait)
	if err != nil {
		recorder.RecordGitWorkflow(runlog.GitWorkflowTelemetry{
			CommitSHA:           headSHA,
			Branch:              info.Branch,
			PreflightDurationMS: preflight.DurationMS,
			HookDurationMS:      hookOut.DurationMS,
			HookCaught:          hookOut.Ran && !hookOut.Passed,
		})
		_ = recorder.Finish(1, 0, 0, s.deps.Now())
		if ref, ok := err.(*RefusalError); ok {
			return recordFailure(ref, preflight, preflightRan, hookOut)
		}
		return result, err
	}

	// Determine whether upstream needs to be set automatically.
	hasUpstream := s.hasUpstream(ctx, info.RepoRoot)
	result.SetUpstream = !hasUpstream

	// Execute `git push --no-verify` (governed pre-push hook already passed above).
	pushArgs := []string{"push", "--no-verify"}
	if !hasUpstream {
		pushArgs = append(pushArgs, "-u")
	}
	if req.ForceWithLease {
		leaseSpec := remoteRef + ":"
		if remoteSHA != "" {
			leaseSpec += remoteSHA
		}
		pushArgs = append(pushArgs, "--force-with-lease="+leaseSpec)
	}
	pushArgs = append(pushArgs, remote, "HEAD:"+remoteRef)

	pushRes, pushErr := s.deps.RunCommand(ctx, info.RepoRoot, nil, nil, "git", pushArgs...)
	if pushErr != nil {
		_ = recorder.Finish(1, pushRes.UserCPU, pushRes.SystemCPU, s.deps.Now())
		combined := strings.TrimSpace(pushRes.Stderr + "\n" + pushRes.Stdout)
		return result, fmt.Errorf("git push failed: %s", firstNonEmpty(combined, pushErr.Error()))
	}

	// Atomically sync integration merge receipt when pushing a managed candidate branch.
	if integrationReceipt != nil && s.deps.SyncIntegrationReceipt != nil {
		if err := s.deps.SyncIntegrationReceipt(integrationReceipt.ReceiptPath, integrationReceipt.PublishedCandidateSHA, headSHA, s.deps.Now()); err != nil {
			_ = recorder.Finish(1, pushRes.UserCPU, pushRes.SystemCPU, s.deps.Now())
			return result, fmt.Errorf("push succeeded (%s) but failed to update merge receipt %s: %w", headSHA, integrationReceipt.ReceiptPath, err)
		}
		result.MergeReceiptUpdated = true
	}

	// Optional seamless CI wait handoff (`--wait`).
	var ciOutcome string
	var ciDurationMS int64
	var waitErr error
	if req.Wait {
		ciStart := s.deps.Now()
		prRef := ""
		if openPR, prErr := s.deps.LookupOpenPullRequest(ctx, info.RepoRoot, info.Repository, info.Branch); prErr == nil && openPR != nil {
			result.PRNumber = openPR.Number
			result.PRURL = openPR.URL
			prRef = firstNonEmpty(openPR.URL, fmt.Sprintf("%d", openPR.Number))
			if openPR.BaseBranch != "" {
				result.TargetBranch = openPR.BaseBranch
			}
		} else if integrationReceipt != nil && integrationReceipt.PullRequest != "" {
			prRef = integrationReceipt.PullRequest
			result.PRURL = integrationReceipt.PullRequest
		}

		// In PR mode WaitForCommitChecks compares Target against the PR base branch;
		// in direct-push mode (no open PR) Target MUST be the pushed branch itself.
		waitTarget := info.Branch
		if prRef != "" {
			waitTarget = result.TargetBranch
		}
		waitRes, err := s.deps.WaitChecks(ctx, githubchecks.PullRequestWaitOptions{
			Repository:        info.Repository,
			PullRequest:       prRef,
			Target:            waitTarget,
			Head:              headSHA,
			Slice:             defaultCIWaitSliceWindow,
			CheckPollInterval: githubchecks.DefaultCheckPollInterval,
			Progress:          req.Progress,
		})
		ciDurationMS = nonNegMS(s.deps.Now().Sub(ciStart).Milliseconds())
		if err != nil {
			waitErr = fmt.Errorf("ci wait failed: %w", err)
			ciOutcome = "failed"
		} else {
			ciOutcome = string(waitRes.Status)
			summary := &CIWaitSummary{
				Status:     string(waitRes.Status),
				Summary:    waitRes.Reason,
				DurationMS: ciDurationMS,
				Result:     &waitRes,
			}
			if waitRes.Status != githubchecks.PullRequestWaitPassed {
				summary.ResumeArgs = buildCIWaitResumeArgs(info.Repository, waitTarget, headSHA, prRef)
				waitErr = &RefusalError{
					Code:   RefusalCIWaitIncomplete,
					Reason: firstNonEmpty(waitRes.Reason, fmt.Sprintf("CI checks for %s ended with status %s", headSHA, waitRes.Status)),
					Remedy: "resume with: " + strings.Join(summary.ResumeArgs, " "),
				}
			}
			result.CIWait = summary
		}
	}

	result.DurationMS = nonNegMS(s.deps.Now().Sub(started).Milliseconds())
	exitCode := 0
	if waitErr != nil {
		exitCode = 1
	}
	recorder.RecordGitWorkflow(runlog.GitWorkflowTelemetry{
		CommitSHA:           headSHA,
		Branch:              info.Branch,
		PRNumber:            result.PRNumber,
		PreflightDurationMS: result.PreflightDurationMS,
		HookDurationMS:      result.HookDurationMS,
		CIOutcome:           ciOutcome,
	})
	_ = recorder.Finish(exitCode, pushRes.UserCPU, pushRes.SystemCPU, s.deps.Now())

	_ = s.deps.AppendTelemetry(req.ProjectsRoot, TelemetryEvent{
		Timestamp:           s.deps.Now(),
		OperationID:         result.OperationID,
		EventType:           EventTypePush,
		SessionID:           actor.SessionID,
		HarnessSessionID:    actor.HarnessSessionID,
		Harness:             actor.Harness,
		Model:               actor.Model,
		AgentID:             actor.AgentID,
		Repository:          info.Repository,
		EffortID:            actor.EffortID,
		Task:                actor.Task,
		RunID:               actor.RunID,
		Branch:              info.Branch,
		CommitSHA:           headSHA,
		PreviousRemoteSHA:   result.PreviousRemoteSHA,
		PRNumber:            result.PRNumber,
		PRURL:               result.PRURL,
		MergeReceiptID:      result.MergeReceiptID,
		Success:             waitErr == nil,
		PreflightRan:        preflightRan,
		PreflightSkipped:    req.SkipPreflight,
		PreflightPassed:     result.PreflightPassed,
		PreflightDurationMS: result.PreflightDurationMS,
		HookRan:             result.HookRan,
		HookPassed:          result.HookPassed,
		HookDurationMS:      result.HookDurationMS,
		QueueWaitMS:         result.QueueWaitMS,
		CPUUnits:            result.CPUUnits,
		ForceWithLease:      req.ForceWithLease,
		CIOutcome:           ciOutcome,
		CIDurationMS:        ciDurationMS,
		DurationMS:          result.DurationMS,
	})

	if waitErr != nil {
		if ref, ok := waitErr.(*RefusalError); ok {
			result.Refusal = ref
		}
		return result, waitErr
	}
	return result, nil
}

func (s *Service) lookupRemoteBranchSHA(ctx context.Context, repoRoot, remote, branch string) (string, error) {
	ref := "refs/heads/" + branch
	res, err := s.deps.RunCommand(ctx, repoRoot, nil, nil, "git", "ls-remote", "--heads", remote, ref)
	if err != nil {
		return "", fmt.Errorf("inspect remote ref %s on %s: %w", ref, remote, err)
	}
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == ref {
			return fields[0], nil
		}
	}
	return "", nil
}

func (s *Service) isAncestor(ctx context.Context, repoRoot, olderSHA, newerSHA string) bool {
	_, err := s.deps.RunCommand(ctx, repoRoot, nil, nil, "git", "merge-base", "--is-ancestor", olderSHA, newerSHA)
	return err == nil
}

func (s *Service) hasUpstream(ctx context.Context, repoRoot string) bool {
	res, err := s.deps.RunCommand(ctx, repoRoot, nil, nil, "git", "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	return err == nil && strings.TrimSpace(res.Stdout) != ""
}

func isForeignLiveLaneOwner(rec landinglane.Record, currentSessionID string) bool {
	if strings.TrimSpace(rec.Owner.WBSessionID) == "" {
		return false
	}
	if currentSessionID != "" && rec.Owner.WBSessionID == currentSessionID {
		return false
	}
	if rec.Owner.PID <= 0 {
		return false
	}
	return session.ProcessAlive(rec.Owner.PID)
}

func lookupOpenPullRequestWithRunner(ctx context.Context, run CommandRunner, dir, repository, branch string) (*OpenPullRequestView, error) {
	args := []string{"pr", "list", "--head", branch, "--state", "open", "--json", "number,url,baseRefName", "--limit", "1"}
	if strings.TrimSpace(repository) != "" {
		args = append(args, "--repo", repository)
	}
	res, err := run(ctx, dir, nil, nil, "gh", args...)
	if err != nil {
		return nil, err
	}
	var prs []struct {
		Number      int    `json:"number"`
		URL         string `json:"url"`
		BaseRefName string `json:"baseRefName"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &prs); err != nil || len(prs) == 0 {
		return nil, err
	}
	return &OpenPullRequestView{
		Number:     prs[0].Number,
		URL:        prs[0].URL,
		BaseBranch: prs[0].BaseRefName,
	}, nil
}

func buildCIWaitResumeArgs(repository, target, head, pr string) []string {
	args := []string{"wb", "ci", "wait", "--repo", repository, "--target", target, "--head", head}
	if strings.TrimSpace(pr) != "" {
		args = append(args, "--pr", pr)
	}
	return args
}
