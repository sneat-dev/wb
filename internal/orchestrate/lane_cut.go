package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreeproof"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Lane cuts (spec/features/lane-cut): the work branch is pushed freely and
// never rewritten; `wb lane cut` makes lane/<task>/<n>, one commit on the
// integration branch whose tree is the work branch merged onto it, and
// records the published cut in the task's Work Log. A cut never deletes a
// lane.

// Lane cut findings (REQ lane-cut-refusals); every one exits 1.
const (
	LaneCutDirty    = "lane-cut-dirty"
	LaneCutUnpushed = "lane-cut-unpushed"
	LaneCutConflict = "lane-cut-conflict"
	LaneCutEmpty    = "lane-cut-empty"
	LaneCutInvalid  = "lane-cut-invalid"
	LaneCutBusy     = "lane-cut-busy"
)

// laneTaskPattern is one branch-name path segment.
var laneTaskPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)

// LaneCutOptions configures `wb lane cut`.
type LaneCutOptions struct {
	ProjectsRoot string
	Worktree     string
	Integration  string

	run      runner.Runner
	resolve  func(ctx context.Context, projectsRoot, path string) (worktrees.LaneCutWorktree, error)
	lock     func(projectsRoot, task string) (func(), error)
	record   func(ctx context.Context, projectsRoot, worktree string, cut worktrees.LaneCut) error
	recorded func(worktree string) ([]worktrees.LaneCut, error)
}

