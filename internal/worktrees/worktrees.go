// Package worktrees creates and validates the isolated Git worktrees used for
// human and agent development. Canonical clones remain clean, current mirrors
// of their base branches; all feature work lives below .wb/worktrees.
package worktrees

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/checkoutmarker"
	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/pathguard"
	"github.com/sneat-dev/wb/internal/repopath"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/secureopen"
	"github.com/sneat-dev/wb/internal/unixcompat"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreelayout"
	"github.com/sneat-dev/wb/internal/worktreeproof"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

var safeSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// SecureStageGitHelperArgument selects the private WB child-process path that
// enters the stage directory from inherited file descriptor 3 before running
// Git. It is handled before normal CLI parsing and is not a user command.
const SecureStageGitHelperArgument = "--wb-internal-stage-git"

// SecureCanonicalGitHelperArgument selects the private WB child-process path
// that validates retained canonical root and Git-directory descriptors before
// executing a canonical-clone Git operation.
const SecureCanonicalGitHelperArgument = "--wb-internal-canonical-git"

// SecureCanonicalPolicyGitHelperArgument is the read-only counterpart used by
// placement policy lookup. It has a package-level dispatcher so importing Go
// packages do not need to duplicate WB's private helper TestMain plumbing.
const SecureCanonicalPolicyGitHelperArgument = "--wb-internal-canonical-policy-git"

// SecureStageCanonicalGitHelperArgument selects the private WB child-process
// path that combines an inherited private stage with an inherited canonical
// Git capability. It is deliberately separate from SecureStageGitHelper so
// the small stage inspection helper never needs a Git capability.
const SecureStageCanonicalGitHelperArgument = "--wb-internal-stage-canonical-git"

// CreateOptions controls one coordinated worktree creation operation.
type CreateOptions struct {
	ProjectsRoot string
	Operation    string
	// ports is an invocation-local test seam for Create's external boundaries.
	// Production callers cannot replace the descriptor, Git, or claim services.
	ports createWorkflowPorts
	// SessionRequired makes creation an agent-mode mutation: the caller must
	// belong to a live registered WB session before any WB_HOME or Git state is
	// touched. Manual callers leave this false and must record human intent in
	// WorkLog.Initiator when using the CLI's explicit manual mode.
	SessionRequired bool
	// Branch is an exact branch name. It has highest precedence and is never
	// derived from agent or harness identity.
	Branch string
	// BranchChosen distinguishes an omitted branch from an explicitly empty
	// --branch flag, which is invalid rather than a request to fall back.
	BranchChosen bool
	// BranchPrefix derives <prefix><operation> when Branch is empty. The
	// companion boolean preserves the meaningful explicit empty CLI value,
	// which disables any persisted prefix for this invocation.
	BranchPrefix       string
	BranchPrefixChosen bool
	Base               string
	Resume             bool
	WorkLog            WorkLogOptions
	restore            *restorePin
	// beforeHomeDirectoryOpen is a test-only seam before WB opens or creates
	// its resolved home hierarchy. It proves a substituted WB_HOME leaf cannot
	// redirect the initial descriptor chain.
	beforeHomeDirectoryOpen func()
	// beforeSecureWorktreeAdd is test-only coordination for the filesystem
	// race regression. It is deliberately unexported, so production callers
	// cannot influence the creation flow.
	beforeSecureWorktreeAdd func()
	// afterSecureStageDirectoryCreated is a test-only seam immediately after
	// mkdirat creates a stage and before WB opens it. It exercises cleanup on
	// an Openat or descriptor-wrap failure.
	afterSecureStageDirectoryCreated func()
	// afterOperationRootPrepared is a test-only seam after WB has opened the
	// operation descriptor but before planning creates or inspects owner paths.
	// It proves a swapped worktrees ancestor cannot redirect that phase.
	afterOperationRootPrepared func()
	// afterSecureStageValidation is a test-only seam for the narrow interval
	// between validating the staging pathname and handing its held descriptor
	// to Git. It proves a later pathname substitution cannot redirect Git.
	afterSecureStageValidation func()
	// afterRepositoryRegistrationLockAcquired is a test-only seam immediately
	// after the shared-repository registration lock is acquired and before Git
	// mutates the canonical repository. It proves Create participates in
	// cross-task registration serialization without timing assumptions.
	afterRepositoryRegistrationLockAcquired func()
	// afterSecureStageVerification is a test-only seam immediately before the
	// descriptor-relative publish. It exercises the final unavoidable rename
	// window without exposing the seam to production callers.
	afterSecureStageVerification func()
	// afterSecureDestinationValidation is a test-only seam after WB has made
	// its last lexical owner-path check and immediately before atomic publish.
	// It proves publication never clobbers a destination created in that gap.
	afterSecureDestinationValidation func()
	// afterSecureCheckoutAuthorization is a test-only seam after the exact
	// staged checkout inode has been authorized and immediately before publish.
	// It proves a late checkout substitution is restored rather than published.
	afterSecureCheckoutAuthorization func()
	// afterSecureCheckoutMove is a test-only seam immediately after the
	// no-replace publish rename, before both destination and source identities
	// are rechecked. It exercises a second source insertion (ABA) without
	// exposing this recovery-only hook to production callers.
	afterSecureCheckoutMove func()
	// afterPublishedWorktreeAuthorization is a test-only seam after the final
	// worktree inode is authorized and before descriptor-anchored Git repair.
	// It proves a late final-path substitution cannot receive Git mutation.
	afterPublishedWorktreeAuthorization func()
	// afterWorktreeRepair is a test-only seam after Git repairs registration but
	// before WB accepts the published checkout. It proves the final ownership
	// and registration checks reject a path swapped during repair.
	afterWorktreeRepair func()
	// afterStagedWorktreeAdd and beforeWorktreeRepair are test-only failure
	// seams. They model Git reporting an error after checkout creation, so the
	// rollback invariants are exercised without platform-specific hook tricks.
	// beforeStagedWorktreeOpen targets the narrower interval after Git returns
	// but before WB retains the checkout descriptor.
	beforeStagedWorktreeOpen func()
	afterStagedWorktreeAdd   func() error
	beforeWorktreeRepair     func() error
	// afterWorkLogClaim and afterWorkLogProjection inject failures after the
	// corresponding durable publication boundary. They prove that a Git
	// checkout published successfully immediately before a Work Log failure is
	// either rolled back or returned with an exact durable cleanup receipt.
	afterWorkLogClaim      func(CreateResult) error
	afterWorkLogProjection func(CreateResult) error
	// beforeWorkLogRollback models an unavailable/uncertain rollback after the
	// durable cleanup receipt exists. Production never supplies it.
	beforeWorkLogRollback func(CreateResult) error
	// beforeCreateBacklogPersist injects durable-receipt storage failure. The
	// returned typed error must still carry every exact recovery coordinate.
	beforeCreateBacklogPersist func(CreateResult) error
	// afterCanonicalGitAuthorization is a test-only seam after the parent has
	// authorized a retained canonical root and `.git` pair, immediately before
	// a child reauthorizes the same pair. It proves the child, rather than a
	// stale lexical check, is the final authority for Git.
	afterCanonicalGitAuthorization func()
	// writableProbe replaces the real filesystem writability probe the
	// declared-writable-path preflight runs before its first mutation. It is
	// unexported so production callers cannot weaken the check; a test injects
	// a denying probe to reproduce a sandbox that grants write access to the
	// canonical clone only, without needing a real sandbox.
	writableProbe pathguard.Probe
}

// CreateResult identifies the isolated checkout prepared for one repository.
type CreateResult struct {
	messageBoard     bool
	Repository       string `json:"repository"`
	CanonicalDir     string `json:"canonical_dir"`
	WorktreeDir      string `json:"worktree_dir"`
	Branch           string `json:"branch"`
	Base             string `json:"base"`
	BaseSHA          string `json:"base_sha"`
	Action           string `json:"action"`
	WorkLogPath      string `json:"work_log_path,omitempty"`
	CleanupBacklogID string `json:"cleanup_backlog_id,omitempty"`
}

// CreateRecoveryOutcome preserves one repository's exact Git and Work Log
// publication state after coordinated creation failed. It remains complete
// even when durable backlog storage itself is unavailable.
type CreateRecoveryOutcome struct {
	Result             CreateResult              `json:"result"`
	HeadSHA            string                    `json:"head_sha"`
	WorkLog            WorkLogPublicationOutcome `json:"work_log"`
	CleanupBacklogID   string                    `json:"cleanup_backlog_id,omitempty"`
	CleanupBacklogPath string                    `json:"cleanup_backlog_path,omitempty"`
	BacklogPersisted   bool                      `json:"backlog_persisted"`
	RollbackCompleted  bool                      `json:"rollback_completed"`
	RecoveryError      string                    `json:"recovery_error,omitempty"`
}

// CreatePublicationError preserves every asset published by a coordinated
// invocation. Callers never need to parse prose to discover an exact branch,
// path, SHA, Work Log stage, or durable recovery receipt.
type CreatePublicationError struct {
	Outcomes []CreateRecoveryOutcome `json:"outcomes"`
	Err      error                   `json:"-"`
}

func (err *CreatePublicationError) Error() string {
	if err == nil {
		return "worktree publication failed"
	}
	message := "worktree publication failed"
	if err.Err != nil {
		message = err.Err.Error()
	}
	var receipt strings.Builder
	for _, outcome := range err.Outcomes {
		_, _ = fmt.Fprintf(&receipt,
			"; recovery repository=%q worktree=%q branch=%q head=%q backlog=%q backlog_persisted=%t rollback_completed=%t",
			outcome.Result.Repository, outcome.Result.WorktreeDir, outcome.Result.Branch, outcome.HeadSHA,
			outcome.CleanupBacklogID, outcome.BacklogPersisted, outcome.RollbackCompleted,
		)
		if outcome.RecoveryError != "" {
			_, _ = fmt.Fprintf(&receipt, " recovery_error=%q", outcome.RecoveryError)
		}
	}
	return message + receipt.String()
}

func (err *CreatePublicationError) Unwrap() error {
	if err == nil {
		return nil
	}
	return err.Err
}

// GuardOptions defines the local checkout policy checked by hooks and agents.
type GuardOptions struct {
	ProjectsRoot string
	Base         string

	// CheckFreshness performs a point-of-read fetch and exact comparison when
	// guarding a canonical clone. It is opt-in for internal hook callers so a
	// commit or push hook never depends on network availability; the
	// user-facing `wb worktree guard` command enables it.
	CheckFreshness bool

	// Admission gates a commit on the worktree carrying its own record. It is
	// off unless a caller opts in, so guard's existing layout checks keep their
	// current meaning everywhere else.
	Admission AdmissionMode

	// CheckPublication fetches a linked worktree's own branch and compares it
	// to HEAD, answering the question no Git hook can: after a push, is the
	// commit I am on actually on the remote? Like CheckFreshness it needs the
	// network, so it stays opt-in and no hook depends on it.
	CheckPublication bool

	// RemoteStoreClone is the configured `wb remote` git store clone, if any
	// (sneat-dev/wb#899). It sits at a canonical-clone path, but it is WB's
	// own machine-state checkout that WB itself writes and commits, not a
	// source clone anyone develops in, so the canonical-clean rule does not
	// apply: WB's commit there briefly has the claim it is committing as a
	// "local change". Empty means no exemption.
	RemoteStoreClone string
}

// GuardResult describes a checkout that satisfies the worktree policy.
type GuardResult struct {
	Path          string `json:"path"`
	CanonicalDir  string `json:"canonical_dir"`
	WorktreesRoot string `json:"worktrees_root"`
	Branch        string `json:"branch"`
	Kind          string `json:"kind"`
	Transient     bool   `json:"transient,omitempty"`
	// TransientOperation names the Git history operation that temporarily
	// detached HEAD. It is empty whenever Transient is false.
	TransientOperation string     `json:"transient_operation,omitempty"`
	Admission          *Admission `json:"admission,omitempty"`
	// RemoteStore marks the configured remote-store clone, admitted without
	// the canonical-clean check (see GuardOptions.RemoteStoreClone).
	RemoteStore bool `json:"remote_store,omitempty"`
	// External marks a worktree `wb worktree adopt` registered without
	// relocating it under a WB worktrees root — see ListResult.External. Its
	// task was resolved from its own Work Log claim, not from its path.
	External bool `json:"external,omitempty"`
	// Freshness is populated for canonical clones when CheckFreshness is true.
	// A failed fetch is an explicit receipt status, not a reason to weaken the
	// existing checkout safety decision.
	Freshness *CanonicalFreshness `json:"freshness,omitempty"`
	// Publication is populated for linked worktrees when CheckPublication is
	// true: the exact comparison of HEAD with origin/<this worktree's branch>.
	// It reuses the freshness receipt shape because it is the same
	// fetch-and-compare aimed at a different ref.
	Publication *CanonicalFreshness `json:"publication,omitempty"`
}

// managedWorktreeLocation is the shared, boundary-aware interpretation of a
// linked checkout below one supported WB layout. The historic direct form
// <task>/<repository> is intentionally supported alongside the current
// <task>/<owner>/<repository> form. Host is the literal forge hostname of the
// canonical clone's on-disk placement, and is empty for a legacy two-level
// clone. StoreHost is the hostname the central store path must carry, which
// falls back to the clone's origin host when the on-disk path has no host level.
type managedWorktreeLocation struct {
	Layout     wbhome.Layout
	Task       string
	Host       string
	StoreHost  string
	Owner      string
	Repository string
	Worktree   string
}

// canonicalPath reconstructs the canonical clone path this managed worktree
// belongs to from its on-disk placement, carrying the literal host level when
// the clone has one. It deliberately uses Host, not StoreHost: the clone has not
// moved merely because its origin names a forge.
func (location managedWorktreeLocation) canonicalPath(projectsRoot string) string {
	return repopath.Address{Host: location.Host, Org: location.Owner, Repo: location.Repository}.Path(projectsRoot)
}

// setCanonicalIdentity records the canonical clone identity a linked worktree
// belongs to without losing the task and physical location already derived.
func (location managedWorktreeLocation) setCanonicalIdentity(host, storeHost, owner, repository string) managedWorktreeLocation {
	location.Host, location.StoreHost = host, storeHost
	location.Owner, location.Repository = owner, repository
	return location
}

type createPlan struct {
	result         CreateResult
	canonical      *canonicalRepository
	baseRevision   string
	branchExists   bool
	resumed        bool
	needsWorkLog   bool
	resumeClaim    *workLogClaim
	placement      worktreePlacement
	userPlacement  WorktreePlacement
	localRoot      string
	localRootDir   *os.File
	recoveredStage bool
}

type createPlanWorkLogSummary struct {
	needsWorkLog       bool
	existingRunClaim   *workLogClaim
	existingRunsDiffer bool
}

func summarizeCreatePlanWorkLogs(plans []createPlan) createPlanWorkLogSummary {
	var summary createPlanWorkLogSummary
	for index := range plans {
		if plans[index].needsWorkLog {
			summary.needsWorkLog = true
		}
		claim := plans[index].resumeClaim
		if claim == nil {
			continue
		}
		if summary.existingRunClaim == nil {
			copy := *claim
			summary.existingRunClaim = &copy
			continue
		}
		if claim.EffortID != summary.existingRunClaim.EffortID || claim.RunID != summary.existingRunClaim.RunID {
			summary.existingRunsDiffer = true
		}
	}
	return summary
}

func createWritableRequirements(projectsRoot, home string, repositories []string, policy userStorePolicy, resume bool) (
	[]string, []pathguard.Requirement, error,
) {
	centralStore := policy.CentralRoot
	if resume {
		centralStore = ""
	}
	requirements := pathguard.Requirements(home, centralStore)
	canonicalPaths := make([]string, 0, len(repositories))
	for _, repository := range repositories {
		_, _, canonical, err := canonicalRepositoryPath(projectsRoot, repository)
		if err != nil {
			return nil, nil, err
		}
		canonicalPaths = append(canonicalPaths, canonical)
		if policy.RepositoryLocal && !resume {
			requirements = append(requirements, pathguard.Requirement{
				Path: filepath.Join(canonical, ".worktrees"),
				Role: pathguard.RoleLocalStore,
			})
		}
		requirements = append(requirements, pathguard.CanonicalRequirement(canonical))
	}
	return canonicalPaths, requirements, nil
}

func resumedCreateOwner(options WorkLogOptions, claim workLogClaim) (effort, agent, model string) {
	effort = claim.EffortID
	agent = ownerAgent(options.AgentRuntime, options.AgentID)
	model = strings.TrimSpace(options.Model)
	if agent == "" {
		agent = ownerAgent(claim.AgentRuntime, claim.AgentID)
	}
	if model == "" {
		model = claim.Model
	}
	return effort, agent, model
}

type createdWorktreePublication struct {
	ownerDirectory      *os.File
	worktreeDirectory   *os.File
	registrationsBefore map[string]bool
	finalPath           string
	branch              string
	expectedBranchTip   string
	branchCreated       bool
	headSHA             string
}

type createAttempt struct {
	plan        *createPlan
	operation   preparedOperationRoot
	publication *createdWorktreePublication
	workLog     WorkLogPublicationOutcome
}

// securePublicationRequest names the physical checkout transaction inputs.
// Work Log publication and its coordinated compensation belong to Create.
type securePublicationRequest struct {
	canonical          *canonicalRepository
	operationRoot      string
	operationDirectory *os.File
	parent             string
	repository         string
	branch             string
	base               string
	baseRevision       string
	pinned             string
	branchExists       bool
	hooks              securePublicationHooks
	ops                securePublicationOps
	publication        **createdWorktreePublication
}

// securePublicationOps are per-call boundaries around the existing filesystem
// and Git operations. Production uses direct descriptor-anchored services.
type securePublicationOps struct {
	securePath      func(context.Context, *os.File) (string, error)
	registrations   func(context.Context, *canonicalRepository) (map[string]bool, error)
	openParent      func(*os.File, string, string) (*os.File, string, error)
	makeStage       func(*os.File, string, bool) (string, error)
	stageIdentity   func(int, string) (secureDirectoryIdentity, error)
	openDirectory   func(int, string, string, string, string) (*os.File, error)
	acquireLock     func(*canonicalRepository) (*repositoryRegistrationLock, error)
	releaseLock     func(*repositoryRegistrationLock) error
	gitAdd          func(context.Context, *canonicalRepository, string, *os.File, string, string, bool) error
	verifyStage     func(context.Context, *os.File, string) error
	move            func(*os.File, string, *os.File, string, *os.File, func(), ...func()) (*os.File, error)
	matches         func(string, *os.File) bool
	rollbackCreated func(context.Context, *canonicalRepository, *os.File, *os.File, map[string]bool, string, string, string) error
	repair          func(context.Context, *canonicalRepository, *os.File, *os.File, string, string) error
	verifyPublished func(context.Context, *canonicalRepository, map[string]bool, string, *os.File, string, *os.File, string) error
	duplicate       func(*os.File, string) (*os.File, error)
	head            func(context.Context, *canonicalRepository, string) (string, error)
}

func (ops securePublicationOps) withDefaults() securePublicationOps {
	if ops.securePath == nil {
		ops.securePath = secureDirectoryPath
	}
	if ops.registrations == nil {
		ops.registrations = registeredWorktreePathsCanonical
	}
	if ops.openParent == nil {
		ops.openParent = openRelativeParentDirectory
	}
	if ops.makeStage == nil {
		ops.makeStage = func(directory *os.File, repository string, local bool) (string, error) {
			if local {
				return makeTaskBoundLocalStageDirectory(directory, repository)
			}
			return makeSecureStageDirectory(directory)
		}
	}
	if ops.stageIdentity == nil {
		ops.stageIdentity = secureDirectoryIdentityAt
	}
	if ops.openDirectory == nil {
		ops.openDirectory = openDirectoryAtNoFollow
	}
	if ops.acquireLock == nil {
		ops.acquireLock = func(c *canonicalRepository) (*repositoryRegistrationLock, error) {
			return acquireRepositoryRegistrationLock(c, time.Now, time.Sleep)
		}
	}
	if ops.releaseLock == nil {
		ops.releaseLock = func(lock *repositoryRegistrationLock) error { return lock.release() }
	}
	if ops.gitAdd == nil {
		ops.gitAdd = gitWorktreeAddFromStageDirectory
	}
	if ops.verifyStage == nil {
		ops.verifyStage = verifySecureStageDirectory
	}
	if ops.move == nil {
		ops.move = moveExpectedDirectoryNoReplace
	}
	if ops.matches == nil {
		ops.matches = directoryStillMatches
	}
	if ops.rollbackCreated == nil {
		ops.rollbackCreated = rollbackCreatedWorktree
	}
	if ops.repair == nil {
		ops.repair = func(ctx context.Context, c *canonicalRepository, owner, final *os.File, ownerPath, finalPath string) error {
			return runSecureCleanupGitHelper(ctx, c, owner, final, ownerPath, finalPath, "worktree", "repair", finalPath)
		}
	}
	if ops.verifyPublished == nil {
		ops.verifyPublished = verifyPublishedWorktree
	}
	if ops.duplicate == nil {
		ops.duplicate = duplicateDirectoryDescriptor
	}
	if ops.head == nil {
		ops.head = func(ctx context.Context, c *canonicalRepository, branch string) (string, error) {
			return gitCanonical(ctx, c, "rev-parse", "refs/heads/"+branch)
		}
	}
	return ops
}

type securePublicationHooks struct {
	beforeAdd                     func()
	afterStageDirectoryCreated    func()
	afterStageValidation          func()
	afterStageVerification        func()
	afterDestinationValidation    func()
	afterCheckoutAuthorization    func()
	afterCheckoutMove             func()
	afterPublishedAuthorization   func()
	afterRegistrationLockAcquired func()
	afterRepair                   func()
	beforeStagedWorktreeOpen      func()
	afterStagedAdd                func() error
	beforeRepair                  func() error
}

func (publication *createdWorktreePublication) close() {
	if publication == nil {
		return
	}
	if publication.worktreeDirectory != nil {
		_ = publication.worktreeDirectory.Close()
	}
	if publication.ownerDirectory != nil {
		_ = publication.ownerDirectory.Close()
	}
}

