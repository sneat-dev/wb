package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreebranches"
)

// BranchCleanupOptions plans or applies retirement of branches provably
// contained in the freshly fetched exact origin target. Dry run is the
// default; --apply is required for every deletion in every scope.
type BranchCleanupOptions struct {
	ProjectsRoot string
	Base         string
	Scope        string
	Apply        bool
	OlderThan    time.Duration
	ReportDir    string
	Filter       string
	Repository   string
	Branch       string
	Progress     io.Writer
	// Receipts enables landing-receipt classification, making receipted
	// branches eligible alongside contained ones. Off by default because it
	// costs a GitHub query per non-contained candidate. See
	// #req:receipted-is-opt-in-and-fails-closed.
	Receipts bool
	// AbsorbedBy is the optional operator-supplied landing pointer (a merged
	// pull request number or an exact landing commit) verified with the same
	// attested-absorption proof `wb worktree retire --absorbed-by` performs.
	// A branch that proves out is recorded as receipted, with the landing
	// commit carried in the plan exactly like a discovered receipt, so a
	// content-proven squash-absorbed branch whose worktree is already gone
	// can still be retired with an audited receipt. See
	// #req:attested-absorption-requires-exact-entry-point. Empty by default:
	// it never runs unless explicitly passed, and a pointer that fails to
	// verify for a given candidate refuses only that candidate.
	AbsorbedBy string
	// SupersededBy is a trusted-reviewer receipt for a deliberately split
	// branch. It requires one exact repository/ref selector.
	SupersededBy string
	PeerEvidence []string
	RequireHosts []string
	// Only, when set, keeps only candidates whose disposition it names (see
	// CleanClassSelected), in the plan and the apply alike.
	Only string
	// Now is injectable so age eligibility is deterministic under test.
	Now func() time.Time
}

// BranchCleanupResult is one candidate's plan and, under --apply, its
// outcome. Contained, receipted, and superseded-at-origin candidates can be
// applied after their respective guards; absorbed is permanently report-only. See
// #req:absorbed-is-report-only and #req:receipted-requires-a-proved-landing.
type BranchCleanupResult = worktreebranches.BranchCleanupResult

// BranchCleanupOutcome is the full result of one plan or apply run.
type BranchCleanupOutcome struct {
	Base        string                `json:"base"`
	Scope       string                `json:"scope"`
	Apply       bool                  `json:"apply"`
	Results     []BranchCleanupResult `json:"results"`
	Diagnostics []string              `json:"diagnostics,omitempty"`
	Totals      map[string]int        `json:"totals"`
	ReportPath  string                `json:"report_path,omitempty"`
	ElapsedMS   int64                 `json:"elapsed_ms"`
}

