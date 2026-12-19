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

// landPromotionFixture makes the land fixture's pull request a promotion
// whose commits carry no lane merge, with injected review reads.
func landPromotionFixture(t *testing.T) (*landFixture, PullRequestLandOptions) {
	t.Helper()
	fixture := newLandFixture(t, "public-demo", "go.mod", "go.sum")
	fixture.writeState(t, "base-sha", fixture.baseSHA)
	fixture.writeState(t, "body", jsonEscapedBody(promoteMarker+"\nPromotes public-demo into main."))
	// The commits as GitHub lists them, with parents, so the walk runs.
	commits := make([]map[string]any, 0, len(fixture.commitSHAs))
	previous := fixture.baseSHA
	for _, sha := range fixture.commitSHAs {
		commits = append(commits, map[string]any{"sha": sha, "commit": map[string]string{"message": "fix\n\nbody"},
			"parents": []map[string]string{{"sha": previous}}})
		previous = sha
	}
	encoded, err := json.Marshal(commits)
	if err != nil {
		t.Fatal(err)
	}
	fixture.writeState(t, "commits", string(encoded))
	review := "**Review by opus@codex@delta-reviewer**\nVERDICT: blockers=0 majors=0 minors=0 land=yes\nReviewed-Head: " + fixture.headSHA + "\n"
	ports := &promoteLandingPorts{
		comment: func(context.Context, string, int64) (IssueComment, error) {
			return IssueComment{Body: review, PullRequest: 7}, nil
		},
		review:   &fakeCommitComments{comments: map[int64]CommitComment{}},
		contains: func(context.Context, string, string, string) (bool, string) { return true, "" },
		operator: func() ReviewerIdentity {
			return ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
		},
		mergeMethod: func(context.Context, string) (string, error) { return "merge", nil },
	}
	opts := landOptions(fixture)
	opts.promotePorts = ports
	return fixture, opts
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandRefusesAPromotionWithoutAFreshReview(t *testing.T) {
	_, opts := landPromotionFixture(t)
	result, err := LandPullRequest(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != LandRefusalBatchDeltaUnreviewed {
		t.Fatalf("outcome = %s/%s (%s)", result.Outcome, result.RefusalCode, result.Reason)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandRefusesAPromotionWhoseReviewSaysLandNo(t *testing.T) {
	fixture, opts := landPromotionFixture(t)
	opts.ApprovedBy = "https://github.com/acme/app/pull/7#issuecomment-2"
	opts.promotePorts.comment = func(context.Context, string, int64) (IssueComment, error) {
		return IssueComment{Body: "**Review by opus@codex@delta-reviewer**\nVERDICT: blockers=0 majors=0 land=no\nReviewed-Head: " + fixture.headSHA + "\n", PullRequest: 7}, nil
	}
	result, err := LandPullRequest(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != LandRefusalBatchDeltaUnreviewed || !strings.Contains(result.Reason, "VERDICT") {
		t.Fatalf("outcome = %s/%s (%s)", result.Outcome, result.RefusalCode, result.Reason)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandLandsAReviewedPromotion(t *testing.T) {
	fixture, opts := landPromotionFixture(t)
	opts.ApprovedBy = "https://github.com/acme/app/pull/7#issuecomment-2"
	result, err := LandPullRequest(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.Promotion == nil || result.Evidence["promotion"] == "" {
		t.Fatalf("outcome = %s (%s: %s), promotion = %+v", result.Outcome, result.RefusalCode, result.Reason, result.Promotion)
	}
	// The integration branch outlives its promotion.
	if result.BranchDeleted || result.HeadRetained == "" {
		t.Fatalf("promotion head was retired: deleted=%v retained=%q", result.BranchDeleted, result.HeadRetained)
	}
	assertRemoteBranchKept(t, fixture, "public-demo")
}

func assertRemoteBranchKept(t *testing.T, fixture *landFixture, branch string) {
	t.Helper()
	if output, err := runGitAllowFail(defaultRunner, fixture.canonical, "ls-remote", "origin", "refs/heads/"+branch); err != nil {
		t.Fatal(err)
	} else if strings.TrimSpace(output) == "" {
		t.Fatalf("remote branch %s was deleted", branch)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandKeepsAHeadBranchThatPullRequestsTarget(t *testing.T) {
	fixture := newLandFixture(t, "public-demo", "go.mod", "go.sum")
	fixture.writeState(t, "open-onto", `[{"number":9}]`)
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.BranchDeleted || !strings.Contains(result.HeadRetained, "pull requests have targeted it") {
		t.Fatalf("outcome = %s (%s: %s) deleted=%v retained=%q", result.Outcome, result.RefusalCode, result.Reason, result.BranchDeleted, result.HeadRetained)
	}
	assertRemoteBranchKept(t, fixture, "public-demo")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandKeepsAHeadBranchCarryingLaneMerges(t *testing.T) {
	fixture := newLandFixture(t, "public-demo", "go.mod", "go.sum")
	commits, err := json.Marshal([]map[string]any{{"sha": fixture.headSHA, "commit": map[string]string{
		"message": "Merge main into public-demo\n\nWb-Refresh: main@" + fixture.baseSHA + "\nWb-Merged-By: opus@claude-code@op"}}})
	if err != nil {
		t.Fatal(err)
	}
	fixture.writeState(t, "commits", string(commits))
	result, landErr := LandPullRequest(context.Background(), landOptions(fixture))
	if landErr != nil {
		t.Fatal(landErr)
	}
	if result.Outcome != LandSuccess || result.BranchDeleted || !strings.Contains(result.HeadRetained, "refresh merge") {
		t.Fatalf("outcome = %s (%s: %s) deleted=%v retained=%q", result.Outcome, result.RefusalCode, result.Reason, result.BranchDeleted, result.HeadRetained)
	}
	assertRemoteBranchKept(t, fixture, "public-demo")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandFailsWhenThePromotionHistoryCannotBeRead(t *testing.T) {
	_, opts := landPromotionFixture(t)
	opts.ApprovedBy = "https://github.com/acme/app/pull/7#issuecomment-2"
	opts.promotePorts.contains = func(context.Context, string, string, string) (bool, string) { return false, "502" }
	if _, err := LandPullRequest(context.Background(), opts); err == nil {
		t.Fatal("a failed history read was swallowed")
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandRefusesAPromotionBehindItsTarget(t *testing.T) {
	fixture, opts := landPromotionFixture(t)
	opts.ApprovedBy = "https://github.com/acme/app/pull/7#issuecomment-2"
	opts.promotePorts.contains = func(_ context.Context, _, ancestor, _ string) (bool, string) { return ancestor != fixture.baseSHA, "" }
	result, err := LandPullRequest(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != LandRefusalBatchBehindTarget {
		t.Fatalf("outcome = %s/%s (%s)", result.Outcome, result.RefusalCode, result.Reason)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandKeepsTheHeadWhenItsUseCannotBeDecoded(t *testing.T) {
	fixture := newLandFixture(t, "feature/x", "go.mod", "go.sum")
	fixture.writeState(t, "open-onto", "not json")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.BranchDeleted || !strings.Contains(result.HeadRetained, "could not be listed") {
		t.Fatalf("outcome = %s deleted=%v retained=%q", result.Outcome, result.BranchDeleted, result.HeadRetained)
	}
	assertRemoteBranchKept(t, fixture, "feature/x")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandKeepsTheHeadWhenItsUseCannotBeListed(t *testing.T) {
	fixture := newLandFixture(t, "feature/x", "go.mod", "go.sum")
	fixture.writeState(t, "open-onto-fail", "1")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.BranchDeleted || !strings.Contains(result.HeadRetained, "could not be listed") {
		t.Fatalf("outcome = %s deleted=%v retained=%q", result.Outcome, result.BranchDeleted, result.HeadRetained)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandResumingAnAlreadyMergedPromotionKeepsItsHead(t *testing.T) {
	// A merge queue merges after wb pr land returned; the resume sees the pull
	// request already merged and finishes the tail without the gate.
	fixture, opts := landPromotionFixture(t)
	fixture.writeState(t, "merged", "true")
	result, err := LandPullRequest(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.Evidence["recovery"] == "" || result.BranchDeleted || !strings.Contains(result.HeadRetained, "promotion") {
		t.Fatalf("outcome = %s (%s: %s) deleted=%v retained=%q", result.Outcome, result.RefusalCode, result.Reason, result.BranchDeleted, result.HeadRetained)
	}
	assertRemoteBranchKept(t, fixture, "public-demo")
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandResumeKeepsTheHeadWhenItsCommitsCannotBeRead(t *testing.T) {
	fixture := newLandFixture(t, "feature/x", "go.mod", "go.sum")
	fixture.writeState(t, "merged", "true")
	fixture.writeState(t, "commits", "not json")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.BranchDeleted || !strings.Contains(result.HeadRetained, "commits could not be read") {
		t.Fatalf("outcome = %s (%s: %s) deleted=%v retained=%q", result.Outcome, result.RefusalCode, result.Reason, result.BranchDeleted, result.HeadRetained)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandResumeRetiresAnOrdinaryHead(t *testing.T) {
	fixture := newLandFixture(t, "feature/x", "go.mod", "go.sum")
	fixture.writeState(t, "merged", "true")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || !result.BranchDeleted || result.HeadRetained != "" {
		t.Fatalf("outcome = %s (%s: %s) deleted=%v retained=%q", result.Outcome, result.RefusalCode, result.Reason, result.BranchDeleted, result.HeadRetained)
	}
}

//nolint:paralleltest // Native Land fixture sets WB_PROJECTS_ROOT and installs the process-wide GH/PATH shim.
func TestE2ELandAPromotionWithADirtyIntegrationWorktreeKeepsIt(t *testing.T) {
	fixture, opts := landPromotionFixture(t)
	opts.ApprovedBy = "https://github.com/acme/app/pull/7#issuecomment-2"
	opts.Keep = false // the default: landing retires what it may
	created, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{ProjectsRoot: fixture.projects,
		Operation: "integration", Branch: "public-demo", BranchChosen: true, Resume: true, WorkLog: worktrees.WorkLogOptions{Model: "unknown"}})
	if err != nil || len(created) != 1 {
		t.Fatal(created, err)
	}
	dirty := filepath.Join(created[0].WorktreeDir, "in-progress.txt")
	if err := os.WriteFile(dirty, []byte("work in progress\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	view := orchCovPullRequestView(t, `{"head":{"ref":"public-demo","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`)
	view.Head.SHA = fixture.headSHA
	if got := preflightLandingCleanup(context.Background(), opts, view, "7", false); got == nil || got.code != "cleanup-blocked-dirty" {
		t.Fatalf("the fixture's integration worktree is not dirty to the preflight: %+v", got)
	}
	result, err := LandPullRequest(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess || result.HeadRetained == "" || len(result.CleanedTasks) != 0 {
		t.Fatalf("outcome = %s (%s: %s) retained=%q cleaned=%v", result.Outcome, result.RefusalCode, result.Reason, result.HeadRetained, result.CleanedTasks)
	}
	if _, err := os.Stat(dirty); err != nil {
		t.Fatalf("the integration worktree's work was not kept: %v", err)
	}
}
