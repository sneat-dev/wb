package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/sneat-dev/wb/internal/orchestrate"
)

func runGitForCLITest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestGitCommandDiscoverableAndNarrowWriteBoundary(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run([]string{"commands", "--search", "git commit", "--format", "json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("wb commands --search git commit failed: code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"wb git commit"`) {
		t.Fatalf("expected wb git commit in catalog search output:\n%s", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"commands", "--search", "git push", "--format", "json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("wb commands --search git push failed: code=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"wb git push"`) {
		t.Fatalf("expected wb git push in catalog search output:\n%s", stdout.String())
	}

	// Read-only git commands must NOT be wrapped (exitUsage = 2).
	for _, forbidden := range []string{"status", "diff", "log", "show"} {
		stdout.Reset()
		stderr.Reset()
		code = run([]string{"git", forbidden}, &stdout, &stderr)
		if code != exitUsage {
			t.Fatalf("wb git %s exit code = %d, want %d (must not exist as wrapped command)", forbidden, code, exitUsage)
		}
	}
}

func TestGitCommitAndPushEndToEndWithReceiptSyncAndTelemetry(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	bareOrigin := filepath.Join(t.TempDir(), "origin.git")
	canonical := filepath.Join(projectsRoot, "github.com", "acme", "app")
	worktreeDir := filepath.Join(projectsRoot, ".worktrees", "fix-loop", "github.com", "acme", "app")

	runGitForCLITest(t, projectsRoot, "init", "--bare", bareOrigin)
	runGitForCLITest(t, projectsRoot, "init", "-b", "main", canonical)
	runGitForCLITest(t, canonical, "config", "user.name", "Test User")
	runGitForCLITest(t, canonical, "config", "user.email", "test@acme.example")
	runGitForCLITest(t, canonical, "remote", "add", "origin", bareOrigin)
	if err := os.WriteFile(filepath.Join(canonical, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForCLITest(t, canonical, "add", "README.md")
	runGitForCLITest(t, canonical, "commit", "-m", "initial")
	runGitForCLITest(t, canonical, "push", "-u", "origin", "main")
	runGitForCLITest(t, canonical, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")

	// Create a linked worktree on an integration branch.
	intBranch := "wb/integration/main/batch-e2e"
	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitForCLITest(t, canonical, "worktree", "add", "-b", intBranch, worktreeDir, "main")
	if err := os.WriteFile(filepath.Join(worktreeDir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForCLITest(t, worktreeDir, "add", "a.txt")
	runGitForCLITest(t, worktreeDir, "commit", "-m", "candidate v1")
	runGitForCLITest(t, worktreeDir, "push", "-u", "origin", intBranch)
	publishedV1 := runGitForCLITest(t, worktreeDir, "rev-parse", "HEAD")

	// Write a matching active WorktreeMergeReceipt under <projects-root>/.wb/reports/worktree-merge/.
	reportsDir := filepath.Join(projectsRoot, ".wb", "reports", "worktree-merge")
	if err := os.MkdirAll(reportsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	receiptPath := filepath.Join(reportsDir, "batch-e2e.json")
	receipt := orchestrate.WorktreeMergeReceipt{
		SchemaVersion:         orchestrate.WorktreeMergeSchemaVersion,
		ID:                    "merge-batch-e2e",
		Lane:                  "acme/app:main",
		Phase:                 orchestrate.WorktreeMergePhaseLand,
		Status:                orchestrate.WorktreeMergeChecksFailed,
		Repository:            "acme/app",
		Target:                "main",
		Candidate:             orchestrate.WorktreeMergeCandidate{Branch: intBranch, SHA: publishedV1, Worktree: worktreeDir},
		PublishedCandidateSHA: publishedV1,
		ReceiptPath:           receiptPath,
		UpdatedAt:             time.Now().UTC(),
	}
	rawReceipt, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(receiptPath, append(rawReceipt, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Canonical clone commit is refused without --allow-canonical --reason.
	var stdout, stderr bytes.Buffer
	code := run([]string{"--projects-root", projectsRoot, "git", "commit", canonical, "-m", "bad", "--format", "json"}, &stdout, &stderr)
	if code != exitFindings {
		t.Fatalf("expected canonical clone commit refusal exit 1, got %d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 2. Worktree governed commit succeeds.
	if err := os.WriteFile(filepath.Join(worktreeDir, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--projects-root", projectsRoot, "git", "commit", worktreeDir, "--all", "-m", "fix: resolve CI issue", "--format", "json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("wb git commit failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var commitRes gitwrite.CommitResult
	if err := json.Unmarshal(stdout.Bytes(), &commitRes); err != nil || commitRes.CommitSHA == "" {
		t.Fatalf("decode commit result: %v stdout=%s", err, stdout.String())
	}

	// 3. Governed push succeeds and atomically updates merge receipt's published_candidate_sha.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--projects-root", projectsRoot, "git", "push", worktreeDir, "--format", "json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("wb git push failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	var pushRes gitwrite.PushResult
	if err := json.Unmarshal(stdout.Bytes(), &pushRes); err != nil {
		t.Fatalf("decode push result: %v stdout=%s", err, stdout.String())
	}
	if !pushRes.MergeReceiptUpdated || pushRes.MergeReceiptID != "merge-batch-e2e" || pushRes.CommitSHA != commitRes.CommitSHA {
		t.Fatalf("unexpected push result: %+v", pushRes)
	}

	// Verify receipt file on disk now points to the newly pushed SHA.
	updated, err := orchestrate.PeekWorktreeMergeReceipt(projectsRoot, receiptPath)
	if err != nil {
		t.Fatalf("PeekWorktreeMergeReceipt: %v", err)
	}
	if updated.PublishedCandidateSHA != commitRes.CommitSHA || updated.Candidate.SHA != commitRes.CommitSHA {
		t.Fatalf("receipt not synced: published=%s candidate=%s want=%s", updated.PublishedCandidateSHA, updated.Candidate.SHA, commitRes.CommitSHA)
	}

	// Verify telemetry store recorded both commit and push.
	tPath, err := gitwrite.TelemetryPath(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	events, err := gitwrite.ReadTelemetry(tPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 {
		t.Fatalf("expected commit + push telemetry events, got %d", len(events))
	}

	// 4. Pushing a regular feature branch (no integration receipt, no lane claim) succeeds and sets upstream.
	featWT := filepath.Join(projectsRoot, ".worktrees", "feat-solo", "github.com", "acme", "app")
	if err := os.MkdirAll(filepath.Dir(featWT), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitForCLITest(t, canonical, "worktree", "add", "-b", "feat-solo", featWT, "main")
	if err := os.WriteFile(filepath.Join(featWT, "solo.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitForCLITest(t, featWT, "add", "solo.txt")
	runGitForCLITest(t, featWT, "commit", "-m", "feat: solo")

	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--projects-root", projectsRoot, "git", "push", featWT, "--format", "json"}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("wb git push feature branch failed: code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 5. Pushing a source branch claimed by an active merge receipt is refused cleanly.
	claimedWT := filepath.Join(projectsRoot, ".worktrees", "feat-claimed", "github.com", "acme", "app")
	if err := os.MkdirAll(filepath.Dir(claimedWT), 0o755); err != nil {
		t.Fatal(err)
	}
	runGitForCLITest(t, canonical, "worktree", "add", "-b", "feat-claimed", claimedWT, "main")
	claimedReceiptPath := filepath.Join(reportsDir, "claim-source.json")
	claimedReceipt := orchestrate.WorktreeMergeReceipt{
		SchemaVersion: orchestrate.WorktreeMergeSchemaVersion,
		ID:            "merge-claim-source",
		Lane:          "acme/app:main",
		Phase:         orchestrate.WorktreeMergePhasePrepare,
		Status:        orchestrate.WorktreeMergePrepared,
		Repository:    "acme/app",
		Target:        "main",
		Sources:       []orchestrate.WorktreeMergeSource{{Task: "feat-claimed", Branch: "feat-claimed", Worktree: claimedWT}},
		Candidate:     orchestrate.WorktreeMergeCandidate{Branch: "wb/integration/main/other-batch"},
		ReceiptPath:   claimedReceiptPath,
		UpdatedAt:     time.Now().UTC(),
	}
	rawClaim, err := json.MarshalIndent(claimedReceipt, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claimedReceiptPath, append(rawClaim, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"--projects-root", projectsRoot, "git", "push", claimedWT, "--format", "json"}, &stdout, &stderr)
	if code != exitFindings || !strings.Contains(stdout.String(), gitwrite.RefusalBranchClaimedByLane) {
		t.Fatalf("expected branch_claimed_by_merge_lane refusal, code=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
}
