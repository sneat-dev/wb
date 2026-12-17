package agents

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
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
	latest, ok := newestBriefRuns(records)[canonicalDir(dir)]
	if !ok {
		return worktrees.RunBrief{}, false, nil
	}
	sum := sha256.Sum256([]byte(latest.Task))
	if hex.EncodeToString(sum[:]) != latest.TaskSHA256 {
		return worktrees.RunBrief{}, false, fmt.Errorf("agent run %s task does not match its recorded sha256 %s", latest.AgentID, latest.TaskSHA256)
	}
	return worktrees.RunBrief{Archive: store.RecordPath(latest.AgentID), SHA256: latest.TaskSHA256, Body: latest.Task, RecordedAt: latest.StartedAt}, true, nil
}

// WorktreeBriefHolders names the runs that hold the newest brief of a
// worktree directory that still exists. Retention keeps them, so pruning
// never makes a live worktree fall back to an older brief.
func WorktreeBriefHolders(records []Record) map[string]bool {
	holders := map[string]bool{}
	for dir, record := range newestBriefRuns(records) {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			holders[record.AgentID] = true
		}
	}
	return holders
}

// newestBriefRuns maps each canonical worktree directory to its newest run
// that recorded a task.
func newestBriefRuns(records []Record) map[string]Record {
	newest := map[string]Record{}
	for _, record := range records {
		if record.TaskSHA256 == "" || record.WorktreeDir == "" {
			continue
		}
		dir := canonicalDir(record.WorktreeDir)
		if current, ok := newest[dir]; !ok || record.StartedAt.After(current.StartedAt) {
			newest[dir] = record
		}
	}
	return newest
}

func canonicalDir(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}
