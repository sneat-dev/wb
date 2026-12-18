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
// lane cut that landing carried in and whose every changed path the default
// branch holds (proved under the task lock by worktrees). A task any proof
// fails is kept with the reason, and cleanup never fails the landing.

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

// retireLandedLaneTasks judges every task whose last recorded cut is among
// the commits a landing brought into base, when base is origin's default
// branch; a landing into any other branch retires nothing. Selection only
// decides which tasks are judged: the cleanup transaction retires one only
// once it proves the task's work is in the default branch.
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
	origin, landed, err := landedCommits(ctx, git, trunk, landing.landed, landing.boundary)
	if err != nil {
		return nobody("the landing could not be read against origin/" + trunk + ": " + err.Error())
	}
	tasks, err := ports.tasks(landing.projectsRoot, landing.repository)
	if err != nil {
		return nobody("the lane-cut tasks could not be listed: " + err.Error())
	}
	var judged []LaneCleanup
	for _, task := range tasks {
		switch {
		case task.Err != nil:
			judged = append(judged, LaneCleanup{Task: task.Task, Reason: "its Work Log could not be read: " + task.Err.Error()})
		case landed[task.Cuts[len(task.Cuts)-1].LaneSHA]:
			receipt := worktrees.LaneCutReceipt{Repository: landing.repository, Task: task.Task, Worktree: task.Worktree,
				Cut: task.Cuts[len(task.Cuts)-1], DefaultBranch: trunk, OriginURL: origin}
			judged = append(judged, retireLaneTask(ctx, landing.projectsRoot, ports, receipt))
		}
	}
	return judged
}

// landedCommits fetches origin's default branch trunk whatever the canonical
// clone has checked out and returns origin's URL and the commits landed
// brought in after boundary.
func landedCommits(ctx context.Context, git batchGit, trunk, landed, boundary string) (string, map[string]bool, error) {
	origin, err := git.out(ctx, "remote", "get-url", "origin")
	if err != nil {
		return "", nil, err
	}
	if _, err := git.out(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+trunk+":refs/remotes/origin/"+trunk); err != nil {
		return "", nil, err
	}
	if !fullSHAPattern.MatchString(boundary) {
		boundary = landed + "^1"
	}
	listed, err := git.out(ctx, "rev-list", boundary+".."+landed)
	if err != nil {
		return "", nil, err
	}
	commits := map[string]bool{}
	for _, sha := range strings.Fields(listed) {
		commits[sha] = true
	}
	return origin, commits, nil
}

// retireLaneTask hands the receipt to the cleanup transaction, which
// re-checks it and proves the work is in the default branch under the task
// lock a cut takes.
func retireLaneTask(ctx context.Context, projectsRoot string, ports laneCleanupPorts, receipt worktrees.LaneCutReceipt) LaneCleanup {
	judged := LaneCleanup{Task: receipt.Task}
	outcome, err := ports.cleanup(ctx, worktrees.CleanupOptions{
		ProjectsRoot: projectsRoot, Tasks: []string{receipt.Task}, ExactRepository: receipt.Repository,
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
