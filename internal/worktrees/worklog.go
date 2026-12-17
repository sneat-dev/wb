package worktrees

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	// Aliased: this file already uses "provenance" as a local variable name
	// for model provenance (modelProvenanceCallerDeclared/-Unknown), unrelated
	// to wb#631's harness-identity package.
	"github.com/sneat-dev/wb/internal/filewrite"
	wbprovenance "github.com/sneat-dev/wb/internal/provenance"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/sessionlaunch"
	"github.com/sneat-dev/wb/internal/unixcompat"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

const (
	workLogProjectionDirectory     = ".wb-worklog"
	workLogProjectionName          = "recovery.json"
	workLogProjectionExclude       = "/.wb-worklog/"
	worktreeInstructionsName       = ".worktree.md"
	worktreeInstructionsExclude    = "/.worktree.md"
	legacyWorkLogProjectionName    = ".wb-worklog.json"
	legacyWorkLogProjectionExclude = "/.wb-worklog.json"
)

const worktreeInstructions = `<!-- wb-managed-worktree -->
# WB managed worktree

Keep this checkout on its WB feature branch. Do not switch the canonical clone
or use raw Git worktree cleanup commands.

For an agent-driven task, register the live harness before the first mutation:

` + "```sh" + `
wb session register --pid $PPID --runtime codex --model <exact-model>
` + "```" + `

Use $PPID from the harness tool-call shell, never $$ (an intermediate
shell). Intentional human CLI work must use --mode manual --initiator <human>.

When the work is clean, validated, and ready to merge without a conflict or
behavioral judgment, use the normal completion command:

` + "```sh" + `
wb worktree merge . --route auto --cleanup --format json
` + "```" + `

Pass multiple worktree paths to land a compatible batch. Use ` + "`merge prepare`" + `
when other agents need the immutable candidate SHA before remote checks finish,
then use the receipt's exact ` + "`merge land`" + ` or ` + "`merge resume`" + ` command. Auto
landing rebases an unpublished candidate over clean target drift and stops on a
conflict. A landed failure can use ` + "`merge revert`" + ` to create a forward inverse
candidate; never reset or force-push shared history. For a forward fix after
post-target CI fails, commit the additive repair on this preserved source and
rerun ` + "`merge prepare`" + `; WB records the failed landing and retains the lane.
`

var errWorkLogProjectionNotFound = errors.New("work-log projection not found")

// errImmutableTerminalConflict is returned by the claims terminal writer
// when a claim already has a sealed terminal that disagrees with the one
// being requested (different FinalCommit, disposition, or evidence). It is a
// sentinel, not just formatted text, so a caller — abort's discard path in
// particular (S63) — can distinguish "this claim was already finalized under
// a different, now-stale head" from every other seal failure and try the
// narrower additive-cleanup-record authorization instead of surfacing a bare
// refusal.
var errImmutableTerminalConflict = worktreeclaims.ErrImmutableTerminalConflict

const (
	modelProvenanceRuntimeObserved = worktreeclaims.ModelProvenanceRuntimeObserved
	modelProvenanceCallerDeclared  = worktreeclaims.ModelProvenanceCallerDeclared
	modelProvenanceUnknown         = worktreeclaims.ModelProvenanceUnknown
)

// WorkLogOptions is transport-neutral. The exact prompt is private local data;
// only opaque IDs and bounded Git evidence enter the projection/outbox.
type WorkLogOptions struct {
	EffortID     string
	RunID        string
	Initiator    string
	AgentID      string
	AgentRuntime string
	Model        string
	CLI          string
	Provider     string
	// TaskSummary is an optional, one-line, non-sensitive description of the
	// work. It is separate from OriginalPrompt, which remains private local data.
	TaskSummary string
	// Umbrella is an optional canonical typed umbrella reference ("<registry>:<id>")
	// indexing a cross-repo task.
	Umbrella string
	// WBSessionID links this claim to the live registered session that created
	// it. Normal callers leave it empty and the current resolver supplies it.
	WBSessionID           string
	OriginalPrompt        string // readable local file, copied to the private archive
	RequireOriginalPrompt bool   // public create/recycle commands require exact local recovery input
	// AcquiredVia records how this claim came to exist when it is not an
	// ordinary `wb worktree create`. "adopted" marks a claim written for a
	// pre-WB worktree by `wb worktree adopt`, so the claim itself — not just
	// the manifest beside it — says the identity was reconstructed rather than
	// created. Empty for a normal create.
	AcquiredVia string
	// Mode is the claim mode: "" or "worktree" (the default, an isolated linked
	// worktree) or "canonical" (the repository's canonical clone, held under a
	// lease). A canonical claim requires LeaseExpiresAt.
	Mode string
	// LeaseExpiresAt is the instant a canonical claim's lease lapses. It is
	// computed once by the caller from the creation instant; any later
	// extension is separate append-only evidence, never a rewrite.
	LeaseExpiresAt time.Time
	// Brief is the exact task brief (`wb worktree create --brief-file`, or the
	// task `wb agent run` dispatches). It is archived privately beside the
	// original prompt and its sha256 is recorded on the claim.
	Brief []byte

	// snapshot is private local input, never part of a public projection.
	snapshot worktreeclaims.PromptSnapshot
}

// ClaimExecutionIdentity is the creator-supplied identity for one new claim.
// Model is mandatory when the claim is published. CLI and Provider are
// independent optional route identifiers and never carry credentials.
type ClaimExecutionIdentity struct {
	Model    string
	CLI      string
	Provider string
}

type workLogProjection = worktreeclaims.Projection

type workLogClaim = worktreeclaims.Claim

type workLogIdentityCorrection = worktreeclaims.IdentityCorrection

// ExecutionIdentity is the current, projected view of immutable claim and
// correction history. CLI/provider are deliberately independent and never
// inferred from model or one another.
type ExecutionIdentity = worktreeclaims.ExecutionIdentity

type CorrectExecutionIdentityOptions = worktreeclaims.CorrectionOptions
type ExecutionIdentityCorrectionResult = worktreeclaims.CorrectionResult

type workLogPromptMetadata = worktreeclaims.PromptMetadata

type workLogTerminalRecord = worktreeclaims.TerminalRecord
type workLogFinalizeReport = worktreeclaims.FinalizeReport

// workLogCleanupRecord is an additive, write-once authorization appended
// after an exclusive "landed" terminal whose FinalCommit no longer names the
// worktree's current head — a branch that earned more commits (a rebase or
// merge onto main, or a follow-up push) after `wb worktree log finalize
// --apply` sealed an earlier one, then landed on the target as a merge
// commit. It never edits or reinterprets the terminal: finalize's own claim
// continues to say, truthfully, that the work landed at its own
// FinalCommit. This record separately and durably proves that every commit
// added afterward is strictly additional — a Git descendant of that
// FinalCommit, never a rewrite that could have discarded it — and that the
// caller's own ordinary safety checks (clean, integrated at the exact
// fetched target, no open PR) already re-verified the new head before this
// was written. Write-once per claim, exactly like a terminal, so a
// crash-interrupted retry composes safely and a later audit can see both the
// original landing and the wider final commit cleanup actually removed.
type workLogCleanupRecord struct {
	Version             int       `json:"version"`
	ClaimID             string    `json:"claim_id"`
	TerminalFinalCommit string    `json:"terminal_final_commit"`
	FinalCommit         string    `json:"final_commit"`
	CleanedAt           time.Time `json:"cleaned_at"`
}

// TerminalWorkLogExpectation identifies one worktree which was already
// terminalized by supported cleanup. It deliberately contains only receipt
// identity and the receipted final commit: the immutable claim supplies the
// remaining identity and must be reproduced exactly by its terminal record.
//
// This is intended for recovery paths after a terminalized worktree has been
// removed. Live-worktree validation must continue to use activeWorkLogClaim.
type TerminalWorkLogExpectation = worktreeclaims.TerminalWorkLogExpectation

// ValidateRemovedTerminalWorkLogs proves that every supplied worktree was
// terminalized by WB cleanup without trusting a deleted checkout or a mutable
// cleanup report. For each exact receipt identity it requires one immutable
// active claim and the terminal bearing that claim's exact ID. The terminal
// must reproduce the claim verbatim except for Lifecycle=terminal and must be
// a sealed, ordinary removed-worktree terminal at the receipted final commit.
//
// It fails closed for missing, duplicated, malformed, or mismatched evidence.
func ValidateRemovedTerminalWorkLogs(projectsRoot string, expectations []TerminalWorkLogExpectation) error {
	if len(expectations) == 0 {
		return errors.New("no terminal Work Log expectations supplied")
	}
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return err
	}
	return terminalHistoryPorts().ValidateRemovedTerminalWorkLogs(home, expectations)
}

func ReadRemovedTerminalWorkLogClaimBase(projectsRoot string, expectation TerminalWorkLogExpectation) (string, error) {
	if err := terminalHistoryPorts().ValidateRemovedTerminalExpectation(expectation); err != nil {
		return "", err
	}
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return "", err
	}
	return terminalHistoryPorts().ReadRemovedTerminalWorkLogClaimBase(home, expectation)
}

// ReadDiscardedTerminalWorkLogClaimBase authenticates the exact immutable
// aborted candidate seal. The caller must also prove its completed discard
// backlog and the absence of its checkout, branch, and publication.
func ReadDiscardedTerminalWorkLogClaimBase(projectsRoot string, expectation TerminalWorkLogExpectation) (string, error) {
	if err := terminalHistoryPorts().ValidateRemovedTerminalExpectation(expectation); err != nil {
		return "", err
	}
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return "", err
	}
	return terminalHistoryPorts().ReadDiscardedTerminalWorkLogClaimBase(home, expectation)
}

func terminalHistoryPorts() worktreeclaims.HistoryPorts {
	return worktreeclaims.HistoryPorts{
		OpenHome: openAbsoluteDirectoryNoFollow, OpenChild: openPrivateChild,
		OpenRun: openWorkLogRun, OpenOutbox: openWorkLogOutbox, ReadJSON: readJSONAt,
		ValidSegment: validSafeSegment, ExpectedClaimID: expectedWorkLogClaimID,
		IdentityFromClaim: identityFromClaim, Warn: warnTo(os.Stderr),
	}
}

// warnTo makes skipped terminal evidence visible (stderr in production), so a
// skipped sibling binding never disappears silently from an audited recovery.
func warnTo(w io.Writer) func(string) {
	return func(message string) { _, _ = fmt.Fprintln(w, "wb: warning: "+message) }
}

func validateStaticWorkLogClaim(claim workLogClaim, effort, run string) error {
	return terminalHistoryPorts().ValidateStaticWorkLogClaim(claim, effort, run)
}

type workLogPublicEvent = worktreeclaims.PublicEvent

// WorkLogPublicationOutcome is the typed receipt for the monotonic Work Log
// publication sequence. A caller can distinguish a failure before any claim
// from one after an immutable claim or local projection became durable and can
// therefore roll back or expose the exact recovery evidence deterministically.
type WorkLogPublicationOutcome struct {
	ClaimPath         string `json:"claim_path,omitempty"`
	EffortID          string `json:"effort_id,omitempty"`
	RunID             string `json:"run_id,omitempty"`
	ClaimID           string `json:"claim_id,omitempty"`
	ClaimWritten      bool   `json:"claim_written"`
	ProjectionWritten bool   `json:"projection_written"`
	OutboxWritten     bool   `json:"outbox_written"`
	claim             workLogClaim
}

type workLogPublicationHooks struct {
	afterClaim      func() error
	afterProjection func() error
}

type legacyWorkLogClaim struct {
	Version       int       `json:"version"`
	EffortID      string    `json:"effort_id"`
	RunID         string    `json:"run_id"`
	Task          string    `json:"task"`
	Repository    string    `json:"repository"`
	Worktree      string    `json:"worktree"`
	Branch        string    `json:"branch"`
	Base          string    `json:"base"`
	BaseSHA       string    `json:"base_sha"`
	Lifecycle     string    `json:"lifecycle"`
	RecordedAt    time.Time `json:"recorded_at"`
	Initiator     string    `json:"initiator,omitempty"`
	AgentID       string    `json:"agent_id,omitempty"`
	AgentRuntime  string    `json:"agent_runtime,omitempty"`
	Model         string    `json:"model,omitempty"`
	PromptArchive string    `json:"prompt_archive,omitempty"`
}

type legacyClaimMigration struct {
	Version             int  `json:"version"`
	RecoveredClaims     int  `json:"recovered_claims"`
	ObservedProjections int  `json:"observed_worktree_projections"`
	LostCardinality     bool `json:"lost_cardinality"`
}

// PrepareWorkLogOptions validates every identifier and snapshots the exact
// private prompt before a caller mutates Git, hooks, or a worktree. It also
// corroborates an existing run's immutable prompt archive so reusing a Run ID
// with different bytes is rejected before worktree creation.
func PrepareWorkLogOptions(projectsRoot, task string, options WorkLogOptions) (WorkLogOptions, error) {
	prepared, err := claimOptionsPorts().PrepareOptions(projectsRoot, task, toClaimOptions(options))
	if err != nil {
		return WorkLogOptions{}, err
	}
	return fromClaimOptions(prepared), nil
}

// PreflightWorkLogOptions remains the pure, path-independent validation used
// by callers that have not resolved a projects root yet. Mutation paths use
// PrepareWorkLogOptions so an existing run is corroborated as well.
func PreflightWorkLogOptions(task string, options WorkLogOptions) error {
	return claimOptionsPorts().PreflightOptions(task, toClaimOptions(options))
}

// originalPromptStdinMarker is recorded as this option's SourceReference when
// the exact prompt bytes were captured in memory (from stdin) rather than
// opened from an external file, so the private archive metadata never claims
// a path that does not exist.
const originalPromptStdinMarker = worktreeclaims.OriginalPromptStdinMarker

// WithOriginalPromptFromStdin captures prompt bytes the caller already holds
// in memory — read once from stdin, never staged to any file — as this
// option's immutable original prompt. It fails closed on empty or
// whitespace-only input, exactly like an empty --original-prompt-file.
// Because the bytes are captured directly instead of reopened from a path,
// there is no shared staging file and no read-after-write window for a
// concurrent caller to corrupt: the private archive WB writes later is
// byte-for-byte these exact contents.
func (options WorkLogOptions) WithOriginalPromptFromStdin(content []byte) (WorkLogOptions, error) {
	converted, err := toClaimOptions(options).WithOriginalPromptFromStdin(content)
	if err != nil {
		return WorkLogOptions{}, err
	}
	return fromClaimOptions(converted), nil
}

func snapshotOriginalPrompt(options *WorkLogOptions) error {
	converted := toClaimOptions(*options)
	err := claimOptionsPorts().SnapshotOriginalPrompt(&converted)
	if err == nil {
		*options = fromClaimOptions(converted)
	}
	return err
}

func corroborateExistingRunPrompt(home, effort, run string, options WorkLogOptions) error {
	return claimOptionsPorts().CorroborateExistingRunPrompt(home, effort, run, toClaimOptions(options))
}

func normalizeWorkLogOptions(task string, options WorkLogOptions, now time.Time) (string, string, error) {
	return claimOptionsPorts().NormalizeOptions(task, toClaimOptions(options), now)
}

// MaxTaskSummaryRunes keeps this public coordination hint compact rather than
// allowing it to become a second prompt channel.
const MaxTaskSummaryRunes = worktreeclaims.MaxTaskSummaryRunes

// NormalizeTaskSummary validates an optional public task summary. The scanner
// rejects obvious credential forms as defense in depth; it cannot classify
// arbitrary prose, so callers must still keep the field non-sensitive.
func NormalizeTaskSummary(value string) (string, error) {
	return worktreeclaims.NormalizeTaskSummary(value)
}

func validateNewExecutionIdentity(identity ClaimExecutionIdentity) error {
	return worktreeclaims.ValidateNewExecutionIdentity(worktreeclaims.ClaimExecutionIdentity{Model: identity.Model, CLI: identity.CLI, Provider: identity.Provider})
}
func validateCorrectionIdentity(options CorrectExecutionIdentityOptions) error {
	return worktreeclaims.ValidateCorrectionIdentity(worktreeclaims.CorrectionIdentity{
		EffortID: options.EffortID, RunID: options.RunID, ClaimID: options.ClaimID, EventID: options.EventID,
		Actor: options.Actor, Reason: options.Reason, Model: options.Model, CLI: options.CLI, Provider: options.Provider,
	})
}
func ValidExecutionIdentifier(value string, allowUnknown bool) bool {
	return worktreeclaims.ValidExecutionIdentifier(value, allowUnknown)
}
func declaredBy(options WorkLogOptions) string {
	return worktreeclaims.DeclaredBy(toClaimOptions(options))
}
func identityFromClaim(claim workLogClaim) ExecutionIdentity {
	return worktreeclaims.IdentityFromClaim(toClaimIdentity(claim))
}
func workLogClaimID(effort string, result CreateResult) string {
	return workLogClaimIDForMode(effort, result, "")
}

