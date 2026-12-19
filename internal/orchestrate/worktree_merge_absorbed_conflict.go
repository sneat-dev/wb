package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/mergeack"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// worktreeMergeAbsorbedConflictAcknowledgementSuffix is kept as a plain alias
// of mergeack.FileSuffix: internal/orchestrate/worktree_merge.go's report
// directory scans (which this file does not own) name it directly, and
// aliasing rather than duplicating the literal means the two can never
// diverge.
const worktreeMergeAbsorbedConflictAcknowledgementSuffix = mergeack.FileSuffix

// WorktreeMergeAbsorbedConflictSourceProof, WorktreeMergeAbsorbedConflictPathProof,
// and WorktreeMergeAbsorbedConflictAcknowledgement alias internal/mergeack's
// types directly (rather than duplicating them) so this package's on-disk
// format, identity hash, and validation are always exactly the ones
// internal/mergeack defines -- the single source of truth internal/worktrees
// also reads. See internal/mergeack's package doc for the full rationale.
type (
	WorktreeMergeAbsorbedConflictSourceProof     = mergeack.SourceProof
	WorktreeMergeAbsorbedConflictPathProof       = mergeack.PathProof
	WorktreeMergeAbsorbedConflictAcknowledgement = mergeack.Acknowledgement
)

// WorktreeMergeAbsorbedConflictAcknowledgementOptions configures
// AcknowledgeAbsorbedConflict.
type WorktreeMergeAbsorbedConflictAcknowledgementOptions struct {
	ProjectsRoot string
	Receipt      string
	Apply        bool
	Actor        string
	Reason       string
	// DerivedPaths audits an operator exclusion for derived/generated files
	// (repo-relative, repeatable) -- each must exist on the freshly fetched
	// target and match the built-in derived-index allowlist
	// (isAbsorbedConflictDerivedPathAllowed), or the whole call refuses.
	DerivedPaths []string
}

// AcknowledgeAbsorbedConflict proves, for every receipted source of an
// eligible conflict receipt whose source worktrees are all gone, that
// the source's changes are safely represented on the freshly fetched
// current remote target -- either because the source SHA is a graph ancestor
// of that target, or because every path it changed relative to its
// merge-base with the target is independently proved absorbed (including a
// narrowly checked root Go dependency upgrade) -- then
// records a separate audited acknowledgement so a fresh candidate can own the
// merger lane. It never reads or requires a receipted source worktree (that
// infrastructure being gone is exactly the failure this recovers from), never
// rewrites the historical receipt or any Work Log, and never deletes a
// preserved, unpublished candidate worktree. This is a dry-run by default;
// --apply requires --actor and --reason and writes only the new
// acknowledgement artifact.
func AcknowledgeAbsorbedConflict(ctx context.Context, options WorktreeMergeAbsorbedConflictAcknowledgementOptions) (WorktreeMergeAbsorbedConflictAcknowledgement, error) {
	return acknowledgeAbsorbedConflict(ctx, options, readWorktreeMergeReceipt, worktreeMergeReceiptSHA256, mergeack.Persist)
}

