package orchestrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"

	"github.com/sneat-dev/wb/internal/filewrite"
)

const (
	worktreeMergeStrandedLandingAcknowledgementSchemaVersion = 1
	worktreeMergeStrandedLandingAcknowledgementSuffix        = ".stranded-landing.ack.json"
)

// WorktreeMergeStrandedLandingAcknowledgement is a separate, append-only
// acknowledgement for a land/conflict receipt whose published pull request
// is proved MERGED at the receipted candidate or a strict descendant, and
// whose merge commit, observed head, and preserved candidate are all proved
// contained in the freshly fetched current remote target,
// using only GitHub's remote state. This receipt shape exists precisely
// because the candidate (and every receipted source) worktree is already
// gone -- typically because a resume's landing-result read failed on pure
// I/O after infrastructure cleanup raced ahead of it -- so no local git
// ancestry check against that worktree is possible. The historical merge
// receipt and every Work Log remain untouched; this acknowledgement only
// frees the merger lane for the next candidate.
type WorktreeMergeStrandedLandingAcknowledgement struct {
	SchemaVersion       int                 `json:"schema_version"`
	ID                  string              `json:"id"`
	Status              string              `json:"status"`
	ReceiptPath         string              `json:"receipt_path"`
	AcknowledgementPath string              `json:"acknowledgement_path"`
	ReceiptID           string              `json:"receipt_id"`
	ReceiptSHA256       string              `json:"receipt_sha256"`
	ReceiptStatus       WorktreeMergeStatus `json:"receipt_status"`
	Lane                string              `json:"lane"`
	Repository          string              `json:"repository"`
	Target              string              `json:"target"`
	ReceiptTargetSHA    string              `json:"receipt_target_sha"`
	CandidateSHA        string              `json:"candidate_sha"`
	// PublishedPredecessorSHA records the earlier published head when the
	// preserved candidate advanced before the landing could be confirmed.
	PublishedPredecessorSHA string `json:"published_predecessor_sha,omitempty"`
	PullRequest             string `json:"pull_request"`
	// PullRequestHeadSHA records a strict descendant of CandidateSHA that
	// GitHub reports as the merged pull request head. It is empty when the PR
	// head still exactly matches CandidateSHA. A descendant is accepted only
	// when GitHub proves both its ancestry and its containment in the current
	// remote target.
	PullRequestHeadSHA string `json:"pull_request_head_sha,omitempty"`
	// ProvedLandingSHA is GitHub's own server merge-result commit for
	// PullRequest, discovered live by this acknowledgement. The historical
	// receipt's own LandingSHA is deliberately left empty by this recovery
	// path: the tool itself never observed the landing at the time, and this
	// field records the later, separately audited proof instead.
	ProvedLandingSHA string `json:"proved_landing_sha"`
	CurrentTargetSHA string `json:"current_target_sha"`
	// CandidateLanding names which proof established that the receipted
	// candidate is contained in CurrentTargetSHA: "ancestor" for a plain
	// merge (direct git ancestry) or "tree-identical" for a squash merge (or
	// a single-commit rebase merge), where the candidate can never be an
	// ancestor because the merge rewrites it but the server merge commit's
	// tree matches the candidate's own tree exactly.
	CandidateLanding string `json:"candidate_landing"`
	// CandidateLandingTreeSHA is the tree SHA the two commits were proved to
	// share, set only when CandidateLanding is "tree-identical".
	CandidateLandingTreeSHA string                `json:"candidate_landing_tree_sha,omitempty"`
	Sources                 []WorktreeMergeSource `json:"sources"`
	Actor                   string                `json:"actor"`
	Reason                  string                `json:"reason"`
	RecordedAt              time.Time             `json:"recorded_at"`
}

// WorktreeMergeStrandedLandingAcknowledgementOptions configures
// AcknowledgeStrandedPullRequestLanding.
type WorktreeMergeStrandedLandingAcknowledgementOptions struct {
	ProjectsRoot string
	Receipt      string
	Apply        bool
	Actor        string
	Reason       string
}

