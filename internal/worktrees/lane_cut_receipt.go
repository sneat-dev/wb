package worktrees

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sneat-dev/wb/internal/gitremote"
)

// LaneCutReceipt is an orchestrator-produced proof that a task's last lane
// cut reached origin's default branch with its work intact (spec/features/
// lane-cut, REQ lane-cut-cleanup), judged against DefaultBranch at the pinned
// DefaultTip through origin at OriginURL. Cleanup trusts it only while the
// cut is still the last the checkout's Work Log records, every recorded cut is
// one of the task's own lanes, no live session holds the checkout, and the
// checkout's local and origin heads both equal the cut's work head, all
// re-checked under the task lock a cut takes. Before deleting anything it
// also requires origin to be OriginURL for fetch and push alike and the
// default branch to be still at DefaultTip.
type LaneCutReceipt struct {
	Repository    string
	Task          string
	Worktree      string
	Cut           LaneCut
	Merge         string
	DefaultBranch string
	DefaultTip    string
	OriginURL     string
}

// applyLaneCutReceipts marks a checkout landed when a receipt for it holds,
// and says why when one does not.
func applyLaneCutReceipts(ctx context.Context, receipts []LaneCutReceipt, entry *ListResult) {
	for _, receipt := range receipts {
		if !sameCheckoutPath(receipt.Worktree, entry.WorktreeDir) {
			continue
		}
		cuts, rejection := laneCutReceiptRejection(ctx, receipt, *entry)
		if rejection != "" {
			// The receipt is the only landing evidence a lane-cut checkout
			// has: its squashed lanes break history, so nothing else may
			// stand in for a failed proof.
			entry.IntegratedAtOrigin, entry.AbsorbedAtOrigin = false, false
			entry.AbsorbedByRejection = "lane cut receipt: " + rejection
			entry.laneReceipt = nil
			return
		}
		entry.IntegratedAtOrigin, entry.AbsorbedAtOrigin = true, true
		entry.AbsorbedBySHA, entry.AbsorbedByRejection = receipt.Merge, ""
		entry.laneCuts, entry.laneReceipt = cuts, &receipt
		return
	}
}

// laneNumberPattern is the <n> of lane/<task>/<n>: a positive integer.
var laneNumberPattern = regexp.MustCompile(`^[1-9][0-9]*$`)

func laneCutReceiptRejection(ctx context.Context, receipt LaneCutReceipt, entry ListResult) ([]LaneCut, string) {
	if receipt.Repository != entry.Repository || receipt.Task != entry.Task {
		return nil, "the checkout is not the receipt's task"
	}
	if !validLaneBranchName(receipt.DefaultBranch) || !isGitObjectID(receipt.DefaultTip) || strings.TrimSpace(receipt.OriginURL) == "" {
		return nil, "the receipt names no pinned default branch tip and origin"
	}
	if entry.OwnerState == "active" {
		return nil, "a live session holds the checkout"
	}
	cuts, err := LaneCuts(entry.WorktreeDir)
	if err != nil {
		return nil, "the Work Log is unreadable: " + err.Error()
	}
	if len(cuts) == 0 || cuts[len(cuts)-1] != receipt.Cut {
		return nil, fmt.Sprintf("%s is no longer the last cut the Work Log records", receipt.Cut.Lane)
	}
	if rejection := recordedLanesRejection(ctx, entry.CanonicalDir, receipt.Task, cuts); rejection != "" {
		return nil, rejection
	}
	if entry.HeadSHA != receipt.Cut.WorkHead {
		return nil, fmt.Sprintf("the work branch is at %s, not the work head %s its last cut %s recorded", shortSHA(entry.HeadSHA), shortSHA(receipt.Cut.WorkHead), receipt.Cut.Lane)
	}
	if entry.RemoteHeadSHA != receipt.Cut.WorkHead {
		return nil, fmt.Sprintf("origin/%s is at %q, not the work head %s its last cut %s recorded", entry.Branch, shortSHA(entry.RemoteHeadSHA), shortSHA(receipt.Cut.WorkHead), receipt.Cut.Lane)
	}
	return cuts, ""
}

