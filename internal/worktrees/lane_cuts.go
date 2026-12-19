package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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

var (
	// branchNamePattern keeps a branch name from ever reaching git as an
	// option or a revision expression.
	branchNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/+-]*$`)
	sha1ObjectID      = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ValidBranchName reports a branch name WB passes to git: within the
// characters branchNamePattern allows, exactly what git check-ref-format
// --branch accepts.
func ValidBranchName(name string) bool {
	if !branchNamePattern.MatchString(name) || name == "HEAD" || strings.Contains(name, "..") || strings.HasSuffix(name, ".") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// ParseLaneBranch splits lane/<task>/<n>: ok only for a nonempty task and a
// positive n.
func ParseLaneBranch(name string) (string, int, bool) {
	parts := strings.Split(name, "/")
	if len(parts) != 3 || parts[0] != "lane" || parts[1] == "" {
		return "", 0, false
	}
	number, err := strconv.Atoi(parts[2])
	return parts[1], number, err == nil && number > 0
}

// ValidateLaneCut is the one shape a cut of task has, checked before it is
// published, when it is recorded, and when it is read back: lane is exactly
// lane/<task>/<positive n>, integration a branch name WB accepts, and both
// commits SHA-1 object IDs, the only object format lane cuts support.
func ValidateLaneCut(cut LaneCut, task string) error {
	_, number, ok := ParseLaneBranch(cut.Lane)
	switch {
	case !ok || cut.Lane != "lane/"+task+"/"+strconv.Itoa(number):
		return fmt.Errorf("lane %q is not lane/%s/<positive number>", cut.Lane, task)
	case !ValidBranchName(cut.Integration):
		return fmt.Errorf("integration %q is not a branch name WB accepts", cut.Integration)
	case !sha1ObjectID.MatchString(cut.LaneSHA) || !sha1ObjectID.MatchString(cut.WorkHead):
		return errors.New("lane_sha and work_head must be SHA-1 object IDs (40 lowercase hex); lane cuts support no other object format")
	}
	return nil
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
func RecordLaneCut(ctx context.Context, projectsRoot, worktree, task string, cut LaneCut) error {
	if err := ValidateLaneCut(cut, task); err != nil {
		return err
	}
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
// cuts, oldest first, at the checkout its settled relocations lead to. Err is
// why its Work Log or relocation chain could not be read; such a task has no
// cuts, and RecordedLaneCut returns that error rather than guess.
type LaneCutTask struct {
	Task     string
	Worktree string
	Cuts     []LaneCut
	Err      error
}

// LaneCutTasks lists every active task on repository on this machine (only
// task, when it is not empty) whose Work Log records a lane cut, and every one
// whose Work Log could not be read. One unreadable Work Log never hides the
// others.
func LaneCutTasks(projectsRoot, repository, task string) ([]LaneCutTask, error) {
	eachHome := func(visit func(home string) error) error { return forEachReadHome(projectsRoot, visit) }
	return laneCutTasks(eachHome, resolveClaimRelocation, repository, task)
}

func laneCutTasks(eachHome func(visit func(home string) error) error, resolve func(string, workLogClaim) (settledRelocation, error), repository, task string) ([]LaneCutTask, error) {
	var tasks []LaneCutTask
	seen := map[string]bool{}
	err := eachHome(func(home string) error {
		return walkActiveWorkLogClaims(home, func(_ *os.File, _ string, claim workLogClaim) {
			if !strings.EqualFold(claim.Repository, repository) || task != "" && claim.Task != task || seen[claim.ClaimID] {
				return
			}
			seen[claim.ClaimID] = true
			entry := LaneCutTask{Task: claim.Task, Worktree: claim.Worktree}
			resolved, err := resolve(home, claim)
			if err == nil {
				entry.Worktree = resolved.worktree
				entry.Cuts, err = LaneCuts(resolved.worktree, claim.Task)
			}
			if err != nil {
				entry.Err = fmt.Errorf("claim %s: %w", claim.ClaimID, err)
			}
			if entry.Err != nil || len(entry.Cuts) > 0 {
				tasks = append(tasks, entry)
			}
		})
	})
	return tasks, err
}

// RecordedLaneCut reports whether the task a lane lane/<task>/<n> names has an
// active claim on repository on this machine whose Work Log records a cut of
// exactly that lane at sha. Any other branch names no task, and only that
// task's Work Log is read.
func RecordedLaneCut(projectsRoot, repository, lane, sha string) (bool, error) {
	parts := strings.Split(lane, "/")
	if len(parts) != 3 || parts[0] != "lane" || parts[1] == "" {
		return false, nil
	}
	tasks, err := LaneCutTasks(projectsRoot, repository, parts[1])
	if err != nil {
		return false, err
	}
	for _, task := range tasks {
		if task.Err != nil {
			return false, task.Err
		}
		for _, cut := range task.Cuts {
			if cut.Lane == lane && cut.LaneSHA == sha {
				return true, nil
			}
		}
	}
	return false, nil
}

// LaneCuts returns every cut of task the worktree's Work Log records, oldest
// first.
func LaneCuts(worktree, task string) ([]LaneCut, error) {
	events, err := readLocalEvents(worktree)
	if err != nil {
		return nil, err
	}
	return laneCutsIn(events, task)
}

// laneCutsIn decodes every lane_cut event strictly (ValidateLaneCut): one
// with a missing or malformed field is an error, never skipped, so no
// recorded lane goes unseen.
func laneCutsIn(events []LocalWorkLogEvent, task string) ([]LaneCut, error) {
	var cuts []LaneCut
	for _, event := range events {
		if event.Type != LocalEventLaneCut {
			continue
		}
		text := func(key string) string {
			value, _ := event.Extra[key].(string)
			return value
		}
		cut := LaneCut{Lane: text("lane"), LaneSHA: text("lane_sha"), WorkHead: text("work_head"), Integration: text("integration")}
		if err := ValidateLaneCut(cut, task); err != nil {
			return nil, fmt.Errorf("lane_cut event at seq %d is malformed: %w", event.Seq, err)
		}
		cuts = append(cuts, cut)
	}
	return cuts, nil
}