func normalizeBranchCleanupOptions(options BranchCleanupOptions) (BranchCleanupOptions, error) {
	base, err := normalizeBranchListOptions(BranchListOptions{
		ProjectsRoot: options.ProjectsRoot, Base: options.Base, Scope: options.Scope,
		OlderThan: options.OlderThan, Filter: options.Filter, Repository: options.Repository, Branch: options.Branch,
	})
	if err != nil {
		return BranchCleanupOptions{}, err
	}
	options.ProjectsRoot, options.Base, options.Scope = base.ProjectsRoot, base.Base, base.Scope
	options.OlderThan, options.Filter = base.OlderThan, base.Filter
	options.Repository, options.Branch = base.Repository, base.Branch
	options.AbsorbedBy = strings.TrimSpace(options.AbsorbedBy)
	options.SupersededBy = strings.TrimSpace(options.SupersededBy)
	options.PeerEvidence = compactStrings(options.PeerEvidence)
	options.RequireHosts = compactStrings(options.RequireHosts)
	if options.SupersededBy != "" && (options.Repository == "" || options.Branch == "") {
		return BranchCleanupOptions{}, errors.New("--superseded-by requires exact --repo owner/name and --branch ref selectors")
	}
	if options.SupersededBy != "" && worktreebranches.ScopeIncludesRemote(options.Scope) && (len(options.PeerEvidence) == 0 || len(options.RequireHosts) == 0) {
		return BranchCleanupOptions{}, errors.New("reviewed remote retirement requires --peer-evidence and --require-host")
	}
	if len(options.PeerEvidence) > 0 || len(options.RequireHosts) > 0 {
		if !worktreebranches.ScopeIncludesRemote(options.Scope) || options.Repository == "" || options.Branch == "" {
			return BranchCleanupOptions{}, errors.New("--peer-evidence and --require-host require exact remote scope, --repo owner/name, and --branch ref")
		}
		if len(options.PeerEvidence) == 0 || len(options.RequireHosts) == 0 {
			return BranchCleanupOptions{}, errors.New("--peer-evidence and --require-host must be supplied together")
		}
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.ReportDir != "" {
		absolute, err := filepath.Abs(options.ReportDir)
		if err != nil {
			return BranchCleanupOptions{}, fmt.Errorf("resolve branch cleanup report directory: %w", err)
		}
		options.ReportDir = filepath.Clean(absolute)
	}
	return options, nil
}

// DefaultBranchCleanupReportDir mirrors DefaultCleanupReportDir's naming
// convention for the branch-hygiene report family.
func DefaultBranchCleanupReportDir(home string, now time.Time) string {
	return filepath.Join(home, "reports", "branch-cleanup", now.UTC().Format("20060102T150405.000000000Z"))
}

// BranchCleanup plans, and under --apply performs, retirement of branches
// whose content is provably contained in the freshly fetched exact origin
// target. It never touches a working tree, worktree registration, or the
// absorbed disposition, and remote deletion fails closed without pull-request
// evidence. See spec/features/branch-hygiene/README.md.
func BranchCleanup(ctx context.Context, options BranchCleanupOptions) (BranchCleanupOutcome, error) {
	return branchCleanupWithPorts(ctx, options, branchCleanupCoordinatorPorts{
		resolveHome: wbhome.Resolve,
		writeReport: writeBranchCleanupReport,
	})
}

// These per-call collaborators expose only coordinator faults that cannot be
// induced safely after inventory classification has already succeeded.
type branchCleanupCoordinatorPorts struct {
	resolveHome func(string) (wbhome.Resolution, error)
	writeReport func(string, BranchCleanupOptions, time.Time, []BranchCleanupResult) (string, error)
}

func branchCleanupWithPorts(ctx context.Context, options BranchCleanupOptions, ports branchCleanupCoordinatorPorts) (BranchCleanupOutcome, error) {
	started := time.Now()
	normalized, err := normalizeBranchCleanupOptions(options)
	if err != nil {
		return BranchCleanupOutcome{}, err
	}
	now := normalized.Now()
	sweep := branchSweepOptions{
		ProjectsRoot: normalized.ProjectsRoot, Base: normalized.Base, Scope: normalized.Scope,
		OlderThan: normalized.OlderThan, Filter: normalized.Filter, Progress: normalized.Progress, Now: now,
		Receipts: normalized.Receipts, AbsorbedBy: normalized.AbsorbedBy,
		Repository: normalized.Repository, Branch: normalized.Branch,
		SupersededBy: normalized.SupersededBy,
		Cleanup:      true,
	}
	entries, diagnostics, paths, err := classifyFleetBranchesWithPaths(ctx, sweep)
	if err != nil {
		return BranchCleanupOutcome{}, err
	}
	sortBranchEntries(entries)

	results := worktreebranches.PlanBranchCleanup(entries, sweep.branchPolicyOptions())
	if normalized.Only != "" {
		// Narrow after planning, so run-wide guards (no remote deletion at all
		// when pull-request evidence is unavailable) still see every candidate.
		selected := results[:0]
		for _, result := range results {
			if CleanClassSelected(normalized.Only, result.Disposition) {
				selected = append(selected, result)
			}
		}
		results = selected
	}

	if !normalized.Apply {
		return BranchCleanupOutcome{
			Base: normalized.Base, Scope: normalized.Scope, Apply: false,
			Results: results, Diagnostics: diagnostics, Totals: worktreebranches.TallyCleanupOutcomes(results),
			ElapsedMS: time.Since(started).Milliseconds(),
		}, nil
	}

	reportDir := normalized.ReportDir
	if reportDir == "" {
		resolution, err := ports.resolveHome(normalized.ProjectsRoot)
		if err != nil {
			return BranchCleanupOutcome{}, fmt.Errorf("resolve WB home for branch cleanup report: %w", err)
		}
		reportDir = DefaultBranchCleanupReportDir(resolution.Write.Home, now)
	}
	if err := validateBranchCleanupReportDir(ctx, reportDir, paths); err != nil {
		return BranchCleanupOutcome{}, err
	}
	for index := range results {
		if results[index].Eligible {
			results[index].Outcome = "pending"
		}
	}
	// durable-audit: the plan is written before the first destructive Git
	// operation, then rewritten as each candidate's outcome is known.
	reportPath, err := ports.writeReport(reportDir, normalized, now, results)
	if err != nil {
		return BranchCleanupOutcome{}, err
	}

	if err := validatePeerEvidence(normalized, results, now); err != nil {
		for index := range results {
			if results[index].Eligible && results[index].Scope == BranchScopeRemote {
				results[index].Eligible = false
				results[index].Outcome = "failed"
				results[index].Error = err.Error()
			}
		}
		if _, writeErr := ports.writeReport(reportDir, normalized, now, results); writeErr != nil {
			return BranchCleanupOutcome{}, writeErr
		}
		return BranchCleanupOutcome{Base: normalized.Base, Scope: normalized.Scope, Apply: true, Results: results, Diagnostics: diagnostics, Totals: worktreebranches.TallyCleanupOutcomes(results), ReportPath: reportPath, ElapsedMS: time.Since(started).Milliseconds()}, nil
	}
	normalized.ReportDir = reportDir
	applyErr := applyBranchCleanupWithCheckpoint(ctx, results, paths, normalized, func(index int) error {
		_, err := writeBranchCleanupReportNamed(filepath.Join(reportDir, "candidates", fmt.Sprintf("%08d", index)), "checkpoint.json", normalized, now, results[index:index+1], nil, syncDirectoryAndAncestors, syncDirectory)
		return err
	})
	if _, err := ports.writeReport(reportDir, normalized, now, results); err != nil {
		applyErr = errors.Join(applyErr, err)
	}
	outcome := BranchCleanupOutcome{
		Base: normalized.Base, Scope: normalized.Scope, Apply: true,
		Results: results, Diagnostics: diagnostics, Totals: worktreebranches.TallyCleanupOutcomes(results),
		ReportPath: reportPath, ElapsedMS: time.Since(started).Milliseconds(),
	}
	return outcome, applyErr

}

// applyBranchCleanup deletes every eligible candidate after repeating its
// evidence check against freshly fetched state. A branch that moved between
// plan and apply refuses only itself, with the moved SHA reported, and never
// aborts the run.
func applyBranchCleanup(ctx context.Context, results []BranchCleanupResult, paths map[string]string, options BranchCleanupOptions, now time.Time) {
	_ = applyBranchCleanupWithCheckpoint(ctx, results, paths, options, nil)
}

// A durable checkpoint must succeed before the next candidate can mutate.
func applyBranchCleanupWithCheckpoint(ctx context.Context, results []BranchCleanupResult, paths map[string]string, options BranchCleanupOptions, checkpoint func(int) error) error {
	return applyBranchCleanupCandidates(ctx, results, paths, options, checkpoint, applyBranchCleanupCandidate)
}

func applyBranchCleanupCandidates(ctx context.Context, results []BranchCleanupResult, paths map[string]string, options BranchCleanupOptions, checkpoint func(int) error, apply func(context.Context, *BranchCleanupResult, map[string]string, BranchCleanupOptions)) error {
	for index := range results {
		if err := ctx.Err(); err != nil {
			return err
		}
		result := &results[index]
		if !result.Eligible {
			continue
		}
		if options.Progress != nil {
			_, _ = fmt.Fprintf(options.Progress, "branch cleanup: %s %s (%d/%d)\n", result.Repository, result.Branch, index+1, len(results))
		}
		result.Outcome = "attempting"
		if checkpoint != nil {
			if err := checkpoint(index); err != nil {
				result.Outcome = "pending"
				return fmt.Errorf("checkpoint branch cleanup before %s %s: %w", result.Repository, result.Branch, err)
			}
		}
		apply(ctx, result, paths, options)
		if ctx.Err() != nil && !result.Applied {
			result.Outcome = "uncertain"
			result.Error = strings.TrimSpace(result.Error + "; interrupted; re-audit the exact branch before retrying: " + ctx.Err().Error())
		}
		if checkpoint != nil {
			if err := checkpoint(index); err != nil {
				return fmt.Errorf("checkpoint branch cleanup after %s %s: %w", result.Repository, result.Branch, err)
			}
		}
	}
	return ctx.Err()
}

func applyBranchCleanupCandidate(ctx context.Context, result *BranchCleanupResult, paths map[string]string, options BranchCleanupOptions) {
	applyBranchCleanupCandidateWithArchive(ctx, result, paths, options, archiveReviewedBranch)
}

func applyBranchCleanupCandidateWithArchive(ctx context.Context, result *BranchCleanupResult, paths map[string]string, options BranchCleanupOptions, archive func(context.Context, string, string, BranchCleanupResult) (string, error)) {
	path, ok := paths[result.Repository]
	if !ok {
		result.Outcome, result.Error = "failed", "repository path was not retained from the plan"
		return
	}
	if err := cockpitapproval.RetirementTarget("branch.delete", result.Repository, path, ""); err != nil {
		result.Outcome, result.Error = "failed", err.Error()
		return
	}
	if result.SupersededAtOrigin {
		bundle, err := archive(ctx, options.ReportDir, path, *result)
		if err != nil {
			result.Outcome, result.Error = "failed", fmt.Sprintf("create verified recovery bundle: %v", err)
			return
		}
		result.RecoveryBundle = bundle
	}
	if result.Scope == BranchScopeLocal {
		applyLocalBranchDeletion(ctx, path, result, options)
		return
	}
	applyRemoteBranchDeletion(ctx, path, result, options)
}

type reviewedBranchRecoveryManifest struct {
	Repository    string    `json:"repository"`
	Branch        string    `json:"branch"`
	Head          string    `json:"head"`
	Target        string    `json:"target"`
	Receipt       string    `json:"receipt"`
	ReceiptSHA256 string    `json:"receipt_sha256"`
	Bundle        string    `json:"bundle"`
	BundleSHA256  string    `json:"bundle_sha256"`
	RestoredHead  string    `json:"restored_head"`
	VerifiedAt    time.Time `json:"verified_at"`
}

// archiveReviewedBranch preserves the exact source independently of the
// source clone, then proves the bundle restores that exact head into a new
// empty repository before deletion is permitted.
func archiveReviewedBranch(ctx context.Context, reportDir, repositoryPath string, result BranchCleanupResult) (string, error) {
	return archiveReviewedBranchWithIO(ctx, reportDir, repositoryPath, result, reviewedBranchArchiveIO{
		mkdirAll: os.MkdirAll, mkdirTemp: os.MkdirTemp, chmod: os.Chmod,
		syncAncestors: syncDirectoryAndAncestors, syncDirectory: syncDirectory,
		syncFile: syncDirectory, git: git, fileSHA256: fileSHA256,
		copyFileSHA256: copyFileSHA256, writeDurableFile: writeDurableFile,
		now: time.Now,
	})
}

// reviewedBranchArchiveIO is local to one archive attempt. Tests replace one
// operation at a time; production retains the same Git and durable I/O calls.
type reviewedBranchArchiveIO struct {
	mkdirAll         func(string, os.FileMode) error
	mkdirTemp        func(string, string) (string, error)
	chmod            func(string, os.FileMode) error
	syncAncestors    func(string) error
	syncDirectory    func(string) error
	syncFile         func(string) error
	git              func(context.Context, string, ...string) (string, error)
	fileSHA256       func(string) (string, error)
	copyFileSHA256   func(string, string) (string, error)
	writeDurableFile func(string, []byte, os.FileMode) error
	now              func() time.Time
}

func archiveReviewedBranchWithIO(ctx context.Context, reportDir, repositoryPath string, result BranchCleanupResult, io reviewedBranchArchiveIO) (string, error) {
	if err := validateBranchCleanupReportDir(ctx, reportDir, map[string]string{result.Repository: repositoryPath}); err != nil {
		return "", err
	}
	key := strings.NewReplacer("/", "_", "\\", "_").Replace(result.Repository + "--" + result.Branch + "-")
	recoveryRoot := filepath.Join(reportDir, "recovery")
	if err := io.mkdirAll(recoveryRoot, 0o700); err != nil {
		return "", err
	}
	if err := io.syncAncestors(recoveryRoot); err != nil {
		return "", err
	}
	dir, err := io.mkdirTemp(recoveryRoot, key)
	if err != nil {
		return "", err
	}
	if err := io.chmod(dir, 0o700); err != nil {
		return "", err
	}
	if err := io.syncDirectory(recoveryRoot); err != nil {
		return "", err
	}
	bundle := filepath.Join(dir, "source.bundle")
	sourceRef := "refs/heads/" + result.Branch
	if result.Scope == BranchScopeRemote {
		sourceRef = "refs/remotes/origin/" + result.Branch
	}
	if _, err := io.git(ctx, repositoryPath, "bundle", "create", bundle, sourceRef); err != nil {
		return "", err
	}
	if err := io.chmod(bundle, 0o600); err != nil {
		return "", err
	}
	if err := io.syncFile(bundle); err != nil {
		return "", err
	}
	bundleDigest, err := io.fileSHA256(bundle)
	if err != nil {
		return "", err
	}
	copyPath := filepath.Join(dir, "supersession.json")
	receiptDigest, err := io.copyFileSHA256(result.SupersessionReceipt, copyPath)
	if err != nil {
		return "", err
	}
	if result.SupersessionSHA256 == "" || receiptDigest != result.SupersessionSHA256 {
		return "", errors.New("supersession receipt bytes changed after planning")
	}
	verify, err := io.mkdirTemp("", "wb-reviewed-branch-verify-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(verify) }()
	if _, err := io.git(ctx, verify, "init", "--bare"); err != nil {
		return "", err
	}
	if _, err := io.git(ctx, verify, "fetch", bundle, sourceRef+":refs/heads/recovery"); err != nil {
		return "", err
	}
	restored, err := io.git(ctx, verify, "rev-parse", "refs/heads/recovery")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(restored) != result.SHA {
		return "", fmt.Errorf("restored head %s does not match %s", strings.TrimSpace(restored), result.SHA)
	}
	manifest := reviewedBranchRecoveryManifest{Repository: result.Repository, Branch: result.Branch, Head: result.SHA, Target: result.TargetSHA, Receipt: "supersession.json", ReceiptSHA256: receiptDigest, Bundle: "source.bundle", BundleSHA256: bundleDigest, RestoredHead: strings.TrimSpace(restored), VerifiedAt: io.now().UTC()}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	if err := io.writeDurableFile(filepath.Join(dir, "manifest.json"), append(data, '\n'), 0o600); err != nil {
		return "", err
	}
	if err := io.syncDirectory(dir); err != nil {
		return "", err
	}
	if err := io.syncDirectory(recoveryRoot); err != nil {
		return "", err
	}
	return dir, nil
}

func applyLocalBranchDeletion(ctx context.Context, repositoryPath string, result *BranchCleanupResult, options BranchCleanupOptions) {
	freshTarget, err := fetchRemoteTargetHead(ctx, repositoryPath, result.Base)
	if err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("refetch exact origin/%s target: %v", result.Base, err)
		return
	}
	result.TargetSHA = freshTarget
	currentSHA, err := git(ctx, repositoryPath, "rev-parse", "--verify", "refs/heads/"+result.Branch)
	if err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("branch no longer exists: %v", err)
		return
	}
	currentSHA = strings.TrimSpace(currentSHA)
	if currentSHA != result.SHA {
		result.Outcome, result.Error = "failed", fmt.Sprintf("branch moved from %s to %s between plan and apply; refusing", shortSHA(result.SHA), shortSHA(currentSHA))
		return
	}
	if !recheckBranchRetirementGuards(ctx, options.ProjectsRoot, repositoryPath, result) {
		return
	}
	if !recheckDeletionEvidence(ctx, repositoryPath, currentSHA, freshTarget, result) {
		return
	}
	canonical, err := openCanonicalRepository(repositoryPath)
	if err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("open canonical repository: %v", err)
		return
	}
	defer canonical.close()
	if err := invokeCleanupExactRefDelete(cleanupLocalRef, result.Branch, currentSHA, func(args ...string) error {
		_, runErr := gitCanonical(ctx, canonical, args...)
		return runErr
	}); err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("compare-and-delete refs/heads/%s: %v", result.Branch, err)
		return
	}
	result.Applied, result.Outcome = true, "deleted"
}

