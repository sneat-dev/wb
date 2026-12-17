package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/agents"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Sol M6: `wb worktree log` consults the agent runs in the WB home, so a
// dispatch into an existing worktree shows its own brief.
func TestWorktreeLogConsultsTheAgentRunsForTheNewestBrief(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	task := "the brief of a dispatch into an existing worktree"
	digest, size := agents.TaskIdentity(task)
	store := agents.NewStore(home)
	if err := store.Create(agents.Record{AgentID: agents.IDPrefix + strings.Repeat("a", 32), State: agents.StateRunning, WorktreeMode: "existing", WorktreeDir: "/fleet/.worktrees/w", Task: task, TaskSHA256: digest, TaskBytes: size, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	var seen worktrees.LoadWorkLogOptions
	load := func(_ context.Context, options worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error) {
		seen = options
		return worktrees.WorkLogView{}, nil
	}
	if _, err := workLogLoad(load, func(string) (string, error) { return home, nil })(context.Background(), worktrees.LoadWorkLogOptions{ProjectsRoot: "/fleet"}); err != nil {
		t.Fatal(err)
	}
	if seen.LatestRunBrief == nil {
		t.Fatal("the worktree log does not consult agent runs")
	}
	if brief, ok, err := seen.LatestRunBrief("/fleet/.worktrees/w"); err != nil || !ok || brief.SHA256 != digest {
		t.Fatalf("brief = %+v, ok = %v, err = %v", brief, ok, err)
	}
	if _, err := workLogLoad(load, func(string) (string, error) { return "", errors.New("no home") })(context.Background(), worktrees.LoadWorkLogOptions{}); err != nil || seen.LatestRunBrief != nil {
		t.Fatalf("without a home: lookup set = %v, err = %v", seen.LatestRunBrief != nil, err)
	}
}