// canonicalRepository owns the root and common Git directory descriptors for
// one canonical clone through planning, staging, repair, and rollback. Paths
// remain diagnostics and result values only; every mutating Git handoff gets
// both retained descriptors.
type canonicalRepository struct {
	path            string
	root            *os.File
	common          *os.File
	afterValidation func()
}

func (canonical *canonicalRepository) close() {
	if canonical == nil {
		return
	}
	if canonical.common != nil {
		_ = canonical.common.Close()
	}
	if canonical.root != nil {
		_ = canonical.root.Close()
	}
}

func (canonical *canonicalRepository) validate() error {
	if canonical == nil || canonical.root == nil || canonical.common == nil {
		return fmt.Errorf("canonical repository descriptors are unavailable")
	}
	if !directoryStillMatches(canonical.path, canonical.root) {
		return fmt.Errorf("canonical repository path changed while preparing worktree: %s", canonical.path)
	}
	if !directoryEntryStillMatches(canonical.root, ".git", canonical.common) {
		return fmt.Errorf("canonical Git directory changed while preparing worktree: %s", canonical.path)
	}
	return nil
}

func (canonical *canonicalRepository) authorizeForGit() error {
	if err := canonical.validate(); err != nil {
		return err
	}
	if canonical.afterValidation != nil {
		canonical.afterValidation()
	}
	return nil
}

func openCanonicalRepository(path string) (*canonicalRepository, error) {
	root, err := openAbsoluteDirectoryNoFollow(path, false)
	if err != nil {
		return nil, err
	}
	return openCanonicalRepositoryFromOwnedRoot(path, root, "wb-canonical-git-directory")
}

// openCanonicalRepositoryFromOwnedRoot takes ownership of root, including on
// failure. On success the returned canonical repository owns root and common.
func openCanonicalRepositoryFromOwnedRoot(path string, root *os.File, gitDirectoryName string) (*canonicalRepository, error) {
	gitFD, err := unix.Openat(int(root.Fd()), ".git", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("open canonical Git directory without following links: %w", err)
	}
	common := os.NewFile(uintptr(gitFD), gitDirectoryName)
	canonical := &canonicalRepository{path: path, root: root, common: common}
	if err := canonical.validate(); err != nil {
		canonical.close()
		return nil, err
	}
	return canonical, nil
}

// preparedOperationRoot keeps the operation directory descriptor alive from
// hierarchy creation through locking and worktree publication. Its Path is
// only the user-facing/result spelling; filesystem mutation uses Directory.
type preparedOperationRoot struct {
	Path      string
	Home      *os.File
	Worktrees *os.File
	Directory *os.File
}

func (operation preparedOperationRoot) close() {
	if operation.Directory != nil {
		_ = operation.Directory.Close()
	}
	if operation.Worktrees != nil {
		_ = operation.Worktrees.Close()
	}
	if operation.Home != nil {
		_ = operation.Home.Close()
	}
}

// Create verifies each canonical clone, fetches its requested origin base
// without changing any local branch, then creates (or explicitly resumes) the
// corresponding isolated worktree.
//
// Synchronization happens before any branch is created. This is deliberate:
// every new feature branch must be based on a verified latest remote base. The
// canonical checkout is only a Git capability: WB never switches it to the
// base, fast-forwards a local branch, or changes its index or working tree as
// a side effect of creation. This remains safe when an already-unsafe
// canonical checkout is dirty or off-base: creation starts from an exact
// invocation-private fetched ref, not from that checkout's local state.
func Create(ctx context.Context, repositories []string, options CreateOptions) ([]CreateResult, error) {
	normalized, err := normalizeCreateOptions(options)
	if err != nil {
		return nil, err
	}
	ports := normalized.ports.withDefaults()
	if normalized.SessionRequired && normalized.restore == nil {
		if _, ok := RegisteredIdentity(); !ok {
			return nil, fmt.Errorf("agent-mode worktree creation requires a live registered session; register before the first mutation with `wb session register --pid $PPID --runtime <harness> --model <model>`, or select explicit manual mode")
		}
	}
	repositories, err = ValidateRepositories(repositories)
	if err != nil {
		return nil, err
	}
	if err := ports.gitCapability(); err != nil {
		return nil, err
	}
	resolution, err := ports.resolveHome(normalized.ProjectsRoot)
	if err != nil {
		return nil, err
	}
	// Carry the real root into every secure Git handoff below, so the helper
	// that builds the sandbox authorizes the hook runtime directory the
	// installed hook actually writes to.
	ctx = withProjectsRoot(ctx, resolution.Root)
	home := resolution.Write.Home
	// Snapshot the machine-local store policy before any destination is
	// prepared. A configured store root is resolved here, so a later rename or
	// symlink swap of that ancestor is reported as a placement change instead
	// of being silently adopted by today's create.
	storePolicy, err := ports.storePolicy(resolution.Root)
	if err != nil {
		return nil, err
	}
	// Declare and preflight the whole writable set before the first mutation. A
	// sandboxed harness typically grants write access to one workspace root and
	// nothing else, so a create whose state, store or canonical Git registration
	// lives outside it would otherwise fail with a bare "operation not
	// permitted" from whichever syscall happened to lose first — no path, no
	// role, no remedy. This must run before prepareOperationRoot below, which
	// creates the task hierarchy and reserves the Work Log: a refusal that
	// leaves durable state behind is not a preflight.
	//
	// A resume never creates a store root: it adopts a checkout that already
	// exists, so demanding write permission for the store would refuse a resume
	// on a machine where nothing was going to be written there. State and the
	// canonical Git registration are still required, because a resume can
	// publish a recovered claim and always reads the clone.
	// The central store requirement is declared only when the selected mode has
	// a central store root. Repository-local mode keeps each checkout inside its
	// own canonical clone, so its store root is per repository
	// (<canonical>/.worktrees) and is declared alongside that clone's Git
	// registration. Both directories are created by mkdirat on the clone, which
	// needs the clone itself writable; declaring only .git would report the
	// denial later, as a bare errno, with the task hierarchy already on disk.
	//
	// The canonical paths are read-only derivations, so resolving them here
	// costs nothing the loop below would not have done anyway.
	canonicalPaths, requirements, err := ports.writableRequirements(
		normalized.ProjectsRoot, home, repositories, storePolicy, normalized.Resume && normalized.restore == nil,
	)
	if err != nil {
		return nil, err
	}
	if normalized.restore != nil {
		results, err := inspectRestoreCheckout(ctx, ports, storePolicy, home, canonicalPaths[0], repositories[0], normalized)
		if err != nil || len(results) != 0 {
			return results, err
		}
		if _, ok := RegisteredIdentity(); !ok {
			return nil, fmt.Errorf("restoring a new checkout requires a live registered WB session")
		}
	}
	if err := ports.checkWritable(resolution.Root, requirements, normalized.writableProbe); err != nil {
		return nil, err
	}
	workLogPrepared := false
	// prepareWorkLogOptions only validates and snapshots the caller's exact
	// prompt bytes into memory; it never touches WB_HOME. That keeps the
	// fail-fast behavior below (a bad or missing prompt is refused before WB
	// creates even the task hierarchy) without letting a losing concurrent
	// create durably reserve anything it will never use.
	prepareWorkLogOptions := func() error {
		// A coordinated create is one Run claiming several repositories. Generate
		// its local fallback ID once, not once per claim, so recovery preserves
		// cardinality across the complete invocation.
		if strings.TrimSpace(normalized.WorkLog.RunID) == "" {
			normalized.WorkLog.RunID = "wb-" + time.Now().UTC().Format("20060102T150405.000000000Z")
		}
		prepared, prepareErr := ports.prepareLog(normalized.ProjectsRoot, normalized.Operation, normalized.WorkLog)
		if prepareErr != nil {
			return prepareErr
		}
		normalized.WorkLog = prepared
		return nil
	}
	// reserveWorkLog performs the durable reservation: creating the Work Log
	// run directory and archiving the immutable prompt under WB_HOME. This
	// must not run until this invocation holds the exclusive per-task
	// operation lock below — otherwise every loser of a concurrent create
	// stampede for the same new task slug durably archives a prompt it will
	// never claim, leaking an orphaned Work Log run per loser with every
	// retry (see #169).
	reserveWorkLog := func() error {
		if reserveErr := ports.reserveLog(home, normalized.Operation, normalized.WorkLog); reserveErr != nil {
			return reserveErr
		}
		workLogPrepared = true
		return nil
	}
	// New work still validates and snapshots its prompt before WB creates even
	// the task hierarchy, so a bad --original-prompt-file is refused without
	// mutating anything. Resume first opens the already-existing task under
	// its lock so the active claim, rather than today's naming policy, can
	// select identity.
	if !normalized.Resume {
		if err := prepareWorkLogOptions(); err != nil {
			return nil, err
		}
	}
	operation, err := ports.prepareOperation(home, normalized.Operation, normalized.beforeHomeDirectoryOpen)
	if err != nil {
		return nil, err
	}
	defer operation.close()
	lock, err := ports.acquireLock(operation.Directory, normalized.Operation)
	if err != nil {
		// Name the contended task and the exact remedy: this is the losing side
		// of a concurrent create stampede for the same task slug (#169), not a
		// generic "something else is running" condition, so the caller can tell
		// the two apart and retry rather than treat it as fatal corruption.
		if errors.Is(err, errOperationLockHeld) {
			return nil, fmt.Errorf("claim already held by a concurrent create for task %q; retry once it finishes", normalized.Operation)
		}
		return nil, err
	}
	defer func() { _ = lock.release() }()
	// Only the invocation that won the exclusive task lock above may durably
	// reserve its Work Log run; every loser returned before reaching here.
	if !normalized.Resume {
		if err := reserveWorkLog(); err != nil {
			return nil, err
		}
	}
	if normalized.afterOperationRootPrepared != nil {
		normalized.afterOperationRootPrepared()
	}

	plans := make([]createPlan, 0, len(repositories))
	defer func() {
		for index := range plans {
			plans[index].canonical.close()
		}
	}()
	for index, repository := range repositories {
		canonical := canonicalPaths[index]
		canonicalHandle, err := ports.openCanonical(canonical)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("canonical clone is missing for %s at %s; clone it with `wb sync` first", repository, canonical)
			}
			return nil, err
		}
		canonicalHandle.afterValidation = normalized.afterCanonicalGitAuthorization
		// The snapshotted user-only store policy predicts the path before any
		// policy that needs the fetched base is consulted.
		// configuredWorktreePlacement below re-reads it and refuses a
		// repository-tracked attempt to move it, and reports a configuration or
		// filesystem change made since the snapshot.
		userPlacement, placementErr := ports.userPlacement(ctx, storePolicy, resolution.Root, canonical)
		if placementErr != nil {
			canonicalHandle.close()
			return nil, placementErr
		}
		worktree, pathErr := ports.worktreePath(userPlacement, normalized.Operation, repository)
		if pathErr != nil {
			canonicalHandle.close()
			return nil, pathErr
		}
		// A task survives placement changes by its claim, not by whatever root
		// today's configuration predicts. This runs for both create and resume:
		// without it a non-resume create after a config flip could duplicate an
		// already-active task/branch in the same canonical repository.
		locate := ports.locateResumable
		if normalized.restore != nil {
			locate = locateRestoreCheckout
		}
		resumedPath, resumeErr := locate(ctx, canonicalHandle, home, normalized.Operation, repository, worktree)
		if resumeErr != nil {
			canonicalHandle.close()
			return nil, resumeErr
		}
		if resumedPath != "" {
			worktree = resumedPath
		}
		exists, existsErr := ports.directoryExists(worktree)
		if existsErr != nil {
			canonicalHandle.close()
			return nil, existsErr
		}
		plan := createPlan{canonical: canonicalHandle, userPlacement: userPlacement, result: CreateResult{
			Repository: repository, CanonicalDir: canonical, WorktreeDir: worktree,
			Base: normalized.Base,
		}}
		if normalized.restore != nil {
			normalized.restore.path = worktree
			if exists {
				defer canonicalHandle.close()
				return checkExistingRestore(ctx, plan, normalized, ports)
			}
		}
		if exists {
			if !normalized.Resume {
				canonicalHandle.close()
				return nil, fmt.Errorf("worktree already exists: %s (use --resume or choose another operation)", worktree)
			}
			branch, branchErr := ports.registeredBranch(ctx, canonicalHandle, worktree)
			if branchErr != nil {
				canonicalHandle.close()
				return nil, branchErr
			}
			if normalized.BranchChosen && normalized.Branch != branch {
				canonicalHandle.close()
				return nil, fmt.Errorf("cannot resume %s on exact branch %q; active worktree owns %q", worktree, normalized.Branch, branch)
			}
			plan.result.Branch = branch
			claim, _, claimPath, claimErr := ports.activeClaim(home, worktree)
			switch {
			case claimErr == nil:
				if claim.Task != normalized.Operation || claim.Branch != branch || !claimMatchesRepository(home, worktree, repository, claim) {
					canonicalHandle.close()
					return nil, fmt.Errorf("cannot resume %s: active work-log claim identity does not match task/repository/branch", worktree)
				}
				if err := ports.validateResume(home, normalized.WorkLog, claim); err != nil {
					canonicalHandle.close()
					return nil, err
				}
				plan.resumeClaim = &claim
				plan.result.Base, plan.result.BaseSHA = claim.Base, claim.BaseSHA
				plan.result.WorkLogPath = claimPath
			case errors.Is(claimErr, errWorkLogProjectionNotFound):
				// A legacy checkout has no claim to overwrite. Recover its exact
				// registered branch now; one new claim is published only after the
				// normal prompt preflight below.
				plan.needsWorkLog = true
			default:
				canonicalHandle.close()
				return nil, fmt.Errorf("recover active work-log claim for %s: %w", worktree, claimErr)
			}
			if err := ports.validateExisting(ctx, canonicalHandle, worktree, branch); err != nil {
				canonicalHandle.close()
				return nil, err
			}
			plan.resumed = true
			plan.result.Action = "resumed"
		} else {
			plan.needsWorkLog = true
			plan.result.Action = "created"
		}
		plans = append(plans, plan)
	}

	workLogs := summarizeCreatePlanWorkLogs(plans)
	if workLogs.needsWorkLog && !workLogPrepared && normalized.restore == nil {
		if workLogs.existingRunClaim != nil {
			if workLogs.existingRunsDiffer {
				return nil, fmt.Errorf("cannot extend one coordinated resume across different active Work Log runs; resume the existing worktrees separately or perform an audited handoff")
			}
			normalized.WorkLog, err = ports.extendLog(home, normalized.WorkLog, *workLogs.existingRunClaim)
			if err != nil {
				return nil, err
			}
			if err := ports.reserveLog(home, normalized.Operation, normalized.WorkLog); err != nil {
				return nil, err
			}
			workLogPrepared = true
		} else if err := prepareWorkLogOptions(); err != nil {
			return nil, err
		} else if err := reserveWorkLog(); err != nil {
			return nil, err
		}
	}

	// Only worktrees that do not already have an authoritative active claim
	// consult the current remote base or branch naming policy. This keeps policy
	// drift from stranding an existing task while preserving fresh-base creation.
	for index := range plans {
		plan := &plans[index]
		if plan.resumed && plan.resumeClaim != nil {
			continue
		}
		baseRevision, syncErr := ports.synchronize(ctx, plan.canonical, plan.result.Repository, normalized.Base)
		if syncErr != nil {
			return nil, syncErr
		}
		plan.baseRevision = baseRevision
		if plan.resumed {
			mergeBase, mergeErr := recoverLegacyWorktreeBase(plan.result.Repository, plan.result.Branch, baseRevision, func(args ...string) (string, error) {
				return ports.git(ctx, plan.canonical, args...)
			})
			if mergeErr != nil {
				return nil, mergeErr
			}
			plan.result.BaseSHA = mergeBase
			continue
		}
		placement, placementErr := ports.configuredPlacement(ctx, resolution.Root, plan.canonical, baseRevision)
		if placementErr != nil {
			return nil, placementErr
		}
		if placement.Local != plan.userPlacement.RepositoryLocal ||
			(!placement.Local && filepath.Clean(placement.Root) != filepath.Clean(plan.userPlacement.Root)) ||
			placement.Relative != plan.userPlacement.relative {
			return nil, fmt.Errorf("worktree placement changed while creating %s; retry so every task path is planned from one policy snapshot", plan.result.Repository)
		}
		plan.placement = placement
		branch := normalized.Branch
		if normalized.restore == nil || branch == "" {
			var branchErr error
			branch, branchErr = ports.deriveBranch(ctx, branchNamingOptions{
				Task: normalized.Operation, ExactBranch: normalized.Branch, ExactBranchChosen: normalized.BranchChosen,
				CLIPrefix: normalized.BranchPrefix, CLIPrefixChosen: normalized.BranchPrefixChosen,
				Canonical: plan.canonical, BaseRevision: baseRevision, Base: normalized.Base,
			})
			if branchErr != nil {
				return nil, branchErr
			}
		}
		plan.result.Branch, plan.result.BaseSHA = branch, baseRevision
		plan.branchExists, err = ports.branchExists(ctx, plan.canonical, branch)
		if err != nil {
			return nil, err
		}
		if plan.branchExists && !normalized.Resume {
			return nil, fmt.Errorf("branch %q already exists in %s (use --resume or choose --branch)", branch, plan.result.Repository)
		}
		if plan.branchExists {
			if pin := normalized.restore; pin != nil {
				if err := checkRestoreBranch(ctx, ports, plan.canonical, branch, "", pin.sha); err != nil {
					return nil, err
				}
				continue
			}
			if occupied, path, branchErr := ports.branchWorktree(ctx, plan.canonical, branch); branchErr != nil {
				return nil, branchErr
			} else if occupied && (!normalized.Resume || !plan.placement.Local || !isTaskBoundLocalStageCheckout(path, normalized.Operation)) {
				return nil, fmt.Errorf("branch %q is already checked out at %s", branch, path)
			}
		}
	}

	if pin := normalized.restore; pin != nil {
		plan := &plans[0]
		run := func(ctx context.Context, args ...string) (string, error) {
			return ports.git(ctx, plan.canonical, args...)
		}
		if err := prepareRestoreCommit(ctx, run, *pin); err != nil {
			return nil, err
		}
		// Record an ancestor of the restored commit for the existing Work Log
		// proof. The verified origin branch still selects lifecycle policy.
		plan.result.BaseSHA, err = run(ctx, "merge-base", plan.baseRevision, pin.sha)
		if err != nil {
			return nil, fmt.Errorf("find Work Log base for %s: %w", plan.result.Repository, err)
		}
		if err := prepareWorkLogOptions(); err != nil {
			return nil, err
		}
		if pin.beforeCreate != nil {
			if err := pin.beforeCreate(resolution.Root, repositories); err != nil {
				return nil, err
			}
		}
		if err := reserveWorkLog(); err != nil {
			return nil, err
		}
		plan.result.Action = "restored"
	}

	var sharedOperation *preparedOperationRoot
	for index := range plans {
		plan := &plans[index]
		if plan.resumed {
			continue
		}
		if plan.placement.Local {
			root, directory, rootErr := ports.prepareLocalRoot(ctx, plan.canonical, plan.baseRevision)
			if rootErr != nil {
				return nil, rootErr
			}
			plan.localRoot, plan.localRootDir = root, directory
			defer func() { _ = directory.Close() }()
			continue
		}
		if sharedOperation != nil {
			continue
		}
		if filepath.Clean(plan.placement.Root) == filepath.Join(home, "worktrees") {
			sharedOperation = &operation
			continue
		}
		prepared, prepareErr := ports.prepareSharedRoot(plan.placement.Root, normalized.Operation)
		if prepareErr != nil {
			return nil, prepareErr
		}
		sharedOperation = &prepared
	}
	if sharedOperation != nil && sharedOperation != &operation {
		defer sharedOperation.close()
	}
	for index := range plans {
		plan := &plans[index]
		if !normalized.Resume || normalized.restore != nil || plan.resumed || !plan.placement.Local {
			continue
		}
		recovered, recoverErr := ports.recoverLocalStage(ctx, plan.canonical, plan.localRoot, normalized.Operation, plan.result.Branch)
		if recoverErr != nil {
			return nil, recoverErr
		}
		if recovered {
			plan.recoveredStage = true
			plan.result.Action = "recovered"
		}
	}

	attempts, err := ports.publish(ctx, home, normalized, operation, sharedOperation, plans, createPublicationPorts{})
	defer func() {
		for index := range attempts {
			attempts[index].publication.close()
		}
	}()
	if err != nil {
		return nil, err
	}
	// Resuming an existing checkout is a new process/session attachment even
	// though its immutable claim remains authoritative. Preserve every owner
	// rather than overwriting the creator identity in the claim or manifest.
	for index := range plans {
		plan := &plans[index]
		if !plan.resumed || plan.resumeClaim == nil {
			continue
		}
		effort, agent, model := resumedCreateOwner(normalized.WorkLog, *plan.resumeClaim)
		if _, err := ports.recordOwner(plan.result.WorktreeDir, effort, agent, model, CurrentIdentity().PID); err != nil {
			return nil, fmt.Errorf("record resumed worktree owner for %s: %w", plan.result.Repository, err)
		}
	}
	results := make([]CreateResult, len(plans))
	for index := range plans {
		results[index] = plans[index].result
	}
	return results, nil
}

// ValidateRepositories rejects unsafe and duplicate repository coordinates
// before callers mutate canonical clones, hooks, or WB home. It also returns a
// sorted copy so every later phase has deterministic order.
func ValidateRepositories(repositories []string) ([]string, error) {
	if len(repositories) == 0 {
		return nil, fmt.Errorf("at least one owner/repository is required")
	}
	normalized := append([]string(nil), repositories...)
	for _, repository := range normalized {
		if _, _, err := splitRepository(repository); err != nil {
			return nil, err
		}
	}
	sort.Strings(normalized)
	for index := 1; index < len(normalized); index++ {
		if normalized[index] == normalized[index-1] {
			return nil, fmt.Errorf("repository %q was supplied more than once", normalized[index])
		}
	}
	identities := make(map[string]string, len(normalized))
	for _, repository := range normalized {
		identity := strings.ToLower(repository) // validated slugs are ASCII.
		if original, exists := identities[identity]; exists {
			return nil, fmt.Errorf("repository %q duplicates case-insensitive identity %q", repository, original)
		}
		identities[identity] = repository
	}
	return normalized, nil
}