// recheckDeletionEvidence repeats, against the freshly fetched target, the
// evidence that made this candidate eligible. A contained branch must still be
// an ancestor. A receipted branch fails ancestry by construction, so it must
// instead re-prove its receipt: the recorded landing commit still contained in
// the fresh target, and the three-way proof still holding against it — which
// is what refuses work reverted between plan and apply. On failure the result
// is marked and false is returned. See
// #req:receipted-requires-a-proved-landing.
func recheckDeletionEvidence(ctx context.Context, repositoryPath, currentSHA, freshTarget string, result *BranchCleanupResult) bool {
	if result.SupersededAtOrigin {
		digest, digestErr := supersessionFileSHA256(result.SupersessionReceipt)
		if digestErr != nil || digest != result.SupersessionSHA256 {
			result.Outcome = "failed"
			result.Error = "supersession receipt bytes changed after planning; refusing"
			return false
		}
		_, rejection := supersessionReceiptForEntry(ctx, result.SupersessionReceipt, ListResult{
			Repository: result.Repository, Branch: result.Branch, HeadSHA: currentSHA,
			Base: result.Base, RemoteTargetSHA: freshTarget, CanonicalDir: repositoryPath,
		})
		if rejection != "" {
			result.Outcome = "failed"
			result.Error = rejection
			return false
		}
		return true
	}
	if result.Disposition == BranchReceipted {
		if !isGitObjectID(result.LandingSHA) {
			result.Outcome, result.Error = "failed", "receipted plan carries no landing commit; refusing"
			return false
		}
		landed, err := isAncestor(ctx, repositoryPath, result.LandingSHA, freshTarget)
		if err != nil || !landed {
			result.Outcome = "failed"
			if err != nil {
				result.Error = fmt.Sprintf("recheck landing containment: %v", err)
			} else {
				result.Error = fmt.Sprintf("landing commit %s is no longer contained in the freshly fetched target", shortSHA(result.LandingSHA))
			}
			return false
		}
		if result.ExactHeadReceipt {
			return recheckExactHeadReceipt(ctx, repositoryPath, currentSHA, freshTarget, result)
		}
		proved, err := contentAbsorbed(ctx, repositoryPath, currentSHA, result.LandingSHA, freshTarget)
		if err != nil || !proved {
			result.Outcome = "failed"
			if err != nil {
				result.Error = fmt.Sprintf("recheck receipt proof: %v", err)
			} else {
				result.Error = "receipt no longer holds against the freshly fetched target; the work may have been reverted"
			}
			return false
		}
		return true
	}
	contained, err := isAncestor(ctx, repositoryPath, currentSHA, freshTarget)
	if err != nil || !contained {
		result.Outcome = "failed"
		if err != nil {
			result.Error = fmt.Sprintf("recheck containment: %v", err)
		} else {
			result.Error = "branch is no longer an ancestor of the freshly fetched target"
		}
		return false
	}
	return true
}