// AcknowledgeStrandedPullRequestLanding proves, using only GitHub's remote
// state, that a land/conflict receipt's published candidate, or a strict
// descendant retaining it, merged and remains reachable from the current
// remote target, then records a separate
// audited acknowledgement so a fresh forward candidate can own the lane. It
// never reads or requires the candidate or any receipted source worktree:
// that infrastructure being gone is exactly the failure this recovers from.
// It never rewrites the historical receipt or any Work Log. This is a
// dry-run by default; --apply requires --actor and --reason.
func AcknowledgeStrandedPullRequestLanding(ctx context.Context, options WorktreeMergeStrandedLandingAcknowledgementOptions) (WorktreeMergeStrandedLandingAcknowledgement, error) {
	return acknowledgeStrandedPullRequestLanding(ctx, options, readWorktreeMergeReceipt, worktreeMergeReceiptSHA256, persistStrandedLandingAcknowledgement, githubRead)
}

func acknowledgeStrandedPullRequestLanding(ctx context.Context, options WorktreeMergeStrandedLandingAcknowledgementOptions, readReceipt func(string) (WorktreeMergeReceipt, error), hash func(string) (string, error), persist func(string, WorktreeMergeStrandedLandingAcknowledgement) error, readPR func(context.Context, string, ...string) (string, error)) (WorktreeMergeStrandedLandingAcknowledgement, error) {
	receiptPath, err := resolveWorktreeMergeReceiptPath(options.ProjectsRoot, options.Receipt)
	if err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}
	receipt, err := readReceipt(receiptPath)
	if err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}
	if err := validateStrandedLandingReceipt(receipt, receiptPath); err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}
	if options.Apply && (strings.TrimSpace(options.Actor) == "" || strings.TrimSpace(options.Reason) == "") {
		return WorktreeMergeStrandedLandingAcknowledgement{}, errors.New("--actor and --reason are required with --apply")
	}
	lockID := receipt.Lane
	lock, err := AcquireOperationLock(options.ProjectsRoot, lockID, true)
	if err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}
	defer func() { _ = lock.Release() }()

	// Every dynamic proof is queried live, under the lane lock: GitHub, never
	// a local worktree or any evidence gathered before this lock, is
	// authoritative for whether this candidate landed and still does.
	landingSHA, currentTarget, pullRequestHeadSHA, candidateLanding, candidateLandingTreeSHA, proofErr := proveStrandedPullRequestLandingWithRead(ctx, receipt, readPR)
	if proofErr != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, proofErr
	}

	receiptHash, err := hash(receiptPath)
	if err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}
	ackPath := strandedLandingAcknowledgementPath(receiptPath)
	ack := WorktreeMergeStrandedLandingAcknowledgement{
		SchemaVersion: worktreeMergeStrandedLandingAcknowledgementSchemaVersion,
		Status:        "stranded_landing_acknowledged",
		ReceiptPath:   receiptPath, AcknowledgementPath: ackPath,
		ReceiptID: receipt.ID, ReceiptSHA256: receiptHash, ReceiptStatus: receipt.Status, Lane: receipt.Lane,
		Repository: receipt.Repository, Target: receipt.Target, ReceiptTargetSHA: receipt.TargetSHA,
		CandidateSHA: receipt.Candidate.SHA, PullRequest: receipt.PullRequest, PullRequestHeadSHA: pullRequestHeadSHA,
		ProvedLandingSHA: landingSHA, CurrentTargetSHA: currentTarget,
		CandidateLanding: candidateLanding, CandidateLandingTreeSHA: candidateLandingTreeSHA,
		Sources: append([]WorktreeMergeSource(nil), receipt.Sources...),
		Actor:   strings.TrimSpace(options.Actor), Reason: strings.TrimSpace(options.Reason), RecordedAt: time.Now().UTC(),
	}
	if receipt.PublishedCandidateSHA != receipt.Candidate.SHA {
		ack.PublishedPredecessorSHA = receipt.PublishedCandidateSHA
	}
	ack.ID = strandedLandingAcknowledgementID(ack)
	if existing, readErr := readStrandedLandingAcknowledgement(ackPath, receipt); readErr == nil {
		if existing.ProvedLandingSHA != landingSHA || existing.CurrentTargetSHA != currentTarget ||
			existing.PullRequestHeadSHA != pullRequestHeadSHA ||
			existing.CandidateLanding != candidateLanding || existing.CandidateLandingTreeSHA != candidateLandingTreeSHA {
			return WorktreeMergeStrandedLandingAcknowledgement{}, fmt.Errorf("acknowledgement %s binds different landing or target evidence", ackPath)
		}
		return existing, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return WorktreeMergeStrandedLandingAcknowledgement{}, readErr
	}
	if !options.Apply {
		return ack, nil
	}
	if err := persist(ackPath, ack); err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}
	return ack, nil
}

