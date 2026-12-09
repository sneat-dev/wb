package runlog

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRecordGitWorkflowAndClassifyWBGITCommands(t *testing.T) {
	t.Parallel()
	if got := classify([]string{"wb", "git", "commit", "-m", "fix"}); got != "wb/git-commit" {
		t.Fatalf("classify wb git commit = %q, want wb/git-commit", got)
	}
	if got := classify([]string{"wb", "git", "push", "--wait"}); got != "wb/git-push" {
		t.Fatalf("classify wb git push = %q, want wb/git-push", got)
	}
	if got := classify([]string{"wb", "status"}); got != "other" {
		t.Fatalf("classify wb status = %q, want other", got)
	}

	dir := t.TempDir()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	rec := Recorder{
		OperationID: "wbo-test",
		Path:        filepath.Join(dir, "events.jsonl"),
		StartedAt:   now,
		event: Event{
			SchemaVersion: EventSchemaVersion,
			Timestamp:     now,
			OperationID:   "wbo-test",
			State:         "requested",
			Kind:          "wb/git-push",
		},
	}
	rec.RecordGitWorkflow(GitWorkflowTelemetry{
		CommitSHA:           "deadbeef",
		Branch:              "feat-1",
		PRNumber:            99,
		HookDurationMS:      120,
		PreflightDurationMS: 80,
		PreflightCaught:     false,
		HookCaught:          false,
		CIOutcome:           "passed",
	})
	if err := rec.Finish(0, 10*time.Millisecond, 5*time.Millisecond, now.Add(time.Second)); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	events, err := Read(rec.Path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	ev := events[0]
	if ev.CommitSHA != "deadbeef" || ev.Branch != "feat-1" || ev.PRNumber != 99 || ev.HookDurationMS != 120 || ev.PreflightDurationMS != 80 || ev.CIOutcome != "passed" {
		t.Fatalf("unexpected git workflow fields: %+v", ev)
	}
}