// recheckExactHeadReceipt re-proves an exact-head receipt against the current
// ref: it must still be the pull request's exact head, and the landing commit
// (already re-proved contained in the fresh target) must still carry it in full.
func recheckExactHeadReceipt(ctx context.Context, repositoryPath, currentSHA, freshTarget string, result *BranchCleanupResult) bool {
	if result.ReceiptPullRequest == nil || result.ReceiptPullRequest.HeadSHA != currentSHA {
		result.Outcome, result.Error = "failed", "branch is no longer the exact head of the merged pull request it was planned against; refusing"
		return false
	}
	carried, err := contentContained(ctx, repositoryPath, currentSHA, result.LandingSHA)
	if err != nil || !carried {
		result.Outcome = "failed"
		result.Error = withCause(fmt.Sprintf("landing commit %s no longer carries this branch's work in full", shortSHA(result.LandingSHA)), err)
		return false
	}
	reverted, err := landingReverted(ctx, repositoryPath, result.LandingSHA, freshTarget,
		worktreebranches.GitHubRevertMarker(result.Repository, result.ReceiptPullRequest.Number))
	if err != nil || reverted {
		result.Outcome = "failed"
		result.Error = withCause(fmt.Sprintf("landing commit %s was reverted on the freshly fetched target, or the revert check could not run; refusing", shortSHA(result.LandingSHA)), err)
		return false
	}
	return true
}