// validateStrandedLandingReceipt narrowly scopes eligibility to the exact
// shape of a stranded publish: a non-terminal land-phase receipt that never
// recorded a landing SHA but did publish a candidate (or its proved ancestor)
// in a pull request. A real merge conflict
// during prepare (wrong phase), a land conflict before any PR existed (no
// PullRequest), and an already-landed post-target CI failure (LandingSHA
// set; that is acknowledge-landed-failed's territory) are all excluded.
func validateStrandedLandingReceipt(receipt WorktreeMergeReceipt, receiptPath string) error {
	if receipt.ReceiptPath != receiptPath || receipt.ID == "" || receipt.Lane == "" || receipt.Lane != worktreeMergeLaneID(receipt.Repository, receipt.Target) {
		return fmt.Errorf("receipt %s has inconsistent immutable receipt identity", receiptPath)
	}
	if receipt.Phase != WorktreeMergePhaseLand || !recoverableStrandedLandingStatus(receipt.Status) {
		return fmt.Errorf("receipt %s is %s/%s, want recoverable land receipt with a stranded published pull request", receiptPath, receipt.Phase, receipt.Status)
	}
	if receipt.LandingSHA != "" {
		return fmt.Errorf("receipt %s already recorded a landing SHA %s; use acknowledge-landed-failed for a landed_post_target_ci_failed receipt instead", receiptPath, receipt.LandingSHA)
	}
	if receipt.PullRequest == "" {
		return fmt.Errorf("receipt %s has no published pull request to prove", receiptPath)
	}
	if receipt.Repository == "" || receipt.Target == "" || receipt.TargetSHA == "" || receipt.Candidate.SHA == "" {
		return fmt.Errorf("receipt %s lacks complete immutable repository, target, or candidate identity", receiptPath)
	}
	if receipt.PublishedCandidateSHA == "" {
		return fmt.Errorf("receipt %s has no published candidate SHA to prove", receiptPath)
	}
	return nil
}

func recoverableStrandedLandingStatus(status WorktreeMergeStatus) bool {
	switch status {
	case WorktreeMergeConflict, WorktreeMergePublished, WorktreeMergeChecksPending, WorktreeMergeChecksFailed:
		return true
	default:
		return false
	}
}

// recoverAlreadyMergedPublishedWorktreeMerge is the automatic resume path for
// a pull request landed after worktree merge published it. It runs only when
// the integration worktree is gone, proves the merge from GitHub's current
// state, and advances the mutable in-flight receipt to the normal landed phase.
// The caller still performs post-target CI, canonical sync, and receipt-gated
// cleanup; remote PR state alone never terminalizes the lane.
func recoverAlreadyMergedPublishedWorktreeMerge(ctx context.Context, receipt *WorktreeMergeReceipt) (bool, error) {
	if receipt == nil || receipt.PullRequest == "" || receipt.LandingSHA != "" || receipt.Candidate.Worktree == "" {
		return false, nil
	}
	if _, err := os.Lstat(receipt.Candidate.Worktree); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect published candidate worktree: %w", err)
	}
	if err := validateStrandedLandingReceipt(*receipt, receipt.ReceiptPath); err != nil {
		return false, err
	}
	landing, _, head, proofKind, _, err := proveStrandedPullRequestLanding(ctx, *receipt)
	if err != nil {
		return false, err
	}
	previous, err := targetBeforeServerMerge(ctx, *receipt, landing, head, proofKind)
	if err != nil {
		return false, err
	}
	// Not the current target head: that may already hold other people's commits.
	receipt.PreviousTargetSHA, receipt.LandingSHA = previous, landing
	// Any stored checks describe the published candidate, not the target after
	// GitHub merged it. The recursive landed pass must obtain a fresh target
	// receipt before synchronization or cleanup.
	receipt.Checks = githubchecks.PullRequestWaitResult{}
	receipt.Status = WorktreeMergeLanded
	receipt.Failure = ""
	receipt.UpdatedAt = time.Now().UTC()
	if err := persistWorktreeMergeReceipt(*receipt); err != nil {
		return false, err
	}
	return true, nil
}

