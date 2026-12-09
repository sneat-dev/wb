package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/landinglane"
	"github.com/sneat-dev/wb/internal/unixcompat"
	"github.com/sneat-dev/wb/internal/wbhome"
)

// IntegrationReceiptMatch describes an active (non-terminal) WorktreeMergeReceipt
// whose candidate branch matches a branch being pushed via `wb git push`.
type IntegrationReceiptMatch struct {
	ReceiptPath           string              `json:"receipt_path"`
	ReceiptID             string              `json:"receipt_id"`
	Lane                  string              `json:"lane"`
	Target                string              `json:"target"`
	Branch                string              `json:"branch"`
	CandidateSHA          string              `json:"candidate_sha"`
	PublishedCandidateSHA string              `json:"published_candidate_sha,omitempty"`
	PullRequest           string              `json:"pull_request,omitempty"`
	Status                string              `json:"status"`
	LaneOwner             *landinglane.Record `json:"lane_owner,omitempty"`
}

// FindActiveIntegrationReceiptForBranch locates an active merge receipt in
// <wb-home>/reports/worktree-merge whose candidate branch matches (repository, branch).
// Returns (nil, nil) when no active receipt owns that candidate branch.
func FindActiveIntegrationReceiptForBranch(projectsRoot, repository, branch string) (*IntegrationReceiptMatch, error) {
	repository = strings.TrimSpace(repository)
	branch = strings.TrimSpace(branch)
	if repository == "" || branch == "" {
		return nil, nil
	}
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return nil, err
	}
	reportsDir := filepath.Join(home, "reports", "worktree-merge")
	entries, err := os.ReadDir(reportsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var best *IntegrationReceiptMatch
	var bestUpdated time.Time
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		if isWorktreeMergeSidecarFile(entry.Name()) {
			continue
		}
		path := filepath.Join(reportsDir, entry.Name())
		receipt, readErr := readWorktreeMergeReceipt(path)
		if readErr != nil {
			continue
		}
		if receipt.Repository != repository || receipt.Status == WorktreeMergeComplete {
			continue
		}
		if receipt.Candidate.Branch != branch {
			continue
		}
		if inactive, inactiveErr := worktreeMergeReceiptInactive(context.Background(), projectsRoot, receipt); inactiveErr != nil {
			return nil, inactiveErr
		} else if inactive {
			continue
		}
		lane := receipt.Lane
		if lane == "" {
			lane = worktreeMergeLaneID(receipt.Repository, receipt.Target)
		}
		if best == nil || receipt.UpdatedAt.After(bestUpdated) {
			bestUpdated = receipt.UpdatedAt
			best = &IntegrationReceiptMatch{
				ReceiptPath:           path,
				ReceiptID:             receipt.ID,
				Lane:                  lane,
				Target:                receipt.Target,
				Branch:                receipt.Candidate.Branch,
				CandidateSHA:          receipt.Candidate.SHA,
				PublishedCandidateSHA: receipt.PublishedCandidateSHA,
				PullRequest:           receipt.PullRequest,
				Status:                string(receipt.Status),
				LaneOwner:             receipt.LaneOwner,
			}
		}
	}
	return best, nil
}

// SyncIntegrationReceiptPublishedSHA atomically updates a merge receipt's
// Candidate.SHA and PublishedCandidateSHA after `wb git push` advances a
// WB-managed integration branch. It acquires an exclusive lock around the
// read-modify-write and enforces strict compare-and-swap on expectedPreviousSHA.
func SyncIntegrationReceiptPublishedSHA(receiptPath, expectedPreviousSHA, newSHA string, now time.Time) (WorktreeMergeReceipt, error) {
	newSHA = strings.TrimSpace(newSHA)
	if newSHA == "" {
		return WorktreeMergeReceipt{}, fmt.Errorf("new candidate SHA is required to sync merge receipt")
	}
	lockFile, err := os.OpenFile(receiptPath+".sync.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return WorktreeMergeReceipt{}, fmt.Errorf("open merge receipt lock %s: %w", receiptPath, err)
	}
	defer func() { _ = lockFile.Close() }()
	_ = unix.Flock(int(lockFile.Fd()), unix.LOCK_EX)
	defer func() { _ = unix.Flock(int(lockFile.Fd()), unix.LOCK_UN) }()

	receipt, err := readWorktreeMergeReceipt(receiptPath)
	if err != nil {
		return WorktreeMergeReceipt{}, err
	}
	expectedPreviousSHA = strings.TrimSpace(expectedPreviousSHA)
	if receipt.PublishedCandidateSHA != expectedPreviousSHA {
		return WorktreeMergeReceipt{}, fmt.Errorf(
			"merge receipt %s published_candidate_sha moved concurrently from %q to %q; inspect receipt before retrying",
			receipt.ID, expectedPreviousSHA, receipt.PublishedCandidateSHA,
		)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	receipt.Candidate.SHA = newSHA
	receipt.PublishedCandidateSHA = newSHA
	receipt.UpdatedAt = now
	if receipt.ValidationDeferral != nil && receipt.ValidationDeferral.CandidateSHA != newSHA {
		receipt.ValidationDeferral = nil
	}
	if receipt.Status == WorktreeMergeChecksFailed || receipt.Status == WorktreeMergeConflict {
		receipt.Status = WorktreeMergeChecksPending
		receipt.Failure = ""
	}
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		return WorktreeMergeReceipt{}, err
	}
	return receipt, nil
}

func worktreeMergeReceiptInactive(ctx context.Context, projectsRoot string, receipt WorktreeMergeReceipt) (bool, error) {
	if released, err := mergeReceiptReleasedByFailureEvidence(ctx, projectsRoot, receipt); err != nil || released {
		return released, err
	}
	if rebatched, err := hasPreparedWorktreeMergeRebatch(receipt); err != nil || rebatched {
		return rebatched, err
	}
	if _, _, absorbedErr := readWorktreeMergeTargetAbsorbedAcknowledgement(receipt); absorbedErr == nil {
		return true, nil
	}
	return false, nil
}

func isWorktreeMergeSidecarFile(name string) bool {
	return strings.HasSuffix(name, worktreeMergeUnpublishedConflictSuffix) ||
		strings.HasSuffix(name, worktreeMergeLandedFailureAcknowledgementSuffix) ||
		strings.HasSuffix(name, worktreeMergeConflictCandidateAdvanceSuffix) ||
		strings.HasSuffix(name, worktreeMergeValidationFailureSupersessionSuffix) ||
		strings.HasSuffix(name, worktreeMergeMissingCleanupAcknowledgementSuffix) ||
		strings.HasSuffix(name, worktreeMergeLegacyValidationFailureIdentitySuffix) ||
		strings.HasSuffix(name, worktreeMergeLegacyConflictIdentitySuffix) ||
		strings.HasSuffix(name, worktreeMergePreparedRebatchSuffix)
}
