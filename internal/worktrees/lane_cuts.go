package worktrees

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/wbhome"
)

// LocalEventLaneCut records one `wb lane cut` in the task's Work Log
// (spec/features/lane-cut, REQ lane-cut): the lane branch it made, the lane
// commit, and the work-branch head it was cut from.
const LocalEventLaneCut = "lane_cut"

// LaneCut is one recorded cut of a task's work branch.
type LaneCut struct {
	Lane        string `json:"lane"`
	LaneSHA     string `json:"lane_sha"`
	WorkHead    string `json:"work_head"`
	Integration string `json:"integration"`
}

// LaneCutWorktree is the WB worktree a cut runs in: its root, its task and
// branch, the base SHA it was created from, and the worktrees roots cleanup
// and retirement lock the task under (one root when they agree).
type LaneCutWorktree struct {
	Root      string
	Task      string
	Branch    string
	BaseSHA   string
	LockRoots []string
}

// ResolveLaneCutWorktree resolves path to the WB worktree containing it and
// reads its task from the active Work Log claim and its branch and base from
// the manifest.
func ResolveLaneCutWorktree(ctx context.Context, projectsRoot, path string) (LaneCutWorktree, error) {
	root, err := resolveWorktreeRoot(ctx, path)
	if err != nil {
		return LaneCutWorktree{}, err
	}
	manifest, err := ReadManifest(root)
	if err != nil {
		return LaneCutWorktree{}, err
	}
	task, active, ok, err := IdentifyManagedCheckout(projectsRoot, root)
	var lockRoots []string
	if err == nil && ok && active {
		lockRoots, err = laneCutLockRoots(ctx, projectsRoot, task, root)
	}
	if err != nil || !ok || !active {
		return LaneCutWorktree{}, fmt.Errorf("%s has no active WB task cleanup can list (%v)", root, err)
	}
	return LaneCutWorktree{Root: root, Task: task, Branch: manifest.Branch, BaseSHA: manifest.BaseSHA, LockRoots: lockRoots}, nil
}

// laneCutLockRoots lists the task as cleanup does and returns the root
// cleanup locks it under for the checkout at root, then the root wb worktree
// retire locks it under when that differs (the central and shared stores).
func laneCutLockRoots(ctx context.Context, projectsRoot, task, root string) ([]string, error) {
	resolution, err := wbhome.Resolve(projectsRoot)
	if err != nil {
		return nil, err
	}
	listed, err := List(ctx, ListOptions{ProjectsRoot: projectsRoot, Task: task, Workers: 1, SkipBaseContainment: true})
	if err != nil {
		return nil, err
	}
	for _, entry := range listed {
		if sameCheckoutPath(entry.WorktreeDir, root) {
			cleanup := cleanupTaskLockRoot(entry, resolution.Write.Home)
			retire := lifecycleTaskLockRoot(resolution.Write.Home, wbhome.Layout{WorktreesRoot: entry.WorktreesRoot, Local: entry.Local})
			if filepath.Clean(retire) == filepath.Clean(cleanup) {
				return []string{cleanup}, nil
			}
			return []string{cleanup, retire}, nil
		}
	}
	return nil, fmt.Errorf("%s is not listed under task %s", root, task)
}

// sameCheckoutPath compares two checkout paths after resolving symlinks.
func sameCheckoutPath(left, right string) bool {
	resolvedLeft, leftErr := filepath.EvalSymlinks(left)
	resolvedRight, rightErr := filepath.EvalSymlinks(right)
	return leftErr == nil && rightErr == nil && resolvedLeft == resolvedRight
}