// targetBeforeServerMerge returns the target commit that a proved server merge
// started from, so that previous..landing holds this landing and nothing else.
// head is the merged pull-request head when it is not the candidate itself. It
// refuses a shape that does not prove the range, such as a rebase of several
// commits, whose last commit alone names no starting point.
func targetBeforeServerMerge(ctx context.Context, receipt WorktreeMergeReceipt, landing, head, proofKind string) (string, error) {
	if landing == receipt.Candidate.SHA {
		// The target was fast-forwarded to the candidate, which contains the
		// recorded target.
		if receipt.PreviousTargetSHA != "" {
			return receipt.PreviousTargetSHA, nil
		}
		return receipt.TargetSHA, nil
	}
	if head == "" {
		head = receipt.Candidate.SHA
	}
	parents, err := pullRequestCommitParents(ctx, receipt.Repository, landing)
	if err != nil {
		return "", err
	}
	reason := fmt.Sprintf("it has %d parents and is no merge of head %s", len(parents), head)
	switch {
	case len(parents) == 2 && parents[1] == head:
		return parents[0], nil
	case len(parents) == 1 && proofKind == "tree-identical":
		contains, unknown := githubchecks.ContainsTarget(ctx, receipt.Repository, parents[0], receipt.Candidate.SHA)
		if contains {
			return parents[0], nil
		}
		if reason = unknown; reason == "" {
			reason = fmt.Sprintf("its parent %s is not in the candidate", parents[0])
		}
	}
	return "", fmt.Errorf("pull request %s is merged, but merge commit %s does not prove which commits it brought in: %s; WB records no landing; check the target, then release the lane with `wb worktree merge acknowledge-stranded-landing %s --apply --actor <who> --reason <why>`",
		receipt.PullRequest, landing, reason, receipt.ReceiptPath)
}

type strandedPullRequestLandingView struct {
	State       string `json:"state"`
	MergedAt    string `json:"mergedAt"`
	HeadRefOID  string `json:"headRefOid"`
	BaseRefName string `json:"baseRefName"`
	MergeCommit struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
}

// proveStrandedPullRequestLanding proves a stranded receipt's landing using
// only GitHub's remote state: the published pull request reports MERGED at
// the receipted candidate head or a strict descendant, the exact server merge
// commit, observed head, and receipted candidate are reachable from the freshly
// fetched current target, and the receipted candidate still contains its own
// recorded pre-merge target. Every call passes an empty working directory: none of
// this proof may depend on a local worktree, because this receipt shape is
// defined by that worktree already being gone.
func proveStrandedPullRequestLanding(ctx context.Context, receipt WorktreeMergeReceipt) (landingSHA, currentTargetSHA, pullRequestHeadSHA, candidateLanding, candidateLandingTreeSHA string, err error) {
	return proveStrandedPullRequestLandingWithRead(ctx, receipt, githubRead)
}

