package gitwrite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/checkoutmarker"
	"github.com/sneat-dev/wb/internal/runlog"
	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// CommitRequest describes one governed `wb git commit` invocation.
type CommitRequest struct {
	WorkDir        string
	ProjectsRoot   string
	ConfigPath     string
	Message        string
	Amend          bool
	All            bool
	NoVerify       bool
	AllowCanonical bool
	Reason         string
}

// CommitResult is the structured, privacy-safe result of `wb git commit`.
type CommitResult struct {
	SchemaVersion  int                `json:"schema_version"`
	OperationID    string             `json:"operation_id,omitempty"`
	Repository     string             `json:"repository,omitempty"`
	Worktree       string             `json:"worktree"`
	Branch         string             `json:"branch,omitempty"`
	CommitSHA      string             `json:"commit_sha,omitempty"`
	Author         wbconfig.GitAuthor `json:"author,omitempty"`
	Amend          bool               `json:"amend,omitempty"`
	All            bool               `json:"all,omitempty"`
	AllowCanonical bool               `json:"allow_canonical,omitempty"`
	Reason         string             `json:"reason,omitempty"`
	NoVerify       bool               `json:"no_verify,omitempty"`
	Trailers       []string           `json:"trailers,omitempty"`
	HookRan        bool               `json:"hook_ran,omitempty"`
	HookPassed     bool               `json:"hook_passed,omitempty"`
	HookDurationMS int64              `json:"hook_duration_ms,omitempty"`
	QueueWaitMS    int64              `json:"queue_wait_ms,omitempty"`
	CPUUnits       int                `json:"cpu_units,omitempty"`
	DurationMS     int64              `json:"duration_ms"`
	Refusal        *RefusalError      `json:"refusal,omitempty"`
}

