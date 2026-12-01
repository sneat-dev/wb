//go:build e2e

package worktrees

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

type bindingScopeFixture struct {
	fixture                                  *gitFixture
	options                                  RepairMissingRegistrationOptions
	claim                                    workLogClaim
	foreign, runPath, claimPath, bindingPath string
}

func prepareBindingScopeFixture(t *testing.T) bindingScopeFixture {
	t.Helper()
	fixture, options, _ := missingRegistrationFixture(t)
	foreign := fixture.externalWorktree(t, "feature/foreign-scope")
	if _, err := Adopt(t.Context(), AdoptOptions{ProjectsRoot: fixture.projectsRoot, Path: foreign, Apply: true}); err != nil {
		t.Fatal(err)
	}
	claim, _, _, err := activeWorkLogClaimReadOnly(fixture.home, foreign)
	if err != nil {
		t.Fatal(err)
	}
	run, runPath, err := openWorkLogRun(fixture.home, claim.EffortID, claim.RunID, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sealWorkLogTerminal(fixture.home, run, worktreeclaims.TerminalSealRequest{Claim: claim, FinalCommit: claim.BaseSHA, Disposition: "discarded"}); err != nil {
		t.Fatal(err)
	}
	if err := run.Close(); err != nil {
		t.Fatal(err)
	}
	f := bindingScopeFixture{fixture: fixture, options: options, claim: claim, foreign: foreign, runPath: runPath, claimPath: filepath.Join(runPath, "claims", claim.ClaimID+".json"), bindingPath: filepath.Join(runPath, "claims", claim.ClaimID+worktreeclaims.PullRequestBindingSuffix)}
	if err := os.WriteFile(f.bindingPath, []byte(`{"repository":"acme/app","url":"historical CLI warning"}`), 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

func scopedBindingProof(t *testing.T, f bindingScopeFixture, ports missingClaimScopeIO) error {
	t.Helper()
	claims, err := openAbsoluteDirectoryNoFollow(filepath.Dir(f.claimPath), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = claims.Close() }()
	return proveDisjointMissingPathSubject(f.fixture.home, f.claim.EffortID, f.claim.RunID, claims, filepath.Base(f.bindingPath), map[string]bool{filepath.Base(f.claimPath): true, filepath.Base(f.bindingPath): true}, f.options.Worktree, ports)
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairScopedProjectionExclusionDoesNotChangeNormalSourceGuard(t *testing.T) {
	for _, absent := range []bool{false, true} {
		//nolint:paralleltest // Native Git fixture mutates process-wide HOME/config.
		t.Run(map[bool]string{false: "existing-foreign", true: "absent-foreign"}[absent], func(t *testing.T) {
			f := prepareBindingScopeFixture(t)
			if absent {
				if err := os.RemoveAll(f.foreign); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(f.bindingPath)
			if err != nil {
				t.Fatal(err)
			}
			// This strict reader still backs ordinary inventory/source callers.
			if _, err := activeWorkLogClaimAtPath(f.fixture.home, f.options.Worktree, nil); err == nil {
				t.Fatal("normal source guard stopped rejecting invalid projection")
			}
			result, err := RepairMissingRegistration(t.Context(), f.options)
			if err != nil || result.Applied {
				t.Fatalf("proved disjoint foreign subject blocked repair dry-run: %+v %v", result, err)
			}
			after, err := os.ReadFile(f.bindingPath)
			if err != nil || string(before) != string(after) {
				t.Fatalf("foreign metadata changed: %v", err)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairScopedProjectionExclusionRefusesRelevantUnknownAuthority(t *testing.T) {
	for _, scenario := range []string{"exact", "case-alias", "parent-alias", "non-ascii-missing", "relative", "unclean", "static-digest", "unknown-version", "unknown-repository", "canonical-mode", "projection-link", "primary-link", "unknown-ancestry"} {
		//nolint:paralleltest // Native Git fixture mutates process-wide HOME/config.
		t.Run(scenario, func(t *testing.T) {
			f := prepareBindingScopeFixture(t)
			claim := f.claim
			switch scenario {
			case "exact":
				claim.Worktree = f.options.Worktree
			case "case-alias":
				claim.Worktree = strings.ToUpper(f.options.Worktree)
			case "parent-alias":
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(filepath.Dir(f.options.Worktree), alias); err != nil {
					t.Fatal(err)
				}
				claim.Worktree = filepath.Join(alias, filepath.Base(f.options.Worktree))
			case "non-ascii-missing":
				claim.Worktree = filepath.Join(t.TempDir(), "e\u0301")
			case "relative":
				claim.Worktree = "relative"
			case "unclean":
				claim.Worktree = filepath.Dir(f.foreign) + "/x/../other"
			case "static-digest":
				claim.BaseSHA = strings.Repeat("a", 40)
			case "unknown-version":
				claim.Version = 99
			case "unknown-repository":
				claim.Repository = "unknown"
			case "canonical-mode":
				claim.Mode = ClaimModeCanonical
			case "unknown-ancestry":
				file := filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(file, nil, 0600); err != nil {
					t.Fatal(err)
				}
				claim.Worktree = filepath.Join(file, "child")
			}
			data, err := json.Marshal(claim)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.claimPath, data, 0600); err != nil {
				t.Fatal(err)
			}
			if scenario == "projection-link" || scenario == "primary-link" {
				path := f.bindingPath
				if scenario == "primary-link" {
					path = f.claimPath
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), path); err != nil {
					t.Fatal(err)
				}
			}
			if result, err := RepairMissingRegistration(t.Context(), f.options); err == nil || result.Applied {
				t.Fatalf("relevant/unknown authority excluded: %+v %v", result, err)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairScopedSubjectProofBindsInodeBytesAndPrivateNamespace(t *testing.T) {
	for _, scenario := range []string{"claim-replaced", "projection-replaced", "claim-content", "claims-directory", "run-directory", "reread-unavailable", "capture-unavailable", "malformed-subject", "orphan-name", "missing-run"} {
		//nolint:paralleltest // Native Git fixture mutates process-wide HOME/config.
		t.Run(scenario, func(t *testing.T) {
			f := prepareBindingScopeFixture(t)
			ports := missingClaimScopeIO{}
			switch scenario {
			case "capture-unavailable":
				ports.capture = func(*os.File, string, *missingRegistrationSnapshot) error {
					return errors.New("fixture capture unavailable")
				}
			case "malformed-subject":
				if err := os.WriteFile(f.claimPath, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			case "missing-run":
				f.fixture.home = filepath.Join(t.TempDir(), "missing-home")
			case "orphan-name":
				f.bindingPath = filepath.Join(filepath.Dir(f.claimPath), "invalid.pull_request.json")
			default:
				ports.afterProof = func() {
					switch scenario {
					case "claim-replaced", "projection-replaced":
						path := f.claimPath
						if scenario == "projection-replaced" {
							path = f.bindingPath
						}
						data, err := os.ReadFile(path)
						if err != nil {
							t.Fatal(err)
						}
						if err := os.Rename(path, path+".preserved"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, data, 0600); err != nil {
							t.Fatal(err)
						}
					case "claim-content":
						if err := os.WriteFile(f.claimPath, []byte("changed"), 0600); err != nil {
							t.Fatal(err)
						}
					case "claims-directory", "run-directory":
						path := filepath.Dir(f.claimPath)
						if scenario == "run-directory" {
							path = f.runPath
						}
						if err := os.Rename(path, path+"-preserved"); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
					case "reread-unavailable":
						if err := os.Remove(f.bindingPath); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if err := scopedBindingProof(t, f, ports); err == nil {
				t.Fatal("unknown/substituted immutable selection accepted")
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairScopedProofRefusesUnavailableOrForeignAuthorityDirectory(t *testing.T) {
	f := prepareBindingScopeFixture(t)
	claims, err := openAbsoluteDirectoryNoFollow(filepath.Dir(f.claimPath), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = claims.Close() }()
	files := map[string]bool{filepath.Base(f.claimPath): true, filepath.Base(f.bindingPath): true}
	if err := proveDisjointMissingPathSubject(f.fixture.home, f.claim.EffortID, f.claim.RunID, claims, "unknown.json", files, f.options.Worktree, missingClaimScopeIO{}); err == nil {
		t.Fatal("unknown immutable subject filename accepted")
	}
	if err := proveDisjointMissingPathSubject(f.fixture.home, "unsafe!effort", f.claim.RunID, claims, filepath.Base(f.bindingPath), files, f.options.Worktree, missingClaimScopeIO{}); err == nil {
		t.Fatal("unsafe authority namespace accepted")
	}
	foreign, err := openAbsoluteDirectoryNoFollow(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = foreign.Close() }()
	if err := proveDisjointMissingPathSubject(f.fixture.home, f.claim.EffortID, f.claim.RunID, foreign, filepath.Base(f.bindingPath), files, f.options.Worktree, missingClaimScopeIO{}); err == nil {
		t.Fatal("foreign held claims authority accepted")
	}
}