func proveStrandedPullRequestLandingWithRead(ctx context.Context, receipt WorktreeMergeReceipt, readPR func(context.Context, string, ...string) (string, error)) (landingSHA, currentTargetSHA, pullRequestHeadSHA, candidateLanding, candidateLandingTreeSHA string, err error) {
	output, readErr := readPR(ctx, "", "pr", "view", receipt.PullRequest, "--repo", receipt.Repository,
		"--json", "state,mergedAt,mergeCommit,headRefOid,baseRefName")
	if readErr != nil {
		return "", "", "", "", "", fmt.Errorf("read pull-request landing state: %w", readErr)
	}
	var view strandedPullRequestLandingView
	if jsonErr := json.Unmarshal([]byte(output), &view); jsonErr != nil {
		return "", "", "", "", "", fmt.Errorf("decode pull-request landing state: %w", jsonErr)
	}
	if view.BaseRefName != receipt.Target {
		return "", "", "", "", "", fmt.Errorf("pull request %s targets %s, not receipted target %s", receipt.PullRequest, view.BaseRefName, receipt.Target)
	}
	if view.HeadRefOID == "" {
		return "", "", "", "", "", fmt.Errorf("pull request %s returned no head commit", receipt.PullRequest)
	}
	observedPullRequestHead := ""
	if view.HeadRefOID != receipt.Candidate.SHA {
		if contains, reason := githubchecks.ContainsTarget(ctx, receipt.Repository, receipt.Candidate.SHA, view.HeadRefOID); !contains {
			if reason == "" {
				reason = fmt.Sprintf("pull request %s head %s does not contain exact receipted candidate %s", receipt.PullRequest, view.HeadRefOID, receipt.Candidate.SHA)
			}
			return "", "", "", "", "", errors.New(reason)
		}
		observedPullRequestHead = view.HeadRefOID
	}
	if view.State != "MERGED" {
		return "", "", "", "", "", fmt.Errorf("pull request %s is %s, not MERGED", receipt.PullRequest, view.State)
	}
	if view.MergedAt == "" || view.MergeCommit.OID == "" {
		return "", "", "", "", "", fmt.Errorf("pull request %s reports MERGED without a merge time or server merge commit", receipt.PullRequest)
	}
	currentTarget, headReason := githubchecks.TargetHead(ctx, receipt.Repository, receipt.Target)
	if currentTarget == "" {
		return "", "", "", "", "", fmt.Errorf("read current remote target %s: %s", receipt.Target, headReason)
	}
	if contains, reason := githubchecks.ContainsTarget(ctx, receipt.Repository, view.MergeCommit.OID, currentTarget); !contains {
		if reason == "" {
			reason = fmt.Sprintf("current remote target %s does not contain proved merge commit %s", currentTarget, view.MergeCommit.OID)
		}
		return "", "", "", "", "", errors.New(reason)
	}
	if observedPullRequestHead != "" {
		if contains, reason := githubchecks.ContainsTarget(ctx, receipt.Repository, observedPullRequestHead, currentTarget); !contains {
			if reason == "" {
				reason = fmt.Sprintf("current remote target %s does not contain observed pull request head %s", currentTarget, observedPullRequestHead)
			}
			return "", "", "", "", "", errors.New(reason)
		}
	}
	// A plain (non-squash, non-rebase) merge keeps the receipted candidate as
	// an ancestor of the current target: prefer that direct ancestry proof.
	// A squash merge -- and a rebase merge of a single-commit candidate,
	// which rebases to a tree-identical commit -- rewrites the merged
	// commit, so the candidate can never be an ancestor even though it
	// landed exactly. In that case, fall back to proving the server merge
	// commit's tree is identical to the candidate's own tree, reading both
	// trees from GitHub's own remote state.
	proofKind := "ancestor"
	var landingTreeSHA string
	if contains, reason := githubchecks.ContainsTarget(ctx, receipt.Repository, receipt.Candidate.SHA, currentTarget); !contains {
		identical, treeSHA, treeErr := candidateTreeIdenticalToMergeCommit(ctx, receipt.Repository, view.MergeCommit.OID, receipt.Candidate.SHA)
		if treeErr != nil {
			return "", "", "", "", "", treeErr
		}
		if !identical {
			if reason == "" {
				reason = fmt.Sprintf("current remote target %s does not contain receipted candidate %s", currentTarget, receipt.Candidate.SHA)
			}
			return "", "", "", "", "", errors.New(reason)
		}
		proofKind = "tree-identical"
		landingTreeSHA = treeSHA
	}
	if contains, reason := githubchecks.ContainsTarget(ctx, receipt.Repository, receipt.TargetSHA, receipt.Candidate.SHA); !contains {
		if reason == "" {
			reason = fmt.Sprintf("receipted candidate %s no longer contains its own recorded pre-merge target %s", receipt.Candidate.SHA, receipt.TargetSHA)
		}
		return "", "", "", "", "", errors.New(reason)
	}
	if receipt.PublishedCandidateSHA != "" && receipt.PublishedCandidateSHA != receipt.Candidate.SHA {
		if contains, reason := githubchecks.ContainsTarget(ctx, receipt.Repository, receipt.PublishedCandidateSHA, receipt.Candidate.SHA); !contains {
			if reason == "" {
				reason = fmt.Sprintf("receipted candidate %s does not contain published predecessor %s", receipt.Candidate.SHA, receipt.PublishedCandidateSHA)
			}
			return "", "", "", "", "", errors.New(reason)
		}
	}
	return view.MergeCommit.OID, currentTarget, observedPullRequestHead, proofKind, landingTreeSHA, nil
}