// Commit executes a governed Git commit with canonical/default-branch guards,
// configured org/repo identity, WB provenance trailers, CPU-admitted pre-commit
// hooks, and privacy-safe telemetry.
func (s *Service) Commit(ctx context.Context, req CommitRequest) (CommitResult, error) {
	started := s.deps.Now()
	result := CommitResult{
		SchemaVersion:  ResultSchemaVersion,
		Amend:          req.Amend,
		All:            req.All,
		AllowCanonical: req.AllowCanonical,
		Reason:         strings.TrimSpace(req.Reason),
		NoVerify:       req.NoVerify,
	}

	if strings.TrimSpace(req.Message) == "" && !req.Amend {
		refusal := &RefusalError{
			Code:   RefusalInvalidInput,
			Reason: "commit message is required (-m/--message)",
			Remedy: "pass `-m \"<message>\"` or use `--amend` to reuse the existing message",
			Usage:  true,
		}
		result.Refusal = refusal
		return result, refusal
	}
	if req.AllowCanonical && strings.TrimSpace(req.Reason) == "" {
		refusal := &RefusalError{
			Code:   RefusalInvalidInput,
			Reason: "--allow-canonical requires a non-empty --reason",
			Remedy: "pass `--reason \"<why canonical/default-branch commit is required>\"`",
			Usage:  true,
		}
		result.Refusal = refusal
		return result, refusal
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

	actor := s.resolveActorProvenance(info)

	configPath := req.ConfigPath
	if strings.TrimSpace(configPath) == "" {
		configPath = wbconfig.DefaultPath()
	}
	policy, err := s.deps.ResolvePolicy(configPath, info.RepoRoot, info.Repository)
	if err != nil {
		return result, err
	}
	result.Author = policy.Author

	recordFailure := func(refusal *RefusalError, hookOut hookExecutionOutcome) (CommitResult, error) {
		result.Refusal = refusal
		result.DurationMS = nonNegMS(s.deps.Now().Sub(started).Milliseconds())
		_ = s.deps.AppendTelemetry(req.ProjectsRoot, TelemetryEvent{
			Timestamp:        s.deps.Now(),
			OperationID:      result.OperationID,
			EventType:        EventTypeCommit,
			SessionID:        actor.SessionID,
			HarnessSessionID: actor.HarnessSessionID,
			Harness:          actor.Harness,
			Model:            actor.Model,
			AgentID:          actor.AgentID,
			Repository:       info.Repository,
			EffortID:         actor.EffortID,
			Task:             actor.Task,
			RunID:            actor.RunID,
			Branch:           info.Branch,
			Success:          false,
			RefusalCode:      refusal.Code,
			AllowCanonical:   req.AllowCanonical,
			HookBypassed:     req.NoVerify,
			HookRan:          hookOut.Ran,
			HookPassed:       hookOut.Passed,
			HookDurationMS:   hookOut.DurationMS,
			QueueWaitMS:      hookOut.QueueWait.Milliseconds(),
			CPUUnits:         hookOut.CPUUnits,
			DurationMS:       result.DurationMS,
		})
		return result, refusal
	}

	// Canonical-clone guard.
	if info.Kind == checkoutmarker.KindCanonical && !req.AllowCanonical {
		return recordFailure(&RefusalError{
			Code:   RefusalCanonicalClone,
			Reason: fmt.Sprintf("refusing to commit inside canonical clone %s", info.RepoRoot),
			Remedy: "create an isolated worktree with `" + checkoutmarker.StartCommandFor(info.Repository) + "`, or pass `--allow-canonical --reason \"...\"`",
		}, hookExecutionOutcome{})
	}
	// Default-branch guard.
	if isProtectedBranch(info.Branch, info.DefaultBranch) && !req.AllowCanonical {
		return recordFailure(&RefusalError{
			Code:   RefusalDefaultBranch,
			Reason: fmt.Sprintf("refusing to commit directly on default branch %q", info.Branch),
			Remedy: "commit on a feature worktree branch, or pass `--allow-canonical --reason \"...\"`",
		}, hookExecutionOutcome{})
	}
	// --no-verify policy guard.
	if req.NoVerify {
		if !policy.AllowNoVerify {
			return recordFailure(&RefusalError{
				Code:   RefusalNoVerifyDisallowed,
				Reason: "refusing `--no-verify`: repository/user WB git policy forbids bypassing pre-commit hooks",
				Remedy: "remove `--no-verify` and fix hook findings (or enable `git.allow_no_verify: true` in wb.yaml with `--reason`)",
			}, hookExecutionOutcome{})
		}
		if strings.TrimSpace(req.Reason) == "" {
			return recordFailure(&RefusalError{
				Code:   RefusalInvalidInput,
				Reason: "--no-verify requires a non-empty --reason for audit logging",
				Remedy: "pass `--reason \"<audit reason>\"`",
				Usage:  true,
			}, hookExecutionOutcome{})
		}
	}

	// Start runlog recorder so `wb run --history` captures `wb git commit`.
	recorder, _ := s.deps.BeginRunLog(info.RepoRoot, []string{"wb", "git", "commit"}, started)
	result.OperationID = recorder.OperationID

	// Run governed pre-commit hook through CPU admission unless --no-verify was authorized.
	var hookOut hookExecutionOutcome
	if !req.NoVerify {
		var hookEnv []string
		cleanupTempIndex := func() {}
		if req.All {
			tmpIndex, cleanup, idxErr := s.prepareTempAllIndex(ctx, info.RepoRoot)
			if idxErr != nil {
				_ = recorder.Finish(1, 0, 0, s.deps.Now())
				return result, idxErr
			}
			cleanupTempIndex = cleanup
			if tmpIndex != "" {
				hookEnv = append(hookEnv, "GIT_INDEX_FILE="+tmpIndex)
			}
		}
		hookOut, err = s.runGovernedHook(ctx, info.RepoRoot, req.ProjectsRoot, configPath, "pre-commit", 1, hookEnv, nil)
		cleanupTempIndex()
		result.HookRan = hookOut.Ran
		result.HookPassed = hookOut.Passed
		result.HookDurationMS = hookOut.DurationMS
		result.QueueWaitMS = hookOut.QueueWait.Milliseconds()
		result.CPUUnits = hookOut.CPUUnits
		recorder.RecordAdmission(hookOut.CPUUnits, hookOut.QueueWait)
		if err != nil {
			recorder.RecordGitWorkflow(runlog.GitWorkflowTelemetry{
				Branch:         info.Branch,
				HookDurationMS: hookOut.DurationMS,
				HookCaught:     hookOut.Ran && !hookOut.Passed,
			})
			_ = recorder.Finish(1, 0, 0, s.deps.Now())
			if ref, ok := err.(*RefusalError); ok {
				return recordFailure(ref, hookOut)
			}
			return result, err
		}
	}

	// Build final commit message with provenance trailers when enabled.
	commitMessage := req.Message
	if strings.TrimSpace(commitMessage) == "" && req.Amend {
		msgRes, msgErr := s.deps.RunCommand(ctx, info.RepoRoot, nil, nil, "git", "log", "-1", "--pretty=%B")
		if msgErr != nil {
			_ = recorder.Finish(1, 0, 0, s.deps.Now())
			return result, fmt.Errorf("read HEAD commit message for --amend: %w", msgErr)
		}
		commitMessage = strings.TrimRight(msgRes.Stdout, "\n")
	}
	if policy.Trailers {
		commitMessage, result.Trailers = s.attachCommitTrailers(commitMessage, req.ProjectsRoot, info.RepoRoot, actor)
	}

	// Build author/committer env without mutating git config.
	var commitEnv []string
	if policy.Author.Name != "" {
		commitEnv = append(commitEnv,
			"GIT_AUTHOR_NAME="+policy.Author.Name,
			"GIT_COMMITTER_NAME="+policy.Author.Name,
		)
	}
	if policy.Author.Email != "" {
		commitEnv = append(commitEnv,
			"GIT_AUTHOR_EMAIL="+policy.Author.Email,
			"GIT_COMMITTER_EMAIL="+policy.Author.Email,
		)
	}

	// Execute `git commit --no-verify` (the governed pre-commit hook already passed above).
	commitArgs := []string{"commit", "--no-verify"}
	if req.All {
		commitArgs = append(commitArgs, "--all")
	}
	if req.Amend {
		commitArgs = append(commitArgs, "--amend")
	}
	commitArgs = append(commitArgs, "-m", commitMessage)

	commitRes, commitErr := s.deps.RunCommand(ctx, info.RepoRoot, commitEnv, nil, "git", commitArgs...)
	if commitErr != nil {
		combined := strings.TrimSpace(commitRes.Stdout + "\n" + commitRes.Stderr)
		_ = recorder.Finish(1, commitRes.UserCPU, commitRes.SystemCPU, s.deps.Now())
		if isNothingToCommitOutput(combined) {
			return recordFailure(&RefusalError{
				Code:   RefusalNothingToCommit,
				Reason: "nothing to commit",
				Remedy: "stage changes with `git add` or pass `--all` to commit modified tracked files",
			}, hookOut)
		}
		return result, fmt.Errorf("git commit failed: %s", firstNonEmpty(combined, commitErr.Error()))
	}

	shaRes, shaErr := s.deps.RunCommand(ctx, info.RepoRoot, nil, nil, "git", "rev-parse", "HEAD")
	if shaErr == nil {
		result.CommitSHA = strings.TrimSpace(shaRes.Stdout)
	}
	result.DurationMS = nonNegMS(s.deps.Now().Sub(started).Milliseconds())

	recorder.RecordGitWorkflow(runlog.GitWorkflowTelemetry{
		CommitSHA:      result.CommitSHA,
		Branch:         info.Branch,
		HookDurationMS: result.HookDurationMS,
	})
	_ = recorder.Finish(0, commitRes.UserCPU, commitRes.SystemCPU, s.deps.Now())

	_ = s.deps.AppendTelemetry(req.ProjectsRoot, TelemetryEvent{
		Timestamp:        s.deps.Now(),
		OperationID:      result.OperationID,
		EventType:        EventTypeCommit,
		SessionID:        actor.SessionID,
		HarnessSessionID: actor.HarnessSessionID,
		Harness:          actor.Harness,
		Model:            actor.Model,
		AgentID:          actor.AgentID,
		Repository:       info.Repository,
		EffortID:         actor.EffortID,
		Task:             actor.Task,
		RunID:            actor.RunID,
		Branch:           info.Branch,
		CommitSHA:        result.CommitSHA,
		Success:          true,
		AllowCanonical:   req.AllowCanonical,
		HookBypassed:     req.NoVerify,
		HookRan:          result.HookRan,
		HookPassed:       result.HookPassed,
		HookDurationMS:   result.HookDurationMS,
		QueueWaitMS:      result.QueueWaitMS,
		CPUUnits:         result.CPUUnits,
		DurationMS:       result.DurationMS,
	})
	return result, nil
}

func (s *Service) attachCommitTrailers(message, projectsRoot, repoRoot string, actor actorProvenance) (string, []string) {
	var added []string
	if actor.EffortID != "" {
		next := appendGitTrailer(message, "Wb-Effort", actor.EffortID)
		if next != message {
			added = append(added, "Wb-Effort: "+actor.EffortID)
			message = next
		}
	}
	if actor.SessionID != "" {
		next := appendGitTrailer(message, "Wb-Session", actor.SessionID)
		if next != message {
			added = append(added, "Wb-Session: "+actor.SessionID)
			message = next
		}
	}
	if raw := strings.TrimSpace(s.deps.UmbrellaForWorktree(projectsRoot, repoRoot)); raw != "" {
		if ref, err := umbrella.Parse(raw, ""); err == nil && !ref.IsZero() {
			next := umbrella.AppendTrailer(message, ref)
			if next != message {
				added = append(added, umbrella.TrailerKey+": "+ref.String())
				message = next
			}
		}
	}
	return message, added
}

func (s *Service) prepareTempAllIndex(ctx context.Context, repoRoot string) (string, func(), error) {
	noop := func() {}
	idxRes, err := s.deps.RunCommand(ctx, repoRoot, nil, nil, "git", "rev-parse", "--git-path", "index")
	if err != nil {
		return "", noop, nil
	}
	indexPath := strings.TrimSpace(idxRes.Stdout)
	if !filepath.IsAbs(indexPath) {
		indexPath = filepath.Join(repoRoot, indexPath)
	}
	info, err := os.Stat(indexPath)
	if err != nil {
		return "", noop, nil
	}
	origBytes, err := os.ReadFile(indexPath)
	if err != nil {
		return "", noop, nil
	}
	tmpPath, err := s.deps.WriteTempFile("wb-git-commit-index-*", origBytes)
	if err != nil {
		return "", noop, fmt.Errorf("copy temporary index: %w", err)
	}
	cleanup := func() { _ = os.Remove(tmpPath) }
	// As in gitops.CopyIndex: with a newer time Git takes a file rewritten in
	// the same second at the same size as unchanged, and the hook would check
	// other content than the commit holds.
	if err := os.Chtimes(tmpPath, info.ModTime(), info.ModTime()); err != nil {
		cleanup()
		return "", noop, fmt.Errorf("date temporary index: %w", err)
	}
	if _, err := s.deps.RunCommand(ctx, repoRoot, []string{"GIT_INDEX_FILE=" + tmpPath}, nil, "git", "add", "-u"); err != nil {
		cleanup()
		return "", noop, fmt.Errorf("stage tracked modifications in temporary index: %w", err)
	}
	return tmpPath, cleanup, nil
}

func isNothingToCommitOutput(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "nothing to commit") || strings.Contains(lower, "nothing added to commit")
}