// isRemoteStoreClone reports whether root is the configured remote-store
// clone, comparing physical paths so a symlinked projects root still matches.
func isRemoteStoreClone(root, remoteStoreClone string) bool {
	if remoteStoreClone == "" {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(remoteStoreClone); err == nil {
		remoteStoreClone = resolved
	}
	return filepath.Clean(root) == filepath.Clean(remoteStoreClone)
}

// Guard verifies that path is either a clean canonical checkout (on any named
// branch) or a non-base linked worktree in WB's central worktree hierarchy.
func Guard(ctx context.Context, path string, options GuardOptions) (GuardResult, error) {
	projectsRoot, err := absoluteProjectsRoot(options.ProjectsRoot)
	if err != nil {
		return GuardResult{}, err
	}
	base := strings.TrimSpace(options.Base)
	root, err := git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil {
		return GuardResult{}, err
	}
	root = filepath.Clean(root)
	if base == "" {
		base = guardDefaultBase(ctx, root)
	}
	if err := branchValidationError(ctx, "base branch", base); err != nil {
		return GuardResult{}, err
	}
	gitDir, commonDir, err := gitDirectories(ctx, root)
	if err != nil {
		return GuardResult{}, err
	}
	branch, err := git(ctx, root, "branch", "--show-current")
	if err != nil {
		return GuardResult{}, err
	}
	if gitDir == commonDir {
		if branch == "" {
			return GuardResult{}, fmt.Errorf(
				"detached HEAD is not allowed for development at %s: a commit made here is reachable from no branch, so `git push` can report \"Everything up-to-date\" while the work is orphaned. Check out the branch first",
				root,
			)
		}
		result := GuardResult{Path: root, Branch: branch, Kind: "canonical"}
		result.CanonicalDir = root
		if _, _, _, err := canonicalCoordinates(projectsRoot, root); err != nil {
			return GuardResult{}, err
		}
		// The branch a canonical clone has checked out is not a policy
		// concern (sneat-dev/wb#824): another agent or a person may have a
		// different branch checked out, and nothing WB does (landing, cleanup,
		// worktree creation) needs the clone on the base branch. What the
		// guard protects here is data: uncommitted work, below.
		if isRemoteStoreClone(root, options.RemoteStoreClone) {
			result.RemoteStore = true
			return result, nil
		}
		clean, err := cleanWorktree(ctx, root)
		if err != nil {
			return GuardResult{}, err
		}
		if !clean {
			return GuardResult{}, fmt.Errorf(
				"canonical clone %s has local changes; canonical clones must remain clean. `wb worktree create` can still create a fresh remote-base checkout without changing this branch, index, or working tree",
				root,
			)
		}
		// Freshness compares the checked-out HEAD with origin/<base>, which is
		// only meaningful when HEAD is the base branch; on another branch it
		// would warn "diverged" about a state that is normal.
		if options.CheckFreshness && branch == base {
			result.Freshness = inspectCanonicalFreshness(ctx, root, base)
		}
		return result, nil
	}

	resolution, err := wbhome.Resolve(projectsRoot)
	if err != nil {
		return GuardResult{}, err
	}
	ctx = withProjectsRoot(ctx, resolution.Root)
	resolution.Read, err = appendConfiguredSharedWorktreesLayout(resolution.Read)
	if err != nil {
		return GuardResult{}, err
	}
	external := false
	location, local := locateCanonicalLocalWorktree(projectsRoot, root, commonDir)
	if !local {
		location, err = locateManagedWorktree(ctx, projectsRoot, root, resolution.Read)
	}
	if !local && err != nil {
		// A worktree `wb worktree adopt` registered was never relocated under
		// a WB worktrees root, so the path-shaped resolution above can never
		// succeed for it — that is adoption's whole point. Its task lives in
		// its own Work Log claim instead, corroborated against live Git
		// exactly as cleanup/abort already trust it (see locateAdoptedWorktree
		// and activeWorkLogClaim's own corroboration). Only a worktree with a
		// real active claim is admitted this way; anything else keeps the
		// original path-shaped refusal below, unweakened.
		if adopted, adoptedErr := locateGuardedAdoptedWorktree(ctx, projectsRoot, resolution.Write, root); adoptedErr == nil {
			location, external = adopted, true
		} else {
			return GuardResult{}, err
		}
	}
	result := GuardResult{
		Path: root, Branch: branch, WorktreesRoot: location.Layout.WorktreesRoot,
		Kind: "linked", External: external,
	}
	canonical := location.canonicalPath(projectsRoot)
	result.CanonicalDir = canonical
	expectedCommon := filepath.Join(canonical, ".git")
	resolvedExpected, err := filepath.EvalSymlinks(expectedCommon)
	if err == nil {
		expectedCommon = resolvedExpected
	}
	if filepath.Clean(commonDir) != filepath.Clean(expectedCommon) {
		return GuardResult{}, fmt.Errorf(
			"linked worktree %s is stored under %s but belongs to a different canonical clone (%s)",
			root, location.Layout.WorktreesRoot, commonDir,
		)
	}
	if err := corroborateRecordedRepositoryTransfer(resolution, root); err != nil {
		return GuardResult{}, err
	}
	if branch == "" {
		operation := transientHistoryOperation(ctx, root, gitDir)
		if operation == "" {
			return GuardResult{}, fmt.Errorf(
				"detached HEAD is not allowed for development at %s: a commit made here is reachable from no branch, so `git push` can report \"Everything up-to-date\" while the work is orphaned. Check out the branch first",
				root,
			)
		}
		result.Transient = true
		result.TransientOperation = operation
		return result, nil
	}
	if branch == base {
		return GuardResult{}, fmt.Errorf("linked worktree %s is on protected base branch %q; use a feature branch", root, base)
	}
	if options.Admission != "" && options.Admission != AdmissionOff {
		admission := CheckAdmission(root, options.Admission)
		result.Admission = &admission
		if !admission.Admitted {
			return GuardResult{}, fmt.Errorf("%s\n  %s", admission.Reason, admission.Remedy)
		}
	}
	// Publication is checked last and only on request: it is the one part of
	// guard that needs the network, and a commit or push hook must never
	// depend on reaching origin. The caller that asks for it is verifying a
	// push that has already happened.
	if options.CheckPublication {
		result.Publication = inspectPublication(ctx, root, branch)
	}
	return result, nil
}

// guardDefaultBase follows origin's advertised default when it is available.
// Hooks call Guard without a user supplied base, so assuming main would reject
// an otherwise clean canonical clone whose authoritative default is master.
func guardDefaultBase(ctx context.Context, root string) string {
	value, err := git(ctx, root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		return "main"
	}
	branch := strings.TrimPrefix(strings.TrimSpace(value), "origin/")
	if branch == "" {
		return "main"
	}
	return branch
}

// locateResumableWorktree reads the canonical Git registration rather than
// today's placement policy. A user may switch between local and any explicit
// shared root while a task is active; its active WB_HOME claim remains the
// durable authority for resume.
func locateResumableWorktree(ctx context.Context, canonical *canonicalRepository, home, task, repository, predicted string) (string, error) {
	return locateResumableWorktreeWithClaim(ctx, canonical, home, task, repository, predicted, activeWorkLogClaim)
}

func locateResumableWorktreeWithClaim(ctx context.Context, canonical *canonicalRepository, home, task, repository, predicted string, readClaim func(string, string) (workLogClaim, workLogProjection, string, error)) (string, error) {
	registered, err := gitCanonical(ctx, canonical, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("list registered worktrees for resume: %w", err)
	}
	candidates := map[string]bool{filepath.Clean(predicted): true}
	for _, path := range worktreePathsFromPorcelain(registered) {
		if !filepath.IsAbs(path) || filepath.Clean(path) == canonical.path {
			continue
		}
		candidates[filepath.Clean(path)] = true
	}
	matched := ""
	for path := range candidates {
		exists, existsErr := directoryExistsNoFollow(path)
		if existsErr != nil {
			return "", existsErr
		}
		if !exists {
			continue
		}
		claim, _, _, claimErr := readClaim(home, path)
		if claimErr == nil {
			if claim.Task != task || !claimMatchesRepository(home, path, repository, claim) {
				continue
			}
			if matched != "" && matched != path {
				return "", fmt.Errorf("cannot resume task %q in %s: active work-log claims select more than one worktree (%s and %s)", task, repository, matched, path)
			}
			matched = path
			continue
		}
		if errors.Is(claimErr, errWorkLogProjectionNotFound) && path == filepath.Clean(predicted) {
			matched = path // legacy checkout under the predicted historical path.
			continue
		}
		if !errors.Is(claimErr, errWorkLogProjectionNotFound) && likelyTaskWorktreePath(path, predicted, task) {
			return "", fmt.Errorf("read active work-log claim for registered worktree %s: %w", path, claimErr)
		}
	}
	return matched, nil
}

// likelyTaskWorktreePath limits malformed-claim errors to the requested task.
// Git may retain unrelated legacy worktrees indefinitely; a named resume must
// not be blocked by corruption in one of those unrelated checkouts.
func likelyTaskWorktreePath(path, predicted, task string) bool {
	if filepath.Clean(path) == filepath.Clean(predicted) {
		return true
	}
	parent := filepath.Dir(path)
	if filepath.Base(parent) == ".worktrees" && filepath.Base(path) == task {
		return true
	}
	// <store>/<task>/<owner>/<repository> and the central-store
	// <store>/<task>/<host>/<owner>/<repository>.
	if filepath.Base(filepath.Dir(parent)) == task {
		return true
	}
	return filepath.Base(filepath.Dir(filepath.Dir(parent))) == task
}

// locateCanonicalLocalWorktree recognizes the default one-repository layout
// <canonical>/.worktrees/<task>. Git's common directory is the authority for
// the canonical path; merely resembling this pathname is insufficient.
func locateCanonicalLocalWorktree(projectsRoot, root, commonDir string) (managedWorktreeLocation, bool) {
	canonical := filepath.Dir(commonDir)
	host, owner, repository, err := canonicalCoordinates(projectsRoot, canonical)
	if err != nil {
		return managedWorktreeLocation{}, false
	}
	worktreesRoot := filepath.Join(canonical, ".worktrees")
	relative, err := filepath.Rel(worktreesRoot, root)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return managedWorktreeLocation{}, false
	}
	parts := strings.Split(filepath.ToSlash(relative), "/")
	if len(parts) != 1 || !validSafeSegment(parts[0]) {
		return managedWorktreeLocation{}, false
	}
	return managedWorktreeLocation{
		Layout: wbhome.Layout{WorktreesRoot: worktreesRoot, Local: true}, Task: parts[0],
		Host: host, StoreHost: host, Owner: owner, Repository: repository, Worktree: root,
	}, true
}

// A repository transfer moves the canonical clone but preserves central linked
// paths. Only the original managed geometry and completed private evidence may
// explain the resulting path/canonical mismatch; an edited origin alone cannot.
func claimMatchesRepository(home, path, repository string, claim workLogClaim) bool {
	if claim.Repository == repository {
		return true
	}
	resolved, err := latestRelocationResolution(home, claim, path)
	return err == nil && resolved.receipt != nil && resolved.repository == repository
}

func corroboratedPreservedRepositoryTransfer(projectsRoot, root, task, repository string) bool {
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return false
	}
	claim, _, _, err := activeWorkLogClaimReadOnly(home, root)
	if err != nil || claim.Task != task || filepath.Clean(claim.Worktree) != filepath.Clean(root) {
		return false
	}
	if _, err := claimedSharedWorktreeLayout(root, claim); err != nil {
		return false
	}
	resolved, err := latestRelocationResolution(home, claim, root)
	return err == nil && resolved.receipt != nil && resolved.repository == repository && resolved.repository != claim.Repository
}

func locateManagedWorktree(
	ctx context.Context,
	projectsRoot, root string,
	layouts []wbhome.Layout,
) (managedWorktreeLocation, error) {
	for _, layout := range layouts {
		relative, err := filepath.Rel(layout.WorktreesRoot, root)
		if err != nil || relative == "." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || relative == ".." {
			continue
		}
		parts := strings.Split(filepath.ToSlash(relative), "/")
		location := managedWorktreeLocation{Layout: layout, Worktree: root}
		switch len(parts) {
		case 1:
			if !layout.Local || !validSafeSegment(parts[0]) {
				continue
			}
			host, storeHost, owner, repository, coordinatesErr := managedWorktreeCanonicalCoordinates(ctx, projectsRoot, root)
			if coordinatesErr != nil {
				return managedWorktreeLocation{}, coordinatesErr
			}
			location.Task = parts[0]
			return location.setCanonicalIdentity(host, storeHost, owner, repository), nil
		case 4:
			// Central store: <task>/<host>/<org>/<repository>.
			if !validSafeSegment(parts[0]) || !repopath.IsForgeHost(parts[1]) ||
				!validSafeSegment(parts[2]) || !validRepositorySegment(parts[3]) {
				return managedWorktreeLocation{}, invalidManagedWorktreePath(root, layout.WorktreesRoot)
			}
			host, storeHost, owner, repository, coordinatesErr := managedWorktreeCanonicalCoordinates(ctx, projectsRoot, root)
			if coordinatesErr != nil {
				return managedWorktreeLocation{}, coordinatesErr
			}
			if !strings.EqualFold(storeHost, parts[1]) {
				return managedWorktreeLocation{}, fmt.Errorf("worktree %s has path host %q but canonical clone address host %q", root, parts[1], storeHost)
			}
			transferred := (owner != parts[2] || repository != parts[3]) && corroboratedPreservedRepositoryTransfer(projectsRoot, root, parts[0], owner+"/"+repository)
			if owner != parts[2] && !transferred {
				return managedWorktreeLocation{}, fmt.Errorf("worktree %s has path owner %q but canonical clone owner %q", root, parts[2], owner)
			}
			if !strings.HasPrefix(parts[3], ".") && repository != parts[3] && !transferred {
				return managedWorktreeLocation{}, &RepositoryRenameMismatchError{
					Worktree: root, Owner: owner, PathRepository: parts[3], CanonicalRepository: repository,
				}
			}
			location.Task = parts[0]
			return location.setCanonicalIdentity(host, storeHost, owner, repository), nil
		case 3:
			staging := isWorktreeStagingDirectory(parts[1])
			if !validSafeSegment(parts[0]) || (!validSafeSegment(parts[1]) && !staging) {
				return managedWorktreeLocation{}, invalidManagedWorktreePath(root, layout.WorktreesRoot)
			}
			host, storeHost, owner, repository, coordinatesErr := managedWorktreeCanonicalCoordinates(ctx, projectsRoot, root)
			transferred := coordinatesErr == nil && !staging && (owner != parts[1] || repository != parts[2]) && corroboratedPreservedRepositoryTransfer(projectsRoot, root, parts[0], owner+"/"+repository)
			if coordinatesErr != nil || (!staging && owner != parts[1] && !transferred) {
				return managedWorktreeLocation{}, fmt.Errorf("worktree %s has path owner %q but canonical clone owner %q", root, parts[1], owner)
			}
			if staging {
				location.Task = parts[0]
				return location.setCanonicalIdentity(host, storeHost, owner, repository), nil
			}
			// A regular repository path must agree with its canonical clone. A
			// dot-prefixed registered directory is a supported hidden alias; its
			// canonical identity remains authoritative.
			if !validRepositorySegment(parts[2]) {
				return managedWorktreeLocation{}, invalidManagedWorktreePath(root, layout.WorktreesRoot)
			}
			// A dot-prefixed Git root may be a registered hidden alias for an
			// ordinary canonical repository. When it is the canonical repository
			// name itself (for example acme/.github), the identities naturally
			// agree. Ordinary names must always match exactly.
			if !strings.HasPrefix(parts[2], ".") && repository != parts[2] && !transferred {
				return managedWorktreeLocation{}, &RepositoryRenameMismatchError{
					Worktree: root, Owner: owner, PathRepository: parts[2], CanonicalRepository: repository,
				}
			}
			location.Task = parts[0]
			return location.setCanonicalIdentity(host, storeHost, owner, repository), nil
		case 2:
			if !validSafeSegment(parts[0]) || !validRepositorySegment(parts[1]) {
				return managedWorktreeLocation{}, invalidManagedWorktreePath(root, layout.WorktreesRoot)
			}
			host, storeHost, owner, repository, coordinatesErr := managedWorktreeCanonicalCoordinates(ctx, projectsRoot, root)
			if coordinatesErr != nil || (!strings.HasPrefix(parts[1], ".") && repository != parts[1]) {
				return managedWorktreeLocation{}, fmt.Errorf("legacy direct worktree %s has path repository %q but canonical clone identity %s/%s", root, parts[1], owner, repository)
			}
			location.Task = parts[0]
			return location.setCanonicalIdentity(host, storeHost, owner, repository), nil
		}
	}
	return managedWorktreeLocation{}, fmt.Errorf("linked worktree %s must be below a resolver-recognized worktrees hierarchy at <task>/<host>/<owner>/<repository>, <task>/<owner>/<repository>, or legacy <task>/<repository>; recreate it with `wb worktree create`", root)
}

// locateAdoptedWorktree resolves identity for a worktree `wb worktree adopt`
// registered without relocating it, so it sits nowhere under any WB
// worktrees root and locateManagedWorktree's path-nesting check cannot apply
// to it. Owner/repository identity is derived and verified exactly as
// locateManagedWorktree does — from the worktree's own Git plumbing, matched
// against a canonical clone actually present at <projects-root>/<owner>/
// <repository> — so an adopted worktree's identity rests on the same trust
// anchor as a nested one. Only "task" differs: there is no path segment to
// parse it from, so the caller supplies it from the WB-home registration
// directory the adoption pointer was read from.
func locateAdoptedWorktree(ctx context.Context, projectsRoot, root string, layout wbhome.Layout, task string) (managedWorktreeLocation, error) {
	if !validSafeSegment(task) {
		return managedWorktreeLocation{}, fmt.Errorf("adopted worktree %s has an invalid task identity %q", root, task)
	}
	host, storeHost, owner, repository, err := managedWorktreeCanonicalCoordinates(ctx, projectsRoot, root)
	if err != nil {
		return managedWorktreeLocation{}, fmt.Errorf("derive adopted worktree identity for %s: %w", root, err)
	}
	return managedWorktreeLocation{Layout: layout, Worktree: root, Task: task, Host: host, StoreHost: storeHost, Owner: owner, Repository: repository}, nil
}

// locateGuardedAdoptedWorktree resolves an adopted worktree's task for Guard
// the same way Cleanup/Abort already do: from its own private Work Log
// claim, corroborated against live Git (see activeWorkLogClaim), rather than
// from where it physically sits. It is tried only after locateManagedWorktree
// has already failed, so a worktree with no real claim — adopted or not —
// still gets that original, unweakened refusal; only a worktree with an
// active claim reaches here and is admitted through it. The registration a
// successful `wb worktree adopt --apply` writes always lives under the
// resolver's write layout, so that is the only layout this checks.
func locateGuardedAdoptedWorktree(ctx context.Context, projectsRoot string, writeLayout wbhome.Layout, root string) (managedWorktreeLocation, error) {
	claim, _, _, err := activeWorkLogClaim(writeLayout.Home, root)
	if err != nil {
		return managedWorktreeLocation{}, err
	}
	location, err := locateAdoptedWorktree(ctx, projectsRoot, root, writeLayout, claim.Task)
	if err != nil {
		return managedWorktreeLocation{}, err
	}
	resolved, err := latestRelocationResolution(writeLayout.Home, claim, root)
	if err != nil || resolved.repository != location.Owner+"/"+location.Repository {
		return managedWorktreeLocation{}, fmt.Errorf("active claim does not prove the current repository identity")
	}
	return location, nil
}

func isWorktreeStagingDirectory(name string) bool {
	return strings.HasPrefix(name, ".wb-stage-") && len(name) > len(".wb-stage-")
}

func isRetiredWorktreeStagingDirectory(name string) bool {
	return strings.HasPrefix(name, ".wb-retired-stage-") && len(name) > len(".wb-retired-stage-")
}

func isMatchingRetiredStageDirectory(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) || len(name) == len(prefix) {
		return false
	}
	// A generic shared-root allocator must never consume a task-bound local
	// retirement. Its task hash is the evidence that limits reuse to the exact
	// local task that created it.
	return prefix != ".wb-retired-stage-" || !strings.HasPrefix(name, ".wb-retired-stage-task-")
}

// managedWorktreeCanonicalCoordinates derives the canonical clone identity a
// linked worktree belongs to from its own Git plumbing. host is the literal
// hostname of the clone's on-disk placement, and is empty for a legacy two-level
// clone. storeHost is the hostname the central store path must carry: it is that
// same on-disk host when the clone has one, and otherwise the literal forge
// hostname named by the clone's origin remote, so a legacy clone's checkouts are
// recognized where the store places them without the clone having to move.
func managedWorktreeCanonicalCoordinates(ctx context.Context, projectsRoot, root string) (host, storeHost, owner, repository string, err error) {
	_, commonDir, directoriesErr := gitDirectories(ctx, root)
	if directoriesErr != nil {
		return "", "", "", "", fmt.Errorf("derive linked worktree identity for %s: %w", root, directoriesErr)
	}
	canonical := filepath.Dir(commonDir)
	if resolved, resolveErr := filepath.EvalSymlinks(canonical); resolveErr == nil {
		canonical = resolved
	}
	host, owner, repository, err = canonicalCoordinates(projectsRoot, canonical)
	if err != nil {
		return "", "", "", "", err
	}
	storeHost = host
	if storeHost == "" {
		storeHost = canonicalStoreHost(ctx, canonical)
	}
	return host, storeHost, owner, repository, nil
}

func invalidManagedWorktreePath(root, worktreesRoot string) error {
	return fmt.Errorf("linked worktree %s must be at %s/<task>/<host>/<owner>/<repository>, %s/<task>/<owner>/<repository>, or legacy %s/<task>/<repository>", root, worktreesRoot, worktreesRoot, worktreesRoot)
}