// acknowledgeAbsorbedConflict binds receipt IO per invocation; lock custody and
// every source/target proof remain native.
func acknowledgeAbsorbedConflict(ctx context.Context, options WorktreeMergeAbsorbedConflictAcknowledgementOptions, readReceipt func(string) (WorktreeMergeReceipt, error), hashReceipt func(string) (string, error), persist func(string, WorktreeMergeAbsorbedConflictAcknowledgement) error) (WorktreeMergeAbsorbedConflictAcknowledgement, error) {
	receiptPath, err := resolveWorktreeMergeReceiptPath(options.ProjectsRoot, options.Receipt)
	if err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	receipt, err := readReceipt(receiptPath)
	if err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	if err := validateAbsorbedConflictReceipt(receipt, receiptPath); err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	zeroDelta := isZeroDeltaPublicationConflict(receipt)
	var initialReceiptHash string
	if zeroDelta {
		initialReceiptHash, err = hashReceipt(receiptPath)
		if err != nil {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
		}
	}
	if options.Apply && (strings.TrimSpace(options.Actor) == "" || strings.TrimSpace(options.Reason) == "") {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, errors.New("--actor and --reason are required with --apply")
	}
	lockID := receipt.Lane
	lock, err := AcquireOperationLock(options.ProjectsRoot, lockID, true)
	if err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	defer func() { _ = lock.Release() }()

	// Re-read and re-validate beneath the lane lock: every proof below must
	// run against evidence observed while this acknowledgement exclusively
	// owns the lane, never against values captured before it.
	receipt, err = readReceipt(receiptPath)
	if err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	if err := validateAbsorbedConflictReceipt(receipt, receiptPath); err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	if receipt.Lane != lockID {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("receipt %s changed lane while acquiring ownership: held %s, reread %s", receiptPath, lockID, receipt.Lane)
	}
	if zeroDelta != isZeroDeltaPublicationConflict(receipt) {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("receipt %s changed recovery shape while acquiring ownership", receiptPath)
	}
	if zeroDelta {
		lockedHash, hashErr := hashReceipt(receiptPath)
		if hashErr != nil {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, hashErr
		}
		if lockedHash != initialReceiptHash {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("receipt %s changed immutable evidence while acquiring ownership", receiptPath)
		}
		if len(options.DerivedPaths) != 0 {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, errors.New("zero-delta publication recovery does not permit derived-path exceptions")
		}
	}
	for _, source := range receipt.Sources {
		if _, statErr := os.Stat(source.Worktree); statErr == nil {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("receipted source worktree %s still exists; use resume, supersede-validation-failed, or prepare-conflict-replacement instead", source.Worktree)
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("inspect receipted source %s: %w", source.Worktree, statErr)
		}
	}
	gitRoot, err := absorbedConflictGitRoot(ctx, options.ProjectsRoot, receipt)
	if err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	if zeroDelta && gitRoot == receipt.Candidate.Worktree {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("zero-delta publication candidate worktree %s still exists", gitRoot)
	}
	if err := requireAbsorbedConflictCandidateUnpublished(ctx, gitRoot, receipt); err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	if zeroDelta {
		for _, source := range receipt.Sources {
			if err := requireAbsorbedConflictBranchAbsent(ctx, gitRoot, source.Branch); err != nil {
				return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
			}
		}
		if err := requireZeroDeltaCandidateWithoutPullRequest(ctx, gitRoot, receipt); err != nil {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
		}
	}
	currentTarget, err := fetchExactMergeTarget(ctx, gitRoot, receipt.Target)
	if err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	if err := verifyMissingAbsorbedConflictCandidate(ctx, gitRoot, receipt, currentTarget); err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	var excusedDerivedPaths []string
	var derivedPathSet map[string]bool
	if !zeroDelta {
		excusedDerivedPaths, derivedPathSet, err = validateAbsorbedConflictDerivedPaths(ctx, gitRoot, currentTarget, options.DerivedPaths)
		if err != nil {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
		}
	}
	proofs := make([]WorktreeMergeAbsorbedConflictSourceProof, 0, len(receipt.Sources))
	for _, source := range receipt.Sources {
		if zeroDelta {
			ancestor, ancestorErr := isMergeAncestor(ctx, gitRoot, source.SHA, currentTarget)
			if ancestorErr != nil {
				return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("verify receipted source %s ancestry: %w", source.Branch, ancestorErr)
			}
			if !ancestor {
				return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("receipted source %s is not an ancestor of current target %s", source.Branch, currentTarget)
			}
			proofs = append(proofs, WorktreeMergeAbsorbedConflictSourceProof{Task: source.Task, Worktree: source.Worktree, Branch: source.Branch, SHA: source.SHA, Method: "ancestor"})
			continue
		}
		result, proofErr := proveAbsorbedConflictSource(ctx, gitRoot, currentTarget, source, derivedPathSet)
		if proofErr != nil {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("receipted source %s: %w", source.Branch, proofErr)
		}
		proofs = append(proofs, WorktreeMergeAbsorbedConflictSourceProof{
			Task: source.Task, Worktree: source.Worktree, Branch: source.Branch, SHA: source.SHA,
			Method: result.method, MergeBaseSHA: result.mergeBaseSHA, PathCount: result.pathCount, PathProofs: result.pathProofs,
		})
	}
	receiptHash, err := hashReceipt(receiptPath)
	if err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	if zeroDelta && receiptHash != initialReceiptHash {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("receipt %s changed immutable evidence during recovery proof", receiptPath)
	}
	ackPath := absorbedConflictAcknowledgementPath(receiptPath)
	ack := WorktreeMergeAbsorbedConflictAcknowledgement{
		SchemaVersion: mergeack.SchemaVersion, Status: mergeack.Status,
		ReceiptPath: receiptPath, AcknowledgementPath: ackPath,
		ReceiptID: receipt.ID, ReceiptSHA256: receiptHash, ReceiptStatus: string(receipt.Status), Lane: receipt.Lane,
		Repository: receipt.Repository, Target: receipt.Target, ReceiptTargetSHA: receipt.TargetSHA, CurrentTargetSHA: currentTarget,
		CandidateTask: receipt.Candidate.Task, CandidateWorktree: receipt.Candidate.Worktree, CandidateBranch: receipt.Candidate.Branch, CandidateSHA: receipt.Candidate.SHA,
		Sources: mergeAckSources(receipt.Sources), SourceProofs: proofs, ExcusedDerivedPaths: excusedDerivedPaths,
		Actor: strings.TrimSpace(options.Actor), Reason: strings.TrimSpace(options.Reason), RecordedAt: time.Now().UTC(),
	}
	ack.ID = mergeack.ComputeID(ack)
	if existing, readErr := readAbsorbedConflictAcknowledgement(ackPath, receipt); readErr == nil {
		if !mergeack.Same(existing, ack) {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, fmt.Errorf("absorbed-conflict acknowledgement %s binds different immutable evidence", ackPath)
		}
		return existing, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, readErr
	}
	if !options.Apply {
		return ack, nil
	}
	if zeroDelta {
		if err := recheckZeroDeltaPublicationBeforeWrite(ctx, options.ProjectsRoot, receipt, receiptPath, gitRoot, currentTarget, initialReceiptHash, hashReceipt, absorbedConflictGitRoot); err != nil {
			return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
		}
	}
	if err := persist(ackPath, ack); err != nil {
		return WorktreeMergeAbsorbedConflictAcknowledgement{}, err
	}
	return ack, nil
}

