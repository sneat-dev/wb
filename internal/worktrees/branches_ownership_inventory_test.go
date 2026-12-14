package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

type ownershipInventoryObservation struct {
	runner.Runner
	mu    sync.Mutex
	calls []string
}

func (r *ownershipInventoryObservation) RunOpts(ctx context.Context, dir string, options runner.RunOptions, name string, args ...string) (runner.Result, error) {
	if name == "git" {
		r.mu.Lock()
		r.calls = append(r.calls, strings.Join(args, " "))
		r.mu.Unlock()
	}
	return r.Runner.RunOpts(ctx, dir, options, name, args...)
}

//nolint:paralleltest // t.Setenv isolates GIT_TRACE2_EVENT and GIT_TERMINAL_PROMPT.
func TestOwnershipInventorySkipsEmptyCanonicalStores(t *testing.T) {
	fixture := newGitFixture(t)
	t.Setenv("GIT_TRACE2_EVENT", filepath.Join(t.TempDir(), "git-trace.json"))
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	if err := os.Mkdir(filepath.Join(fixture.canonical, ".worktrees"), 0o700); err != nil {
		t.Fatal(err)
	}
	observation := &ownershipInventoryObservation{Runner: runner.New()}
	index, diagnostic := branchInUseIndex(withGitRunner(context.Background(), observation), fixture.projectsRoot, "acme/app")
	if len(index) != 0 || diagnostic != "" {
		t.Fatalf("empty inventory: %v %q", index, diagnostic)
	}
	if len(observation.calls) != 0 {
		t.Fatalf("empty stores invoked Git: %v", observation.calls)
	}
}

//nolint:paralleltest // t.Setenv redirects GIT_COMMON_DIR.
func TestCanonicalEmptyRegistryRequiresOrdinaryUnredirectedGitDirectory(t *testing.T) {
	root := t.TempDir()
	canonical := filepath.Join(root, "repo")
	gitDir := filepath.Join(canonical, ".git")
	if err := os.MkdirAll(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !canonicalRegistryDefinitelyEmpty(canonical) {
		t.Fatal("ordinary absent registry was not empty")
	}
	t.Setenv("GIT_COMMON_DIR", filepath.Join(root, "other"))
	if canonicalRegistryDefinitelyEmpty(canonical) {
		t.Fatal("environment redirect bypassed Git")
	}
	t.Setenv("GIT_COMMON_DIR", "")
	// Even an empty redirect variable conservatively retains Git's query.
	if canonicalRegistryDefinitelyEmpty(canonical) {
		t.Fatal("configured Git environment bypassed Git")
	}
}

func TestCanonicalRegistryUnusualLayoutsRetainGitQuery(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing-git", "git-file", "git-symlink", "commondir", "registry-file", "registry-symlink", "registry-entry", "empty-registry"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			canonical := t.TempDir()
			gitDir := filepath.Join(canonical, ".git")
			if name == "missing-git" {
				if canonicalRegistryDefinitelyEmpty(canonical) {
					t.Fatal("missing Git accepted")
				}
				return
			}
			switch name {
			case "git-file":
				if err := os.WriteFile(gitDir, []byte("gitdir: elsewhere"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "git-symlink":
				if err := os.Symlink(t.TempDir(), gitDir); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.Mkdir(gitDir, 0o700); err != nil {
					t.Fatal(err)
				}
				registry := filepath.Join(gitDir, "worktrees")
				switch name {
				case "commondir":
					if err := os.WriteFile(filepath.Join(gitDir, "commondir"), []byte("../other"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "registry-file":
					if err := os.WriteFile(registry, nil, 0o600); err != nil {
						t.Fatal(err)
					}
				case "registry-symlink":
					if err := os.Symlink(t.TempDir(), registry); err != nil {
						t.Fatal(err)
					}
				default:
					if err := os.Mkdir(registry, 0o700); err != nil {
						t.Fatal(err)
					}
					if name == "registry-entry" {
						if err := os.WriteFile(filepath.Join(registry, "registered"), nil, 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			if got := canonicalRegistryDefinitelyEmpty(canonical); got != (name == "empty-registry") {
				t.Fatalf("empty=%v", got)
			}
		})
	}
}

//nolint:paralleltest // t.Setenv isolates HOME and XDG_CONFIG_HOME.
func TestGenericInventoryRetainsMalformedEmptyRepositoryDiagnostics(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	canonical := filepath.Join(root, "projects", "acme", "broken")
	for _, path := range []string{filepath.Join(canonical, ".git"), filepath.Join(canonical, ".worktrees")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outcome, err := ListWithDiagnostics(context.Background(), ListOptions{ProjectsRoot: filepath.Join(root, "projects")})
	if err != nil {
		t.Fatal(err)
	}
	var localIdentity, registry bool
	for _, diagnostic := range outcome.Diagnostics {
		localIdentity = localIdentity || strings.Contains(diagnostic.Message, "verify canonical local Git identity")
		registry = registry || strings.Contains(diagnostic.Message, "read canonical Git worktree registry")
	}
	if !localIdentity || !registry {
		t.Fatalf("malformed repository diagnostics lost: %+v", outcome.Diagnostics)
	}
}