// RepositoryRenameMismatchError reports a managed worktree whose on-disk
// <task>/<owner>/<repository> path segment no longer names its canonical
// clone's current repository — exactly the signature a GitHub repository
// rename leaves behind on every worktree that predates it. Its Error text is
// unchanged from the plain fmt.Errorf this replaced, so `wb worktree guard`
// (which still treats this as a hard, single-checkout rejection) reports the
// same message as before. List and Cleanup recognize it structurally via
// errors.As to survive it: this is ordinary history, not corruption, and a
// stale path segment alone is not evidence that anyone's work is at risk.
type RepositoryRenameMismatchError struct {
	Worktree            string
	Owner               string
	PathRepository      string
	CanonicalRepository string
}

func (mismatch *RepositoryRenameMismatchError) Error() string {
	return fmt.Sprintf(
		"worktree %s has path repository %q but canonical clone repository %q",
		mismatch.Worktree, mismatch.PathRepository, mismatch.CanonicalRepository,
	)
}

func transientHistoryOperation(ctx context.Context, root, gitDir string) string {
	if rebaseInProgress(ctx, root, gitDir) {
		return "rebase"
	}
	if cherryPickInProgress(ctx, root, gitDir) {
		return "cherry-pick"
	}
	if bisectInProgress(ctx, root, gitDir) {
		return "bisect"
	}
	return ""
}

func rebaseInProgress(ctx context.Context, root, gitDir string) bool {
	return coherentRebaseState(ctx, root, filepath.Join(gitDir, "rebase-merge"), []string{
		"head-name", "orig-head", "onto", "git-rebase-todo", "git-rebase-todo.backup", "end", "msgnum",
	}, true) || coherentRebaseState(ctx, root, filepath.Join(gitDir, "rebase-apply"), []string{
		"head-name", "orig-head", "onto", "next", "last", "rebasing", "original-commit", "patch",
	}, false)
}

// cherryPickInProgress accepts only the conflict-paused state Git itself
// creates. CHERRY_PICK_HEAD alone is insufficient: stale or fabricated marker
// files must not turn ordinary detached development into an allowed checkout.
func cherryPickInProgress(ctx context.Context, root, gitDir string) bool {
	picked, ok := regularStateFile(filepath.Join(gitDir, "CHERRY_PICK_HEAD"), true)
	if !ok || !isGitObjectID(picked) || !gitCommitExists(ctx, root, picked) {
		return false
	}
	if _, ok := regularStateFile(filepath.Join(gitDir, "MERGE_MSG"), true); !ok {
		return false
	}
	unmerged, err := git(ctx, root, "ls-files", "--unmerged")
	return err == nil && strings.TrimSpace(unmerged) != ""
}

// bisectInProgress corroborates the per-worktree BISECT_* files against live
// refs, the checked-out commit, Git's own log command, and the HEAD reflog.
// That keeps a leftover or hand-created BISECT_START file from weakening the
// persistent-detached policy.
func bisectInProgress(ctx context.Context, root, gitDir string) bool {
	start, ok := regularStateFile(filepath.Join(gitDir, "BISECT_START"), true)
	if !ok || strings.HasPrefix(start, "refs/") || !gitReferenceExists(ctx, root, "refs/heads/"+start) {
		return false
	}
	expected, ok := regularStateFile(filepath.Join(gitDir, "BISECT_EXPECTED_REV"), true)
	if !ok || !isGitObjectID(expected) || !gitCommitExists(ctx, root, expected) {
		return false
	}
	for _, name := range []string{"BISECT_LOG", "BISECT_NAMES", "BISECT_TERMS"} {
		if _, exists := regularStateFile(filepath.Join(gitDir, name), name != "BISECT_NAMES"); !exists {
			return false
		}
	}
	head, err := git(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || head != expected || !gitReferenceExists(ctx, root, "refs/bisect/bad") {
		return false
	}
	goodRefs, err := git(ctx, root, "for-each-ref", "--format=%(objectname)", "refs/bisect/good-*")
	if err != nil || strings.TrimSpace(goodRefs) == "" {
		return false
	}
	for _, commit := range strings.Fields(goodRefs) {
		if !isGitObjectID(commit) || !gitCommitExists(ctx, root, commit) {
			return false
		}
	}
	log, err := git(ctx, root, "bisect", "log")
	return err == nil && strings.TrimSpace(log) != "" && reflogShowsCheckoutTo(ctx, root, expected)
}

func regularStateFile(path string, requireContent bool) (string, bool) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", false
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	value := strings.TrimSpace(string(content))
	return value, !requireContent || value != ""
}

func reflogShowsCheckoutTo(ctx context.Context, root, expected string) bool {
	output, err := git(ctx, root, "reflog", "show", "-1", "--format=%H%x00%gs", "HEAD")
	if err != nil {
		return false
	}
	commit, subject, found := strings.Cut(output, "\x00")
	if !found || commit != expected || !strings.HasPrefix(subject, "checkout: moving from ") {
		return false
	}
	_, destination, found := strings.Cut(subject, " to ")
	if !found {
		return false
	}
	resolved, err := git(ctx, root, "rev-parse", "--verify", strings.TrimSpace(destination)+"^{commit}")
	return err == nil && resolved == expected
}

// coherentRebaseState accepts only the non-symlinked state Git leaves while a
// rebase is actually paused. A detached HEAD plus an empty or fabricated
// rebase-* directory is not a safe exception to the worktree policy.
func coherentRebaseState(ctx context.Context, root, directory string, required []string, merge bool) bool {
	info, err := os.Lstat(directory)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	values := map[string]string{}
	for _, name := range required {
		path := filepath.Join(directory, name)
		file, readErr := os.Lstat(path)
		if readErr != nil || file.Mode()&os.ModeSymlink != 0 || !file.Mode().IsRegular() {
			return false
		}
		if name == "patch" || name == "rebasing" || name == "git-rebase-todo" {
			continue
		}
		content, readErr := os.ReadFile(path)
		if readErr != nil || strings.TrimSpace(string(content)) == "" {
			return false
		}
		values[name] = strings.TrimSpace(string(content))
	}
	if !strings.HasPrefix(values["head-name"], "refs/heads/") ||
		!isGitObjectID(values["orig-head"]) || !isGitObjectID(values["onto"]) ||
		!gitCommitExists(ctx, root, values["orig-head"]) || !gitCommitExists(ctx, root, values["onto"]) ||
		!gitReferenceExists(ctx, root, values["head-name"]) {
		return false
	}
	if merge {
		return coherentMergeRebaseTodo(ctx, root, directory, values["git-rebase-todo.backup"], values["msgnum"], values["end"]) && gitRecognizesRebase(ctx, root, values["onto"])
	}
	if !isGitObjectID(values["original-commit"]) || !gitCommitExists(ctx, root, values["original-commit"]) || !positiveDecimal(values["next"]) || !positiveDecimal(values["last"]) || !decimalAtMost(values["next"], values["last"]) {
		return false
	}
	patch, err := os.ReadFile(filepath.Join(directory, "patch"))
	return err == nil && strings.TrimSpace(string(patch)) != "" && gitRecognizesRebase(ctx, root, values["onto"])
}

func coherentMergeRebaseTodo(ctx context.Context, root, directory, backup, messageNumber, end string) bool {
	if !positiveDecimal(messageNumber) || !positiveDecimal(end) || !decimalAtMost(messageNumber, end) || !rebaseTodoHasResolvableCommit(ctx, root, backup) {
		return false
	}
	todo, err := os.ReadFile(filepath.Join(directory, "git-rebase-todo"))
	if err != nil {
		return false
	}
	// Git leaves the active todo file empty after it has selected the final
	// commit, but it must still exist for `git rebase --continue` to resume the
	// state. Before that final step it must name at least one actionable entry.
	return rebaseTodoHasResolvableCommit(ctx, root, string(todo)) || strings.TrimSpace(messageNumber) == strings.TrimSpace(end)
}

func rebaseTodoHasResolvableCommit(ctx context.Context, root, todo string) bool {
	foundCommit := false
	for _, line := range strings.Split(todo, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		switch fields[0] {
		case "pick", "p", "reword", "r", "edit", "e", "squash", "s", "fixup", "f", "drop", "d":
			if len(fields) < 2 || !isGitRevisionID(fields[1]) || !gitCommitExists(ctx, root, fields[1]) {
				return false
			}
			foundCommit = true
		case "exec", "x", "break", "b", "label", "l", "reset", "t", "merge", "m", "update-ref", "u":
			// These are valid rebase commands but do not necessarily reference
			// an object. A coherent todo still has at least one real commit.
		default:
			return false
		}
	}
	return foundCommit
}

func isGitObjectID(value string) bool   { return worktreeproof.IsGitObjectID(value) }
func isGitRevisionID(value string) bool { return worktreeproof.IsGitRevisionID(value) }
func gitCommitExists(ctx context.Context, root, revision string) bool {
	_, err := git(ctx, root, "rev-parse", "--verify", "--quiet", revision+"^{commit}")
	return err == nil
}

func gitReferenceExists(ctx context.Context, root, reference string) bool {
	_, err := git(ctx, root, "show-ref", "--verify", "--quiet", reference)
	return err == nil
}

func gitRecognizesRebase(ctx context.Context, root, onto string) bool {
	_, err := git(ctx, root, "rebase", "--show-current-patch")
	return err == nil && reflogShowsActiveRebase(ctx, root, onto)
}

// reflogShowsActiveRebase requires evidence outside the mutable rebase-* state
// directory. Git records a contiguous run of rebase-related HEAD reflog
// entries when it detaches HEAD for a rebase; an interactive `edit` followed
// by `commit --amend` contributes one `commit (amend)` entry to that same run.
// Its start entry lands at the exact commit named by the rebase's onto file.
// A fabricated directory can make `git rebase --show-current-patch` succeed,
// but cannot satisfy this relationship without also forging Git's reflog
// history.
func reflogShowsActiveRebase(ctx context.Context, root, onto string) bool {
	output, err := git(ctx, root, "reflog", "show", "--format=%H%x00%gs", "HEAD")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(output, "\n") {
		commit, subject, found := strings.Cut(line, "\x00")
		if !found {
			return false
		}
		if strings.HasPrefix(subject, "rebase (start): checkout ") {
			return commit == onto
		}
		if !strings.HasPrefix(subject, "rebase (") && !strings.HasPrefix(subject, "commit (amend): ") {
			return false
		}
	}
	return false
}

func positiveDecimal(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return strings.TrimLeft(value, "0") != ""
}

func decimalAtMost(value, limit string) bool {
	value = strings.TrimLeft(value, "0")
	limit = strings.TrimLeft(limit, "0")
	if len(value) != len(limit) {
		return len(value) < len(limit)
	}
	return value <= limit
}

// OriginSlug returns the owner/repository identity of path's origin remote.
func OriginSlug(ctx context.Context, path string) (string, error) {
	remote, err := git(ctx, path, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	remote = strings.TrimSuffix(strings.TrimSpace(remote), ".git")
	remote = strings.TrimSuffix(remote, "/")
	if marker := strings.LastIndex(remote, "github.com:"); marker >= 0 {
		remote = remote[marker+len("github.com:"):]
	} else if marker := strings.LastIndex(remote, "github.com/"); marker >= 0 {
		remote = remote[marker+len("github.com/"):]
	} else {
		parts := strings.Split(remote, "/")
		if len(parts) < 2 {
			return "", fmt.Errorf("cannot derive owner/repository from origin %q", remote)
		}
		remote = strings.Join(parts[len(parts)-2:], "/")
	}
	if _, _, err := splitRepository(remote); err != nil {
		return "", fmt.Errorf("origin remote does not identify owner/repository: %w", err)
	}
	return remote, nil
}

func normalizeCreateOptions(options CreateOptions) (CreateOptions, error) {
	root, err := absoluteProjectsRoot(options.ProjectsRoot)
	if err != nil {
		return CreateOptions{}, err
	}
	options.ProjectsRoot = root
	options.Operation = strings.TrimSpace(options.Operation)
	if !safeSegment.MatchString(options.Operation) || options.Operation == "." || options.Operation == ".." {
		return CreateOptions{}, fmt.Errorf("operation %q must be one safe path segment", options.Operation)
	}
	options.Base = strings.TrimSpace(options.Base)
	if options.Base == "" {
		options.Base = "main"
	}
	selection, err := normalizeBranchNamingOptions(branchNamingOptions{
		ExactBranch: options.Branch, ExactBranchChosen: options.BranchChosen,
		CLIPrefix: options.BranchPrefix, CLIPrefixChosen: options.BranchPrefixChosen,
	})
	if err != nil {
		return CreateOptions{}, err
	}
	options.Branch, options.BranchChosen = selection.ExactBranch, selection.ExactBranchChosen
	options.BranchPrefix, options.BranchPrefixChosen = selection.CLIPrefix, selection.CLIPrefixChosen
	ctx := context.Background()
	if err := branchValidationError(ctx, "base branch", options.Base); err != nil {
		return CreateOptions{}, err
	}
	if options.Branch != "" {
		if err := branchValidationError(ctx, "feature branch", options.Branch); err != nil {
			return CreateOptions{}, err
		}
	}
	if options.restore == nil && options.Branch != "" && options.Branch == options.Base {
		return CreateOptions{}, fmt.Errorf("feature branch must differ from base branch %q", options.Base)
	}
	return options, nil
}

// AbsoluteProjectsRoot is the projects root made absolute with symlinks
// resolved; an empty root is an error.
func AbsoluteProjectsRoot(root string) (string, error) { return absoluteProjectsRoot(root) }

func absoluteProjectsRoot(root string) (string, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return "", fmt.Errorf("projects root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absolute = filepath.Clean(absolute)
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return absolute, nil
}

// splitRepository validates one repository coordinate: {owner}/{name} or the
// host-qualified {host}/{owner}/{name}. The literal host level is validated and
// then dropped, because every caller but canonicalCoordinates and
// canonicalRepositoryPath needs only the owner/repository identity that claims,
// work logs and filters carry. Use splitRepositoryAddress when the host
// matters.
func splitRepository(repository string) (owner, name string, err error) {
	return worktreelayout.SplitRepository(repository)
}

// splitRepositoryAddress parses one repository coordinate into its canonical
// address. A two-segment {owner}/{name} coordinate carries no host — the legacy
// spelling every existing claim, work log and CLI argument uses — while a
// three-segment coordinate must start with a literal forge hostname.
func splitRepositoryAddress(repository string) (repopath.Address, error) {
	return worktreelayout.SplitRepositoryAddress(repository)
}

// CanonicalRepositoryPath validates one repository coordinate with the same
// strict parser used by Create, then returns its canonical-clone path below
// projectsRoot. Callers that perform work before Create (for example managed
// hook refresh) must use this resolver rather than constructing a path from
// user-supplied segments themselves.
func CanonicalRepositoryPath(projectsRoot, repository string) (string, error) {
	root, err := absoluteProjectsRoot(projectsRoot)
	if err != nil {
		return "", err
	}
	_, _, canonical, err := canonicalRepositoryPath(root, repository)
	return canonical, err
}

// CanonicalRepositoryPathForURL resolves the canonical clone for one repository
// coordinate whose clone URL is known. An existing clone is used where it is —
// host level first, legacy placement second — so a missing destination is never
// created beside a clone the machine already has; when no clone exists, the new
// one is placed at the literal host level its clone URL names, exactly as
// `wb sync` and orchestrate place one.
func CanonicalRepositoryPathForURL(projectsRoot, repository, cloneURL string) (string, error) {
	root, err := absoluteProjectsRoot(projectsRoot)
	if err != nil {
		return "", err
	}
	address, err := splitRepositoryAddress(repository)
	if err != nil {
		return "", err
	}
	return repopath.ClonePathForURL(root, address.Org, address.Repo, cloneURL)
}

// canonicalRepositoryPath resolves one repository coordinate to the canonical
// clone path below projectsRoot. A host-qualified coordinate names its path
// directly; an unqualified {owner}/{name} coordinate resolves to the clone that
// actually exists, so a fleet that has not adopted the host level yet stays
// operable in place. See resolveCanonicalClone.
func canonicalRepositoryPath(projectsRoot, repository string) (owner, name, canonical string, err error) {
	return worktreelayout.CanonicalRepositoryPath(projectsRoot, repository)
}

// synchronizeCanonical validates that canonical is an ordinary clone and
// fetches exactly refs/heads/<base> from origin. It deliberately never checks
// out, pulls, resets, or updates a local branch: the requested base may be
// stale locally or checked out in another linked worktree. The returned object
// ID pins the new worktree to the commit just verified from origin, even if a
// later fetch advances origin/<base> before Git creates the branch.
func synchronizeCanonical(ctx context.Context, canonical *canonicalRepository, repository, base string) (string, error) {
	return synchronizeCanonicalWithHook(ctx, canonical, repository, base, nil)
}

func synchronizeCanonicalWithHook(
	ctx context.Context,
	canonical *canonicalRepository,
	repository, base string,
	afterFetch func(),
) (string, error) {
	if err := canonical.validate(); err != nil {
		return "", err
	}
	root, err := gitCanonical(ctx, canonical, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	if filepath.Clean(root) != filepath.Clean(canonical.path) {
		return "", fmt.Errorf("%s is not the root of its canonical clone (root is %s)", canonical.path, root)
	}
	gitDir, commonDir, err := gitDirectoriesCanonical(ctx, canonical)
	if err != nil {
		return "", err
	}
	if gitDir != commonDir {
		return "", fmt.Errorf("%s is a linked worktree, not the canonical clone for %s", canonical.path, repository)
	}
	baseRevision, err := fetchOriginBranchToPrivateRef(ctx, repository, base, func(runCtx context.Context, args ...string) (string, error) {
		return gitCanonical(runCtx, canonical, args...)
	}, afterFetch)
	if err != nil {
		return "", fmt.Errorf("fetch verified origin base %s/%s: %w", repository, base, err)
	}
	return baseRevision, nil
}

type originBranchGit func(context.Context, ...string) (string, error)

// fetchOriginBranchToPrivateRef returns the exact commit fetched by this
// invocation without reading or writing FETCH_HEAD. That file belongs to the
// whole common Git directory and is therefore not safe authority when WB
// operations run concurrently against a canonical clone or its worktrees.
func fetchOriginBranchToPrivateRef(
	ctx context.Context,
	repository, branch string,
	run originBranchGit,
	afterFetch func(),
) (revision string, resultErr error) {
	fetchedRef := "refs/wb/fetch-base/" + randomHexToken(16)
	defer func() {
		cleanupCtx, cancel := rollbackContext(ctx)
		defer cancel()
		if _, err := run(cleanupCtx, "update-ref", "-d", fetchedRef); err != nil {
			revision = ""
			resultErr = errors.Join(resultErr, fmt.Errorf("delete private fetch ref %s for %s/%s: %w", fetchedRef, repository, branch, err))
		}
	}()
	refspec := "+refs/heads/" + branch + ":" + fetchedRef
	if _, err := run(ctx, "fetch", "--no-tags", "--force", "--no-write-fetch-head", "--", "origin", refspec); err != nil {
		return "", err
	}
	if afterFetch != nil {
		afterFetch()
	}
	revision, err := run(ctx, "rev-parse", "--verify", fetchedRef+"^{commit}")
	if err != nil {
		return "", err
	}
	if !isGitObjectID(revision) {
		return "", fmt.Errorf("git returned invalid commit %q", revision)
	}
	return revision, nil
}

func validateExistingWorktree(ctx context.Context, canonical *canonicalRepository, worktree, branch string) error {
	root, err := git(ctx, worktree, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("cannot resume %s: %w", worktree, err)
	}
	if filepath.Clean(root) != filepath.Clean(worktree) {
		return fmt.Errorf("cannot resume %s: Git root is %s", worktree, root)
	}
	gitDir, commonDir, err := gitDirectories(ctx, worktree)
	if err != nil {
		return err
	}
	if gitDir == commonDir {
		return fmt.Errorf("cannot resume %s: it is not a linked worktree", worktree)
	}
	expected := filepath.Join(canonical.path, ".git")
	if filepath.Clean(commonDir) != filepath.Clean(expected) {
		return fmt.Errorf("cannot resume %s: it belongs to %s, not %s", worktree, commonDir, expected)
	}
	current, err := git(ctx, worktree, "branch", "--show-current")
	if err != nil {
		return err
	}
	if current != branch {
		return fmt.Errorf("cannot resume %s on branch %q; expected %q", worktree, current, branch)
	}
	return nil
}

func gitDirectoriesCanonical(ctx context.Context, canonical *canonicalRepository) (gitDir, commonDir string, err error) {
	return resolveGitDirectories(func(args ...string) (string, error) {
		return gitCanonical(ctx, canonical, args...)
	})
}

func gitDirectories(ctx context.Context, root string) (gitDir, commonDir string, err error) {
	return resolveGitDirectories(func(args ...string) (string, error) {
		return git(ctx, root, args...)
	})
}

func resolveGitDirectories(run func(...string) (string, error)) (gitDir, commonDir string, err error) {
	gitDir, err = run("rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", "", err
	}
	commonDir, err = run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	return filepath.Clean(gitDir), filepath.Clean(commonDir), nil
}

func cleanWorktree(ctx context.Context, root string) (bool, error) {
	output, err := git(ctx, root, "status", "--porcelain=v1")
	if err != nil {
		return false, err
	}
	return output == "", nil
}

// Safe on the shared runner: it reads only git's exit status, never stdout.
func localBranchExists(ctx context.Context, root, branch string) (bool, error) {
	return localBranchExistsWith(ctx, runner.New(), root, branch)
}

func localBranchExistsWith(ctx context.Context, run runner.Runner, root, branch string) (bool, error) {
	result, err := run.RunOpts(ctx, "", runner.RunOptions{Env: console.Env(), DiscardStdout: true, DiscardStderr: true}, "git", "-C", root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && result.ExitCode == 1 && !runner.Indeterminate(err) {
		return false, nil
	}
	return false, fmt.Errorf("inspect branch %q in %s: %w", branch, root, err)
}

func localBranchExistsCanonical(ctx context.Context, canonical *canonicalRepository, branch string) (bool, error) {
	output, err := gitCanonical(ctx, canonical, "branch", "--list", "--format=%(refname:short)", branch)
	if err != nil {
		return false, fmt.Errorf("inspect branch %q in %s: %w", branch, canonical.path, err)
	}
	return strings.TrimSpace(output) != "", nil
}

func branchWorktreeCanonical(ctx context.Context, canonical *canonicalRepository, branch string) (bool, string, error) {
	output, err := gitCanonical(ctx, canonical, "worktree", "list", "--porcelain")
	if err != nil {
		return false, "", err
	}
	path := ""
	for _, line := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case line == "branch refs/heads/"+branch:
			return true, path, nil
		}
	}
	return false, "", nil
}

func validBranch(ctx context.Context, branch string) bool {
	return validBranchWith(ctx, runner.New(), branch)
}

func validBranchWith(ctx context.Context, run runner.Runner, branch string) bool {
	if cached, ok := validBranchMemo.Load(branch); ok {
		return cached.(bool)
	}
	gitPath := validBranchGit()
	if gitPath == "" {
		return false
	}
	for attempt := 0; attempt < 3; attempt++ {
		// This syntax-only Git command must not inherit a worktree that cleanup has
		// just removed. A final local-branch retirement persists its durable
		// backlog stage after removing that checkout; using a stable directory keeps
		// validation independent of the caller's current directory. Safe on the
		// shared runner: it reads only git's exit status, never stdout.
		if _, err := run.RunOpts(ctx, os.TempDir(), runner.RunOptions{Env: console.Env(), DiscardStdout: true, DiscardStderr: true}, gitPath, "check-ref-format", "--branch", branch); err == nil {
			validBranchMemo.Store(branch, true)
			return true
		}
		if ctx.Err() != nil {
			return false
		}
	}
	// A failed subprocess is not durable evidence about branch grammar. Under
	// process-sharded tests (and on saturated hosts) a transient spawn or signal
	// used to cache `main=false` for the rest of the process, cascading one
	// environmental failure into every later repository fixture. Valid names are
	// still memoized; failures stay retryable.
	return false
}

// canonicalCoordinates reports the clone address of one canonical clone below
// projectsRoot. Both placements are recognized: the current
// <projects-root>/{host}/{owner}/{repository}, whose first level must be a
// literal forge hostname, and the legacy <projects-root>/{owner}/{repository}
// this fleet still uses. The returned host is empty for the legacy placement.
func canonicalCoordinates(projectsRoot, root string) (host, owner, name string, err error) {
	return worktreelayout.CanonicalCoordinates(projectsRoot, root)
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitWithExtraFiles(ctx, dir, nil, args...)
}

type gitRunnerContextKey struct{}

// canonicalOwnerDirectories lists the {owner} directories under projectsRoot,
// reading through a literal forge host level when the first-level entry is one
// and taking every other first-level directory as the legacy {owner} level.
// Both shapes are returned together, so a fleet that has not moved yet is still
// fully discovered in place. The walk, the first-level predicate and the
// diagnostic shape are shared with discovery — see repopath.Owners — so a forge
// level the placement rules accept (including one with an explicit port) can
// never be filtered out by inventory, orphans or residue sweeps.
func canonicalOwnerDirectories(projectsRoot string) ([]repopath.Owner, []string) {
	return repopath.Owners(projectsRoot)
}

// gitCancellationGraceDelay is how long a cancelled git may keep its output
// pipes before they are force-closed. Long enough for a well-behaved git to
// flush its own diagnostics, short enough that a hung remote cannot outlive
// the deadline that cancelled it.
const gitCancellationGraceDelay = 5 * time.Second

// gitWithExtraFiles runs the git executable, never a Go Git library. WB depends
// on Git features such libraries lack and must behave exactly like the user's
// own git (README: "Why WB runs the `git` CLI").
func gitWithExtraFiles(ctx context.Context, dir string, extraFiles []*os.File, args ...string) (string, error) {
	// Serve a repeated read-only query from the command-scoped memo when one
	// is installed. Only plain queries qualify: a call carrying extra
	// descriptors is authority-bearing and always runs.
	var memo *gitQueryMemo
	var memoKey string
	if extraFiles == nil && memoizableGitQuery(args) {
		if memo = gitQueryMemoFrom(ctx); memo != nil {
			memoKey = gitQueryMemoKey(dir, args)
			if output, ok := memo.get(memoKey); ok {
				return output, nil
			}
		}
	}
	var output []byte
	var err error
	if commandRunner, ok := ctx.Value(gitRunnerContextKey{}).(runner.Runner); ok && extraFiles == nil {
		result, runErr := commandRunner.RunOpts(ctx, dir, runner.RunOptions{
			CaptureCombined: true, Env: console.Env(), WaitDelay: gitCancellationGraceDelay,
		}, "git", append([]string{"-C", dir}, args...)...)
		output, err = []byte(result.CombinedOutput), runErr
	} else {
		command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		command.Env = console.Env()
		command.ExtraFiles = extraFiles
		// A Git child can keep output pipes open after Git exits. Bound that wait
		// after cancellation so a stalled remote cannot hold the caller forever.
		command.WaitDelay = gitCancellationGraceDelay
		output, err = command.CombinedOutput()
	}
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("git %s in %s: %s", strings.Join(args, " "), dir, detail)
	}
	result := strings.TrimSpace(string(output))
	// Remember only a completed success. A failure may be transient and a
	// cancelled context produces output unrelated to the query.
	if memo != nil && ctx.Err() == nil {
		memo.put(memoKey, result)
	}
	return result, nil
}

const sandboxTempDirectoryWarning = "git: warning: confstr() failed with code 5: couldn't get path of DARWIN_USER_TEMP_DIR; using /tmp instead\n"

func trimSecureGitOutput(output []byte) string {
	return strings.TrimSpace(strings.ReplaceAll(string(output), sandboxTempDirectoryWarning, ""))
}

func gitCanonical(ctx context.Context, canonical *canonicalRepository, args ...string) (string, error) {
	output, err := gitCanonicalBytes(ctx, canonical, args...)
	if err != nil {
		return "", err
	}
	return trimSecureGitOutput(output), nil
}

type canonicalGitInterceptor func(context.Context, []string, func() ([]byte, error)) ([]byte, error)
type canonicalGitInterceptorKey struct{}

// gitCanonicalBytes returns Git stdout without trimming or mixing in stderr.
// Callers that authenticate blob contents need the byte-exact stream, while
// the canonical helper still supplies the same retained-descriptor authority.
func gitCanonicalBytes(ctx context.Context, canonical *canonicalRepository, args ...string) ([]byte, error) {
	return runCanonicalGitBytes(ctx, canonical, SecureCanonicalGitHelperArgument, "canonical Git", func() []string {
		return secureHelperEnvironment(ctx)
	}, args...)
}

func runCanonicalGitBytes(
	ctx context.Context,
	canonical *canonicalRepository,
	helperArgument, errorPrefix string,
	environment func() []string,
	args ...string,
) ([]byte, error) {
	return runCanonicalGitBytesWithExecutable(ctx, canonical, helperArgument, errorPrefix, environment, os.Executable, trustedGitExecutable, args...)
}

func runCanonicalGitBytesWithExecutable(
	ctx context.Context,
	canonical *canonicalRepository,
	helperArgument, errorPrefix string,
	environment func() []string,
	resolveExecutable func() (string, error),
	resolveGitExecutable func() (string, error),
	args ...string,
) ([]byte, error) {
	if err := canonical.authorizeForGit(); err != nil {
		return nil, err
	}
	runSecure := func() ([]byte, error) {
		executable, err := secureHelperExecutable(resolveExecutable, "canonical Git")
		if err != nil {
			return nil, err
		}
		gitExecutable, err := resolveGitExecutable()
		if err != nil {
			return nil, err
		}
		command := exec.CommandContext(ctx, executable, append([]string{helperArgument, canonical.path, gitExecutable}, args...)...)
		command.Env = environment()
		command.ExtraFiles = []*os.File{canonical.root, canonical.common}
		output, err := command.Output()
		if err != nil {
			detail := ""
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				detail = strings.TrimSpace(string(exitErr.Stderr))
			}
			if detail == "" {
				detail = err.Error()
			}
			return nil, fmt.Errorf("%s %s: %s", errorPrefix, strings.Join(args, " "), detail)
		}
		return output, nil
	}
	if intercept, ok := ctx.Value(canonicalGitInterceptorKey{}).(canonicalGitInterceptor); ok && intercept != nil {
		output, runErr := intercept(ctx, append([]string(nil), args...), runSecure)
		if validationErr := canonical.validate(); validationErr != nil {
			return nil, errors.Join(runErr, validationErr)
		}
		return output, runErr
	}
	return runSecure()
}