// workLogClaimIDForMode covers the claim mode. The default (worktree) mode
// hashes exactly the fields it always has; a canonical claim additionally
// hashes its mode, so the same checkout identity cannot be re-presented as a
// worktree claim.
func workLogClaimIDForMode(effort string, result CreateResult, mode string) string {
	return worktreeclaims.WorkLogClaimIDForMode(effort, toCreationResult(result), mode)
}
func WorkLogClaimID(effort string, result CreateResult) string {
	return worktreeclaims.WorkLogClaimID(effort, toCreationResult(result))
}
func successorWorkLogClaimID(parentClaimID, successor, disposition string) string {
	return worktreeclaims.SuccessorWorkLogClaimID(parentClaimID, successor, disposition)
}
func declaredSuccessorWorkLogClaimID(parentClaimID, successor, disposition string, identity ClaimExecutionIdentity) string {
	return worktreeclaims.DeclaredSuccessorWorkLogClaimID(parentClaimID, successor, disposition, worktreeclaims.ClaimExecutionIdentity{Model: identity.Model, CLI: identity.CLI, Provider: identity.Provider})
}
func expectedWorkLogClaimID(claim workLogClaim) (string, error) {
	return worktreeclaims.ExpectedWorkLogClaimID(toClaimIdentity(claim), func() (string, error) { return expectedExternalClaimID(claim) }, func() (string, error) { return expectedParkedSessionClaimID(claim) })
}
func validClaimID(value string) bool { return worktreeclaims.ValidClaimID(value) }
func toCreationResult(result CreateResult) worktreeclaims.CreationResult {
	return worktreeclaims.CreationResult{Repository: result.Repository, WorktreeDir: result.WorktreeDir, Branch: result.Branch, Base: result.Base, BaseSHA: result.BaseSHA}
}
func toClaimIdentity(claim workLogClaim) worktreeclaims.ClaimIdentity {
	return worktreeclaims.ClaimIdentity{Version: claim.Version, EffortID: claim.EffortID, Repository: claim.Repository, Worktree: claim.Worktree,
		Branch: claim.Branch, Base: claim.Base, BaseSHA: claim.BaseSHA, Model: claim.Model, ModelProvenance: claim.ModelProvenance,
		ModelDeclaredBy: claim.ModelDeclaredBy, CLI: claim.CLI, Provider: claim.Provider, ParentClaimID: claim.ParentClaimID,
		AcquiredVia: claim.AcquiredVia, AgentID: claim.AgentID, Mode: claim.Mode}
}

// recordWorkLog writes one immutable private claim per worktree, a redacted
// pointer projection, and a collision-free per-claim outbox event.
func recordWorkLog(home, task string, result CreateResult, options WorkLogOptions) (string, error) {
	outcome, err := recordWorkLogWithHooks(home, task, result, options, workLogPublicationHooks{})
	return outcome.ClaimPath, err
}

// EnsureWorkLogClaim publishes the authoritative private claim for a
// worktree, or confirms the already-published claim on resume.  The local
// projection remains untrusted: an existing claim is accepted only through
// activeWorkLogClaim, which corroborates it against the live checkout and its
// deterministic identity.
func EnsureWorkLogClaim(home, task string, result CreateResult, options WorkLogOptions) (WorkLogPublicationOutcome, error) {
	if claim, _, claimPath, err := activeWorkLogClaim(home, result.WorktreeDir); err == nil {
		if err := validateOperationWorkLogClaim(claim, task, result, options); err != nil {
			return WorkLogPublicationOutcome{}, err
		}
		return WorkLogPublicationOutcome{ClaimPath: claimPath, EffortID: claim.EffortID, RunID: claim.RunID, ClaimID: claim.ClaimID, ClaimWritten: true, ProjectionWritten: true, OutboxWritten: true}, nil
	} else if !errors.Is(err, errWorkLogProjectionNotFound) {
		return WorkLogPublicationOutcome{}, err
	}
	return recordWorkLogWithHooks(home, task, result, options, workLogPublicationHooks{})
}

// autoRegisterSessionFromEnv registers the harness process above this one
// from the same zero-cost environment declarations internal/provenance reads
// (wb#631), when nothing has already registered live and the environment
// carries at least one harness signal (HarnessSessionID or Harness).
//
// wb#645's review (Major 2, minor m7) found the earlier version wrong two
// ways: it registered wb's own short-lived PID as the session whenever no
// recognisable harness sat above it (a junk session row for every claim from
// a shell wb was not launched under), and it wrote the raw AI_AGENT value
// (e.g. "claude-code_2-1-276_agent") straight into the runtime field, which
// sessionlaunch.NormalizeRuntime then rejects, breaking `wb session move`
// for that session. This version walks the ancestor chain first with
// session.FindHarnessAncestor and returns ok=false outright when no
// recognised harness process is found — never falling back to registering
// wb's own PID — and normalises the runtime it stores through
// normalizeHarnessRuntime, storing the raw declaration only in the claim's
// own Harness field (recordWorkLogWithHooks), never in the session registry.
//
// This also never marks the registration RegisteredAtPark: that flag means
// "this session's only footprint is a park it never registered ahead of",
// and a claim-time registration is not that — see session.Record's own doc.
//
// It returns ok=false on any error or when nothing was declared — recording
// provenance must never block the claim it would have enriched.
// findHarnessAncestorForClaim is session.FindHarnessAncestor behind a
// package-level indirection, so a test can substitute a fake process tree
// without depending on what happens to be running above the test binary
// itself — the same seam internal/session's own tests use for the identical
// walk.
var findHarnessAncestorForClaim = session.FindHarnessAncestor

type sessionRegistrationPorts struct {
	pid          func() int
	findAncestor func(int) (int, string)
	lookup       func(string, int) (session.Record, bool)
	register     func(string, session.Record) (session.Record, error)
}

func autoRegisterSessionFromEnv(home string, fields wbprovenance.Fields) (session.Record, bool) {
	return autoRegisterSessionFromEnvWithPorts(home, fields, sessionRegistrationPorts{
		pid: os.Getpid, findAncestor: findHarnessAncestorForClaim, lookup: session.Lookup, register: session.Register,
	})
}

func autoRegisterSessionFromEnvWithPorts(home string, fields wbprovenance.Fields, ports sessionRegistrationPorts) (session.Record, bool) {
	if fields.HarnessSessionID == "" && fields.Harness == "" {
		return session.Record{}, false
	}
	ancestorPID, ancestorRuntime := ports.findAncestor(ports.pid())
	if ancestorPID <= 0 {
		return session.Record{}, false
	}
	dir := filepath.Join(home, session.DirName)
	// session.Lookup (not ResolveForProcess, which would keep walking up the
	// process tree past ancestorPID) reports the exact record at this PID,
	// if any, and whether it currently qualifies as a live, non-parked,
	// non-resumed session. A record whose own Lifecycle is "parked" or
	// "resumed" is never merged into: wb#645's review (r2, NM2) found the
	// earlier version called session.Register directly, which merges into
	// whatever record already sits at ancestorPID regardless of lifecycle —
	// so a claim created while that PID's session was parked silently took
	// over the parked row's WBSessionID and overwrote its Runtime/Model with
	// the new claim's, corrupting a session someone will resume later.
	if existing, live := ports.lookup(dir, ancestorPID); live {
		return existing, true
	} else if existing.Lifecycle == "parked" || existing.Lifecycle == "resumed" {
		return session.Record{}, false
	}
	runtime := normalizeHarnessRuntime(fields.Harness)
	if runtime == "" {
		runtime = ancestorRuntime
	}
	if runtime == "" {
		runtime = session.Unknown
	}
	registered, err := ports.register(dir, session.Record{PID: ancestorPID, Runtime: runtime, Model: session.Unknown})
	if err != nil {
		return session.Record{}, false
	}
	return registered, true
}

// normalizeHarnessRuntime maps a raw AI_AGENT declaration to one of WB's
// closed runtime names, or "" when it cannot be told (wb#645 review Major 2).
// AI_AGENT is not one of those closed names itself — Claude Code's own value
// has carried a version and role suffix ("claude-code_2-1-276_agent") — so a
// known prefix is checked first. NormalizeRuntime's accepted aliases all have
// one of these prefixes, so a fallback cannot add another valid runtime. The raw
// value is never lost: recordWorkLogWithHooks still stores it verbatim in the
// claim's own Harness field, this function only decides what goes into the
// session registry's Runtime field, which sessionlaunch's own callers
// (`wb session move`, et al.) require to be one of the closed names.
func normalizeHarnessRuntime(rawHarness string) string {
	trimmed := strings.TrimSpace(rawHarness)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	switch {
	case strings.HasPrefix(lower, "claude"):
		return sessionlaunch.RuntimeClaudeCode
	case strings.HasPrefix(lower, "codex"):
		return sessionlaunch.RuntimeCodex
	}
	return ""
}

type publicationPreparationPorts struct {
	normalizeOptions    func(string, WorkLogOptions, time.Time) (string, string, error)
	normalizeSummary    func(string) (string, error)
	openRun             func(string, string, string, bool) (*os.File, string, error)
	lockClaim           func(*os.File, string) (func(), error)
	migrateLegacy       func(*os.File, string, string, string, string) error
	ensurePromptArchive func(*os.File, WorkLogOptions, time.Time) (string, string, error)
	autoRegister        func(string, wbprovenance.Fields) (session.Record, bool)
}

func defaultPublicationPreparationPorts() publicationPreparationPorts {
	return publicationPreparationPorts{
		normalizeOptions: normalizeWorkLogOptions, normalizeSummary: NormalizeTaskSummary,
		openRun: openWorkLogRun, lockClaim: lockClaim, migrateLegacy: migrateLegacySingletonClaim,
		ensurePromptArchive: ensureOriginalPromptArchive, autoRegister: autoRegisterSessionFromEnv,
	}
}
func recordWorkLogWithHooks(home, task string, result CreateResult, options WorkLogOptions, hooks workLogPublicationHooks) (WorkLogPublicationOutcome, error) {
	return recordWorkLogWithPreparation(home, task, result, options, hooks, defaultPublicationPreparationPorts())
}

func recordWorkLogWithPreparation(home, task string, result CreateResult, options WorkLogOptions, hooks workLogPublicationHooks, preparation publicationPreparationPorts) (WorkLogPublicationOutcome, error) {
	var outcome WorkLogPublicationOutcome
	now := time.Now().UTC()
	effort, run, err := preparation.normalizeOptions(task, options, now)
	if err != nil {
		return outcome, err
	}
	taskSummary, err := preparation.normalizeSummary(options.TaskSummary)
	if err != nil {
		return outcome, err
	}
	if err := validateClaimModeLease(options.Mode, options.LeaseExpiresAt, now); err != nil {
		return outcome, err
	}
	outcome.EffortID, outcome.RunID = effort, run
	claimID := workLogClaimIDForMode(effort, result, options.Mode)
	outcome.ClaimID = claimID
	runDir, runPath, err := preparation.openRun(home, effort, run, true)
	if err != nil {
		return outcome, err
	}
	defer func() { _ = runDir.Close() }()
	if initialUmbrella := strings.TrimSpace(options.Umbrella); initialUmbrella != "" {
		if err := ensureEffortUmbrella(home, effort, initialUmbrella, umbrellaCreatorActor(options), now); err != nil {
			return outcome, err
		}
	}
	// A crash retry may need to recreate several derivatives from the same
	// immutable claim. Fence that sequence so two retries cannot race while
	// writing the projection, journal, and outbox.
	unlock, err := preparation.lockClaim(runDir, claimID)
	if err != nil {
		return outcome, err
	}
	defer unlock()
	if err := preparation.migrateLegacy(runDir, runPath, home, effort, run); err != nil {
		return outcome, fmt.Errorf("migrate legacy singleton claim: %w", err)
	}

	promptArchive, promptDigest, err := preparation.ensurePromptArchive(runDir, options, now)
	if err != nil {
		return outcome, err
	}
	briefArchive, briefDigest, err := archiveBrief(runDir, options.Brief)
	if err != nil {
		return outcome, err
	}
	model := strings.TrimSpace(options.Model)
	provenance := modelProvenanceCallerDeclared
	if model == "unknown" {
		provenance = modelProvenanceUnknown
	}
	callerSessionID := strings.TrimSpace(options.WBSessionID)
	sessionID := callerSessionID
	// A live resolver is authoritative whenever present; callers cannot make
	// an admitted agent claim point at a different session by supplying a
	// stale or forged WorkLogOptions value.
	if identity, ok := RegisteredIdentity(); ok {
		sessionID = strings.TrimSpace(identity.WBSessionID)
		callerSessionID = sessionID
	}
	fields := wbprovenance.FromEnv()
	if sessionID == "" {
		// wb#631: a claim created by a session nothing has registered is
		// exactly the SDLC logging-gap analysis's finding — `wb session
		// register` ran in only 7 of 188 transcripts. Registering it here,
		// from the same zero-cost environment declarations, makes
		// registration a side effect of the first claim a session creates
		// rather than a separate step an agent has to remember. Best-effort:
		// a registration failure never blocks the claim it would have
		// enriched.
		if registered, ok := preparation.autoRegister(home, fields); ok {
			sessionID = registered.WBSessionID
		}
	}
	agentID := strings.TrimSpace(options.AgentID)
	if agentID == "" {
		agentID = fields.AgentID
	}
	claim := workLogClaim{Version: 2, EffortID: effort, RunID: run, ClaimID: claimID, Task: task,
		Repository: result.Repository, Worktree: result.WorktreeDir, Branch: result.Branch,
		Base: result.Base, BaseSHA: result.BaseSHA, Lifecycle: "active", RecordedAt: now,
		Initiator: strings.TrimSpace(options.Initiator), AgentID: agentID,
		AgentRuntime: strings.TrimSpace(options.AgentRuntime), Model: model,
		ModelProvenance: provenance, ModelDeclaredBy: declaredBy(options),
		CLI: strings.TrimSpace(options.CLI), Provider: strings.TrimSpace(options.Provider),
		TaskSummary:   taskSummary,
		Umbrella:      strings.TrimSpace(options.Umbrella),
		WBSessionID:   sessionID,
		PromptArchive: promptArchive, PromptDigest: promptDigest,
		BriefArchive: briefArchive, BriefDigest: briefDigest,
		AcquiredVia: strings.TrimSpace(options.AcquiredVia), Mode: options.Mode, LeaseExpiresAt: claimLeaseExpiry(options.LeaseExpiresAt),
		HarnessSessionID: fields.HarnessSessionID, Harness: fields.Harness,
		EffortLevel: fields.EffortLevel, ToolUseID: fields.ToolUseID, WBVersion: fields.WBVersion}
	ports := worktreeclaims.PublicationPorts{
		OpenPrivateChild: openPrivateChild,
		ReadClaimAt:      readWorkLogClaimAt,
		ReadJSONAt:       readJSONAt,
		ReadClaimNames: func(claims *os.File) ([]string, error) {
			return claims.Readdirnames(-1)
		},
		RequiredSessionID: callerSessionID,
		CorroborateExisting: func(existing worktreeclaims.Claim) error {
			head, err := git(context.Background(), existing.Worktree, "rev-parse", "HEAD")
			if err != nil {
				return err
			}
			projection := workLogProjection{Version: 1, EffortID: existing.EffortID, RunID: existing.RunID, ClaimID: existing.ClaimID, Lifecycle: "active"}
			return corroborateClaim(existing.Worktree, head, projection, existing)
		},
		WriteJSONImmutableAt: writeJSONImmutableAt,
		EnsureRunIndex:       ensureWorkLogRunIndex,
		WriteProjection:      writeWorkLogProjection,
		WriteCreationJournal: func(published worktreeclaims.Claim) error {
			journalOptions := options
			journalOptions.Initiator = published.Initiator
			journalOptions.AgentID = published.AgentID
			journalOptions.AgentRuntime = published.AgentRuntime
			journalOptions.Model = published.Model
			journalOptions.CLI = published.CLI
			journalOptions.Provider = published.Provider
			return writeCreationJournal(effort, run, claimID, result, journalOptions, published.RecordedAt)
		},
		OpenOutbox: openWorkLogOutbox,
	}
	receipt, err := ports.PublishClaim(home, runDir, runPath, claim, worktreeclaims.PublicationHooks{
		AfterClaim:      hooks.afterClaim,
		AfterProjection: hooks.afterProjection,
	})
	outcome.ClaimPath = receipt.ClaimPath
	outcome.ClaimWritten = receipt.ClaimWritten
	outcome.ProjectionWritten = receipt.ProjectionWritten
	outcome.OutboxWritten = receipt.OutboxWritten
	if receipt.ClaimWritten {
		outcome.claim = receipt.Claim
	}
	return outcome, err
}

// activeWorkLogClaim resolves the worktree's untrusted projection through its
// immutable private claim and live Git identity. A missing projection denotes
// a legacy pre-Work-Log checkout; every other mismatch is a hard resume error.
func activeClaimPorts() worktreeclaims.ActiveClaimPorts {
	return worktreeclaims.ActiveClaimPorts{
		ReadProjectionForClaim: readWorkLogProjectionForClaim,
		ReadProjectionReadOnly: readWorkLogProjectionForReadOnlyClaim,
		Corroborate:            corroborateProjectionWithPrivateClaim,
		OpenRun:                openWorkLogRun,
		ReadClaimAt:            readWorkLogClaimAt,
	}
}
func activeWorkLogClaim(home, worktree string) (workLogClaim, workLogProjection, string, error) {
	return activeClaimPorts().ActiveWorkLogClaim(home, worktree)
}
func activeWorkLogClaimReadOnly(home, worktree string) (workLogClaim, workLogProjection, string, error) {
	return activeClaimPorts().ActiveWorkLogClaimReadOnly(home, worktree)
}

// readWorkLogTerminalRecord resolves the worktree's untrusted projection the
// same way activeWorkLogClaim does, but for a claim that has already been
// sealed. It returns (nil, nil) for a checkout with no work-log projection at
// all or one whose projection is still active; every other outcome is an
// error. Callers such as `wb worktree list`/`summary`/`log show` use this to
// surface finalize evidence for a worktree that has not yet been cleaned up.
func readWorkLogTerminalRecord(home, worktree string) (*workLogTerminalRecord, error) {
	return readWorkLogTerminalRecordWithMode(home, worktree, false)
}

func readWorkLogTerminalRecordReadOnly(home, worktree string) (*workLogTerminalRecord, error) {
	return readWorkLogTerminalRecordWithMode(home, worktree, true)
}

func readWorkLogTerminalRecordWithMode(home, worktree string, readOnly bool) (*workLogTerminalRecord, error) {
	return (worktreeclaims.TerminalReadPorts{
		ReadProjectionForClaim: readWorkLogProjectionForClaim,
		ReadProjectionReadOnly: readWorkLogProjectionForReadOnlyClaim,
		ProjectionMissing:      func(err error) bool { return errors.Is(err, errWorkLogProjectionNotFound) },
		Corroborate:            corroborateProjectionWithPrivateClaim,
		OpenRun:                openWorkLogRun, ReadTerminalAt: readWorkLogTerminalAt,
	}).ReadTerminal(home, worktree, readOnly)
}

