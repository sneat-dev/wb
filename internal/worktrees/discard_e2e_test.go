//go:build e2e

package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
)

// discardGitHub answers the two open-pull-request queries a discard makes:
// pull requests with the branch as head, then with it as base.
func discardGitHub(head, base string) context.Context {
	return githubobserver.WithReader(context.Background(), githubobserver.Reader{
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			if strings.Contains(strings.Join(args, " "), "head=") {
				return githubobserver.CommandResponse{Stdout: []byte(head)}
			}
			return githubobserver.CommandResponse{Stdout: []byte(base)}
		},
	})
}

func noPullRequests() context.Context { return discardGitHub("[]", "[]") }

// discardLane creates a one-repository task with two commits pushed to its
// own origin branch.
func discardLane(t *testing.T, fixture *gitFixture, task string) CreateResult {
	t.Helper()
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: task, WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	lane := created[0]
	for _, name := range []string{"one.txt", "two.txt"} {
		writeDiscardFile(t, filepath.Join(lane.WorktreeDir, name), name)
		gitTest(t, lane.WorktreeDir, "add", name)
		gitTest(t, lane.WorktreeDir, "commit", "-m", "add "+name)
	}
	gitTest(t, lane.WorktreeDir, "push", "-u", "origin", lane.Branch)
	return lane
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardDryRunPrintsTheEvidenceAndDeletesNothing(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-plan")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "README.md"), "edited")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "scratch.txt"), "untracked")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")

	outcome, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-plan"})
	if err != nil || outcome.Applied || len(outcome.Repositories) != 1 {
		t.Fatalf("dry run = %+v, %v", outcome, err)
	}
	evidence := outcome.Repositories[0]
	if evidence.HeadSHA != head || evidence.RemoteSHA != head || evidence.UnmergedCommits != 2 ||
		evidence.Containment != "not contained" || evidence.BaseSHA == "" || evidence.DirtyCount != 2 ||
		strings.Join(evidence.DirtyFiles, ",") != "README.md,scratch.txt" || len(evidence.OpenPullRequests) != 0 ||
		evidence.TagRef != "" || outcome.Reason != DiscardReason {
		t.Fatalf("evidence = %+v", evidence)
	}
	if _, err := os.Stat(lane.WorktreeDir); err != nil {
		t.Fatalf("dry run removed the checkout: %v", err)
	}
	if remoteHeadForTest(t, fixture.canonical, lane.Branch) != head {
		t.Fatal("dry run changed the remote branch")
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardReportsAnAlreadyLandedSquashAsContained(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-squashed")
	for _, name := range []string{"one.txt", "two.txt"} {
		writeDiscardFile(t, filepath.Join(fixture.canonical, name), name)
	}
	gitTest(t, fixture.canonical, "add", "one.txt", "two.txt")
	gitTest(t, fixture.canonical, "commit", "-m", "squash of the lane")
	gitTest(t, fixture.canonical, "push", "origin", "main")

	outcome, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-squashed"})
	if err != nil || outcome.Repositories[0].Containment != "contained" || outcome.Repositories[0].UnmergedCommits != 2 {
		t.Fatalf("squash containment = %+v, %v", outcome, err)
	}
	if lane.Branch == "" {
		t.Fatal("lane has no branch")
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesAnOpenPullRequestAndDeletesNothing(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-open-pr")
	ctx := discardGitHub(`[{"number":7,"state":"open"}]`, `[{"number":9,"state":"open","base":{"ref":"`+lane.Branch+`"}}]`)

	outcome, err := Discard(ctx, DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-open-pr", Apply: true})
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "open pull request(s) #7, #9; close them first") {
		t.Fatalf("open pull request refusal = %v", err)
	}
	if outcome.Applied || strings.Join([]string{"7", "9"}, ",") != joinInts(outcome.Repositories[0].OpenPullRequests) {
		t.Fatalf("refused outcome = %+v", outcome)
	}
	if _, err := os.Stat(lane.WorktreeDir); err != nil {
		t.Fatalf("refused discard removed the checkout: %v", err)
	}
	if remoteHeadForTest(t, fixture.canonical, lane.Branch) == "" {
		t.Fatal("refused discard deleted the remote branch")
	}
}

func joinInts(values []int) string {
	labels := make([]string, len(values))
	for index, value := range values {
		labels[index] = strings.TrimPrefix(formatPullRequestNumbers([]int{value}), "#")
	}
	return strings.Join(labels, ",")
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardApplyDeletesADirtyCheckoutBothBranchesAndSealsTheClaim(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-dirty")
	pushed := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	// An unpushed commit puts the local head past origin: the remote is
	// deleted under a lease on its own SHA, not the local head.
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "three.txt"), "three")
	gitTest(t, lane.WorktreeDir, "add", "three.txt")
	gitTest(t, lane.WorktreeDir, "commit", "-m", "unpushed")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "README.md"), "dirty tracked")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "wip.txt"), "dirty untracked")
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

	outcome, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-dirty", Apply: true, Now: func() time.Time { return now }})
	if err != nil || !outcome.Applied || len(outcome.Repositories) != 1 {
		t.Fatalf("apply = %+v, %v", outcome, err)
	}
	evidence := outcome.Repositories[0]
	if evidence.RemoteSHA != pushed || !evidence.Applied || !evidence.WorktreeGone || !evidence.BranchDeleted || !evidence.RemoteDeleted || evidence.DirtyCount != 2 {
		t.Fatalf("applied evidence = %+v", evidence)
	}
	if _, err := os.Stat(lane.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("dirty checkout survived: %v", err)
	}
	if exists, err := localBranchExists(context.Background(), fixture.canonical, lane.Branch); err != nil || exists {
		t.Fatalf("local branch exists=%t err=%v", exists, err)
	}
	if head := remoteHeadForTest(t, fixture.canonical, lane.Branch); head != "" {
		t.Fatalf("remote branch survived at %s", head)
	}
	var audit discardAudit
	readDiscardJSON(t, evidence.AuditPath, &audit)
	if audit.Reason != DiscardReason || audit.Task != "discard-dirty" || audit.Evidence.HeadSHA != evidence.HeadSHA || !audit.RecordedAt.Equal(now) {
		t.Fatalf("audit = %+v", audit)
	}
	var report DiscardOutcome
	readDiscardJSON(t, outcome.ReportPath, &report)
	if !report.Applied || !strings.HasPrefix(filepath.Base(outcome.ReportPath), "20261220T090000") {
		t.Fatalf("report %s = %+v", outcome.ReportPath, report)
	}
	terminal := discardTerminal(t, fixture, "discard-dirty")
	if terminal["worktree_disposition"] != "discarded" || terminal["final_commit"] != evidence.HeadSHA || terminal["dirty_capture"] != nil {
		t.Fatalf("sealed terminal = %v", terminal)
	}
}

func readDiscardJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, value); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// discardTerminal reads the one sealed terminal of the task's Work Log run;
// the run directory and its event logs stay in place.
func discardTerminal(t *testing.T, fixture *gitFixture, task string) map[string]any {
	t.Helper()
	runs, err := filepath.Glob(filepath.Join(fixture.home, "worklogs", task, "runs", "*", "terminals", "*.json"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("terminals = %v, %v", runs, err)
	}
	var terminal map[string]any
	readDiscardJSON(t, runs[0], &terminal)
	return terminal
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardLeaseRefusesARemoteThatMovedBeforeThePush(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-lease")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	moved := gitTestOutput(t, fixture.canonical, "commit-tree", head+"^{tree}", "-p", head, "-m", "moved")

	_, err := Discard(noPullRequests(), DiscardOptions{
		ProjectsRoot: fixture.projectsRoot, Task: "discard-lease", Apply: true,
		beforeRemoteDelete: func(string) {
			gitTest(t, fixture.canonical, "push", "origin", moved+":refs/heads/"+lane.Branch)
		},
	})
	if err == nil || !strings.Contains(err.Error(), "delete discarded remote branch") {
		t.Fatalf("moved remote error = %v", err)
	}
	if got := remoteHeadForTest(t, fixture.canonical, lane.Branch); got != moved {
		t.Fatalf("moved remote = %s, want %s", got, moved)
	}
	if _, err := os.Stat(lane.WorktreeDir); err != nil {
		t.Fatalf("lease refusal removed the checkout: %v", err)
	}
	// Rerunning prints the moved SHA as the new evidence and finishes the job
	// under a lease on it.
	rerun, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-lease", Apply: true})
	if err != nil || !rerun.Applied || rerun.Repositories[0].RemoteSHA != moved || !rerun.Repositories[0].RemoteDeleted {
		t.Fatalf("rerun after the lease refusal = %+v, %v", rerun, err)
	}
	if got := remoteHeadForTest(t, fixture.canonical, lane.Branch); got != "" {
		t.Fatalf("remote survived the rerun at %s", got)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesARemoteThatMovedAfterItsEvidencePrinted(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-moved")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	moved := gitTestOutput(t, fixture.canonical, "commit-tree", head+"^{tree}", "-p", head, "-m", "moved")
	ports := productionDiscardPorts()
	abort := ports.abort
	ports.abort = func(ctx context.Context, options AbortOptions) ([]AbortResult, error) {
		if options.Apply {
			gitTest(t, fixture.canonical, "push", "origin", moved+":refs/heads/"+lane.Branch)
		}
		return abort(ctx, options)
	}

	_, err := discardWithPorts(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-moved", Apply: true}, ports)
	if err == nil || !strings.Contains(err.Error(), "the SHA printed as evidence") {
		t.Fatalf("moved remote error = %v", err)
	}
	if _, err := os.Stat(lane.WorktreeDir); err != nil {
		t.Fatalf("refusal removed the checkout: %v", err)
	}
	if projection, err := readWorkLogProjection(lane.WorktreeDir); err != nil || projection.Lifecycle != "active" {
		t.Fatalf("refusal sealed the claim: %+v, %v", projection, err)
	}
}

var retiredTagPattern = regexp.MustCompile(`^refs/tags/retired/20261220-discard-tag-[0-9a-f]{12}$`)

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardKeepTagPushesARetiredTagAtTheHeadBeforeDeleting(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-tag")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	now := func() time.Time { return time.Date(2026, 12, 20, 23, 0, 0, 0, time.UTC) }

	plan, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-tag", KeepTag: true, Now: now})
	if err != nil || !retiredTagPattern.MatchString(plan.Repositories[0].TagRef) || plan.Repositories[0].TagPushed {
		t.Fatalf("tag plan = %+v, %v", plan, err)
	}
	outcome, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-tag", KeepTag: true, Apply: true, Now: now})
	if err != nil || !outcome.Repositories[0].TagPushed || outcome.Repositories[0].TagRef != plan.Repositories[0].TagRef {
		t.Fatalf("tag apply = %+v, %v", outcome, err)
	}
	tagged := gitTestOutput(t, fixture.canonical, "ls-remote", "origin", outcome.Repositories[0].TagRef)
	if !strings.HasPrefix(tagged, head+"\t") {
		t.Fatalf("retired tag = %q, want %s", tagged, head)
	}
	if remoteHeadForTest(t, fixture.canonical, lane.Branch) != "" {
		t.Fatal("remote branch survived")
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardKeepTagReusesATagAnInterruptedRunPushedOnAnotherDay(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-retag")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	earlier := "refs/tags/retired/20261219-discard-retag-" + shortSHA(head)
	gitTest(t, fixture.canonical, "push", "origin", head+":"+earlier)
	// Neither a tag of another head nor one with a malformed date is reused.
	gitTest(t, fixture.canonical, "push", "origin", head+"^:refs/tags/retired/20261218-discard-retag-"+shortSHA(head))
	gitTest(t, fixture.canonical, "push", "origin", head+":refs/tags/retired/yesterday-discard-retag-"+shortSHA(head))

	plan, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-retag", KeepTag: true})
	if err != nil || plan.Repositories[0].TagRef != earlier || !plan.Repositories[0].TagPushed {
		t.Fatalf("reused tag plan = %+v, %v", plan, err)
	}
	if lane.Branch == "" {
		t.Fatal("lane has no branch")
	}
}

// discardTwoRepositoryTask creates one task across acme/app and acme/storage.
func discardTwoRepositoryTask(t *testing.T, task string) (*gitFixture, []CreateResult, string) {
	t.Helper()
	fixture := newGitFixture(t)
	storage := filepath.Join(fixture.projectsRoot, "acme", "storage")
	gitTest(t, filepath.Dir(storage), "clone", fixture.remote, storage)
	configureGitUser(t, storage)
	created, err := Create(context.Background(), []string{"acme/app", "acme/storage"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: task, WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil || len(created) != 2 {
		t.Fatalf("create = %+v, %v", created, err)
	}
	for _, lane := range created {
		writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "lane.txt"), lane.Repository)
		gitTest(t, lane.WorktreeDir, "add", "lane.txt")
		gitTest(t, lane.WorktreeDir, "commit", "-m", "lane work")
	}
	return fixture, created, storage
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardDeletesACoordinatedTaskInEveryRepository(t *testing.T) {
	fixture, created, storage := discardTwoRepositoryTask(t, "discard-pair")
	outcome, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-pair", Apply: true})
	if err != nil || !outcome.Applied || len(outcome.Repositories) != 2 {
		t.Fatalf("coordinated apply = %+v, %v", outcome, err)
	}
	for index, lane := range created {
		evidence := outcome.Repositories[index]
		if !evidence.Applied || evidence.UnmergedCommits != 1 || evidence.AuditPath == "" {
			t.Fatalf("%s evidence = %+v", lane.Repository, evidence)
		}
		canonical := fixture.canonical
		if lane.Repository == "acme/storage" {
			canonical = storage
		}
		if exists, err := localBranchExists(context.Background(), canonical, lane.Branch); err != nil || exists {
			t.Fatalf("%s branch exists=%t err=%v", lane.Repository, exists, err)
		}
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesTheWholeCoordinatedTaskWhenOneRepositoryRefuses(t *testing.T) {
	fixture, created, _ := discardTwoRepositoryTask(t, "discard-pair-refused")
	ports := productionDiscardPorts()
	ports.openPRs = func(_ context.Context, _, repository, _ string) ([]int, error) {
		if repository == "acme/storage" {
			return []int{12}, nil
		}
		return nil, nil
	}
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-pair-refused", Apply: true}, ports)
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || len(refused.Refusals) != 1 || !strings.HasPrefix(refused.Refusals[0], "acme/storage: ") || outcome.Applied {
		t.Fatalf("partial refusal = %+v, %v", outcome, err)
	}
	for _, lane := range created {
		if _, err := os.Stat(lane.WorktreeDir); err != nil {
			t.Fatalf("%s was removed although the task was refused: %v", lane.Repository, err)
		}
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardResumesAnInterruptedApplyAndThenReportsItDone(t *testing.T) {
	fixture := newGitFixture(t)
	lane := discardLane(t, fixture, "discard-resume")
	injected := errors.New("interrupted after the checkout was removed")
	first, err := Discard(noPullRequests(), DiscardOptions{
		ProjectsRoot: fixture.projectsRoot, Task: "discard-resume", Apply: true,
		afterWorktreeRemoval: func(string) error { return injected },
	})
	if !errors.Is(err, injected) || first.Applied || !first.Repositories[0].WorktreeGone || first.Repositories[0].BranchDeleted {
		t.Fatalf("interrupted apply = %+v, %v", first, err)
	}
	if exists, err := localBranchExists(context.Background(), fixture.canonical, lane.Branch); err != nil || !exists {
		t.Fatalf("interrupted branch exists=%t err=%v", exists, err)
	}

	plan, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-resume"})
	if err != nil || !plan.Repositories[0].Resuming {
		t.Fatalf("resume plan = %+v, %v", plan, err)
	}
	resumed, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-resume", Apply: true})
	if err != nil || !resumed.Applied || !resumed.Repositories[0].Applied || !resumed.Repositories[0].BranchDeleted {
		t.Fatalf("resumed apply = %+v, %v", resumed, err)
	}
	if exists, err := localBranchExists(context.Background(), fixture.canonical, lane.Branch); err != nil || exists {
		t.Fatalf("resumed branch exists=%t err=%v", exists, err)
	}

	again, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-resume", Apply: true})
	if err != nil || !again.AlreadyDiscarded || again.Applied {
		t.Fatalf("rerun after completion = %+v, %v", again, err)
	}
	_, err = Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "never-created"})
	if err == nil || err.Error() != `WB worktree task "never-created" was not found` {
		t.Fatalf("unknown task error = %v", err)
	}
}
