package worktrees

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sneat-dev/wb/internal/gitremote"
	"github.com/sneat-dev/wb/internal/worktreelanding"
)

// LaneCutReceipt asks cleanup to retire a task whose last lane cut a landing
// into origin's DefaultBranch carried in, through origin at OriginURL (REQ
// lane-cut-cleanup). Cleanup re-checks it under the task lock a cut takes,
// and before each deletion proves the work's content is in the freshly
// fetched default branch (laneWorkInTip); it never trusts history.
type LaneCutReceipt struct {
	Repository    string
	Task          string
	Worktree      string
	Cut           LaneCut
	DefaultBranch string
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
		entry.AbsorbedBySHA, entry.AbsorbedByRejection = "", ""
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
	if !validLaneBranchName(receipt.DefaultBranch) || strings.TrimSpace(receipt.OriginURL) == "" {
		return nil, "the receipt names no default branch and origin"
	}
	if laneForeignOwner(entry.Owners) {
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
	// An origin work branch already gone was deleted by an interrupted cleanup.
	if entry.RemoteHeadSHA != "" && entry.RemoteHeadSHA != receipt.Cut.WorkHead {
		return nil, fmt.Sprintf("origin/%s is at %s, not the work head %s its last cut %s recorded", entry.Branch, shortSHA(entry.RemoteHeadSHA), shortSHA(receipt.Cut.WorkHead), receipt.Cut.Lane)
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

// laneCleanup is what lane cleanup reads and deletes through: the retained
// canonical handle's check, byte-exact reader and leased push, the work
// branch's open pull requests, and the checkout's live custody.
type laneCleanup struct {
	validate     func() error
	read         func(...string) ([]byte, error)
	deleteRef    func(...string) error
	pullRequests func() error
	owned        func() error
}

// retireLaneCutRemotes deletes a lane-cut task's lanes, then its origin work
// branch, while the claim exists, so an interruption leaves the task
// judgeable again. It binds origin to the receipt's OriginURL and pushes every
// leased deletion there. Before each stage, and before it returns to the seal,
// it proves the work is in the freshly fetched default branch
// (laneWorkInTip). Any lane that cannot go keeps the task, deleting nothing.
// It returns the lanes it deleted and whether the work branch went.
func retireLaneCutRemotes(ctx context.Context, entry *ListResult, cleanup laneCleanup) ([]string, bool, error) {
	origin := entry.laneReceipt.OriginURL
	if err := cleanup.validate(); err != nil {
		return nil, false, err
	}
	if err := originsAgree(ctx, entry.CanonicalDir, "lane cleanup origin", func(raw string) error {
		return laneOriginURL(entry.Repository, origin, raw)
	}); err != nil {
		return nil, false, err
	}
	if _, err := laneWorkInTip(ctx, *entry, cleanup.read); err != nil {
		return nil, false, err
	}
	var present []LaneCut
	var kept []string
	for _, cut := range entry.laneCuts {
		if there, keep := laneState(ctx, *entry, cut); keep != "" {
			kept = append(kept, keep)
		} else if there {
			present = append(present, cut)
		}
	}
	if len(kept) > 0 {
		return nil, false, fmt.Errorf("kept lanes: %s", strings.Join(kept, "; "))
	}
	if err := cleanup.validate(); err != nil {
		return nil, false, err
	}
	var retired []string
	for _, cut := range present {
		if err := invokeCleanupExactRefDeleteAt(cleanupRemoteRef, origin, cut.Lane, cut.LaneSHA, cleanup.deleteRef); err != nil {
			return retired, false, fmt.Errorf("delete lane %s at %s: %w", cut.Lane, shortSHA(cut.LaneSHA), err)
		}
		retired = append(retired, cut.Lane)
	}
	remoteDeleted := entry.RemoteHeadSHA != ""
	if remoteDeleted {
		if _, err := laneWorkInTip(ctx, *entry, cleanup.read); err != nil {
			return retired, false, err
		}
		if err := errors.Join(cleanup.pullRequests(), cleanup.validate()); err != nil {
			return retired, false, err
		}
		if err := invokeCleanupExactRefDeleteAt(cleanupRemoteRef, origin, entry.Branch, entry.RemoteHeadSHA, cleanup.deleteRef); err != nil {
			return retired, false, fmt.Errorf("delete remote branch %s at %s: %w", entry.Branch, entry.RemoteHeadSHA, err)
		}
		entry.RemoteHeadSHA = ""
	}
	tip, err := laneWorkInTip(ctx, *entry, cleanup.read)
	if err != nil {
		return retired, remoteDeleted, err
	}
	entry.AbsorbedBySHA = tip
	return retired, remoteDeleted, cleanup.owned()
}

// laneWorkInTip fetches origin's default branch and returns its tip when it
// holds, byte for byte, every path the work's own first-parent commits touched
// since the recorded base (a sync merge contributes only what it resolved) as
// the work head has it, and errs naming why otherwise. It judges content,
// never history, so a revert, a squash or a dropped merge all fail it.
func laneWorkInTip(ctx context.Context, entry ListResult, read func(...string) ([]byte, error)) (string, error) {
	receipt := entry.laneReceipt
	work := receipt.Cut.WorkHead
	manifest, err := ReadManifest(entry.WorktreeDir)
	if err != nil {
		return "", err
	}
	if !isGitObjectID(manifest.BaseSHA) {
		return "", fmt.Errorf("the checkout records no base, so nothing bounds the work")
	}
	if _, err := read("merge-base", "--is-ancestor", manifest.BaseSHA, work); err != nil {
		return "", fmt.Errorf("the work head %s does not descend from its base %s, so nothing bounds the work", shortSHA(work), shortSHA(manifest.BaseSHA))
	}
	tip, err := worktreelanding.FetchRemoteTargetHeadUncached(ctx, entry.CanonicalDir, receipt.DefaultBranch, remoteTargetFetchTimeout, fetchRemoteTargetPrivate)
	if err != nil {
		return "", err
	}
	touched, err := read("log", "--first-parent", "--no-renames", "--cc", "--name-only", "-z", "--format=", manifest.BaseSHA+".."+work)
	if err != nil {
		return "", err
	}
	differ, err := read("diff", "-z", "--no-renames", "--no-relative", "--ignore-submodules=none", "--name-only", work, tip)
	if err != nil {
		return "", err
	}
	paths, differs := nulPaths(touched), map[string]bool{}
	if len(paths) == 0 {
		return "", fmt.Errorf("the work changes nothing since its base, so nothing proves it landed")
	}
	for _, path := range nulPaths(differ) {
		differs[path] = true
	}
	for _, path := range paths {
		if differs[path] {
			return "", fmt.Errorf("origin/%s at %s does not hold the work's %q", receipt.DefaultBranch, shortSHA(tip), path)
		}
	}
	return tip, nil
}

// nulPaths splits git's -z path output exactly, byte for byte.
func nulPaths(output []byte) []string {
	var paths []string
	for _, path := range bytes.Split(output, []byte{0}) {
		if len(path) > 0 {
			paths = append(paths, string(path))
		}
	}
	return paths
}

// laneOriginURL accepts raw only when it names the same repository as pin,
// the origin the landing was judged through (host and owner/name, so an
// insteadOf rewrite between SSH and HTTPS agrees; a local path only exactly),
// and that repository is the task's.
func laneOriginURL(repository, pin, raw string) error {
	remote, err := gitremote.Parse(raw)
	pinned, pinErr := gitremote.Parse(pin)
	if err != nil || pinErr != nil || !remote.Identity.Equal(pinned.Identity) || !strings.EqualFold(remote.Identity.Repository, repository) {
		return fmt.Errorf("origin %s is not %s, the origin of %s the landing was judged through", raw, pin, repository)
	}
	return nil
}

// laneState reads cut's lane on origin once and returns whether it is there
// and, when it keeps the task, why: at another SHA, heading or based by an
// open pull request, or unreadable (M22: one classification).
func laneState(ctx context.Context, entry ListResult, cut LaneCut) (bool, string) {
	listed, err := git(ctx, entry.CanonicalDir, "ls-remote", "origin", "refs/heads/"+cut.Lane)
	fields := strings.Fields(listed)
	switch {
	case err != nil:
		return false, cut.Lane + ": " + err.Error()
	case len(fields) == 0:
		return false, ""
	case fields[0] != cut.LaneSHA:
		return true, fmt.Sprintf("%s is at %s, not the recorded %s", cut.Lane, shortSHA(fields[0]), shortSHA(cut.LaneSHA))
	}
	evidence := openBranchPullRequests(ctx, entry.CanonicalDir, entry.Repository, cut.Lane)
	switch {
	case evidence.err != nil:
		return true, cut.Lane + ": " + evidence.err.Error()
	case evidence.openHead != nil:
		return true, cut.Lane + " heads open pull request " + evidence.openHead.URL
	case evidence.openBase != nil:
		return true, cut.Lane + " is the base of open pull request " + evidence.openBase.URL
	}
	return true, ""
}

// laneCustodyFree errs when a live session has taken custody of the checkout
// since cleanup judged it.
func laneCustodyFree(home, worktree string) error {
	owners, err := lifecycleOwnerViews(home, worktree)
	if err != nil {
		return err
	}
	if laneForeignOwner(owners) {
		return fmt.Errorf("a live session took custody of %s", worktree)
	}
	return nil
}

// laneForeignOwner reports a live owner other than this process's own
// session: subagents and the merger share the harness PID a session
// registers, so that PID is consent.
func laneForeignOwner(owners []OwnerView) bool {
	self := CurrentIdentity().PID
	return slices.ContainsFunc(owners, func(owner OwnerView) bool {
		return owner.PID > 0 && owner.PID != self && owner.PIDStatus == "active"
	})
}
