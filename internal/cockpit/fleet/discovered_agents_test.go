package fleet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/agentdiscover"
	"github.com/sneat-dev/wb/internal/discover"
)

func TestDiscoveredAgentsDisabledByDefaultAndOwnerGated(t *testing.T) {
	t.Parallel()
	snap := New(Options{Machine: "mac"})
	res := snap.DiscoveredAgents()
	if res.Enabled || len(res.Sessions) != 0 {
		t.Fatalf("expected disabled empty result, got %+v", res)
	}

	// Owner route rejects anonymous callers and answers 200 for an owner session.
	f := newReadmeFixture(t, func(*fakeRepo) {})
	anonResp := f.server.get(DiscoveredAgentsPath, nil)
	if anonResp.Code != http.StatusUnauthorized && anonResp.Code != http.StatusForbidden {
		t.Fatalf("anonymous status = %d, want 401/403", anonResp.Code)
	}
	ownerResp := f.server.get(DiscoveredAgentsPath, f.cookie)
	if ownerResp.Code != http.StatusOK {
		t.Fatalf("owner status = %d, want 200; body=%s", ownerResp.Code, ownerResp.Body.String())
	}
	var got agentdiscover.Result
	if err := json.Unmarshal(ownerResp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Enabled || len(got.Sessions) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestDiscoveredAgentsCorrelatesWorktreesDeduplicatesRegisteredAndRedactsSecrets(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	wtPath := filepath.Join(home, "worktrees", "effort-004b")
	if err := os.MkdirAll(filepath.Join(home, ".claude", "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Live unregistered session with extra secret fields that must never leak.
	if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", "live.json"), []byte(`{
		"pid": 410,
		"cwd": "`+wtPath+`",
		"sessionId": "cc-410",
		"model": "claude-sonnet-4-6",
		"prompt": "SECRET PROMPT DO NOT LEAK",
		"env": {"ANTHROPIC_API_KEY": "sk-secret-410"}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Already registered PID (must be deduplicated).
	if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", "reg.json"), []byte(`{"pid":411,"cwd":"`+wtPath+`","sessionId":"cc-411"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Dead PID (must be filtered by DiscoverIsPIDAlive).
	if err := os.WriteFile(filepath.Join(home, ".claude", "sessions", "dead.json"), []byte(`{"pid":412,"cwd":"`+wtPath+`","sessionId":"cc-412"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	snap := New(Options{
		Machine:             "mac",
		DiscoverLocalAgents: true,
		DiscoverHomeDir:     home,
		DiscoverIsPIDAlive:  func(pid int) bool { return pid != 412 },
	})
	repo := discover.Repo{Host: "github.com", Org: "sneat-dev", Name: "wb", Path: filepath.Join(home, "wb")}
	snap.mu.Lock()
	snap.repos[localRepositoryID("mac", repo)] = &repoState{
		repo: repo,
		recorded: []recordedWorktree{
			{
				linked: LinkedWorktree{Path: wtPath, Branch: "effort-004b"},
				record: WorktreeRecord{Task: "effort-004b", Branch: "effort-004b"},
			},
		},
	}
	snap.agents = []agentRecord{{pid: 411}}
	snap.mu.Unlock()

	rec := httptest.NewRecorder()
	snap.serveDiscoveredAgents(rec, httptest.NewRequest(http.MethodGet, DiscoveredAgentsPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	for _, forbidden := range []string{"SECRET PROMPT", "sk-secret-410", wtPath, home} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("privacy leak %q in response: %s", forbidden, body)
		}
	}
	var got agentdiscover.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Enabled || len(got.Sessions) != 1 {
		t.Fatalf("got %+v", got)
	}
	s := got.Sessions[0]
	if s.Runtime != agentdiscover.RuntimeClaudeCode || s.Provenance != agentdiscover.ProvenanceDiscoveredInferred || s.PID != 410 || s.Repository != "sneat-dev/wb" || s.Task != "effort-004b" {
		t.Fatalf("unexpected session: %+v", s)
	}
}

//nolint:paralleltest // calls t.Setenv to exercise the os.UserHomeDir fallback.
func TestDiscoveredAgentsResolvesDefaultUserHomeDir(t *testing.T) {
	emptyHome := t.TempDir()
	t.Setenv("HOME", emptyHome)
	snap := New(Options{
		Machine:             "mac",
		DiscoverLocalAgents: true,
	})
	res := snap.DiscoveredAgents()
	if !res.Enabled || len(res.Sessions) != 0 {
		t.Fatalf("default home fallback = %+v", res)
	}

	t.Setenv("HOME", "")
	resErr := snap.DiscoveredAgents()
	if !resErr.Enabled || len(resErr.Sessions) != 0 {
		t.Fatalf("unset HOME fallback = %+v", resErr)
	}
}
