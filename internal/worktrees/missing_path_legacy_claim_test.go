package worktrees

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnclaimedRunMetadataRefusesAnUnavailableDirectoryRead(t *testing.T) {
	t.Parallel()
	path := t.TempDir()
	directory, err := openAbsoluteDirectoryNoFollow(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if err := inspectUnclaimedRunMetadata(directory, func(f *os.File) ([]string, error) { return f.Readdirnames(-1) }); err == nil {
		t.Fatal("unreadable run treated as optional absence")
	}
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) != 0 {
		t.Fatalf("read-only refusal changed run: %v %v", entries, err)
	}
}

func TestLegacySingletonPathProofRejectsAliasesAndSubstitutions(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"absent-foreign", "present-foreign", "exact", "case-alias", "relative", "unclean", "parent-alias", "leaf-alias", "unknown-parent", "claimed-parent-moved", "selected-parent-moved", "claimed-slot-created", "record-replaced", "record-disappeared"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			runPath := filepath.Join(root, "run")
			foreignParent, selectedParent := filepath.Join(root, "foreign"), filepath.Join(root, "selected")
			for _, path := range []string{runPath, foreignParent, selectedParent} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			selected := filepath.Join(selectedParent, "slot")
			claim := legacyWorkLogClaim{Version: 1, EffortID: "effort", RunID: "run", Task: "task", Repository: "acme/app", Worktree: filepath.Join(foreignParent, "slot"), Branch: "feature/topic", Base: "main", Lifecycle: "active"}
			switch scenario {
			case "present-foreign":
				if err := os.Mkdir(claim.Worktree, 0700); err != nil {
					t.Fatal(err)
				}
			case "exact":
				claim.Worktree = selected
			case "case-alias":
				claim.Worktree = strings.ToUpper(selected)
			case "relative":
				claim.Worktree = "relative"
			case "unclean":
				claim.Worktree = foreignParent + "/x/../slot"
			case "parent-alias":
				alias := filepath.Join(root, "alias")
				if err := os.Symlink(selectedParent, alias); err != nil {
					t.Fatal(err)
				}
				claim.Worktree = filepath.Join(alias, "slot")
			case "leaf-alias":
				if err := os.Symlink(selected, claim.Worktree); err != nil {
					t.Fatal(err)
				}
			case "unknown-parent":
				if err := os.Remove(foreignParent); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(foreignParent, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			data, err := json.Marshal(claim)
			if err != nil {
				t.Fatal(err)
			}
			record := filepath.Join(runPath, "claim.json")
			if err := os.WriteFile(record, data, 0600); err != nil {
				t.Fatal(err)
			}
			run, err := openAbsoluteDirectoryNoFollow(runPath, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = run.Close() })
			after := func() {
				switch scenario {
				case "claimed-parent-moved", "selected-parent-moved":
					path := foreignParent
					if scenario == "selected-parent-moved" {
						path = selectedParent
					}
					if err := os.Rename(path, path+"-preserved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				case "claimed-slot-created":
					if err := os.Mkdir(claim.Worktree, 0700); err != nil {
						t.Fatal(err)
					}
				case "record-replaced":
					if err := os.Rename(record, record+".preserved"); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(record, data, 0600); err != nil {
						t.Fatal(err)
					}
				case "record-disappeared":
					if err := os.Remove(record); err != nil {
						t.Fatal(err)
					}
				}
			}
			err = inspectLegacyClaimForMissingPath(run, "effort", "run", selected, after)
			wantSuccess := scenario == "absent-foreign" || scenario == "present-foreign"
			if (err == nil) != wantSuccess {
				t.Fatalf("legacy slot %s: %v", scenario, err)
			}
		})
	}
}

func TestLegacyPhysicalSlotComparisonRefusesUnavailableDescriptors(t *testing.T) {
	t.Parallel()
	if _, err := resolveLegacyClaimPathSlot("relative"); err == nil {
		t.Fatal("relative slot accepted")
	}
	slot, err := resolveLegacyClaimPathSlot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := slot.directory.Close(); err != nil {
		t.Fatal(err)
	}
	if same, err := sameLegacyClaimPathSlot(slot, slot, false); err == nil || same {
		t.Fatal("closed descriptor establishes identity")
	}
}
