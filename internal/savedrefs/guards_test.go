package savedrefs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/remotestate"
	"github.com/sneat-dev/wb/internal/worktrees"
)

var errObservation = errors.New("observation failed")

func githubPages(bad string) apiRead {
	return func(_ context.Context, _ string, args ...string) ([]byte, error) {
		if args[1] != "--hostname" || args[2] != "github.com" {
			return nil, errObservation
		}
		switch {
		case strings.Contains(args[3], "/branches?"):
			switch bad {
			case "branches":
				return nil, errObservation
			case "empty":
				return []byte("[]"), nil
			case "partial":
				return []byte("[{}]"), nil
			}
			return []byte(`[{"name":"main","protected":true,"commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}]
[{"name":"topic","protected":false,"commit":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}]`), nil
		case strings.Contains(args[3], "/pulls?"):
			switch bad {
			case "pulls":
				return nil, errObservation
			case "broken":
				return []byte("[]["), nil
			case "null":
				return []byte("null"), nil
			case "missing":
				return []byte("[{}]"), nil
			}
			return []byte(`[]
[{"head":{"ref":"head"},"base":{"ref":"base"}}]`), nil
		case bad == "meta":
			return nil, errObservation
		default:
			return []byte(`{"full_name":"acme/app","default_branch":"main","fork":false}`), nil
		}
	}
}

func TestRemoteEvidence(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"meta", "branches", "empty", "partial", "pulls", "broken", "null", "missing"} {
		if _, err := discover(t.Context(), source, githubPages(bad)); err == nil {
			t.Fatal(bad)
		}
	}
	e, err := discover(t.Context(), source, githubPages(""))
	must(t, err)
	if e.holds["head"] == "" || e.holds["base"] == "" || e.holds["main"] == "" {
		t.Fatal(e)
	}
	now := time.Now()
	snapshot := remotestate.Snapshot{Machine: "peer", PublishedAt: now, Worktrees: []remotestate.WorktreeState{{Task: "stack", Repository: source, Branch: "lane", Base: "seed"}}}
	status := remotestate.StatusSnapshot{Machines: []remotestate.Entry{{Snapshot: snapshot}}, Claims: []remotestate.ClaimEntry{{Claim: remotestate.Claim{Machine: "other", Task: "held"}}}}
	must(t, e.peers(status, source, now))
	if e.holds["lane"] == "" || e.holds["seed"] == "" || e.tasks["held"] == "" {
		t.Fatal(e)
	}
	if e.peers(remotestate.StatusSnapshot{}, source, now) == nil || e.peers(status, source, now.Add(time.Hour)) == nil {
		t.Fatal("unobserved or stale peers")
	}
	status.Claims[0].Error = "unknown"
	if e.peers(status, source, now) == nil {
		t.Fatal("unreadable claim")
	}
	snapshot.Worktrees[0].Base = ""
	if e.peers(status, source, now) == nil {
		t.Fatal("missing peer base")
	}
}

type peerStore struct {
	remotestate.Provider
	enabled bool
	err     error
}

func (p peerStore) SupportsClaims() bool { return p.enabled }
func (p peerStore) Status(context.Context) (remotestate.StatusSnapshot, error) {
	return remotestate.StatusSnapshot{Machines: []remotestate.Entry{{Snapshot: remotestate.Snapshot{Machine: "peer", PublishedAt: time.Now()}}}}, p.err
}

func TestGuardBoundaries(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	tree := filepath.Join(root, "linked")
	write(t, filepath.Join(tree, ".wb", "local", "manifest.yaml"), map[string]any{"version": 1, "effort_id": "task", "effort_kind": "task", "repository": source, "branch": "linked", "base": "seed", "provenance": "created"})
	for _, bad := range []string{"", "meta", "claims", "remote", "for-each-ref", "worktree", "manifest", "load", "unsupported", "status"} {
		ctx := githubobserver.WithReader(t.Context(), githubobserver.Reader{Read: githubPages(bad)})
		g := func(_, _ string, args ...string) (string, error) {
			if args[0] == bad {
				return "", errObservation
			}
			switch args[0] {
			case "remote":
				return github(source), nil
			case "for-each-ref":
				return "refs/heads/my refs/remotes/origin/upstream", nil
			default:
				path := tree
				if bad == "manifest" {
					path += "missing"
				}
				return "worktree " + path + "\x00branch refs/heads/linked\x00", nil
			}
		}
		active := func(string, string) ([]worktrees.ActiveClaimSummary, error) {
			if bad == "claims" {
				return nil, errObservation
			}
			return []worktrees.ActiveClaimSummary{{Repository: source, Task: "task", Branch: "claim", Base: "parent"}}, nil
		}
		load := func(string) (remotestate.Config, remotestate.Provider, error) {
			if bad == "load" {
				return remotestate.Config{}, nil, providerError(2, "load")
			}
			p := peerStore{enabled: bad != "unsupported"}
			if bad == "status" {
				p.err = errObservation
			}
			return remotestate.Config{}, p, nil
		}
		e, err := readEvidence(ctx, root, source, g, load, active)
		if (err == nil) != (bad == "") {
			t.Fatal(bad, err)
		}
		if bad == "" {
			for _, branch := range []string{"my", "upstream", "linked", "seed", "claim", "parent"} {
				if e.holds[branch] == "" {
					t.Fatal(e)
				}
			}
		}
	}
}

func TestLocalEvidenceUsesCanonicalCloneAndRefusesInvalidCoordinate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	canonical := filepath.Join(root, "github.com", source)
	must(t, os.MkdirAll(filepath.Join(canonical, ".git"), 0700))
	e := evidence{holds: map[string]string{}, tasks: map[string]string{}}
	calls := 0
	git := func(dir, _ string, args ...string) (string, error) {
		calls++
		if dir != canonical {
			t.Fatalf("git directory %q, want %q", dir, canonical)
		}
		switch args[0] {
		case "remote":
			return github(source), nil
		case "worktree":
			return "worktree " + canonical + "\x00branch refs/heads/main\x00", nil
		default:
			return "", nil
		}
	}
	must(t, e.local(root, source, git, nil))
	if calls != 4 || e.holds["main"] != "linked checkout" {
		t.Fatalf("missing canonical evidence: calls=%d holds=%v", calls, e.holds)
	}
	if err := e.local(root, "../escape", git, nil); err == nil || calls != 4 {
		t.Fatalf("invalid repository reached git: calls=%d err=%v", calls, err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func write(t *testing.T, path string, v any) {
	t.Helper()
	data, err := json.Marshal(v)
	must(t, err)
	must(t, os.MkdirAll(filepath.Dir(path), 0700))
	must(t, os.WriteFile(path, data, 0600))
}

func TestTransportDiagnosticsRedactUntrustedText(t *testing.T) {
	t.Parallel()
	if got := gitFailure("fatal: Authentication failed for https://user:secret@example.com"); got != "authentication failed" {
		t.Fatal(got)
	}
	if strings.Contains(gitFailure("secret"), "secret") {
		t.Fatal("untrusted stderr")
	}
}

const source = "acme/app"