type githubCommitTreeView struct {
	Tree struct {
		SHA string `json:"sha"`
	} `json:"tree"`
}

// commitTreeSHA reads a commit's tree SHA from GitHub's own remote state.
func commitTreeSHA(ctx context.Context, repository, sha string) (string, error) {
	output, err := githubGet(ctx, "", repository, sha, "", "repos/"+repository+"/git/commits/"+sha)
	if err != nil {
		return "", fmt.Errorf("read commit %s: %w", sha, err)
	}
	var view githubCommitTreeView
	if jsonErr := json.Unmarshal(output, &view); jsonErr != nil {
		return "", fmt.Errorf("decode commit %s: %w", sha, jsonErr)
	}
	tree := strings.TrimSpace(view.Tree.SHA)
	if tree == "" {
		return "", fmt.Errorf("GitHub commit %s returned no tree SHA", sha)
	}
	return tree, nil
}

// candidateTreeIdenticalToMergeCommit proves a squash (or single-commit
// rebase) merge landed the candidate exactly, by comparing the server merge
// commit's tree against the candidate's own tree -- both read live from
// GitHub, never from a local worktree.
func candidateTreeIdenticalToMergeCommit(ctx context.Context, repository, mergeCommitSHA, candidateSHA string) (bool, string, error) {
	mergeTree, err := commitTreeSHA(ctx, repository, mergeCommitSHA)
	if err != nil {
		return false, "", err
	}
	candidateTree, err := commitTreeSHA(ctx, repository, candidateSHA)
	if err != nil {
		return false, "", err
	}
	return mergeTree == candidateTree, mergeTree, nil
}

