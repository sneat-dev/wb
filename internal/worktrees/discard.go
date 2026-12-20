package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/wbhome"
)

// Founder discard is the supported way to delete unmerged work the founder
// has decided to drop (`wb worktree retire <task> --discard`). A dry run
// prints the evidence and a plan digest over it; --apply must name that
// digest, recomputes the evidence under the task lock and refuses on any
// difference, so it can only delete what the founder was shown. It then
// deletes each remote branch under an exact lease, removes each checkout
// and local branch, and seals each Work Log claim "discarded" last. Nothing
// is archived unless --keep-tag asks for a retired/* pin (founder,
// 2026-12-18).

// DiscardReason is recorded with every founder discard.
const DiscardReason = "discarded by founder decision"

// discardNameCap bounds the dirty and ignored file names one repository
// prints.
const discardNameCap = 20

// DiscardActor names who ran an applied discard; it is recorded in every
// audit record and in the report.
type DiscardActor struct {
	Session string `json:"session,omitempty"`
	AgentID string `json:"agent_id,omitempty"`
	Model   string `json:"model,omitempty"`
	Runtime string `json:"runtime,omitempty"`
	Machine string `json:"machine,omitempty"`
}

// DiscardOptions selects one task to discard in every repository it holds.
type DiscardOptions struct {
	ProjectsRoot string
	Task         string
	Apply        bool
	// Plan is the digest a dry run printed. Apply refuses without it and
	// refuses when the evidence it recomputes digests differently.
	Plan string
	// KeepTag pushes refs/tags/retired/<yyyymmdd>-<task>-<sha12> at each head
	// before anything is deleted.
	KeepTag bool
	Actor   DiscardActor
	Now     func() time.Time
	// Announce receives the bound evidence after every check passed and
	// before the first mutation. An error stops the discard with nothing
	// deleted.
	Announce func(DiscardOutcome) error
	// underLock marks the recheck this invocation runs under its own task
	// lock, whose presence is then no news.
	underLock bool
	// Test-only seams around the per-repository mutations.
	beforeRemoteDelete func(string)
	afterRemoteDelete  func(string) error
	beforeRemoval      func(string)
}

// DiscardEvidence is what a discard deletes, or deleted, in one repository.
type DiscardEvidence struct {
	Repository string `json:"repository"`
	Canonical  string `json:"canonical"`
	Worktree   string `json:"worktree"`
	Branch     string `json:"branch,omitempty"`
	Base       string `json:"base"`
	HeadSHA    string `json:"head_sha"`
	// CheckoutGone marks a repository whose checkout an interrupted apply
	// already removed; LocalBranchSHA is then what its local branch holds.
	CheckoutGone   bool   `json:"checkout_gone,omitempty"`
	LocalBranchSHA string `json:"local_branch_sha,omitempty"`
	RemoteURL      string `json:"remote_url,omitempty"`
	// BaseSHA is origin/<base> as origin serves it now; empty when origin
	// has no such branch.
	BaseSHA         string `json:"base_sha,omitempty"`
	UnmergedCommits int    `json:"unmerged_commits"`
	// Containment is "contained" when merging the head into origin/<base>
	// adds nothing (a squash that carried the work landed), "not contained"
	// otherwise, or "unknown: ..." when origin/<base> cannot be read.
	Containment  string   `json:"containment,omitempty"`
	DirtyCount   int      `json:"dirty_count"`
	DirtyFiles   []string `json:"dirty_files,omitempty"`
	IgnoredCount int      `json:"ignored_count"`
	IgnoredFiles []string `json:"ignored_files,omitempty"`
	// ContentDigest binds every dirty and ignored path with its content
	// identity; the printed names are capped, the binding is not.
	ContentDigest    string `json:"content_digest,omitempty"`
	RemoteSHA        string `json:"remote_sha,omitempty"`
	OpenPullRequests []int  `json:"open_pull_requests,omitempty"`
	// WorkLogClaim is the Work Log claim the discard seals; empty for a
	// checkout older than the Work Log.
	WorkLogClaim string `json:"work_log_claim,omitempty"`
	// LockNote reports an interrupted run's task lock, which apply reclaims
	// only after proving its process is dead.
	LockNote      string `json:"lock_note,omitempty"`
	TagRef        string `json:"tag_ref,omitempty"`
	TagPushed     bool   `json:"tag_pushed,omitempty"`
	Refusal       string `json:"refusal,omitempty"`
	AuditPath     string `json:"audit_path,omitempty"`
	RemoteDeleted bool   `json:"remote_deleted"`
	WorktreeGone  bool   `json:"worktree_gone"`
	BranchDeleted bool   `json:"branch_deleted"`
	Sealed        bool   `json:"sealed"`

	// Bound identities the apply acts on; not printed.
	worktreesRoot string
	lockRoot      string
	claim         discardClaim
	entry         ListResult
	// recorded is this generation's journaled progress from an interrupted
	// run, whose completed steps a retry keeps.
	recorded *discardJournalMember
}