// LockLaneCutTask takes the task lock under each of lockRoots
// (LaneCutWorktree.LockRoots), exactly as cleanup and retirement take it, and
// returns their release. A cut holds them from numbering through publication
// and recording, so two cuts of one task, or a cut and a cleanup or
// retirement of it, never interleave.
func LockLaneCutTask(lockRoots []string, task string) (func(), error) {
	var held []*cleanupTaskHandle
	release := func() {
		for index := len(held) - 1; index >= 0; index-- {
			_ = held[index].lock.release()
			held[index].close()
		}
	}
	for _, root := range lockRoots {
		handle, err := acquireCleanupTaskAtOrCreate(root, task)
		if err != nil {
			release()
			return nil, err
		}
		held = append(held, handle)
	}
	return release, nil
}

// RecordLaneCut appends a published cut to the worktree's Work Log under its
// claim fence. The event id is derived from the lane name, which a cut never
// reuses, so recording the same cut twice is idempotent.
func RecordLaneCut(ctx context.Context, projectsRoot, worktree string, cut LaneCut) error {
	fence, err := withOptionalClaimFence(projectsRoot, worktree, true)
	if err != nil {
		return err
	}
	defer fence.unlock()
	gitEvidence := observeLocalGit(ctx, worktree)
	_, _, err = appendLocalEvent(worktree, LocalWorkLogEvent{
		ID: "lane-cut-" + strings.ReplaceAll(cut.Lane, "/", "-"), Type: LocalEventLaneCut, Message: "cut " + cut.Lane, Git: &gitEvidence,
		Extra: map[string]any{"lane": cut.Lane, "lane_sha": cut.LaneSHA, "work_head": cut.WorkHead, "integration": cut.Integration},
	})
	return err
}

// LaneCutTask is an active task on this machine whose Work Log records lane
// cuts, oldest first.
type LaneCutTask struct {
	Task     string
	Worktree string
	Cuts     []LaneCut
}

// LaneCutTasks lists every active task on repository on this machine whose
// Work Log records a lane cut.
func LaneCutTasks(projectsRoot, repository string) ([]LaneCutTask, error) {
	claims, err := ListActiveClaimSummaries(projectsRoot, "")
	if err != nil {
		return nil, err
	}
	var tasks []LaneCutTask
	for _, claim := range claims {
		if !strings.EqualFold(claim.Repository, repository) {
			continue
		}
		cuts, err := LaneCuts(claim.Worktree)
		if err != nil {
			return nil, err
		}
		if len(cuts) > 0 {
			tasks = append(tasks, LaneCutTask{Task: claim.Task, Worktree: claim.Worktree, Cuts: cuts})
		}
	}
	return tasks, nil
}

// RecordedLaneCut reports whether the task a lane lane/<task>/<n> names has an
// active claim on repository on this machine whose Work Log records a cut of
// exactly that lane at sha. Any other branch names no task.
func RecordedLaneCut(projectsRoot, repository, lane, sha string) (bool, error) {
	parts := strings.Split(lane, "/")
	if len(parts) != 3 || parts[0] != "lane" {
		return false, nil
	}
	tasks, err := LaneCutTasks(projectsRoot, repository)
	if err != nil {
		return false, err
	}
	for _, task := range tasks {
		for _, cut := range task.Cuts {
			if task.Task == parts[1] && cut.Lane == lane && cut.LaneSHA == sha {
				return true, nil
			}
		}
	}
	return false, nil
}

// LaneCuts returns every cut the worktree's Work Log records, oldest first.
func LaneCuts(worktree string) ([]LaneCut, error) {
	events, err := readLocalEvents(worktree)
	if err != nil {
		return nil, err
	}
	return laneCutsIn(events), nil
}

func laneCutsIn(events []LocalWorkLogEvent) []LaneCut {
	var cuts []LaneCut
	for _, event := range events {
		if event.Type != LocalEventLaneCut {
			continue
		}
		text := func(key string) string {
			value, _ := event.Extra[key].(string)
			return strings.TrimSpace(value)
		}
		cut := LaneCut{Lane: text("lane"), LaneSHA: text("lane_sha"), WorkHead: text("work_head"), Integration: text("integration")}
		if cut.Lane != "" && isGitObjectID(cut.LaneSHA) {
			cuts = append(cuts, cut)
		}
	}
	return cuts
}
