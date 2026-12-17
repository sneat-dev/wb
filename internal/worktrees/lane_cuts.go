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
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return LaneCutWorktree{}, err
	}
	claim, _, _, err := activeWorkLogClaimReadOnly(home, root)
	if err != nil {
		return LaneCutWorktree{}, fmt.Errorf("%s has no active Work Log claim: %w", root, err)
	}
	manifest, err := ReadManifest(root)
	if err != nil {
		return LaneCutWorktree{}, err
	}
	return LaneCutWorktree{Root: root, Task: claim.Task, Branch: manifest.Branch, BaseSHA: manifest.BaseSHA}, nil
}

// RecordLaneCut appends cut to the worktree's Work Log under its claim fence.
// The event id is derived from the lane SHA, so recording the same cut twice
// is idempotent.
func RecordLaneCut(ctx context.Context, projectsRoot, worktree string, cut LaneCut) error {
	fence, err := withOptionalClaimFence(projectsRoot, worktree, true)
	if err != nil {
		return err
	}
	defer fence.unlock()
	gitEvidence := observeLocalGit(ctx, worktree)
	_, _, err = appendLocalEvent(worktree, LocalWorkLogEvent{
		ID: "lane-cut-" + cut.LaneSHA, Type: LocalEventLaneCut, Message: "cut " + cut.Lane, Git: &gitEvidence,
		Extra: map[string]any{"lane": cut.Lane, "lane_sha": cut.LaneSHA, "work_head": cut.WorkHead, "integration": cut.Integration},
	})
	return err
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