// LaneCutResult is what `wb lane cut` prints.
type LaneCutResult struct {
	SchemaVersion int         `json:"v"`
	Outcome       LandOutcome `json:"outcome"`
	Finding       string      `json:"finding,omitempty"`
	Reason        string      `json:"reason"`
	Task          string      `json:"task,omitempty"`
	Integration   string      `json:"integration"`
	Lane          string      `json:"lane,omitempty"`
	LaneSHA       string      `json:"lane_sha,omitempty"`
	WorkHead      string      `json:"work_head,omitempty"`
	Tree          string      `json:"tree,omitempty"`
	// MergeBase is the previous cut's work head when it was used as the merge
	// base of this cut.
	MergeBase string   `json:"merge_base,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
}

// ExitCode is 0 for a cut and 1 for every finding.
func (result LaneCutResult) ExitCode() int {
	if result.Outcome == LandSuccess {
		return 0
	}
	return 1
}

func (result LaneCutResult) finding(code, reason string) LaneCutResult {
	result.Outcome, result.Finding, result.Reason = LandFindings, code, reason
	return result
}

// MarshalLaneCutResult renders the JSON object.
func MarshalLaneCutResult(result LaneCutResult) ([]byte, error) {
	return json.MarshalIndent(result, "", "  ")
}

// LaneCutText renders the text form.
func LaneCutText(result LaneCutResult) string {
	var text strings.Builder
	if result.Outcome == LandSuccess {
		fmt.Fprintf(&text, "%s %s\n", result.Lane, result.LaneSHA)
	} else {
		fmt.Fprintf(&text, "%s: %s\nfinding: %s\n", result.Outcome, result.Reason, result.Finding)
	}
	for _, path := range result.Conflicts {
		fmt.Fprintf(&text, "  conflict: %s\n", path)
	}
	return text.String()
}

func (options LaneCutOptions) resolvePorts() LaneCutOptions {
	if options.run == nil {
		options.run = defaultRunner
	}
	if options.resolve == nil {
		options.resolve = worktrees.ResolveLaneCutWorktree
	}
	if options.lock == nil {
		options.lock = worktrees.LockLaneCutTask
	}
	if options.record == nil {
		options.record = worktrees.RecordLaneCut
	}
	if options.recorded == nil {
		options.recorded = worktrees.LaneCuts
	}
	return options
}

// CutLane is `wb lane cut`.
func CutLane(ctx context.Context, options LaneCutOptions) (LaneCutResult, error) {
	options = options.resolvePorts()
	result := LaneCutResult{SchemaVersion: 1, Integration: options.Integration}
	if !validBranchName(options.Integration) {
		return result.finding(LaneCutInvalid, fmt.Sprintf("--integration %q is not a branch name WB accepts", options.Integration)), nil
	}
	worktree, err := options.resolve(ctx, options.ProjectsRoot, options.Worktree)
	if err != nil {
		return result.finding(LaneCutInvalid, fmt.Sprintf("%s is not a WB worktree with an active task: %v", options.Worktree, err)), nil
	}
	result.Task = worktree.Task
	if !laneTaskPattern.MatchString(worktree.Task) || !validBranchName("lane/"+worktree.Task+"/1") || !validBranchName(worktree.Branch) {
		return result.finding(LaneCutInvalid, fmt.Sprintf("task %q or branch %q cannot name a lane branch lane/<task>/<n>", worktree.Task, worktree.Branch)), nil
	}
	// One cut of a task at a time: numbering, publication and
	// the record happen under the task's operation lock.
	release, err := options.lock(options.ProjectsRoot, worktree.Task)
	if errors.Is(err, worktreeclaims.ErrOperationLockHeld) {
		return result.finding(LaneCutBusy, fmt.Sprintf("another WB operation holds task %s; rerun when it finishes", worktree.Task)), nil
	}
	if err != nil {
		return result, err
	}
	defer release()
	git := batchGit{run: options.run, dir: worktree.Root}
	if status, err := git.out(ctx, "status", "--porcelain"); err != nil {
		return result, err
	} else if status != "" {
		return result.finding(LaneCutDirty, fmt.Sprintf("%s has uncommitted changes; commit and push them to %s first", worktree.Root, worktree.Branch)), nil
	}
	if result.WorkHead, err = git.out(ctx, "rev-parse", "HEAD"); err != nil {
		return result, err
	}
	if finding, err := workHeadPushed(ctx, git, worktree.Branch, result.WorkHead); err != nil || finding != "" {
		return result.finding(LaneCutUnpushed, finding), err
	}
	integrationRef := "refs/remotes/origin/" + options.Integration
	if _, err := git.out(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+options.Integration+":"+integrationRef); err != nil {
		return result.finding(LaneCutInvalid, fmt.Sprintf("fetch origin %s: %v", options.Integration, err)), nil
	}
	// Every later step uses this one immutable commit: a concurrent fetch
	// moving the remote-tracking ref must not change the lane's parent.
	integration, err := git.out(ctx, "rev-parse", integrationRef+"^{commit}")
	if err != nil {
		return result, err
	}
	cuts, err := options.recorded(worktree.Root)
	if err != nil {
		return result, err
	}
	base, err := mergedCutBase(ctx, git, cuts, integration)
	if err != nil {
		return result, err
	}
	result.MergeBase = base
	tree, conflicts, err := laneTree(ctx, git, integration, result.WorkHead, base)
	if err != nil {
		return result, err
	}
	if conflicts != nil {
		result.Conflicts = conflicts
		return result.finding(LaneCutConflict, fmt.Sprintf("%s conflicts with origin/%s in %s; merge origin/%s into %s, resolve, push, and cut again",
			worktree.Branch, options.Integration, strings.Join(conflicts, ", "), options.Integration, worktree.Branch)), nil
	}
	result.Tree = tree
	if integrationTree, err := git.out(ctx, "rev-parse", integration+"^{tree}"); err != nil {
		return result, err
	} else if integrationTree == tree {
		return result.finding(LaneCutEmpty, fmt.Sprintf("merging %s at %s onto origin/%s changes nothing; there is nothing to cut",
			worktree.Branch, shortMergeRevision(result.WorkHead), options.Integration)), nil
	}
	lanes, err := remoteLaneNumbers(ctx, git, worktree.Task)
	if err != nil {
		return result, err
	}
	result.Lane = "lane/" + worktree.Task + "/" + strconv.Itoa(nextLaneNumber(worktree.Task, lanes, cuts))
	subject, err := firstCommitSubject(ctx, git, worktree.BaseSHA, integration)
	if err != nil {
		return result, err
	}
	body := fmt.Sprintf("Cut from work branch %s at %s by wb lane cut.\n\nWb-Work-Head: %s", worktree.Branch, result.WorkHead, result.WorkHead)
	if result.LaneSHA, err = git.out(ctx, "commit-tree", tree, "-p", integration, "-m", subject, "-m", body); err != nil {
		return result, err
	}
	// Push first: only a published cut is recorded, so a failed push leaves
	// no record that later cuts would trust.
	if _, err := git.out(ctx, "push", "--quiet", "origin", result.LaneSHA+":refs/heads/"+result.Lane); err != nil {
		return result, err
	}
	cut := worktrees.LaneCut{Lane: result.Lane, LaneSHA: result.LaneSHA, WorkHead: result.WorkHead, Integration: options.Integration}
	if err := options.record(ctx, options.ProjectsRoot, worktree.Root, cut); err != nil {
		return result, fmt.Errorf("%s is published at %s but was not recorded in the Work Log: %w", result.Lane, result.LaneSHA, err)
	}
	result.Outcome = LandSuccess
	result.Reason = fmt.Sprintf("cut %s at %s from %s", result.Lane, shortMergeRevision(result.LaneSHA), shortMergeRevision(result.WorkHead))
	return result, nil
}

// workHeadPushed returns why head is not on origin/<branch>, or "".
func workHeadPushed(ctx context.Context, git batchGit, branch, head string) (string, error) {
	remote := "refs/remotes/origin/" + branch
	if result, err := git.exec(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":"+remote); err != nil {
		if strings.Contains(result.Stderr, "couldn't find remote ref") {
			return fmt.Sprintf("origin has no branch %s; push it first (wb git push)", branch), nil
		}
		return "", fmt.Errorf("fetch origin %s: %w: %s", branch, err, strings.TrimSpace(result.Stderr))
	}
	pushed, err := git.test(ctx, "merge-base", "--is-ancestor", head, remote)
	if err != nil || pushed {
		return "", err
	}
	return fmt.Sprintf("HEAD %s is not on origin/%s; push it first (wb git push)", shortMergeRevision(head), branch), nil
}

// mergedCutBase applies REQ lane-cut's merge-base rule. The newest recorded
// cut whose lane is history of the integration branch or of origin's default
// branch (rule D promotes into it with merge commits), and whose work head
// HEAD descends from, is the merged cut. The squashed lane and the work branch
// share no history, so without its work head as the base a fix to a line that
// lane changed would conflict and a revert on the work branch would be lost.
// Cuts never merged are skipped: their content never entered the integration
// branch. That work head is used only when it descends from the real merge
// base of the integration branch and HEAD; otherwise the work branch merged
// integration history the cut does not hold, and the real merge base ("")
// wins, as it does when no cut merged.
func mergedCutBase(ctx context.Context, git batchGit, cuts []worktrees.LaneCut, integration string) (string, error) {
	trunk, fetched := "", false
	for index := len(cuts) - 1; index >= 0; index-- {
		cut := cuts[index]
		landed, err := laneIn(ctx, git, cut.LaneSHA, integration)
		if err != nil {
			return "", err
		}
		if !landed && !fetched {
			if trunk, err = fetchDefaultBranch(ctx, git); err != nil {
				return "", err
			}
			fetched = true
		}
		if !landed && trunk != "" {
			if landed, err = laneIn(ctx, git, cut.LaneSHA, trunk); err != nil {
				return "", err
			}
		}
		if !landed {
			continue
		}
		descends, err := laneIn(ctx, git, cut.WorkHead, "HEAD")
		if err != nil {
			return "", err
		}
		if !descends {
			continue
		}
		shared, err := git.out(ctx, "merge-base", integration, "HEAD")
		if err != nil {
			return "", err
		}
		if holds, err := laneIn(ctx, git, shared, cut.WorkHead); err != nil || !holds {
			return "", err
		}
		return cut.WorkHead, nil
	}
	return "", nil
}

// originDefaultBranch resolves origin's default branch as cleanup does. An
// origin that names no usable default branch has none ("").
func originDefaultBranch(ctx context.Context, git batchGit) (string, error) {
	symref, err := git.out(ctx, "ls-remote", "--symref", "origin", "HEAD")
	if err != nil {
		return "", err
	}
	branch, err := worktreeproof.ParseRemoteDefaultBranch(symref, validBranchName)
	if err != nil {
		return "", nil
	}
	return branch, nil
}

// fetchDefaultBranch fetches origin's default branch and returns its
// remote-tracking ref, "" when origin names none: nothing is merged into it.
func fetchDefaultBranch(ctx context.Context, git batchGit) (string, error) {
	branch, err := originDefaultBranch(ctx, git)
	if err != nil || branch == "" {
		return "", err
	}
	ref := "refs/remotes/origin/" + branch
	_, err = git.out(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+branch+":"+ref)
	return ref, err
}

// laneIn reports whether sha is history of ref. A commit this clone does not
// have is not.
func laneIn(ctx context.Context, git batchGit, sha, ref string) (bool, error) {
	if !fullSHAPattern.MatchString(sha) {
		return false, nil
	}
	if present, err := git.test(ctx, "rev-parse", "--verify", "--quiet", sha+"^{commit}"); err != nil || !present {
		return false, err
	}
	return git.test(ctx, "merge-base", "--is-ancestor", sha, ref)
}

// laneTree is the first line of `git merge-tree --write-tree <integration>
// <head>` (with --merge-base base when one is given). On a conflict it
// returns the conflicting paths, never nil, even when git names none (a
// directory rename conflict).
func laneTree(ctx context.Context, git batchGit, integration, head, base string) (string, []string, error) {
	args := []string{"merge-tree", "--write-tree", "--name-only", "--no-messages"}
	if base != "" {
		args = append(args, "--merge-base", base)
	}
	result, err := git.exec(ctx, configArgs(batchMergeOptions, append(args, integration, head)...)...)
	if err != nil && result.ExitCode != 1 {
		return "", nil, fmt.Errorf("git merge-tree %s %s: %w: %s", integration, head, err, strings.TrimSpace(result.Stderr))
	}
	lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
	if err == nil {
		return lines[0], nil, nil
	}
	seen := map[string]bool{}
	conflicts := []string{}
	for _, path := range lines[1:] {
		if path = strings.TrimSpace(path); path != "" && !seen[path] {
			seen[path] = true
			conflicts = append(conflicts, path)
		}
	}
	if len(conflicts) == 0 {
		conflicts = append(conflicts, "(no single file: a directory rename conflict)")
	}
	return lines[0], conflicts, nil
}

// remoteLaneNumbers lists the numbers of lane/<task>/<n> on origin.
func remoteLaneNumbers(ctx context.Context, git batchGit, task string) ([]int, error) {
	prefix := "refs/heads/lane/" + task + "/"
	raw, err := git.out(ctx, "ls-remote", "origin", prefix+"*")
	if err != nil {
		return nil, err
	}
	var numbers []int
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasPrefix(fields[1], prefix) {
			continue
		}
		if number, err := strconv.Atoi(strings.TrimPrefix(fields[1], prefix)); err == nil && number > 0 {
			numbers = append(numbers, number)
		}
	}
	return numbers, nil
}