// gitCanonicalPolicyBytes reads an exact repository policy blob through the
// retained canonical and common-Git descriptors. The helper is dispatched by
// this package itself, so placement resolution also works from importing test
// binaries that have no WB-specific TestMain.
func gitCanonicalPolicyBytes(ctx context.Context, canonical *canonicalRepository, args ...string) ([]byte, error) {
	if !canonicalPolicyGitArgumentsAllowed(args) {
		return nil, fmt.Errorf("unsupported canonical policy Git query")
	}
	return runCanonicalGitBytes(ctx, canonical, SecureCanonicalPolicyGitHelperArgument, "canonical policy Git", console.Env, args...)
}

// SecureGitHelperForArgument selects the package-owned child protocol without
// running it. Every executable that calls a worktrees API using a secure Git
// child must dispatch the returned handler before its ordinary startup work.
// The handler itself authenticates inherited descriptors before it runs Git.
func SecureGitHelperForArgument(argument string) (func([]string) int, bool) {
	switch argument {
	case SecureCleanupGitHelperArgument:
		return RunSecureCleanupGitHelper, true
	case SecureStageGitHelperArgument:
		return RunSecureStageGitHelper, true
	case SecureCanonicalGitHelperArgument:
		return RunSecureCanonicalGitHelper, true
	case SecureCanonicalPolicyGitHelperArgument:
		return RunSecureCanonicalPolicyGitHelper, true
	case SecureStageCanonicalGitHelperArgument:
		return RunSecureStageCanonicalGitHelper, true
	case SecureRenameGitHelperArgument:
		return RunSecureRenameGitHelper, true
	}
	return nil, false
}

func canonicalPolicyGitArgumentsAllowed(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "ls-tree":
		return len(args) == 5 && args[1] == "--full-tree" && isGitObjectID(args[2]) && args[3] == "--" && args[4] == ".wb/worktrees.yaml"
	case "cat-file":
		return len(args) == 3 && args[1] == "-s" && isGitObjectID(args[2])
	case "show":
		return len(args) == 2 && isGitObjectID(args[1])
	default:
		return false
	}
}

// RunSecureCanonicalPolicyGitHelper serves only the three tree/object reads
// placement policy needs. It enters inherited descriptors before Git starts,
// so Git never resolves the canonical path or .git directory by pathname.
func RunSecureCanonicalPolicyGitHelper(args []string) int {
	if len(args) < 3 || !filepath.IsAbs(args[0]) || !canonicalPolicyGitArgumentsAllowed(args[2:]) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure canonical policy helper: invalid read-only query")
		return 1
	}
	root := os.NewFile(uintptr(3), "wb-canonical-policy-root")
	common := os.NewFile(uintptr(4), "wb-canonical-policy-git-directory")
	defer func() { _ = root.Close() }()
	defer func() { _ = common.Close() }()
	if err := unix.Fchdir(int(root.Fd())); err != nil || !directoryEntryStillMatches(root, ".git", common) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure canonical policy helper: canonical Git directory changed before policy read")
		return 1
	}
	if err := unix.Fchdir(int(common.Fd())); err != nil || !directoryStillMatches(args[0], root) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure canonical policy helper: canonical repository path changed before policy read")
		return 1
	}
	command := exec.Command(args[1], args[2:]...)
	command.Env = gitCanonicalPolicyEnvironment()
	output, err := command.Output()
	if !directoryStillMatches(args[0], root) || !directoryEntryStillMatches(root, ".git", common) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure canonical policy helper: canonical repository changed during policy read")
		return 1
	}
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			_, _ = os.Stderr.Write(exitErr.Stderr)
		} else {
			_, _ = fmt.Fprintln(os.Stderr, err)
		}
		return 1
	}
	_, _ = os.Stdout.Write(output)
	return 0
}

func gitCanonicalPolicyEnvironment() []string {
	environment := make([]string, 0, len(console.Env())+5)
	for _, entry := range console.Env() {
		key, _, found := strings.Cut(entry, "=")
		if found {
			switch key {
			case "GIT_DIR", "GIT_WORK_TREE", "TMPDIR", "GIT_OPTIONAL_LOCKS", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_GLOBAL":
				continue
			}
		}
		environment = append(environment, entry)
	}
	return append(environment,
		"GIT_DIR=.", "GIT_WORK_TREE=..", "GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
}

// RunSecureCanonicalGitHelper runs Git from the inherited canonical root only
// after opening and comparing its `.git` entry with the inherited Git
// directory descriptor. This prevents Git's own discovery from treating a
// substituted `.git` pathname as authority.
func RunSecureCanonicalGitHelper(args []string) int {
	return runSecureCanonicalGitHelperWithOps(args, defaultSecureHelperOps())
}

func runSecureCanonicalGitHelperWithOps(args []string, ops secureHelperOps) int {
	if len(args) < 2 || !filepath.IsAbs(args[0]) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure canonical helper: missing Git executable")
		return 1
	}
	root := os.NewFile(uintptr(3), "wb-canonical-root")
	common := os.NewFile(uintptr(4), "wb-canonical-git-directory")
	defer func() { _ = root.Close() }()
	defer func() { _ = common.Close() }()
	if err := ops.chdir(int(root.Fd())); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure canonical helper: enter inherited canonical root: %v\n", err)
		return 1
	}
	if !directoryEntryStillMatches(root, ".git", common) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure canonical helper: canonical Git directory changed before Git operation")
		return 1
	}
	if err := ops.chdir(int(common.Fd())); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure canonical helper: enter inherited Git directory: %v\n", err)
		return 1
	}
	if !directoryStillMatches(args[0], root) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure canonical helper: canonical repository path changed before Git operation")
		return 1
	}
	writeRoots := []gitFilesystemCapabilityRoot{{path: args[0], directory: root}}
	return runSecureGitHelper("wb secure canonical helper", args[0], writeRoots, args[1], args[2:], gitEnvironmentWithHeldGitDir(filepath.Join(args[0], ".git")))
}

// gitEnvironmentWithHeldGitDir makes Git use the inherited `.git` descriptor
// and routes helper/Git temporary files into an already-authorized resource.
// A platform sandbox must never inherit an ambient system temporary directory.
func gitEnvironmentWithHeldGitDir(temporaryRoot string) []string {
	base := console.Env()
	environment := make([]string, 0, len(base)+3)
	for _, entry := range base {
		key, _, found := strings.Cut(entry, "=")
		if found {
			switch key {
			case "GIT_DIR", "GIT_WORK_TREE", "TMPDIR":
				continue
			}
		}
		environment = append(environment, entry)
	}
	return append(environment, "GIT_DIR=.", "GIT_WORK_TREE=..", "TMPDIR="+temporaryRoot)
}

// gitEnvironmentWithHeldGitDirAndWorkTree keeps GIT_DIR descriptor-relative
// while making the worktree identity absolute for hooks spawned by Git. A
// relative GIT_WORK_TREE is resolved again after Git changes a hook's working
// directory and can make the hook misidentify the canonical checkout as its
// .git directory.
func gitEnvironmentWithHeldGitDirAndWorkTree(temporaryRoot, worktree string) []string {
	environment := gitEnvironmentWithHeldGitDir(temporaryRoot)
	for index, entry := range environment {
		if strings.HasPrefix(entry, "GIT_WORK_TREE=") {
			environment[index] = "GIT_WORK_TREE=" + worktree
			break
		}
	}
	return environment
}

// prepareOperationRoot creates the fixed WB hierarchy one component at a
// time. os.MkdirAll would follow a pre-existing task or owner symlink; that
// could direct a worktree add outside WB_HOME before Git has a chance to
// validate anything.
func prepareOperationRoot(home, operation string, beforeHomeOpen func()) (preparedOperationRoot, error) {
	if beforeHomeOpen != nil {
		beforeHomeOpen()
	}
	homeDirectory, err := openAbsoluteDirectoryNoFollow(home, true)
	if err != nil {
		return preparedOperationRoot{}, err
	}
	if err := wbhome.SeedReadme(home); err != nil {
		_ = homeDirectory.Close()
		return preparedOperationRoot{}, err
	}
	worktreesDirectory, err := worktreesecure.OpenOrCreateNoFollowDirectoryFile(int(homeDirectory.Fd()), "worktrees", "wb-worktrees-root")
	if err != nil {
		_ = homeDirectory.Close()
		return preparedOperationRoot{}, err
	}
	operationDirectory, err := worktreesecure.OpenOrCreateNoFollowDirectoryFile(int(worktreesDirectory.Fd()), operation, "wb-worktree-operation")
	if err != nil {
		_ = worktreesDirectory.Close()
		_ = homeDirectory.Close()
		return preparedOperationRoot{}, err
	}
	return preparedOperationRoot{
		Path:      filepath.Join(home, "worktrees", operation),
		Home:      homeDirectory,
		Worktrees: worktreesDirectory,
		Directory: operationDirectory,
	}, nil
}

// prepareOperationRootAt opens one explicit shared worktrees root and creates
// its task namespace. Unlike prepareOperationRoot, the supplied path is the
// worktrees root itself rather than WB_HOME/worktrees. WB_HOME remains the
// authority for Work Logs and task coordination.
func prepareOperationRootAt(worktreesRoot, operation string) (preparedOperationRoot, error) {
	root, err := openAbsoluteDirectoryNoFollow(worktreesRoot, true)
	if err != nil {
		return preparedOperationRoot{}, err
	}
	directory, err := worktreesecure.OpenOrCreateNoFollowDirectoryFile(int(root.Fd()), operation, "wb-worktree-operation")
	if err != nil {
		_ = root.Close()
		return preparedOperationRoot{}, err
	}
	return preparedOperationRoot{Path: filepath.Join(worktreesRoot, operation), Worktrees: root, Directory: directory}, nil
}

// prepareCanonicalWorktreesRoot creates only the canonical repository's
// private .worktrees parent. The final task checkout is published directly as
// one child below it, so staging stays a sibling and can never be mistaken for
// a completed task. A tracked .worktrees entry is an upstream-owned surface;
// no local ignore rule makes it safe for WB to repurpose.
func prepareCanonicalWorktreesRoot(ctx context.Context, canonical *canonicalRepository, revision string) (string, *os.File, error) {
	entry, err := gitCanonical(ctx, canonical, "ls-tree", "--full-tree", revision, "--", ".worktrees")
	if err != nil {
		return "", nil, fmt.Errorf("inspect .worktrees at fetched base %s: %w", revision, err)
	}
	if strings.TrimSpace(entry) != "" {
		return "", nil, fmt.Errorf("canonical repository %s tracks .worktrees at fetched base %s; WB refuses to create a local worktree root there", canonical.path, revision)
	}
	if _, err := checkoutmarker.EnsureExcludeForGitDir(canonical.common); err != nil {
		return "", nil, fmt.Errorf("exclude canonical .worktrees root from Git status: %w", err)
	}
	directory, err := worktreesecure.OpenOrCreateNoFollowDirectoryFile(int(canonical.root.Fd()), ".worktrees", "wb-canonical-worktrees-root")
	if err != nil {
		return "", nil, fmt.Errorf("create canonical .worktrees root: %w", err)
	}
	path := filepath.Join(canonical.path, ".worktrees")
	if !directoryStillMatches(path, directory) {
		_ = directory.Close()
		return "", nil, fmt.Errorf("canonical .worktrees root changed before creation")
	}
	return path, directory, nil
}

func directoryExistsNoFollow(path string) (bool, error) {
	return worktreesecure.DirectoryExistsNoFollow(path)
}

// prepareWorktreeDestination walks from the held operation descriptor. It
// never calls MkdirAll, Stat, or EvalSymlinks on the mutable WB hierarchy.
// The returned path is display/result text only; descriptor-relative add owns
// the real destination mutation.
//
// parent is the slash-separated relative path the repository directory sits
// below, e.g. "github.com/acme" in central mode or "acme" for a legacy clone; it
// is empty for repository-local mode, whose checkout is a direct child of the
// operation root.
func prepareWorktreeDestination(operationRoot string, operationDirectory *os.File, parent, repository string) (string, bool, error) {
	return prepareWorktreeDestinationWithRead(operationRoot, operationDirectory, parent, repository, (*os.File).Stat)
}

func prepareWorktreeDestinationWithRead(operationRoot string, operationDirectory *os.File, parent, repository string, readHeldDirectory func(*os.File) (os.FileInfo, error)) (string, bool, error) {
	if !directoryStillMatches(operationRoot, operationDirectory) {
		return "", false, fmt.Errorf("secure worktree operation path changed before planning; refusing redirected checkout")
	}
	if !validRepositorySegment(repository) {
		return "", false, fmt.Errorf("invalid worktree repository segment %q", repository)
	}
	parentDirectory, parentPath, err := openRelativeParentDirectory(operationDirectory, operationRoot, parent)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = parentDirectory.Close() }()
	worktree := filepath.Join(parentPath, repository)
	fd, err := unix.Openat(int(parentDirectory.Fd()), repository, unix.O_RDONLY|unix.O_NOFOLLOW, 0)
	if errors.Is(err, unix.ENOENT) {
		return worktree, false, nil
	}
	if err != nil {
		var info unix.Stat_t
		if statErr := unix.Fstatat(int(parentDirectory.Fd()), repository, &info, unix.AT_SYMLINK_NOFOLLOW); statErr == nil && info.Mode&unix.S_IFMT == unix.S_IFLNK {
			return "", false, fmt.Errorf("refusing symlinked worktree destination %s", worktree)
		}
		return "", false, fmt.Errorf("inspect secure worktree destination %s: %w", worktree, err)
	}
	destination := os.NewFile(uintptr(fd), "wb-worktree-destination-plan")
	defer func() { _ = destination.Close() }()
	info, err := readHeldDirectory(destination)
	if err != nil {
		return "", false, fmt.Errorf("inspect secure worktree destination %s: %w", worktree, err)
	}
	if !info.IsDir() {
		return "", false, fmt.Errorf("worktree destination is not a directory: %s", worktree)
	}
	if !directoryStillMatches(worktree, destination) {
		return "", false, fmt.Errorf("secure worktree destination path changed before planning; refusing redirected checkout")
	}
	return worktree, true, nil
}

