package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/worktreejournal"
)

// ownedCheckoutClone lays out one canonical clone with a non-empty worktree
// registry. The registry's content comes from the scripted git answer.
func ownedCheckoutClone(t *testing.T, projects, name string) string {
	t.Helper()
	clone := filepath.Join(projects, "acme", name)
	if err := os.MkdirAll(filepath.Join(clone, ".git", "worktrees", "linked"), 0o755); err != nil {
		t.Fatal(err)
	}
	return clone
}

func writeOwnerJournal(t *testing.T, checkout, content string) {
	t.Helper()
	directory := filepath.Join(checkout, ".wb", "local", "worklog")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "events.jsonl"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func ownerJournal(t *testing.T, owner OwnerRegistration) string {
	t.Helper()
	record := worktreejournal.OwnerRegistration(owner)
	raw, err := json.Marshal(LocalWorkLogEvent{Version: 1, ID: "owner", Type: "owner", At: owner.At, Owner: &record})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func registryAnswer(entries ...string) runner.Result {
	return runner.Result{CombinedOutput: strings.Join(entries, "\n") + "\n"}
}

func TestListOwnedCheckoutsReadsOnlyEachCloneRegistryAndTheOwnerJournals(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	app, broken := ownedCheckoutClone(t, projects, "app"), ownedCheckoutClone(t, projects, "broken")
	if err := os.MkdirAll(filepath.Join(projects, "acme", "no-worktrees", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(projects, ".worktrees")
	owned, detached, unowned, damaged := filepath.Join(store, "owned"), filepath.Join(store, "detached"), filepath.Join(store, "unowned"), filepath.Join(store, "damaged")
	owner := OwnerRegistration{Agent: "codex", PID: os.Getpid(), Effort: "effort-1", At: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
	writeOwnerJournal(t, owned, ownerJournal(t, owner))
	writeOwnerJournal(t, detached, ownerJournal(t, owner))
	writeOwnerJournal(t, damaged, "{not json}\n")
	if err := os.MkdirAll(unowned, 0o755); err != nil {
		t.Fatal(err)
	}

	fake := runnertest.New(t)
	fake.Expect(func(call runnertest.Call) bool { return ordinaryGitCall(call, app, "worktree") }, registryAnswer(
		"worktree "+app, "branch refs/heads/main", "",
		"worktree "+owned, "branch refs/heads/feature/one", "",
		"worktree "+detached, "detached", "",
		"worktree "+unowned, "branch refs/heads/unowned", "",
		"worktree "+damaged, "branch refs/heads/damaged", "",
		"worktree "+filepath.Join(store, "gone"), "branch refs/heads/gone", "prunable gitdir file points to non-existent location",
	), nil)
	fake.Expect(func(call runnertest.Call) bool { return ordinaryGitCall(call, broken, "worktree") }, runner.Result{}, errors.New("unreadable registry"))

	results, err := ListOwnedCheckouts(withGitRunner(t.Context(), fake), projects)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].WorktreeDir != owned || results[0].Branch != "feature/one" ||
		len(results[0].Owners) != 1 || results[0].Owners[0].PID != owner.PID || results[0].Owners[0].Effort != "effort-1" || !results[0].Owners[0].At.Equal(owner.At) {
		t.Fatalf("results = %+v, want only the owned checkout on its branch", results)
	}
	// One local registry read per clone that has worktrees is the whole Git
	// cost: any fetch, ls-remote or per-checkout inspection would show here.
	for _, call := range fake.Calls() {
		if got := strings.Join(call.Args[2:], " "); got != "worktree list --porcelain" {
			t.Fatalf("git %s ran, want only the local worktree registry read", got)
		}
	}
	if fake.CallCount() != 2 {
		t.Fatalf("git calls = %d, want one for each of the two clones with worktrees", fake.CallCount())
	}
	if _, err := os.Lstat(filepath.Join(projects, ".wb")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read-only listing created WB state: %v", err)
	}
}

func TestListOwnedCheckoutsStopsWhenItsCallerIsCancelled(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	for _, name := range []string{"one", "two", "three"} {
		ownedCheckoutClone(t, projects, name)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fake := runnertest.New(t)
	results, err := ListOwnedCheckouts(withGitRunner(ctx, fake), projects)
	if results != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled listing = %+v, %v; want context.Canceled", results, err)
	}
	if fake.CallCount() != 0 {
		t.Fatalf("cancelled listing still ran %d git commands", fake.CallCount())
	}
}

func TestListOwnedCheckoutsRefusesAnUnresolvableProjectsRoot(t *testing.T) {
	t.Parallel()
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if results, err := ListOwnedCheckouts(t.Context(), loop); results != nil || err == nil {
		t.Fatalf("listing = %+v, %v; want a projects-root refusal", results, err)
	}
}
