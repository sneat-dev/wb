package orchestrate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFindAndSyncActiveIntegrationReceiptForBranch(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	reportsDir := filepath.Join(projectsRoot, ".wb", "reports", "worktree-merge")
	if err := os.MkdirAll(reportsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Empty inputs return nil.
	if m, err := FindActiveIntegrationReceiptForBranch(projectsRoot, "", "b"); err != nil || m != nil {
		t.Fatalf("expected nil for empty repo: m=%v err=%v", m, err)
	}

	// Missing directory returns nil.
	if m, err := FindActiveIntegrationReceiptForBranch(t.TempDir(), "acme/app", "wb/integration/main/1"); err != nil || m != nil {
		t.Fatalf("expected nil for missing reports dir: m=%v err=%v", m, err)
	}

	// Write a subdirectory, a sidecar file, a malformed JSON file, a non-matching branch, a completed receipt, and an active receipt.
	if err := os.MkdirAll(filepath.Join(reportsDir, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reportsDir, "x"+worktreeMergePreparedRebatchSuffix), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reportsDir, "malformed.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldSHA := strings.Repeat("1", 40)
	newSHA := strings.Repeat("2", 40)

	otherBranchPath := filepath.Join(reportsDir, "other-branch.json")
	if err := persistWorktreeMergeReceipt(WorktreeMergeReceipt{
		SchemaVersion: WorktreeMergeSchemaVersion,
		ID:            "rcpt-other",
		Repository:    "acme/app",
		Target:        "main",
		Status:        WorktreeMergeChecksPending,
		Candidate:     WorktreeMergeCandidate{Branch: "wb/integration/main/other", SHA: oldSHA},
		ReceiptPath:   otherBranchPath,
		UpdatedAt:     time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatal(err)
	}

	completedPath := filepath.Join(reportsDir, "completed.json")
	completed := WorktreeMergeReceipt{
		SchemaVersion:         WorktreeMergeSchemaVersion,
		ID:                    "rcpt-done",
		Repository:            "acme/app",
		Target:                "main",
		Status:                WorktreeMergeComplete,
		Candidate:             WorktreeMergeCandidate{Branch: "wb/integration/main/batch-1", SHA: oldSHA},
		PublishedCandidateSHA: oldSHA,
		ReceiptPath:           completedPath,
		UpdatedAt:             time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
	}
	if err := persistWorktreeMergeReceipt(completed); err != nil {
		t.Fatal(err)
	}

	activePath := filepath.Join(reportsDir, "active.json")
	active := WorktreeMergeReceipt{
		SchemaVersion:         WorktreeMergeSchemaVersion,
		ID:                    "rcpt-active",
		Repository:            "acme/app",
		Target:                "main",
		Status:                WorktreeMergeChecksFailed,
		Failure:               "previous CI check failed",
		Candidate:             WorktreeMergeCandidate{Branch: "wb/integration/main/batch-1", SHA: oldSHA},
		PublishedCandidateSHA: oldSHA,
		ValidationDeferral:    &WorktreeMergeValidationDeferral{CandidateSHA: oldSHA},
		PullRequest:           "https://github.com/acme/app/pull/10",
		ReceiptPath:           activePath,
		UpdatedAt:             time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC),
	}
	if err := persistWorktreeMergeReceipt(active); err != nil {
		t.Fatal(err)
	}

	match, err := FindActiveIntegrationReceiptForBranch(projectsRoot, "acme/app", "wb/integration/main/batch-1")
	if err != nil {
		t.Fatalf("FindActiveIntegrationReceiptForBranch: %v", err)
	}
	if match == nil || match.ReceiptID != "rcpt-active" || match.PublishedCandidateSHA != oldSHA {
		t.Fatalf("unexpected match: %+v", match)
	}

	// CAS mismatch refused.
	if _, err := SyncIntegrationReceiptPublishedSHA(activePath, strings.Repeat("9", 40), newSHA, time.Time{}); err == nil || !strings.Contains(err.Error(), "moved concurrently") {
		t.Fatalf("expected CAS conflict error, got %v", err)
	}

	// Empty newSHA refused.
	if _, err := SyncIntegrationReceiptPublishedSHA(activePath, oldSHA, "", time.Time{}); err == nil {
		t.Fatal("expected error for empty newSHA")
	}

	// Valid CAS sync updates SHA, clears stale deferral, transitions ChecksFailed -> ChecksPending.
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	updated, err := SyncIntegrationReceiptPublishedSHA(activePath, oldSHA, newSHA, now)
	if err != nil {
		t.Fatalf("SyncIntegrationReceiptPublishedSHA: %v", err)
	}
	if updated.Candidate.SHA != newSHA || updated.PublishedCandidateSHA != newSHA {
		t.Fatalf("expected synced SHA %s, got candidate=%s published=%s", newSHA, updated.Candidate.SHA, updated.PublishedCandidateSHA)
	}
	if updated.ValidationDeferral != nil {
		t.Fatalf("expected stale ValidationDeferral to be cleared")
	}
	if updated.Status != WorktreeMergeChecksPending || updated.Failure != "" {
		t.Fatalf("expected status ChecksPending and cleared failure, got %s / %q", updated.Status, updated.Failure)
	}

	// Re-read from disk confirms atomic persistence.
	persisted, err := readWorktreeMergeReceipt(activePath)
	if err != nil {
		t.Fatalf("readWorktreeMergeReceipt: %v", err)
	}
	if persisted.PublishedCandidateSHA != newSHA {
		t.Fatalf("persisted PublishedCandidateSHA = %s, want %s", persisted.PublishedCandidateSHA, newSHA)
	}

	// Zero time defaults to UTC now, and missing receipt file returns error.
	if _, err := SyncIntegrationReceiptPublishedSHA(activePath, newSHA, newSHA, time.Time{}); err != nil {
		t.Fatalf("SyncIntegrationReceiptPublishedSHA zero time: %v", err)
	}
	if _, err := SyncIntegrationReceiptPublishedSHA(filepath.Join(reportsDir, "missing.json"), "", newSHA, now); err == nil {
		t.Fatal("expected error for missing receipt file")
	}

	// Reports path being a regular file (not a directory) returns ReadDir error.
	badRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badRoot, ".wb", "reports"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badRoot, ".wb", "reports", "worktree-merge"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := FindActiveIntegrationReceiptForBranch(badRoot, "acme/app", "wb/integration/main/batch-1"); err == nil {
		t.Fatal("expected error when reports/worktree-merge is a file")
	}

	// Symlink loop makes wbhome.Root fail cleanly.
	loopDir := t.TempDir()
	loopA := filepath.Join(loopDir, "a")
	loopB := filepath.Join(loopDir, "b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	if _, err := FindActiveIntegrationReceiptForBranch(loopA, "acme/app", "wb/integration/main/batch-1"); err == nil {
		t.Fatal("expected wbhome.Root error on symlink loop")
	}

	// Released/rebatched/absorbed receipts are skipped cleanly, and malformed sidecars propagate errors.
	skipRoot := t.TempDir()
	skipDir := filepath.Join(skipRoot, ".wb", "reports", "worktree-merge")
	if err := os.MkdirAll(skipDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rebatchedPath := filepath.Join(skipDir, "rebatched.json")
	rebatchedReceipt := WorktreeMergeReceipt{
		SchemaVersion: WorktreeMergeSchemaVersion,
		ID:            "rcpt-reb",
		Repository:    "acme/app",
		Target:        "main",
		Phase:         WorktreeMergePhasePrepare,
		Status:        WorktreeMergePrepared,
		Candidate:     WorktreeMergeCandidate{Branch: "wb/integration/main/skip-test", SHA: oldSHA},
		ReceiptPath:   rebatchedPath,
		UpdatedAt:     now,
	}
	if err := persistWorktreeMergeReceipt(rebatchedReceipt); err != nil {
		t.Fatal(err)
	}
	// Corrupted rebatch sidecar triggers error branch.
	rebatchSidecar := rebatchPath(rebatchedReceipt.ReceiptPath)
	if err := os.WriteFile(rebatchSidecar, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := FindActiveIntegrationReceiptForBranch(skipRoot, "acme/app", "wb/integration/main/skip-test"); err == nil {
		t.Fatal("expected error on malformed rebatch sidecar")
	}
	if err := os.Remove(rebatchSidecar); err != nil {
		t.Fatal(err)
	}
	// Valid target-absorbed acknowledgement marks receipt inactive so FindActiveIntegrationReceiptForBranch skips it cleanly.
	rebatchedReceipt.Lane = worktreeMergeLaneID(rebatchedReceipt.Repository, rebatchedReceipt.Target)
	rebatchedReceipt.Sources = []WorktreeMergeSource{{Task: "s1", Branch: "s1", SHA: oldSHA}}
	rebatchedReceipt.PublishedCandidateSHA = oldSHA
	if err := persistWorktreeMergeReceipt(rebatchedReceipt); err != nil {
		t.Fatal(err)
	}
	_, digest, err := readWorktreeMergeReceiptSnapshot(rebatchedPath)
	if err != nil {
		t.Fatal(err)
	}
	ack := WorktreeMergeTargetAbsorbedAcknowledgement{
		SchemaVersion: worktreeMergeTargetAbsorbedSchemaVersion,
		ReceiptPath:   rebatchedPath,
		ReceiptSHA256: digest,
		ReceiptID:     rebatchedReceipt.ID,
		ReceiptStatus: rebatchedReceipt.Status,
		Lane:          rebatchedReceipt.Lane,
		Repository:    rebatchedReceipt.Repository,
		Target:        rebatchedReceipt.Target,
		TargetSHA:     newSHA,
		ProvedCommits: absorptionEvidenceCommits(rebatchedReceipt, nil),
		Actor:         "test",
		Reason:        "absorbed on target",
		RecordedAt:    now,
	}
	ack.ID = worktreeMergeTargetAbsorbedAcknowledgementID(ack)
	ackBytes, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(worktreeMergeTargetAbsorbedAcknowledgementPath(rebatchedPath, digest), ackBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := FindActiveIntegrationReceiptForBranch(skipRoot, "acme/app", "wb/integration/main/skip-test"); err != nil || m != nil {
		t.Fatalf("expected absorbed receipt to be skipped, got m=%v err=%v", m, err)
	}

	// Read-only reports directory triggers lock/persist error cleanly.
	if os.Geteuid() != 0 {
		roDir := filepath.Join(t.TempDir(), "ro")
		if err := os.MkdirAll(roDir, 0o700); err != nil {
			t.Fatal(err)
		}
		roPath := filepath.Join(roDir, "rcpt.json")
		roReceipt := active
		roReceipt.ReceiptPath = roPath
		if err := persistWorktreeMergeReceipt(roReceipt); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })
		if _, err := SyncIntegrationReceiptPublishedSHA(roPath, oldSHA, newSHA, now); err == nil {
			t.Fatal("expected lock open error in read-only directory")
		}
		// Pre-create lock file so OpenFile succeeds while persistWorktreeMergeReceipt fails in read-only directory.
		_ = os.Chmod(roDir, 0o700)
		if err := os.WriteFile(roPath+".sync.lock", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(roDir, 0o500)
		if _, err := SyncIntegrationReceiptPublishedSHA(roPath, oldSHA, newSHA, now); err == nil {
			t.Fatal("expected persist error in read-only directory")
		}
	}
}