// openRelativeParentDirectory walks and creates a slash-separated relative
// parent path below base and returns a descriptor for the deepest directory
// along with its path. An empty parent returns a duplicate of base, so a
// repository-local checkout stays a direct child of the operation root. Every
// component is created and opened without following symlinks — the same
// hardening the final repository directory gets — so a planted link anywhere on
// the parent path cannot redirect the checkout.
func openRelativeParentDirectory(base *os.File, basePath, parent string) (*os.File, string, error) {
	if parent == "" {
		duplicate, err := duplicateDirectoryDescriptor(base, "wb-direct-worktree-parent")
		if err != nil {
			return nil, "", err
		}
		return duplicate, basePath, nil
	}
	current := base
	currentPath := basePath
	owned := false
	for _, segment := range strings.Split(parent, "/") {
		if !validWorktreeParentSegment(segment) {
			if owned {
				_ = current.Close()
			}
			return nil, "", fmt.Errorf("invalid secure worktree parent segment %q", segment)
		}
		directory, err := worktreesecure.OpenOrCreateNoFollowDirectoryFile(int(current.Fd()), segment, "wb-worktree-parent")
		if err != nil {
			if owned {
				_ = current.Close()
			}
			return nil, "", err
		}
		if owned {
			_ = current.Close()
		}
		current, currentPath, owned = directory, filepath.Join(currentPath, segment), true
	}
	return current, currentPath, nil
}

// validWorktreeParentSegment accepts one relative parent component: an ordinary
// safe path segment, or a literal forge hostname (which may carry an explicit
// port and would otherwise be rejected).
func validWorktreeParentSegment(segment string) bool {
	return validSafeSegment(segment) || repopath.IsForgeHost(segment)
}

func pathWithin(root, path string) bool { return worktreesecure.PathWithin(root, path) }

// addWorktreeAtSecureDestination asks Git to create the checkout beneath a
// fresh private staging directory, then publishes it with renameat between
// O_NOFOLLOW directory descriptors. The child helper checks that the held
// stage remains under the original operation directory before and after Git;
// a later rename cannot redirect descriptor-relative publication, and a
// detected escape is rolled back through the held stage descriptor.
func addWorktreeAtSecureDestination(ctx context.Context, request securePublicationRequest) error {
	ops := request.ops.withDefaults()
	canonical, operationRoot, operationDirectory := request.canonical, request.operationRoot, request.operationDirectory
	parent, repository, branch, base := request.parent, request.repository, request.branch, request.base
	baseRevision, branchExists := request.baseRevision, request.branchExists
	if request.pinned != "" {
		baseRevision = request.pinned
	}
	beforeAdd := request.hooks.beforeAdd
	afterStageDirectoryCreated := request.hooks.afterStageDirectoryCreated
	afterStageValidation := request.hooks.afterStageValidation
	afterStageVerification := request.hooks.afterStageVerification
	afterDestinationValidation := request.hooks.afterDestinationValidation
	afterCheckoutAuthorization := request.hooks.afterCheckoutAuthorization
	afterCheckoutMove := request.hooks.afterCheckoutMove
	afterPublishedAuthorization := request.hooks.afterPublishedAuthorization
	afterRegistrationLockAcquired := request.hooks.afterRegistrationLockAcquired
	afterRepair := request.hooks.afterRepair
	beforeStagedWorktreeOpen := request.hooks.beforeStagedWorktreeOpen
	afterStagedAdd, beforeRepair := request.hooks.afterStagedAdd, request.hooks.beforeRepair
	publication := request.publication
	if publication == nil {
		return fmt.Errorf("created worktree publication receipt is required")
	}
	*publication = nil
	expectedBranchTip := ""
	if !branchExists {
		expectedBranchTip = baseRevision
		if !isGitObjectID(expectedBranchTip) {
			return fmt.Errorf("create feature branch from origin/%s: verified base commit is invalid", base)
		}
	}
	operationFD := int(operationDirectory.Fd())
	trustedOperationRoot, err := ops.securePath(ctx, operationDirectory)
	if err != nil {
		return fmt.Errorf("resolve secure worktree operation directory: %w", err)
	}
	registrationsBefore, err := ops.registrations(ctx, canonical)
	if err != nil {
		return err
	}
	// parent is the slash-separated relative directory the checkout sits below
	// ("github.com/acme" in central mode, "acme" for a legacy clone). An empty
	// parent publishes the checkout directly below the operation root, which is
	// the repository-local layout.
	ownerDirectory, ownerPath, err := ops.openParent(operationDirectory, operationRoot, parent)
	if err != nil {
		return err
	}
	defer func() { _ = ownerDirectory.Close() }()
	ownerFD := int(ownerDirectory.Fd())
	if err := requireAbsentNoFollowChild(ownerFD, repository); err != nil {
		return err
	}
	var stageName string
	stageName, err = ops.makeStage(operationDirectory, repository, parent == "")
	if err != nil {
		return fmt.Errorf("create secure worktree staging directory: %w", err)
	}
	var stageIdentity secureDirectoryIdentity
	stageIdentityKnown := false
	preserveStageReplacement := false
	// Install cleanup before opening or wrapping the stage descriptor. A
	// failure in either step must not strand a private stage directory.
	defer func() {
		if stageIdentityKnown && !preserveStageReplacement {
			_ = quarantineStageDirectoryByIdentityAt(operationDirectory, stageIdentity)
		}
	}()
	stageIdentity, err = ops.stageIdentity(operationFD, stageName)
	if err != nil {
		return fmt.Errorf("inspect secure worktree staging directory: %w", err)
	}
	stageIdentityKnown = true
	if afterStageDirectoryCreated != nil {
		afterStageDirectoryCreated()
	}
	stageRoot := filepath.Join(operationRoot, stageName)
	stageDirectory, err := ops.openDirectory(operationFD, stageName, "wb-worktree-stage",
		"open secure worktree staging directory", "wrap secure worktree staging directory")
	if err != nil {
		return err
	}
	defer func() { _ = stageDirectory.Close() }()
	defer func() {
		if !preserveStageReplacement {
			_ = quarantineMatchingStageDirectoryAt(operationDirectory, stageDirectory)
		}
	}()
	var releaseRegistrationLock func() error
	rollback := func(creationErr error, finalPath string, checkoutDirectory *os.File) error {
		if checkoutDirectory != nil && !directoryEntryStillMatches(stageDirectory, "checkout", checkoutDirectory) {
			preserveStageReplacement = true
		}
		if releaseRegistrationLock != nil {
			if releaseErr := releaseRegistrationLock(); releaseErr != nil {
				creationErr = fmt.Errorf("%w; release repository registration lock before rollback: %v", creationErr, releaseErr)
			}
		}
		cleanupCtx, cancel := rollbackContext(ctx)
		defer cancel()
		if cleanupErr := ops.rollbackCreated(cleanupCtx, canonical, stageDirectory, checkoutDirectory, registrationsBefore, finalPath, branch, expectedBranchTip); cleanupErr != nil {
			return fmt.Errorf("%w; rollback incomplete worktree creation: %v", creationErr, cleanupErr)
		}
		return creationErr
	}
	if beforeAdd != nil {
		beforeAdd()
	}
	if !ops.matches(stageRoot, stageDirectory) {
		return rollback(fmt.Errorf("secure staging directory path changed during creation; refusing redirected checkout"), "", nil)
	}
	if afterStageValidation != nil {
		afterStageValidation()
	}
	// Git updates the shared .git/worktrees registry during both `worktree add`
	// and `worktree repair`. Per-task locks do not cover different task slugs,
	// so serialize the complete add -> publish -> repair -> verify transaction
	// repository-wide. Releasing between add and repair would expose Git's
	// temporary stage registration to a sibling creator.
	registrationLock, err := ops.acquireLock(canonical)
	if err != nil {
		return rollback(fmt.Errorf("acquire repository registration lock: %w", err), "", nil)
	}
	releaseRegistrationLock = func() error {
		if registrationLock == nil {
			return nil
		}
		releaseErr := ops.releaseLock(registrationLock)
		registrationLock = nil
		return releaseErr
	}
	rollbackRegistrationLock := func() {
		_ = releaseRegistrationLock()
	}
	defer rollbackRegistrationLock()
	if afterRegistrationLockAcquired != nil {
		afterRegistrationLockAcquired()
	}
	addErr := ops.gitAdd(ctx, canonical, trustedOperationRoot, stageDirectory, branch, baseRevision, branchExists)
	if addErr != nil {
		return rollback(fmt.Errorf("create staged worktree: %w", addErr), "", nil)
	}
	if beforeStagedWorktreeOpen != nil {
		beforeStagedWorktreeOpen()
	}
	checkoutDirectory, err := ops.openDirectory(int(stageDirectory.Fd()), "checkout", "wb-worktree-staged-checkout",
		"open staged worktree checkout", "wrap staged worktree checkout")
	if err != nil {
		return rollback(err, "", nil)
	}
	defer func() { _ = checkoutDirectory.Close() }()
	if afterStagedAdd != nil {
		if err := afterStagedAdd(); err != nil {
			return rollback(fmt.Errorf("create staged worktree: %w", err), "", checkoutDirectory)
		}
	}
	if err := ops.verifyStage(ctx, stageDirectory, trustedOperationRoot); err != nil {
		return rollback(fmt.Errorf("verify secure staging directory before publish: %w", err), "", checkoutDirectory)
	}
	if afterStageVerification != nil {
		afterStageVerification()
	}
	if !ops.matches(ownerPath, ownerDirectory) {
		return rollback(fmt.Errorf("secure worktree owner path changed during creation; refusing redirected checkout"), "", checkoutDirectory)
	}
	if afterDestinationValidation != nil {
		afterDestinationValidation()
	}
	finalDirectory, err := ops.move(stageDirectory, "checkout", ownerDirectory, repository, checkoutDirectory, afterCheckoutAuthorization, afterCheckoutMove)
	if err != nil {
		if finalDirectory != nil || errors.Is(err, errDirectoryMoveIdentityChanged) {
			if finalDirectory != nil {
				_ = finalDirectory.Close()
			}
			preserveStageReplacement = true
			return fmt.Errorf("publish secure worktree entered an ambiguous replacement state; preserved both paths for recovery: %w", err)
		}
		return rollback(fmt.Errorf("publish secure worktree: %w", err), "", checkoutDirectory)
	}
	defer func() { _ = finalDirectory.Close() }()
	finalPath := filepath.Join(ownerPath, repository)
	rollbackPublished := func(creationErr error) error {
		stagedDirectory, rollbackErr := ops.move(ownerDirectory, repository, stageDirectory, "checkout", finalDirectory, nil)
		if rollbackErr != nil {
			if stagedDirectory != nil {
				_ = stagedDirectory.Close()
			}
			if errors.Is(rollbackErr, errDirectoryMoveIdentityChanged) {
				preserveStageReplacement = true
				return fmt.Errorf("%w; published checkout rollback entered an ambiguous replacement state; preserved both paths for recovery: %v", creationErr, rollbackErr)
			}
			return rollback(fmt.Errorf("%w; roll back published checkout: %v", creationErr, rollbackErr), finalPath, nil)
		}
		defer func() { _ = stagedDirectory.Close() }()
		return rollback(creationErr, finalPath, stagedDirectory)
	}
	if !ops.matches(ownerPath, ownerDirectory) {
		return rollbackPublished(fmt.Errorf("secure worktree owner path changed after publish; refusing redirected checkout"))
	}
	if !ops.matches(finalPath, finalDirectory) {
		return rollbackPublished(fmt.Errorf("published worktree path changed before repair; refusing redirected checkout"))
	}
	var repairErr error
	if beforeRepair != nil {
		repairErr = beforeRepair()
	} else {
		if afterPublishedAuthorization != nil {
			afterPublishedAuthorization()
		}
		repairErr = ops.repair(ctx, canonical, ownerDirectory, finalDirectory, ownerPath, finalPath)
	}
	if repairErr != nil {
		return rollbackPublished(fmt.Errorf("repair published worktree metadata: %w", repairErr))
	}
	if afterRepair != nil {
		afterRepair()
	}
	if err := ops.verifyPublished(ctx, canonical, registrationsBefore, ownerPath, ownerDirectory, finalPath, finalDirectory, branch); err != nil {
		return rollbackPublished(fmt.Errorf("verify published worktree after repair: %w", err))
	}
	if releaseErr := releaseRegistrationLock(); releaseErr != nil {
		return rollbackPublished(fmt.Errorf("release repository registration lock: %w", releaseErr))
	}
	retainedOwner, err := ops.duplicate(ownerDirectory, "wb-created-owner")
	if err != nil {
		return rollbackPublished(fmt.Errorf("retain published worktree owner: %w", err))
	}
	retainedWorktree, err := ops.duplicate(finalDirectory, "wb-created-worktree")
	if err != nil {
		_ = retainedOwner.Close()
		return rollbackPublished(fmt.Errorf("retain published worktree identity: %w", err))
	}
	headSHA, err := ops.head(ctx, canonical, branch)
	if err != nil {
		_ = retainedWorktree.Close()
		_ = retainedOwner.Close()
		return rollbackPublished(fmt.Errorf("retain published branch head %q: %w", branch, err))
	}
	if !isGitObjectID(headSHA) {
		_ = retainedWorktree.Close()
		_ = retainedOwner.Close()
		return rollbackPublished(fmt.Errorf("retain published branch head %q: Git returned invalid commit %q", branch, headSHA))
	}
	if request.pinned != "" && headSHA != request.pinned {
		_ = retainedWorktree.Close()
		_ = retainedOwner.Close()
		return rollbackPublished(fmt.Errorf("branch %q has commit %s, expected %s", branch, headSHA, request.pinned))
	}
	*publication = &createdWorktreePublication{
		ownerDirectory: retainedOwner, worktreeDirectory: retainedWorktree,
		registrationsBefore: registrationsBefore, finalPath: finalPath,
		branch: branch, expectedBranchTip: expectedBranchTip,
		branchCreated: expectedBranchTip != "", headSHA: headSHA,
	}
	return nil
}

func duplicateDirectoryDescriptor(directory *os.File, name string) (*os.File, error) {
	return worktreesecure.DuplicateDirectoryDescriptor(directory, name)
}

// gitWorktreeAddFromStageDirectory starts a private WB child with the stage,
// canonical root, and canonical Git directory capabilities. The child derives
// the Git target from the held stage only after containment validation, enters
// the held canonical root, and supplies Git's GIT_DIR through the inherited
// `.git` descriptor. Neither end of the handoff gives Git lexical authority.
func gitWorktreeAddFromStageDirectory(
	ctx context.Context,
	canonical *canonicalRepository,
	trustedOperationRoot string,
	stageDirectory *os.File,
	branch, baseRevision string,
	branchExists bool,
) error {
	return gitWorktreeAddFromStageDirectoryWithExecutable(ctx, canonical, trustedOperationRoot, stageDirectory, branch, baseRevision, branchExists, trustedGitExecutable)
}

func gitWorktreeAddFromStageDirectoryWithExecutable(
	ctx context.Context,
	canonical *canonicalRepository,
	trustedOperationRoot string,
	stageDirectory *os.File,
	branch, baseRevision string,
	branchExists bool,
	resolveGitExecutable func() (string, error),
) error {
	gitExecutable, err := resolveGitExecutable()
	if err != nil {
		return err
	}
	if err := canonical.authorizeForGit(); err != nil {
		return err
	}
	output, err := runSecureStageCanonicalGitHelper(ctx, stageDirectory, canonical, trustedOperationRoot, gitExecutable, branch, baseRevision, branchExists)
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			detail = err.Error()
		}
		return fmt.Errorf("git worktree add in secure staging directory: %s", detail)
	}
	return nil
}

// trustedGitExecutableFn is the resolution step behind trustedGitExecutable.
// Platform resolution memoizes its outcome in a sync.Once, so without this seam
// a test cannot reach the path where Git is unavailable at all.
var trustedGitExecutableFn = platformTrustedGitExecutable

func trustedGitExecutable() (string, error) {
	return trustedGitExecutableFn()
}

// branchValidationError reports why a branch name cannot be used, separating a
// name Git rejects from Git itself being unusable.
//
// validBranch collapses both causes into false, so a caller that reported only
// "invalid base branch" blamed the name even when the resolver had failed
// outright. That is exactly backwards for the case that matters most: "main" is
// always a valid name, so the message sends the reader hunting for a branch
// configuration typo while the real fault is that no Git executable could be
// resolved. Observed when an unaccepted Xcode licence made
// `/usr/bin/xcrun --find git` fail, which surfaced to the user as
// `invalid base branch "main"` on the pre-push path.
func branchValidationError(ctx context.Context, kind, branch string) error {
	if validBranch(ctx, branch) {
		return nil
	}
	if _, err := trustedGitExecutable(); err != nil {
		return fmt.Errorf("cannot validate %s %q: %w", kind, branch, err)
	}
	return fmt.Errorf("invalid %s %q", kind, branch)
}

func worktreeAddArguments(checkout, branch, baseRevision string, branchExists bool) []string {
	args := []string{"worktree", "add", "--quiet"}
	if branchExists {
		args = append(args, checkout, branch)
	} else {
		args = append(args, "-b", branch, checkout, baseRevision)
	}
	return args
}

const (
	secureStageCheckArgument = "--check"
	secureStagePathArgument  = "--path"
)

// secureHelperExecutable preserves the lookup diagnostics shared by the
// retained-descriptor child protocols. Resolution precedes any child launch.
func secureHelperExecutable(resolve func() (string, error), role string) (string, error) {
	executable, err := resolve()
	if err != nil {
		return "", fmt.Errorf("locate WB %s helper: %w", role, err)
	}
	return executable, nil
}

func runSecureStageHelper(ctx context.Context, stageDirectory *os.File, args ...string) ([]byte, error) {
	return runSecureStageHelperWithExecutable(ctx, stageDirectory, os.Executable, args...)
}

func runSecureStageHelperWithExecutable(ctx context.Context, stageDirectory *os.File, resolveExecutable func() (string, error), args ...string) ([]byte, error) {
	executable, err := secureHelperExecutable(resolveExecutable, "secure staging")
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, executable, append([]string{SecureStageGitHelperArgument}, args...)...)
	command.Env = console.Env()
	command.ExtraFiles = []*os.File{stageDirectory}
	if len(args) == 1 && args[0] == secureStagePathArgument {
		var diagnostic bytes.Buffer
		command.Stderr = &diagnostic
		output, err := command.Output()
		if err != nil {
			return append(output, diagnostic.Bytes()...), err
		}
		if diagnostic.Len() != 0 {
			_, _ = os.Stderr.Write(diagnostic.Bytes())
		}
		return output, nil
	}
	return command.CombinedOutput()
}

func runSecureStageCanonicalGitHelper(
	ctx context.Context,
	stageDirectory *os.File,
	canonical *canonicalRepository,
	trustedOperationRoot, gitExecutable, branch, baseRevision string,
	branchExists bool,
) ([]byte, error) {
	return runSecureStageCanonicalGitHelperWithExecutable(ctx, stageDirectory, canonical, trustedOperationRoot, gitExecutable, branch, baseRevision, branchExists, os.Executable)
}

func runSecureStageCanonicalGitHelperWithExecutable(
	ctx context.Context,
	stageDirectory *os.File,
	canonical *canonicalRepository,
	trustedOperationRoot, gitExecutable, branch, baseRevision string,
	branchExists bool,
	resolveExecutable func() (string, error),
) ([]byte, error) {
	executable, err := secureHelperExecutable(resolveExecutable, "secure staged canonical Git")
	if err != nil {
		return nil, err
	}
	exists := "0"
	if branchExists {
		exists = "1"
	}
	command := exec.CommandContext(ctx, executable, SecureStageCanonicalGitHelperArgument, trustedOperationRoot, canonical.path, gitExecutable, branch, baseRevision, exists)
	command.Env = secureHelperEnvironment(ctx)
	command.ExtraFiles = []*os.File{stageDirectory, canonical.root, canonical.common}
	return command.CombinedOutput()
}

func verifySecureStageDirectory(ctx context.Context, stageDirectory *os.File, trustedOperationRoot string) error {
	output, err := runSecureStageHelper(ctx, stageDirectory, secureStageCheckArgument, trustedOperationRoot)
	if err == nil {
		return nil
	}
	detail := strings.TrimSpace(string(output))
	if detail == "" {
		detail = err.Error()
	}
	return fmt.Errorf("secure staging directory escaped its operation root: %s", detail)
}

func secureDirectoryPath(ctx context.Context, directory *os.File) (string, error) {
	output, err := runSecureStageHelper(ctx, directory, secureStagePathArgument)
	return admitSecureDirectoryPath(output, err)
}

func admitSecureDirectoryPath(output []byte, err error) (string, error) {
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if detail == "" {
			detail = err.Error()
		}
		return "", fmt.Errorf("derive held directory path: %s", detail)
	}
	path := filepath.Clean(strings.TrimSpace(string(output)))
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("held directory path is not absolute: %q", path)
	}
	return path, nil
}

// RunSecureStageGitHelper is the child-side half of a secure worktree add.
// The caller passes the stage directory in fd 3 via exec.Cmd.ExtraFiles. This
// child alone changes its current directory from that immutable descriptor,
// then runs Git with only the already-constructed arguments supplied by its
// parent. It returns an ordinary process exit code for cmd/wb's early main
// dispatch and for the worktrees package's test helper.
func RunSecureStageGitHelper(args []string) int {
	return runSecureStageGitHelperWithOps(args, defaultSecureHelperOps())
}