func strandedLandingAcknowledgementID(ack WorktreeMergeStrandedLandingAcknowledgement) string {
	hash := sha256.New()
	for _, value := range []string{
		ack.ReceiptID, ack.ReceiptPath, ack.ReceiptSHA256, string(ack.ReceiptStatus), ack.ReceiptTargetSHA,
		ack.CandidateSHA, ack.PullRequest, ack.ProvedLandingSHA, ack.CurrentTargetSHA,
		ack.CandidateLanding, ack.CandidateLandingTreeSHA,
	} {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	if ack.PullRequestHeadSHA != "" {
		_, _ = hash.Write([]byte("pull-request-head"))
		_, _ = hash.Write([]byte{0})
		_, _ = hash.Write([]byte(ack.PullRequestHeadSHA))
		_, _ = hash.Write([]byte{0})
	}
	if ack.PublishedPredecessorSHA != "" {
		_, _ = hash.Write([]byte("published-predecessor"))
		_, _ = hash.Write([]byte{0})
		_, _ = hash.Write([]byte(ack.PublishedPredecessorSHA))
		_, _ = hash.Write([]byte{0})
	}
	for _, source := range ack.Sources {
		for _, value := range []string{source.Task, source.Worktree, source.Branch, source.SHA} {
			_, _ = hash.Write([]byte(value))
			_, _ = hash.Write([]byte{0})
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func strandedLandingAcknowledgementPath(receiptPath string) string {
	return receiptPath + worktreeMergeStrandedLandingAcknowledgementSuffix
}

func persistStrandedLandingAcknowledgement(path string, ack WorktreeMergeStrandedLandingAcknowledgement) error {
	return persistStrandedLandingAcknowledgementInjected(path, ack, nil)
}

// persistStrandedLandingAcknowledgementInjected is
// persistStrandedLandingAcknowledgement's test seam (task-9 PR-4): every
// production call site reaches it only through
// persistStrandedLandingAcknowledgement, which always passes a nil
// *filewrite.Injector, so production behaviour is unchanged; a test passes
// its own Injector directly to reach a create/chmod/write/sync/close/rename
// failure branch deterministically.
func persistStrandedLandingAcknowledgementInjected(path string, ack WorktreeMergeStrandedLandingAcknowledgement, inj *filewrite.Injector) error {
	return persistMergeAcknowledgement(path, ".stranded-landing-ack-*.tmp", ack, filewrite.Rename, inj)
}

func readStrandedLandingAcknowledgement(path string, receipt WorktreeMergeReceipt) (WorktreeMergeStrandedLandingAcknowledgement, error) {
	var ack WorktreeMergeStrandedLandingAcknowledgement
	if err := readMergeAcknowledgement(path, "stranded-landing acknowledgement", &ack); err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}

	receiptHash, err := worktreeMergeReceiptSHA256(receipt.ReceiptPath)
	if err != nil {
		return WorktreeMergeStrandedLandingAcknowledgement{}, err
	}
	if ack.SchemaVersion != worktreeMergeStrandedLandingAcknowledgementSchemaVersion || ack.Status != "stranded_landing_acknowledged" ||
		ack.AcknowledgementPath != path || ack.ReceiptPath != receipt.ReceiptPath || ack.ReceiptID != receipt.ID || ack.ReceiptSHA256 != receiptHash ||
		ack.ReceiptStatus != receipt.Status || ack.Lane != receipt.Lane || ack.Repository != receipt.Repository || ack.Target != receipt.Target ||
		ack.ReceiptTargetSHA != receipt.TargetSHA || ack.CandidateSHA != receipt.Candidate.SHA || ack.PullRequest != receipt.PullRequest ||
		((receipt.PublishedCandidateSHA == receipt.Candidate.SHA && ack.PublishedPredecessorSHA != "") ||
			(receipt.PublishedCandidateSHA != receipt.Candidate.SHA && ack.PublishedPredecessorSHA != receipt.PublishedCandidateSHA)) ||
		ack.ProvedLandingSHA == "" || ack.CurrentTargetSHA == "" || !sameWorktreeMergeSources(ack.Sources, receipt.Sources) ||
		ack.PullRequestHeadSHA == ack.CandidateSHA ||
		(ack.CandidateLanding != "ancestor" && ack.CandidateLanding != "tree-identical") ||
		(ack.CandidateLanding == "tree-identical" && ack.CandidateLandingTreeSHA == "") ||
		(ack.CandidateLanding == "ancestor" && ack.CandidateLandingTreeSHA != "") ||
		ack.Actor == "" || ack.Reason == "" || ack.RecordedAt.IsZero() || ack.ID != strandedLandingAcknowledgementID(ack) {
		return WorktreeMergeStrandedLandingAcknowledgement{}, fmt.Errorf("stranded-landing acknowledgement %s has invalid immutable identity", path)
	}
	return ack, nil
}

func hasStrandedLandingAcknowledgement(receipt WorktreeMergeReceipt) (bool, error) {
	_, err := readStrandedLandingAcknowledgement(strandedLandingAcknowledgementPath(receipt.ReceiptPath), receipt)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}