// withCause appends the error that stopped a proof, when there was one.
func withCause(message string, err error) string {
	if err == nil {
		return message
	}
	return message + ": " + err.Error()
}

// landingReverted reports whether target reverted landing: a later commit
// names it in Git's own revert message or carries one of markers (GitHub's
// "Reverts owner/repo#N"), or every path landing changed is back to its
// pre-landing content. A revert later edited again is indistinguishable from
// an ordinary edit; the landing commit, which target contains, keeps its
// content either way. A partial revert is indistinguishable from a
// later edit and is not called a revert; the landing commit, which target
// contains, still holds that content.
func landingReverted(ctx context.Context, repositoryPath, landing, target string, markers ...string) (bool, error) {
	changed, err := git(ctx, repositoryPath, "diff", "--no-renames", "--name-only", "-z", landing+"^", landing)
	if err != nil {
		return false, err
	}
	trimmed := strings.Trim(changed, "\x00\n")
	if trimmed == "" {
		return false, nil
	}
	paths := strings.Split(trimmed, "\x00")
	// GitHub's marker carries a slug whose case may differ from the local one.
	namedQuery := []string{"log", "--format=%H", "--fixed-strings", "--regexp-ignore-case", "--grep=This reverts commit " + landing}
	for _, marker := range markers {
		namedQuery = append(namedQuery, "--grep="+marker)
	}
	queries := [][]string{
		append(namedQuery, landing+".."+target),
		append([]string{"diff", "--no-renames", "--name-only", landing + "^", target, "--"}, paths...),
	}
	answers := make([]string, 0, len(queries))
	for _, query := range queries {
		answer, err := git(ctx, repositoryPath, query...)
		if err != nil {
			return false, err
		}
		answers = append(answers, strings.TrimSpace(answer))
	}
	named, remaining := answers[0], answers[1]
	return named != "" || remaining == "", nil
}