// mergeAckSources converts a receipt's []WorktreeMergeSource into the
// []mergeack.Source shape an Acknowledgement carries, dropping the Merged
// flag mergeack has no use for.
func mergeAckSources(sources []WorktreeMergeSource) []mergeack.Source {
	converted := make([]mergeack.Source, 0, len(sources))
	for _, source := range sources {
		converted = append(converted, mergeack.Source{Task: source.Task, Worktree: source.Worktree, Branch: source.Branch, SHA: source.SHA})
	}
	return converted
}

// mergeAckReceiptIdentity narrows receipt down to the fields mergeack.Load
// validates an acknowledgement against.
func mergeAckReceiptIdentity(receipt WorktreeMergeReceipt) mergeack.ReceiptIdentity {
	return mergeack.ReceiptIdentity{
		Path: receipt.ReceiptPath, ID: receipt.ID, Status: string(receipt.Status), Lane: receipt.Lane,
		Repository: receipt.Repository, Target: receipt.Target, TargetSHA: receipt.TargetSHA,
		Candidate: mergeack.Source{Task: receipt.Candidate.Task, Worktree: receipt.Candidate.Worktree, Branch: receipt.Candidate.Branch, SHA: receipt.Candidate.SHA},
		Sources:   mergeAckSources(receipt.Sources),
	}
}

// validateAbsorbedConflictReceipt narrowly scopes eligibility to an
// unpublished prepare-phase conflict or the exact zero-delta publication
// shape. An ordinary published candidate is
// acknowledge-stranded-landing's or acknowledge-landed-failed's territory
// instead; a validation_failed receipt belongs to
// supersede-validation-failed/acknowledge-landed-failed.
func validateAbsorbedConflictReceipt(receipt WorktreeMergeReceipt, receiptPath string) error {
	if receipt.ReceiptPath != receiptPath || receipt.ID == "" || receipt.Lane == "" || receipt.Lane != worktreeMergeLaneID(receipt.Repository, receipt.Target) {
		return fmt.Errorf("receipt %s has inconsistent immutable receipt identity", receiptPath)
	}
	if receipt.Status != WorktreeMergeConflict || (receipt.Phase != WorktreeMergePhasePrepare && !isZeroDeltaPublicationConflict(receipt)) {
		return fmt.Errorf("receipt %s is %s/%s, want an unpublished prepare conflict", receiptPath, receipt.Phase, receipt.Status)
	}
	if receipt.LandingSHA != "" {
		return fmt.Errorf("receipt %s already recorded a landing SHA %s; use acknowledge-landed-failed instead", receiptPath, receipt.LandingSHA)
	}
	if !isZeroDeltaPublicationConflict(receipt) {
		unpublished, unpublishedErr := effectiveUnpublishedConflict(receipt)
		if unpublishedErr != nil {
			return unpublishedErr
		}
		if !unpublished {
			return fmt.Errorf("receipt %s already published a candidate; use acknowledge-stranded-landing instead", receiptPath)
		}
	}
	if receipt.Repository == "" || receipt.Target == "" || receipt.TargetSHA == "" {
		return fmt.Errorf("receipt %s lacks complete immutable repository or target identity", receiptPath)
	}
	if receipt.Candidate.Task == "" || receipt.Candidate.Worktree == "" || receipt.Candidate.Branch == "" {
		return fmt.Errorf("receipt %s lacks complete immutable candidate identity", receiptPath)
	}
	if len(receipt.Sources) == 0 {
		return fmt.Errorf("receipt %s has no receipted sources", receiptPath)
	}
	for _, source := range receipt.Sources {
		if source.Task == "" || source.Worktree == "" || source.Branch == "" || source.SHA == "" {
			return fmt.Errorf("receipt %s has an incomplete immutable source identity", receiptPath)
		}
	}
	return nil
}