// CorrectExecutionIdentity appends exactly one correction to an immutable
// claim, so it remains usable after the worktree was terminalized or removed.
// The caller supplies a stable event ID; retrying it is idempotent, including
// recovery from a crash after the correction and before its outbox receipt.
func correctionPorts() worktreeclaims.CorrectionPorts {
	return worktreeclaims.CorrectionPorts{
		OpenRun:              openWorkLogRun,
		LockClaim:            lockClaim,
		OpenPrivateChild:     openPrivateChild,
		ReadJSONAt:           readJSONAt,
		WriteJSONImmutableAt: writeJSONImmutableAt,
		OpenOutbox:           openWorkLogOutbox,
		ValidSafeSegment:     validSafeSegment,
		ReadNames:            func(directory *os.File) ([]string, error) { return directory.Readdirnames(-1) },
		Now:                  time.Now,
	}
}

func CorrectExecutionIdentity(options CorrectExecutionIdentityOptions) (ExecutionIdentityCorrectionResult, error) {
	if err := validateCorrectionIdentity(options); err != nil {
		return ExecutionIdentityCorrectionResult{}, err
	}
	home, err := wbhome.Root(options.ProjectsRoot)
	if err != nil {
		return ExecutionIdentityCorrectionResult{}, err
	}
	return correctionPorts().CorrectExecutionIdentity(home, options)
}

type workLogProjectionBoundary string

const (
	workLogExtensionValidated         workLogProjectionBoundary = "extension validated"
	workLogReservationEffortsRead     workLogProjectionBoundary = "reservation efforts read"
	workLogReservationRunsRead        workLogProjectionBoundary = "reservation runs read"
	workLogEvidenceDirectoryRead      workLogProjectionBoundary = "evidence directory read"
	workLogMigrationClaimsRead        workLogProjectionBoundary = "migration claims read"
	workLogProjectionDirectoryOpened  workLogProjectionBoundary = "projection directory opened"
	workLogProjectionBeforeRemove     workLogProjectionBoundary = "projection before remove"
	workLogProjectionBeforeSync       workLogProjectionBoundary = "projection before sync"
	workLogProjectionBeforeRootReopen workLogProjectionBoundary = "projection before root reopen"
	workLogPromptNamesRead            workLogProjectionBoundary = "prompt names read"
	workLogPromptNamesRewind          workLogProjectionBoundary = "prompt names rewind"
	workLogPromptRecordRead           workLogProjectionBoundary = "prompt record read"
	workLogProjectionCorroborated     workLogProjectionBoundary = "projection corroborated"
	workLogClaimRelocationResolved    workLogProjectionBoundary = "claim relocation resolved"
	workLogLegacyOriginCorroborated   workLogProjectionBoundary = "legacy origin corroborated"
	workLogLegacyIntentBeforeAppend   workLogProjectionBoundary = "legacy intent before append"
)

// workLogProjectionObservation observes an owned native boundary for one call.
// The callback may inspect or change that call's files; it never supplies an error.
type workLogProjectionObservation func(workLogProjectionBoundary, *os.File)

func validateResumeWorkLogRequest(home string, requested WorkLogOptions, claim workLogClaim) error {
	identity, err := currentExecutionIdentity(home, claim)
	if err != nil {
		return fmt.Errorf("project current execution identity: %w", err)
	}
	for _, identity := range []struct {
		name               string
		requested          string
		existing           string
		allowEmptyExisting bool
	}{
		{name: "effort", requested: requested.EffortID, existing: claim.EffortID},
		{name: "run", requested: requested.RunID, existing: claim.RunID},
		{name: "initiator", requested: requested.Initiator, existing: claim.Initiator},
		{name: "agent", requested: requested.AgentID, existing: claim.AgentID},
		{name: "agent runtime", requested: requested.AgentRuntime, existing: claim.AgentRuntime, allowEmptyExisting: true},
		{name: "model", requested: requested.Model, existing: identity.Model},
		{name: "cli", requested: requested.CLI, existing: identity.CLI},
		{name: "provider", requested: requested.Provider, existing: identity.Provider},
		{name: "task summary", requested: requested.TaskSummary, existing: claim.TaskSummary},
	} {
		value := strings.TrimSpace(identity.requested)
		if value != "" && value != identity.existing && (!identity.allowEmptyExisting || strings.TrimSpace(identity.existing) != "") {
			return fmt.Errorf("cannot resume active work-log claim with different %s %q (existing %q); use an audited handoff instead", identity.name, value, identity.existing)
		}
	}
	prepared := requested
	prepared.EffortID, prepared.RunID = claim.EffortID, claim.RunID
	if err := snapshotOriginalPrompt(&prepared); err != nil {
		return err
	}
	if len(prepared.snapshot.Contents) == 0 {
		return nil
	}
	prepared.RequireOriginalPrompt = false
	if err := corroborateExistingRunPrompt(home, claim.EffortID, claim.RunID, prepared); err != nil {
		return fmt.Errorf("corroborate resumed original prompt: %w", err)
	}
	return nil
}

func currentExecutionIdentity(home string, claim workLogClaim) (ExecutionIdentity, error) {
	return correctionPorts().CurrentExecutionIdentity(home, claim)
}

// workLogOptionsForClaimExtension reuses one existing coordinated run when a
// resume invocation adds a legacy or previously absent repository. It never
// invents new provenance: an explicitly different caller must use handoff.
func workLogOptionsForClaimExtension(home string, requested WorkLogOptions, claim workLogClaim) (WorkLogOptions, error) {
	return workLogOptionsForClaimExtensionObserved(home, requested, claim, nil)
}

func workLogOptionsForClaimExtensionObserved(home string, requested WorkLogOptions, claim workLogClaim, observe workLogProjectionObservation) (WorkLogOptions, error) {
	if err := validateResumeWorkLogRequest(home, requested, claim); err != nil {
		return WorkLogOptions{}, err
	}
	if observe != nil {
		observe(workLogExtensionValidated, nil)
	}
	requested.EffortID, requested.RunID = claim.EffortID, claim.RunID
	requested.Initiator, requested.AgentID = claim.Initiator, claim.AgentID
	requested.AgentRuntime = claim.AgentRuntime
	if strings.TrimSpace(requested.TaskSummary) == "" {
		requested.TaskSummary = claim.TaskSummary
	}
	if strings.TrimSpace(requested.Umbrella) == "" {
		effectiveRef, effErr := effectiveEffortUmbrella(home, claim.EffortID, claim.Umbrella)
		if effErr != nil {
			return WorkLogOptions{}, effErr
		}
		requested.Umbrella = effectiveRef
	}
	if len(requested.snapshot.Contents) != 0 || strings.TrimSpace(requested.OriginalPrompt) != "" {
		requested.RequireOriginalPrompt = false
		if err := snapshotOriginalPrompt(&requested); err != nil {
			return WorkLogOptions{}, err
		}
		return requested, nil
	}
	runDir, runPath, err := openWorkLogRun(home, claim.EffortID, claim.RunID, false)
	if err != nil {
		return WorkLogOptions{}, err
	}
	defer func() { _ = runDir.Close() }()
	contents, err := readBytesAt(runDir, "original-prompt.txt")
	if errors.Is(err, os.ErrNotExist) && !requested.RequireOriginalPrompt {
		return requested, nil
	}
	if err != nil {
		return WorkLogOptions{}, fmt.Errorf("reuse existing original prompt archive: %w", err)
	}
	digest := sha256.Sum256(contents)
	requested.OriginalPrompt = filepath.Join(runPath, "original-prompt.txt")
	requested.snapshot.Contents = contents
	requested.snapshot.Digest = hex.EncodeToString(digest[:])
	return requested, nil
}

// reserveOriginalPromptArchive binds a coordinated run to its exact private
// prompt before any worktree is created. The reservation is idempotent for the
// same bytes and rejects a conflicting writer through immutable no-replace
// publication.
func reserveOriginalPromptArchive(home, task string, options WorkLogOptions) error {
	runDir, _, _, err := openReservedPromptRun(home, task, options)
	if runDir != nil {
		_ = runDir.Close()
	}
	return err
}

// openReservedPromptRun keeps the normalized run and its immutable archive
// together. Callers own the returned directory; failures release it here.
func openReservedPromptRun(home, task string, options WorkLogOptions) (*os.File, string, string, error) {
	if len(options.snapshot.Contents) == 0 && strings.TrimSpace(options.OriginalPrompt) == "" && !options.RequireOriginalPrompt {
		return nil, "", "", nil
	}
	effort, run, err := normalizeWorkLogOptions(task, options, time.Now().UTC())
	if err != nil {
		return nil, "", "", err
	}
	runDir, _, err := openWorkLogRun(home, effort, run, true)
	if err != nil {
		return nil, "", "", err
	}
	if _, _, err := ensureOriginalPromptArchive(runDir, options, time.Now().UTC()); err != nil {
		_ = runDir.Close()
		return nil, "", "", err
	}
	return runDir, effort, run, nil
}

const preApplyRenameReservationName = "pre-apply-rename.json"
const preApplyRenameTerminalName = "pre-apply-rename-terminal.json"

// preApplyRenameReservation records a prompt archive that was reserved for a
// recycle before the first new worktree claim exists. It deliberately carries
// no checkout or branch authority: Abort may terminalize this record only when
// its normal inventory proves that the task has neither one.
type preApplyRenameReservation struct {
	Version      int       `json:"version"`
	OldTask      string    `json:"old_task"`
	NewTask      string    `json:"new_task"`
	EffortID     string    `json:"effort_id"`
	RunID        string    `json:"run_id"`
	PromptSHA256 string    `json:"prompt_sha256"`
	ReservedAt   time.Time `json:"reserved_at"`
}

type preApplyRenameTerminal struct {
	Version      int       `json:"version"`
	OldTask      string    `json:"old_task"`
	NewTask      string    `json:"new_task"`
	EffortID     string    `json:"effort_id"`
	RunID        string    `json:"run_id"`
	PromptSHA256 string    `json:"prompt_sha256"`
	Disposition  string    `json:"disposition"`
	SealedAt     time.Time `json:"sealed_at"`
}

type preApplyRenameReservationCandidate struct {
	preApplyRenameReservation
	terminalized bool
}

