package agentdiscover

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverIsOptInByDefaultAndHandlesEmptyInputs(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	wtPath := filepath.Join(home, "worktrees", "task-a")
	writeFile(t, filepath.Join(home, ".claude", "sessions", "100.json"), `{"pid":100,"cwd":"`+wtPath+`"}`)

	disabled := Discover(Options{
		Enabled:   false,
		HomeDir:   home,
		Worktrees: []WorktreeRef{{ID: "wt-1", Repository: "sneat-dev/wb", Task: "task-a", Path: wtPath}},
	})
	if disabled.Enabled || len(disabled.Sessions) != 0 {
		t.Fatalf("disabled discovery returned %+v", disabled)
	}

	noWorktreePaths := Discover(Options{
		Enabled:   true,
		HomeDir:   home,
		Worktrees: []WorktreeRef{{ID: "wt-empty", Path: "  "}},
	})
	if !noWorktreePaths.Enabled || len(noWorktreePaths.Sessions) != 0 {
		t.Fatalf("empty worktrees returned %+v", noWorktreePaths)
	}
}

func TestDiscoverCorrelatesDailyDriversWithInferredProvenanceAndZeroSecretLeakage(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	wtWB := filepath.Join(home, "worktrees", "effort-004b")
	wtWBOther := filepath.Join(home, "worktrees", "effort-004b-other")
	wtDesk := filepath.Join(home, "worktrees", "effort-006")

	// Seed Claude Code metadata with sensitive extra fields AND sibling transcript.jsonl.
	writeFile(t, filepath.Join(home, ".claude", "sessions", "101.json"), `{
		"pid": 101,
		"cwd": "`+filepath.Join(wtWB, "internal", "agents")+`",
		"sessionId": "claude-sess-1",
		"model": "claude-sonnet-4-6",
		"startedAt": "2026-12-06T19:00:00Z",
		"prompt": "PRIVATE PROMPT BODY DO NOT LEAK",
		"env": {"ANTHROPIC_API_KEY": "sk-ant-secret-999"}
	}`)
	writeFile(t, filepath.Join(home, ".claude", "sessions", "transcript.jsonl"), `{"role":"user","content":"TOP SECRET TRANSCRIPT sk-ant-secret-999"}`)
	// Duplicate metadata file for same session must deduplicate.
	writeFile(t, filepath.Join(home, ".claude", "sessions", "101-dup.json"), `{"pid":101,"cwd":"`+wtWB+`","sessionId":"claude-sess-1"}`)

	// Seed Codex metadata (one live, one already registered, one dead, one outside worktrees, one path-prefix collision).
	writeFile(t, filepath.Join(home, ".codex", "sessions", "meta", "201.json"), `{"pid":201,"cwd":"`+wtDesk+`","session_id":"codex-sess-1","model":"gpt-5.4","started_at":"2026-12-06T19:01:00Z"}`)
	writeFile(t, filepath.Join(home, ".codex", "sessions", "meta", "202.json"), `{"pid":202,"cwd":"`+wtDesk+`","session_id":"registered-pid"}`)
	writeFile(t, filepath.Join(home, ".codex", "sessions", "meta", "203.json"), `{"pid":203,"cwd":"`+wtDesk+`","session_id":"dead-pid"}`)
	writeFile(t, filepath.Join(home, ".codex", "sessions", "meta", "204.json"), `{"pid":204,"cwd":"`+wtWBOther+`","session_id":"prefix-collision"}`)
	writeFile(t, filepath.Join(home, ".codex", "sessions", "meta", "205.json"), `{"pid":0,"cwd":"`+wtDesk+`"}`)
	writeFile(t, filepath.Join(home, ".codex", "sessions", "meta", "206.json"), `{"pid":206,"cwd":""}`)
	writeFile(t, filepath.Join(home, ".codex", "sessions", "meta", "bad.json"), `{not-json`)
	if err := os.MkdirAll(filepath.Join(home, ".codex", "sessions", "meta", "subdir.json"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Seed Antigravity metadata with long session ID to verify bounded token sanitization.
	longID := strings.Repeat("a", 100)
	writeFile(t, filepath.Join(home, ".gemini", "antigravity", "sessions", "301.json"), `{"pid":301,"cwd":"`+wtWB+`","session_id":"`+longID+`","model":"gemini-4-neon-high"}`)
	writeFile(t, filepath.Join(home, ".gemini", "antigravity", "sessions", "302.json"), `{"pid":302,"cwd":"`+wtWB+`","session_id":"agy-2","model":"gemini-4-neon-high"}`)
	// Unreadable symlink to cover open error path cleanly.
	_ = os.Symlink(filepath.Join(home, "does-not-exist"), filepath.Join(home, ".gemini", "antigravity", "sessions", "broken.json"))

	res := Discover(Options{
		Enabled: true,
		HomeDir: home,
		Worktrees: []WorktreeRef{
			{ID: "wt-wb", Repository: "sneat-dev/wb", Task: "effort-004b", Path: wtWB},
			{ID: "wt-desk", Repository: "sneat-co/desk", Task: "effort-006", Path: wtDesk},
		},
		RegisteredPIDs: map[int]bool{202: true},
		IsPIDAlive:     func(pid int) bool { return pid != 203 },
	})

	if !res.Enabled || res.Truncated {
		t.Fatalf("unexpected header: %+v", res)
	}
	if len(res.Sessions) != 4 {
		t.Fatalf("got %d sessions, want 4: %+v", len(res.Sessions), res.Sessions)
	}

	// Sorted deterministically by Runtime, WorktreeID, PID.
	if res.Sessions[0].Runtime != RuntimeAntigravity || res.Sessions[0].PID != 301 || len(res.Sessions[0].SessionID) != 64 {
		t.Fatalf("session[0] = %+v", res.Sessions[0])
	}
	if res.Sessions[1].Runtime != RuntimeAntigravity || res.Sessions[1].PID != 302 {
		t.Fatalf("session[1] = %+v", res.Sessions[1])
	}
	if res.Sessions[2].Runtime != RuntimeClaudeCode || res.Sessions[2].WorktreeID != "wt-wb" || res.Sessions[2].SessionID != "claude-sess-1" {
		t.Fatalf("session[2] = %+v", res.Sessions[2])
	}
	if res.Sessions[3].Runtime != RuntimeCodex || res.Sessions[3].WorktreeID != "wt-desk" || res.Sessions[3].PID != 201 {
		t.Fatalf("session[3] = %+v", res.Sessions[3])
	}
	for _, s := range res.Sessions {
		if s.Provenance != ProvenanceDiscoveredInferred {
			t.Fatalf("session provenance = %q, want %q", s.Provenance, ProvenanceDiscoveredInferred)
		}
	}

	// Negative privacy check: serialized result contains zero secrets, prompts, or raw host paths.
	rawJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(rawJSON)
	for _, forbidden := range []string{"sk-ant-secret-999", "PRIVATE PROMPT BODY", "TOP SECRET TRANSCRIPT", wtWB, wtDesk, home} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("privacy leak: %q appeared in serialized discovery output: %s", forbidden, encoded)
		}
	}
}