// This is the only land-phase publication state admitted by absorbed-conflict
// recovery: the attempted candidate push named the target's existing commit.
func isZeroDeltaPublicationConflict(receipt WorktreeMergeReceipt) bool {
	return receipt.Phase == WorktreeMergePhaseLand && receipt.Status == WorktreeMergeConflict &&
		receipt.PullRequest == "" && receipt.LandingSHA == "" && receipt.TargetSHA != "" &&
		receipt.Candidate.SHA == receipt.TargetSHA && receipt.PublishedCandidateSHA == receipt.TargetSHA &&
		receipt.PreviousTargetSHA == receipt.TargetSHA
}

// absorbedConflictGitRoot uses the preserved candidate when present. When its
// worktree is missing, the canonical clone resolves the same Git objects. A
// surviving local branch is refused rather than silently losing its work.
func absorbedConflictGitRoot(ctx context.Context, projectsRoot string, receipt WorktreeMergeReceipt) (string, error) {
	info, statErr := os.Stat(receipt.Candidate.Worktree)
	if statErr == nil {
		if !info.IsDir() {
			return "", fmt.Errorf("candidate worktree %s is not a directory", receipt.Candidate.Worktree)
		}
		return receipt.Candidate.Worktree, nil
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("inspect candidate worktree %s: %w", receipt.Candidate.Worktree, statErr)
	}
	root, err := worktrees.CanonicalRepositoryPath(projectsRoot, receipt.Repository)
	if err != nil {
		return "", fmt.Errorf("resolve canonical clone for missing candidate: %w", err)
	}
	branches := []string{receipt.Candidate.Branch}
	for _, source := range receipt.Sources {
		branches = append(branches, source.Branch)
	}
	for _, branch := range branches {
		refs, _, refErr := runCommand(ctx, defaultRunner, 0, 0, root, "git", "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
		if refErr != nil {
			return "", fmt.Errorf("inspect local branch %s: %w", branch, refErr)
		}
		for _, ref := range nonEmptyTrimmedLines(refs) {
			if ref == "refs/heads/"+branch {
				return "", fmt.Errorf("local branch %s still exists while its worktree is missing; inspect it before acknowledging absorbed conflict", branch)
			}
		}
	}
	return root, nil
}

// verifyMissingAbsorbedConflictCandidate requires a recorded candidate commit
// to be present in the freshly fetched target before the missing worktree can
// be acknowledged. An empty SHA is the legacy pre-commit conflict case.
func verifyMissingAbsorbedConflictCandidate(ctx context.Context, gitRoot string, receipt WorktreeMergeReceipt, currentTarget string) error {
	if gitRoot == receipt.Candidate.Worktree || receipt.Candidate.SHA == "" {
		return nil
	}
	contained, err := isMergeAncestor(ctx, gitRoot, receipt.Candidate.SHA, currentTarget)
	if err != nil {
		return fmt.Errorf("verify missing candidate %s is contained in current target %s: %w", receipt.Candidate.SHA, currentTarget, err)
	}
	if !contained {
		return fmt.Errorf("missing candidate %s is not an ancestor of current target %s", receipt.Candidate.SHA, currentTarget)
	}
	return nil
}

// requireAbsorbedConflictCandidateUnpublished checks the remote branch even
// when a legacy receipt has no candidate SHA: an empty recorded SHA alone
// does not prove that nobody subsequently published the branch.
func requireAbsorbedConflictCandidateUnpublished(ctx context.Context, gitRoot string, receipt WorktreeMergeReceipt) error {
	return requireAbsorbedConflictCandidateUnpublishedWithRunner(ctx, defaultRunner, gitRoot, receipt)
}

func requireAbsorbedConflictCandidateUnpublishedWithRunner(ctx context.Context, run runner.Runner, gitRoot string, receipt WorktreeMergeReceipt) error {
	return requireAbsorbedConflictBranchAbsentWithRunner(ctx, run, gitRoot, receipt.Candidate.Branch)
}

func requireAbsorbedConflictBranchAbsent(ctx context.Context, gitRoot, branch string) error {
	return requireAbsorbedConflictBranchAbsentWithRunner(ctx, defaultRunner, gitRoot, branch)
}

func requireAbsorbedConflictBranchAbsentWithRunner(ctx context.Context, run runner.Runner, gitRoot, branch string) error {
	remote, _, err := runCommand(ctx, run, 0, 0, gitRoot, "git", "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil {
		return fmt.Errorf("inspect branch %s publication state: %w", branch, err)
	}
	if strings.TrimSpace(remote) != "" {
		return fmt.Errorf("branch %s is published; this recovery requires it to be absent", branch)
	}
	return nil
}

func requireZeroDeltaCandidateWithoutPullRequest(ctx context.Context, gitRoot string, receipt WorktreeMergeReceipt) error {
	return requireCandidateWithoutPullRequest(ctx, gitRoot, receipt, githubRead)
}

func requireCandidateWithoutPullRequest(ctx context.Context, gitRoot string, receipt WorktreeMergeReceipt, readPR func(context.Context, string, ...string) (string, error)) error {
	output, err := readPR(ctx, gitRoot, "pr", "list", "--repo", receipt.Repository,
		"--head", receipt.Candidate.Branch, "--state", "all", "--json", "number,url,headRefName", "--limit", "1000")
	if err != nil {
		return fmt.Errorf("inspect all-state pull requests for candidate branch %s: %w", receipt.Candidate.Branch, err)
	}
	var pullRequests []struct {
		Number      int    `json:"number"`
		URL         string `json:"url"`
		HeadRefName string `json:"headRefName"`
	}
	if err := json.Unmarshal([]byte(output), &pullRequests); err != nil {
		return fmt.Errorf("decode all-state pull requests for candidate branch %s: %w", receipt.Candidate.Branch, err)
	}
	if !strings.HasPrefix(strings.TrimSpace(output), "[") {
		return fmt.Errorf("all-state pull-request lookup for candidate branch %s did not return a list", receipt.Candidate.Branch)
	}
	if len(pullRequests) > 0 {
		return fmt.Errorf("candidate branch %s has a pull request in GitHub history; zero-delta recovery refuses it", receipt.Candidate.Branch)
	}
	return nil
}

// Re-read every external absence and immutable root immediately before the
// append-only sidecar write. The lane lock fences WB merge operations; these
// checks also catch an out-of-band branch, PR, or worktree reappearance.
func recheckZeroDeltaPublicationBeforeWrite(ctx context.Context, projectsRoot string, receipt WorktreeMergeReceipt, receiptPath, gitRoot, currentTarget, receiptHash string, hashReceipt func(string) (string, error), resolveGitRoot func(context.Context, string, WorktreeMergeReceipt) (string, error)) error {
	for _, path := range append([]string{receipt.Candidate.Worktree}, sourceWorktreePaths(receipt.Sources)...) {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("zero-delta recovery worktree %s reappeared before acknowledgement", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("reinspect zero-delta recovery worktree %s: %w", path, err)
		}
	}
	latestRoot, err := resolveGitRoot(ctx, projectsRoot, receipt)
	if err != nil {
		return err
	}
	if latestRoot != gitRoot {
		return errors.New("zero-delta recovery Git root changed before acknowledgement")
	}
	for _, branch := range append([]string{receipt.Candidate.Branch}, sourceBranches(receipt.Sources)...) {
		if err := requireAbsorbedConflictBranchAbsent(ctx, gitRoot, branch); err != nil {
			return err
		}
	}
	if err := requireZeroDeltaCandidateWithoutPullRequest(ctx, gitRoot, receipt); err != nil {
		return err
	}
	latestTarget, err := fetchExactMergeTarget(ctx, gitRoot, receipt.Target)
	if err != nil {
		return err
	}
	if latestTarget != currentTarget {
		return fmt.Errorf("current target changed from %s to %s before acknowledgement", currentTarget, latestTarget)
	}
	latestHash, err := hashReceipt(receiptPath)
	if err != nil {
		return err
	}
	if latestHash != receiptHash {
		return fmt.Errorf("receipt %s changed immutable evidence before acknowledgement", receiptPath)
	}
	return nil
}

func sourceWorktreePaths(sources []WorktreeMergeSource) []string {
	paths := make([]string, 0, len(sources))
	for _, source := range sources {
		paths = append(paths, source.Worktree)
	}
	return paths
}

func sourceBranches(sources []WorktreeMergeSource) []string {
	branches := make([]string, 0, len(sources))
	for _, source := range sources {
		branches = append(branches, source.Branch)
	}
	return branches
}

type absorbedConflictProof struct {
	method       string
	mergeBaseSHA string
	pathCount    int
	pathProofs   []WorktreeMergeAbsorbedConflictPathProof
}

// proveAbsorbedConflictSource resolves one receipted source's commit object
// (fetching the origin branch only if the object is not already local, since
// the source worktree that would normally hold it is gone) and proves its
// content already reachable from currentTarget, either by graph ancestry, or
// path by path relative to its merge-base with currentTarget: an exact blob
// match ("blob_absorbed"), a paired monotonic root Go dependency upgrade
// ("go_dependency_upgrade"), every line a `*.jsonl` append-only ledger added
// present verbatim in the target's copy ("lines_absorbed"), or an
// operator-audited derived-index exclusion present in derivedPaths
// ("derived_excused").
func proveAbsorbedConflictSource(ctx context.Context, worktree, currentTarget string, source WorktreeMergeSource, derivedPaths map[string]bool) (absorbedConflictProof, error) {
	return proveAbsorbedConflictSourceWithRunner(ctx, defaultRunner, worktree, currentTarget, source, derivedPaths)
}

// proveAbsorbedConflictSourceWithRunner observes one merge base for both ancestry
// and the content baseline; the resolver and content evidence remain native.
func proveAbsorbedConflictSourceWithRunner(ctx context.Context, run runner.Runner, worktree, currentTarget string, source WorktreeMergeSource, derivedPaths map[string]bool) (absorbedConflictProof, error) {
	if err := resolveAbsorbedConflictSourceObject(ctx, worktree, source); err != nil {
		return absorbedConflictProof{}, err
	}
	mergeBaseOutput, _, err := runCommand(ctx, run, 0, 0, worktree, "git", "merge-base", source.SHA, currentTarget)
	if err != nil {
		return absorbedConflictProof{}, fmt.Errorf("verify source ancestry: %w", err)
	}
	mergeBase := strings.TrimSpace(mergeBaseOutput)
	if mergeBase == source.SHA {
		return absorbedConflictProof{method: "ancestor"}, nil
	}
	// -z keeps every name byte-exact: no quoting of a non-ASCII name, no
	// trimming of a name's own leading or trailing spaces, so each tree
	// lookup below asks for the path the source really changed.
	diffOutput, _, err := runCommand(ctx, run, 0, 0, worktree, "git", "diff", "--name-only", "-z", "--no-renames", "--no-relative", mergeBase, source.SHA)
	if err != nil {
		return absorbedConflictProof{}, fmt.Errorf("diff source from its merge base with current target: %w", err)
	}
	paths := splitNUL(diffOutput)
	if len(paths) == 0 {
		return absorbedConflictProof{}, fmt.Errorf("source changed no path relative to its merge base %s with the current target; it is neither an ancestor nor content-absorbed", mergeBase)
	}
	goUpgradeProved := false
	if slices.Contains(paths, "go.mod") && slices.Contains(paths, "go.sum") {
		modEqual, err := sameObjectAtPath(ctx, run, worktree, source.SHA, currentTarget, "go.mod")
		if err != nil {
			return absorbedConflictProof{}, err
		}
		sumEqual, err := sameObjectAtPath(ctx, run, worktree, source.SHA, currentTarget, "go.sum")
		if err != nil {
			return absorbedConflictProof{}, err
		}
		if !modEqual || !sumEqual {
			if _, err := proveGoDependencyUpgradePair(ctx, worktree, source.SHA, currentTarget); err != nil {
				return absorbedConflictProof{}, fmt.Errorf("root Go dependency files are not safely absorbed: %w", err)
			}
			goUpgradeProved = true
		}
	}
	pathProofs := make([]WorktreeMergeAbsorbedConflictPathProof, 0, len(paths))
	for _, path := range paths {
		if goUpgradeProved && (path == "go.mod" || path == "go.sum") {
			pathProofs = append(pathProofs, WorktreeMergeAbsorbedConflictPathProof{Path: path, Method: "go_dependency_upgrade"})
			continue
		}
		if derivedPaths[path] {
			pathProofs = append(pathProofs, WorktreeMergeAbsorbedConflictPathProof{Path: path, Method: "derived_excused"})
			continue
		}
		if strings.HasSuffix(path, ".jsonl") {
			added, matched, linesErr := proveLinesAbsorbedPath(ctx, worktree, mergeBase, source.SHA, currentTarget, path)
			if linesErr != nil {
				return absorbedConflictProof{}, linesErr
			}
			pathProofs = append(pathProofs, WorktreeMergeAbsorbedConflictPathProof{Path: path, Method: "lines_absorbed", AddedLines: added, MatchedLines: matched})
			continue
		}
		equal, err := sameObjectAtPath(ctx, run, worktree, source.SHA, currentTarget, path)
		if err != nil {
			return absorbedConflictProof{}, err
		}
		if !equal {
			return absorbedConflictProof{}, fmt.Errorf("path %q is not content-absorbed: current target %s does not carry the exact blob source %s carries", path, currentTarget, source.SHA)
		}
		pathProofs = append(pathProofs, WorktreeMergeAbsorbedConflictPathProof{Path: path, Method: "blob_absorbed"})
	}
	return absorbedConflictProof{method: "content_absorbed", mergeBaseSHA: mergeBase, pathCount: len(paths), pathProofs: pathProofs}, nil
}

// proveLinesAbsorbedPath proves every line source added to path (relative to
// mergeBase), excluding the unified-diff file header, is present verbatim as
// a whole line in the target's copy of path. A path with zero added lines is
// trivially absorbed. A path the source added lines to but that is absent
// from the target refuses closed.
func proveLinesAbsorbedPath(ctx context.Context, worktree, mergeBase, sourceSHA, targetSHA, path string) (added, matched int, err error) {
	addedLines, err := gitDiffAddedLines(ctx, worktree, mergeBase, sourceSHA, path)
	if err != nil {
		return 0, 0, fmt.Errorf("diff added lines for %q: %w", path, err)
	}
	if len(addedLines) == 0 {
		return 0, 0, nil
	}
	targetLines, targetPresent, err := gitFileLines(ctx, worktree, targetSHA, path)
	if err != nil {
		return 0, 0, err
	}
	if !targetPresent {
		return 0, 0, fmt.Errorf("path %q is not lines-absorbed: current target %s does not carry the file at all", path, targetSHA)
	}
	targetLineSet := make(map[string]bool, len(targetLines))
	for _, line := range targetLines {
		targetLineSet[line] = true
	}
	for _, line := range addedLines {
		if !targetLineSet[line] {
			return 0, 0, fmt.Errorf("path %q is not lines-absorbed: an added line is not present verbatim in the current target %s", path, targetSHA)
		}
	}
	return len(addedLines), len(addedLines), nil
}

// gitDiffAddedLines returns every line added by sourceSHA to path relative
// to mergeBase, excluding the unified-diff file header (the "+++" line) and
// hunk metadata, with the leading "+" stripped.
func gitDiffAddedLines(ctx context.Context, worktree, mergeBase, sourceSHA, path string) ([]string, error) {
	output, _, err := runCommand(ctx, defaultRunner, 0, 0, worktree, "git", "diff", "--no-color", "-U0", mergeBase, sourceSHA, "--", path)
	if err != nil {
		return nil, err
	}
	var added []string
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		added = append(added, strings.TrimPrefix(line, "+"))
	}
	return added, nil
}