func applyRemoteBranchDeletion(ctx context.Context, repositoryPath string, result *BranchCleanupResult, options BranchCleanupOptions) {
	if _, err := git(ctx, repositoryPath, "fetch", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("refetch --prune origin: %v", err)
		return
	}
	freshTarget, err := fetchRemoteTargetHead(ctx, repositoryPath, result.Base)
	if err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("refetch exact origin/%s target: %v", result.Base, err)
		return
	}
	result.TargetSHA = freshTarget
	observedSHA, err := remoteBranchHead(ctx, repositoryPath, result.Branch)
	if err != nil || observedSHA == "" {
		result.Outcome = "failed"
		if err != nil {
			result.Error = fmt.Sprintf("re-resolve remote branch: %v", err)
		} else {
			result.Error = "remote branch no longer exists"
		}
		return
	}
	if observedSHA != result.SHA {
		result.Outcome, result.Error = "failed", fmt.Sprintf("remote branch moved from %s to %s between plan and apply; refusing", shortSHA(result.SHA), shortSHA(observedSHA))
		return
	}
	if !recheckBranchRetirementGuards(ctx, options.ProjectsRoot, repositoryPath, result) {
		return
	}
	if !recheckDeletionEvidence(ctx, repositoryPath, observedSHA, freshTarget, result) {
		return
	}
	prEvidence := openBranchPullRequests(ctx, repositoryPath, result.Repository, result.Branch)
	if prEvidence.err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("recheck pull-request evidence: %v", prEvidence.err)
		return
	}
	if prEvidence.openHead != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("branch became the head of open pull request %s", prEvidence.openHead.URL)
		return
	}
	if prEvidence.openBase != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("branch became the base of open pull request %s", prEvidence.openBase.URL)
		return
	}
	if result.SupersededAtOrigin {
		if err := reviewedRemoteForkGuard(ctx, repositoryPath, result.Repository); err != nil {
			result.Outcome, result.Error = "failed", err.Error()
			return
		}
	}
	canonical, err := openCanonicalRepository(repositoryPath)
	if err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("open canonical repository: %v", err)
		return
	}
	defer canonical.close()
	if len(options.PeerEvidence) > 0 || len(options.RequireHosts) > 0 {
		if err := validatePeerEvidence(options, []BranchCleanupResult{*result}, options.Now()); err != nil {
			result.Outcome, result.Error = "failed", fmt.Sprintf("recheck peer evidence immediately before remote deletion: %v", err)
			return
		}
	}
	if err := invokeCleanupExactRefDelete(cleanupRemoteRef, result.Branch, observedSHA, func(args ...string) error {
		return runSecureCleanupGitHelper(ctx, canonical, nil, nil, "", "", args...)
	}); err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("force-with-lease delete refs/heads/%s: %v", result.Branch, err)
		return
	}
	result.Applied, result.Outcome = true, "deleted"
}

