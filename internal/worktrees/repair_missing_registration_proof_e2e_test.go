//go:build e2e

package worktrees

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

//nolint:paralleltest // Native Git fixture and graft overrides isolate process environment.
func TestE2ERepairMissingRegistrationUsesRawHistoryAgainstReplacementsAndGrafts(t *testing.T) {
	for _, scenario := range []string{"replacement", "graft", "environment-graft"} {
		//nolint:paralleltest // Each native Git case mutates process-wide HOME/config or graft environment.
		t.Run(scenario, func(t *testing.T) {
			fixture, options, admin := missingRegistrationFixture(t)
			original := gitTestOutput(t, fixture.canonical, "rev-parse", "refs/remotes/origin/main")
			gitTest(t, fixture.canonical, "--git-dir="+admin, "commit", "--allow-empty", "-m", "unmerged missing work")
			if err := os.Remove(filepath.Join(admin, "COMMIT_EDITMSG")); err != nil {
				t.Fatal(err)
			}
			unmerged := gitTestOutput(t, fixture.canonical, "--git-dir="+admin, "rev-parse", "HEAD")
			if scenario == "replacement" {
				tree := gitTestOutput(t, fixture.canonical, "rev-parse", original+"^{tree}")
				replacement := gitTestOutput(t, fixture.canonical, "commit-tree", tree, "-p", unmerged, "-m", "local replacement ancestry")
				gitTest(t, fixture.canonical, "replace", original, replacement)
			} else {
				graft := filepath.Join(fixture.canonical, ".git", "info", "grafts")
				if scenario == "environment-graft" {
					graft = filepath.Join(t.TempDir(), "grafts")
					t.Setenv("GIT_GRAFT_FILE", graft)
				}
				if err := os.WriteFile(graft, []byte(original+" "+unmerged+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// The ordinary graph is deliberately misleading; the raw proof must refuse.
			gitTest(t, fixture.canonical, "merge-base", "--is-ancestor", unmerged, original)
			result, err := RepairMissingRegistration(t.Context(), options)
			if err == nil || result.Applied || !strings.Contains(err.Error(), "raw-contained") {
				t.Fatalf("falsified ancestry accepted: %+v %v", result, err)
			}
			if _, err := os.Stat(filepath.Join(admin, "index")); err != nil {
				t.Fatalf("registration changed: %v", err)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationRawTreeAndIndexIgnoreReplacementContents(t *testing.T) {
	fixture, options, admin := missingRegistrationFixture(t)
	head := gitTestOutput(t, fixture.canonical, "rev-parse", "HEAD")
	emptyTree, err := runGitWithInput(t.Context(), fixture.canonical, nil, "mktree")
	if err != nil {
		t.Fatal(err)
	}
	replacement := gitTestOutput(t, fixture.canonical, "commit-tree", emptyTree, "-m", "different replacement tree")
	gitTest(t, fixture.canonical, "replace", head, replacement)
	t.Setenv("GIT_NO_REPLACE_OBJECTS", "0")
	result, err := RepairMissingRegistration(t.Context(), options)
	if err != nil || result.Applied || result.Head != head {
		t.Fatalf("raw tree/index proof did not ignore replacement: %+v %v", result, err)
	}
	if _, err := os.Stat(admin); err != nil {
		t.Fatalf("dry run changed registration: %v", err)
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationRefusesMalformedExactPathActiveTaskBeforeFiltering(t *testing.T) {
	fixture, options, admin := missingRegistrationFixture(t)
	live := fixture.externalWorktree(t, "feature/claimed-review")
	if _, err := Adopt(t.Context(), AdoptOptions{ProjectsRoot: fixture.projectsRoot, Path: live, Apply: true}); err != nil {
		t.Fatal(err)
	}
	claim, _, _, err := activeWorkLogClaimReadOnly(fixture.home, live)
	if err != nil {
		t.Fatal(err)
	}
	claim.Worktree, claim.Task = options.Worktree, "../malformed-task"
	raw, err := json.Marshal(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimPath := filepath.Join(fixture.home, "worklogs", claim.EffortID, "runs", claim.RunID, "claims", claim.ClaimID+".json")
	if err := os.WriteFile(claimPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	// A task selector must not turn malformed evidence for this exact path into absence.
	if _, err := activeWorkLogClaimAtPath(fixture.home, options.Worktree, map[string]bool{"different-task": true}); err == nil {
		t.Fatal("malformed exact-path claim hidden by task filter")
	}
	result, err := RepairMissingRegistration(t.Context(), options)
	if err == nil || result.Applied || !strings.Contains(err.Error(), "unsafe task") {
		t.Fatalf("malformed active ownership accepted: %+v %v", result, err)
	}
	after, err := os.ReadFile(claimPath)
	if err != nil || string(after) != string(raw) {
		t.Fatalf("claim changed: %v", err)
	}
	if _, err := os.Stat(admin); err != nil {
		t.Fatalf("registration changed: %v", err)
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationKeepsUncontainedHistoricalObjectRoots(t *testing.T) {
	for _, scenario := range []string{"ORIG_HEAD", "reflog-old", "reflog-new", "unavailable-root"} {
		//nolint:paralleltest // Native Git fixture mutates process-wide HOME/config.
		t.Run(scenario, func(t *testing.T) {
			fixture, options, admin := missingRegistrationFixture(t)
			head := gitTestOutput(t, fixture.canonical, "rev-parse", "HEAD")
			tree := gitTestOutput(t, fixture.canonical, "rev-parse", head+"^{tree}")
			historic := gitTestOutput(t, fixture.canonical, "commit-tree", tree, "-p", head, "-m", "unmerged historical work")
			if scenario == "unavailable-root" {
				historic = strings.Repeat("1", 40)
			}
			name := filepath.Join(admin, "ORIG_HEAD")
			content := historic + "\n"
			if scenario == "reflog-old" || scenario == "reflog-new" {
				name = filepath.Join(admin, "logs", "HEAD")
				old, newID := historic, head
				if scenario == "reflog-new" {
					old, newID = head, historic
				}
				content = old + " " + newID + " WB Test <wb@example.test> 1796143550 +0000\thistory retained\n"
			}
			if err := os.WriteFile(name, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			result, err := RepairMissingRegistration(t.Context(), options)
			if err == nil || result.Applied || !strings.Contains(err.Error(), "raw-contained") {
				t.Fatalf("historical GC root accepted: %+v %v", result, err)
			}
			after, err := os.ReadFile(name)
			if err != nil || string(after) != content {
				t.Fatalf("historical metadata changed: %q %v", after, err)
			}
		})
	}
}