// DiscardOutcome is the plan, or the result, of one founder discard.
type DiscardOutcome struct {
	Task   string `json:"task"`
	Reason string `json:"reason"`
	// Plan digests the evidence; --apply must repeat it.
	Plan    string `json:"plan,omitempty"`
	Applied bool   `json:"applied"`
	// Completed says this invocation finished the discard in every
	// repository and wrote its completion record.
	Completed bool `json:"completed,omitempty"`
	// AlreadyDiscarded reports a task with nothing left whose completion
	// record an earlier run wrote after every repository finished.
	AlreadyDiscarded bool              `json:"already_discarded,omitempty"`
	Actor            *DiscardActor     `json:"actor,omitempty"`
	Repositories     []DiscardEvidence `json:"repositories"`
	ReportPath       string            `json:"report_path,omitempty"`
	CompletionPath   string            `json:"completion_path,omitempty"`
	// Finishing reports a task whose every repository an interrupted run
	// already discarded and sealed; only its completion record is missing.
	Finishing bool `json:"finishing,omitempty"`
	// lockRoot locates the task lock when no repository is left to name it.
	lockRoot string
}

// DiscardRefusedError lists every repository refusal. Nothing was deleted.
type DiscardRefusedError struct {
	Task     string
	Refusals []string
}

func (e *DiscardRefusedError) Error() string {
	return fmt.Sprintf("task %s cannot be discarded, so nothing was deleted: %s", e.Task, strings.Join(e.Refusals, "; "))
}

// DiscardPlanError reports an apply whose --plan is missing or no longer
// digests the evidence. Nothing was deleted; a fresh dry run prints the
// current evidence and plan.
type DiscardPlanError struct {
	Task string
	Want string
	Got  string
}

func (e *DiscardPlanError) Error() string {
	if e.Want == "" {
		return fmt.Sprintf("discarding task %s needs --plan with the digest its dry run printed; nothing was deleted", e.Task)
	}
	return fmt.Sprintf("the evidence for task %s changed since the dry run (plan %s, now %s); nothing was deleted: dry-run again and review the new evidence", e.Task, e.Want, e.Got)
}

// discardTaskNotFoundError reports a task nothing is left of and no
// completion record covers.
type discardTaskNotFoundError struct{ task string }

func (e *discardTaskNotFoundError) Error() string {
	return fmt.Sprintf("WB worktree task %q was not found", e.task)
}

// Discard plans, or with Apply performs, a founder discard of one task.
func Discard(ctx context.Context, options DiscardOptions) (DiscardOutcome, error) {
	return discardWithPorts(ctx, options, productionDiscardPorts())
}