// recheckBranchRetirementGuards repeats the non-content guards after the
// durable plan/archive work. A branch can become checked out or claimed while
// the receipt is being archived, so plan-time classification is insufficient.
func recheckBranchRetirementGuards(ctx context.Context, projectsRoot, repositoryPath string, result *BranchCleanupResult) bool {
	head, err := git(ctx, repositoryPath, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		result.Outcome, result.Error = "failed", fmt.Sprintf("recheck canonical HEAD: %v", err)
		return false
	}
	if isProtectedBranch(result.Branch, result.Base, strings.TrimSpace(head)) {
		result.Outcome, result.Error = "failed", "branch is now protected; refusing deletion"
		return false
	}
	checkedOut, diagnostic := checkedOutLocalBranches(ctx, repositoryPath)
	if diagnostic != "" {
		result.Outcome, result.Error = "failed", diagnostic
		return false
	}
	if projectsRoot != "" {
		claims, diagnostic := branchInUseIndex(ctx, projectsRoot, "")
		if diagnostic != "" {
			result.Outcome, result.Error = "failed", diagnostic
			return false
		}
		if _, claimed := claims[branchInUseKey(result.Repository, result.Branch)]; claimed {
			result.Outcome, result.Error = "failed", "branch became claimed by a live WB work log"
			return false
		}
	}
	if checkedOut[result.Branch] {
		result.Outcome, result.Error = "failed", "branch became checked out in a linked worktree"
		return false
	}
	return true
}

type branchCleanupReport struct {
	GeneratedAt time.Time             `json:"generated_at"`
	Base        string                `json:"base"`
	Scope       string                `json:"scope"`
	Apply       bool                  `json:"apply"`
	OlderThan   string                `json:"older_than"`
	Results     []BranchCleanupResult `json:"results"`
}

func writeBranchCleanupReport(reportDir string, options BranchCleanupOptions, now time.Time, results []BranchCleanupResult) (string, error) {
	return writeBranchCleanupReportInjected(reportDir, options, now, results, nil)
}

// writeBranchCleanupReportInjected is writeBranchCleanupReport's test seam
// (task-9 PR-3): every production call site reaches it only through
// writeBranchCleanupReport, which always passes a nil *filewrite.Injector,
// so production behaviour is unchanged; a test passes its own Injector
// directly to reach writeDurableFileInjected's or Rename's failure branch
// deterministically.
func writeBranchCleanupReportInjected(reportDir string, options BranchCleanupOptions, now time.Time, results []BranchCleanupResult, inj *filewrite.Injector) (string, error) {
	return writeBranchCleanupReportWithSync(reportDir, options, now, results, inj, syncDirectoryAndAncestors, syncDirectory)
}

func writeBranchCleanupReportWithSync(reportDir string, options BranchCleanupOptions, now time.Time, results []BranchCleanupResult, inj *filewrite.Injector, syncAncestors, syncFinal func(string) error) (string, error) {
	return writeBranchCleanupReportNamed(reportDir, "cleanup.json", options, now, results, inj, syncAncestors, syncFinal)
}

