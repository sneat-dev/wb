package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeproof"
)

// AbortDisposition makes an unfinished effort legible instead of leaving an
// ambiguous directory behind. Handoff and not_landed retain the worktree for a
// later claim; discarded is the only disposition that removes local Git state.
type AbortDisposition string

const (
	AbortHandoff   AbortDisposition = "handoff"
	AbortNotLanded AbortDisposition = "not_landed"
	AbortDiscarded AbortDisposition = "discarded"
	AbortOrphaned  AbortDisposition = "orphaned"
)

type AbortOptions struct {
	ProjectsRoot string
	Task         string
	Base         string
	// Filter narrows which repositories within the coordinated task are
	// inspected further than today's cheap local Git state, preflighted, and
	// mutated — the same "owner/repository slug (or worktree path) contains
	// this substring" semantics as ListOptions.Filter and the root --filter
	// flag. An empty Filter matches everything, preserving today's
	// all-repositories, all-or-nothing behavior exactly. A repository Filter
	// excludes is reported via AbortResult.Excluded rather than dropped
	// silently, its own ineligibility (if any) never blocks the repositories
	// Filter did select, and it is left completely untouched: the task
	// remains non-terminal until a later abort call resolves it too.
	Filter string
	// All acknowledges that this invocation intentionally applies a terminal
	// disposition to every member of a coordinated task. Multi-repository
	// tasks otherwise require an explicit member filter.
	All         bool
	Disposition AbortDisposition
	Successor   string
	// AbsorbedBy selects the merged GitHub pull request whose immutable
	// metadata proves this clean source was carried by a squash landing. It is
	// accepted only by the terminal discarded path and is re-proved before
	// removal; it never turns a human assertion into deletion authority.
	AbsorbedBy string
	// ClosedPullRequest names a pull request GitHub reports closed WITHOUT
	// merging (a duplicate, a superseded attempt) whose exact head is this
	// checkout's exact head. With Reason it lets the terminal discarded path
	// retire a checkout no merged pull request will ever absorb. It is
	// re-proved before removal and recorded in a durable audit file.
	ClosedPullRequest string
	// ClaimID, Actor, and Reason form the explicit authority boundary for an
	// orphaned terminal record. Orphaned claims have no live checkout from
	// which task/repository identity can be reconstructed, so apply always
	// binds one exact immutable claim rather than guessing from a task name.
	ClaimID string
	Actor   string
	Reason  string
	// SuccessorIdentity is the caller's explicit execution identity declaration
	// for the claim created by an applied handoff/not_landed transition.
	SuccessorIdentity ClaimExecutionIdentity
	DeleteRemote      bool
	Apply             bool
	// beforeAbortRemoval is a test-only race seam immediately before the
	// destructive reinspection. A concurrent writer must make abort refuse,
	// never make its new work disappear.
	beforeReservationRelease func(*cleanupTaskHandle)
	beforeAbortRemoval       func(worktree string)
	// afterAbortWorktreeRemoval simulates interruption after the linked
	// checkout is gone but before its exact local branch is retired.
	afterAbortWorktreeRemoval func(worktree string) error
	// beforeOrphanSeal is a test-only race seam after the read-only plan and
	// claim lock acquisition but before every absence predicate is reread.
	beforeOrphanSeal func()
	// founder carries a `wb worktree retire --discard` decision. Only Discard
	// sets it; see founderDiscard.
	founder *founderDiscard
}

// founderDiscard is the narrow widening a founder's discard decision makes to
// the discarded path: the remote branch may stand anywhere (it is deleted
// under an exact lease on the SHA printed as evidence, not on the local
// head), and dirty bytes are deleted rather than captured, because unneeded
// work is deleted, not archived (founder, 2026-12-18).
type founderDiscard struct {
	// remoteHeads is the origin branch SHA the evidence printed, per
	// repository. A remote that moved since refuses.
	remoteHeads map[string]string
	// beforeRemoteDelete is a test-only seam between the final remote
	// observation and the leased push.
	beforeRemoteDelete func(repository string)
}

// abortTaskNotFoundError is the absence of any live checkout, cleanup backlog
// or reservation for the task.
type abortTaskNotFoundError struct{ task string }

