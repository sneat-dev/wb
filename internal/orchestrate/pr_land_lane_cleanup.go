package orchestrate

import (
	"context"
	"fmt"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Automatic lane-cut cleanup (spec/features/lane-cut, REQ lane-cut-cleanup):
// once a landing into the default branch is confirmed on origin, the verb
// that landed it (wb pr land, wb worktree land) retires each task whose last
// lane cut that landing carried in exactly and whose work the default
// branch still carries (proved under the task lock by worktrees). A task any
// proof fails is kept with the reason, and
// cleanup never fails the landing.

// LaneCleanup is one task a promotion landing judged for retirement, or, with
// no task, why none could be judged.
type LaneCleanup struct {
	Task    string   `json:"task,omitempty"`
	Retired bool     `json:"retired"`
	Reason  string   `json:"reason,omitempty"`
	Lanes   []string `json:"lanes_retired,omitempty"`
}

// Line is the text report of one judgement.
func (judged LaneCleanup) Line() string {
	switch {
	case judged.Task == "":
		return "lane cleanup: " + judged.Reason
	case !judged.Retired:
		return "kept lane-cut task " + judged.Task + ": " + judged.Reason
	}
	line := "retired lane-cut task " + judged.Task
	if len(judged.Lanes) > 0 {
		line += " and " + strings.Join(judged.Lanes, ", ")
	}
	if judged.Reason != "" {
		line += "; " + judged.Reason
	}
	return line
}

// laneCleanupPorts are the worktree reads and the cleanup transaction
// automatic lane cleanup uses.
type laneCleanupPorts struct {
	tasks   func(projectsRoot, repository string) ([]worktrees.LaneCutTask, error)
	cleanup func(context.Context, worktrees.CleanupOptions) (worktrees.CleanupOutcome, error)
}

// resolveLaneCleanupPorts returns ports, or the worktrees ones when nil.
func resolveLaneCleanupPorts(ports *laneCleanupPorts) laneCleanupPorts {
	if ports != nil {
		return *ports
	}
	return laneCleanupPorts{tasks: func(projectsRoot, repository string) ([]worktrees.LaneCutTask, error) {
		return worktrees.LaneCutTasks(projectsRoot, repository, "")
	}, cleanup: worktrees.Cleanup}
}

// retireWorktreeLandLaneTasks is automatic lane cleanup for wb worktree land,
// over the exact server landing the receipt recorded, never the target tip
// observed after it.
func retireWorktreeLandLaneTasks(ctx context.Context, projectsRoot string, receipt WorktreeMergeReceipt) []LaneCleanup {
	canonical, err := worktrees.CanonicalRepositoryPath(projectsRoot, receipt.Repository)
	if err != nil {
		return []LaneCleanup{{Reason: "the canonical clone could not be found; no lane-cut task was judged: " + err.Error()}}
	}
	return retireLandedLaneTasks(ctx, runner.New(), resolveLaneCleanupPorts(nil), landedRange{
		projectsRoot: projectsRoot, repository: receipt.Repository, canonical: canonical,
		base: receipt.Target, landed: receipt.ServerLandingSHA, boundary: receipt.ServerLandingBase,
	})
}

// retireWorktreeLandLaneTasksFor runs automatic lane cleanup for a wb
// worktree land call that asked for cleanup itself: the cleanup intent a
// receipt retained from an earlier call does not (`--cleanup=false` skips it).
func retireWorktreeLandLaneTasksFor(ctx context.Context, options WorktreeMergeLandOptions, receipt *WorktreeMergeReceipt) {
	if options.laneCleanup {
		receipt.LaneCleanup = retireWorktreeLandLaneTasks(ctx, options.ProjectsRoot, *receipt)
	}
}

// landedRange is a confirmed landing into base of the exact server commit
// landed, which brought in boundary..landed (landed^1..landed when boundary
// is not a commit), read in canonical.
type landedRange struct {
	projectsRoot, repository, canonical, base, landed, boundary string
}

// retireLandedLaneTasks judges every task with a recorded cut among the
// commits a landing brought into base, when base is origin's default branch
// and the landing is still in its freshly fetched tip: a landing into any
// other branch, or one the default branch no longer holds, retires nothing.
func retireLandedLaneTasks(ctx context.Context, run runner.Runner, ports laneCleanupPorts, landing landedRange) []LaneCleanup {
	git := batchGit{run: run, dir: landing.canonical}
	nobody := func(reason string) []LaneCleanup {
		return []LaneCleanup{{Reason: reason + "; no lane-cut task was judged"}}
	}
	if !fullSHAPattern.MatchString(landing.landed) {
		return nobody("the landing's exact server commit was not recorded")
	}
	trunk, err := originDefaultBranch(ctx, git)
	switch {
	case err != nil:
		return nobody("origin's default branch could not be read: " + err.Error())
	case trunk == "":
		return nobody("origin names no default branch")
	case trunk != landing.base:
		return nobody(fmt.Sprintf("the landing went into %s, not origin's default branch %s", landing.base, trunk))
	}
	origin, tip, landed, err := pinLandedDefault(ctx, git, trunk, landing.landed, landing.boundary)
	if err != nil {
		return nobody("the landing could not be read against origin/" + trunk + ": " + err.Error())
	}
	if landed == nil {
		return nobody(fmt.Sprintf("landing %s is not in origin/%s at %s", shortMergeRevision(landing.landed), trunk, shortMergeRevision(tip)))
	}
	tasks, err := ports.tasks(landing.projectsRoot, landing.repository)
	if err != nil {
		return nobody("the lane-cut tasks could not be listed: " + err.Error())
	}
	var judged []LaneCleanup
	for _, task := range tasks {
		if task.Err != nil {
			judged = append(judged, LaneCleanup{Task: task.Task, Reason: "its Work Log could not be read: " + task.Err.Error()})
			continue
		}
		for _, cut := range task.Cuts {
			if landed[cut.LaneSHA] {
				pinned := worktrees.LaneCutReceipt{Repository: landing.repository, Task: task.Task, Worktree: task.Worktree, DefaultBranch: trunk, DefaultTip: tip, OriginURL: origin}
				judged = append(judged, retireLaneTask(ctx, landing.projectsRoot, git, ports, task, pinned))
				break
			}
		}
	}
	return judged
}

// pinLandedDefault fetches origin's default branch trunk whatever the
// canonical clone has checked out and returns origin's URL, the pinned tip,
// and the commits landed brought in after boundary, nil when the tip does not
// hold landed.
func pinLandedDefault(ctx context.Context, git batchGit, trunk, landed, boundary string) (string, string, map[string]bool, error) {
	origin, err := git.out(ctx, "remote", "get-url", "origin")
	if err != nil {
		return "", "", nil, err
	}
	ref := "refs/remotes/origin/" + trunk
	if _, err := git.out(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+trunk+":"+ref); err != nil {
		return "", "", nil, err
	}
	tip, err := git.out(ctx, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", "", nil, err
	}
	if in, err := laneIn(ctx, git, landed, tip); err != nil || !in {
		return origin, tip, nil, err
	}
	if !fullSHAPattern.MatchString(boundary) {
		boundary = landed + "^1"
	}
	listed, err := git.out(ctx, "rev-list", boundary+".."+landed)
	if err != nil {
		return "", "", nil, err
	}
	commits := map[string]bool{}
	for _, sha := range strings.Fields(listed) {
		commits[sha] = true
	}
	return origin, tip, commits, nil
}

// retireLaneTask proves the task's last cut reached the pinned default tip
// exactly, then hands the proof to the cleanup transaction, which re-checks
// the receipt and proves the work survives at that tip under the task lock a
// cut takes.
func retireLaneTask(ctx context.Context, projectsRoot string, git batchGit, ports laneCleanupPorts, task worktrees.LaneCutTask, receipt worktrees.LaneCutReceipt) LaneCleanup {
	judged := LaneCleanup{Task: task.Task}
	receipt.Cut = task.Cuts[len(task.Cuts)-1]
	laneMerge, reason, err := exactLaneMerge(ctx, git, receipt.Cut, receipt.DefaultTip)
	if err != nil {
		reason = err.Error()
	}
	if reason != "" {
		judged.Reason = reason
		return judged
	}
	receipt.Merge = laneMerge
	outcome, err := ports.cleanup(ctx, worktrees.CleanupOptions{
		ProjectsRoot: projectsRoot, Tasks: []string{task.Task}, ExactRepository: receipt.Repository,
		DeleteRemote: true, Apply: true, Workers: 1, LaneCutReceipts: []worktrees.LaneCutReceipt{receipt},
	})
	for _, entry := range outcome.Results {
		if entry.Applied {
			judged.Retired, judged.Lanes = true, entry.LanesRetired
		} else if judged.Reason == "" {
			judged.Reason = entry.Reason
		}
	}
	if err != nil {
		judged.Reason = err.Error()
	}
	if !judged.Retired && judged.Reason == "" {
		judged.Reason = "cleanup retired no checkout of " + receipt.Repository
	}
	return judged
}

// exactLaneMerge returns the merge that brought cut's lane into the history
// of merge as its second parent with exactly the tree laneTree gives for its
// first parent and the lane, or why there is none. Every such merge must be
// exact; a conflicted or hand-changed one keeps the task.
func exactLaneMerge(ctx context.Context, git batchGit, cut worktrees.LaneCut, merge string) (string, string, error) {
	in, err := git.test(ctx, "merge-base", "--is-ancestor", cut.LaneSHA, merge)
	if err != nil || !in {
		return "", fmt.Sprintf("its last cut %s at %s is not in the default branch", cut.Lane, shortMergeRevision(cut.LaneSHA)), err
	}
	listed, err := git.out(ctx, "rev-list", "--parents", "--merges", "--ancestry-path", cut.LaneSHA+".."+merge)
	if err != nil {
		return "", "", err
	}
	found := ""
	for _, line := range strings.Split(listed, "\n") {
		parents := strings.Fields(line)
		if len(parents) < 3 || parents[2] != cut.LaneSHA {
			continue
		}
		tree, conflicts, err := laneTree(ctx, git, parents[1], cut.LaneSHA)
		if err != nil {
			return "", "", err
		}
		merged, err := git.out(ctx, "rev-parse", "--verify", parents[0]+"^{tree}")
		if err != nil {
			return "", "", err
		}
		if len(conflicts) > 0 || merged != tree {
			return "", fmt.Sprintf("merge %s brought %s in with a tree other than git merge-tree gives for it", shortMergeRevision(parents[0]), cut.Lane), nil
		}
		found = parents[0]
	}
	if found == "" {
		return "", fmt.Sprintf("its last cut %s never entered the default branch as the second parent of a merge", cut.Lane), nil
	}
	return found, "", nil
}
