//go:build e2e

package worktrees

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/testenv"
)

// gitProcessesOf runs action and returns the arguments of every Git process it
// started, from Git's own trace. No process can be missed because it was
// started with another context or runner.
func gitProcessesOf(t *testing.T, action func()) []string {
	t.Helper()
	trace := t.TempDir()
	t.Setenv("GIT_TRACE2_EVENT", trace)
	action()
	t.Setenv("GIT_TRACE2_EVENT", "")
	files, err := os.ReadDir(trace)
	if err != nil {
		t.Fatal(err)
	}
	var processes []string
	for _, file := range files {
		raw, err := os.ReadFile(filepath.Join(trace, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(raw) {
			var event struct {
				Event string   `json:"event"`
				Argv  []string `json:"argv"`
			}
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}
			if event.Event == "start" {
				processes = append(processes, strings.Join(event.Argv[1:], " "))
			}
		}
	}
	return processes
}

// oldParkedJournalFixture resumes a parked session and ages its completion event
// to the shape that needs the private claim to be readable.
func oldParkedJournalFixture(t *testing.T, resumeID string) *parkedTargetCompletionFixture {
	t.Helper()
	fixture := newParkedTargetCompletionFixture(t, resumeID)
	if _, err := RecordParkedTargetCompleted(ParkedTargetCompletionOptions{
		ProjectsRoot: fixture.base.projectsRoot, Request: fixture.request, RequestDigest: fixture.digest, Member: fixture.member,
		WorktreeDir: fixture.worktree, Successor: fixture.successor,
	}); err != nil {
		t.Fatal(err)
	}
	// An affected receiver release wrote this completion with event version 0.
	journal := filepath.Join(fixture.worktree, ".wb", "local", "worklog", "events.jsonl")
	raw, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	last := bytes.LastIndex(bytes.TrimSpace(raw), []byte("\n")) + 1
	old := append(slices.Clone(raw[:last]), bytes.Replace(raw[last:], []byte(`"version":1`), []byte(`"version":0`), 1)...)
	if bytes.Equal(old, raw) {
		t.Fatalf("the completion event has no version to age: %s", raw[last:])
	}
	if err := os.WriteFile(journal, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocalEvents(fixture.worktree); err == nil {
		t.Fatal("the strict reader accepted the old journal, so nothing is recovered here")
	}
	return fixture
}

func listsOwnerOf(results []ListResult, worktree string) bool {
	return slices.ContainsFunc(results, func(result ListResult) bool {
		return result.WorktreeDir == worktree && slices.ContainsFunc(result.Owners, func(owner OwnerView) bool { return owner.PID == os.Getpid() })
	})
}

// TestE2EListOwnedCheckoutsRecoversAnOldParkedJournalFromFilesAlone uses the
// one journal shape that needs the private claim to be readable. Its checkout
// was moved off the claimed base, which is where the full claim proof asks
// origin for its default branch.
//
//nolint:paralleltest // The native session fixture configures process-wide home and Git environment.
func TestE2EListOwnedCheckoutsRecoversAnOldParkedJournalFromFilesAlone(t *testing.T) {
	fixture := oldParkedJournalFixture(t, "resume-old-journal")
	tree := strings.TrimSpace(gitTestOutput(t, fixture.worktree, "rev-parse", "HEAD^{tree}"))
	unrelated := strings.TrimSpace(gitTestOutput(t, fixture.worktree, "commit-tree", tree, "-m", "no common history"))
	gitTest(t, fixture.worktree, "reset", "--hard", unrelated)

	contacted := filepath.Join(t.TempDir(), "contacted")
	tripwire := filepath.Join(t.TempDir(), "upload-pack")
	if err := testenv.WriteExecutableFile(tripwire, []byte("#!/bin/sh\n: > '"+contacted+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, fixture.base.canonical, "config", "remote.origin.uploadpack", tripwire)

	var results []ListResult
	var err error
	processes := gitProcessesOf(t, func() {
		if results, err = ListOwnedCheckouts(t.Context(), fixture.base.projectsRoot); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := os.Stat(contacted); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the listing contacted the remote: %v", err)
	}
	for _, process := range processes {
		if !strings.HasSuffix(process, "worktree list --porcelain") {
			t.Errorf("git %s ran, want only the worktree registry read", process)
		}
	}
	if !listsOwnerOf(results, fixture.worktree) {
		t.Fatalf("results = %+v, want the successor that owns %s", results, fixture.worktree)
	}
}

// TestE2EListOwnedCheckoutsShowsAnOldParkedCheckoutOfAnInterruptedRelocation
// stops a relocation after Git moved the checkout and before its receipt was
// written. The durable intent is then the only record of the new place.
//
//nolint:paralleltest // The native session fixture configures process-wide home and Git environment.
func TestE2EListOwnedCheckoutsShowsAnOldParkedCheckoutOfAnInterruptedRelocation(t *testing.T) {
	fixture := oldParkedJournalFixture(t, "resume-interrupted-move")
	home := fixture.base.home
	claim, _, _, err := activeWorkLogClaimReadOnly(home, fixture.worktree)
	if err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(fixture.base.projectsRoot, ".worktrees", "moved", "acme", "app")
	if err := os.MkdirAll(filepath.Dir(moved), 0o700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, fixture.base.canonical, "worktree", "move", fixture.worktree, moved)
	results, err := ListOwnedCheckouts(t.Context(), fixture.base.projectsRoot)
	if err != nil || listsOwnerOf(results, moved) {
		t.Fatalf("results = %+v, %v; want no owner for a place that nothing records", results, err)
	}

	run, _, err := openWorkLogRun(home, claim.EffortID, claim.RunID, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.Close() })
	intent := workLogRelocationIntent{Version: 1, Type: workLogRelocationIntentType, OperationID: "op-interrupted",
		ClaimID: claim.ClaimID, Task: claim.Task, Repository: claim.Repository, Branch: claim.Branch,
		HeadSHA: strings.TrimSpace(gitTestOutput(t, moved, "rev-parse", "HEAD")), Source: claim.Worktree, Destination: moved, To: "shared", At: time.Now().UTC()}
	wtLogCovWriteRelocationFile(t, run, relocationIntentName(claim.ClaimID, intent.OperationID), intent)
	if _, _, _, err := activeWorkLogClaimReadOnly(home, moved); err != nil {
		t.Fatalf("the full claim proof refuses this intent, so the listing has nothing to match: %v", err)
	}

	before := testenv.SnapshotTrees(t, home, moved)
	processes := gitProcessesOf(t, func() { results, err = ListOwnedCheckouts(t.Context(), fixture.base.projectsRoot) })
	if err != nil || !listsOwnerOf(results, moved) {
		t.Fatalf("results = %+v, %v; want the owner of %s", results, err, moved)
	}
	if len(processes) != 1 {
		t.Fatalf("git processes = %v, want only the worktree registry read", processes)
	}
	if after := testenv.SnapshotTrees(t, home, moved); !reflect.DeepEqual(after, before) {
		t.Fatal("the listing wrote to the Work Log or to the checkout")
	}
}