func (e *abortTaskNotFoundError) Error() string {
	return fmt.Sprintf("WB worktree task %q was not found", e.task)
}

// abortResultLayout restores the provenance needed to choose the one logical
// task lock. ListResult carries the physical root for deletion, while
// wbhome.Resolution knows whether that root is the historic readable layout
// or a relocated user placement coordinated from WB_HOME.
func abortResultLayout(resolution wbhome.Resolution, result ListResult) wbhome.Layout {
	for _, layout := range resolution.Read {
		if filepath.Clean(layout.WorktreesRoot) == filepath.Clean(result.WorktreesRoot) {
			layout.Local = layout.Local || result.Local
			return layout
		}
	}
	return wbhome.Layout{WorktreesRoot: result.WorktreesRoot, Local: result.Local}
}

type AbortResult struct {
	ListResult
	Disposition AbortDisposition `json:"disposition"`
	Successor   string           `json:"successor,omitempty"`
	Eligible    bool             `json:"eligible"`
	// Excluded marks a repository that AbortOptions.Filter left out of this
	// run. It is never preflighted or mutated regardless of Eligible, and
	// recording it here — rather than omitting it — is what lets a filtered
	// abort report precisely which repositories still remain unresolved.
	Excluded bool `json:"excluded,omitempty"`
	// ClosedPullRequest is the verified closed-unmerged pull request evidence
	// a --closed-pr discard rests on, including its durable audit record.
	ClosedPullRequest *ClosedPullRequestEvidence `json:"closed_pull_request,omitempty"`
	Applied           bool                       `json:"applied"`
	WorktreeGone      bool                       `json:"worktree_gone"`
	BranchDeleted     bool                       `json:"branch_deleted"`
	RemoteDeleted     bool                       `json:"remote_deleted"`
	BacklogID         string                     `json:"backlog_id,omitempty"`
	DirtyCapture      *DirtyWorktreeEvidence     `json:"dirty_capture,omitempty"`
	// WorkLogRecoveryPlanned discloses the narrow legacy path which will
	// reconstruct a missing private claim from independently corroborated
	// immutable manifest and claimed-outbox evidence. WorkLogRecovered is set
	// only after that audited recovery was durably applied.
	WorkLogRecoveryPlanned bool `json:"work_log_recovery_planned,omitempty"`
	WorkLogRecovered       bool `json:"work_log_recovered,omitempty"`
	// ReservationRuns names immutable pre-apply Work Log reservations this
	// result terminalized. They have no checkout, branch, or remote ref, so
	// discarded recovery retains the prompt archive and needs no --remote.
	ReservationRuns []string `json:"reservation_runs,omitempty"`
	Reason          string   `json:"reason,omitempty"`
	// Quarantined names durable cleanup records this run declined to act on.
	// It is carried on the first result rather than aborting the run: the
	// backlog directory is shared, and somebody else's unreadable record must
	// not be able to refuse this task's abort.
	Quarantined []LifecycleBacklogQuarantine `json:"quarantined,omitempty"`
}

// Abort seals every Work Log in a coordinated task. It is the deliberate
// escape hatch for unused or interrupted claims which cannot meet the merged
// PR evidence required by Cleanup. --apply never destroys resumable work:
// discarded removes a linked checkout only after its exact dirty bytes (when
// present) are retained in the private Work Log archive and the archive/outbox
// is durable.
func Abort(ctx context.Context, options AbortOptions) ([]AbortResult, error) {
	return abortWithPorts(ctx, options, productionAbortPorts())
}