func runSecureStageGitHelperWithOps(args []string, ops secureHelperOps) int {
	stageDirectory := os.NewFile(uintptr(3), "wb-worktree-stage")
	defer func() { _ = stageDirectory.Close() }()
	if err := ops.chdir(int(stageDirectory.Fd())); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure stage helper: enter inherited stage directory: %v\n", err)
		return 1
	}
	if len(args) == 0 {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure stage helper: missing operation")
		return 1
	}
	switch args[0] {
	case secureStagePathArgument:
		if len(args) != 1 {
			_, _ = fmt.Fprintln(os.Stderr, "wb secure stage helper: invalid path arguments")
			return 1
		}
		path, err := ops.getwd()
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "wb secure stage helper: determine held directory: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintln(os.Stdout, filepath.Clean(path))
		return 0
	case secureStageCheckArgument:
		if len(args) != 2 {
			_, _ = fmt.Fprintln(os.Stderr, "wb secure stage helper: invalid containment check arguments")
			return 1
		}
		return verifySecureStageContainment(args[1])
	}
	if len(args) < 3 || !filepath.IsAbs(args[1]) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure stage helper: invalid Git handoff arguments")
		return 1
	}
	if code := verifySecureStageContainment(args[0]); code != 0 {
		return code
	}
	command := exec.Command(args[1], args[2:]...)
	command.Env = console.Env()
	output, err := command.CombinedOutput()
	if len(output) > 0 {
		_, _ = os.Stderr.Write(output)
	}
	if err == nil {
		return verifySecureStageContainment(args[0])
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	_, _ = fmt.Fprintf(os.Stderr, "wb secure stage helper: run git: %v\n", err)
	return 1
}

// RunSecureStageCanonicalGitHelper is the last authority before Git creates a
// staged checkout. FD 3 is the private stage, FD 4 is the canonical root, and
// FD 5 is its `.git` directory. The stage target is derived only after the
// inherited stage passes containment; Git itself receives the inherited `.git`
// directory through GIT_DIR instead of resolving a lexical canonical path.
func RunSecureStageCanonicalGitHelper(args []string) int {
	return runSecureStageCanonicalGitHelperWithOps(args, defaultSecureHelperOps())
}

func runSecureStageCanonicalGitHelperWithOps(args []string, ops secureHelperOps) int {
	if len(args) != 6 || !filepath.IsAbs(args[0]) || !filepath.IsAbs(args[1]) || args[5] != "0" && args[5] != "1" {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure staged canonical helper: invalid arguments")
		return 1
	}
	stage := os.NewFile(uintptr(3), "wb-worktree-stage")
	canonical := os.NewFile(uintptr(4), "wb-canonical-root")
	common := os.NewFile(uintptr(5), "wb-canonical-git-directory")
	defer func() { _ = stage.Close() }()
	defer func() { _ = canonical.Close() }()
	defer func() { _ = common.Close() }()
	if err := ops.chdir(int(stage.Fd())); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure staged canonical helper: enter inherited stage: %v\n", err)
		return 1
	}
	if code := verifySecureStageContainment(args[0]); code != 0 {
		return code
	}
	stagePath, err := ops.getwd()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure staged canonical helper: derive held stage path: %v\n", err)
		return 1
	}
	if err := ops.chdir(int(canonical.Fd())); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure staged canonical helper: enter inherited canonical root: %v\n", err)
		return 1
	}
	if !directoryStillMatches(args[1], canonical) || !directoryEntryStillMatches(canonical, ".git", common) {
		_, _ = fmt.Fprintln(os.Stderr, "wb secure staged canonical helper: canonical Git directory changed before Git operation")
		return 1
	}
	if err := ops.chdir(int(common.Fd())); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure staged canonical helper: enter inherited Git directory: %v\n", err)
		return 1
	}
	gitArgs := worktreeAddArguments(filepath.Join(filepath.Clean(stagePath), "checkout"), args[3], args[4], args[5] == "1")
	// Git needs to write only inside the retained stage (including its scoped
	// TMPDIR), never elsewhere in the operation root.
	writeRoots := []gitFilesystemCapabilityRoot{
		gitFilesystemCapabilityRoot{path: stagePath, directory: stage},
		gitFilesystemCapabilityRoot{path: args[1], directory: canonical},
	}
	return runSecureGitHelper("wb secure staged canonical helper", args[1], writeRoots, args[2], gitArgs, gitEnvironmentWithHeldGitDir(stagePath))
}

func verifySecureStageContainment(trustedOperationRoot string) int {
	workingDirectory, err := os.Getwd()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure stage helper: determine staging directory: %v\n", err)
		return 1
	}
	workingDirectory = filepath.Clean(workingDirectory)
	trustedOperationRoot = filepath.Clean(trustedOperationRoot)
	if workingDirectory == trustedOperationRoot || !pathWithin(trustedOperationRoot, workingDirectory) {
		_, _ = fmt.Fprintf(os.Stderr, "wb secure stage helper: staging directory %s is outside trusted operation root %s\n", workingDirectory, trustedOperationRoot)
		return 1
	}
	return 0
}

func verifyPublishedWorktree(
	ctx context.Context,
	canonical *canonicalRepository,
	registrationsBefore map[string]bool,
	ownerPath string,
	ownerDirectory *os.File,
	finalPath string,
	finalDirectory *os.File,
	branch string,
) error {
	if !directoryStillMatches(ownerPath, ownerDirectory) {
		return fmt.Errorf("secure worktree owner path changed during repair")
	}
	if !directoryStillMatches(finalPath, finalDirectory) {
		return fmt.Errorf("published worktree path changed during repair")
	}
	registered, err := registeredWorktreePathsCanonical(ctx, canonical)
	if err != nil {
		return err
	}
	// A different task may be creating another worktree for this same
	// canonical repository concurrently. Both repairs legitimately add an
	// independent registration; require preservation of the baseline and this
	// exact publication, rather than a global cardinality that races siblings.
	for path := range registrationsBefore {
		// Another task may be between `git worktree add` and its
		// descriptor-safe publish. Its temporary stage is deliberately not a
		// durable registration: Git repair is allowed to replace that pathname
		// with the task's final checkout. The other task validates its own final
		// path before it succeeds, while established registrations below remain
		// mandatory here.
		if isWorktreeStagingDirectory(filepath.Base(filepath.Dir(path))) {
			continue
		}
		if !registered[path] {
			return fmt.Errorf("existing worktree registration disappeared during repair: %s", path)
		}
	}
	if !registered[filepath.Clean(finalPath)] {
		return fmt.Errorf("published worktree is not registered at %s", finalPath)
	}
	registeredBranch, err := registeredWorktreeBranchCanonical(ctx, canonical, finalPath)
	if err != nil {
		return err
	}
	if registeredBranch != "refs/heads/"+branch {
		return fmt.Errorf("published worktree registration branch is %q, want refs/heads/%s", registeredBranch, branch)
	}
	return nil
}

// openAbsoluteDirectoryNoFollow walks an absolute directory path one segment
// at a time from an already-open filesystem root. Unlike os.MkdirAll followed
// by os.Open, no unresolved home ancestor can be substituted between creation
// and the first descriptor open. The returned descriptor remains valid even
// if a later pathname swap makes the lexical spelling unsafe.
//
// The walk's own fd-relative opens go through secureopen.Real, the
// production Opener; openAbsoluteDirectoryNoFollowWith below takes an
// explicit Opener so a test can substitute secureopen.Fake instead, the
// seam spec/plans/coverage-to-100 lane cov-seam-fs added.
func openAbsoluteDirectoryNoFollow(path string, create bool) (*os.File, error) {
	return worktreesecure.OpenAbsoluteDirectoryNoFollow(path, create)
}

// openDirectoryAtNoFollow returns one owned child directory handle. The
// caller supplies exact open diagnostics and retains responsibility for
// path identity checks and the returned handle's lifetime.
func openDirectoryAtNoFollow(parentFD int, name, descriptorName, openContext, _ string) (*os.File, error) {
	return worktreesecure.OpenDirectoryAtNoFollow(parentFD, name, descriptorName, openContext)
}

func openAbsoluteDirectoryNoFollowWith(opener secureopen.Opener, path string, create bool) (*os.File, error) {
	return worktreesecure.OpenAbsoluteDirectoryNoFollowWith(opener, path, create)
}

// OpenOperationLockDirectory opens a persistent operation directory without
// following any ancestor symlink. Callers retain the descriptor and use it for
// the whole lock lifetime, so a later pathname replacement cannot redirect a
// release or reclaim operation.
func OpenOperationLockDirectory(path string) (*os.File, error) {
	return openAbsoluteDirectoryNoFollow(path, true)
}

// makeSecureStageDirectory claims a previously retired, empty WB stage before
// creating a new one. Claiming is identity-bound and no-replace: an entry
// merely named like a retirement is never removed or overwritten. Successful
// operations therefore converge on a reusable bounded pool instead of adding
// one inert stage directory forever.
func makeSecureStageDirectory(parent *os.File) (string, error) {
	if name, claimed, err := claimRetiredStageDirectory(parent, ".wb-stage-", ".wb-retired-stage-"); err != nil {
		return "", err
	} else if claimed {
		return name, nil
	}
	return makeUniqueStageDirectoryAt(int(parent.Fd()), ".wb-stage-", "create collision-free secure staging directory", randomHexToken)
}

// makeUniqueStageDirectoryAt reserves a fresh private stage after the caller
// has tried its own retired-stage policy. The token source is invocation-local
// so collision exhaustion can be exercised without changing global randomness.
func makeUniqueStageDirectoryAt(parentFD int, prefix, exhaustedMessage string, token func(int) string) (string, error) {
	for attempt := 0; attempt < 16; attempt++ {
		name := prefix + token(16)
		if err := unix.Mkdirat(parentFD, name, 0o700); err == nil {
			return name, nil
		} else if !errors.Is(err, unix.EEXIST) {
			return "", err
		}
	}
	return "", fmt.Errorf("%s", exhaustedMessage)
}

func taskBoundLocalStagePrefix(task string) string {
	sum := sha256.Sum256([]byte(task))
	return fmt.Sprintf(".wb-stage-task-%x-", sum[:12])
}

func taskBoundLocalRetiredStagePrefix(task string) string {
	sum := sha256.Sum256([]byte(task))
	return fmt.Sprintf(".wb-retired-stage-task-%x-", sum[:12])
}

func isTaskBoundLocalStageCheckout(path, task string) bool {
	return strings.HasPrefix(filepath.Base(filepath.Dir(path)), taskBoundLocalStagePrefix(task)) && filepath.Base(path) == "checkout"
}

func makeTaskBoundLocalStageDirectory(parent *os.File, task string) (string, error) {
	if !validSafeSegment(task) {
		return "", fmt.Errorf("invalid local stage task %q", task)
	}
	activePrefix := taskBoundLocalStagePrefix(task)
	if name, claimed, err := claimRetiredStageDirectory(parent, activePrefix, taskBoundLocalRetiredStagePrefix(task)); err != nil {
		return "", err
	} else if claimed {
		return name, nil
	}
	return makeUniqueStageDirectoryAt(int(parent.Fd()), activePrefix, "create collision-free task-bound local stage", randomHexToken)
}

// recoverTaskBoundLocalStage publishes only the exact stage left by this task.
// Git registration and branch identity corroborate the stage before its
// descriptor-relative move; an ambiguous or substituted stage is preserved.
func recoverTaskBoundLocalStage(ctx context.Context, canonical *canonicalRepository, root, task, branch string) (bool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	rootDirectory, err := openAbsoluteDirectoryNoFollow(root, false)
	if err != nil {
		return false, err
	}
	defer func() { _ = rootDirectory.Close() }()
	var checkout string
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), taskBoundLocalStagePrefix(task)) {
			continue
		}
		candidate := filepath.Join(root, entry.Name(), "checkout")
		registered, regErr := registeredBranchNameCanonical(ctx, canonical, candidate)
		if regErr != nil || registered != branch {
			// A crash before Git add leaves an empty task-bound stage. Retire it
			// descriptor-relatively so the next create does not inherit a blocker.
			retireEmptyLocalStageAt(rootDirectory, entry.Name())
			continue
		}
		if checkout != "" {
			return false, fmt.Errorf("multiple task-bound local stages require explicit recovery for task %q", task)
		}
		checkout = candidate
	}
	if checkout == "" {
		return false, nil
	}
	final := filepath.Join(root, task)
	if exists, err := directoryExistsNoFollow(final); err != nil || exists {
		if err != nil {
			return false, err
		}
		return false, fmt.Errorf("local recovery destination already exists: %s", final)
	}
	if _, err := moveWorktree(ctx, canonical.path, root, checkout, final, worktreeMoveHooks{}); err != nil {
		return false, fmt.Errorf("recover task-bound local stage: %w", err)
	}
	stageName := filepath.Base(filepath.Dir(checkout))
	retireEmptyLocalStageAt(rootDirectory, stageName)
	return true, nil
}

// retireEmptyLocalStageAt best-effort retires an empty stage through the held
// parent without following a symlink at the current entry name.
func retireEmptyLocalStageAt(rootDirectory *os.File, name string) {
	stage, err := worktreesecure.OpenDirectoryAtNoFollow(int(rootDirectory.Fd()), name, "wb-local-stage-retirement", "open local stage for retirement")
	if err != nil {
		return
	}
	defer func() { _ = stage.Close() }()
	empty, err := directoryEmpty(stage)
	if err == nil && empty {
		_ = quarantineMatchingStageDirectoryAt(rootDirectory, stage)
	}
}

type retiredStageClaimOps struct {
	empty func(*os.File) (bool, error)
	claim func(*os.File, string, *os.File, string) (*os.File, string, error)
}

func claimRetiredStageDirectory(parent *os.File, activePrefix, retiredPrefix string) (name string, claimed bool, err error) {
	return claimRetiredStageDirectoryWith(parent, activePrefix, retiredPrefix, retiredStageClaimOps{
		empty: directoryEmpty,
		claim: quarantineDirectoryEntryNamed,
	})
}

func claimRetiredStageDirectoryWith(parent *os.File, activePrefix, retiredPrefix string, ops retiredStageClaimOps) (name string, claimed bool, err error) {
	if _, err := parent.Seek(0, 0); err != nil {
		return "", false, fmt.Errorf("rewind secure staging parent for retirement reap: %w", err)
	}
	entries, err := parent.ReadDir(-1)
	if err != nil {
		return "", false, fmt.Errorf("read secure staging parent for retirement reap: %w", err)
	}
	for _, entry := range entries {
		if !isMatchingRetiredStageDirectory(entry.Name(), retiredPrefix) {
			continue
		}
		retired, openErr := worktreesecure.OpenDirectoryAtNoFollow(int(parent.Fd()), entry.Name(), "wb-retired-stage-claim", "open retired staging directory "+entry.Name())
		if openErr != nil {
			continue
		}
		empty, emptyErr := ops.empty(retired)
		if emptyErr != nil {
			_ = retired.Close()
			return "", false, fmt.Errorf("inspect retired staging directory %s: %w", entry.Name(), emptyErr)
		}
		if !empty {
			_ = retired.Close()
			continue
		}
		moved, name, moveErr := ops.claim(parent, entry.Name(), retired, activePrefix)
		_ = retired.Close()
		if moveErr != nil {
			if moved != nil {
				_ = moved.Close()
			}
			if errors.Is(moveErr, errDirectoryMoveIdentityChanged) {
				return "", false, fmt.Errorf("reclaim retired staging directory %s: %w", entry.Name(), moveErr)
			}
			continue // A stale or collision-exhausted candidate stays untouched; inspect siblings.
		}
		_ = moved.Close()
		return name, true, nil
	}
	return "", false, nil
}

func directoryEmpty(directory *os.File) (bool, error) {
	return worktreesecure.DirectoryEmpty(directory)
}

func openOrCreateNoFollowDirectory(parentFD int, name string) (int, error) {
	return worktreesecure.OpenOrCreateNoFollowDirectory(parentFD, name)
}

func requireAbsentNoFollowChild(parentFD int, name string) error {
	return worktreesecure.RequireAbsentNoFollowChild(parentFD, name)
}

func directoryStillMatches(path string, directory *os.File) bool {
	return worktreesecure.DirectoryStillMatches(path, directory)
}

func directoryEntryStillMatches(parent *os.File, name string, directory *os.File) bool {
	return worktreesecure.DirectoryEntryStillMatches(parent, name, directory)
}

var errDirectoryMoveIdentityChanged = worktreesecure.ErrDirectoryMoveIdentityChanged

// moveExpectedDirectoryNoReplace moves a retained directory entry without
// replacing a destination. It verifies both halves after the no-replace move:
// the destination must be the expected descriptor and the old source name
// must still be absent. If a second source insertion races the move, the
// expected directory may already be safely published at the destination but
// no rollback is allowed to touch either name; callers receive the retained
// descriptor plus errDirectoryMoveIdentityChanged and must preserve both.
func moveExpectedDirectoryNoReplace(fromDirectory *os.File, fromName string, toDirectory *os.File, toName string, expected *os.File, afterAuthorization func(), afterMove ...func()) (*os.File, error) {
	return worktreesecure.MoveExpectedDirectoryNoReplace(fromDirectory, fromName, toDirectory, toName, expected, renameNoReplace, afterAuthorization, afterMove...)
}

// moveExpectedDirectoryNoReplaceAuthorized is the error-returning form used
// when a caller has further descriptor-to-path authorization to perform in
// the last instant before renameat. The retained source/destination
// descriptors remain the mutation authority; the callback makes a changed
// public spelling fail closed rather than silently publishing through a
// stale namespace.
func moveExpectedDirectoryNoReplaceAuthorized(fromDirectory *os.File, fromName string, toDirectory *os.File, toName string, expected *os.File, authorize func() error, afterMove ...func()) (*os.File, error) {
	return worktreesecure.MoveExpectedDirectoryNoReplaceAuthorized(fromDirectory, fromName, toDirectory, toName, expected, renameNoReplace, authorize, afterMove...)
}

func noFollowChildAbsent(parentFD int, name string) (bool, error) {
	return worktreesecure.NoFollowChildAbsent(parentFD, name)
}

func quarantineDirectoryEntry(parent *os.File, name string, expected *os.File, prefix string) (*os.File, error) {
	moved, _, err := quarantineDirectoryEntryNamed(parent, name, expected, prefix)
	return moved, err
}

var errRetirementNameCollision = errors.New("create collision-free directory retirement name")

func quarantineDirectoryEntryNamed(parent *os.File, name string, expected *os.File, prefix string) (*os.File, string, error) {
	return quarantineDirectoryEntryNamedWith(parent, name, expected, prefix, randomHexToken, quarantineMoveDirectory)
}

func quarantineMoveDirectory(from *os.File, fromName string, to *os.File, toName string, expected *os.File, afterAuthorization func()) (*os.File, error) {
	return moveExpectedDirectoryNoReplace(from, fromName, to, toName, expected, afterAuthorization)
}

func quarantineDirectoryEntryNamedWith(parent *os.File, name string, expected *os.File, prefix string,
	token func(int) string,
	move func(*os.File, string, *os.File, string, *os.File, func()) (*os.File, error),
) (*os.File, string, error) {
	for attempt := 0; attempt < 16; attempt++ {
		retired := prefix + token(16)
		moved, err := move(parent, name, parent, retired, expected, nil)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			if moved != nil {
				_ = moved.Close()
			}
			return nil, "", err
		}
		return moved, retired, nil
	}
	return nil, "", errRetirementNameCollision
}

type secureDirectoryIdentity struct {
	device uint64
	inode  uint64
}

func secureDirectoryIdentityAt(parentFD int, name string) (secureDirectoryIdentity, error) {
	identity, err := worktreesecure.IdentityAt(parentFD, name)
	if err != nil {
		return secureDirectoryIdentity{}, err
	}
	return secureDirectoryIdentity{device: identity.Device(), inode: identity.Inode()}, nil
}

// quarantineStageDirectoryByIdentityAt moves the WB-created stage out of its
// active namespace without unlinking a pathname. POSIX has no unlink-by-inode
// primitive; a verify-then-rmdir sequence could therefore remove a later
// replacement. Empty WB-owned retirements are claimed by the identity-bound
// stage pool on a later operation; nonempty or substituted entries stay put.
func quarantineStageDirectoryByIdentityAt(operationDirectory *os.File, wanted secureDirectoryIdentity) error {
	if _, err := operationDirectory.Seek(0, 0); err != nil {
		return fmt.Errorf("rewind secure staging parent: %w", err)
	}
	entries, err := operationDirectory.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("read secure staging parent: %w", err)
	}
	for _, entry := range entries {
		var stat unix.Stat_t
		if statErr := unix.Fstatat(int(operationDirectory.Fd()), entry.Name(), &stat, unix.AT_SYMLINK_NOFOLLOW); statErr != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR {
			continue
		}
		if wanted.device != uint64(stat.Dev) || wanted.inode != uint64(stat.Ino) {
			continue
		}
		return quarantineStageDirectoryAt(operationDirectory, entry.Name(), wanted)
	}
	return nil
}

func quarantineMatchingStageDirectoryAt(operationDirectory, stageDirectory *os.File) error {
	return quarantineMatchingStageDirectoryAtWithRead(operationDirectory, stageDirectory, (*os.File).Stat)
}

