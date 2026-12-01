//go:build e2e

package worktrees

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func optionalClaimsFixture(t *testing.T, home string) string {
	t.Helper()
	run := filepath.Join(home, "worklogs", "early-prompt", "runs", "unpublished")
	if err := os.MkdirAll(run, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"original-prompt.json", "original-prompt.txt"} {
		if err := os.WriteFile(filepath.Join(run, name), []byte("fixture-only private reservation"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(home, "worklogs", "allocated-effort"), 0700); err != nil {
		t.Fatal(err)
	}
	return run
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationAcceptsOptionalPreclaimContainersWithoutMutation(t *testing.T) {
	fixture, options, admin := missingRegistrationFixture(t)
	run := optionalClaimsFixture(t, fixture.home)
	before, err := os.ReadFile(filepath.Join(run, "original-prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	result, err := RepairMissingRegistration(t.Context(), options)
	if err != nil || result.Applied {
		t.Fatalf("optional preclaim container blocked dry run: %+v %v", result, err)
	}
	after, err := os.ReadFile(filepath.Join(run, "original-prompt.txt"))
	if err != nil || string(before) != string(after) {
		t.Fatalf("reservation changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(run, "claims")); !os.IsNotExist(err) {
		t.Fatalf("claim authority manufactured: %v", err)
	}
	if _, err := os.Stat(admin); err != nil {
		t.Fatalf("registration changed: %v", err)
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationDoesNotHideLegacyOrUnavailableAuthority(t *testing.T) {
	for _, scenario := range []string{"unrelated-legacy", "matching-legacy", "malformed-legacy", "incomplete-legacy", "symlink-legacy", "broken-claims-link", "broken-runs-link", "claims-file", "unknown-run-file", "missing-claims-with-index", "legacy-alongside-modern-claims"} {
		//nolint:paralleltest // Each native Git case mutates process-wide HOME/config.
		t.Run(scenario, func(t *testing.T) {
			fixture, options, admin := missingRegistrationFixture(t)
			run := optionalClaimsFixture(t, fixture.home)
			claim := legacyWorkLogClaim{Version: 1, EffortID: "early-prompt", RunID: "unpublished", Task: "early-prompt", Repository: "acme/app", Worktree: filepath.Join(t.TempDir(), "other"), Branch: "feature/old", Base: "main", Lifecycle: "active"}
			write := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "unrelated-legacy", "matching-legacy", "incomplete-legacy", "legacy-alongside-modern-claims":
				if scenario != "unrelated-legacy" {
					claim.Worktree = options.Worktree
				}
				if scenario == "incomplete-legacy" {
					claim.Version = 9
				}
				data, err := json.Marshal(claim)
				if err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(run, "claim.json"), data)
				if scenario == "legacy-alongside-modern-claims" {
					if err := os.Mkdir(filepath.Join(run, "claims"), 0700); err != nil {
						t.Fatal(err)
					}
				}
			case "malformed-legacy":
				write(filepath.Join(run, "claim.json"), []byte("{"))
			case "symlink-legacy":
				if err := os.Symlink(filepath.Join(run, "missing-record"), filepath.Join(run, "claim.json")); err != nil {
					t.Fatal(err)
				}
			case "broken-claims-link":
				if err := os.Symlink(filepath.Join(run, "missing-container"), filepath.Join(run, "claims")); err != nil {
					t.Fatal(err)
				}
			case "broken-runs-link":
				if err := os.Symlink(filepath.Join(run, "missing-container"), filepath.Join(fixture.home, "worklogs", "allocated-effort", "runs")); err != nil {
					t.Fatal(err)
				}
			case "claims-file":
				write(filepath.Join(run, "claims"), nil)
			case "unknown-run-file":
				write(filepath.Join(run, "unknown-authority.json"), []byte("{}"))
			case "missing-claims-with-index":
				write(filepath.Join(run, "run.json"), []byte(`{"version":1,"effort_id":"early-prompt","run_id":"unpublished"}`))
			}
			result, err := RepairMissingRegistration(t.Context(), options)
			if scenario == "unrelated-legacy" {
				if err != nil || result.Applied {
					t.Fatalf("validated unrelated legacy authority blocks absent path: %+v %v", result, err)
				}
			} else if err == nil || result.Applied {
				t.Fatalf("unknown ownership accepted: %+v %v", result, err)
			}
			if _, err := os.Stat(admin); err != nil {
				t.Fatalf("registration changed on read-only proof: %v", err)
			}
			if scenario == "matching-legacy" && err != nil && !strings.Contains(err.Error(), "legacy") {
				t.Fatalf("missing legacy diagnostic: %v", err)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationStillFindsModernClaimsAfterOptionalContainers(t *testing.T) {
	fixture, options, admin := missingRegistrationFixture(t)
	optionalClaimsFixture(t, fixture.home)
	live := fixture.externalWorktree(t, "feature/late-owner")
	if _, err := Adopt(t.Context(), AdoptOptions{ProjectsRoot: fixture.projectsRoot, Path: live, Apply: true}); err != nil {
		t.Fatal(err)
	}
	claim, _, _, err := activeWorkLogClaimReadOnly(fixture.home, live)
	if err != nil {
		t.Fatal(err)
	}
	claim.Worktree = options.Worktree
	data, err := json.Marshal(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimPath := filepath.Join(fixture.home, "worklogs", claim.EffortID, "runs", claim.RunID, "claims", claim.ClaimID+".json")
	if err := os.WriteFile(claimPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	result, err := RepairMissingRegistration(t.Context(), options)
	if err == nil || result.Applied || !strings.Contains(err.Error(), "active Work Log claim") {
		t.Fatalf("current owner skipped after optional absence: %+v %v", result, err)
	}
	after, err := os.ReadFile(claimPath)
	if err != nil || string(after) != string(data) {
		t.Fatalf("ownership changed: %v", err)
	}
	if _, err := os.Stat(admin); err != nil {
		t.Fatalf("registration changed: %v", err)
	}
	// A previously enumerated record disappearing is unavailable authority, not
	// an optional claims container. The narrower ENOENT rule must not hide it.
	_, err = activeWorkLogClaimAtPathWithReadNames(fixture.home, options.Worktree, nil, func(directory *os.File) ([]string, error) {
		names, err := directory.Readdirnames(-1)
		if directory.Name() == "wb-worklog-claims" {
			for _, name := range names {
				if name == claim.ClaimID+".json" {
					if err := os.Remove(claimPath); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		return names, err
	})
	if err == nil {
		t.Fatal("disappeared immutable authority treated as no claim")
	}
}
