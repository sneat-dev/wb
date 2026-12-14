//go:build e2e

package orchestrate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/worktrees"
)

// attestedE2EShape is PR #1070's shape in a real repository: the receipted
// candidate adds source.txt, but the pull request head was rewritten onto the
// same base without it and GitHub merged that head.
type attestedE2EShape struct {
	fixture engineFixture
	source  worktrees.CreateResult
	receipt WorktreeMergeReceipt
	head    string
	merge   string
}

func attestedE2ECommit(t *testing.T, repo, parent, ref string, files map[string]string) string {
	t.Helper()
	runEngineGit(t, repo, "checkout", "-q", "--detach", parent)
	for name, contents := range files {
		writeEngineFile(t, filepath.Join(repo, name), contents)
		runEngineGit(t, repo, "add", name)
	}
	runEngineGit(t, repo, "commit", "-q", "--allow-empty", "-m", ref)
	sha := strings.TrimSpace(runEngineGit(t, repo, "rev-parse", "HEAD"))
	runEngineGit(t, repo, "push", "-q", "origin", sha+":refs/heads/"+ref)
	return sha
}

func newAttestedE2EShape(t *testing.T, mergeOnTarget bool) attestedE2EShape {
	t.Helper()
	fixture := newEngineFixture(t)
	source := createMergeSource(t, fixture, "attested-source", "feature/attested", "source.txt", "source\n")
	receipt, err := PrepareWorktreeMerge(context.Background(), WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	runEngineGit(t, fixture.canonical, "push", "-q", "origin", receipt.Candidate.SHA+":refs/heads/published-candidate")
	head := attestedE2ECommit(t, fixture.canonical, receipt.TargetSHA, "rewritten-head", map[string]string{"other.txt": "other\n"})
	runEngineGit(t, fixture.canonical, "checkout", "-q", "--detach", receipt.TargetSHA)
	runEngineGit(t, fixture.canonical, "merge", "-q", "--no-ff", "--no-edit", head)
	merge := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))
	runEngineGit(t, fixture.canonical, "push", "-q", "origin", merge+":refs/heads/server-merge")
	if mergeOnTarget {
		runEngineGit(t, fixture.canonical, "push", "-q", "--force", "origin", merge+":refs/heads/main")
	}
	receipt.Phase, receipt.Status = WorktreeMergePhaseLand, WorktreeMergeChecksPending
	receipt.PullRequest = "https://example.test/acme/app/pull/1070"
	receipt.PublishedCandidateSHA = receipt.Candidate.SHA
	receipt.Route.Route = WorktreeMergeRoutePullRequest
	if err := persistWorktreeMergeReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	installStrandedLandingGH(t, receipt.PullRequest, fixture.repository.CloneURL)
	t.Setenv("WB_TEST_PR_STATE", "MERGED")
	t.Setenv("WB_TEST_PR_HEAD_SHA", head)
	t.Setenv("WB_TEST_MERGE_COMMIT_SHA", merge)
	return attestedE2EShape{fixture: fixture, source: source, receipt: receipt, head: head, merge: merge}
}

func (s attestedE2EShape) attest(apply bool) (WorktreeMergeAttestedLandingAcknowledgement, error) {
	return AcknowledgeAttestedLanding(context.Background(), WorktreeMergeAttestedLandingOptions{
		ProjectsRoot: s.fixture.githubDir, Receipt: s.receipt.ReceiptPath, Apply: apply, Actor: "alex", Reason: "PR merged; dropped file landed separately",
	})
}

func (s attestedE2EShape) prepare(t *testing.T, source worktrees.CreateResult) (WorktreeMergeReceipt, error) {
	t.Helper()
	return PrepareWorktreeMerge(context.Background(), WorktreeMergePrepareOptions{
		ProjectsRoot: s.fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	})
}

//nolint:paralleltest // Installs the private gh executable through process-wide PATH and mutates WB_TEST_* with t.Setenv.
func TestE2EAttestedLandingReleasesMergedPullRequestOnNamedSignOff(t *testing.T) {
	shape := newAttestedE2EShape(t, true)
	if _, err := shape.prepare(t, createMergeSource(t, shape.fixture, "attested-blocked", "feature/attested-blocked", "blocked.txt", "blocked\n")); err == nil || !strings.Contains(err.Error(), "non-terminal receipt") {
		t.Fatalf("stranded receipt did not hold the lane before attestation: %v", err)
	}
	dryRun, err := shape.attest(false)
	if err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(dryRun.AcknowledgementPath); !os.IsNotExist(statErr) {
		t.Fatalf("dry run wrote the attestation: %v", statErr)
	}
	if len(dryRun.Paths) != 1 || dryRun.Paths[0].Path != "source.txt" || dryRun.Paths[0].State != AttestedLandingPathAbsent ||
		dryRun.MergeCommitSHA != shape.merge || dryRun.MergedHeadSHA != shape.head || dryRun.FetchedTargetSHA != shape.merge || dryRun.PullRequestNumber != 1070 {
		t.Fatalf("dry-run attestation = %+v", dryRun)
	}
	ack, err := shape.attest(true)
	if err != nil {
		t.Fatal(err)
	}
	reread, err := readAttestedLandingAcknowledgement(shape.receipt)
	if err != nil || reread.ID != ack.ID {
		t.Fatalf("re-read attestation = %+v err=%v", reread, err)
	}
	if _, err := shape.prepare(t, shape.source); err == nil || !strings.Contains(err.Error(), "released by an operator attestation") {
		t.Fatalf("attested receipt was replayable: %v", err)
	}
	next, err := shape.prepare(t, createMergeSource(t, shape.fixture, "attested-next", "feature/attested-next", "next.txt", "next\n"))
	if err != nil || next.Status != WorktreeMergePrepared {
		t.Fatalf("lane scan did not honour the attestation: %+v err=%v", next, err)
	}
}

//nolint:paralleltest // Installs the private gh executable through process-wide PATH and mutates WB_TEST_* with t.Setenv.
func TestE2EAttestedLandingRefusesAMergeCommitTheTargetLacks(t *testing.T) {
	shape := newAttestedE2EShape(t, false)
	if _, err := shape.attest(false); err == nil || !strings.Contains(err.Error(), "does not contain pull request") {
		t.Fatalf("attestation without the merge commit on target = %v", err)
	}
}

//nolint:paralleltest // Installs the private gh executable through process-wide PATH and mutates WB_TEST_* with t.Setenv.
func TestE2EAttestedLandingTamperedAcknowledgementKeepsTheLaneBlocked(t *testing.T) {
	shape := newAttestedE2EShape(t, true)
	ack, err := shape.attest(true)
	if err != nil {
		t.Fatal(err)
	}
	ack.Actor = "someone else"
	data, err := json.Marshal(ack)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ack.AcknowledgementPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := shape.prepare(t, shape.source); err == nil || !strings.Contains(err.Error(), "does not match receipt") {
		t.Fatalf("tampered attestation was honoured on replay: %v", err)
	}
}