func abortWithPorts(ctx context.Context, options AbortOptions, ports abortPorts) ([]AbortResult, error) {
	projectsRoot, task, base, _, err := normalizeListOptions(ListOptions{ProjectsRoot: options.ProjectsRoot, Task: options.Task, Base: options.Base})
	if err != nil {
		return nil, err
	}
	// Every later preflight and cleanup path must use the same normalized root
	// as ListWithDiagnostics. On macOS, keeping a caller's /var spelling here
	// while Git reports /private/var made a valid canonical clone look outside
	// the projects root during the second abort pass.
	options.ProjectsRoot = projectsRoot
	filter := strings.TrimSpace(options.Filter)
	if task == "" {
		return nil, fmt.Errorf("task is required")
	}
	if options.Disposition != AbortHandoff && options.Disposition != AbortNotLanded && options.Disposition != AbortDiscarded && options.Disposition != AbortOrphaned {
		return nil, fmt.Errorf("disposition must be handoff, not_landed, discarded, or orphaned")
	}
	options.Successor = strings.TrimSpace(options.Successor)
	options.AbsorbedBy = strings.TrimSpace(options.AbsorbedBy)
	options.ClosedPullRequest = strings.TrimSpace(options.ClosedPullRequest)
	terminalWithoutSuccessor := options.Disposition == AbortDiscarded || options.Disposition == AbortOrphaned
	if !terminalWithoutSuccessor && (options.Successor == "" || len(options.Successor) > 200 || strings.ContainsAny(options.Successor, "\x00\r\n")) {
		return nil, fmt.Errorf("--successor is required exactly once for %s", options.Disposition)
	}
	if terminalWithoutSuccessor && options.Successor != "" {
		return nil, fmt.Errorf("--successor cannot be used with %s", options.Disposition)
	}
	if options.AbsorbedBy != "" && options.Disposition != AbortDiscarded {
		return nil, fmt.Errorf("--absorbed-by is valid only with discarded")
	}
	if options.ClosedPullRequest != "" {
		if options.Disposition != AbortDiscarded {
			return nil, fmt.Errorf("--closed-pr is valid only with discarded")
		}
		if options.AbsorbedBy != "" {
			return nil, fmt.Errorf("--closed-pr and --absorbed-by are mutually exclusive: a pull request is either merged or closed unmerged")
		}
		options.Reason = strings.TrimSpace(options.Reason)
		if options.Reason == "" || len(options.Reason) > 500 || strings.ContainsAny(options.Reason, "\x00\r\n") {
			return nil, fmt.Errorf("--reason is required with --closed-pr: one line, at most 500 characters, saying why the pull request was closed")
		}
	}
	identitySupplied := strings.TrimSpace(options.SuccessorIdentity.Model) != "" || strings.TrimSpace(options.SuccessorIdentity.CLI) != "" || strings.TrimSpace(options.SuccessorIdentity.Provider) != ""
	if !terminalWithoutSuccessor && (options.Apply || identitySupplied) {
		if err := validateNewExecutionIdentity(options.SuccessorIdentity); err != nil {
			return nil, err
		}
	} else if terminalWithoutSuccessor && identitySupplied {
		return nil, fmt.Errorf("--model, --cli, and --provider cannot be used with %s", options.Disposition)
	}
	if options.Disposition == AbortOrphaned {
		return abortOrphanedClaim(ctx, options)
	}
	if strings.TrimSpace(options.ClaimID) != "" || strings.TrimSpace(options.Actor) != "" {
		return nil, fmt.Errorf("--claim and --actor are valid only with the orphaned disposition")
	}
	if options.ClosedPullRequest == "" && strings.TrimSpace(options.Reason) != "" {
		return nil, fmt.Errorf("--reason is valid only with the orphaned disposition or --closed-pr")
	}
	resolution, err := ports.resolve(projectsRoot)
	if err != nil {
		return nil, err
	}
	var backlog []lifecycleBacklogRecord
	var backlogQuarantine []LifecycleBacklogQuarantine
	if options.Disposition == AbortDiscarded {
		recognizedWorktreesRoots := make([]string, 0, len(resolution.Read))
		for _, layout := range resolution.Read {
			recognizedWorktreesRoots = append(recognizedWorktreesRoots, layout.WorktreesRoot)
		}
		// A removed local checkout leaves its canonical .worktrees parent in
		// place, while the durable backlog is still authoritative for retiring
		// the exact branch. Include those physical roots even though no live
		// task remains for List to discover.
		localLayouts, _ := ports.discoverLocal(ctx, projectsRoot, "")
		for _, layout := range localLayouts {
			recognizedWorktreesRoots = append(recognizedWorktreesRoots, layout.WorktreesRoot)
		}
		configuredLayouts, configErr := ports.configuredLayouts(nil)
		if configErr != nil {
			return nil, configErr
		}
		for _, layout := range configuredLayouts {
			recognizedWorktreesRoots = append(recognizedWorktreesRoots, layout.WorktreesRoot)
		}
		var quarantined []LifecycleBacklogQuarantine
		backlog, quarantined, err = ports.loadBacklog(ctx, resolution.Write.Home, projectsRoot, recognizedWorktreesRoots, taskSelectionSet([]string{task}), "", string(AbortDiscarded))
		if err != nil {
			return nil, err
		}
		backlogQuarantine = quarantined
	}
	// A detached checkout is the shape every pull-request review leaves behind,
	// and `wb clean` names abort as the way to retire one. Reading the
	// inventory without it would make the named command fail on the exact
	// shape it was named for.
	listed, err := ports.list(ctx, ListOptions{
		ProjectsRoot: projectsRoot, Task: task, Base: base, IncludeDetached: true,
		AbsorbedBy: options.AbsorbedBy, GitHub: options.AbsorbedBy != "",
	})
	if err != nil {
		return nil, err
	}
	if len(listed.Results) == 0 && len(backlog) == 0 {
		if options.Disposition == AbortDiscarded {
			reservationResults, found, reservationErr := ports.reservations(resolution, task, options)
			if reservationErr != nil {
				return reservationResults, reservationErr
			}
			if found {
				return reservationResults, nil
			}
		}
		return nil, &abortTaskNotFoundError{task: task}
	}
	if options.Apply && options.Disposition == AbortDiscarded && !options.DeleteRemote {
		return nil, fmt.Errorf("discarded abort requires remote branch retirement; rerun with --remote")
	}
	results := make([]AbortResult, len(listed.Results))
	for i, entry := range listed.Results {
		eligible := !entry.Locked
		reason := ""
		if entry.Locked {
			// Abort has no recovery authority of its own; point at the one
			// command that does rather than leaving a dead lock unexplained.
			reason = lockedReason(entry, resumeInterruptedCommand(task))
		}
		if options.AbsorbedBy != "" && !entry.AbsorbedAtOrigin {
			eligible = false
			reason = "--absorbed-by proof did not verify"
			if entry.AbsorbedByRejection != "" {
				reason += ": " + entry.AbsorbedByRejection
			}
		}
		if options.AbsorbedBy != "" && !entry.Clean {
			eligible = false
			reason = "--absorbed-by requires a clean worktree"
		}
		excluded := abortRepositoryExcludedByFilter(filter, entry.Repository, entry.WorktreeDir)
		var closed *ClosedPullRequestEvidence
		if options.ClosedPullRequest != "" && eligible && !excluded {
			evidence, rejection, closedErr := verifyClosedPullRequest(ctx, ports.closedPullRequest, entry, options.ClosedPullRequest, options.Reason)
			switch {
			case closedErr != nil:
				eligible, reason = false, "--closed-pr proof could not be read: "+closedErr.Error()
			case rejection != "":
				eligible, reason = false, rejection
			default:
				closed = evidence
			}
		}
		results[i] = AbortResult{ListResult: entry, Disposition: options.Disposition, Successor: options.Successor, Eligible: eligible, Excluded: excluded, Reason: reason, ClosedPullRequest: closed}
	}
	if len(backlogQuarantine) > 0 && len(results) > 0 {
		results[0].Quarantined = backlogQuarantine
	}
	for _, record := range backlog {
		excluded := abortRepositoryExcludedByFilter(filter, record.Repository, record.WorktreeDir)
		results = append(results, AbortResult{ListResult: ListResult{
			Task: record.Task, Repository: record.Repository, CanonicalDir: record.CanonicalDir,
			WorktreeDir: record.WorktreeDir, WorktreesRoot: record.WorktreesRoot,
			Branch: record.Branch, Base: record.Base, HeadSHA: record.HeadSHA,
			External: record.External,
		}, Disposition: AbortDiscarded, Eligible: true, Excluded: excluded, WorktreeGone: true,
			BacklogID: record.ID, Reason: "durable cleanup backlog awaiting exact local branch retirement"})
	}
	if len(results) > 1 && filter == "" && !options.All {
		return results, fmt.Errorf("task %q has %d repositories; select a member with --filter or acknowledge every member with --all", task, len(results))
	}
	// A malformed candidate outside the active --filter selection describes a
	// repository this run already leaves untouched; it must never block the
	// repositories --filter did select. An empty filter matches everything,
	// so this reduces to today's "any diagnostic blocks every result" rule.
	if diagnosticPath := firstFilterMatchingDiagnosticPath(filter, listed.Diagnostics); diagnosticPath != "" {
		for i := range results {
			if results[i].Excluded {
				continue
			}
			results[i].Eligible = false
			results[i].Reason = "task has malformed worktree candidate: " + diagnosticPath
		}
	}
	if !options.Apply {
		for i := range results {
			if results[i].Excluded || results[i].Locked || options.Disposition != AbortDiscarded || results[i].BacklogID != "" {
				continue
			}
			if results[i].Eligible {
				recovery, workLogErr := ports.preflightWorkLog(resolution.Write.Home, options, results[i].ListResult)
				if workLogErr != nil {
					results[i].Eligible = false
					results[i].Reason = "preflight aborted Work Log: " + workLogErr.Error()
					continue
				}
				results[i].WorkLogRecoveryPlanned = recovery
			}
			if options.founder != nil {
				// A founder discard deletes dirty bytes; it never captures them.
				continue
			}
			evidence, captureErr := ports.dirtyEvidence(ctx, results[i].WorktreeDir)
			if captureErr != nil {
				results[i].Eligible = false
				results[i].Reason = captureErr.Error()
				continue
			}
			results[i].DirtyCapture = &evidence
		}
		return results, nil
	}
	for _, result := range results {
		if result.Excluded {
			continue
		}
		if !result.Eligible {
			return results, fmt.Errorf("task %q cannot be aborted safely: %s", task, result.Reason)
		}
	}
	for backlogIndex := range backlog {
		record := &backlog[backlogIndex]
		if abortRepositoryExcludedByFilter(filter, record.Repository, record.WorktreeDir) {
			continue
		}
		if err := ports.resumeBacklog(ctx, resolution.Write.Home, record, options.DeleteRemote); err != nil {
			return results, err
		}
		for resultIndex := range results {
			if results[resultIndex].BacklogID == record.ID {
				results[resultIndex].Applied = true
				results[resultIndex].BranchDeleted = true
				results[resultIndex].Reason = "resumed durable cleanup backlog"
			}
		}
	}
	if len(listed.Results) == 0 {
		return results, nil
	}
	liveScopeEmpty := true
	for i := range listed.Results {
		if !results[i].Excluded {
			liveScopeEmpty = false
			break
		}
	}
	if liveScopeEmpty {
		// --filter selected nothing live to touch (backlog resumption above,
		// if any, already ran); never contend for the task lock for a run that
		// mutates nothing.
		return results, nil
	}
	lockRoot := lifecycleTaskLockRoot(resolution.Write.Home, abortResultLayout(resolution, results[0].ListResult))
	taskHandle, err := ports.acquireTask(lockRoot, results[0].Task)
	if err != nil {
		return results, err
	}
	defer func() {
		_ = taskHandle.lock.release()
		taskHandle.close()
	}()
	// Corroborate every live checkout, exact remote source ref, and private
	// claim before the first terminal write/removal. This is coordinated
	// preflight: a bad second repository cannot be discovered after the first
	// one has already been destroyed.
	for i := range listed.Results {
		if results[i].Excluded {
			continue
		}
		refreshed, remoteHead, dirty, recovery, preflightErr := ports.preflightMember(ctx, projectsRoot, options, taskHandle, results[i], resolution.Write.Home)
		if preflightErr != nil {
			return results, preflightErr
		}
		results[i].ListResult = refreshed
		results[i].RemoteHeadSHA = remoteHead
		results[i].DirtyCapture = dirty
		results[i].WorkLogRecoveryPlanned = recovery
	}
	for i := range listed.Results {
		if results[i].Excluded {
			continue
		}
		result := &results[i]
		if options.Disposition == AbortDiscarded {
			if result.ClosedPullRequest != nil {
				// The plan's GitHub answer is minutes old by now; prove it again
				// against the freshly inspected checkout, then keep the audit
				// record before anything is removed.
				evidence, rejection, closedErr := verifyClosedPullRequest(ctx, ports.closedPullRequest, result.ListResult, options.ClosedPullRequest, options.Reason)
				if closedErr != nil {
					return results, fmt.Errorf("--closed-pr proof could not be re-read for %s: %w", result.Repository, closedErr)
				}
				if rejection != "" {
					return results, fmt.Errorf("--closed-pr proof no longer verifies for %s: %s", result.Repository, rejection)
				}
				result.ClosedPullRequest = evidence
				if err := ports.recordClosedPullRequest(resolution.Write.Home, task, result); err != nil {
					return results, err
				}
			}
			if err := ports.applyDiscarded(ctx, projectsRoot, options, taskHandle, resolution.Write.Home, result); err != nil {
				return results, err
			}
		} else if err := ports.transferWorkLog(resolution.Write.Home, result.WorktreeDir, result.HeadSHA, string(options.Disposition), options.Successor, options.SuccessorIdentity); err != nil {
			return results, fmt.Errorf("transfer resumable work log for %s: %w", result.Repository, err)
		}
		result.Applied = true
	}
	return results, nil
}