// gitFileLines returns revision's copy of path split into lines, or
// present=false when git established that revision has no entry at path. A
// read that did not answer is an error, never an absent file.
func gitFileLines(ctx context.Context, worktree, revision, path string) (lines []string, present bool, err error) {
	object, present, err := gitBlobAtPath(ctx, defaultRunner, worktree, revision, path)
	if err != nil || !present {
		return nil, present, err
	}
	output, _, err := runCommand(ctx, defaultRunner, 0, 0, worktree, "git", "cat-file", "blob", object)
	if err != nil {
		return nil, false, fmt.Errorf("read %s at %s: %w", path, revision, err)
	}
	trimmed := strings.TrimSuffix(output, "\n")
	if trimmed == "" {
		return []string{}, true, nil
	}
	return strings.Split(trimmed, "\n"), true, nil
}

// validateAbsorbedConflictDerivedPaths normalizes and validates the
// operator-supplied --derived-path exclusions: each must match the built-in
// derived-index allowlist and must exist on the freshly fetched
// currentTarget (a path excused this way is never permitted to be one the
// target deleted). Returns the deduplicated, sorted, validated paths for the
// sidecar record alongside a lookup set for per-path proof.
func validateAbsorbedConflictDerivedPaths(ctx context.Context, worktree, currentTarget string, rawPaths []string) ([]string, map[string]bool, error) {
	if len(rawPaths) == 0 {
		return nil, nil, nil
	}
	seen := make(map[string]bool, len(rawPaths))
	var excused []string
	for _, raw := range rawPaths {
		path := strings.TrimSpace(raw)
		path = strings.TrimPrefix(path, "./")
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		if !mergeack.IsDerivedPathAllowed(path) {
			return nil, nil, fmt.Errorf("--derived-path %q is not an allowed derived-index shape (spec/**/README.md)", path)
		}
		_, present, err := gitBlobAtPath(ctx, defaultRunner, worktree, currentTarget, path)
		if err != nil {
			return nil, nil, fmt.Errorf("--derived-path %q: %w", path, err)
		}
		if !present {
			return nil, nil, fmt.Errorf("--derived-path %q does not exist on the current target %s", path, currentTarget)
		}
		excused = append(excused, path)
	}
	slices.Sort(excused)
	derivedSet := make(map[string]bool, len(excused))
	for _, path := range excused {
		derivedSet[path] = true
	}
	return excused, derivedSet, nil
}

