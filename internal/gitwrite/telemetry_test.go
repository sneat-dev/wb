package gitwrite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTelemetryAppendReadAndRecordLanding(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path, err := TelemetryPath(root)
	if err != nil {
		t.Fatalf("TelemetryPath: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join(".wb", "telemetry", "git-events.jsonl")) {
		t.Fatalf("unexpected telemetry path: %s", path)
	}

	// Missing file returns empty slice.
	events, err := ReadTelemetry(path)
	if err != nil || len(events) != 0 {
		t.Fatalf("ReadTelemetry missing: events=%v err=%v", events, err)
	}

	t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	if err := AppendTelemetry(path, TelemetryEvent{
		Timestamp:  t0,
		EventType:  EventTypeCommit,
		Repository: "acme/app",
		Branch:     "feat-x",
		CommitSHA:  "aaa111",
		Success:    true,
	}); err != nil {
		t.Fatalf("AppendTelemetry: %v", err)
	}
	if err := RecordLandingTelemetry(root, "acme/app", "feat-x", "aaa111", "https://github.com/acme/app/pull/42", 42, "rcpt-1", t0.Add(time.Hour)); err != nil {
		t.Fatalf("RecordLandingTelemetry: %v", err)
	}

	events, err = ReadTelemetry(path)
	if err != nil {
		t.Fatalf("ReadTelemetry: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].SchemaVersion != TelemetrySchemaVersion || events[1].EventType != EventTypeLand || events[1].PRNumber != 42 {
		t.Fatalf("unexpected read events: %+v", events)
	}

	// Zero timestamp defaults to UTC now.
	if err := AppendTelemetry(path, TelemetryEvent{EventType: EventTypePush, Success: true}); err != nil {
		t.Fatalf("AppendTelemetry zero timestamp: %v", err)
	}

	// Corrupted line and newer schema rejected.
	badJSON := filepath.Join(root, "bad.jsonl")
	if err := os.WriteFile(badJSON, []byte("\nnot-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTelemetry(badJSON); err == nil {
		t.Fatal("expected error for malformed JSONL")
	}

	futureSchema := filepath.Join(root, "future.jsonl")
	if err := os.WriteFile(futureSchema, []byte(`{"schema_version":99,"event_type":"push"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTelemetry(futureSchema); err == nil || !strings.Contains(err.Error(), "schema version 99") {
		t.Fatalf("expected future schema error, got %v", err)
	}

	// Unreadable path fails.
	if _, err := ReadTelemetry(root); err == nil {
		t.Fatal("expected error reading directory as telemetry file")
	}

	// AppendTelemetry error paths: parent is a regular file (MkdirAll fails) and target is a directory (OpenFile fails).
	blockingFile := filepath.Join(root, "blocker")
	if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AppendTelemetry(filepath.Join(blockingFile, "events.jsonl"), TelemetryEvent{EventType: EventTypePush}); err == nil {
		t.Fatal("expected MkdirAll failure when parent is file")
	}
	if err := AppendTelemetry(root, TelemetryEvent{EventType: EventTypePush}); err == nil {
		t.Fatal("expected OpenFile failure when target is directory")
	}

	// Symlink loop makes wbhome.Root fail cleanly across TelemetryPath / ReadTelemetryForProjectsRoot / RecordLandingTelemetry / defaultCheckLiveLinks / defaultAppendTelemetry.
	loopDir := t.TempDir()
	loopA := filepath.Join(loopDir, "a")
	loopB := filepath.Join(loopDir, "b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if _, err := TelemetryPath(loopA); err == nil {
		t.Fatal("expected TelemetryPath error on symlink loop")
	}
	if _, err := ReadTelemetryForProjectsRoot(loopA); err == nil {
		t.Fatal("expected ReadTelemetryForProjectsRoot error on symlink loop")
	}
	if err := RecordLandingTelemetry(loopA, "acme/app", "b", "sha", "", 0, "", t0); err == nil {
		t.Fatal("expected RecordLandingTelemetry error on symlink loop")
	}
	if _, err := defaultCheckLiveLinks(loopA, root); err == nil {
		t.Fatal("expected defaultCheckLiveLinks error on symlink loop")
	}
	if err := defaultAppendTelemetry(loopA, TelemetryEvent{EventType: EventTypePush}); err == nil {
		t.Fatal("expected defaultAppendTelemetry error on symlink loop")
	}
}

func TestSummarizeMetricsReworkFirstPushLeadTimesAndCatchRate(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	events := []TelemetryEvent{
		// Outside window -> ignored.
		{
			Timestamp: base.Add(-48 * time.Hour),
			EventType: EventTypeCommit,
			Success:   true,
		},
		// PR #1: hook catches once, commit succeeds, preflight catches once, push #1 fails CI, push #2 passes CI, lands.
		{
			Timestamp:      base,
			EventType:      EventTypeCommit,
			Repository:     "acme/app",
			Branch:         "fix-a",
			Success:        false,
			HookRan:        true,
			HookPassed:     false,
			HookDurationMS: 300,
		},
		{
			Timestamp:      base.Add(1 * time.Minute),
			EventType:      EventTypeCommit,
			Repository:     "acme/app",
			Branch:         "fix-a",
			CommitSHA:      "sha-a1",
			Success:        true,
			HookRan:        true,
			HookPassed:     true,
			HookDurationMS: 200,
		},
		{
			Timestamp:           base.Add(2 * time.Minute),
			EventType:           EventTypePush,
			Repository:          "acme/app",
			Branch:              "fix-a",
			CommitSHA:           "sha-a1",
			Success:             false,
			PreflightRan:        true,
			PreflightPassed:     false,
			PreflightDurationMS: 400,
		},
		{
			Timestamp:           base.Add(3 * time.Minute),
			EventType:           EventTypePush,
			Repository:          "acme/app",
			Branch:              "fix-a",
			CommitSHA:           "sha-a1",
			PRNumber:            1,
			Harness:             "codex",
			Model:               "gpt-5",
			Success:             true,
			PreflightRan:        true,
			PreflightPassed:     true,
			PreflightDurationMS: 100,
			HookRan:             true,
			HookPassed:          true,
			HookDurationMS:      150,
			CIOutcome:           "failed",
			CIDurationMS:        30_000,
		},
		{
			Timestamp:        base.Add(5 * time.Minute),
			EventType:        EventTypePush,
			Repository:       "acme/app",
			Branch:           "fix-a",
			CommitSHA:        "sha-a2",
			PRNumber:         1,
			Harness:          "codex",
			Model:            "gpt-5",
			Success:          true,
			PreflightSkipped: true,
			HookBypassed:     true,
			CIOutcome:        "passed",
			CIDurationMS:     45_000,
		},
		{
			Timestamp:  base.Add(13 * time.Minute),
			EventType:  EventTypeLand,
			Repository: "acme/app",
			Branch:     "fix-a",
			PRNumber:   1,
			Success:    true,
		},
		// PR #2 (branch-keyed land + separate CI event): passes on first push.
		{
			Timestamp:  base.Add(20 * time.Minute),
			EventType:  EventTypeCommit,
			Repository: "acme/lib",
			Branch:     "feat-b",
			CommitSHA:  "sha-b1",
			Success:    true,
		},
		{
			Timestamp:  base.Add(21 * time.Minute),
			EventType:  EventTypePush,
			Repository: "acme/lib",
			Branch:     "feat-b",
			CommitSHA:  "sha-b1",
			Harness:    "antigravity",
			Model:      "gemini-4",
			Success:    true,
		},
		{
			Timestamp:  base.Add(22 * time.Minute),
			EventType:  EventTypeCI,
			Repository: "acme/lib",
			Branch:     "feat-b",
			CommitSHA:  "sha-b1",
			CIOutcome:  "passed",
			Success:    true,
		},
		{
			Timestamp:  base.Add(25 * time.Minute),
			EventType:  EventTypeLand,
			Repository: "acme/lib",
			Branch:     "feat-b",
			Success:    true,
		},
		// Failed land event ignored; separate CI failure event on commit-only key.
		{
			Timestamp: base.Add(26 * time.Minute),
			EventType: EventTypeLand,
			Success:   false,
		},
		{
			Timestamp:    base.Add(27 * time.Minute),
			EventType:    EventTypeCI,
			CommitSHA:    "sha-c1",
			CIOutcome:    "failed",
			CIDurationMS: 1000,
		},
		{
			Timestamp:    base.Add(28 * time.Minute),
			EventType:    EventTypeCI,
			CommitSHA:    "sha-c2",
			CIOutcome:    "passed",
			CIDurationMS: 2000,
		},
	}

	m := SummarizeMetrics(events, base.Add(-time.Hour))
	if m.Commits != 3 || m.CommitsFailed != 1 {
		t.Fatalf("unexpected commit totals: %+v", m)
	}
	if m.Pushes != 4 || m.PushesFailed != 1 {
		t.Fatalf("unexpected push totals: %+v", m)
	}
	// PR #1 had 2 pushes, PR #2 had 1 push => 3 / 2 = 1.5
	if m.LandedPRs != 2 || m.PushesForLandedPRs != 3 || m.PushesPerLandedPR != 1.5 {
		t.Fatalf("unexpected rework metrics: landed=%d pushes=%d avg=%v", m.LandedPRs, m.PushesForLandedPRs, m.PushesPerLandedPR)
	}
	// First-push CI: PR#1 failed, feat-b passed, sha-c1 failed, sha-c2 passed => 2/4 = 0.5
	if m.FirstPushCI.Observed != 4 || m.FirstPushCI.Passed != 2 || m.FirstPushCI.PassRate != 0.5 {
		t.Fatalf("unexpected first-push CI: %+v", m.FirstPushCI)
	}
	if m.FirstPushCI.ByRepo["acme/app"].PassRate != 0 || m.FirstPushCI.ByRepo["acme/lib"].PassRate != 1 {
		t.Fatalf("unexpected by_repo: %+v", m.FirstPushCI.ByRepo)
	}
	if m.FirstPushCI.ByHarness["codex"].Observed != 1 || m.FirstPushCI.ByHarness["antigravity"].Passed != 1 {
		t.Fatalf("unexpected by_harness: %+v", m.FirstPushCI.ByHarness)
	}
	if m.FirstPushCI.ByModel["gpt-5"].Observed != 1 || m.FirstPushCI.ByModel["gemini-4"].Passed != 1 {
		t.Fatalf("unexpected by_model: %+v", m.FirstPushCI.ByModel)
	}
	// Lead times: commit-to-push count 2 (sha-a1: 2m to real push, sha-b1: 1m), push-to-green count 3, push-to-land count 2.
	if m.LeadTimes.CommitToPush.Count != 2 || m.LeadTimes.CommitToPush.P50MS != 60_000 || m.LeadTimes.CommitToPush.P95MS != 120_000 {
		t.Fatalf("unexpected commit-to-push: %+v", m.LeadTimes.CommitToPush)
	}
	if m.LeadTimes.PushToGreen.Count != 3 || m.LeadTimes.PushToLand.Count != 2 {
		t.Fatalf("unexpected push-to-green/land: %+v", m.LeadTimes)
	}
	// Preflight: 2 runs, 1 caught, 1 skipped. Hooks: 3 runs, 1 caught, 1 bypassed.
	if m.Preflight.Runs != 2 || m.Preflight.Caught != 1 || m.Preflight.Skipped != 1 || m.Preflight.CatchRate != 0.5 {
		t.Fatalf("unexpected preflight metrics: %+v", m.Preflight)
	}
	if m.Hooks.Runs != 3 || m.Hooks.Caught != 1 || m.Hooks.Bypassed != 1 {
		t.Fatalf("unexpected hook metrics: %+v", m.Hooks)
	}
	// Local catches = 2, CI failures = 2 => ratio = 0.5.
	if m.CIFailuresAfterPush != 2 || m.LocalCatchVsCIRatio != 0.5 {
		t.Fatalf("unexpected catch ratio: ci_fail=%d ratio=%v", m.CIFailuresAfterPush, m.LocalCatchVsCIRatio)
	}

	// Empty events summary stays clean.
	empty := SummarizeMetrics(nil, base)
	if empty.Commits != 0 || empty.PushesPerLandedPR != 0 || empty.FirstPushCI.ByRepo != nil {
		t.Fatalf("unexpected empty summary: %+v", empty)
	}

	// Push events with CIOutcome using branch-only and commit-only keys, plus empty repo/harness/model buckets.
	minimal := SummarizeMetrics([]TelemetryEvent{
		{Timestamp: base, EventType: EventTypePush, Branch: "only-branch", CIOutcome: "passed", Success: true},
		{Timestamp: base.Add(time.Second), EventType: EventTypePush, CommitSHA: "only-sha", CIOutcome: "passed", Success: true},
	}, base.Add(-time.Minute))
	if minimal.FirstPushCI.Observed != 2 || minimal.FirstPushCI.Passed != 2 || minimal.FirstPushCI.ByRepo != nil {
		t.Fatalf("unexpected minimal first-push CI: %+v", minimal.FirstPushCI)
	}
}
