package worktrees

import (
	"context"
	"fmt"
	"strings"
)

// LaneCutReceipt is an orchestrator-produced proof that a task's last lane
// cut reached the default branch exactly (spec/features/lane-cut, REQ
// lane-cut-cleanup): Merge brought Cut's lane in as its second parent with
// git's own merge-tree result. Cleanup trusts it only while the cut is still
// the last the checkout's Work Log records and the checkout's local and
// origin heads both equal the cut's work head, re-checked under the task
// lock a cut takes.
type LaneCutReceipt struct {
	Repository string
	Task       string
	Worktree   string
	Cut        LaneCut
	Merge      string
}

// applyLaneCutReceipts marks a checkout landed when a receipt for it holds,
// and says why when one does not.
func applyLaneCutReceipts(receipts []LaneCutReceipt, entry *ListResult) {
	for _, receipt := range receipts {
		if !sameCheckoutPath(receipt.Worktree, entry.WorktreeDir) {
			continue
		}
		cuts, rejection := laneCutReceiptRejection(receipt, *entry)
		if rejection != "" {
			// The receipt is the only landing evidence a lane-cut checkout
			// has: its squashed lanes break history, so nothing else may
			// stand in for a failed proof.
			entry.IntegratedAtOrigin, entry.AbsorbedAtOrigin = false, false
			entry.AbsorbedByRejection = "lane cut receipt: " + rejection
			return
		}
		entry.IntegratedAtOrigin, entry.AbsorbedAtOrigin = true, true
		entry.AbsorbedBySHA, entry.AbsorbedByRejection = receipt.Merge, ""
		entry.laneCuts = cuts
		return
	}
}

func laneCutReceiptRejection(receipt LaneCutReceipt, entry ListResult) ([]LaneCut, string) {
	if receipt.Repository != entry.Repository || receipt.Task != entry.Task {
		return nil, "the checkout is not the receipt's task"
	}
	cuts, err := LaneCuts(entry.WorktreeDir)
	if err != nil {
		return nil, "the Work Log is unreadable: " + err.Error()
	}
	if len(cuts) == 0 || cuts[len(cuts)-1] != receipt.Cut {
		return nil, fmt.Sprintf("%s is no longer the last cut the Work Log records", receipt.Cut.Lane)
	}
	if entry.HeadSHA != receipt.Cut.WorkHead {
		return nil, fmt.Sprintf("the work branch is at %s, not the work head %s its last cut %s recorded", shortSHA(entry.HeadSHA), shortSHA(receipt.Cut.WorkHead), receipt.Cut.Lane)
	}
	if entry.RemoteHeadSHA != receipt.Cut.WorkHead {
		return nil, fmt.Sprintf("origin/%s is at %q, not the work head %s its last cut %s recorded", entry.Branch, shortSHA(entry.RemoteHeadSHA), shortSHA(receipt.Cut.WorkHead), receipt.Cut.Lane)
	}
	return cuts, ""
}

// retireRecordedLanes deletes each recorded lane from origin under an exact
// lease on its recorded SHA. A lane already gone is done; one at another SHA,
// or one whose deletion fails, stays and is reported.
func retireRecordedLanes(ctx context.Context, canonical string, cuts []LaneCut) ([]string, []string) {
	var retired, residue []string
	for _, cut := range cuts {
		listed, err := git(ctx, canonical, "ls-remote", "origin", "refs/heads/"+cut.Lane)
		if err != nil {
			residue = append(residue, cut.Lane+": "+err.Error())
			continue
		}
		fields := strings.Fields(listed)
		switch {
		case len(fields) == 0:
			continue
		case fields[0] != cut.LaneSHA:
			residue = append(residue, fmt.Sprintf("%s is at %s, not the recorded %s", cut.Lane, shortSHA(fields[0]), shortSHA(cut.LaneSHA)))
		default:
			if err := invokeCleanupExactRefDelete(cleanupRemoteRef, cut.Lane, cut.LaneSHA, func(args ...string) error {
				_, runErr := git(ctx, canonical, args...)
				return runErr
			}); err != nil {
				residue = append(residue, cut.Lane+": "+err.Error())
				continue
			}
			retired = append(retired, cut.Lane)
		}
	}
	return retired, residue
}
