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
// lane cut that landing carried in exactly. A task any proof fails is kept with the reason, and
// cleanup never fails the landing.

// LaneCleanup is one task a promotion landing judged for retirement, or, with
// no task, why none could be judged.
type LaneCleanup struct {
	Task    string   `json:"task,omitempty"`
	Retired bool     `json:"retired"`
	Reason  string   `json:"reason,omitempty"`
	Lanes   []string `json:"lanes_retired,omitempty"`
	Residue []string `json:"lane_residue,omitempty"`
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
	if len(judged.Residue) > 0 {
		line += "; left " + strings.Join(judged.Residue, "; ")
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
	return laneCleanupPorts{tasks: worktrees.LaneCutTasks, cleanup: worktrees.Cleanup}
}

// retireWorktreeLandLaneTasks is automatic lane cleanup for wb worktree land:
// the landing moved receipt.Target from PreviousTargetSHA to LandingSHA.
func retireWorktreeLandLaneTasks(ctx context.Context, projectsRoot string, receipt WorktreeMergeReceipt) []LaneCleanup {
	canonical, err := worktrees.CanonicalRepositoryPath(projectsRoot, receipt.Repository)
	if err != nil {
		return []LaneCleanup{{Reason: "the canonical clone could not be found; no lane-cut task was judged: " + err.Error()}}
	}
	return retireLandedLaneTasks(ctx, runner.New(), resolveLaneCleanupPorts(nil), landedRange{
		projectsRoot: projectsRoot, repository: receipt.Repository, canonical: canonical,
		base: receipt.Target, old: receipt.PreviousTargetSHA, new: receipt.LandingSHA,
	})
}

// landedRange is a confirmed landing of the commits old..new into base,
// read in canonical.
type landedRange struct {
	projectsRoot, repository, canonical, base, old, new string
}

// retireLandedLaneTasks judges every task with a recorded cut among the
// commits a landing brought into base, when base is origin's default branch:
// a landing into any other branch retires nothing.
func retireLandedLaneTasks(ctx context.Context, run runner.Runner, ports laneCleanupPorts, landing landedRange) []LaneCleanup {
	git := batchGit{run: run, dir: landing.canonical}
	trunk, err := originDefaultBranch(ctx, git)
	if err != nil {
		return []LaneCleanup{{Reason: "origin's default branch could not be read; no lane-cut task was judged: " + err.Error()}}
	}
	if trunk == "" {
		return []LaneCleanup{{Reason: "origin names no default branch; no lane-cut task was judged"}}
	}
	if trunk != landing.base {
		return []LaneCleanup{{Reason: fmt.Sprintf("the landing went into %s, not origin's default branch %s; no lane-cut task was judged", landing.base, trunk)}}
	}
	listed, err := git.out(ctx, "rev-list", landing.old+".."+landing.new)
	if err != nil {
		return []LaneCleanup{{Reason: "the landed commits could not be read: " + err.Error()}}
	}
	landed := map[string]bool{}
	for _, sha := range strings.Fields(listed) {
		landed[sha] = true
	}
	tasks, err := ports.tasks(landing.projectsRoot, landing.repository)
	if err != nil {
		return []LaneCleanup{{Reason: "the lane-cut tasks could not be listed: " + err.Error()}}
	}
	var judged []LaneCleanup
	for _, task := range tasks {
		for _, cut := range task.Cuts {
			if landed[cut.LaneSHA] {
				judged = append(judged, retireLaneTask(ctx, landing.projectsRoot, landing.repository, git, ports, task, landing.new))
				break
			}
		}
	}
	return judged
}

// retireLaneTask proves the task's last cut landed exactly and hands the
// proof to the cleanup transaction, which re-checks the work heads under the
// task lock a cut takes and keeps a dirty, claimed or open-PR checkout.
func retireLaneTask(ctx context.Context, projectsRoot, repository string, git batchGit, ports laneCleanupPorts, task worktrees.LaneCutTask, merge string) LaneCleanup {
	judged := LaneCleanup{Task: task.Task}
	last := task.Cuts[len(task.Cuts)-1]
	laneMerge, reason, err := exactLaneMerge(ctx, git, last, merge)
	if err != nil {
		reason = err.Error()
	}
	if reason != "" {
		judged.Reason = reason
		return judged
	}
	outcome, err := ports.cleanup(ctx, worktrees.CleanupOptions{
		ProjectsRoot: projectsRoot, Tasks: []string{task.Task}, ExactRepository: repository,
		DeleteRemote: true, Apply: true, Workers: 1,
		LaneCutReceipts: []worktrees.LaneCutReceipt{{Repository: repository, Task: task.Task, Worktree: task.Worktree, Cut: last, Merge: laneMerge}},
	})
	for _, entry := range outcome.Results {
		if entry.Applied {
			judged.Retired, judged.Lanes, judged.Residue = true, entry.LanesRetired, entry.LaneResidue
		} else if judged.Reason == "" {
			judged.Reason = entry.Reason
		}
	}
	if err != nil {
		judged.Reason = err.Error()
	}
	if !judged.Retired && judged.Reason == "" {
		judged.Reason = "cleanup retired no checkout of " + repository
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
