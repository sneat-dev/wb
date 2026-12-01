//go:build e2e

package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreesecure"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func missingRegistrationFixture(t *testing.T) (*gitFixture, RepairMissingRegistrationOptions, string) {
	t.Helper()
	fixture := newGitFixture(t)
	path := fixture.externalWorktree(t, "feature/missing-selected")
	gitTest(t, path, "checkout", "--detach")
	admin := gitTestOutput(t, path, "rev-parse", "--absolute-git-dir")
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	return fixture, RepairMissingRegistrationOptions{ProjectsRoot: fixture.projectsRoot, Repository: fixture.canonical, Worktree: path}, admin
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationQuarantinesOnlyExactSelectedMetadata(t *testing.T) {
	fixture, options, admin := missingRegistrationFixture(t)
	other := fixture.externalWorktree(t, "feature/missing-unrelated")
	gitTest(t, other, "checkout", "--detach")
	otherAdmin := gitTestOutput(t, other, "rev-parse", "--absolute-git-dir")
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	live := fixture.externalWorktree(t, "feature/live-unrelated")
	before := gitTestOutput(t, fixture.canonical, "worktree", "list", "--porcelain")
	refs := gitTestOutput(t, fixture.canonical, "show-ref")
	head := gitTestOutput(t, fixture.canonical, "rev-parse", "HEAD")
	original, err := os.ReadFile(filepath.Join(admin, "index"))
	if err != nil {
		t.Fatal(err)
	}
	plan, err := RepairMissingRegistration(t.Context(), options)
	if err != nil || plan.Applied || plan.Head != head || plan.TargetHead != head {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	if after := gitTestOutput(t, fixture.canonical, "worktree", "list", "--porcelain"); after != before {
		t.Fatalf("dry run changed registrations: %s", after)
	}
	if _, err := os.Stat(filepath.Join(fixture.canonical, ".git", "wb-missing-registration-recovery")); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote recovery metadata: %v", err)
	}
	options.Apply = true
	applied, err := RepairMissingRegistration(t.Context(), options)
	if err != nil || !applied.Applied {
		t.Fatalf("apply: %+v %v", applied, err)
	}
	if _, err := os.Stat(admin); !os.IsNotExist(err) {
		t.Fatalf("selected registration remains: %v", err)
	}
	if _, err := os.Stat(otherAdmin); err != nil {
		t.Fatalf("unrelated missing registration changed: %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Fatalf("live checkout changed: %v", err)
	}
	if _, err := os.Lstat(options.Worktree); !os.IsNotExist(err) {
		t.Fatalf("missing checkout recreated: %v", err)
	}
	if after := gitTestOutput(t, fixture.canonical, "show-ref"); after != refs {
		t.Fatalf("refs changed: %s", after)
	}
	recovered, err := os.ReadFile(filepath.Join(applied.Archive, "index"))
	if err != nil || !reflect.DeepEqual(recovered, original) {
		t.Fatalf("original index not preserved: %v", err)
	}
	for _, name := range []string{"before.json", "applied.json", "HEAD", "index"} {
		info, err := os.Stat(filepath.Join(filepath.Dir(applied.Archive), name))
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("private recovery %s: %v %v", name, info, err)
		}
	}
	var receipt MissingRegistrationRepair
	content, err := os.ReadFile(filepath.Join(filepath.Dir(applied.Archive), "applied.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(content, &receipt); err != nil || !receipt.Applied || receipt.Head != head || receipt.Archive != applied.Archive {
		t.Fatalf("receipt %+v %v", receipt, err)
	}
	after := gitTestOutput(t, fixture.canonical, "worktree", "list", "--porcelain")
	if strings.Contains(after, options.Worktree+"\n") || !strings.Contains(after, other+"\n") || !strings.Contains(after, live+"\n") {
		t.Fatalf("incorrect exact selection: %s", after)
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationPreservesSourceInventoryGuard(t *testing.T) {
	fixture, options, _ := missingRegistrationFixture(t)
	producer := fixture.externalWorktree(t, "feature/producer")
	if _, err := Adopt(t.Context(), AdoptOptions{ProjectsRoot: fixture.projectsRoot, Path: producer, Apply: true}); err != nil {
		t.Fatal(err)
	}
	source := SourceListOptions{ProjectsRoot: fixture.projectsRoot, Repository: "acme/app", Branch: "feature/producer", HeadSHA: gitTestOutput(t, producer, "rev-parse", "HEAD")}
	before, err := ListSourceWithDiagnostics(t.Context(), source)
	if err == nil && len(before.Diagnostics) == 0 {
		t.Fatal("ordinary source guard did not refuse missing producer")
	}
	options.Apply = true
	if _, err := RepairMissingRegistration(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	after, err := ListSourceWithDiagnostics(t.Context(), source)
	if err != nil || len(after.Diagnostics) != 0 || len(after.Results) != 1 || after.Results[0].WorktreeDir != producer {
		t.Fatalf("ordinary source inventory remains blocked: %+v %v", after, err)
	}
}

//nolint:paralleltest // Native Git fixtures isolate process-wide HOME/config.
func TestE2ERepairMissingRegistrationRefusesUnsafeEvidence(t *testing.T) {
	for _, scenario := range []string{"present", "symlink", "parent-alias", "locked", "index-lock", "private-ref", "unknown-file", "dirty-index", "intent-to-add", "unmerged", "fetch-unavailable", "missing-index", "bad-common", "bad-pointer", "active-claim", "malformed-claims", "reappeared", "metadata-replaced", "admin-moved", "target-moved"} {
		//nolint:paralleltest // Each native Git case mutates process-wide HOME/config or the immutable-write seam.
		t.Run(scenario, func(t *testing.T) {
			fixture, options, admin := missingRegistrationFixture(t)
			options.Apply = true
			write := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "present":
				if err := os.Mkdir(options.Worktree, 0700); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(fixture.canonical, options.Worktree); err != nil {
					t.Fatal(err)
				}
			case "parent-alias":
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(filepath.Dir(options.Worktree), alias); err != nil {
					t.Fatal(err)
				}
				options.Worktree = filepath.Join(alias, filepath.Base(options.Worktree))
			case "locked", "index-lock", "unknown-file":
				name := map[string]string{"locked": "locked", "index-lock": "index.lock", "unknown-file": "unknown"}[scenario]
				write(filepath.Join(admin, name), []byte("preserve"))
			case "private-ref":
				if err := os.MkdirAll(filepath.Join(admin, "refs"), 0700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(admin, "refs", "private"), []byte("preserve"))
			case "dirty-index":
				gitTest(t, fixture.canonical, "--git-dir="+admin, "--work-tree="+fixture.canonical, "update-index", "--force-remove", "README.md")
			case "intent-to-add":
				if err := os.MkdirAll(options.Worktree, 0700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(options.Worktree, "newfile"), []byte("uncommitted"))
				gitTest(t, fixture.canonical, "--git-dir="+admin, "--work-tree="+options.Worktree, "add", "-N", "newfile")
				if err := os.RemoveAll(options.Worktree); err != nil {
					t.Fatal(err)
				}
			case "unmerged":
				gitTest(t, fixture.canonical, "--git-dir="+admin, "commit", "--allow-empty", "-m", "unmerged detached work")
				if err := os.Remove(filepath.Join(admin, "COMMIT_EDITMSG")); err != nil {
					t.Fatal(err)
				}
			case "fetch-unavailable":
				gitTest(t, fixture.canonical, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "absent.git"))
			case "missing-index":
				if err := os.Remove(filepath.Join(admin, "index")); err != nil {
					t.Fatal(err)
				}
			case "bad-common":
				write(filepath.Join(admin, "commondir"), []byte("../elsewhere\n"))
			case "bad-pointer":
				write(filepath.Join(admin, "gitdir"), []byte(filepath.Join(t.TempDir(), "elsewhere", ".git")+"\n"))
			case "active-claim", "malformed-claims":
				path := fixture.externalWorktree(t, "feature/claimed")
				if _, err := Adopt(t.Context(), AdoptOptions{ProjectsRoot: fixture.projectsRoot, Path: path, Apply: true}); err != nil {
					t.Fatal(err)
				}
				claim, _, _, err := activeWorkLogClaimReadOnly(fixture.home, path)
				if err != nil {
					t.Fatal(err)
				}
				claimPath := filepath.Join(fixture.home, "worklogs", claim.EffortID, "runs", claim.RunID, "claims", claim.ClaimID+".json")
				claim.Worktree = options.Worktree
				content, err := json.Marshal(claim)
				if err != nil {
					t.Fatal(err)
				}
				if scenario == "malformed-claims" {
					content = []byte("{")
				}
				write(claimPath, content)
			case "reappeared":
				options.beforeRecheck = func() {
					if err := os.Mkdir(options.Worktree, 0700); err != nil {
						t.Fatal(err)
					}
				}
			case "metadata-replaced":
				options.beforeRecheck = func() {
					p := filepath.Join(admin, "HEAD")
					content, err := os.ReadFile(p)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(p, p+".old"); err != nil {
						t.Fatal(err)
					}
					write(p, content)
				}
			case "admin-moved":
				options.beforeRecheck = func() {
					if err := os.Rename(admin, admin+"-retained"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(admin, 0700); err != nil {
						t.Fatal(err)
					}
				}
			case "target-moved":
				options.beforeRecheck = func() { gitTest(t, fixture.canonical, "update-ref", "-d", "refs/remotes/origin/main") }
			}
			if result, err := RepairMissingRegistration(t.Context(), options); err == nil || result.Applied {
				t.Fatalf("unsafe %s accepted: %+v %v", scenario, result, err)
			}
			if _, err := os.Lstat(admin); err != nil {
				t.Fatalf("registration removed on refusal: %v", err)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture and immutable filewrite hook use process-wide state.
func TestE2ERepairMissingRegistrationRefusesUnavailableNativeBoundaries(t *testing.T) {
	for _, scenario := range []string{"relative-repository", "unknown-repository", "repository-lock", "unregistered", "bad-registry", "registry-unavailable", "registry-not-detached", "unknown-admin-name", "unreadable-admin", "unreadable-pointer", "ambiguous-pointer", "pointer-moved", "head-moved", "target-unavailable", "index-entries-unavailable", "tree-unavailable", "archive-unavailable", "archive-write-fails", "metadata-copy-fails", "archive-moved", "archive-collision", "parent-moved", "common-moved"} {
		//nolint:paralleltest // Each native Git case mutates process-wide HOME/config or the immutable-write seam.
		t.Run(scenario, func(t *testing.T) {
			fixture, options, admin := missingRegistrationFixture(t)
			options.Apply = true
			write := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			initialRegistry := true
			switch scenario {
			case "relative-repository":
				options.Repository = "relative"
			case "unknown-repository":
				options.Repository = filepath.Join(t.TempDir(), "absent")
			case "repository-lock":
				if err := os.Mkdir(filepath.Join(fixture.canonical, ".git", repositoryRegistrationLockName), 0700); err != nil {
					t.Fatal(err)
				}
			case "unregistered":
				options.Worktree = filepath.Join(filepath.Dir(options.Worktree), "not-registered")
			case "unknown-admin-name":
				if err := os.Mkdir(filepath.Join(filepath.Dir(admin), "unsafe name"), 0700); err != nil {
					t.Fatal(err)
				}
			case "unreadable-admin":
				write(filepath.Join(filepath.Dir(admin), "bad"), nil)
			case "unreadable-pointer":
				if err := os.Mkdir(filepath.Join(filepath.Dir(admin), "bad"), 0700); err != nil {
					t.Fatal(err)
				}
			case "ambiguous-pointer":
				p := filepath.Join(filepath.Dir(admin), "duplicate")
				if err := os.Mkdir(p, 0700); err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(p, "gitdir"), []byte(filepath.Join(options.Worktree, ".git")+"\n"))
			case "archive-unavailable":
				write(filepath.Join(fixture.canonical, ".git", "wb-missing-registration-recovery"), nil)
			case "archive-write-fails", "metadata-copy-fails":
				previous := writeBytesImmutableAtBeforeRename
				t.Cleanup(func() { writeBytesImmutableAtBeforeRename = previous })
				writeBytesImmutableAtBeforeRename = func(directory *os.File, name string) {
					match := name == "before.json"
					if scenario == "metadata-copy-fails" {
						match = name == "HEAD"
					}
					if match {
						writeBytesImmutableAtBeforeRename = previous
						if err := writeBytesImmutableAt(directory, name, []byte("competing evidence"), 0600, false); err != nil {
							t.Fatal(err)
						}
					}
				}
			case "archive-moved", "archive-collision":
				options.beforeRecheck = func() {
					root := filepath.Join(fixture.canonical, ".git", "wb-missing-registration-recovery")
					entries, err := os.ReadDir(root)
					if err != nil || len(entries) != 1 {
						t.Fatalf("archive entries %v %v", entries, err)
					}
					path := filepath.Join(root, entries[0].Name())
					if scenario == "archive-collision" {
						if err := os.Mkdir(filepath.Join(path, "registration"), 0700); err != nil {
							t.Fatal(err)
						}
					} else {
						if err := os.Rename(path, path+"-preserved"); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
					}
				}
			case "parent-moved":
				options.beforeRecheck = func() {
					p := filepath.Dir(options.Worktree)
					if err := os.Rename(p, p+"-preserved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(p, 0700); err != nil {
						t.Fatal(err)
					}
				}
			case "common-moved":
				options.beforeRecheck = func() {
					p := filepath.Join(fixture.canonical, ".git")
					if err := os.Rename(p, p+"-preserved"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(p, 0700); err != nil {
						t.Fatal(err)
					}
				}
			default:
				ctx = withCanonicalGitInterceptor(ctx, func(_ context.Context, args []string, run func() ([]byte, error)) ([]byte, error) {
					joined := strings.Join(args, " ")
					if strings.HasPrefix(joined, "worktree list") && initialRegistry {
						initialRegistry = false
						output, err := run()
						if err != nil {
							return nil, err
						}
						switch scenario {
						case "bad-registry":
							return []byte("incomplete"), nil
						case "registry-unavailable":
							return nil, errors.New("fixture registry unavailable")
						case "registry-not-detached":
							return []byte(strings.ReplaceAll(string(output), "detached\x00", "branch refs/heads/not-detached\x00")), nil
						case "pointer-moved":
							write(filepath.Join(admin, "gitdir"), []byte(filepath.Join(t.TempDir(), "other", ".git")+"\n"))
						case "head-moved":
							write(filepath.Join(admin, "HEAD"), []byte(strings.Repeat("a", 40)+"\n"))
						}
						return output, nil
					}
					if scenario == "target-unavailable" && strings.HasPrefix(joined, "rev-parse --verify") {
						return nil, errors.New("fixture target unavailable")
					}
					if scenario == "tree-unavailable" && strings.HasPrefix(joined, "ls-tree") {
						return nil, errors.New("fixture tree unavailable")
					}
					if scenario == "index-entries-unavailable" && strings.HasPrefix(joined, "rev-parse --verify") {
						write(filepath.Join(admin, "index"), []byte("corrupt index"))
					}
					return run()
				})
			}
			result, err := RepairMissingRegistration(ctx, options)
			if err == nil || result.Applied {
				t.Fatalf("unsafe boundary %s accepted: %+v %v", scenario, result, err)
			}
			check := admin
			if scenario == "common-moved" {
				check = strings.Replace(admin, "/.git/", "/.git-preserved/", 1)
			}
			if _, err := os.Stat(check); err != nil {
				t.Fatalf("selected metadata not retained on %s refusal: %v", scenario, err)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture and immutable filewrite hook use process-wide state.
func TestE2ERepairMissingRegistrationIOFailuresRetainRecoveryAuthority(t *testing.T) {
	for _, scenario := range []string{"resolve", "parent-open", "registration-open", "registration-read", "common-identity", "admin-identity", "pointer-conflict", "snapshot-recheck", "snapshot-changed", "snapshot-after-index", "changed-after-index", "archive-child", "pre-move-sync", "archive-parent-sync", "common-parent-sync", "registration-sync", "post-move-sync", "absent-unavailable", "absent-false", "moved-snapshot", "restore-unavailable", "move-partial", "final-receipt"} {
		//nolint:paralleltest // Each native Git case mutates process-wide HOME/config or the immutable-write seam.
		t.Run(scenario, func(t *testing.T) {
			_, options, admin := missingRegistrationFixture(t)
			options.Apply = true
			marker := errors.New("fixture operation unavailable")
			base := missingRegistrationIO{}.defaults()
			ports := base
			snapshots, syncs, moves, identities, children := 0, 0, 0, 0, 0
			switch scenario {
			case "resolve":
				ports.resolve = func(string) (wbhome.Resolution, error) { return wbhome.Resolution{}, marker }
			case "parent-open":
				ports.openParent = func(string, bool) (*os.File, error) { return nil, marker }
			case "registration-open":
				ports.openDirectory = func(int, string, string, string) (*os.File, error) { return nil, marker }
			case "registration-read":
				ports.readNames = func(*os.File) ([]string, error) { return nil, marker }
			case "common-identity", "admin-identity":
				ports.identity = func(fd int, name string) (worktreesecure.DirectoryIdentity, error) {
					identities++
					if identities == 1 && scenario == "common-identity" || identities == 2 && scenario == "admin-identity" {
						return worktreesecure.DirectoryIdentity{}, marker
					}
					return base.identity(fd, name)
				}
			case "pointer-conflict":
				ports.snapshot = func(f *os.File) (missingRegistrationSnapshot, error) {
					s, err := base.snapshot(f)
					s.files["gitdir"] = []byte("/another/.git\n")
					return s, err
				}
			case "snapshot-recheck", "snapshot-changed", "snapshot-after-index", "changed-after-index", "moved-snapshot", "restore-unavailable":
				ports.snapshot = func(f *os.File) (missingRegistrationSnapshot, error) {
					snapshots++
					if snapshots == 2 && scenario == "snapshot-recheck" || snapshots == 3 && scenario == "snapshot-after-index" || snapshots == 6 && (scenario == "moved-snapshot" || scenario == "restore-unavailable") {
						return missingRegistrationSnapshot{}, marker
					}
					s, err := base.snapshot(f)
					if snapshots == 2 && scenario == "snapshot-changed" || snapshots == 3 && scenario == "changed-after-index" {
						s.files["index"] = []byte("changed after observation")
					}
					return s, err
				}
				if scenario == "restore-unavailable" {
					ports.move = func(from *os.File, fromName string, to *os.File, toName string, expected *os.File, authorize func() error) (*os.File, error) {
						moves++
						if moves == 2 {
							return nil, marker
						}
						return base.move(from, fromName, to, toName, expected, authorize)
					}
				}
			case "archive-child":
				ports.privateChild = func(f *os.File, name string, create bool) (*os.File, error) {
					children++
					if children == 2 {
						return nil, marker
					}
					return base.privateChild(f, name, create)
				}
			case "pre-move-sync", "archive-parent-sync", "common-parent-sync", "registration-sync", "post-move-sync":
				ports.sync = func(f *os.File) error {
					syncs++
					fail := map[string]int{"pre-move-sync": 1, "archive-parent-sync": 2, "common-parent-sync": 3, "registration-sync": 4, "post-move-sync": 5}[scenario]
					if syncs == fail {
						return marker
					}
					return base.sync(f)
				}
			case "absent-unavailable":
				ports.absentAt = func(int, string) (bool, error) { return false, marker }
			case "absent-false":
				ports.absentAt = func(int, string) (bool, error) { return false, nil }
			case "move-partial":
				ports.move = func(from *os.File, fromName string, to *os.File, toName string, expected *os.File, authorize func() error) (*os.File, error) {
					moved, err := base.move(from, fromName, to, toName, expected, authorize)
					if err != nil {
						return moved, err
					}
					return moved, marker
				}
			case "final-receipt":
				previous := writeBytesImmutableAtBeforeRename
				t.Cleanup(func() { writeBytesImmutableAtBeforeRename = previous })
				writeBytesImmutableAtBeforeRename = func(directory *os.File, name string) {
					if name == "applied.json" {
						writeBytesImmutableAtBeforeRename = previous
						if err := writeBytesImmutableAt(directory, name, []byte("competing evidence"), 0600, false); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			options.ports = ports
			result, err := RepairMissingRegistration(t.Context(), options)
			if err == nil {
				t.Fatalf("I/O failure %s accepted: %+v", scenario, result)
			}
			retained := admin
			if scenario == "registration-sync" || scenario == "post-move-sync" || scenario == "restore-unavailable" || scenario == "move-partial" || scenario == "final-receipt" {
				retained = result.Archive
			}
			if _, err := os.Stat(filepath.Join(retained, "HEAD")); err != nil {
				t.Fatalf("recovery authority lost on %s: %v", scenario, err)
			}
			if scenario == "moved-snapshot" {
				if _, err := os.Stat(admin); err != nil {
					t.Fatalf("changed metadata was not restored: %v", err)
				}
			}
			if result.Archive != "" {
				if _, err := os.Stat(filepath.Join(filepath.Dir(result.Archive), "before.json")); err != nil && scenario != "archive-child" {
					t.Fatalf("pre-move recovery receipt absent: %v", err)
				}
			}
		})
	}
}

//nolint:paralleltest // Explicitly tests process-wide alternate Git routing refusal.
func TestE2ERepairMissingRegistrationRefusesAlternateGitRouting(t *testing.T) {
	for _, name := range []string{"GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE"} {
		//nolint:paralleltest // This case explicitly changes process-wide Git environment.
		t.Run(name, func(t *testing.T) {
			_, options, admin := missingRegistrationFixture(t)
			options.Apply = true
			t.Setenv(name, "alternate")
			if _, err := RepairMissingRegistration(t.Context(), options); err == nil {
				t.Fatal("alternate Git routing accepted")
			}
			if _, err := os.Stat(filepath.Join(admin, "index")); err != nil {
				t.Fatalf("retained index changed: %v", err)
			}
		})
	}
}

//nolint:paralleltest // Native Git fixture isolates process-wide HOME/config.
func TestE2ERepairMissingRegistrationRejectsPointerAndIndexProofRaces(t *testing.T) {
	for _, scenario := range []string{"ambiguous-pointer", "registration-moved", "index-query-unavailable", "index-query-mismatch"} {
		//nolint:paralleltest // Each native Git case mutates process-wide HOME/config or the immutable-write seam.
		t.Run(scenario, func(t *testing.T) {
			fixture, options, admin := missingRegistrationFixture(t)
			options.Apply = true
			ctx := t.Context()
			base := missingRegistrationIO{}.defaults()
			switch scenario {
			case "ambiguous-pointer":
				other := fixture.externalWorktree(t, "feature/other-pointer")
				otherAdmin := gitTestOutput(t, other, "rev-parse", "--absolute-git-dir")
				options.ports.readPointer = func(f *os.File, name string) ([]byte, error) {
					original, err := base.readPointer(f, name)
					if err != nil {
						return nil, err
					}
					if strings.TrimSpace(string(original)) != filepath.Join(options.Worktree, ".git") {
						if err := os.WriteFile(filepath.Join(otherAdmin, "gitdir"), []byte(filepath.Join(options.Worktree, ".git")+"\n"), 0600); err != nil {
							t.Fatal(err)
						}
						return base.readPointer(f, name)
					}
					return original, nil
				}
			case "registration-moved":
				calls := 0
				options.ports.snapshot = func(f *os.File) (missingRegistrationSnapshot, error) {
					s, err := base.snapshot(f)
					calls++
					if calls == 1 {
						if err := os.Rename(admin, admin+"-preserved"); err != nil {
							t.Fatal(err)
						}
						if err := os.Mkdir(admin, 0700); err != nil {
							t.Fatal(err)
						}
					}
					return s, err
				}
			case "index-query-unavailable", "index-query-mismatch":
				fake := runnertest.New(t)
				fake.Expect(func(call runnertest.Call) bool {
					return strings.Contains(strings.Join(call.Args, " "), "diff-index --cached --quiet")
				}, runner.Result{}, nil)
				result := runner.Result{}
				var failure error
				if scenario == "index-query-unavailable" {
					failure = errors.New("fixture index query unavailable")
				} else {
					result.CombinedOutput = "100644 0000000000000000000000000000000000000000 0\tunexpected\x00"
				}
				fake.Expect(func(call runnertest.Call) bool {
					return strings.Contains(strings.Join(call.Args, " "), "ls-files --stage -z")
				}, result, failure)
				ctx = withGitRunner(ctx, fake)
			}
			if result, err := RepairMissingRegistration(ctx, options); err == nil || result.Applied {
				t.Fatalf("unsafe proof accepted: %+v %v", result, err)
			}
			retained := admin
			if scenario == "registration-moved" {
				retained = admin + "-preserved"
			}
			if _, err := os.Stat(filepath.Join(retained, "index")); err != nil {
				t.Fatalf("retained index lost: %v", err)
			}
		})
	}
}
