package agents

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/worktrees"
)

func briefRecord(id, mode, dir, task string, at time.Time) Record {
	digest, size := TaskIdentity(task)
	return Record{AgentID: IDPrefix + strings.Repeat(id, 32), State: StateRunning, WorktreeMode: mode, WorktreeDir: dir, Task: task, TaskSHA256: digest, TaskBytes: size, StartedAt: at}
}

// Sol M6: a dispatch into an existing worktree reports its own task as the
// worktree's brief, never the brief of the run that created the worktree.
func TestADispatchIntoAnExistingWorktreeReportsItsOwnBrief(t *testing.T) {
	fixture := newDispatchFixture(t)
	store := NewStore(fixture.home)
	earlier := fixture.deps.Now().Add(-time.Hour)
	if err := store.Create(briefRecord("a", ModeNew, "/fleet/.worktrees/task-one", "the first brief", earlier)); err != nil {
		t.Fatal(err)
	}
	fixture.listResults = []worktrees.ListResult{{Task: "task-one", Repository: "acme/app", WorktreeDir: "/fleet/.worktrees/task-one", Branch: "task-one", RecordedBase: "main"}}
	request := newRequest()
	request.Mode, request.Task = ModeExisting, "the second brief"
	record, err := fixture.dispatch(t, request)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	brief, ok, err := store.LatestWorktreeBrief("/fleet/.worktrees/task-one")
	digest, _ := TaskIdentity("the second brief")
	if err != nil || !ok || brief.SHA256 != digest || brief.Body != "the second brief" || brief.Archive != store.RecordPath(record.AgentID) || !brief.RecordedAt.Equal(fixture.deps.Now()) {
		t.Fatalf("brief = %+v, ok = %v, err = %v", brief, ok, err)
	}
}

func TestLatestWorktreeBriefMatchesTheDirectoryInEveryModeAndRefusesATamperedTask(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(root, "linked")
	if err := os.Symlink(real, linked); err != nil {
		t.Fatal(err)
	}
	store := Store{Root: t.TempDir()}
	if _, ok, err := store.LatestWorktreeBrief(real); ok || err != nil {
		t.Fatalf("no runs: ok = %v, err = %v", ok, err)
	}
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for _, record := range []Record{
		briefRecord("a", ModeNew, real, "created it", base),
		briefRecord("b", ModeCurrent, linked, "ran in it", base.Add(2*time.Hour)),
		briefRecord("c", ModePath, real+"/", "ran by path", base.Add(time.Hour)),
		briefRecord("d", ModeExisting, filepath.Join(root, "elsewhere"), "another worktree", base.Add(3*time.Hour)),
		{AgentID: IDPrefix + strings.Repeat("e", 32), State: StateRunning, WorktreeDir: real, StartedAt: base.Add(4 * time.Hour)},
	} {
		if err := store.Create(record); err != nil {
			t.Fatal(err)
		}
	}
	brief, ok, err := store.LatestWorktreeBrief(real)
	if err != nil || !ok || brief.Body != "ran in it" {
		t.Fatalf("brief = %+v, ok = %v, err = %v", brief, ok, err)
	}
	tampered := briefRecord("f", ModeExisting, real, "edited", base.Add(5*time.Hour))
	tampered.TaskSHA256 = strings.Repeat("0", 64)
	if err := store.Create(tampered); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.LatestWorktreeBrief(real); err == nil || !strings.Contains(err.Error(), "does not match its recorded sha256") {
		t.Fatalf("tampered: err = %v", err)
	}
	broken := Store{Root: filepath.Join(root, "file")}
	if err := os.WriteFile(broken.Root, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := broken.LatestWorktreeBrief(real); err == nil {
		t.Fatal("an unreadable store had no error")
	}
}

func TestWorktreeBriefHoldersAreTheNewestRunsOfExistingWorktrees(t *testing.T) {
	t.Parallel()
	live := t.TempDir()
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	older := briefRecord("a", ModeNew, live, "first", at)
	newest := briefRecord("b", ModeExisting, live, "second", at.Add(time.Hour))
	gone := briefRecord("c", ModeNew, filepath.Join(live, "removed"), "gone", at)
	holders := WorktreeBriefHolders([]Record{newest, older, gone})
	if len(holders) != 1 || !holders[newest.AgentID] {
		t.Fatalf("holders = %v", holders)
	}
}
