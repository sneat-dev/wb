//go:build e2e

package orchestrate

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/gitcli"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func TestE2ELandKeepCommitsRefusesFailedRewrittenHeadChecks(t *testing.T) { //nolint:paralleltest // newLandFixture owns provider environment with t.Setenv.
	fixture := newLandFixture(t, "feature/keep-failed-checks", "a.go", "b.go")
	if _, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{
		ProjectsRoot: fixture.projects, Operation: "keep-failed-checks", Branch: "feature/keep-failed-checks", BranchChosen: true, Resume: true,
		WorkLog: worktrees.WorkLogOptions{Model: "test-model"},
	}); err != nil {
		t.Fatal(err)
	}
	canonicalHead := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD"))
	fixture.writeState(t, "head-from-remote", "true")
	options := landOptions(fixture)
	options.MergeMethod = "squash"
	options.MergeMethodExplicit = true
	options.NoAutoMerge = true
	options.KeepCommits = []string{fixture.commitSHAs[0]}
	options.Reason = "retain the independently bisectable first commit"
	options.BuildCommand = []string{"sh", "-c", "exit 0"}
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)
	pushes := 0
	observed := &engineStageObservedRunner{Runner: defaultRunner, after: func(_ string, name string, args []string) error {
		want := []string{"push", "--force-with-lease=refs/heads/feature/keep-failed-checks:" + fixture.headSHA, "origin", "HEAD:refs/heads/feature/keep-failed-checks"}
		if name == "git" && reflect.DeepEqual(args, want) {
			pushes++
			fixture.writeState(t, "check-conclusion", "failure")
		}
		return nil
	}}
	options.git = gitcli.New(observed)
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if pushes != 1 || result.Outcome != LandFindings || result.RefusalCode != LandRefusalChecksFailed || result.HeadSHA == fixture.headSHA || result.BranchDeleted || result.AutoMergeArmed {
		t.Fatalf("pushes=%d result=%+v", pushes, result)
	}
	if result.Checks == nil || result.Checks.Status != githubchecks.PullRequestWaitFailed || result.Checks.Head != result.HeadSHA || !strings.HasPrefix(result.Reason, "the rewritten branch's own checks are not green: ") {
		t.Fatalf("wrong rewritten-head failure: %+v", result)
	}
	// #1106: the rewrite is a new head the review never saw, so there is no
	// resume command; the receipt asks for a fresh review naming it.
	if result.SanctionedCommand != "" || !strings.Contains(result.Reason, "fresh review") || !strings.Contains(result.Reason, "Reviewed-Head: "+result.HeadSHA) {
		t.Fatalf("retry command=%q reason=%q", result.SanctionedCommand, result.Reason)
	}
	if got := strings.TrimSpace(runEngineGit(t, fixture.canonical, "ls-remote", "origin", "refs/heads/feature/keep-failed-checks")); !strings.HasPrefix(got, result.HeadSHA+"\t") {
		t.Fatalf("rewritten branch not retained: %q", got)
	}
	if got := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD")); got != canonicalHead {
		t.Fatalf("canonical checkout changed: %q", got)
	}
	if log := fixture.ghLog(t); strings.Contains(log, "--method PUT") && strings.Contains(log, "/merge") {
		t.Fatalf("failed rewritten checks attempted merge: %s", log)
	}
}

// #1106: a rewritten head whose checks had not settled when the budget ran
// out has no resume command and no resume wording: the receipt names the new
// SHA and asks for a fresh review of it.
func TestE2ELandKeepCommitsAsksForAFreshReviewWhenRewrittenChecksArePending(t *testing.T) { //nolint:paralleltest // newLandFixture owns provider environment with t.Setenv.
	fixture := newLandFixture(t, "feature/keep-pending-checks", "a.go", "b.go")
	if _, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{
		ProjectsRoot: fixture.projects, Operation: "keep-pending-checks", Branch: "feature/keep-pending-checks", BranchChosen: true, Resume: true,
		WorkLog: worktrees.WorkLogOptions{Model: "test-model"},
	}); err != nil {
		t.Fatal(err)
	}
	fixture.writeState(t, "head-from-remote", "true")
	options := landOptions(fixture)
	options.Slice = 2 * time.Second
	options.MergeMethod = "squash"
	options.MergeMethodExplicit = true
	options.KeepCommits = []string{fixture.commitSHAs[0]}
	options.Reason = "retain the independently bisectable first commit"
	options.BuildCommand = []string{"sh", "-c", "exit 0"}
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)
	observed := &engineStageObservedRunner{Runner: defaultRunner, after: func(_ string, name string, args []string) error {
		if name == "git" && len(args) > 0 && args[0] == "push" {
			fixture.writeState(t, "check-pending", "1")
		}
		return nil
	}}
	options.git = gitcli.New(observed)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.RefusalCode != LandRefusalChecksPending || result.HeadSHA == fixture.headSHA {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.Checks == nil || strings.Contains(strings.ToLower(result.Checks.Reason), "resume") {
		t.Fatalf("checks.reason still prescribes a resume: %+v", result.Checks)
	}
	if result.SanctionedCommand != "" || strings.Contains(strings.ToLower(result.Reason), "resume") ||
		!strings.Contains(result.Reason, "had not settled") || !strings.Contains(result.Reason, "Reviewed-Head: "+result.HeadSHA) {
		t.Fatalf("command=%q reason=%q", result.SanctionedCommand, result.Reason)
	}
}