// abortPreApplyRenameReservations is the narrow recovery path for a process
// that reserved a new recycle prompt but failed before it published the first
// worktree claim. It never removes a checkout, branch, remote ref, or prompt
// archive. A regular List result or lifecycle backlog bypasses this helper, so
// normal abort safety remains unchanged.
func abortPreApplyRenameReservations(resolution wbhome.Resolution, task string, options AbortOptions) ([]AbortResult, bool, error) {
	reservations, err := findPreApplyRenameReservations(resolution.Write.Home, task)
	if err != nil {
		return nil, false, fmt.Errorf("inspect pre-apply reservation for task %q: %w", task, err)
	}
	if len(reservations) == 0 {
		return nil, false, nil
	}
	result := AbortResult{
		ListResult: ListResult{Task: task}, Disposition: AbortDiscarded, Eligible: true,
		ReservationRuns: reservationRunNames(reservations),
		Reason:          "unclaimed pre-apply Work Log reservation; immutable prompt archive is retained",
	}
	if !options.Apply {
		return []AbortResult{result}, true, nil
	}

	cleanup, cleanupErr := acquirePreApplyReservationTask(resolution, task)
	if cleanupErr != nil {
		return []AbortResult{result}, true, cleanupErr
	}
	if cleanup != nil {
		defer cleanup.close()
		if err := preApplyReservationShellOnly(cleanup); err != nil {
			return []AbortResult{result}, true, err
		}
	}
	for _, reservation := range reservations {
		if err := terminalizePreApplyRenameReservation(resolution.Write.Home, reservation); err != nil {
			return []AbortResult{result}, true, fmt.Errorf("terminalize pre-apply reservation %s: %w", reservation.RunID, err)
		}
	}
	if cleanup != nil {
		if options.beforeReservationRelease != nil {
			options.beforeReservationRelease(cleanup)
		}
		if err := cleanup.lock.release(); err != nil {
			return []AbortResult{result}, true, fmt.Errorf("release pre-apply reservation task lock: %w", err)
		}
		cleanup.lock = operationLock{}
		purgeTerminalTaskLockDebris(cleanup)
		if !removeEmptyTaskDirectory(cleanup) {
			return []AbortResult{result}, true, fmt.Errorf("pre-apply reservation task shell changed before terminal cleanup")
		}
	}
	result.Applied = true
	result.Reason = "terminalized unclaimed pre-apply Work Log reservation; immutable prompt archive retained"
	return []AbortResult{result}, true, nil
}