func writeBranchCleanupReportNamed(reportDir, name string, options BranchCleanupOptions, now time.Time, results []BranchCleanupResult, inj *filewrite.Injector, syncAncestors, syncFinal func(string) error) (string, error) {
	if err := rejectSymlinkAncestors(reportDir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return "", fmt.Errorf("create branch cleanup report directory: %w", err)
	}
	if err := syncAncestors(reportDir); err != nil {
		return "", err
	}
	report := branchCleanupReport{
		GeneratedAt: now, Base: options.Base, Scope: options.Scope, Apply: options.Apply,
		OlderThan: options.OlderThan.String(), Results: results,
	}
	content, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode branch cleanup report: %w", err)
	}
	content = append(content, '\n')
	path := filepath.Join(reportDir, name)
	temporary := path + ".tmp"
	if err := writeDurableFileInjected(temporary, content, 0o644, inj); err != nil {
		return "", fmt.Errorf("write branch cleanup report: %w", err)
	}
	if err := filewrite.Rename(temporary, path, inj); err != nil {
		return "", fmt.Errorf("activate branch cleanup report: %w", err)
	}
	if err := syncFinal(reportDir); err != nil {
		return "", err
	}
	return path, nil
}

func validateBranchCleanupReportDir(ctx context.Context, reportDir string, repositoryPaths map[string]string) error {
	if err := rejectSymlinkAncestors(reportDir); err != nil {
		return fmt.Errorf("unsafe branch cleanup report directory: %w", err)
	}
	for repository, sourcePath := range repositoryPaths {
		if sourcePath == "" {
			continue
		}
		sourceRoots, err := sourceRepositoryRoots(ctx, sourcePath)
		if err != nil {
			return fmt.Errorf("resolve source repository %s: %w", repository, err)
		}
		for _, sourceRoot := range sourceRoots {
			if pathIsWithin(reportDir, sourceRoot) {
				return fmt.Errorf("branch cleanup report directory %s is inside source repository %s; choose a location outside the clone or worktree", reportDir, repository)
			}
		}
	}
	return nil
}

func sourceRepositoryRoots(ctx context.Context, sourcePath string) ([]string, error) {
	output, err := git(ctx, sourcePath, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, root := range worktreePathsFromPorcelain(output) {
		absoluteRoot, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		roots = append(roots, absoluteRoot)
		if physicalRoot, err := filepath.EvalSymlinks(absoluteRoot); err == nil {
			roots = append(roots, physicalRoot)
		}
	}
	if len(roots) == 0 {
		return nil, errors.New("source repository has no registered worktree roots")
	}
	return compactStrings(roots), nil
}

func pathIsWithin(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func rejectSymlinkAncestors(path string) error {
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink", current)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
	}
}

func copyFileSHA256(source, destination string) (digest string, resultErr error) {
	return copyFileSHA256Injected(source, destination, nil)
}

// copyFileSHA256Injected is copyFileSHA256's test seam (task-9 PR-3):
// every production call site reaches it only through copyFileSHA256,
// which always passes a nil *filewrite.Injector, so production behaviour
// is unchanged; a test passes its own Injector directly to reach a
// create/sync/close failure branch deterministically. The streaming
// io.Copy through a hash is left bare -- no filewrite primitive fits a
// multi-writer copy.
func copyFileSHA256Injected(source, destination string, inj *filewrite.Injector) (digest string, resultErr error) {
	input, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, input.Close()) }()
	output, err := filewrite.CreateExclusivePath(destination, 0o600, inj)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(output, hash), input)
	syncErr := filewrite.Sync(output, destination, inj)
	closeErr := filewrite.Close(output, destination, inj)
	if copyErr != nil {
		return "", copyErr
	}
	if syncErr != nil {
		return "", syncErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func writeDurableFile(path string, content []byte, mode os.FileMode) error {
	return writeDurableFileInjected(path, content, mode, nil)
}

// writeDurableFileInjected is writeDurableFile's test seam (task-9 PR-3):
// every production call site reaches it only through writeDurableFile,
// which always passes a nil *filewrite.Injector, so production behaviour
// is unchanged; a test passes its own Injector directly to reach a
// create/write/sync/close failure branch deterministically. Sync and
// Close run unconditionally even after a write failure, and errors are
// checked in write, sync, close order -- preserved exactly, since two
// call sites (a direct manifest write and writeBranchCleanupReport's
// temp-file half) depend on this behaviour.
func writeDurableFileInjected(path string, content []byte, mode os.FileMode, inj *filewrite.Injector) error {
	file, err := filewrite.CreateExclusivePath(path, mode, inj)
	if err != nil {
		return err
	}
	writeErr := filewrite.Write(file, content, path, inj)
	syncErr := filewrite.Sync(file, path, inj)
	closeErr := filewrite.Close(file, path, inj)
	if writeErr != nil {
		return writeErr
	}
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func syncDirectoryAndAncestors(path string) error {
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		if err := syncDirectory(current); err != nil {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
	}
}

func syncDirectory(path string) error {
	return syncDirectoryWithObservation(path, nil)
}

func syncDirectoryWithObservation(path string, beforeSync func(*os.File)) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	if beforeSync != nil {
		beforeSync(directory)
	}
	syncErr := directory.Sync()
	closeErr := directory.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
