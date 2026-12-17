package orchestrate

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Lane cuts (spec/features/lane-cut): the work branch is pushed freely and
// never rewritten; `wb lane cut` makes lane/<task>/<n>, one commit on the
// integration branch whose tree is the work branch merged onto it, records
// the cut in the task's Work Log, and replaces the task's earlier unmerged
// lanes under an exact lease.

// Lane cut findings (REQ lane-cut-refusals); every one exits 1.
const (
	LaneCutDirty         = "lane-cut-dirty"
	LaneCutUnpushed      = "lane-cut-unpushed"
	LaneCutConflict      = "lane-cut-conflict"
	LaneCutEmpty         = "lane-cut-empty"
	LaneCutLeaseMismatch = "lane-cut-lease-mismatch"
	LaneCutInvalid       = "lane-cut-invalid"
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
	// MergeBase is the work head of the newest earlier cut already merged
	// into the integration branch, used as the merge base of this cut.
	MergeBase string   `json:"merge_base,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
	Replaced  []string `json:"replaced,omitempty"`
	Kept      []string `json:"kept,omitempty"`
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
	for _, lane := range result.Replaced {
		fmt.Fprintf(&text, "  replaced: %s\n", lane)
	}
	for _, lane := range result.Kept {
		fmt.Fprintf(&text, "  kept: %s\n", lane)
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
	if options.record == nil {
		options.record = worktrees.RecordLaneCut
	}
	if options.recorded == nil {
		options.recorded = worktrees.LaneCuts
	}
	return options
}

// remoteLane is one lane/<task>/<n> branch on origin.
type remoteLane struct {
	Number int
	Name   string
	SHA    string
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
	cuts, err := options.recorded(worktree.Root)
	if err != nil {
		return result, err
	}
	if result.MergeBase, err = mergedCutBase(ctx, git, cuts, integrationRef); err != nil {
		return result, err
	}
	tree, conflicts, err := laneTree(ctx, git, integrationRef, result.WorkHead, result.MergeBase)
	if err != nil {
		return result, err
	}
	if len(conflicts) > 0 {
		result.Conflicts = conflicts
		return result.finding(LaneCutConflict, fmt.Sprintf("%s conflicts with origin/%s in %s; merge origin/%s into %s, resolve, push, and cut again",
			worktree.Branch, options.Integration, strings.Join(conflicts, ", "), options.Integration, worktree.Branch)), nil
	}
	result.Tree = tree
	if integrationTree, err := git.out(ctx, "rev-parse", integrationRef+"^{tree}"); err != nil {
		return result, err
	} else if integrationTree == tree {
		return result.finding(LaneCutEmpty, fmt.Sprintf("origin/%s already contains everything %s adds; there is nothing to cut", options.Integration, worktree.Branch)), nil
	}
	lanes, err := remoteLanes(ctx, git, worktree.Task)
	if err != nil {
		return result, err
	}
	replace, finding, err := planReplacement(ctx, git, cuts, integrationRef, lanes, &result)
	if err != nil || finding != "" {
		return result.finding(LaneCutLeaseMismatch, finding), err
	}
	next := nextLaneNumber(worktree.Task, lanes, cuts)
	result.Lane = "lane/" + worktree.Task + "/" + strconv.Itoa(next)
	subject, err := firstCommitSubject(ctx, git, worktree.BaseSHA, integrationRef)
	if err != nil {
		return result, err
	}
	body := fmt.Sprintf("Cut from work branch %s at %s by wb lane cut.\n\nWb-Work-Head: %s", worktree.Branch, result.WorkHead, result.WorkHead)
	if result.LaneSHA, err = git.out(ctx, "commit-tree", tree, "-p", integrationRef, "-m", subject, "-m", body); err != nil {
		return result, err
	}
	// Record first: a recorded cut that never reached origin is harmless,
	// while a pushed lane without a record could never be leased.
	cut := worktrees.LaneCut{Lane: result.Lane, LaneSHA: result.LaneSHA, WorkHead: result.WorkHead, Integration: options.Integration}
	if err := options.record(ctx, options.ProjectsRoot, worktree.Root, cut); err != nil {
		return result, fmt.Errorf("record the cut in the Work Log: %w", err)
	}
	if _, err := git.out(ctx, "push", "--quiet", "origin", result.LaneSHA+":refs/heads/"+result.Lane); err != nil {
		return result, err
	}
	for _, lane := range replace {
		if _, err := git.out(ctx, "push", "--quiet", "--force-with-lease=refs/heads/"+lane.Name+":"+lane.SHA, "origin", ":refs/heads/"+lane.Name); err != nil {
			result.Kept = append(result.Kept, lane.Name+" (moved on origin; not deleted)")
			result.Outcome, result.Finding = LandFindings, LaneCutLeaseMismatch
			result.Reason = fmt.Sprintf("cut %s, but %s moved on origin after it was read and was not deleted: %v", result.Lane, lane.Name, err)
			continue
		}
		result.Replaced = append(result.Replaced, lane.Name)
	}
	if result.Outcome == "" {
		result.Outcome = LandSuccess
		result.Reason = fmt.Sprintf("cut %s at %s from %s", result.Lane, shortMergeRevision(result.LaneSHA), shortMergeRevision(result.WorkHead))
	}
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

// mergedCutBase is the work head of the newest recorded cut whose lane is
// already in the integration branch, when the current head descends from it,
// else "". The integration branch then holds the work branch up to that head,
// so it is the true merge base of a later cut: without it the squashed lane
// and the work branch share no history, a fix to a line the merged lane
// changed would conflict, and a revert on the work branch would be lost.
func mergedCutBase(ctx context.Context, git batchGit, cuts []worktrees.LaneCut, integrationRef string) (string, error) {
	for index := len(cuts) - 1; index >= 0; index-- {
		cut := cuts[index]
		if !fullSHAPattern.MatchString(cut.WorkHead) {
			continue
		}
		merged, err := laneMerged(ctx, git, cut.LaneSHA, integrationRef)
		if err != nil {
			return "", err
		}
		if !merged {
			continue
		}
		descends, err := git.test(ctx, "merge-base", "--is-ancestor", cut.WorkHead, "HEAD")
		if err != nil {
			return "", err
		}
		if descends {
			return cut.WorkHead, nil
		}
	}
	return "", nil
}

// laneTree is the first line of `git merge-tree --write-tree <integration>
// <head>` (with --merge-base base when one is given), or the conflicting
// paths.
func laneTree(ctx context.Context, git batchGit, integrationRef, head, base string) (string, []string, error) {
	args := []string{"merge-tree", "--write-tree", "--name-only", "--no-messages"}
	if base != "" {
		args = append(args, "--merge-base", base)
	}
	result, err := git.exec(ctx, configArgs(batchMergeOptions, append(args, integrationRef, head)...)...)
	if err != nil && result.ExitCode != 1 {
		return "", nil, fmt.Errorf("git merge-tree %s %s: %w: %s", integrationRef, head, err, strings.TrimSpace(result.Stderr))
	}
	lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
	if err == nil {
		return lines[0], nil, nil
	}
	seen := map[string]bool{}
	var conflicts []string
	for _, path := range lines[1:] {
		if path = strings.TrimSpace(path); path != "" && !seen[path] {
			seen[path] = true
			conflicts = append(conflicts, path)
		}
	}
	return lines[0], conflicts, nil
}

// remoteLanes lists lane/<task>/<n> on origin, lowest number first.
func remoteLanes(ctx context.Context, git batchGit, task string) ([]remoteLane, error) {
	prefix := "refs/heads/lane/" + task + "/"
	raw, err := git.out(ctx, "ls-remote", "origin", prefix+"*")
	if err != nil {
		return nil, err
	}
	var lanes []remoteLane
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasPrefix(fields[1], prefix) {
			continue
		}
		number, err := strconv.Atoi(strings.TrimPrefix(fields[1], prefix))
		if err != nil || number < 1 {
			continue
		}
		lanes = append(lanes, remoteLane{Number: number, Name: strings.TrimPrefix(fields[1], "refs/heads/"), SHA: fields[0]})
	}
	sort.Slice(lanes, func(i, j int) bool { return lanes[i].Number < lanes[j].Number })
	return lanes, nil
}