func TestDiscoverEnforcesBoundsAndDeterministicSorting(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	wtA := filepath.Join(home, "w", "a")
	wtB := filepath.Join(home, "w", "b")

	// Oversized file must be rejected cleanly.
	writeFile(t, filepath.Join(home, ".claude", "sessions", "01-big.json"), `{"pid":1,"cwd":"`+wtA+`","pad":"`+strings.Repeat("x", 512)+`"}`)
	writeFile(t, filepath.Join(home, ".claude", "sessions", "02-ok.json"), `{"pid":2,"cwd":"`+wtB+`"}`)
	writeFile(t, filepath.Join(home, ".claude", "sessions", "03-ok.json"), `{"pid":3,"cwd":"`+wtA+`"}`)
	writeFile(t, filepath.Join(home, ".claude", "sessions", "04-extra.json"), `{"pid":4,"cwd":"`+wtA+`"}`)

	// File cap triggers Truncated.
	cappedFiles := Discover(Options{
		Enabled:            true,
		HomeDir:            home,
		Worktrees:          []WorktreeRef{{ID: "wt-b", Path: wtB}, {ID: "wt-a", Path: wtA}},
		MaxFilesPerRuntime: 3,
		MaxMetadataBytes:   256,
	})
	if !cappedFiles.Truncated || len(cappedFiles.Sessions) != 2 {
		t.Fatalf("cappedFiles = %+v", cappedFiles)
	}
	if cappedFiles.Sessions[0].WorktreeID != "wt-a" || cappedFiles.Sessions[1].WorktreeID != "wt-b" {
		t.Fatalf("expected deterministic WorktreeID sort, got %+v", cappedFiles.Sessions)
	}

	// Session cap triggers Truncated.
	cappedSessions := Discover(Options{
		Enabled:          true,
		HomeDir:          home,
		Worktrees:        []WorktreeRef{{ID: "wt-b", Path: wtB}, {ID: "wt-a", Path: wtA}},
		MaxSessions:      1,
		MaxMetadataBytes: 256,
	})
	if !cappedSessions.Truncated || len(cappedSessions.Sessions) != 1 {
		t.Fatalf("cappedSessions = %+v", cappedSessions)
	}

	if got := itoa(0); got != "0" {
		t.Fatalf("itoa(0) = %q", got)
	}
}