// reservePreApplyRenameWorkLog makes a failed or interrupted pre-apply rename
// recoverable without deleting its immutable prompt archive. The normal claim
// publication remains later in applyRename, once a real checkout exists.
func reservePreApplyRenameWorkLog(home, oldTask, newTask string, options WorkLogOptions) error {
	runDir, effort, run, err := openReservedPromptRun(home, newTask, options)
	if err != nil {
		return err
	}
	if runDir == nil {
		return nil
	}
	defer func() { _ = runDir.Close() }()
	reservation := preApplyRenameReservation{
		Version: 1, OldTask: oldTask, NewTask: newTask, EffortID: effort, RunID: run,
		PromptSHA256: options.snapshot.Digest, ReservedAt: time.Now().UTC(),
	}
	if reservation.PromptSHA256 == "" {
		return fmt.Errorf("pre-apply rename reservation has no immutable prompt digest")
	}
	var existing preApplyRenameReservation
	if err := readJSONAt(runDir, preApplyRenameReservationName, &existing); err == nil {
		if existing.Version != reservation.Version || existing.OldTask != reservation.OldTask || existing.NewTask != reservation.NewTask ||
			existing.EffortID != reservation.EffortID || existing.RunID != reservation.RunID || existing.PromptSHA256 != reservation.PromptSHA256 {
			return fmt.Errorf("existing pre-apply rename reservation conflicts with this recycle")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect existing pre-apply rename reservation: %w", err)
	}
	return writeJSONImmutableAt(runDir, preApplyRenameReservationName, reservation, false)
}

// findPreApplyRenameReservations finds only unclaimed prompt reservations for
// a named destination task. A terminal receipt remains returned so an abort
// retried after interruption can finish its lock-only task shell. Old versions
// wrote just the immutable prompt archive, so the narrowly validated legacy
// form remains recoverable too.
func findPreApplyRenameReservations(home, task string) ([]preApplyRenameReservationCandidate, error) {
	return findPreApplyRenameReservationsObserved(home, task, nil)
}

func findPreApplyRenameReservationsObserved(home, task string, observe workLogProjectionObservation) ([]preApplyRenameReservationCandidate, error) {
	worklogs, err := openAbsoluteDirectoryNoFollow(filepath.Join(home, "worklogs"), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = worklogs.Close() }()
	if observe != nil {
		observe(workLogReservationEffortsRead, worklogs)
	}
	efforts, err := worklogs.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	sort.Strings(efforts)
	candidates := make([]preApplyRenameReservationCandidate, 0)
	for _, effort := range efforts {
		if !validSafeSegment(effort) {
			continue
		}
		effortDir, err := openPrivateChild(worklogs, effort, false)
		if err != nil {
			return nil, err
		}
		runs, err := openPrivateChild(effortDir, "runs", false)
		_ = effortDir.Close()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if observe != nil {
			observe(workLogReservationRunsRead, runs)
		}
		runNames, err := runs.Readdirnames(-1)
		if err != nil {
			_ = runs.Close()
			return nil, err
		}
		sort.Strings(runNames)
		for _, run := range runNames {
			if !validSafeSegment(run) {
				continue
			}
			runDir, err := openPrivateChild(runs, run, false)
			if err != nil {
				_ = runs.Close()
				return nil, err
			}
			candidate, found, candidateErr := readPreApplyRenameReservation(runDir, effort, run, task)
			_ = runDir.Close()
			if candidateErr != nil {
				_ = runs.Close()
				return nil, candidateErr
			}
			if found {
				candidates = append(candidates, candidate)
			}
		}
		_ = runs.Close()
	}
	return candidates, nil
}

func readPreApplyRenameReservation(runDir *os.File, effort, run, task string) (preApplyRenameReservationCandidate, bool, error) {
	if hasWorkLogClaimsOrTerminals(runDir) {
		return preApplyRenameReservationCandidate{}, false, nil
	}
	var reservation preApplyRenameReservation
	if err := readJSONAt(runDir, preApplyRenameReservationName, &reservation); err == nil {
		if reservation.Version != 1 || reservation.NewTask != task || reservation.EffortID != effort || reservation.RunID != run ||
			!validSafeSegment(reservation.OldTask) || reservation.PromptSHA256 == "" {
			return preApplyRenameReservationCandidate{}, false, fmt.Errorf("pre-apply rename reservation has invalid immutable identity")
		}
		if err := validateReservationPrompt(runDir, reservation.PromptSHA256); err != nil {
			return preApplyRenameReservationCandidate{}, false, fmt.Errorf("validate pre-apply rename prompt archive: %w", err)
		}
		if terminalizedPreApplyRenameReservation(runDir, reservation) {
			return preApplyRenameReservationCandidate{preApplyRenameReservation: reservation, terminalized: true}, true, nil
		}
		return preApplyRenameReservationCandidate{preApplyRenameReservation: reservation}, true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return preApplyRenameReservationCandidate{}, false, err
	}
	// Before this reservation receipt existed, a failed pre-claim writer left
	// only these two immutable prompt files. Accept that exact bounded shape so
	// existing residue gains the same audited terminal route.
	if effort != task || !legacyUnclaimedPromptReservation(runDir) {
		return preApplyRenameReservationCandidate{}, false, nil
	}
	var metadata workLogPromptMetadata
	if err := readJSONAt(runDir, "original-prompt.json", &metadata); err != nil || metadata.Version != 1 || metadata.SHA256 == "" {
		return preApplyRenameReservationCandidate{}, false, nil
	}
	if err := validateReservationPrompt(runDir, metadata.SHA256); err != nil {
		return preApplyRenameReservationCandidate{}, false, fmt.Errorf("validate legacy pre-apply prompt archive: %w", err)
	}
	return preApplyRenameReservationCandidate{preApplyRenameReservation: preApplyRenameReservation{
		Version: 1, OldTask: "legacy-unclaimed", NewTask: task, EffortID: effort, RunID: run, PromptSHA256: metadata.SHA256,
	}}, true, nil
}

func validateReservationPrompt(runDir *os.File, wantDigest string) error {
	contents, err := readBytesAt(runDir, "original-prompt.txt")
	if err != nil {
		return err
	}
	var metadata workLogPromptMetadata
	if err := readJSONAt(runDir, "original-prompt.json", &metadata); err != nil {
		return err
	}
	digest := sha256.Sum256(contents)
	actual := hex.EncodeToString(digest[:])
	if metadata.Version != 1 || metadata.SHA256 != actual || actual != wantDigest {
		return fmt.Errorf("immutable prompt digest does not match its reservation")
	}
	return nil
}

func hasWorkLogClaimsOrTerminals(runDir *os.File) bool {
	return hasWorkLogClaimsOrTerminalsObserved(runDir, nil)
}

func hasWorkLogClaimsOrTerminalsObserved(runDir *os.File, observe workLogProjectionObservation) bool {
	for _, name := range []string{"claims", "terminals"} {
		directory, err := openPrivateChild(runDir, name, false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return true
		}
		if observe != nil {
			observe(workLogEvidenceDirectoryRead, directory)
		}
		names, readErr := directory.Readdirnames(1)
		_ = directory.Close()
		if readErr == nil && len(names) > 0 {
			return true
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return true
		}
	}
	return false
}

func legacyUnclaimedPromptReservation(runDir *os.File) bool {
	if _, err := readBytesAt(runDir, "original-prompt.txt"); err != nil {
		return false
	}
	if _, err := readBytesAt(runDir, "run.json"); err == nil {
		return false
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	return true
}

func terminalizedPreApplyRenameReservation(runDir *os.File, reservation preApplyRenameReservation) bool {
	var terminal preApplyRenameTerminal
	if err := readJSONAt(runDir, preApplyRenameTerminalName, &terminal); err != nil {
		return false
	}
	return terminal.Version == 1 && terminal.OldTask == reservation.OldTask && terminal.NewTask == reservation.NewTask &&
		terminal.EffortID == reservation.EffortID && terminal.RunID == reservation.RunID && terminal.PromptSHA256 == reservation.PromptSHA256 && terminal.Disposition == string(AbortDiscarded)
}

func terminalizePreApplyRenameReservation(home string, candidate preApplyRenameReservationCandidate) error {
	runDir, _, err := openWorkLogRun(home, candidate.EffortID, candidate.RunID, false)
	if err != nil {
		return err
	}
	defer func() { _ = runDir.Close() }()
	if terminalizedPreApplyRenameReservation(runDir, candidate.preApplyRenameReservation) {
		return nil
	}
	terminal := preApplyRenameTerminal{Version: 1, OldTask: candidate.OldTask, NewTask: candidate.NewTask,
		EffortID: candidate.EffortID, RunID: candidate.RunID, PromptSHA256: candidate.PromptSHA256,
		Disposition: string(AbortDiscarded), SealedAt: time.Now().UTC()}
	return writeJSONImmutableAt(runDir, preApplyRenameTerminalName, terminal, false)
}

// briefArchiveName is the run-relative private archive of the task brief.
const briefArchiveName = worktreeclaims.BriefArchiveName

// archiveBrief stores the exact brief immutably beside the original prompt
// archive. A second claim of the same run may record the same bytes; different
// bytes are refused by the immutable write.
func archiveBrief(runDir *os.File, brief []byte) (archive, digest string, err error) {
	if len(brief) == 0 {
		return "", "", nil
	}
	if err := writeBytesImmutableAt(runDir, briefArchiveName, brief, 0o600, true); err != nil {
		return "", "", fmt.Errorf("archive brief: %w", err)
	}
	sum := sha256.Sum256(brief)
	return briefArchiveName, hex.EncodeToString(sum[:]), nil
}

func ensureOriginalPromptArchive(runDir *os.File, options WorkLogOptions, now time.Time) (archive, digest string, err error) {
	return ensureOriginalPromptArchiveBeforeRename(runDir, options, now, writeBytesImmutableAtBeforeRename)
}

func ensureOriginalPromptArchiveBeforeRename(runDir *os.File, options WorkLogOptions, now time.Time, beforeRename func(*os.File, string)) (archive, digest string, err error) {
	if len(options.snapshot.Contents) == 0 {
		if err := snapshotOriginalPrompt(&options); err != nil {
			return "", "", err
		}
	}
	if len(options.snapshot.Contents) == 0 {
		return "", "", nil
	}
	archive = "original-prompt.txt"
	digest = options.snapshot.Digest
	if err := writeBytesImmutableAt(runDir, archive, options.snapshot.Contents, 0o600, true); err != nil {
		return "", "", fmt.Errorf("archive original prompt: %w", err)
	}
	var existing workLogPromptMetadata
	if err := readJSONAt(runDir, "original-prompt.json", &existing); err == nil {
		if existing.Version != 1 || existing.SHA256 != digest {
			return "", "", fmt.Errorf("existing original prompt metadata does not match immutable prompt archive")
		}
		return archive, digest, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("inspect original prompt metadata: %w", err)
	}
	metadata := workLogPromptMetadata{Version: 1, SHA256: digest,
		SourceReference: options.OriginalPrompt, CapturedAt: now}
	if err := filewrite.WriteJSONImmutableAt(runDir, "original-prompt.json", metadata, true, beforeRename); err != nil {
		// Concurrent same-run writers may race to publish metadata after both
		// observed the same immutable prompt bytes. Accept the winner only when
		// its digest corroborates those exact bytes.
		if readErr := readJSONAt(runDir, "original-prompt.json", &existing); readErr == nil && existing.Version == 1 && existing.SHA256 == digest {
			return archive, digest, nil
		}
		return "", "", fmt.Errorf("archive original prompt metadata: %w", err)
	}
	return archive, digest, nil
}

func ensureWorkLogRunIndex(runDir *os.File, effort, run string) error {
	var index struct {
		Version int    `json:"version"`
		Effort  string `json:"effort_id"`
		Run     string `json:"run_id"`
	}
	if err := readJSONAt(runDir, "run.json", &index); err == nil {
		if index.Version != 1 || index.Effort != effort || index.Run != run {
			return fmt.Errorf("existing run index identity mismatch")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	index.Version, index.Effort, index.Run = 1, effort, run
	return writeJSONImmutableAt(runDir, "run.json", index, true)
}

// migrateLegacySingletonClaim recovers the one surviving claim from the
// historical run-level claim.json layout. It also writes a deterministic
// machine-readable cardinality warning when live projections prove that the
// singleton had overwritten sibling repositories. The legacy bytes remain in
// place as evidence; migration is immutable and idempotent.
func migrateLegacySingletonClaim(runDir *os.File, runPath, home, effort, run string) error {
	return migrateLegacySingletonClaimObserved(runDir, runPath, home, effort, run, nil)
}

func migrateLegacySingletonClaimObserved(runDir *os.File, runPath, home, effort, run string, observe workLogProjectionObservation) error {
	var legacy legacyWorkLogClaim
	if err := readJSONAt(runDir, "claim.json", &legacy); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if legacy.Version != 1 || legacy.EffortID != effort || legacy.RunID != run || legacy.Repository == "" || legacy.Worktree == "" || legacy.Branch == "" || legacy.Base == "" {
		return fmt.Errorf("legacy claim identity is incomplete or mismatched")
	}
	legacyResult := CreateResult{Repository: legacy.Repository, WorktreeDir: legacy.Worktree,
		Branch: legacy.Branch, Base: legacy.Base, BaseSHA: legacy.BaseSHA}
	claimID := workLogClaimID(effort, legacyResult)
	promptArchive := ""
	if legacy.PromptArchive != "" {
		cleanPrompt := filepath.Clean(legacy.PromptArchive)
		if filepath.Dir(cleanPrompt) == filepath.Clean(runPath) {
			promptArchive = filepath.Base(cleanPrompt)
		}
	}
	claim := workLogClaim{Version: 1, EffortID: effort, RunID: run, ClaimID: claimID,
		Task: legacy.Task, Repository: legacy.Repository, Worktree: legacy.Worktree,
		Branch: legacy.Branch, Base: legacy.Base, BaseSHA: legacy.BaseSHA,
		Lifecycle: legacy.Lifecycle, RecordedAt: legacy.RecordedAt, Initiator: legacy.Initiator,
		AgentID: legacy.AgentID, AgentRuntime: legacy.AgentRuntime, Model: legacy.Model,
		PromptArchive: promptArchive}
	claims, err := openPrivateChild(runDir, "claims", true)
	if err != nil {
		return err
	}
	if err := writeJSONImmutableAt(claims, claimID+".json", claim, true); err != nil {
		_ = claims.Close()
		return err
	}
	var existingMigration legacyClaimMigration
	if err := readJSONAt(runDir, "legacy-claim-migration.json", &existingMigration); err == nil {
		_ = claims.Close()
		if existingMigration.Version != 1 {
			return fmt.Errorf("legacy claim migration version mismatch")
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = claims.Close()
		return err
	}
	if observe != nil {
		observe(workLogMigrationClaimsRead, claims)
	}
	claimEntries, err := claims.Readdirnames(-1)
	_ = claims.Close()
	if err != nil {
		return err
	}
	observed, err := countLegacyWorkLogProjections(filepath.Join(home, "worktrees"), effort, run)
	if err != nil {
		return err
	}
	migration := legacyClaimMigration{Version: 1, RecoveredClaims: len(claimEntries),
		ObservedProjections: observed, LostCardinality: observed > len(claimEntries)}
	return writeJSONImmutableAt(runDir, "legacy-claim-migration.json", migration, true)
}

func countLegacyWorkLogProjections(root, effort, run string) (int, error) {
	count := 0
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) {
				return nil
			}
			return walkErr
		}
		isLegacyProjection := !entry.IsDir() && entry.Name() == legacyWorkLogProjectionName
		isCurrentProjection := !entry.IsDir() && entry.Name() == workLogProjectionName && filepath.Base(filepath.Dir(path)) == workLogProjectionDirectory
		if !isLegacyProjection && !isCurrentProjection {
			return nil
		}
		var identity struct {
			EffortID string `json:"effort_id"`
			RunID    string `json:"run_id"`
		}
		contents, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(contents, &identity) != nil {
			return nil
		}
		if identity.EffortID == effort && identity.RunID == run {
			count++
		}
		return nil
	})
	return count, err
}

func writeWorkLogProjection(worktree string, projection workLogProjection) error {
	if err := validateProjection(projection); err != nil {
		return err
	}
	if err := ensureWorkLogProjectionExclude(worktree); err != nil {
		return err
	}
	directory, err := openWorkLogProjectionDirectory(worktree, true)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	if err := writeJSONAtomicAt(directory, workLogProjectionName, projection, 0o600); err != nil {
		return err
	}
	return writeManagedWorktreeInstructions(worktree)
}

func ensureWorkLogProjectionExclude(worktree string) error {
	return ensurePerWorktreeGitExclude(worktree,
		[]string{workLogProjectionExclude, legacyWorkLogProjectionExclude, worktreeInstructionsExclude},
		"exclude work-log projection")
}

func ensurePerWorktreeGitExclude(worktree string, rules []string, writeError string) error {
	gitPath, err := git(context.Background(), worktree, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return fmt.Errorf("resolve per-worktree exclude: %w", err)
	}
	if !filepath.IsAbs(gitPath) {
		gitPath = filepath.Join(worktree, gitPath)
	}
	if err := os.MkdirAll(filepath.Dir(gitPath), 0o700); err != nil {
		return fmt.Errorf("create per-worktree git info: %w", err)
	}
	exclude, err := os.ReadFile(gitPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read per-worktree exclude: %w", err)
	}
	updated := append([]byte(nil), exclude...)
	for _, rule := range rules {
		if strings.Contains("\n"+string(updated)+"\n", "\n"+rule+"\n") {
			continue
		}
		updated = append(updated, []byte("\n"+rule+"\n")...)
	}
	if !bytes.Equal(updated, exclude) {
		if err := writeBytesAtomic(filepath.Dir(gitPath), filepath.Base(gitPath), updated, 0o600); err != nil {
			return fmt.Errorf("%s: %w", writeError, err)
		}
	}
	return nil
}

func writeManagedWorktreeInstructions(worktree string) error {
	root, err := openAbsoluteDirectoryNoFollow(worktree, false)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	fd, openErr := unix.Openat(int(root.Fd()), worktreeInstructionsName, unix.O_RDONLY|unix.O_NOFOLLOW, 0)
	if openErr == nil {
		existingFile := os.NewFile(uintptr(fd), worktreeInstructionsName)
		existing, readErr := io.ReadAll(existingFile)
		_ = existingFile.Close()
		if readErr != nil || !bytes.HasPrefix(existing, []byte("<!-- wb-managed-worktree -->\n")) {
			// A repository- or user-owned file always wins; WB never overwrites it.
			return nil
		}
	} else if !errors.Is(openErr, unix.ENOENT) {
		// Symlinks, directories, and other non-regular occupants are preserved.
		return nil
	}
	return writeBytesAtomicAt(root, worktreeInstructionsName, []byte(worktreeInstructions), 0o600)
}

func openWorkLogProjectionDirectory(worktree string, create bool) (*os.File, error) {
	return openWorkLogProjectionDirectoryObserved(worktree, create, nil)
}

func openWorkLogProjectionDirectoryObserved(worktree string, create bool, observe workLogProjectionObservation) (*os.File, error) {
	root, err := openAbsoluteDirectoryNoFollow(worktree, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var fd int
	if create {
		fd, err = openOrCreateNoFollowDirectory(int(root.Fd()), workLogProjectionDirectory)
	} else {
		fd, err = unix.Openat(int(root.Fd()), workLogProjectionDirectory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	}
	if errors.Is(err, unix.ENOENT) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("open work-log projection directory: %w", err)
	}
	directory := os.NewFile(uintptr(fd), "wb-worklog-projection")
	if observe != nil {
		observe(workLogProjectionDirectoryOpened, directory)
	}
	// Harden the mode only on the creating path. fchmod is a metadata write,
	// and the read path opened this descriptor O_RDONLY: under a sandbox that
	// denies writes outside the workspace it fails with EPERM, which reports a
	// read as a denied write. Reading must never require write permission.
	if create {
		if err := unix.Fchmod(int(directory.Fd()), 0o700); err != nil {
			_ = directory.Close()
			return nil, err
		}
	}
	path := filepath.Join(worktree, workLogProjectionDirectory)
	if !directoryStillMatches(path, directory) {
		_ = directory.Close()
		return nil, fmt.Errorf("work-log projection directory path changed: %s", path)
	}
	return directory, nil
}

func validateProjection(projection workLogProjection) error {
	if projection.Version != 1 || !validSafeSegment(projection.EffortID) || !validSafeSegment(projection.RunID) || !validClaimID(projection.ClaimID) {
		return fmt.Errorf("invalid work-log projection identity")
	}
	if projection.Lifecycle != "active" && projection.Lifecycle != "terminal" {
		return fmt.Errorf("invalid work-log projection lifecycle %q", projection.Lifecycle)
	}
	return nil
}

// sealWorkLogForRecycle treats the projection as an untrusted pointer, loads
// the immutable private claim, corroborates it with live Git, then writes one
// immutable terminal and outbox entry per claim before making the projection
// terminal. Retrying the exact transition is idempotent.
func sealWorkLogForRecycle(home, worktree, finalCommit, disposition string) error {
	return sealWorkLogForRecycleWithEvidence(home, worktree, finalCommit, disposition, worktreeclaims.TerminalEvidence{})
}

// sealDiscardedWorkLogAfterAbsorbedByProof is abort's --disposition
// discarded sibling of sealWorkLogForCleanup's own "already terminal" path
// (S63): a worktree finalized "landed" before its branch was rebased onto a
// moved target and then landed via merge commit passes abort's own
// --absorbed-by verification (attestedAbsorbedReceipt /
// verifyAttestedMergeCommitPullRequest, PR #467) just fine, but the ordinary
// discard seal below still tries to write a NEW terminal disagreeing with
// the sealed one (different FinalCommit, disposition "discarded" instead of
// "landed") and is refused with errImmutableTerminalConflict. Once that
// specific conflict is the ONLY problem — every other abort safety check
// already passed by the time this is called — this composes with the exact
// same additive, non-rewriting authorization cleanup already uses
// (acceptAdvancedCleanupTerminal) instead of surfacing the refusal: the
// terminal keeps saying, truthfully, that the work landed at its own sealed
// FinalCommit, and a separate cleanup record proves the current head is
// authorized too. A worktree with no existing terminal at all (the ordinary
// abort case) is completely unaffected: the first seal attempt below
// succeeds and this fallback is never reached.
type discardedSealPorts struct {
	seal           func(string, string, string, string, worktreeclaims.TerminalEvidence) error
	readProjection func(string, string) (workLogProjection, error)
	acceptAdvanced func(string, string, string, workLogProjection) error
}

func defaultDiscardedSealPorts() discardedSealPorts {
	return discardedSealPorts{seal: sealWorkLogForRecycleWithEvidence,
		readProjection: readWorkLogProjectionForClaim, acceptAdvanced: acceptAdvancedCleanupTerminal}
}

func sealDiscardedWorkLogAfterAbsorbedByProof(home, worktree, finalCommit string, dirty *DirtyWorktreeEvidence) error {
	return defaultDiscardedSealPorts().sealDiscardedWorkLogAfterAbsorbedByProof(home, worktree, finalCommit, dirty)
}

func (p discardedSealPorts) sealDiscardedWorkLogAfterAbsorbedByProof(home, worktree, finalCommit string, dirty *DirtyWorktreeEvidence) error {
	sealErr := p.seal(home, worktree, finalCommit, string(AbortDiscarded), worktreeclaims.TerminalEvidence{DirtyCapture: dirty})
	if sealErr == nil {
		return nil
	}
	if !errors.Is(sealErr, errImmutableTerminalConflict) {
		return sealErr
	}
	projection, err := p.readProjection(home, worktree)
	if err != nil {
		return sealErr
	}
	if advancedErr := p.acceptAdvanced(home, worktree, finalCommit, projection); advancedErr != nil {
		return sealErr
	}
	return nil
}

func sealWorkLogForSupersession(home, worktree, finalCommit string, receipt *SupersessionReceipt) error {
	return sealWorkLogForRecycleWithEvidence(home, worktree, finalCommit, "superseded", worktreeclaims.TerminalEvidence{Supersession: receipt})
}

// sealWorkLogForFinalize is sealWorkLogForRecycle's finalize-specific sibling.
// It carries the optional `wb worktree log finalize --report/--report-stdin`
// evidence (terminal result, message, and the private report file's path)
// into the immutable terminal and its outbox receipt. Every other seal path
// passes a nil report and is unaffected: recycled, removed, superseded,
// orphaned, and handoff terminals never carry finalize evidence.
func sealWorkLogForFinalize(home, worktree, finalCommit, disposition string, report *workLogFinalizeReport) error {
	return sealWorkLogForRecycleWithEvidence(home, worktree, finalCommit, disposition, worktreeclaims.TerminalEvidence{FinalizeReport: report})
}

// MaxFinalizeReportBytes bounds `wb worktree log finalize --report/
// --report-stdin`. A lane's completion report is meant to be read, not to
// carry an attachment; the cap keeps one oversized report from bloating
// WB_HOME and rejects it with a clear error before anything is written.
const MaxFinalizeReportBytes = worktreeclaims.MaxFinalizeReportBytes

func finalizeReportPorts() worktreeclaims.FinalizeReportPorts {
	return worktreeclaims.FinalizeReportPorts{
		SplitRepository: splitRepository, ValidSegment: validSafeSegment,
		OpenRun: openWorkLogRun, OpenChild: openPrivateChild,
		WriteBytes: writeBytesAtomicAt, OpenDirectory: openAbsoluteDirectoryNoFollow,
		ReadBytes: readBytesAt,
	}
}

func finalizeReportFileName(task, repository string) (string, error) {
	return finalizeReportPorts().FinalizeReportFileName(task, repository)
}

func writeWorkLogFinalizeReport(home, effort, run, task, repository string, body []byte) (string, error) {
	return finalizeReportPorts().WriteFinalizeReport(home, effort, run, task, repository, body)
}
func readWorkLogFinalizeReportBody(reportPath string) (string, error) {
	return finalizeReportPorts().ReadFinalizeReportBody(reportPath)
}

// openCheckedCleanupClaim holds the claim fence and run directory until the
// caller finishes authorizing or publishing the cleanup transition.
type cleanupClaimPorts struct {
	openRun        func(string, string, string, bool) (*os.File, string, error)
	lockClaim      func(*os.File, string) (func(), error)
	readProjection func(string) (workLogProjection, error)
	openChild      func(*os.File, string, bool) (*os.File, error)
	readJSON       func(*os.File, string, any) error
}

func defaultCleanupClaimPorts() cleanupClaimPorts {
	return cleanupClaimPorts{openRun: openWorkLogRun, lockClaim: lockClaim,
		readProjection: readWorkLogProjection, openChild: openPrivateChild, readJSON: readJSONAt}
}

func openCheckedCleanupClaim(home, worktree string, projection workLogProjection) (*lockedWorkLogRun, workLogClaim, error) {
	return defaultCleanupClaimPorts().openCheckedCleanupClaim(home, worktree, projection)
}

func (p cleanupClaimPorts) openCheckedCleanupClaim(home, worktree string, projection workLogProjection) (*lockedWorkLogRun, workLogClaim, error) {
	var claim workLogClaim
	runDir, path, err := p.openRun(home, projection.EffortID, projection.RunID, false)
	if err != nil {
		return nil, claim, fmt.Errorf("open private work-log run: %w", err)
	}
	claimLock, err := p.lockClaim(runDir, projection.ClaimID)
	if err != nil {
		_ = runDir.Close()
		return nil, claim, err
	}
	locked := &lockedWorkLogRun{directory: runDir, path: path, unlock: claimLock}
	currentProjection, err := p.readProjection(worktree)
	if err != nil || currentProjection != projection {
		locked.close()
		return nil, claim, fmt.Errorf("work-log projection changed while waiting for claim fence")
	}
	claims, err := p.openChild(runDir, "claims", false)
	if err != nil {
		locked.close()
		return nil, claim, err
	}
	readClaimErr := p.readJSON(claims, projection.ClaimID+".json", &claim)
	_ = claims.Close()
	if readClaimErr != nil {
		locked.close()
		return nil, workLogClaim{}, fmt.Errorf("read immutable work-log claim: %w", readClaimErr)
	}
	return locked, claim, nil
}

type recycleSealPorts struct {
	readProjection  func(string, string) (workLogProjection, error)
	openClaim       func(string, string, workLogProjection) (*lockedWorkLogRun, workLogClaim, error)
	corroborate     func(string, string, string, workLogProjection, workLogClaim) error
	sealTerminal    func(string, *os.File, worktreeclaims.TerminalSealRequest) (time.Time, error)
	writeProjection func(string, workLogProjection) error
}

func defaultRecycleSealPorts() recycleSealPorts {
	return recycleSealPorts{readProjection: readWorkLogProjectionForClaim,
		openClaim: openCheckedCleanupClaim, corroborate: corroborateClaimAtPath,
		sealTerminal: sealWorkLogTerminal, writeProjection: writeWorkLogProjection}
}

func sealWorkLogForRecycleWithEvidence(home, worktree, finalCommit, disposition string, evidence worktreeclaims.TerminalEvidence) error {
	return defaultRecycleSealPorts().sealWorkLogForRecycleWithEvidence(home, worktree, finalCommit, disposition, evidence)
}

func (p recycleSealPorts) sealWorkLogForRecycleWithEvidence(home, worktree, finalCommit, disposition string, evidence worktreeclaims.TerminalEvidence) error {
	return p.sealWorkLog(home, worktree, finalCommit, func(workLogClaim) (string, worktreeclaims.TerminalEvidence) {
		return disposition, evidence
	})
}

// sealWorkLog seals the claim of worktree with the disposition and evidence
// choose returns for it. choose runs under the claim fence, after the claim is
// corroborated with live Git, so it may decide from the immutable claim.
func (p recycleSealPorts) sealWorkLog(home, worktree, finalCommit string, choose func(workLogClaim) (string, worktreeclaims.TerminalEvidence)) error {
	projection, err := p.readProjection(home, worktree)
	if errors.Is(err, errWorkLogProjectionNotFound) {
		return nil // legacy pre-work-log checkout
	}
	if err != nil {
		return err
	}
	locked, claim, err := p.openClaim(home, worktree, projection)
	if err != nil {
		return err
	}
	defer locked.close()
	runDir := locked.directory
	if err := p.corroborate(home, worktree, finalCommit, projection, claim); err != nil {
		return err
	}
	disposition, evidence := choose(claim)
	_, err = p.sealTerminal(home, runDir, worktreeclaims.TerminalSealRequest{
		Claim: claim, FinalCommit: finalCommit, Disposition: disposition, Evidence: evidence,
	})
	if err != nil {
		return err
	}
	projection.Lifecycle = "terminal"
	return p.writeProjection(worktree, projection)
}

// integrationBranchPrefix names the candidate branches `wb worktree merge`
// creates to batch its sources. A candidate is WB's own machinery: the work it
// carries is its sources', and each of them is sealed in its own right.
const integrationBranchPrefix = "wb/integration/"

// cleanupSealChoice is the disposition cleanup seals a claim with. It is
// `landed`, carrying the proof, only when cleanup proved the head's work is on
// the target and the claim made that work: the head is not the commit the
// claim started from (nor, by addsCommits, an ancestor of it) and the branch
// is not an integration candidate. Everything else cleanup removes (a
// worktree that never committed, a review checkout, a candidate) is `removed`.
func cleanupSealChoice(claim workLogClaim, finalCommit string, landed *worktreeclaims.LandedEvidence, addsCommits func(base, head string) bool) (string, worktreeclaims.TerminalEvidence) {
	if landed == nil || claim.Branch == "" || strings.HasPrefix(claim.Branch, integrationBranchPrefix) ||
		finalCommit == claim.BaseSHA || !addsCommits(claim.BaseSHA, finalCommit) {
		return "removed", worktreeclaims.TerminalEvidence{}
	}
	return "landed", worktreeclaims.TerminalEvidence{Landed: landed}
}

// removalSealPorts is what cleanup's first seal of a claim needs: the fenced
// seal and Git ancestry.
type removalSealPorts struct {
	seal       func(string, string, string, func(workLogClaim) (string, worktreeclaims.TerminalEvidence)) error
	isAncestor func(context.Context, string, string, string) (bool, error)
}

func defaultRemovalSealPorts() removalSealPorts {
	return removalSealPorts{seal: defaultRecycleSealPorts().sealWorkLog, isAncestor: isAncestor}
}

// sealWorkLogForRemoval is cleanup's first seal of a claim that has no
// terminal yet: `landed` with landed as its proof, or `removed` (see
// cleanupSealChoice).
func sealWorkLogForRemoval(home, worktree, finalCommit string, landed *worktreeclaims.LandedEvidence) error {
	return defaultRemovalSealPorts().sealWorkLogForRemoval(home, worktree, finalCommit, landed)
}

func (p removalSealPorts) sealWorkLogForRemoval(home, worktree, finalCommit string, landed *worktreeclaims.LandedEvidence) error {
	return p.seal(home, worktree, finalCommit, func(claim workLogClaim) (string, worktreeclaims.TerminalEvidence) {
		return cleanupSealChoice(claim, finalCommit, landed, func(base, head string) bool {
			// A head that is an ancestor of the claim's base (a branch reset
			// backwards) carries no commit of the claim. Ancestry that cannot
			// be read proves nothing, so it does not seal a landing.
			behind, err := p.isAncestor(context.Background(), worktree, head, base)
			return err == nil && !behind
		})
	})
}

type cleanupSealPorts struct {
	readProjection func(string, string) (workLogProjection, error)
	acceptExisting func(string, string, string) error
	hasTerminal    func(string, workLogProjection) bool
	acceptAdvanced func(string, string, string, workLogProjection) error
	sealRemoval    func(string, string, string, *worktreeclaims.LandedEvidence) error
}

func defaultCleanupSealPorts() cleanupSealPorts {
	return cleanupSealPorts{readProjection: readWorkLogProjectionForClaim,
		acceptExisting: acceptExistingCleanupTerminal, hasTerminal: hasExistingWorkLogTerminal,
		acceptAdvanced: acceptAdvancedCleanupTerminal, sealRemoval: sealWorkLogForRemoval}
}

// sealWorkLogForCleanup seals the claim of a worktree cleanup is about to
// remove. landed is the proof that the head's work is on the target, nil when
// cleanup has none; it turns a first seal into `landed` instead of `removed`.
// A claim that already has a terminal keeps it: a terminal is immutable.
func sealWorkLogForCleanup(home, worktree, finalCommit string, landed *worktreeclaims.LandedEvidence) error {
	return defaultCleanupSealPorts().sealWorkLogForCleanup(home, worktree, finalCommit, landed)
}

func (p cleanupSealPorts) sealWorkLogForCleanup(home, worktree, finalCommit string, landed *worktreeclaims.LandedEvidence) error {
	projection, err := p.readProjection(home, worktree)
	if errors.Is(err, errWorkLogProjectionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	acceptErr := p.acceptExisting(home, worktree, finalCommit)
	if acceptErr == nil {
		return nil
	}
	// A sealed terminal is exclusive authority. Trying to rewrite it as
	// "removed" produces "immutable terminal conflicts with requested
	// transition" and used to mask the real accept error (wb#313).
	if p.hasTerminal(home, projection) {
		// The exact-match path above refuses whenever the branch earned more
		// commits after finalize sealed an earlier head (a rebase/merge onto
		// main, or a follow-up push, landed later as a merge commit) — that
		// commit-mismatch conflates with every other exact-match failure, so
		// it always used to be a permanent refusal (wb#... "a finalized Work
		// Log must not block retiring a worktree whose branch landed"). Try
		// the narrower advanced-terminal authorization before giving up: it
		// never rewrites the terminal, only appends a separate additive
		// record once the current head is independently re-proved to be a
		// descendant of the exact commit finalize sealed.
		if advancedErr := p.acceptAdvanced(home, worktree, finalCommit, projection); advancedErr == nil {
			return nil
		}
		// A staged review handoff can finalize failure at the original base,
		// then be committed and landed by the reviewer. Only cleanup's fresh
		// landing proof may authorize that continuation; abort cannot use it.
		if worktreeclaims.ValidLandedEvidence(landed) {
			ports := defaultAdvancedCleanupPorts()
			ports.allowFailedFinalize = true
			if continuationErr := ports.acceptAdvancedCleanupTerminal(home, worktree, finalCommit, projection); continuationErr == nil {
				return nil
			}
		}
		return acceptErr
	}
	return p.sealRemoval(home, worktree, finalCommit, landed)
}

func hasExistingWorkLogTerminal(home string, projection workLogProjection) bool {
	runDir, _, err := openWorkLogRun(home, projection.EffortID, projection.RunID, false)
	if err != nil {
		return false
	}
	defer func() { _ = runDir.Close() }()
	_, err = readWorkLogTerminalAt(runDir, projection.ClaimID)
	return err == nil
}

// acceptExistingCleanupTerminal lets cleanup compose with the public
// `wb worktree log finalize --apply` journey. Finalize has already sealed the
// immutable claim as landed, so cleanup must corroborate that exact authority
// instead of trying to rewrite it as removed. An exact removed terminal is
// accepted too, making a cleanup interrupted after sealing safely retryable.
// A hybrid pointer that still reads active is repaired after the terminal
// file authorizes cleanup — that lag is how finalize-then-cleanup used to
// surface as "immutable terminal conflicts with requested transition" (wb#313).
type existingCleanupPorts struct {
	readProjection  func(string, string) (workLogProjection, error)
	openClaim       func(string, string, workLogProjection) (*lockedWorkLogRun, workLogClaim, error)
	corroborate     func(string, string, string, workLogProjection, workLogClaim) error
	openChild       func(*os.File, string, bool) (*os.File, error)
	readJSON        func(*os.File, string, any) error
	openOutbox      func(string, string, bool) (*os.File, error)
	writeProjection func(string, workLogProjection) error
	repairLocal     func(string) error
}

func defaultExistingCleanupPorts() existingCleanupPorts {
	return existingCleanupPorts{
		readProjection: readWorkLogProjectionForClaim, openClaim: openCheckedCleanupClaim,
		corroborate: corroborateClaimAtPath, openChild: openPrivateChild,
		readJSON: readJSONAt, openOutbox: openWorkLogOutbox,
		writeProjection: writeWorkLogProjection,
		repairLocal:     func(worktree string) error { _, err := repairCurrentLocalProjection(worktree); return err },
	}
}

func acceptExistingCleanupTerminal(home, worktree, finalCommit string) error {
	return defaultExistingCleanupPorts().acceptExistingCleanupTerminal(home, worktree, finalCommit)
}

func (p existingCleanupPorts) acceptExistingCleanupTerminal(home, worktree, finalCommit string) error {
	projection, err := p.readProjection(home, worktree)
	if errors.Is(err, errWorkLogProjectionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	locked, claim, err := p.openClaim(home, worktree, projection)
	if err != nil {
		return err
	}
	defer locked.close()
	runDir := locked.directory
	if err := p.corroborate(home, worktree, finalCommit, projection, claim); err != nil {
		return err
	}
	terminals, err := p.openChild(runDir, "terminals", false)
	if err != nil {
		return err
	}
	var terminal workLogTerminalRecord
	readTerminalErr := p.readJSON(terminals, projection.ClaimID+".json", &terminal)
	_ = terminals.Close()
	if readTerminalErr != nil {
		return fmt.Errorf("read immutable work-log terminal: %w", readTerminalErr)
	}
	if err := validateExistingCleanupTerminalRecord(terminal, claim, finalCommit); err != nil {
		return err
	}
	if err := p.validateExistingCleanupOutbox(home, claim, terminal); err != nil {
		return err
	}
	if projection.Lifecycle != "terminal" {
		projection.Lifecycle = "terminal"
		if err := p.writeProjection(worktree, projection); err != nil {
			return fmt.Errorf("repair terminal work-log projection after finalize: %w", err)
		}
		if err := p.repairLocal(worktree); err != nil {
			return fmt.Errorf("repair local work-log projection after finalize: %w", err)
		}
	}
	return nil
}

// validateExistingCleanupTerminalRecord is the immutable exact-head authority
// shared by cleanup and read-only source inventory. A finalize success has a
// landed disposition without a separate remote landing receipt.
func validateExistingCleanupTerminalRecord(terminal workLogTerminalRecord, claim workLogClaim, finalCommit string) error {
	expectedClaim := claim
	expectedClaim.Lifecycle = "terminal"
	if !reflect.DeepEqual(terminal.Claim, expectedClaim) || terminal.FinalCommit != finalCommit || terminal.SealedAt.IsZero() ||
		(terminal.Disposition != "landed" && terminal.Disposition != "removed") || terminal.SuccessorClaimID != "" || terminal.SuccessorAgentID != "" ||
		terminal.ExternalHandoff != nil || terminal.Orphaned != nil || terminal.DirtyCapture != nil || terminal.Supersession != nil {
		return fmt.Errorf("immutable terminal does not authorize cleanup of the finalized claim")
	}
	return nil
}

func (p existingCleanupPorts) validateExistingCleanupOutbox(home string, claim workLogClaim, terminal workLogTerminalRecord) error {
	outbox, err := p.openOutbox(home, claim.EffortID, false)
	if err != nil {
		return fmt.Errorf("open immutable terminal outbox: %w", err)
	}
	var event workLogPublicEvent
	readOutboxErr := p.readJSON(outbox, claim.RunID+"-"+claim.ClaimID+"-sealed.json", &event)
	_ = outbox.Close()
	if readOutboxErr != nil {
		return fmt.Errorf("read immutable terminal outbox: %w", readOutboxErr)
	}
	expectedEvent := workLogPublicEvent{Version: 1, Type: "worktree.sealed", At: terminal.SealedAt,
		EffortID: claim.EffortID, RunID: claim.RunID, ClaimID: claim.ClaimID, Repository: claim.Repository,
		Branch: claim.Branch, Base: claim.Base, BaseSHA: claim.BaseSHA, FinalCommit: terminal.FinalCommit,
		Lifecycle: "terminal", Disposition: terminal.Disposition, Landed: terminal.Landed,
		FinalizeReport: terminal.FinalizeReport}
	if !reflect.DeepEqual(event, expectedEvent) {
		return fmt.Errorf("immutable terminal outbox does not corroborate cleanup authority")
	}
	return nil
}

type sealedSuccessSourcePorts struct {
	readProjection func(string) (workLogProjection, error)
	readTerminal   func(string, string) (*workLogTerminalRecord, error)
	openRun        func(string, string, string, bool) (*os.File, string, error)
	readClaim      func(*os.File, string) (workLogClaim, error)
	corroborate    func(string, string, string, workLogProjection, workLogClaim) error
	validateOutbox func(string, workLogClaim, workLogTerminalRecord) error
}

func defaultSealedSuccessSourcePorts() sealedSuccessSourcePorts {
	return sealedSuccessSourcePorts{
		readProjection: readWorkLogProjectionForReadOnlyClaim,
		readTerminal:   readWorkLogTerminalRecordReadOnly,
		openRun:        openWorkLogRun, readClaim: readWorkLogClaimAt,
		corroborate: corroborateClaimAtPath,
		validateOutbox: func(home string, claim workLogClaim, terminal workLogTerminalRecord) error {
			return defaultExistingCleanupPorts().validateExistingCleanupOutbox(home, claim, terminal)
		},
	}
}

// sealedSuccessSourceClaimReadOnly accepts only the original producer's exact
// successful finalize or completed landing seal, with its immutable claim,
// terminal, and outbox agreeing. Cleanup still independently re-proves landing.
// It never repairs a projection or takes cleanup's mutating claim lock.
func sealedSuccessSourceClaimReadOnly(home, worktree, finalCommit string) (workLogClaim, error) {
	return defaultSealedSuccessSourcePorts().sealedSuccessSourceClaimReadOnly(home, worktree, finalCommit)
}

func (p sealedSuccessSourcePorts) sealedSuccessSourceClaimReadOnly(home, worktree, finalCommit string) (workLogClaim, error) {
	projection, err := p.readProjection(worktree)
	if err != nil {
		return workLogClaim{}, err
	}
	if projection.Lifecycle != "terminal" {
		return workLogClaim{}, fmt.Errorf("work-log projection is %s, not terminal", projection.Lifecycle)
	}
	terminal, err := p.readTerminal(home, worktree)
	if err != nil {
		return workLogClaim{}, err
	}
	if terminal == nil {
		return workLogClaim{}, fmt.Errorf("immutable terminal is unavailable")
	}
	runDir, _, err := p.openRun(home, projection.EffortID, projection.RunID, false)
	if err != nil {
		return workLogClaim{}, err
	}
	claim, readErr := p.readClaim(runDir, projection.ClaimID)
	_ = runDir.Close()
	if readErr != nil {
		return workLogClaim{}, readErr
	}
	if err := p.corroborate(home, worktree, finalCommit, projection, claim); err != nil {
		return workLogClaim{}, err
	}
	if err := validateExistingCleanupTerminalRecord(*terminal, claim, finalCommit); err != nil {
		return workLogClaim{}, err
	}
	successfulFinalize := terminal.Landed == nil && (terminal.FinalizeReport == nil || terminal.FinalizeReport.Result == "success")
	successfulCleanup := terminal.FinalizeReport == nil && worktreeclaims.ValidLandedEvidence(terminal.Landed) && validBranch(context.Background(), terminal.Landed.Target)
	if terminal.Disposition != "landed" || !successfulFinalize && !successfulCleanup {
		return workLogClaim{}, fmt.Errorf("immutable terminal is not an exact successful finalize or cleanup")
	}
	if err := p.validateOutbox(home, claim, *terminal); err != nil {
		return workLogClaim{}, err
	}
	current, err := p.readProjection(worktree)
	if err != nil || current != projection {
		return workLogClaim{}, fmt.Errorf("work-log projection changed during terminal inspection: %v", err)
	}
	return claim, nil
}

// acceptAdvancedCleanupTerminal authorizes cleanup of a worktree whose claim
// was already finalized "landed" before its branch earned more commits — a
// rebase or merge onto main, or a follow-up push, that then landed on the
// target as a merge commit. Cleanup may also explicitly authorize a failed
// finalize at the original base after independently proving its continuation
// landed. finalize's terminal is exclusive and immutable,
// so this never rewrites or reseals it; acceptExistingCleanupTerminal stays
// the only writer of the terminal record, and continues to be tried first.
//
// Once the caller's own ordinary eligibility checks have already re-proved
// the CURRENT head is safe to remove (clean, integrated at the exact fetched
// target, no open PR), this narrowly re-proves the one fact that binds the
// current head back to the sealed claim: that it is a Git descendant of the
// exact commit finalize sealed, i.e. every intervening commit is additive,
// never a history rewrite that could have discarded the finalized work. It
// then durably records that authorization as a separate, additive `cleanup`
// event — never touching the terminal — so a crash-interrupted retry
// composes safely and a later audit can see both the original landing and
// the wider final commit that cleanup actually removed.
type advancedCleanupPorts struct {
	allowFailedFinalize bool
	openClaim           func(string, string, workLogProjection) (*lockedWorkLogRun, workLogClaim, error)
	openChild           func(*os.File, string, bool) (*os.File, error)
	readJSON            func(*os.File, string, any) error
	isAncestor          func(context.Context, string, string, string) (bool, error)
	patchEquivalent     func(context.Context, string, string, string) (bool, error)
	now                 func() time.Time
	writeImmutable      func(*os.File, string, any, bool) error
	openOutbox          func(string, string, bool) (*os.File, error)
}

func defaultAdvancedCleanupPorts() advancedCleanupPorts {
	return advancedCleanupPorts{
		openClaim: openCheckedCleanupClaim, openChild: openPrivateChild,
		readJSON: readJSONAt, isAncestor: isAncestor,
		patchEquivalent: commitsShareEveryPatchIDByRebase, now: time.Now,
		writeImmutable: writeJSONImmutableAt, openOutbox: openWorkLogOutbox,
	}
}

func acceptAdvancedCleanupTerminal(home, worktree, finalCommit string, projection workLogProjection) error {
	return defaultAdvancedCleanupPorts().acceptAdvancedCleanupTerminal(home, worktree, finalCommit, projection)
}

func (p advancedCleanupPorts) acceptAdvancedCleanupTerminal(home, worktree, finalCommit string, projection workLogProjection) error {
	locked, claim, err := p.openClaim(home, worktree, projection)
	if err != nil {
		return err
	}
	defer locked.close()
	runDir := locked.directory
	terminals, err := p.openChild(runDir, "terminals", false)
	if err != nil {
		return err
	}
	var terminal workLogTerminalRecord
	readTerminalErr := p.readJSON(terminals, projection.ClaimID+".json", &terminal)
	_ = terminals.Close()
	if readTerminalErr != nil {
		return fmt.Errorf("read immutable work-log terminal: %w", readTerminalErr)
	}
	expectedClaim := claim
	expectedClaim.Lifecycle = "terminal"
	// Failed finalize is eligible only when cleanup supplied fresh landing
	// evidence, and finalize sealed the unchanged original base. The original
	// failure stays immutable; neither a handoff nor another terminal qualifies.
	failedFinalize := p.allowFailedFinalize && terminal.Disposition == "not_landed" &&
		terminal.FinalCommit == claim.BaseSHA && terminal.Landed == nil &&
		terminal.FinalizeReport != nil && terminal.FinalizeReport.Result == "failure" && terminal.FinalizeReport.ReportPath != ""
	if !reflect.DeepEqual(terminal.Claim, expectedClaim) || terminal.SealedAt.IsZero() ||
		(terminal.Disposition != "landed" && !failedFinalize) || terminal.SuccessorClaimID != "" || terminal.SuccessorAgentID != "" ||
		terminal.ExternalHandoff != nil || terminal.Orphaned != nil || terminal.DirtyCapture != nil || terminal.Supersession != nil {
		return fmt.Errorf("immutable terminal does not authorize cleanup of an advanced claim")
	}
	if terminal.FinalCommit == finalCommit {
		return fmt.Errorf("advanced cleanup requires a head that has moved past the sealed final commit")
	}
	if failedFinalize {
		outbox, err := p.openOutbox(home, claim.EffortID, false)
		if err != nil {
			return fmt.Errorf("open immutable terminal outbox: %w", err)
		}
		var event workLogPublicEvent
		readErr := p.readJSON(outbox, claim.RunID+"-"+claim.ClaimID+"-sealed.json", &event)
		_ = outbox.Close()
		if readErr != nil {
			return fmt.Errorf("read immutable terminal outbox: %w", readErr)
		}
		expected := workLogPublicEvent{Version: 1, Type: "worktree.sealed", At: terminal.SealedAt,
			EffortID: claim.EffortID, RunID: claim.RunID, ClaimID: claim.ClaimID, Repository: claim.Repository,
			Branch: claim.Branch, Base: claim.Base, BaseSHA: claim.BaseSHA, FinalCommit: terminal.FinalCommit,
			Lifecycle: "terminal", Disposition: terminal.Disposition, FinalizeReport: terminal.FinalizeReport}
		if !reflect.DeepEqual(event, expected) {
			return fmt.Errorf("immutable terminal outbox does not corroborate cleanup authority")
		}
	}
	descended, err := p.isAncestor(context.Background(), worktree, terminal.FinalCommit, finalCommit)
	if err != nil {
		return fmt.Errorf("check whether %s remains descended from the sealed final commit %s: %w", finalCommit, terminal.FinalCommit, err)
	}
	if !descended {
		if failedFinalize {
			return fmt.Errorf("failed finalized continuation must descend from the original base")
		}
		// Plain Git ancestry cannot see past a rebase (or an equivalent
		// history rewrite that replays the same changes as new commits):
		// force-pushing the sealed branch onto a moved target (S63) produces
		// a head that shares no parent-child relationship with the sealed
		// commit at all, even though every one of its patches survives
		// unchanged. Fall back to proving that narrower, still-sufficient
		// fact directly: every non-merge commit sealed at terminal.FinalCommit
		// has an identical stable patch-id somewhere in the current head's
		// own history since their common ancestor.
		equivalent, patchErr := p.patchEquivalent(context.Background(), worktree, terminal.FinalCommit, finalCommit)
		if patchErr != nil {
			return fmt.Errorf("check whether %s carries every patch sealed at %s: %w", finalCommit, terminal.FinalCommit, patchErr)
		}
		if !equivalent {
			return fmt.Errorf("current head %s is not a descendant of the sealed final commit %s, and does not carry every one of its patches either; the finalized work may have been discarded or altered", finalCommit, terminal.FinalCommit)
		}
	}
	record := workLogCleanupRecord{Version: 1, ClaimID: claim.ClaimID, TerminalFinalCommit: terminal.FinalCommit,
		FinalCommit: finalCommit, CleanedAt: p.now().UTC()}
	cleanups, err := p.openChild(runDir, "cleanups", true)
	if err != nil {
		return err
	}
	defer func() { _ = cleanups.Close() }()
	cleanupName := claim.ClaimID + ".json"
	var existing workLogCleanupRecord
	if readCleanupErr := p.readJSON(cleanups, cleanupName, &existing); readCleanupErr == nil {
		if existing.TerminalFinalCommit != record.TerminalFinalCommit || existing.FinalCommit != record.FinalCommit {
			return fmt.Errorf("immutable cleanup record conflicts with requested transition")
		}
		record.CleanedAt = existing.CleanedAt
	} else if !errors.Is(readCleanupErr, os.ErrNotExist) {
		return fmt.Errorf("inspect immutable cleanup record: %w", readCleanupErr)
	} else if writeErr := p.writeImmutable(cleanups, cleanupName, record, false); writeErr != nil {
		return fmt.Errorf("write immutable cleanup record: %w", writeErr)
	}
	outbox, err := p.openOutbox(home, claim.EffortID, true)
	if err != nil {
		return err
	}
	defer func() { _ = outbox.Close() }()
	event := workLogPublicEvent{Version: 1, Type: "worktree.cleaned", At: record.CleanedAt, EffortID: claim.EffortID,
		RunID: claim.RunID, ClaimID: claim.ClaimID, Repository: claim.Repository, Branch: claim.Branch,
		Base: claim.Base, BaseSHA: claim.BaseSHA, FinalCommit: finalCommit, Lifecycle: "terminal", Disposition: "removed"}
	if err := p.writeImmutable(outbox, claim.RunID+"-"+claim.ClaimID+"-cleaned.json", event, true); err != nil {
		return fmt.Errorf("write immutable cleanup outbox: %w", err)
	}
	return nil
}

// transferClaimPorts scopes the ordered private writes to one transfer.
type transferClaimPorts struct {
	readProjectionForClaim func(string, string) (workLogProjection, error)
	openRun                func(string, string, string, string, bool) (*lockedWorkLogRun, error)
	readProjection         func(string) (workLogProjection, error)
	openChild              func(*os.File, string, bool) (*os.File, error)
	readJSON               func(*os.File, string, any) error
	corroborate            func(string, string, workLogProjection, workLogClaim) error
	sealTerminal           func(string, *os.File, worktreeclaims.TerminalSealRequest) (time.Time, error)
	writeImmutable         func(*os.File, string, any, bool) error
	openOutbox             func(string, string, bool) (*os.File, error)
	writeProjection        func(string, workLogProjection) error
}

func defaultTransferClaimPorts() transferClaimPorts {
	return transferClaimPorts{
		readProjectionForClaim: readWorkLogProjectionForClaim, openRun: openLockedWorkLogRun,
		readProjection: readWorkLogProjection, openChild: openPrivateChild,
		readJSON: readJSONAt, corroborate: corroborateClaim,
		sealTerminal: sealWorkLogTerminal, writeImmutable: writeJSONImmutableAt,
		openOutbox: openWorkLogOutbox, writeProjection: writeWorkLogProjection,
	}
}

// transferWorkLogClaim seals exactly one old claim and rebinds the projection
// to one deterministic active successor. Dirty tracked state is untouched.
// A crash before the projection write is retryable from immutable identities.
func transferWorkLogClaim(home, worktree, finalCommit, disposition, successor string, identity ClaimExecutionIdentity) error {
	return defaultTransferClaimPorts().transferWorkLogClaim(home, worktree, finalCommit, disposition, successor, identity)
}

func (p transferClaimPorts) transferWorkLogClaim(home, worktree, finalCommit, disposition, successor string, identity ClaimExecutionIdentity) error {
	successor = strings.TrimSpace(successor)
	if successor == "" || len(successor) > 200 || strings.ContainsAny(successor, "\x00\r\n") {
		return fmt.Errorf("one successor agent/session ID is required for %s", disposition)
	}
	if err := validateNewExecutionIdentity(identity); err != nil {
		return err
	}
	projection, err := p.readProjectionForClaim(home, worktree)
	if err != nil {
		return err
	}
	locked, err := p.openRun(home, projection.EffortID, projection.RunID, projection.ClaimID, false)
	if err != nil {
		return err
	}
	defer locked.close()
	runDir := locked.directory
	currentProjection, err := p.readProjection(worktree)
	if err != nil || currentProjection != projection {
		return fmt.Errorf("work-log projection changed while waiting for claim fence")
	}
	claims, err := p.openChild(runDir, "claims", false)
	if err != nil {
		return err
	}
	defer func() { _ = claims.Close() }()
	var claim workLogClaim
	if err := p.readJSON(claims, projection.ClaimID+".json", &claim); err != nil {
		return err
	}
	if err := p.corroborate(worktree, finalCommit, projection, claim); err != nil {
		return err
	}
	if err := preserveLegacyEffortUmbrella(home, claim, successor); err != nil {
		return err
	}
	successorClaimID := declaredSuccessorWorkLogClaimID(claim.ClaimID, successor, disposition, identity)
	sealedAt, err := p.sealTerminal(home, runDir, worktreeclaims.TerminalSealRequest{
		Claim: claim, FinalCommit: finalCommit, Disposition: disposition,
		SuccessorClaimID: successorClaimID, SuccessorAgentID: successor,
	})
	if err != nil {
		return err
	}
	successorClaim := newSuccessorWorkLogClaim(claim, successorClaimID, sealedAt, successor, disposition, identity)
	claimName, outboxName, event, nextProjection := activeClaimPublication(successorClaim, disposition, projection)
	if err := p.writeImmutable(claims, claimName, successorClaim, true); err != nil {
		return fmt.Errorf("write immutable successor claim: %w", err)
	}
	outbox, err := p.openOutbox(home, claim.EffortID, true)
	if err != nil {
		return err
	}
	defer func() { _ = outbox.Close() }()
	if err := p.writeImmutable(outbox, outboxName, event, true); err != nil {
		return fmt.Errorf("write successor outbox: %w", err)
	}
	return p.writeProjection(worktree, nextProjection)
}

// recoverFailedRecycleClaim gives a checkout moved back to its original path
// one new active recovery identity after the prior claim was durably sealed as
// recycled. It never revives the terminal claim. The deterministic successor
// makes a repeated rollback idempotent and keeps the old identity out of a new
// task path.
func recoverFailedRecycleClaim(home, worktree, finalCommit string, prior workLogProjection) error {
	locked, err := openLockedWorkLogRun(home, prior.EffortID, prior.RunID, prior.ClaimID, false)
	if err != nil {
		return err
	}
	defer locked.close()
	runDir := locked.directory
	claims, err := openPrivateChild(runDir, "claims", false)
	if err != nil {
		return err
	}
	defer func() { _ = claims.Close() }()
	var claim workLogClaim
	if err := readJSONAt(claims, prior.ClaimID+".json", &claim); err != nil {
		return err
	}
	if err := corroborateClaim(worktree, finalCommit, prior, claim); err != nil {
		return err
	}
	terminals, err := openPrivateChild(runDir, "terminals", false)
	if err != nil {
		return err
	}
	var terminal workLogTerminalRecord
	if err := readJSONAt(terminals, prior.ClaimID+".json", &terminal); err != nil {
		_ = terminals.Close()
		return fmt.Errorf("read failed-recycle terminal: %w", err)
	}
	_ = terminals.Close()
	if terminal.Disposition != "recycled" || terminal.FinalCommit != finalCommit || terminal.Lifecycle != "terminal" {
		return fmt.Errorf("prior claim is not a matching recycled terminal")
	}
	const recoveryAgent = "wb-recycle-recovery"
	const recoveryVia = "recycle_failed"
	if err := preserveLegacyEffortUmbrella(home, claim, recoveryAgent); err != nil {
		return err
	}
	recoveryID := successorWorkLogClaimID(prior.ClaimID, recoveryAgent, recoveryVia)
	recovery := newSuccessorWorkLogClaim(
		claim, recoveryID, terminal.SealedAt, recoveryAgent, recoveryVia,
		ClaimExecutionIdentity{Model: "unknown"},
	)
	projection := workLogProjection{Version: 1, EffortID: prior.EffortID, RunID: prior.RunID}
	claimName, outboxName, event, nextProjection := activeClaimPublication(recovery, recoveryVia, projection)
	if err := writeJSONImmutableAt(claims, claimName, recovery, true); err != nil {
		return err
	}
	outbox, err := openWorkLogOutbox(home, claim.EffortID, true)
	if err != nil {
		return err
	}
	defer func() { _ = outbox.Close() }()
	if err := writeJSONImmutableAt(outbox, outboxName, event, true); err != nil {
		return err
	}
	return writeWorkLogProjection(worktree, nextProjection)
}

func newSuccessorWorkLogClaim(parent workLogClaim, claimID string, recordedAt time.Time, successor, acquiredVia string, identity ClaimExecutionIdentity) workLogClaim {
	claim := parent
	claim.Version = 2
	claim.ClaimID = claimID
	claim.Lifecycle = "active"
	claim.RecordedAt = recordedAt
	claim.Initiator = successor
	claim.AgentID = successor
	claim.AgentRuntime = ""
	claim.Model = strings.TrimSpace(identity.Model)
	claim.ModelProvenance = modelProvenanceCallerDeclared
	if claim.Model == "unknown" {
		claim.ModelProvenance = modelProvenanceUnknown
	}
	claim.ModelDeclaredBy = successor
	claim.CLI = strings.TrimSpace(identity.CLI)
	claim.Provider = strings.TrimSpace(identity.Provider)
	claim.ParentClaimID = parent.ClaimID
	claim.AcquiredVia = acquiredVia
	claim.Umbrella = ""
	return claim
}

func activeClaimPublication(claim workLogClaim, disposition string, projection workLogProjection) (claimName, outboxName string, event workLogPublicEvent, nextProjection workLogProjection) {
	event = workLogPublicEvent{
		Version: 1, Type: "worktree.claimed", At: claim.RecordedAt,
		EffortID: claim.EffortID, RunID: claim.RunID, ClaimID: claim.ClaimID,
		Repository: claim.Repository, Branch: claim.Branch, Base: claim.Base,
		BaseSHA: claim.BaseSHA, Lifecycle: "active", Disposition: disposition,
	}
	projection.ClaimID = claim.ClaimID
	projection.Lifecycle = "active"
	return claim.ClaimID + ".json", claim.RunID + "-" + claim.ClaimID + "-claimed.json", event, projection
}

// sealWorkLogTerminal persists one private terminal and its public receipt while
// its caller still holds the claim fence.
func sealWorkLogTerminal(home string, runDir *os.File, request worktreeclaims.TerminalSealRequest) (time.Time, error) {
	return (worktreeclaims.TerminalPorts{
		OpenPrivateChild: openPrivateChild, ReadJSONAt: readJSONAt,
		WriteJSONImmutable: writeJSONImmutableAt, OpenOutbox: openWorkLogOutbox,
		Now: time.Now,
	}).SealTerminal(home, runDir, request)
}

// preflightWorkLogSeal resolves and corroborates the projection/claim/live-Git
// chain without writing. Coordinated operations run this for every repository
// before terminalizing the first claim.
type preflightSealPorts struct {
	readProjection func(string, string) (workLogProjection, error)
	readReadOnly   func(string) (workLogProjection, error)
	corroborate    func(string, string, string, workLogProjection) error
	legacy         func(context.Context, string, string, ListResult) (bool, error)
}

func defaultPreflightSealPorts() preflightSealPorts {
	return preflightSealPorts{
		readProjection: readWorkLogProjectionForClaim,
		readReadOnly:   readWorkLogProjectionForReadOnlyClaim,
		corroborate:    corroborateWorkLogProjection,
		legacy: func(ctx context.Context, home, projectsRoot string, entry ListResult) (bool, error) {
			if entry.OpenPullRequest != nil {
				return false, fmt.Errorf("cannot recover legacy Work Log while the branch has an open pull request: %s", entry.OpenPullRequest.URL)
			}
			if _, missing, err := planCleanupMissingHistory(ctx, home, entry); missing || err != nil {
				return missing, err
			}
			return legacyRepositoryRelocationForCleanup(ctx, home, projectsRoot, entry, false, nil)
		},
	}
}

func preflightWorkLogSeal(home, worktree, finalCommit string) error {
	return defaultPreflightSealPorts().preflightWorkLogSeal(home, worktree, finalCommit)
}

func (p preflightSealPorts) preflightWorkLogSeal(home, worktree, finalCommit string) error {
	projection, err := p.readProjection(home, worktree)
	if errors.Is(err, errWorkLogProjectionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return p.corroborate(home, worktree, finalCommit, projection)
}

// preflightWorkLogSealForCleanup keeps ordinary Work Log corroboration intact
// while recognizing one historical repository-transfer shape. Older WB
// releases could move a repository after its GitHub transfer without the
// relocation receipt current releases require. Planning never writes; apply
// appends that receipt only after normal cleanup has re-proved the exact head
// is contained and its usual safety fences hold.
func preflightWorkLogSealForCleanup(ctx context.Context, home, projectsRoot string, entry ListResult) error {
	return defaultPreflightSealPorts().preflightWorkLogSealForCleanup(ctx, home, projectsRoot, entry)
}

func (p preflightSealPorts) preflightWorkLogSealForCleanup(ctx context.Context, home, projectsRoot string, entry ListResult) error {
	projection, projectionErr := p.readReadOnly(entry.WorktreeDir)
	if errors.Is(projectionErr, errWorkLogProjectionNotFound) {
		return nil
	}
	if projectionErr != nil {
		return projectionErr
	}
	ordinaryErr := p.corroborate(home, entry.WorktreeDir, entry.HeadSHA, projection)
	if ordinaryErr == nil {
		return nil
	}
	matched, recoveryErr := p.legacy(ctx, home, projectsRoot, entry)
	if recoveryErr != nil {
		return recoveryErr
	}
	if !matched {
		return ordinaryErr
	}
	return nil
}

// recordLegacyRepositoryRelocationForCleanup records append-only transfer
// evidence immediately before normal sealing. It never changes the immutable
// claim, and a failed recovery leaves both claim and checkout untouched.
func recordLegacyRepositoryRelocationForCleanup(ctx context.Context, home, projectsRoot string, entry ListResult, beforeReceipt func() error) error {
	matched, err := legacyRepositoryRelocationForCleanup(ctx, home, projectsRoot, entry, true, beforeReceipt)
	if err != nil {
		return err
	}
	if !matched {
		return fmt.Errorf("private work-log claim identity/path mismatch is not an eligible legacy repository relocation")
	}
	return preflightWorkLogSeal(home, entry.WorktreeDir, entry.HeadSHA)
}

// legacyRepositoryRelocationForCleanup accepts only a deterministic old/new
// repository placement, a verified current origin, and the exact head that
// cleanup already proved contained. Generic path mismatches, live pull
// requests, and interrupted ordinary relocations still fail closed.
func legacyRepositoryRelocationForCleanup(ctx context.Context, home, projectsRoot string, entry ListResult, record bool, beforeReceipt func() error) (bool, error) {
	return legacyRepositoryRelocationForCleanupObserved(ctx, home, projectsRoot, entry, record, beforeReceipt, nil)
}

func legacyRepositoryRelocationForCleanupObserved(ctx context.Context, home, projectsRoot string, entry ListResult, record bool, beforeReceipt func() error, observe workLogProjectionObservation) (bool, error) {
	if entry.OpenPullRequest != nil {
		return false, fmt.Errorf("cannot recover legacy repository relocation while the branch has an open pull request: %s", entry.OpenPullRequest.URL)
	}
	if !entry.IntegratedAtOrigin || entry.RemoteTargetSHA == "" {
		return false, fmt.Errorf("cannot recover legacy repository relocation until the exact immutable head is contained in the fetched origin target")
	}
	if entry.HeadSHA == "" || !isGitObjectID(entry.HeadSHA) {
		return false, fmt.Errorf("legacy repository relocation has no exact immutable head")
	}
	contained, err := isAncestor(ctx, entry.CanonicalDir, entry.HeadSHA, entry.RemoteTargetSHA)
	if err != nil {
		return false, fmt.Errorf("recheck exact immutable head containment: %w", err)
	}
	// A rebase-merged or absorbed head is never an ancestor of the target (the
	// landing replayed or squashed its commits); the merged-pull-request proof
	// that set these flags already verified the landing, so ancestry is not
	// required of it. Every other head must still be contained.
	if !contained && !entry.RebaseMergedAtOrigin && !entry.AbsorbedAtOrigin {
		return false, fmt.Errorf("exact immutable head is no longer contained in the fetched origin target")
	}

	projection, err := readWorkLogProjectionForReadOnlyClaim(entry.WorktreeDir)
	if errors.Is(err, errWorkLogProjectionNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if projection.Lifecycle != "active" {
		return false, fmt.Errorf("work-log projection is %s, not active", projection.Lifecycle)
	}
	run, _, err := openWorkLogRun(home, projection.EffortID, projection.RunID, false)
	if err != nil {
		return false, err
	}
	defer func() { _ = run.Close() }()
	claim, err := readWorkLogClaimAt(run, projection.ClaimID)
	if err != nil {
		return false, err
	}
	if err := validateStaticWorkLogClaim(claim, projection.EffortID, projection.RunID); err != nil {
		return false, err
	}
	if filepath.Clean(claim.Worktree) == filepath.Clean(entry.WorktreeDir) || claim.Repository == entry.Repository {
		return false, nil
	}
	if claim.Task != entry.Task || claim.Branch != entry.Branch {
		return false, fmt.Errorf("legacy repository relocation does not match the immutable claim branch")
	}
	baseContained, err := isAncestor(ctx, entry.WorktreeDir, claim.BaseSHA, entry.HeadSHA)
	if err != nil || !baseContained {
		return false, fmt.Errorf("exact immutable head is not descended from the claimed base %s", claim.BaseSHA)
	}

	resolution, err := latestRelocationResolution(home, claim, entry.WorktreeDir)
	if err != nil {
		return false, err
	}
	if resolution.receipt != nil {
		return false, nil
	}
	if err := legacyRepositoryRelocationPaths(projectsRoot, entry, claim); err != nil {
		return false, err
	}
	if err := corroborateRepositoryRelocation(ctx, entry.WorktreeDir, entry.Repository); err != nil {
		return false, err
	}
	if observe != nil {
		observe(workLogLegacyOriginCorroborated, nil)
	}
	urls, err := exactOriginURLs(ctx, entry.WorktreeDir, false)
	if err != nil || len(urls) != 1 {
		return false, fmt.Errorf("relocated repository origin is ambiguous")
	}
	expected := workLogRelocationIntent{Version: 1, Type: workLogRelocationIntentType, ClaimID: claim.ClaimID, Task: claim.Task,
		Repository: claim.Repository, Branch: claim.Branch, HeadSHA: entry.HeadSHA, Source: filepath.Clean(claim.Worktree),
		Destination: filepath.Clean(entry.WorktreeDir), To: workLogRelocationLegacyCheckout,
		SourceRepository: claim.Repository, DestinationRepository: entry.Repository, RemoteURL: urls[0]}
	journal, err := openRelocationJournal(run, "", claim)
	if err != nil {
		return false, err
	}
	var intent *workLogRelocationIntent
	for operationID, candidate := range journal.intents {
		if _, complete := journal.receipts[operationID]; complete || filepath.Clean(candidate.Source) != expected.Source || filepath.Clean(candidate.Destination) != expected.Destination {
			continue
		}
		if !sameLegacyRelocatedCheckoutIntent(candidate, expected) {
			return false, fmt.Errorf("pending legacy checkout attestation does not match the revalidated immutable claim")
		}
		if intent != nil {
			return false, fmt.Errorf("multiple pending legacy checkout attestations match the same immutable claim path")
		}
		copy := candidate
		intent = &copy
	}
	if intent == nil && !record {
		return true, nil
	}
	if intent == nil {
		if observe != nil {
			observe(workLogLegacyIntentBeforeAppend, nil)
		}
		intent, _, err = appendRelocationIntentForRepository(home, claim, expected.Source, expected.Destination, expected.To, expected.HeadSHA,
			expected.SourceRepository, expected.DestinationRepository, expected.RemoteURL, relocationPlacementRecord{}, time.Now().UTC())
		if err != nil {
			return false, fmt.Errorf("append legacy checkout attestation intent: %w", err)
		}
	}
	if !sameLegacyRelocatedCheckoutIntent(*intent, expected) {
		return false, fmt.Errorf("durable legacy checkout attestation does not match the revalidated immutable claim")
	}
	if !record {
		return true, nil
	}
	if beforeReceipt != nil {
		if err := beforeReceipt(); err != nil {
			return false, err
		}
	}
	if _, _, err := appendRelocationReceipt(home, claim, intent, time.Now().UTC()); err != nil {
		return false, fmt.Errorf("append legacy repository relocation receipt: %w", err)
	}
	return true, nil
}

func sameLegacyRelocatedCheckoutIntent(actual, expected workLogRelocationIntent) bool {
	return actual.Version == expected.Version && actual.Type == expected.Type && actual.ClaimID == expected.ClaimID &&
		actual.Task == expected.Task && actual.Repository == expected.Repository && actual.Branch == expected.Branch &&
		actual.HeadSHA == expected.HeadSHA && filepath.Clean(actual.Source) == expected.Source &&
		filepath.Clean(actual.Destination) == expected.Destination && actual.To == expected.To &&
		actual.SourceRepository == expected.SourceRepository && actual.DestinationRepository == expected.DestinationRepository &&
		actual.RemoteURL == expected.RemoteURL && !actual.At.IsZero() && validSafeSegment(actual.OperationID)
}

func legacyRepositoryRelocationPaths(projectsRoot string, entry ListResult, claim workLogClaim) error {
	root, err := absoluteProjectsRoot(projectsRoot)
	if err != nil {
		return err
	}
	oldOwner, oldName, sourceCanonical, err := canonicalRepositoryPath(root, claim.Repository)
	if err != nil {
		return err
	}
	if entry.External || !filepath.IsAbs(entry.WorktreesRoot) || !validSafeSegment(entry.Task) {
		return fmt.Errorf("legacy repository relocation is not in a supported managed-worktree layout")
	}
	if entry.Local && filepath.Clean(entry.WorktreesRoot) == filepath.Join(entry.CanonicalDir, ".worktrees") &&
		filepath.Clean(entry.WorktreeDir) == filepath.Join(entry.WorktreesRoot, entry.Task) &&
		filepath.Clean(claim.Worktree) == filepath.Join(sourceCanonical, ".worktrees", entry.Task) {
		return nil
	}
	newOwner, newName, err := splitRepository(entry.Repository)
	if err != nil {
		return err
	}
	// The listed repository is a slug without the host level; the canonical
	// clone's store address supplies it, so a central-store transfer is verified
	// against <task>/<host>/<owner>/<repository> rather than a fixed depth. Both
	// the origin-derived store host and the clone's own on-disk host level are
	// accepted, so a checkout published before the host reached the suffix stays
	// valid where it lies.
	storeAddress, err := canonicalStoreAddress(context.Background(), projectsRoot, entry.CanonicalDir)
	if err != nil {
		return err
	}
	hosts := []string{storeAddress.Host}
	if onDisk, _, onDiskErr := canonicalPathAddress(projectsRoot, entry.CanonicalDir); onDiskErr == nil {
		if onDisk.Host != storeAddress.Host {
			hosts = append(hosts, onDisk.Host)
		}
	}
	matches := false
	for _, host := range hosts {
		newParent := cloneParentRelative(host, newOwner)
		oldParent := cloneParentRelative(host, oldOwner)
		if filepath.Clean(entry.WorktreeDir) == filepath.Join(entry.WorktreesRoot, entry.Task, filepath.FromSlash(newParent), newName) &&
			filepath.Clean(claim.Worktree) == filepath.Join(entry.WorktreesRoot, entry.Task, filepath.FromSlash(oldParent), oldName) {
			matches = true
			break
		}
	}
	if entry.Local || !matches {
		return fmt.Errorf("private work-log claim identity/path mismatch is not a deterministic repository-transfer placement")
	}
	return nil
}

// cloneParentRelative renders the parent path between a task directory and a
// repository segment: <host>/<owner> for a clone with a literal host level, and
// the legacy <owner> otherwise.
func cloneParentRelative(host, owner string) string {
	if host == "" {
		return owner
	}
	return host + "/" + owner
}

func corroborateWorkLogProjection(home, worktree, finalCommit string, projection workLogProjection) error {
	runDir, _, err := openWorkLogRun(home, projection.EffortID, projection.RunID, false)
	if err != nil {
		return err
	}
	defer func() { _ = runDir.Close() }()
	claim, err := readWorkLogClaimAt(runDir, projection.ClaimID)
	if err != nil {
		return err
	}
	return corroborateClaimAtPath(home, worktree, finalCommit, projection, claim)
}

func readWorkLogProjection(worktree string) (workLogProjection, error) {
	var projection workLogProjection
	directory, err := openWorkLogProjectionDirectory(worktree, false)
	if err != nil {
		return projection, err
	}
	defer func() { _ = directory.Close() }()
	if err := readJSONAt(directory, workLogProjectionName, &projection); err != nil {
		return projection, fmt.Errorf("decode work-log projection: %w", err)
	}
	if err := validateProjection(projection); err != nil {
		return projection, err
	}
	return projection, nil
}

type workLogProjectionSelection uint8

const (
	workLogProjectionCurrentOnly workLogProjectionSelection = iota
	workLogProjectionLegacyOnly
	workLogProjectionBothEqual
)

func selectWorkLogProjection(projection workLogProjection, currentErr error, legacy workLogProjection, legacyErr error) (workLogProjection, workLogProjectionSelection, error) {
	switch {
	case currentErr == nil:
		if legacyErr == nil {
			if legacy != projection {
				return workLogProjection{}, 0, fmt.Errorf("legacy and current work-log projections disagree")
			}
			return projection, workLogProjectionBothEqual, nil
		} else if !errors.Is(legacyErr, os.ErrNotExist) {
			return workLogProjection{}, 0, legacyErr
		}
		return projection, workLogProjectionCurrentOnly, nil
	case !errors.Is(currentErr, os.ErrNotExist):
		return workLogProjection{}, 0, currentErr
	case errors.Is(legacyErr, os.ErrNotExist):
		return workLogProjection{}, 0, errWorkLogProjectionNotFound
	case legacyErr != nil:
		return workLogProjection{}, 0, legacyErr
	}
	return legacy, workLogProjectionLegacyOnly, nil
}

// readWorkLogProjectionForClaim performs the one-way migration from the
// short-lived .wb-worklog.json pointer used by the first Hybrid Work Log
// implementation. The editable legacy pointer is never trusted: WB first
// validates its opaque IDs, loads the immutable private claim, and
// corroborates that claim against live Git. Only then does it write the
// approved .wb-worklog/recovery.json projection and unlink the old pointer.
func readWorkLogProjectionForClaim(home, worktree string) (workLogProjection, error) {
	return readWorkLogProjectionForClaimObserved(home, worktree, nil)
}

func readWorkLogProjectionForClaimObserved(home, worktree string, observe workLogProjectionObservation) (workLogProjection, error) {
	current, currentErr := readWorkLogProjection(worktree)
	legacy, legacyErr := readLegacyWorkLogProjection(worktree)
	projection, selection, err := selectWorkLogProjection(current, currentErr, legacy, legacyErr)
	if err != nil {
		return workLogProjection{}, err
	}
	if selection == workLogProjectionCurrentOnly {
		return projection, nil
	}
	if err := corroborateProjectionWithPrivateClaim(home, worktree, projection); err != nil {
		if selection == workLogProjectionLegacyOnly {
			return workLogProjection{}, fmt.Errorf("corroborate legacy work-log projection: %v", err)
		}
		return workLogProjection{}, err
	}
	if selection == workLogProjectionLegacyOnly {
		if err := writeWorkLogProjection(worktree, projection); err != nil {
			return workLogProjection{}, fmt.Errorf("migrate legacy work-log projection: %w", err)
		}
	}
	if observe != nil {
		observe(workLogProjectionCorroborated, nil)
	}
	if err := removeLegacyWorkLogProjection(worktree); err != nil {
		return workLogProjection{}, err
	}
	return projection, nil
}

// readWorkLogProjectionForReadOnlyClaim selects the same current or legacy
// projection that apply can corroborate, but never writes the current
// projection or removes the legacy pointer.
func readWorkLogProjectionForReadOnlyClaim(worktree string) (workLogProjection, error) {
	projection, currentErr := readWorkLogProjection(worktree)
	legacy, legacyErr := readLegacyWorkLogProjection(worktree)
	selected, _, err := selectWorkLogProjection(projection, currentErr, legacy, legacyErr)
	return selected, err
}

func readLegacyWorkLogProjection(worktree string) (workLogProjection, error) {
	var projection workLogProjection
	root, err := openAbsoluteDirectoryNoFollow(worktree, false)
	if err != nil {
		return projection, err
	}
	defer func() { _ = root.Close() }()
	if err := readJSONAt(root, legacyWorkLogProjectionName, &projection); err != nil {
		return projection, err
	}
	if err := validateProjection(projection); err != nil {
		return projection, err
	}
	return projection, nil
}

func corroborateProjectionWithPrivateClaim(home, worktree string, projection workLogProjection) error {
	runDir, _, err := openWorkLogRun(home, projection.EffortID, projection.RunID, false)
	if err != nil {
		return err
	}
	defer func() { _ = runDir.Close() }()
	claim, err := readWorkLogClaimAt(runDir, projection.ClaimID)
	if err != nil {
		return err
	}
	head, err := git(context.Background(), worktree, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	return corroborateClaimAtPath(home, worktree, head, projection, claim)
}

// corroborateClaimAtPath preserves the immutable claim's original path while
// accepting a later path only when a completed append-only relocation receipt
// binds the exact active claim to it. In the narrow crash window after Git has
// moved the checkout, a matching durable intent plus the registry's live HEAD
// gives retry enough evidence to append that completion. A physical layout
// move is not a new task or claim.
func corroborateClaimAtPath(home, worktree, finalCommit string, projection workLogProjection, claim workLogClaim) error {
	return corroborateClaimAtPathObserved(home, worktree, finalCommit, projection, claim, nil)
}

func corroborateClaimAtPathObserved(home, worktree, finalCommit string, projection workLogProjection, claim workLogClaim, observe workLogProjectionObservation) error {
	resolution, err := latestRelocationResolution(home, claim, worktree)
	if err != nil {
		return err
	}
	if filepath.Clean(claim.Worktree) != filepath.Clean(worktree) || resolution.receipt != nil {
		if observe != nil {
			observe(workLogClaimRelocationResolved, nil)
		}
		if resolution.receipt == nil {
			intent, _, intentErr := pendingRelocationIntent(home, claim, worktree, claim.Branch, finalCommit)
			if intentErr != nil {
				return intentErr
			}
			if intent == nil {
				return fmt.Errorf("private work-log claim identity/path mismatch")
			}
			if intent.To == workLogRelocationLegacyCheckout {
				return fmt.Errorf("legacy checkout attestation is pending its immutable completion")
			}
			if intent.To == "repository" {
				if err := corroborateRepositoryRelocation(context.Background(), worktree, intent.DestinationRepository); err != nil {
					return err
				}
			}
		} else if resolution.repository != claim.Repository || resolution.remoteURL != "" {
			if err := corroborateRepositoryRelocation(context.Background(), worktree, resolution.repository, resolution.remoteURL); err != nil {
				return err
			}
		}
		return corroborateRelocatedClaim(worktree, finalCommit, projection, claim)
	}
	return corroborateClaim(worktree, finalCommit, projection, claim)
}

func corroborateRelocatedClaim(worktree, finalCommit string, projection workLogProjection, claim workLogClaim) error {
	if (claim.Version != 1 && claim.Version != 2) || claim.EffortID != projection.EffortID || claim.RunID != projection.RunID || claim.ClaimID != projection.ClaimID || claim.Lifecycle != "active" {
		return fmt.Errorf("work-log projection does not match immutable active claim")
	}
	return corroborateClaimGit(worktree, finalCommit, projection, claim, func(branch string) error {
		return fmt.Errorf("live branch %q does not match private claim %q", branch, claim.Branch)
	})
}

func corroborateClaim(worktree, finalCommit string, projection workLogProjection, claim workLogClaim) error {
	if (claim.Version != 1 && claim.Version != 2) || claim.EffortID != projection.EffortID || claim.RunID != projection.RunID || claim.ClaimID != projection.ClaimID || claim.Lifecycle != "active" {
		return fmt.Errorf("work-log projection does not match immutable active claim")
	}
	if filepath.Clean(claim.Worktree) != filepath.Clean(worktree) {
		return fmt.Errorf("private work-log claim identity/path mismatch")
	}
	return corroborateClaimGit(worktree, finalCommit, projection, claim, func(branch string) error {
		// #183: the proven recovery is renaming the live branch back to the
		// claim name. Landing evidence is commit-based (see the shared
		// HEAD/base checks below and Cleanup's PR-containment proof), so a
		// PR already opened from the renamed branch still proves out once the
		// name matches again — this is a pure message change, not a relaxed
		// check.
		return fmt.Errorf("live branch %q does not match private claim %q; recovery: rename the live branch back to the claim name (git branch -m %s) — landing evidence is commit-based, so a PR already opened from the renamed branch still proves out once the name matches again", branch, claim.Branch, claim.Branch)
	})
}

// corroborateClaimGit checks the proof shared by ordinary and relocated claims.
// The caller supplies only its branch-mismatch diagnostic; a detached checkout
// remains valid when its HEAD and claimed base still corroborate.
func corroborateClaimGit(worktree, finalCommit string, projection workLogProjection, claim workLogClaim, branchMismatch func(string) error) error {
	if err := validateStaticWorkLogClaim(claim, projection.EffortID, projection.RunID); err != nil {
		return err
	}
	branch, err := git(context.Background(), worktree, "branch", "--show-current")
	if err != nil {
		return fmt.Errorf("read the live branch of %s: %w", worktree, err)
	}
	// A detached checkout has no branch to match. The claim records the branch
	// the worktree was created on, and a review checkout leaves it behind by
	// construction. HEAD and base checks below provide the commit proof.
	if branch != "" && branch != claim.Branch {
		return branchMismatch(branch)
	}
	head, err := git(context.Background(), worktree, "rev-parse", "HEAD")
	if err != nil || head != finalCommit {
		return fmt.Errorf("live HEAD %q does not match terminal commit %q", head, finalCommit)
	}
	if _, err := git(context.Background(), worktree, "merge-base", "--is-ancestor", claim.BaseSHA, head); err != nil {
		if squashLandedClaimBase(worktree, claim.BaseSHA, head) {
			return nil
		}
		return &claimBaseAncestryError{base: claim.BaseSHA, cause: err}
	}
	return nil
}

// squashLandedClaimBase reports whether the claimed base was squash-landed
// under the work. A stacked worktree whose base branch was squash-merged, and
// which was then moved onto that merge, loses the base commit from its
// ancestry but not the base content: the squash commit carries the identical
// tree. The proof requires both that tree identity and landing: the matching
// commit must lie in the history HEAD shares with the remote default branch,
// so the base content survives on the shared target. An equal-tree commit
// that never landed, or a base whose content is absent, still fails.
func squashLandedClaimBase(worktree, base, head string) bool {
	ctx := context.Background()
	branch, err := remoteDefaultBranch(ctx, worktree)
	var landed, baseTree, trees string
	if err == nil {
		landed, err = git(ctx, worktree, "merge-base", head, "refs/remotes/origin/"+branch)
	}
	if err == nil {
		baseTree, err = git(ctx, worktree, "rev-parse", "--verify", "--quiet", base+"^{tree}")
	}
	if err == nil {
		trees, err = git(ctx, worktree, "log", "--format=%T", landed, "--not", base)
	}
	if err != nil {
		return false
	}
	return slices.Contains(strings.Split(trees, "\n"), baseTree)
}

// claimBaseAncestryError lets preservation retirement distinguish this last
// proof failure from an invalid identity, branch, path, or live HEAD. Ordinary
// claim consumers continue to reject it.
type claimBaseAncestryError struct {
	base  string
	cause error
}

func (e *claimBaseAncestryError) Error() string {
	return fmt.Sprintf("live HEAD is not descended from claimed base %s: %v", e.base, e.cause)
}

func (e *claimBaseAncestryError) Unwrap() error { return e.cause }

func removeWorkLogProjection(worktree string) error {
	return removeWorkLogProjectionObserved(worktree, nil)
}

func removeWorkLogProjectionObserved(worktree string, observe workLogProjectionObservation) error {
	directory, err := openWorkLogProjectionDirectory(worktree, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if observe != nil {
		observe(workLogProjectionBeforeRemove, directory)
	}
	if err := unix.Unlinkat(int(directory.Fd()), workLogProjectionName, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		_ = directory.Close()
		return fmt.Errorf("reset old work-log projection: %w", err)
	}
	if observe != nil {
		observe(workLogProjectionBeforeSync, directory)
	}
	if err := directory.Sync(); err != nil {
		_ = directory.Close()
		return err
	}
	_ = directory.Close()
	if observe != nil {
		observe(workLogProjectionBeforeRootReopen, nil)
	}
	root, err := openAbsoluteDirectoryNoFollow(worktree, false)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := unix.Unlinkat(int(root.Fd()), workLogProjectionDirectory, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ENOTEMPTY) {
		return fmt.Errorf("remove empty work-log projection directory: %w", err)
	}
	return nil
}

func removeLegacyWorkLogProjection(worktree string) error {
	root, err := openAbsoluteDirectoryNoFollow(worktree, false)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := unix.Unlinkat(int(root.Fd()), legacyWorkLogProjectionName, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("remove legacy work-log projection: %w", err)
	}
	return root.Sync()
}

func openWorkLogEffort(home, effort string, create bool) (*os.File, string, error) {
	return worktreeclaims.OpenWorkLogEffort(home, effort, create, validSafeSegment)
}
func openWorkLogRun(home, effort, run string, create bool) (*os.File, string, error) {
	return worktreeclaims.OpenWorkLogRun(home, effort, run, create, validSafeSegment)
}
func openWorkLogOutbox(home, effort string, create bool) (*os.File, error) {
	return worktreeclaims.OpenWorkLogOutbox(home, effort, create, validSafeSegment)
}

func openPrivateChild(parent *os.File, name string, create bool) (*os.File, error) {
	return worktreesecure.OpenPrivateChild(parent, name, create, validSafeSegment)
}

func lockClaim(runDir *os.File, claimID string) (func(), error) {
	return worktreeclaims.LockClaim(runDir, claimID, validSafeSegment)
}

type lockedWorkLogRun struct {
	directory *os.File
	path      string
	unlock    func()
}

func openLockedWorkLogRun(home, effort, run, claimID string, create bool) (*lockedWorkLogRun, error) {
	locked, err := worktreeclaims.OpenLockedWorkLogRun(home, effort, run, claimID, create, validSafeSegment)
	if err != nil {
		return nil, err
	}
	return &lockedWorkLogRun{directory: locked.Directory, path: locked.Path, unlock: locked.Unlock}, nil
}
func (run *lockedWorkLogRun) close() {
	(&worktreeclaims.LockedWorkLogRun{Directory: run.directory, Path: run.path, Unlock: run.unlock}).Close()
}

func writeJSONImmutableAt(directory *os.File, name string, value any, idempotent bool) error {
	return filewrite.WriteJSONImmutableAt(directory, name, value, idempotent, writeBytesImmutableAtBeforeRename)
}

// writeBytesImmutableAtBeforeRename is a test-only seam. It is a no-op in
// production (the nil-safe default below does nothing) and runs after the
// temporary file is fully written, synced and closed but before the atomic
// rename-without-replace onto name. A test can set it to create a competing
// file at name at exactly that point, deterministically forcing the rename
// to lose to EEXIST instead of depending on real goroutine contention —
// the same pattern hub's PeerAdminService.Random barrier uses. Never set
// outside a test; the production default is call-and-do-nothing, so
// production behaviour is unchanged.
var writeBytesImmutableAtBeforeRename = func(*os.File, string) {}

func writeBytesImmutableAt(directory *os.File, name string, content []byte, mode os.FileMode, idempotent bool) error {
	return filewrite.WriteBytesImmutableAt(directory, name, content, mode, idempotent, writeBytesImmutableAtBeforeRename)
}

func readBytesAt(directory *os.File, name string) ([]byte, error) {
	return filewrite.ReadAt(directory, name)
}

func readJSONAt(directory *os.File, name string, target any) error {
	return filewrite.ReadJSONAt(directory, name, target)
}

func readWorkLogClaimAt(runDir *os.File, claimID string) (workLogClaim, error) {
	return worktreeclaims.ReadWorkLogClaimAt[workLogClaim](runDir, claimID, validSafeSegment)
}

func readWorkLogTerminalAt(runDir *os.File, claimID string) (workLogTerminalRecord, error) {
	return worktreeclaims.ReadWorkLogTerminalAt[workLogTerminalRecord](runDir, claimID, validSafeSegment)
}

func writeJSONAtomicAt(directory *os.File, name string, value any, mode os.FileMode) error {
	return filewrite.WriteJSONAtomicAt(directory, name, value, mode)
}

func writeBytesAtomicAt(directory *os.File, name string, content []byte, mode os.FileMode) error {
	return filewrite.WriteBytesAtomicAt(directory, name, content, mode)
}

func writeBytesAtomic(directory, name string, content []byte, mode os.FileMode) error {
	return filewrite.WriteBytesAtomic(directory, name, content, mode)
}

func toClaimOptions(options WorkLogOptions) worktreeclaims.Options {
	return worktreeclaims.Options{
		EffortID: options.EffortID, RunID: options.RunID, Initiator: options.Initiator,
		AgentID: options.AgentID, AgentRuntime: options.AgentRuntime, Model: options.Model,
		CLI: options.CLI, Provider: options.Provider, TaskSummary: options.TaskSummary,
		Umbrella:    options.Umbrella,
		WBSessionID: options.WBSessionID, OriginalPrompt: options.OriginalPrompt,
		RequireOriginalPrompt: options.RequireOriginalPrompt, AcquiredVia: options.AcquiredVia,
		Mode: options.Mode, LeaseExpiresAt: options.LeaseExpiresAt,
		Brief: options.Brief, Snapshot: options.snapshot,
	}
}
func fromClaimOptions(options worktreeclaims.Options) WorkLogOptions {
	return WorkLogOptions{
		EffortID: options.EffortID, RunID: options.RunID, Initiator: options.Initiator,
		AgentID: options.AgentID, AgentRuntime: options.AgentRuntime, Model: options.Model,
		CLI: options.CLI, Provider: options.Provider, TaskSummary: options.TaskSummary,
		Umbrella:    options.Umbrella,
		WBSessionID: options.WBSessionID, OriginalPrompt: options.OriginalPrompt,
		RequireOriginalPrompt: options.RequireOriginalPrompt, AcquiredVia: options.AcquiredVia,
		Mode: options.Mode, LeaseExpiresAt: options.LeaseExpiresAt,
		Brief: options.Brief, snapshot: options.Snapshot,
	}
}
func claimOptionsPorts() worktreeclaims.OptionsPorts {
	return worktreeclaims.OptionsPorts{
		Root: wbhome.Root, OpenRun: openWorkLogRun, ReadBytesAt: readBytesAt,
		ReadJSONAt: readJSONAt, OpenPrivateChild: openPrivateChild,
		ValidateIdentity: func(identity worktreeclaims.ExecutionIdentity) error {
			return validateNewExecutionIdentity(ClaimExecutionIdentity{Model: identity.Model, CLI: identity.CLI, Provider: identity.Provider})
		},
	}
}