func discardWithPorts(ctx context.Context, options DiscardOptions, ports discardPorts) (DiscardOutcome, error) {
	outcome := DiscardOutcome{Task: options.Task, Reason: DiscardReason, Repositories: []DiscardEvidence{}}
	if !validSafeSegment(options.Task) {
		return outcome, fmt.Errorf("invalid task %q", options.Task)
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Apply && options.Plan == "" {
		return outcome, &DiscardPlanError{Task: options.Task}
	}
	resolution, err := ports.resolve(options.ProjectsRoot)
	if err != nil {
		return outcome, err
	}
	home := resolution.Write.Home
	planned, err := discardPlan(ctx, ports, resolution, options)
	outcome.Repositories = planned.Repositories
	outcome.Plan = planned.Plan
	outcome.AlreadyDiscarded = planned.AlreadyDiscarded
	outcome.Finishing = planned.Finishing
	if err != nil || outcome.AlreadyDiscarded || !options.Apply {
		return outcome, err
	}
	if options.Plan != outcome.Plan {
		return outcome, &DiscardPlanError{Task: options.Task, Want: options.Plan, Got: outcome.Plan}
	}
	lockRoot := planned.lockRoot
	if len(outcome.Repositories) != 0 {
		lockRoot = outcome.Repositories[0].lockRoot
	}
	task, err := ports.acquire(lockRoot, options.Task)
	if err != nil {
		return outcome, fmt.Errorf("lock task %s: %w", options.Task, err)
	}
	defer task.release()
	// Coordinated preflight under the lock: the evidence is recomputed and
	// must digest exactly as the plan the founder saw.
	locked := options
	locked.underLock = true
	bound, err := discardPlan(ctx, ports, resolution, locked)
	outcome.Repositories = bound.Repositories
	if err != nil {
		return outcome, err
	}
	if bound.AlreadyDiscarded || bound.Plan != options.Plan {
		return outcome, &DiscardPlanError{Task: options.Task, Want: options.Plan, Got: bound.Plan}
	}
	actor := options.Actor
	outcome.Actor = &actor
	if options.Announce != nil {
		if err := options.Announce(outcome); err != nil {
			return outcome, err
		}
	}
	return outcome, applyDiscard(ctx, ports, home, task, options, &outcome)
}

// discardPlan inventories the task read-only, gathers every repository's
// evidence and digests it. Any refusal refuses the whole task.
func discardPlan(ctx context.Context, ports discardPorts, resolution wbhome.Resolution, options DiscardOptions) (DiscardOutcome, error) {
	outcome := DiscardOutcome{Task: options.Task, Reason: DiscardReason, Repositories: []DiscardEvidence{}}
	home := resolution.Write.Home
	if resolution.Root != "" {
		options.ProjectsRoot = resolution.Root
	}
	members, diagnostics, err := discardMembers(ctx, ports, resolution, options.ProjectsRoot, options.Task)
	if err != nil {
		return outcome, err
	}
	var refusals []string
	for _, diagnostic := range diagnostics {
		refusals = append(refusals, diagnostic.Path+": "+diagnostic.Message)
	}
	if len(members) == 0 && len(refusals) == 0 {
		if ports.completed(home, options.Task) {
			outcome.AlreadyDiscarded = true
			return outcome, nil
		}
		// Every journaled repository is sealed but the completion record was
		// never written: the run stopped after its last seal.
		journal, err := ports.journal(home, options.Task)
		if err != nil {
			return outcome, err
		}
		if journal == nil || len(journal.Members) == 0 {
			return outcome, &discardTaskNotFoundError{task: options.Task}
		}
		outcome.Finishing, outcome.lockRoot = true, journal.Members[0].LockRoot
		outcome.Plan = discardDigest(nil)
		return outcome, nil
	}
	scratch, err := ports.scratch()
	if err != nil {
		return outcome, fmt.Errorf("create a private object directory for the evidence: %w", err)
	}
	defer ports.removeAll(scratch)
	for _, member := range members {
		evidence, err := gatherDiscardEvidence(ctx, ports, home, scratch, options, member)
		if err != nil {
			return outcome, fmt.Errorf("gather discard evidence for %s: %w", member.Repository, err)
		}
		outcome.Repositories = append(outcome.Repositories, evidence)
		if evidence.Refusal != "" {
			refusals = append(refusals, evidence.Repository+": "+evidence.Refusal)
		}
	}
	if len(refusals) != 0 {
		return outcome, &DiscardRefusedError{Task: options.Task, Refusals: refusals}
	}
	outcome.Plan = discardDigest(outcome.Repositories)
	return outcome, nil
}

// discardDigest binds a plan to exactly what apply may act on: each
// repository's identity, checkout, local branch and head, remote push URL,
// remote ref and SHA, every dirty and ignored path with its content
// identity, Work Log claim and retired tag stem, so a plan made with
// --keep-tag binds an apply to push it. The tag's date is left out: it is
// the apply day, so a plan made before midnight UTC still applies after it.
// A repository that joins or leaves the task changes the digest too.
func discardDigest(repositories []DiscardEvidence) string {
	lines := make([]string, 0, len(repositories))
	for _, evidence := range repositories {
		remoteRef := ""
		if evidence.Branch != "" {
			remoteRef = "refs/heads/" + evidence.Branch
		}
		lines = append(lines, strings.Join([]string{
			evidence.Repository, evidence.Worktree, evidence.Branch, evidence.HeadSHA,
			strconv.FormatBool(evidence.CheckoutGone), evidence.LocalBranchSHA,
			evidence.RemoteURL, remoteRef, evidence.RemoteSHA,
			strconv.Itoa(evidence.DirtyCount), strconv.Itoa(evidence.IgnoredCount), evidence.ContentDigest,
			evidence.WorkLogClaim, discardTagStem(evidence.TagRef),
		}, "\x1f"))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:16]
}

// discardTagStem is a retired tag without its yyyymmdd- date prefix.
func discardTagStem(ref string) string {
	stem := strings.TrimPrefix(ref, "refs/tags/retired/")
	if len(stem) > 9 && stem[8] == '-' && strings.Trim(stem[:8], "0123456789") == "" {
		return stem[9:]
	}
	return stem
}

// discardLock is the held task lock.
type discardLock struct {
	handle  *cleanupTaskHandle
	release func()
}

func acquireDiscardLock(lockRoot, task string) (*discardLock, error) {
	return acquireDiscardLockProving(lockRoot, task, interruptedTaskLockPID)
}

// acquireDiscardLockProving reclaims an interrupted run's lock only when
// its metadata names this task and a process proven dead. A malformed lock
// or a live or ambiguous owner refuses, and the lock is left as found.
func acquireDiscardLockProving(lockRoot, task string, prove func(*os.File, string) (int, error)) (*discardLock, error) {
	handle, err := acquireCleanupTaskAtReclaimingInterrupted(lockRoot, task, true)
	if errors.Is(err, os.ErrNotExist) {
		handle, err = acquireCleanupTaskAtOrCreate(lockRoot, task)
	}
	if err != nil {
		return nil, err
	}
	if handle.lock.interrupted {
		if _, err := prove(handle.lock.file, task); err != nil {
			handle.preserveLock()
			handle.close()
			return nil, fmt.Errorf("an interrupted run left the task lock and its process is not proven dead: %w", err)
		}
	}
	return &discardLock{handle: handle, release: func() {
		_ = handle.lock.release()
		handle.close()
	}}, nil
}