// nextLaneNumber is 1 + the highest lane number on origin or recorded in the
// Work Log, so a lane already deleted from origin is never reused.
func nextLaneNumber(task string, lanes []int, cuts []worktrees.LaneCut) int {
	highest := 0
	for _, number := range lanes {
		highest = max(highest, number)
	}
	prefix := "lane/" + task + "/"
	for _, cut := range cuts {
		if number, err := strconv.Atoi(strings.TrimPrefix(cut.Lane, prefix)); err == nil && strings.HasPrefix(cut.Lane, prefix) {
			highest = max(highest, number)
		}
	}
	return highest + 1
}

// firstCommitSubject is the subject of the work branch's first commit: the
// oldest first-parent commit after its recorded base, else after its merge
// base with the integration branch.
func firstCommitSubject(ctx context.Context, git batchGit, baseSHA, integration string) (string, error) {
	base, known := strings.ToLower(baseSHA), false
	if fullSHAPattern.MatchString(base) {
		var err error
		if known, err = git.test(ctx, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
			return "", err
		}
	}
	if !known {
		var err error
		if base, err = git.out(ctx, "merge-base", "HEAD", integration); err != nil {
			return "", err
		}
	}
	commits, err := git.out(ctx, "rev-list", "--reverse", "--first-parent", base+"..HEAD")
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(commits, "\n")
	if first == "" {
		first = "HEAD"
	}
	return git.out(ctx, "log", "-1", "--format=%s", first, "--")
}
