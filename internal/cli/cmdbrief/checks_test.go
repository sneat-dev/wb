package cmdbrief

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
)

// Ruling 13: wb brief checks lists a brief's checks newest first, by file or
// by sha256, without its text.
func TestChecksListsEveryCheckOfOneBriefNewestFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, answers := range []map[string]float64{yesTo("P_goal"), yesTo("P_goal", "P_ac")} {
		h.answers["jev"], h.answers["d2"] = answers, answers
		_, _, _ = h.run("", "check", "/work/brief.md")
	}
	h.files["/other.md"] = "another brief"
	_, _, _ = h.run("", "check", "/other.md")
	stdout, _, err := h.run("", "checks", "/work/brief.md")
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if exitCode(err) != 0 || len(lines) != 3 || !strings.HasPrefix(lines[0], "TIME") || !strings.Contains(stdout, "brief-000000000000000000000002  READY") || !strings.Contains(stdout, "brief-000000000000000000000001  FIX      P_ac") || strings.Contains(stdout, "Fix the 403") {
		t.Fatalf("err = %v\n%s", err, stdout)
	}
	digest := briefcheck.NewText("", h.files["/work/brief.md"]).SHA256
	stdout, _, err = h.run("", "checks", digest, "--format", "json")
	var summaries []checkSummary
	if exitCode(err) != 0 || json.Unmarshal([]byte(stdout), &summaries) != nil || len(summaries) != 2 || summaries[0].CheckID != "brief-000000000000000000000001" || summaries[0].BriefSHA256 != digest {
		t.Fatalf("json: err = %v\n%s", err, stdout)
	}
	if stdout, _, err := h.run("never checked", "checks", "-"); exitCode(err) != 0 || !strings.Contains(stdout, "has no recorded check") {
		t.Fatalf("never checked: err = %v\n%s", err, stdout)
	}
}

// Ruling 13 and 14: a missing brief is usage; an unreadable store exits 1.
func TestChecksSeparatesUsageFromAnUnreadableStore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, _, err := h.run("", "checks", "/absent.md"); exitCode(err) != shared.ExitUsage {
		t.Fatalf("missing brief: err = %v", err)
	}
	if _, _, err := h.run("", "checks", "/work/brief.md", "--config", "/bad.yaml"); exitCode(err) != shared.ExitUsage {
		t.Fatalf("bad config: err = %v", err)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.store = blocker
	if _, _, err := h.run("", "checks", "/work/brief.md"); exitCode(err) != shared.ExitFindings {
		t.Fatalf("unreadable store: err = %v", err)
	}
}

// Ruling 14: failing to resolve or read the store is operational, exit 1,
// for every verb.
func TestStoreFailuresExitOneForEveryVerb(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"check", "/work/brief.md"},
		{"stats"},
		{"show", "brief-x"},
		{"label", "brief-x", "P_goal", "yes"},
		{"checks", "/work/brief.md"},
	} {
		h := newHarness(t)
		h.deps.LoadConfig, h.deps.StoreDir = noStoreConfig(h), failingStoreDir
		if _, _, err := h.run("", args...); exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "resolve the brief store: no home") {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
	h := newHarness(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.store = blocker
	if _, _, err := h.run("", "label", "brief-x", "P_goal", "yes"); exitCode(err) != shared.ExitFindings {
		t.Fatalf("label on an unreadable store: err = %v", err)
	}
}

// Astra: an automatically discovered original prompt is bounded like an
// explicit one.
func TestCheckRefusesAnOversizedRecordedOriginalPrompt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.prompts["/work"] = strings.Repeat("x", maxInputBytes+1)
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), "pass a shorter one with --original-prompt") {
		t.Fatalf("err = %v", err)
	}
}

func TestChecksNameAnErrorCheckByItsStatus(t *testing.T) {
	t.Parallel()
	text := renderChecks("d", []checkSummary{{CheckID: "brief-e", Status: briefcheck.StatusError}})
	if !strings.Contains(text, "brief-e  ERROR    -          -") {
		t.Fatalf("text =\n%s", text)
	}
}