// resolveAbsorbedConflictSourceObject proves the receipted source commit is
// reachable in worktree's shared object store, fetching the receipted origin
// branch once if it is not already local. A source SHA reachable from
// neither the local store nor the current tip of its own origin branch
// refuses closed.
func resolveAbsorbedConflictSourceObject(ctx context.Context, worktree string, source WorktreeMergeSource) error {
	if _, err := runStatus(ctx, defaultRunner, worktree, "git", "cat-file", "-e", source.SHA+"^{commit}"); err == nil {
		return nil
	}
	if _, err := runCommandStatus(ctx, defaultRunner, 0, 0, worktree, "git", "fetch", "--no-tags", "origin", source.Branch); err != nil {
		return fmt.Errorf("fetch origin %s to resolve receipted source %s: %w", source.Branch, source.SHA, err)
	}
	if code, err := runStatus(ctx, defaultRunner, worktree, "git", "cat-file", "-e", source.SHA+"^{commit}"); err != nil {
		// Only git's own answer (exit 1 or 128 under a live context, in the
		// repository the fetch just read) says the commit is not there; a
		// stopped or failed probe keeps its cause and claims nothing.
		if code != 1 && code != 128 {
			return fmt.Errorf("check receipted source commit %s: %w", source.SHA, err)
		}
		return fmt.Errorf("receipted source commit %s is reachable from neither the local object store nor the current origin %s: %w", source.SHA, source.Branch, err)
	}
	return nil
}

