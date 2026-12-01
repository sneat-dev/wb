package worktrees

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingClaimSlotProofDoesNotTurnUnavailableIdentityIntoDisjointness(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"same-physical-slot", "left-open", "right-open", "initial-stat", "second-stat", "reread-open", "reread-stat", "reread-identity", "recheck-error"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			left, right, replaced := filepath.Join(root, "left"), filepath.Join(root, "right"), filepath.Join(root, "replaced")
			for _, path := range []string{left, right, replaced} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			selected, claimed := filepath.Join(right, "missing"), filepath.Join(left, "missing")
			marker := errors.New("fixture slot unavailable")
			after := false
			ports := missingClaimScopeIO{afterProof: func() { after = true }}
			ports.resolve = func(path string) (legacyClaimPathSlot, error) {
				isLeft := path == claimed
				if scenario == "left-open" && isLeft || scenario == "right-open" && !isLeft || scenario == "reread-open" && after {
					return legacyClaimPathSlot{}, marker
				}
				directory := right
				if isLeft {
					directory = left
				}
				if scenario == "same-physical-slot" {
					directory = left
				}
				if scenario == "reread-identity" && after {
					directory = replaced
				}
				fd, err := openAbsoluteDirectoryNoFollow(directory, false)
				if err != nil {
					return legacyClaimPathSlot{}, err
				}
				if scenario == "initial-stat" && !after && isLeft || scenario == "second-stat" && !after && !isLeft || scenario == "reread-stat" && after {
					if err := fd.Close(); err != nil {
						t.Fatal(err)
					}
				}
				return legacyClaimPathSlot{directory: fd, remainder: "missing"}, nil
			}
			var recheck func() error
			if scenario == "recheck-error" {
				recheck = func() error { return marker }
			}
			if err := proveDisjointClaimSlots(claimed, selected, ports, recheck); err == nil {
				t.Fatal("unknown, aliased or substituted slot accepted")
			}
		})
	}
}

func TestMissingClaimRepairRefusesUnsafeEffortAuthority(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	selected := filepath.Join(t.TempDir(), "missing")
	dir := filepath.Join(home, "worklogs", "unsafe!effort", "runs", "run", "claims")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "claim.json"), []byte(`{"lifecycle":"active"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if claim, err := activeWorkLogClaimAtPathForRepair(home, selected); claim != nil || err == nil {
		t.Fatalf("unsafe authority accepted: claim=%v error=%v", claim, err)
	}
	if claim, err := activeWorkLogClaimAtPath(home, selected, nil); claim != nil || err != nil {
		t.Fatalf("normal reader contract changed: claim=%v error=%v", claim, err)
	}
}

func TestMissingClaimOptionalContainersRemainRepairSpecific(t *testing.T) {
	t.Parallel()
	for _, container := range []string{"runs", "claims"} {
		t.Run(container, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			selected := filepath.Join(t.TempDir(), "missing")
			dir := filepath.Join(home, "worklogs", "effort")
			if container == "claims" {
				dir = filepath.Join(dir, "runs", "run")
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if claim, err := activeWorkLogClaimAtPathForRepair(home, selected); claim != nil || err != nil {
				t.Fatalf("repair optional %s: claim=%v error=%v", container, claim, err)
			}
			if claim, err := activeWorkLogClaimAtPath(home, selected, nil); claim != nil || err == nil {
				t.Fatalf("ordinary reader accepted missing %s: claim=%v error=%v", container, claim, err)
			}
		})
	}
}
