//go:build e2e

package worktrees

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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

// TestE2EListOwnedCheckoutsRecoversAnOldParkedJournalFromFilesAlone uses the
// one journal shape that needs the private claim to be readable. Its checkout
// was moved off the claimed base, which is where the full claim proof asks
// origin for its default branch.
//
//nolint:paralleltest // The native session fixture configures process-wide home and Git environment.
func TestE2EListOwnedCheckoutsRecoversAnOldParkedJournalFromFilesAlone(t *testing.T) {
	fixture := newParkedTargetCompletionFixture(t, "resume-old-journal")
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
	if !slices.ContainsFunc(results, func(result ListResult) bool {
		return result.WorktreeDir == fixture.worktree && slices.ContainsFunc(result.Owners, func(owner OwnerView) bool { return owner.PID == os.Getpid() })
	}) {
		t.Fatalf("results = %+v, want the successor that owns %s", results, fixture.worktree)
	}
}