func reservationRunNames(reservations []preApplyRenameReservationCandidate) []string {
	runs := make([]string, 0, len(reservations))
	for _, reservation := range reservations {
		runs = append(runs, reservation.EffortID+"/"+reservation.RunID)
	}
	return runs
}

// acquirePreApplyReservationTask opens only WB_HOME's logical task shell. A
// crashed rename can leave either a retired lock or its exact dead-owner lock;
// the latter follows the existing interrupted-lock proof before reuse.
func acquirePreApplyReservationTask(resolution wbhome.Resolution, task string) (*cleanupTaskHandle, error) {
	// The reservation shell and its lock are coordination state, so they live
	// in the logical task namespace under the state directory — not in the
	// physical checkout store.
	root := resolution.Write.StateWorktreesRoot()
	if _, err := os.Lstat(filepath.Join(root, task)); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("inspect pre-apply reservation task shell: %w", err)
	}
	cleanup, err := acquireCleanupTaskAt(root, task)
	if err == nil {
		return cleanup, nil
	}
	// Only the existing named interrupted-lock recovery may reclaim a live
	// entry, and it independently proves the recorded owner is conclusively
	// dead before returning the held descriptor.
	recovered, _, recoveryErr := reclaimNamedInterruptedCleanupTask(resolution, task)
	if recoveryErr != nil {
		return nil, fmt.Errorf("recover pre-apply reservation task shell: %w", recoveryErr)
	}
	return recovered, nil
}