// recordedLanesRejection says why the recorded cuts may not all be deleted
// as task's lanes: one is not, or two name the same lane. One bad cut rejects
// the whole receipt.
func recordedLanesRejection(ctx context.Context, canonical, task string, cuts []LaneCut) string {
	seen := map[string]bool{}
	for _, cut := range cuts {
		if rejection := laneCutRejection(ctx, canonical, task, cut); rejection != "" {
			return rejection
		}
		if seen[cut.Lane] {
			return fmt.Sprintf("the Work Log records %s more than once", cut.Lane)
		}
		seen[cut.Lane] = true
	}
	return ""
}

// laneCutRejection says why a recorded cut may not be deleted as one of
// task's lanes: its name is not lane/<task>/<positive integer>, or its lane
// commit does not carry the work head the record names.
func laneCutRejection(ctx context.Context, canonical, task string, cut LaneCut) string {
	number, found := strings.CutPrefix(cut.Lane, "lane/"+task+"/")
	if !found || !laneNumberPattern.MatchString(number) {
		return fmt.Sprintf("the Work Log records %q, which is not one of task %s's lanes", cut.Lane, task)
	}
	trailer, err := git(ctx, canonical, "log", "-1", "--format=%(trailers:key=Wb-Work-Head,valueonly,separator=%x2C)", cut.LaneSHA)
	if err != nil || !isGitObjectID(cut.WorkHead) || strings.TrimSpace(trailer) != cut.WorkHead {
		return fmt.Sprintf("lane commit %s of %s does not carry the recorded work head %s", shortSHA(cut.LaneSHA), cut.Lane, shortSHA(cut.WorkHead))
	}
	return ""
}

