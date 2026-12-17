package agents

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"

	"github.com/sneat-dev/wb/internal/worktrees"
)

// LatestWorktreeBrief returns the task of the newest run dispatched into the
// worktree at dir, in any worktree mode: every run records its exact task and
// sha256 in its own record, so a run into a reused worktree is never reported
// under a previous run's brief. ok is false when no run used that worktree.
// Directories are compared after resolving symlinks, so /tmp and /private/tmp
// name one worktree.
func (store Store) LatestWorktreeBrief(dir string) (worktrees.RunBrief, bool, error) {
	records, err := store.List()
	if err != nil {
		return worktrees.RunBrief{}, false, err
	}
	want := canonicalDir(dir)
	var latest *Record
	for index := range records {
		record := &records[index]
		if record.TaskSHA256 == "" || record.WorktreeDir == "" || canonicalDir(record.WorktreeDir) != want {
			continue
		}
		if latest == nil || record.StartedAt.After(latest.StartedAt) {
			latest = record
		}
	}
	if latest == nil {
		return worktrees.RunBrief{}, false, nil
	}
	sum := sha256.Sum256([]byte(latest.Task))
	if hex.EncodeToString(sum[:]) != latest.TaskSHA256 {
		return worktrees.RunBrief{}, false, fmt.Errorf("agent run %s task does not match its recorded sha256 %s", latest.AgentID, latest.TaskSHA256)
	}
	return worktrees.RunBrief{Archive: store.RecordPath(latest.AgentID), SHA256: latest.TaskSHA256, Body: latest.Task, RecordedAt: latest.StartedAt}, true, nil
}

func canonicalDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}
