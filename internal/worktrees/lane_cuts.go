package worktrees

import (
	"context"
	"fmt"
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
// branch, and the base SHA it was created from.
type LaneCutWorktree struct {
	Root    string
	Task    string
	Branch  string
	BaseSHA string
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
	if err != nil || !ok || !active {
		return LaneCutWorktree{}, fmt.Errorf("%s has no active WB task (%v)", root, err)
	}
	return LaneCutWorktree{Root: root, Task: task, Branch: manifest.Branch, BaseSHA: manifest.BaseSHA}, nil
}

// LockLaneCutTask takes the task's operation lock and returns its release. A
// cut holds it from numbering through publication and recording, so two cuts
// of one task never interleave.
func LockLaneCutTask(projectsRoot, task string) (func(), error) {
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return nil, err
	}
	operation, err := prepareOperationRoot(home, task, nil)
	if err != nil {
		return nil, err
	}
	lock, err := acquireLockAt(operation.Directory, task)
	if err != nil {
		operation.close()
		return nil, err
	}
	return func() {
		_ = lock.release()
		operation.close()
	}, nil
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

// RecordedLaneCut reports whether the task a lane lane/<task>/<n> names has an
// active claim on repository on this machine whose Work Log records a cut of
// exactly that lane at sha. Any other branch names no task.
func RecordedLaneCut(projectsRoot, repository, lane, sha string) (bool, error) {
	parts := strings.Split(lane, "/")
	if len(parts) != 3 || parts[0] != "lane" {
		return false, nil
	}
	claims, err := ListActiveClaimSummaries(projectsRoot, "")
	if err != nil {
		return false, err
	}
	for _, claim := range claims {
		if !strings.EqualFold(claim.Repository, repository) || claim.Task != parts[1] {
			continue
		}
		cuts, err := LaneCuts(claim.Worktree)
		if err != nil {
			return false, err
		}
		for _, cut := range cuts {
			if cut.Lane == lane && cut.LaneSHA == sha {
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