// receiptBranchPattern is the branch-name shape orchestrate's validBranchName
// accepts, so a receipt's default branch never reaches git as an option or a
// revision expression.
var receiptBranchPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/+-]*$`)

func validLaneBranchName(name string) bool {
	return receiptBranchPattern.MatchString(name) && !strings.Contains(name, "..") && !strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".lock")
}

// retireReceiptLanes deletes the receipt's recorded lanes from origin, each
// under an exact lease on its recorded SHA, through the retained canonical
// handle deleteRef. First it binds origin, for fetch and push, configured and
// effective, to the receipt's OriginURL and repository, confirms the default
// branch is still at the tip the receipt was judged against, and classifies
// every lane: one already gone is done; one at another SHA, one heading or
// based by an open pull request, or one it cannot read keeps the task, and
// then nothing is deleted. An error keeps the task, naming each lane kept.
func retireReceiptLanes(ctx context.Context, entry ListResult, validate func() error, deleteRef func(...string) error) ([]string, error) {
	receipt := entry.laneReceipt
	if err := validate(); err != nil {
		return nil, err
	}
	if err := originsAgree(ctx, entry.CanonicalDir, "lane cleanup origin", func(raw string) error {
		return laneOriginURL(entry.Repository, receipt.OriginURL, raw)
	}); err != nil {
		return nil, err
	}
	tip, err := originBranchSHA(ctx, entry.CanonicalDir, receipt.DefaultBranch)
	if err != nil {
		return nil, err
	}
	if tip != receipt.DefaultTip {
		return nil, fmt.Errorf("origin/%s moved from %s to %q since the landing was judged", receipt.DefaultBranch, shortSHA(receipt.DefaultTip), shortSHA(tip))
	}
	if err := laneWorkSurvives(ctx, entry.CanonicalDir, *receipt, entry.laneCuts); err != nil {
		return nil, err
	}
	var present, kept []string
	for _, cut := range entry.laneCuts {
		reason, err := laneKeptReason(ctx, entry, cut)
		switch {
		case err != nil:
			kept = append(kept, cut.Lane+": "+err.Error())
		case reason != "":
			kept = append(kept, reason)
		default:
			if sha, _ := originBranchSHA(ctx, entry.CanonicalDir, cut.Lane); sha != "" {
				present = append(present, cut.Lane)
			}
		}
	}
	if len(kept) > 0 {
		return nil, fmt.Errorf("kept lanes: %s", strings.Join(kept, "; "))
	}
	if err := validate(); err != nil {
		return nil, err
	}
	var retired []string
	for _, cut := range entry.laneCuts {
		if !slices.Contains(present, cut.Lane) {
			continue
		}
		if err := invokeCleanupExactRefDelete(cleanupRemoteRef, cut.Lane, cut.LaneSHA, deleteRef); err != nil {
			return retired, fmt.Errorf("delete lane %s at %s: %w", cut.Lane, shortSHA(cut.LaneSHA), err)
		}
		retired = append(retired, cut.Lane)
	}
	return retired, nil
}

// laneWorkSurvives errs unless origin's default branch at the receipt's
// pinned tip still carries the task's work: the lane merge is not reverted
// there (landingReverted, as branch cleanup judges a landing), and on every
// path any of the task's lanes in the tip changed, the tip equals the last
// lane. A lane merged after a later one, a revert on the integration branch
// or the default branch, a later merge that drops the lane's content, or any
// later edit keeps the task (B8).
func laneWorkSurvives(ctx context.Context, canonical string, receipt LaneCutReceipt, cuts []LaneCut) error {
	reverted, err := landingReverted(ctx, canonical, receipt.Merge, receipt.DefaultTip)
	if err != nil {
		return err
	}
	if reverted {
		return fmt.Errorf("origin/%s reverted lane merge %s", receipt.DefaultBranch, shortSHA(receipt.Merge))
	}
	var paths []string
	for _, cut := range cuts {
		in, err := isAncestor(ctx, canonical, cut.LaneSHA, receipt.DefaultTip)
		if err != nil {
			return err
		}
		if !in {
			continue
		}
		changed, err := git(ctx, canonical, "diff-tree", "-r", "-z", "--name-only", "--no-commit-id", cut.LaneSHA)
		if err != nil {
			return err
		}
		for _, path := range strings.Split(changed, "\x00") {
			if path = strings.TrimSpace(path); path != "" && !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}
	// With no lane in the tip, paths is empty and the whole tree must equal
	// the last lane's.
	differ, err := git(ctx, canonical, append([]string{"--literal-pathspecs", "diff", "--no-renames", "--name-only", "-z", receipt.Cut.LaneSHA, receipt.DefaultTip, "--"}, paths...)...)
	if err != nil {
		return err
	}
	if differ = strings.Trim(differ, "\x00\n"); differ != "" {
		return fmt.Errorf("origin/%s differs from %s on %s, which its lanes changed (a later revert or edit)", receipt.DefaultBranch, receipt.Cut.Lane, strings.ReplaceAll(differ, "\x00", ", "))
	}
	return nil
}

// laneOriginURL accepts raw only when it is pin, the origin the landing was
// judged through, and names repository: by its GitHub URL, or as a local path
// whose last two segments are repository.
func laneOriginURL(repository, pin, raw string) error {
	remote, err := gitremote.Parse(raw)
	if raw != pin || err != nil || !strings.EqualFold(remote.Identity.Repository, repository) || remote.Identity.Host() != "github.com" && remote.Identity.Host() != "" {
		return fmt.Errorf("origin %s is not %s, the origin of %s the landing was judged through", raw, pin, repository)
	}
	return nil
}

// laneKeptReason says why cut keeps the task, "" when its lane is gone from
// origin or at its recorded SHA with no open pull request heading or based on
// it.
func laneKeptReason(ctx context.Context, entry ListResult, cut LaneCut) (string, error) {
	sha, err := originBranchSHA(ctx, entry.CanonicalDir, cut.Lane)
	switch {
	case err != nil:
		return "", err
	case sha == "":
		return "", nil
	case sha != cut.LaneSHA:
		return fmt.Sprintf("%s is at %s, not the recorded %s", cut.Lane, shortSHA(sha), shortSHA(cut.LaneSHA)), nil
	}
	evidence := openBranchPullRequests(ctx, entry.CanonicalDir, entry.Repository, cut.Lane)
	switch {
	case evidence.err != nil:
		return "", evidence.err
	case evidence.openHead != nil:
		return cut.Lane + " heads open pull request " + evidence.openHead.URL, nil
	case evidence.openBase != nil:
		return cut.Lane + " is the base of open pull request " + evidence.openBase.URL, nil
	}
	return "", nil
}

// originBranchSHA is the SHA origin's branch is at, "" when origin has none.
func originBranchSHA(ctx context.Context, canonical, branch string) (string, error) {
	listed, err := git(ctx, canonical, "ls-remote", "origin", "refs/heads/"+branch)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(listed)
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}