func quarantineMatchingStageDirectoryAtWithRead(operationDirectory, stageDirectory *os.File, readHeldDirectory func(*os.File) (os.FileInfo, error)) error {
	held, err := readHeldDirectory(stageDirectory)
	if err != nil {
		return fmt.Errorf("inspect held staging directory: %w", err)
	}
	var heldStat unix.Stat_t
	if err := unix.Fstat(int(stageDirectory.Fd()), &heldStat); err != nil {
		return fmt.Errorf("inspect held staging directory identity: %w", err)
	}
	expected := secureDirectoryIdentity{device: uint64(heldStat.Dev), inode: uint64(heldStat.Ino)}
	if _, err := operationDirectory.Seek(0, 0); err != nil {
		return fmt.Errorf("rewind secure staging parent: %w", err)
	}
	entries, err := operationDirectory.ReadDir(-1)
	if err != nil {
		return fmt.Errorf("read secure staging parent: %w", err)
	}
	for _, entry := range entries {
		fd, openErr := unix.Openat(int(operationDirectory.Fd()), entry.Name(), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
		if openErr != nil {
			continue
		}
		candidate := os.NewFile(uintptr(fd), "wb-worktree-stage-cleanup")
		info, statErr := candidate.Stat()
		_ = candidate.Close()
		if statErr == nil && os.SameFile(held, info) {
			return quarantineStageDirectoryAt(operationDirectory, entry.Name(), expected)
		}
	}
	return nil
}

func quarantineStageDirectoryAt(operationDirectory *os.File, name string, expected secureDirectoryIdentity) error {
	stage, err := openDirectoryAtNoFollow(int(operationDirectory.Fd()), name, "wb-worktree-stage-quarantine",
		"open secure staging directory "+name+" for quarantine", "wrap secure staging directory "+name+" for quarantine")
	if err != nil {
		return err
	}
	defer func() { _ = stage.Close() }()
	actual, err := secureDirectoryIdentityAt(int(operationDirectory.Fd()), name)
	if err != nil || actual != expected {
		return fmt.Errorf("%w: secure staging directory %s changed before quarantine", errDirectoryMoveIdentityChanged, name)
	}
	retired, err := quarantineDirectoryEntry(operationDirectory, name, stage, retiredStagePrefixForActiveStage(name))
	if err != nil {
		return err
	}
	return retired.Close()
}

func retiredStagePrefixForActiveStage(name string) string {
	const activePrefix = ".wb-stage-task-"
	const retiredPrefix = ".wb-retired-stage-task-"
	if !strings.HasPrefix(name, activePrefix) {
		return ".wb-retired-stage-"
	}
	rest := strings.TrimPrefix(name, activePrefix)
	parts := strings.Split(rest, "-")
	if len(parts) != 2 || len(parts[0]) != 24 || len(parts[1]) != 32 || !isLowerHex(parts[0]) || !isLowerHex(parts[1]) {
		return ".wb-retired-stage-"
	}
	return retiredPrefix + parts[0] + "-"
}

func isLowerHex(value string) bool {
	for _, character := range value {
		if character >= '0' && character <= '9' {
			continue
		}
		if character >= 'a' && character <= 'f' {
			continue
		}
		return false
	}
	return value != ""
}

const rollbackCleanupTimeout = 30 * time.Second

func rollbackContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), rollbackCleanupTimeout)
}

// rollbackCreatedWorktree makes every creation failure converge on no active
// checkout under the held staging descriptor, no newly-created Git worktree
// registration, and no branch created by this attempt. The exact checkout is
// first moved into an inert retirement name; pathname deletion is deliberately
// avoided because it could remove a replacement inserted after authorization.
func rollbackCreatedWorktree(
	ctx context.Context,
	canonical *canonicalRepository,
	stageDirectory *os.File,
	checkoutDirectory *os.File,
	registrationsBefore map[string]bool,
	finalPath, branch, expectedBranchTip string,
) error {
	return rollbackCreatedWorktreeWith(ctx, canonical, stageDirectory, checkoutDirectory,
		registrationsBefore, finalPath, branch, expectedBranchTip, createGitRollbackPorts{})
}

type createGitRollbackPorts struct {
	quarantine   func(*os.File, *os.File) error
	acquireLock  func(*canonicalRepository) (*repositoryRegistrationLock, error)
	prune        func(context.Context, *canonicalRepository) error
	registered   func(context.Context, *canonicalRepository) (map[string]bool, error)
	deleteBranch func(context.Context, *canonicalRepository, string, string) error
	releaseLock  func(*repositoryRegistrationLock) error
}

func (ports createGitRollbackPorts) withDefaults() createGitRollbackPorts {
	if ports.quarantine == nil {
		ports.quarantine = quarantineSecureStageCheckout
	}
	if ports.acquireLock == nil {
		ports.acquireLock = func(c *canonicalRepository) (*repositoryRegistrationLock, error) {
			return acquireRepositoryRegistrationLock(c, time.Now, time.Sleep)
		}
	}
	if ports.prune == nil {
		ports.prune = func(ctx context.Context, c *canonicalRepository) error {
			_, err := gitCanonical(ctx, c, "worktree", "prune", "--expire", "now")
			return err
		}
	}
	if ports.registered == nil {
		ports.registered = registeredWorktreePathsCanonical
	}
	if ports.deleteBranch == nil {
		ports.deleteBranch = deleteCreatedBranchCanonical
	}
	if ports.releaseLock == nil {
		ports.releaseLock = func(lock *repositoryRegistrationLock) error { return lock.release() }
	}
	return ports
}

func rollbackCreatedWorktreeWith(
	ctx context.Context,
	canonical *canonicalRepository,
	stageDirectory *os.File,
	checkoutDirectory *os.File,
	registrationsBefore map[string]bool,
	finalPath, branch, expectedBranchTip string,
	ports createGitRollbackPorts,
) error {
	ports = ports.withDefaults()
	var failures []error
	if checkoutDirectory != nil {
		if err := ports.quarantine(stageDirectory, checkoutDirectory); err != nil {
			failures = append(failures, err)
			if errors.Is(err, errDirectoryMoveIdentityChanged) {
				// The checkout namespace is no longer unambiguous. In particular,
				// pruning or deleting the feature ref could damage the surviving
				// expected checkout or a successor. Preserve all Git state for
				// explicit recovery rather than making a path-based guess.
				return errors.Join(failures...)
			}
		}
	}
	registrationLock, lockErr := ports.acquireLock(canonical)
	if lockErr != nil {
		return errors.Join(append(failures, fmt.Errorf("acquire repository registration lock for rollback: %w", lockErr))...)
	}
	if err := ports.prune(ctx, canonical); err != nil {
		failures = append(failures, fmt.Errorf("prune incomplete worktree registration: %w", err))
	}
	registered, err := ports.registered(ctx, canonical)
	if err != nil {
		failures = append(failures, err)
	} else {
		for path := range registered {
			if !registrationsBefore[path] {
				failures = append(failures, fmt.Errorf("incomplete worktree remains registered at %s", path))
			}
		}
		if finalPath != "" && registered[filepath.Clean(finalPath)] {
			failures = append(failures, fmt.Errorf("incomplete worktree remains registered at %s", finalPath))
		}
	}
	if expectedBranchTip != "" {
		if err := ports.deleteBranch(ctx, canonical, branch, expectedBranchTip); err != nil {
			failures = append(failures, err)
		}
	}
	if releaseErr := ports.releaseLock(registrationLock); releaseErr != nil {
		failures = append(failures, fmt.Errorf("release repository registration lock after rollback: %w", releaseErr))
	}
	return errors.Join(failures...)
}

func recoverFailedCreatePublications(
	ctx context.Context,
	home string,
	options CreateOptions,
	attempts []createAttempt,
	publicationErr error,
) ([]CreateRecoveryOutcome, error) {
	return recoverFailedCreatePublicationsWith(ctx, home, options, attempts, publicationErr, createRecoveryPorts{})
}

type createRecoveryPorts struct {
	persistBacklog func(string, *lifecycleBacklogRecord, string) error
	rollback       func(context.Context, *canonicalRepository, preparedOperationRoot, *createdWorktreePublication) error
	sealClaim      func(string, lifecycleBacklogRecord) error
}

func (ports createRecoveryPorts) withDefaults() createRecoveryPorts {
	if ports.persistBacklog == nil {
		ports.persistBacklog = persistLifecycleBacklog
	}
	if ports.rollback == nil {
		ports.rollback = rollbackPublishedCreate
	}
	if ports.sealClaim == nil {
		ports.sealClaim = sealCreateFailureBacklogClaim
	}
	return ports
}

func recoverFailedCreatePublicationsWith(
	ctx context.Context,
	home string,
	options CreateOptions,
	attempts []createAttempt,
	publicationErr error,
	ports createRecoveryPorts,
) ([]CreateRecoveryOutcome, error) {
	ports = ports.withDefaults()
	outcomes := make([]CreateRecoveryOutcome, len(attempts))
	var failures []error
	for index := len(attempts) - 1; index >= 0; index-- {
		attempt := &attempts[index]
		result := attempt.plan.result
		outcome := CreateRecoveryOutcome{Result: result, WorkLog: attempt.workLog}
		if attempt.publication == nil {
			// The invocation only tried to attach a Work Log to a legacy,
			// pre-existing checkout. It did not publish this Git asset and must
			// never remove it as compensation.
			outcome.Result.Action = "recovery_required"
			outcome.RecoveryError = "Work Log publication failed for a pre-existing resumed checkout; Git state was preserved"
			outcomes[index] = outcome
			failures = append(failures, fmt.Errorf("%s: %s", result.Repository, outcome.RecoveryError))
			continue
		}
		outcome.HeadSHA = attempt.publication.headSHA
		listed := ListResult{
			Task: options.Operation, Repository: result.Repository,
			CanonicalDir: result.CanonicalDir, WorktreeDir: result.WorktreeDir,
			// The operation directory is WB_HOME coordination state. Durable
			// recovery must retain the physical placement where the checkout was
			// published, or validation rejects a repository-local record and loses
			// the rollback receipt needed to resume safely.
			WorktreesRoot: attempt.plan.placement.Root,
			Local:         attempt.plan.placement.Local,
			Branch:        result.Branch,
			Base:          result.Base, HeadSHA: attempt.publication.headSHA,
		}
		backlog := newLifecycleBacklogRecord(options.ProjectsRoot, listed, "removed")
		backlog.RecoveryKind = "create_work_log_failed"
		backlog.PreserveLocalBranch = !attempt.publication.branchCreated
		backlog.Failure = boundedRecoveryFailure(publicationErr)
		if attempt.workLog.ClaimWritten {
			backlog.WorkLogEffort = attempt.workLog.EffortID
			backlog.WorkLogRun = attempt.workLog.RunID
			backlog.WorkLogClaim = attempt.workLog.ClaimID
		}
		outcome.CleanupBacklogID = backlog.ID
		outcome.CleanupBacklogPath = lifecycleBacklogPath(home, backlog.ID)
		var receiptErr error
		if options.beforeCreateBacklogPersist != nil {
			receiptErr = options.beforeCreateBacklogPersist(result)
		}
		if receiptErr == nil {
			receiptErr = ports.persistBacklog(home, &backlog, lifecycleStageRemovingWorktree)
		}
		if receiptErr == nil {
			outcome.BacklogPersisted = true
		} else {
			failures = append(failures, fmt.Errorf("%s persist exact cleanup receipt: %w", result.Repository, receiptErr))
		}

		var rollbackErr error
		if options.beforeWorkLogRollback != nil {
			rollbackErr = options.beforeWorkLogRollback(result)
		}
		if rollbackErr == nil {
			rollbackErr = ports.rollback(ctx, attempt.plan.canonical, attempt.operation, attempt.publication)
		}
		if rollbackErr != nil {
			outcome.Result.Action = "cleanup_required"
			outcome.Result.CleanupBacklogID = outcome.CleanupBacklogID
			outcome.RecoveryError = rollbackErr.Error()
			failures = append(failures, fmt.Errorf("%s rollback published worktree: %w", result.Repository, rollbackErr))
			outcomes[index] = outcome
			continue
		}
		outcome.RollbackCompleted = true
		outcome.Result.Action = "rolled_back"
		if outcome.BacklogPersisted {
			if err := ports.persistBacklog(home, &backlog, lifecycleStageWorktreeRemoved); err != nil {
				outcome.RecoveryError = err.Error()
				failures = append(failures, fmt.Errorf("%s persist worktree rollback receipt: %w", result.Repository, err))
				outcomes[index] = outcome
				continue
			}
		}
		if backlog.WorkLogClaim != "" {
			if err := ports.sealClaim(home, backlog); err != nil {
				outcome.RecoveryError = err.Error()
				failures = append(failures, fmt.Errorf("%s terminalize failed-create Work Log: %w", result.Repository, err))
				outcomes[index] = outcome
				continue
			}
		}
		if outcome.BacklogPersisted {
			if err := ports.persistBacklog(home, &backlog, lifecycleStageComplete); err != nil {
				outcome.RecoveryError = err.Error()
				failures = append(failures, fmt.Errorf("%s complete cleanup receipt: %w", result.Repository, err))
			}
		}
		outcomes[index] = outcome
	}
	return outcomes, errors.Join(failures...)
}

func boundedRecoveryFailure(err error) string {
	if err == nil {
		return "Work Log publication did not complete"
	}
	message := strings.ReplaceAll(err.Error(), "\x00", "")
	if len(message) > 2000 {
		message = message[:2000]
	}
	return message
}

func rollbackPublishedCreate(ctx context.Context, canonical *canonicalRepository, operation preparedOperationRoot, publication *createdWorktreePublication) error {
	return rollbackPublishedCreateWith(ctx, canonical, operation, publication, createPublishedRollbackPorts{})
}

type createPublishedRollbackPorts struct {
	matches       func(string, *os.File) bool
	makeStage     func(*os.File) (string, error)
	stageIdentity func(int, string) (secureDirectoryIdentity, error)
	quarantine    func(*os.File, secureDirectoryIdentity) error
	openStage     func(int, string) (int, error)
	wrapStage     func(uintptr, string) *os.File
	move          func(*createdWorktreePublication, *os.File) (*os.File, error)
	rollback      func(context.Context, *canonicalRepository, *os.File, *os.File, map[string]bool, string, string, string) error
}

func (ports createPublishedRollbackPorts) withDefaults() createPublishedRollbackPorts {
	if ports.matches == nil {
		ports.matches = directoryStillMatches
	}
	if ports.makeStage == nil {
		ports.makeStage = makeSecureStageDirectory
	}
	if ports.stageIdentity == nil {
		ports.stageIdentity = secureDirectoryIdentityAt
	}
	if ports.quarantine == nil {
		ports.quarantine = quarantineStageDirectoryByIdentityAt
	}
	if ports.openStage == nil {
		ports.openStage = func(fd int, name string) (int, error) {
			return unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
		}
	}
	if ports.wrapStage == nil {
		ports.wrapStage = os.NewFile
	}
	if ports.move == nil {
		ports.move = func(publication *createdWorktreePublication, stage *os.File) (*os.File, error) {
			return moveExpectedDirectoryNoReplace(publication.ownerDirectory, filepath.Base(publication.finalPath), stage, "checkout", publication.worktreeDirectory, nil)
		}
	}
	if ports.rollback == nil {
		ports.rollback = rollbackCreatedWorktree
	}
	return ports
}

func rollbackPublishedCreateWith(ctx context.Context, canonical *canonicalRepository, operation preparedOperationRoot, publication *createdWorktreePublication, ports createPublishedRollbackPorts) error {
	ports = ports.withDefaults()
	if publication == nil || publication.ownerDirectory == nil || publication.worktreeDirectory == nil {
		return fmt.Errorf("published worktree identity is unavailable")
	}
	ownerPath := filepath.Dir(publication.finalPath)
	if !ports.matches(ownerPath, publication.ownerDirectory) || !ports.matches(publication.finalPath, publication.worktreeDirectory) {
		return fmt.Errorf("published worktree identity changed before Work Log rollback; preserved current paths for recovery")
	}
	stageName, err := ports.makeStage(operation.Directory)
	if err != nil {
		return fmt.Errorf("create Work Log rollback stage: %w", err)
	}
	stageIdentity, err := ports.stageIdentity(int(operation.Directory.Fd()), stageName)
	if err != nil {
		return err
	}
	defer func() { _ = ports.quarantine(operation.Directory, stageIdentity) }()
	stageFD, err := ports.openStage(int(operation.Directory.Fd()), stageName)
	if err != nil {
		return err
	}
	stageDirectory := ports.wrapStage(uintptr(stageFD), "wb-work-log-rollback-stage")
	if stageDirectory == nil {
		_ = unix.Close(stageFD)
		return fmt.Errorf("wrap Work Log rollback stage")
	}
	defer func() { _ = stageDirectory.Close() }()
	staged, err := ports.move(publication, stageDirectory)
	if err != nil {
		if staged != nil {
			_ = staged.Close()
		}
		return fmt.Errorf("move published worktree into rollback quarantine: %w", err)
	}
	defer func() { _ = staged.Close() }()
	cleanupCtx, cancel := rollbackContext(ctx)
	defer cancel()
	return ports.rollback(
		cleanupCtx, canonical, stageDirectory, staged,
		publication.registrationsBefore, publication.finalPath,
		publication.branch, publication.expectedBranchTip,
	)
}

func quarantineSecureStageCheckout(stageDirectory, checkoutDirectory *os.File) error {
	return quarantineSecureStageCheckoutWith(stageDirectory, checkoutDirectory, randomHexToken, quarantineMoveDirectory)
}

func quarantineSecureStageCheckoutWith(stageDirectory, checkoutDirectory *os.File,
	token func(int) string,
	move func(*os.File, string, *os.File, string, *os.File, func()) (*os.File, error),
) error {
	moved, _, err := quarantineDirectoryEntryNamedWith(stageDirectory, "checkout", checkoutDirectory, ".wb-retired-checkout-", token, move)
	if errors.Is(err, errRetirementNameCollision) {
		return fmt.Errorf("create collision-free staged checkout quarantine name")
	}
	if err != nil {
		return fmt.Errorf("quarantine staged checkout: %w", err)
	}
	_ = moved.Close()
	return nil
}

// worktreePathsFromPorcelain returns Git's path records unchanged. Callers own
// any cleaning, validation, or filtering appropriate to their operation.
func worktreePathsFromPorcelain(output string) []string {
	var paths []string
	for _, line := range strings.Split(output, "\n") {
		if path, found := strings.CutPrefix(line, "worktree "); found {
			paths = append(paths, path)
		}
	}
	return paths
}

func registeredWorktreePathsCanonical(ctx context.Context, canonical *canonicalRepository) (map[string]bool, error) {
	output, err := gitCanonical(ctx, canonical, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktree registrations: %w", err)
	}
	paths := map[string]bool{}
	for _, path := range worktreePathsFromPorcelain(output) {
		paths[filepath.Clean(path)] = true
	}
	return paths, nil
}

func registeredWorktreeBranchCanonical(ctx context.Context, canonical *canonicalRepository, wantedPath string) (string, error) {
	output, err := gitCanonical(ctx, canonical, "worktree", "list", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("list worktree registrations: %w", err)
	}
	wantedPath = filepath.Clean(wantedPath)
	currentPath := ""
	for _, line := range strings.Split(output, "\n") {
		if path, found := strings.CutPrefix(line, "worktree "); found {
			currentPath = filepath.Clean(path)
			continue
		}
		if branch, found := strings.CutPrefix(line, "branch "); found && currentPath == wantedPath {
			return branch, nil
		}
	}
	return "", fmt.Errorf("worktree registration %s has no branch", wantedPath)
}

func registeredBranchNameCanonical(ctx context.Context, canonical *canonicalRepository, worktree string) (string, error) {
	registered, err := registeredWorktreeBranchCanonical(ctx, canonical, worktree)
	if err != nil {
		return "", fmt.Errorf("recover registered branch for %s: %w", worktree, err)
	}
	branch, found := strings.CutPrefix(strings.TrimSpace(registered), "refs/heads/")
	if !found || !validBranch(ctx, branch) {
		return "", fmt.Errorf("cannot resume %s: registration is detached or has invalid branch %q", worktree, registered)
	}
	return branch, nil
}

func deleteCreatedBranchCanonical(ctx context.Context, canonical *canonicalRepository, branch, expectedTip string) error {
	return deleteCreatedBranchCanonicalWith(ctx, canonical, branch, expectedTip, createBranchDeletionPorts{})
}

type createBranchDeletionPorts struct {
	exists func(context.Context, *canonicalRepository, string) (bool, error)
	git    func(context.Context, *canonicalRepository, ...string) (string, error)
}

func (ports createBranchDeletionPorts) withDefaults() createBranchDeletionPorts {
	if ports.exists == nil {
		ports.exists = localBranchExistsCanonical
	}
	if ports.git == nil {
		ports.git = gitCanonical
	}
	return ports
}

func deleteCreatedBranchCanonicalWith(ctx context.Context, canonical *canonicalRepository, branch, expectedTip string, ports createBranchDeletionPorts) error {
	ports = ports.withDefaults()
	exists, err := ports.exists(ctx, canonical, branch)
	if err != nil || !exists {
		return err
	}
	tip, err := ports.git(ctx, canonical, "rev-parse", "refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("resolve incomplete branch %q: %w", branch, err)
	}
	if tip != expectedTip {
		return fmt.Errorf("refusing to delete incomplete branch %q: it moved from expected base %s to %s", branch, expectedTip, tip)
	}
	if _, err := ports.git(ctx, canonical, "update-ref", "-d", "refs/heads/"+branch, tip); err != nil {
		return fmt.Errorf("delete incomplete branch %q: %w", branch, err)
	}
	return nil
}

type operationLock struct {
	directory     *os.File
	file          *os.File
	identity      managedLockIdentity
	beforeRelease func()
	interrupted   bool
}

type managedLockIdentity struct{ device, inode uint64 }

type HeldOperationLock = worktreeclaims.HeldOperationLock

var errOperationLockHeld = worktreeclaims.ErrOperationLockHeld

func claimLockFromFacade(lock operationLock) worktreeclaims.OperationLock {
	return worktreeclaims.NewOperationLock(lock.directory, lock.file, worktreeclaims.NewManagedLockIdentity(lock.identity.device, lock.identity.inode), lock.beforeRelease, lock.interrupted)
}
func facadeLockFromClaim(lock worktreeclaims.OperationLock) operationLock {
	directory, file, identity, beforeRelease, interrupted := lock.Components()
	device, inode := identity.Components()
	return operationLock{directory: directory, file: file, identity: managedLockIdentity{device: device, inode: inode}, beforeRelease: beforeRelease, interrupted: interrupted}
}
func acquireLockAt(operationDirectory *os.File, operation string) (operationLock, error) {
	lock, err := worktreeclaims.AcquireLockAt(operationDirectory, operation, os.Getpid())
	return facadeLockFromClaim(lock), err
}
func AcquireOperationLock(directory *os.File, reclaimInterrupted bool) (*HeldOperationLock, error) {
	return worktreeclaims.AcquireOperationLock(directory, reclaimInterrupted, os.Getpid())
}
func acquireLockAtReclaimingInterrupted(operationDirectory *os.File, reclaimInterrupted bool, operation string) (operationLock, error) {
	lock, err := worktreeclaims.AcquireLockAtReclaimingInterrupted(operationDirectory, reclaimInterrupted, operation, os.Getpid())
	return facadeLockFromClaim(lock), err
}
func (lock operationLock) release() error { return claimLockFromFacade(lock).Release() }

func canonicalDirMatchesRepository(projectsRoot, repository, dir string) bool {
	return worktreeclaims.CanonicalDirMatchesRepository(projectsRoot, repository, dir)
}