// nextLaneNumber is 1 + the highest lane number on origin or recorded in the
// Work Log, so a lane a cleanup already deleted from origin is never reused.
func nextLaneNumber(task string, lanes []remoteLane, cuts []worktrees.LaneCut) int {
	highest := 0
	for _, lane := range lanes {
		highest = max(highest, lane.Number)
	}
	prefix := "lane/" + task + "/"
	for _, cut := range cuts {
		if number, err := strconv.Atoi(strings.TrimPrefix(cut.Lane, prefix)); err == nil && strings.HasPrefix(cut.Lane, prefix) {
			highest = max(highest, number)
		}
	}
	return highest + 1
}

// planReplacement applies REQ lane-replacement before anything is created:
// a merged earlier lane is kept, an unrecorded one is kept, a recorded one
// at its recorded SHA is replaced, and one that moved refuses.
func planReplacement(ctx context.Context, git batchGit, cuts []worktrees.LaneCut, integrationRef string, lanes []remoteLane, result *LaneCutResult) ([]remoteLane, string, error) {
	recorded := map[string]string{}
	for _, cut := range cuts {
		recorded[cut.Lane] = cut.LaneSHA
	}
	var replace []remoteLane
	for _, lane := range lanes {
		merged, err := laneMerged(ctx, git, lane.SHA, integrationRef)
		if err != nil {
			return nil, "", err
		}
		switch sha, ok := recorded[lane.Name]; {
		case merged:
			result.Kept = append(result.Kept, lane.Name+" (merged into "+strings.TrimPrefix(integrationRef, "refs/remotes/")+")")
		case !ok:
			result.Kept = append(result.Kept, lane.Name+" (not recorded in this worktree's Work Log)")
		case !strings.EqualFold(sha, lane.SHA):
			return nil, fmt.Sprintf("%s is at %s on origin, but the Work Log recorded %s; nothing was cut", lane.Name, shortMergeRevision(lane.SHA), shortMergeRevision(sha)), nil
		default:
			replace = append(replace, lane)
		}
	}
	return replace, "", nil
}

// laneMerged reports whether sha is history of integrationRef. A commit this
// clone does not have cannot be in the freshly fetched integration branch.
func laneMerged(ctx context.Context, git batchGit, sha, integrationRef string) (bool, error) {
	if present, err := git.test(ctx, "rev-parse", "--verify", "--quiet", sha+"^{commit}"); err != nil || !present {
		return false, err
	}
	return git.test(ctx, "merge-base", "--is-ancestor", sha, integrationRef)
}

// firstCommitSubject is the subject of the work branch's first commit: the
// oldest first-parent commit after its recorded base, else after its merge
// base with the integration branch.
func firstCommitSubject(ctx context.Context, git batchGit, baseSHA, integrationRef string) (string, error) {
	base, known := strings.ToLower(baseSHA), false
	if fullSHAPattern.MatchString(base) {
		var err error
		if known, err = git.test(ctx, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
			return "", err
		}
	}
	if !known {
		var err error
		if base, err = git.out(ctx, "merge-base", "HEAD", integrationRef); err != nil {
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