func preApplyReservationShellOnly(task *cleanupTaskHandle) error {
	return preApplyReservationShellWithReadObservation(task, nil)
}

func preApplyReservationShellWithReadObservation(task *cleanupTaskHandle, observe func(string, *os.File)) error {
	if task == nil || task.task == nil {
		return fmt.Errorf("pre-apply reservation task shell is unavailable")
	}
	if err := task.validate(); err != nil {
		return err
	}
	if observe != nil {
		observe("seek", task.task)
	}
	if _, err := task.task.Seek(0, 0); err != nil {
		return err
	}
	if observe != nil {
		observe("read", task.task)
	}
	entries, err := task.task.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".lock" || strings.HasPrefix(entry.Name(), ".wb-retired-lock-") {
			continue
		}
		return fmt.Errorf("pre-apply reservation task shell contains %s; preserve it for explicit recovery", entry.Name())
	}
	return nil
}

func (d AbortDisposition) String() string { return strings.TrimSpace(string(d)) }

// abortRepositoryExcludedByFilter reports whether --filter leaves this
// repository out of the run, using the same substring-of-slug-or-path
// semantics as filterMatches/ListOptions.Filter. An empty filter excludes
// nothing, preserving today's all-repositories behavior exactly.
func abortRepositoryExcludedByFilter(filter, repository, worktreeDir string) bool {
	return !filterMatches(filter, repository, worktreeDir)
}