// gitBlobAtPath resolves the object at path in revision. It reports
// present=false only when git answered, completely, that revision has no
// entry at path: `git ls-tree` of a commit it could read exited 0 and printed
// nothing. Every other outcome -- an unreadable revision, output cut by a
// descendant holding stdout, a stopped or failed git -- is an error, so an
// interrupted lookup can never read as "absent" and two interrupted lookups
// can never compare equal (sneat-dev/wb#1127).
func gitBlobAtPath(ctx context.Context, run runner.Runner, worktree, revision, path string) (object string, present bool, err error) {
	output, _, err := runCommand(ctx, run, 0, 0, worktree, "git", "--literal-pathspecs", "ls-tree", "--full-tree", "-z", revision, "--", path)
	if err != nil {
		return "", false, fmt.Errorf("read %s at %s: %w", path, revision, err)
	}
	entry, _, _ := strings.Cut(output, "\x00")
	if entry == "" {
		return "", false, nil
	}
	meta, name, _ := strings.Cut(entry, "\t")
	fields := strings.Fields(meta)
	if name != path || len(fields) != 3 {
		return "", false, fmt.Errorf("read %s at %s: unexpected tree entry %q", path, revision, entry)
	}
	return fields[2], true, nil
}

// sameObjectAtPath reports whether source and target carry the same object
// at path, both absent included. Either lookup failing is an error: equality
// is decided only by two complete answers.
func sameObjectAtPath(ctx context.Context, run runner.Runner, worktree, source, target, path string) (bool, error) {
	sourceObject, sourcePresent, err := gitBlobAtPath(ctx, run, worktree, source, path)
	if err != nil {
		return false, err
	}
	targetObject, targetPresent, err := gitBlobAtPath(ctx, run, worktree, target, path)
	if err != nil {
		return false, err
	}
	return sourcePresent == targetPresent && sourceObject == targetObject, nil
}

func nonEmptyTrimmedLines(value string) []string {
	var lines []string
	for _, line := range strings.Split(value, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

func absorbedConflictAcknowledgementPath(receiptPath string) string {
	return mergeack.Path(receiptPath)
}

// readAbsorbedConflictAcknowledgement reads and fully validates the
// acknowledgement sidecar at path against receipt, delegating the on-disk
// format, identity hash, and validation to internal/mergeack -- the single
// source of truth internal/worktrees's cleanup proof also reads.
func readAbsorbedConflictAcknowledgement(path string, receipt WorktreeMergeReceipt) (WorktreeMergeAbsorbedConflictAcknowledgement, error) {
	return mergeack.Load(path, mergeAckReceiptIdentity(receipt))
}

func hasAbsorbedConflictAcknowledgement(receipt WorktreeMergeReceipt) (bool, error) {
	_, err := readAbsorbedConflictAcknowledgement(absorbedConflictAcknowledgementPath(receipt.ReceiptPath), receipt)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
