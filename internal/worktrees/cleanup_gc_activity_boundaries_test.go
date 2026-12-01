package worktrees

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetainedGCFreshnessRefusesInvalidOrChangedRecoveryEvidence(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"directory unavailable", "no record", "malformed", "invalid", "wrong identity", "complete", "active"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			home := filepath.Join(root, ".wb")
			canonical := filepath.Join(root, "acme", "app")
			store := filepath.Join(canonical, ".worktrees")
			entry := ListResult{Task: "task", Repository: "acme/app", CanonicalDir: canonical, WorktreesRoot: store, WorktreeDir: filepath.Join(store, "task"), Branch: "task", Base: "main", HeadSHA: strings.Repeat("a", 40), Local: true}
			dir := lifecycleBacklogDirectory(home)
			if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
				t.Fatal(err)
			}
			if scenario == "directory unavailable" {
				if err := os.WriteFile(dir, []byte("not directory"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			record := newLifecycleBacklogRecord(root, entry, "removed")
			window := time.Hour
			record.GCFreshness = &window
			switch scenario {
			case "invalid":
				record.Version = -1
			case "wrong identity":
				record.HeadSHA = strings.Repeat("b", 40)
				record.ID = lifecycleBacklogID(ListResult{Task: entry.Task, Repository: entry.Repository, Branch: entry.Branch, HeadSHA: record.HeadSHA, CanonicalDir: entry.CanonicalDir, WorktreeDir: entry.WorktreeDir}, "removed")
			case "complete":
				record.Stage = lifecycleStageComplete
			}
			if scenario != "directory unavailable" && scenario != "no record" {
				raw, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "malformed" {
					raw = []byte("{")
				}
				if err := os.WriteFile(filepath.Join(dir, lifecycleBacklogID(entry, "removed")+".json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			policy, err := retainedGCCleanupFreshness(home, entry)
			switch scenario {
			case "no record", "complete":
				if err != nil || policy != nil {
					t.Fatalf("no pending GC policy: %v/%v", policy, err)
				}
			case "active":
				if err != nil || policy == nil || *policy != window {
					t.Fatalf("lost GC policy: %v/%v", policy, err)
				}
			default:
				if err == nil || policy != nil {
					t.Fatalf("unsafe evidence accepted: %v/%v", policy, err)
				}
			}
		})
	}
}

func TestGCBacklogActivityRefusesUnavailableAndNonDirectorySlots(t *testing.T) {
	t.Parallel()
	window := time.Hour
	for _, scenario := range []string{"absent", "unavailable", "file", "present unknown"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "checkout")
			switch scenario {
			case "unavailable":
				path += "\x00"
			case "file":
				if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
					t.Fatal(err)
				}
			case "present unknown":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			err := recheckGCBacklogActivity(t.Context(), &lifecycleBacklogRecord{Repository: "acme/app", WorktreeDir: path, GCFreshness: &window})
			if (err == nil) != (scenario == "absent") {
				t.Fatalf("%s: %v", scenario, err)
			}
		})
	}
}