// absorbedAbortSafety keeps the destructive abort path bound to the exact
// proof it showed in its plan. inspectLifecycleWorktree has just fetched the
// target again and re-read GitHub's PR metadata, so a source advance, target
// rewrite, or changed PR receipt cannot reuse a prior dry-run decision.
func absorbedAbortSafety(planned, refreshed ListResult, absorbedBy string) error {
	if strings.TrimSpace(absorbedBy) == "" {
		return nil
	}
	if !refreshed.Clean {
		return fmt.Errorf("--absorbed-by requires a clean worktree")
	}
	if !refreshed.AbsorbedAtOrigin {
		if refreshed.AbsorbedByRejection != "" {
			return fmt.Errorf("--absorbed-by proof no longer verifies: %s", refreshed.AbsorbedByRejection)
		}
		return fmt.Errorf("--absorbed-by proof no longer verifies")
	}
	if refreshed.AbsorbedBySHA != planned.AbsorbedBySHA {
		return fmt.Errorf("--absorbed-by landing changed from %s to %s", planned.AbsorbedBySHA, refreshed.AbsorbedBySHA)
	}
	if !sameAbsorbedPullRequest(planned.MergedPullRequest, refreshed.MergedPullRequest) {
		return fmt.Errorf("--absorbed-by pull request evidence changed")
	}
	return nil
}

func sameAbsorbedPullRequest(left, right *PullRequest) bool {
	return worktreeproof.SameAbsorbedPullRequest(left, right)
}

// firstFilterMatchingDiagnosticPath returns the first malformed-candidate
// path that --filter selects, or "" when none do (including when there are
// no diagnostics at all). An empty filter matches every diagnostic, so a
// non-empty result here reduces to "the first diagnostic" exactly as before
// --filter existed.
func firstFilterMatchingDiagnosticPath(filter string, diagnostics []ListDiagnostic) string {
	for _, diagnostic := range diagnostics {
		if diagnostic.NonBlocking {
			continue
		}
		if filterMatches(filter, diagnostic.Path) {
			return diagnostic.Path
		}
	}
	return ""
}
