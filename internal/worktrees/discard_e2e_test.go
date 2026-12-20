//go:build e2e

package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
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

// relocateDiscardRemote moves a fixture's bare remote to a path that names
// owner/repository, which the discard's origin identity check requires.
func relocateDiscardRemote(t *testing.T, fixture *gitFixture, canonical, repository string) string {
	t.Helper()
	target := filepath.Join(filepath.Dir(fixture.remote), "remotes", repository+".git")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, filepath.Dir(target), "clone", "--bare", "--quiet", fixture.remote, target)
	gitTest(t, canonical, "remote", "set-url", "origin", target)
	return target
}

// advanceDiscardMain pushes a commit to origin/main from another clone, so
// the canonical clone lacks it and the evidence must fetch it.
func advanceDiscardMain(t *testing.T, fixture *gitFixture) {
	t.Helper()
	other := filepath.Join(t.TempDir(), "other")
	gitTest(t, filepath.Dir(other), "clone", "--quiet", fixture.remote, other)
	configureGitUser(t, other)
	gitTest(t, other, "commit", "--allow-empty", "-m", "main moves elsewhere")
	gitTest(t, other, "push", "origin", "main")
}

func newDiscardFixture(t *testing.T) *gitFixture {
	t.Helper()
	fixture := newGitFixture(t)
	fixture.remote = relocateDiscardRemote(t, fixture, fixture.canonical, "acme/app")
	return fixture
}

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

func discardCommit(t *testing.T, worktree, name string) string {
	t.Helper()
	writeDiscardFile(t, filepath.Join(worktree, name), name)
	gitTest(t, worktree, "add", name)
	gitTest(t, worktree, "commit", "-m", "add "+name)
	return gitTestOutput(t, worktree, "rev-parse", "HEAD")
}

func discardDryRun(t *testing.T, ctx context.Context, fixture *gitFixture, task string) DiscardOutcome {
	t.Helper()
	outcome, err := Discard(ctx, DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: task})
	if err != nil || outcome.Applied || outcome.Plan == "" {
		t.Fatalf("dry run = %+v, %v", outcome, err)
	}
	return outcome
}

func discardApply(ctx context.Context, fixture *gitFixture, task, plan string, adjust ...func(*DiscardOptions)) (DiscardOutcome, error) {
	options := DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: task, Apply: true, Plan: plan,
		Actor: DiscardActor{Session: "wbs-test", Model: "test-model", Runtime: "test-runtime", Machine: "test-host"}}
	for _, change := range adjust {
		change(&options)
	}
	return Discard(ctx, options)
}

// snapshotDiscardState hashes every file under the given roots, so a test
// can prove a dry run wrote nothing.
func snapshotDiscardState(t *testing.T, roots ...string) map[string]string {
	t.Helper()
	snapshot := map[string]string{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if entry.IsDir() {
				snapshot[path] = "dir " + info.Mode().String()
				return nil
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(content)
			snapshot[path] = info.Mode().String() + " " + hex.EncodeToString(sum[:])
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return snapshot
}

func diffDiscardSnapshots(before, after map[string]string) []string {
	var changes []string
	for path, value := range before {
		if after[path] != value {
			changes = append(changes, "changed or removed "+path)
		}
	}
	for path := range after {
		if _, found := before[path]; !found {
			changes = append(changes, "added "+path)
		}
	}
	sort.Strings(changes)
	return changes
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

// discardTerminals reads the task's sealed Work Log terminals; the run
// directory and its event logs stay in place.
func discardTerminals(t *testing.T, fixture *gitFixture, task string) []map[string]any {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(fixture.home, "worklogs", task, "runs", "*", "terminals", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	terminals := make([]map[string]any, 0, len(paths))
	for _, path := range paths {
		var terminal map[string]any
		readDiscardJSON(t, path, &terminal)
		terminals = append(terminals, terminal)
	}
	return terminals
}

func assertDiscardUntouched(t *testing.T, fixture *gitFixture, lane CreateResult, remote string) {
	t.Helper()
	if _, err := os.Stat(lane.WorktreeDir); err != nil {
		t.Fatalf("the checkout was removed: %v", err)
	}
	if got := remoteHeadForTest(t, fixture.canonical, lane.Branch); got != remote {
		t.Fatalf("origin/%s = %q, want %q", lane.Branch, got, remote)
	}
	if exists, err := localBranchExists(context.Background(), fixture.canonical, lane.Branch); err != nil || !exists {
		t.Fatalf("local branch exists=%t err=%v", exists, err)
	}
	for _, terminal := range discardTerminals(t, fixture, "*") {
		if terminal["worktree"] == lane.WorktreeDir {
			t.Fatalf("the claim was sealed: %v", terminal)
		}
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardDryRunPrintsTheEvidenceAndWritesNothing(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-plan")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, ".gitignore"), "*.env\n")
	gitTest(t, lane.WorktreeDir, "add", ".gitignore")
	gitTest(t, lane.WorktreeDir, "commit", "-m", "ignore env files")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "README.md"), "edited")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "scratch.txt"), "untracked")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "local.env"), "SECRET=1")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	pushed := remoteHeadForTest(t, fixture.canonical, lane.Branch)
	// Push main ahead so the base fetch has objects to bring in.
	advanceDiscardMain(t, fixture)
	roots := []string{filepath.Join(fixture.canonical, ".git"), lane.WorktreeDir, fixture.home}
	before := snapshotDiscardState(t, roots...)

	outcome := discardDryRun(t, noPullRequests(), fixture, "discard-plan")
	for _, keepTag := range []bool{true} {
		if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-plan", KeepTag: keepTag}); err != nil {
			t.Fatal(err)
		}
	}

	if changes := diffDiscardSnapshots(before, snapshotDiscardState(t, roots...)); len(changes) != 0 {
		t.Fatalf("the dry run wrote to the canonical clone, checkout or WB state:\n%s", strings.Join(changes, "\n"))
	}
	evidence := outcome.Repositories[0]
	if evidence.HeadSHA != head || evidence.RemoteSHA != pushed || evidence.UnmergedCommits != 3 ||
		evidence.Containment != "not contained" || evidence.BaseSHA == "" || evidence.DirtyCount != 2 ||
		strings.Join(evidence.DirtyFiles, ",") != "README.md,scratch.txt" || evidence.IgnoredCount != 1 ||
		strings.Join(evidence.IgnoredFiles, ",") != "local.env" || evidence.RemoteURL != fixture.remote ||
		evidence.WorkLogClaim == "" || len(evidence.OpenPullRequests) != 0 || evidence.TagRef != "" || outcome.Reason != DiscardReason {
		t.Fatalf("evidence = %+v", evidence)
	}
	if again := discardDryRun(t, noPullRequests(), fixture, "discard-plan"); again.Plan != outcome.Plan {
		t.Fatalf("an unchanged task digests differently: %s then %s", outcome.Plan, again.Plan)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardApplyNeedsTheDryRunPlan(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-unplanned")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	for _, plan := range []string{"", "0000000000000000"} {
		_, err := discardApply(noPullRequests(), fixture, "discard-unplanned", plan)
		var planErr *DiscardPlanError
		if !errors.As(err, &planErr) || planErr.Want != plan {
			t.Fatalf("apply with plan %q = %v", plan, err)
		}
	}
	assertDiscardUntouched(t, fixture, lane, head)
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardApplyDeletesADirtyCheckoutBothBranchesAndSealsTheClaimLast(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-dirty")
	pushed := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	// An unpushed commit puts the local head past origin: the remote is
	// deleted under a lease on its own SHA, not the local head.
	head := discardCommit(t, lane.WorktreeDir, "three.txt")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "README.md"), "dirty tracked")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "wip.txt"), "dirty untracked")
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-dirty")
	announced := false

	outcome, err := discardApply(noPullRequests(), fixture, "discard-dirty", plan.Plan, func(options *DiscardOptions) {
		options.Now = func() time.Time { return now }
		options.Announce = func(bound DiscardOutcome) error {
			// The evidence is announced before anything is deleted.
			if _, statErr := os.Stat(lane.WorktreeDir); statErr != nil || remoteHeadForTest(t, fixture.canonical, lane.Branch) != pushed {
				t.Errorf("something was deleted before the announcement: %v", statErr)
			}
			announced = bound.Repositories[0].RemoteSHA == pushed
			return nil
		}
	})
	if err != nil || !outcome.Applied || !outcome.Completed || len(outcome.Repositories) != 1 || !announced {
		t.Fatalf("apply = %+v, %v (announced %t)", outcome, err, announced)
	}
	evidence := outcome.Repositories[0]
	if evidence.RemoteSHA != pushed || evidence.HeadSHA != head || !evidence.RemoteDeleted || !evidence.WorktreeGone ||
		!evidence.BranchDeleted || !evidence.Sealed || evidence.DirtyCount != 2 {
		t.Fatalf("applied evidence = %+v", evidence)
	}
	if _, err := os.Stat(lane.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("dirty checkout survived: %v", err)
	}
	if exists, err := localBranchExists(context.Background(), fixture.canonical, lane.Branch); err != nil || exists {
		t.Fatalf("local branch exists=%t err=%v", exists, err)
	}
	if remote := remoteHeadForTest(t, fixture.canonical, lane.Branch); remote != "" {
		t.Fatalf("remote branch survived at %s", remote)
	}
	if want := filepath.Join(fixture.home, "founder-discards", "discard-dirty", "audit", "acme", "app"); filepath.Dir(evidence.AuditPath) != want {
		t.Fatalf("audit path %s is not under %s", evidence.AuditPath, want)
	}
	var audit discardAudit
	readDiscardJSON(t, evidence.AuditPath, &audit)
	if audit.Reason != DiscardReason || audit.Task != "discard-dirty" || audit.Plan != plan.Plan || audit.Evidence.HeadSHA != head ||
		audit.Actor.Machine != "test-host" || audit.Actor.Session != "wbs-test" || !audit.RecordedAt.Equal(now) {
		t.Fatalf("audit = %+v", audit)
	}
	var completion DiscardOutcome
	readDiscardJSON(t, outcome.CompletionPath, &completion)
	if !completion.Completed || completion.Actor == nil || completion.Actor.Model != "test-model" {
		t.Fatalf("completion %s = %+v", outcome.CompletionPath, completion)
	}
	var report DiscardOutcome
	readDiscardJSON(t, outcome.ReportPath, &report)
	if !report.Applied || !strings.HasPrefix(filepath.Base(outcome.ReportPath), "20261220T090000") {
		t.Fatalf("report %s = %+v", outcome.ReportPath, report)
	}
	terminals := discardTerminals(t, fixture, "discard-dirty")
	if len(terminals) != 1 || terminals[0]["worktree_disposition"] != "discarded" || terminals[0]["final_commit"] != head || terminals[0]["dirty_capture"] != nil {
		t.Fatalf("sealed terminals = %v", terminals)
	}
	rerun, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-dirty"})
	if err != nil || !rerun.AlreadyDiscarded {
		t.Fatalf("rerun = %+v, %v", rerun, err)
	}
	if again, err := discardApply(noPullRequests(), fixture, "discard-dirty", plan.Plan); err != nil || !again.AlreadyDiscarded || again.Completed {
		t.Fatalf("apply rerun = %+v, %v", again, err)
	}
}

// Opus probe P1: the dry run printed one remote SHA; someone pushed and the
// lane committed again before the separate apply invocation.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesAnApplyWhoseEvidenceMovedAfterTheDryRun(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-moved")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-moved")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	moved := gitTestOutput(t, fixture.canonical, "commit-tree", head+"^{tree}", "-p", head, "-m", "pushed after the dry run")
	gitTest(t, fixture.canonical, "push", "origin", moved+":refs/heads/"+lane.Branch)
	discardCommit(t, lane.WorktreeDir, "late.txt")

	_, err := discardApply(noPullRequests(), fixture, "discard-moved", plan.Plan)
	var planErr *DiscardPlanError
	if !errors.As(err, &planErr) || planErr.Want != plan.Plan || planErr.Got == plan.Plan || !strings.Contains(err.Error(), "dry-run again") {
		t.Fatalf("apply = %v", err)
	}
	assertDiscardUntouched(t, fixture, lane, moved)
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardLeaseRefusesARemoteThatMovesAfterPreflightAndNeedsANewDryRun(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-lease")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	moved := gitTestOutput(t, fixture.canonical, "commit-tree", head+"^{tree}", "-p", head, "-m", "moved during apply")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-lease")

	_, err := discardApply(noPullRequests(), fixture, "discard-lease", plan.Plan, func(options *DiscardOptions) {
		options.beforeRemoteDelete = func(string) {
			gitTest(t, fixture.canonical, "push", "origin", moved+":refs/heads/"+lane.Branch)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "under its lease on "+head) {
		t.Fatalf("apply = %v, want a lease refusal on %s", err, head)
	}
	assertDiscardUntouched(t, fixture, lane, moved)
	// The old plan no longer applies; only a new dry run can authorize the
	// moved remote.
	var planErr *DiscardPlanError
	if _, err := discardApply(noPullRequests(), fixture, "discard-lease", plan.Plan); !errors.As(err, &planErr) {
		t.Fatalf("rerun with the old plan = %v", err)
	}
	// Opus probe P2: nothing was sealed, so a lane that commits again after
	// the refusal is discarded at its new head by a new plan.
	newHead := discardCommit(t, lane.WorktreeDir, "after-refusal.txt")
	fresh := discardDryRun(t, noPullRequests(), fixture, "discard-lease")
	if fresh.Repositories[0].RemoteSHA != moved || fresh.Repositories[0].HeadSHA != newHead {
		t.Fatalf("new dry run = %+v, want remote %s and head %s", fresh.Repositories[0], moved, newHead)
	}
	if outcome, err := discardApply(noPullRequests(), fixture, "discard-lease", fresh.Plan); err != nil || !outcome.Completed {
		t.Fatalf("apply of the new plan = %+v, %v", outcome, err)
	}
	if terminals := discardTerminals(t, fixture, "discard-lease"); len(terminals) != 1 || terminals[0]["final_commit"] != newHead {
		t.Fatalf("terminals = %v, want one sealed at %s", terminals, newHead)
	}
	if remote := remoteHeadForTest(t, fixture.canonical, lane.Branch); remote != "" {
		t.Fatalf("remote survived at %s", remote)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesAnOpenPullRequestAndDeletesNothing(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-pr")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	ctx := discardGitHub(`[{"number":7,"state":"open"}]`, `[{"number":9,"state":"open","base":{"ref":"`+lane.Branch+`"}}]`)

	outcome, err := Discard(ctx, DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-pr"})
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || len(outcome.Repositories) != 1 || !strings.Contains(outcome.Repositories[0].Refusal, "close them first") {
		t.Fatalf("dry run = %+v, %v", outcome, err)
	}
	if got := formatPullRequestNumbers(outcome.Repositories[0].OpenPullRequests); got != "#7, #9" {
		t.Fatalf("open pull requests = %s", got)
	}
	assertDiscardUntouched(t, fixture, lane, head)
}

// A pull request opened after preflight is caught by the check that runs
// again immediately before the push.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRechecksPullRequestsImmediatelyBeforeThePush(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-late-pr")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-late-pr")
	var opened atomic.Bool
	ctx := githubobserver.WithReader(context.Background(), githubobserver.Reader{
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			if opened.Load() && strings.Contains(strings.Join(args, " "), "head=") {
				return githubobserver.CommandResponse{Stdout: []byte(`[{"number":11,"state":"open"}]`)}
			}
			return githubobserver.CommandResponse{Stdout: []byte("[]")}
		},
	})

	_, err := discardApply(ctx, fixture, "discard-late-pr", plan.Plan, func(options *DiscardOptions) {
		options.Announce = func(DiscardOutcome) error { opened.Store(true); return nil }
	})
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "#11") {
		t.Fatalf("apply = %v", err)
	}
	assertDiscardUntouched(t, fixture, lane, head)
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardReportsAnAlreadyLandedSquashAsContained(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-squashed")
	gitTest(t, fixture.canonical, "merge", "--squash", lane.Branch)
	gitTest(t, fixture.canonical, "commit", "-m", "squash the lane")
	gitTest(t, fixture.canonical, "push", "origin", "main")

	outcome := discardDryRun(t, noPullRequests(), fixture, "discard-squashed")
	if evidence := outcome.Repositories[0]; evidence.Containment != "contained" || evidence.UnmergedCommits != 2 {
		t.Fatalf("evidence = %+v", evidence)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardReportsAMissingBaseAsUnknownContainment(t *testing.T) {
	fixture := newDiscardFixture(t)
	discardLane(t, fixture, "discard-baseless")
	gitTest(t, fixture.canonical, "push", "origin", "main:refs/heads/trunk")
	gitTest(t, fixture.remote, "symbolic-ref", "HEAD", "refs/heads/trunk")
	gitTest(t, fixture.canonical, "push", "origin", ":refs/heads/main")

	outcome := discardDryRun(t, noPullRequests(), fixture, "discard-baseless")
	if evidence := outcome.Repositories[0]; evidence.Containment != "unknown: origin/main does not exist" || evidence.BaseSHA != "" {
		t.Fatalf("evidence = %+v", evidence)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardKeepTagPushesARetiredTagAtTheHeadBeforeDeleting(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-tag")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	now := func() time.Time { return time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) }
	plan, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-tag", KeepTag: true, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := discardApply(noPullRequests(), fixture, "discard-tag", plan.Plan, func(options *DiscardOptions) {
		options.KeepTag, options.Now = true, now
	})
	ref := "refs/tags/retired/20261220-discard-tag-" + head[:12]
	if err != nil || outcome.Repositories[0].TagRef != ref || !outcome.Repositories[0].TagPushed {
		t.Fatalf("apply = %+v, %v", outcome, err)
	}
	if tagged := gitTestOutput(t, fixture.remote, "rev-parse", ref); tagged != head {
		t.Fatalf("%s = %s, want %s", ref, tagged, head)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardKeepTagReusesATagAnInterruptedRunPushedOnAnotherDay(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-retag")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	earlier := "refs/tags/retired/20261219-discard-retag-" + head[:12]
	gitTest(t, fixture.canonical, "push", "origin", head+":"+earlier)

	outcome, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-retag", KeepTag: true})
	if err != nil || outcome.Repositories[0].TagRef != earlier || !outcome.Repositories[0].TagPushed {
		t.Fatalf("dry run = %+v, %v", outcome, err)
	}
}

// discardTwoRepositoryTask creates one task across acme/app and acme/storage.
func discardTwoRepositoryTask(t *testing.T, task string) (*gitFixture, []CreateResult) {
	t.Helper()
	fixture := newDiscardFixture(t)
	storage := filepath.Join(fixture.projectsRoot, "acme", "storage")
	gitTest(t, filepath.Dir(storage), "clone", fixture.remote, storage)
	configureGitUser(t, storage)
	relocateDiscardRemote(t, fixture, storage, "acme/storage")
	created, err := Create(context.Background(), []string{"acme/app", "acme/storage"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: task, WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil || len(created) != 2 {
		t.Fatalf("create = %+v, %v", created, err)
	}
	for _, lane := range created {
		discardCommit(t, lane.WorktreeDir, "lane.txt")
		gitTest(t, lane.WorktreeDir, "push", "-u", "origin", lane.Branch)
	}
	return fixture, created
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardDeletesACoordinatedTaskInEveryRepository(t *testing.T) {
	fixture, lanes := discardTwoRepositoryTask(t, "discard-both")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-both")
	outcome, err := discardApply(noPullRequests(), fixture, "discard-both", plan.Plan)
	if err != nil || !outcome.Completed || len(outcome.Repositories) != 2 {
		t.Fatalf("apply = %+v, %v", outcome, err)
	}
	for _, lane := range lanes {
		if _, err := os.Stat(lane.WorktreeDir); !os.IsNotExist(err) {
			t.Fatalf("%s checkout survived: %v", lane.Repository, err)
		}
	}
	if terminals := discardTerminals(t, fixture, "discard-both"); len(terminals) != 2 {
		t.Fatalf("terminals = %v", terminals)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesTheWholeCoordinatedTaskWhenOneRepositoryRefuses(t *testing.T) {
	fixture, lanes := discardTwoRepositoryTask(t, "discard-one-pr")
	ctx := githubobserver.WithReader(context.Background(), githubobserver.Reader{
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "acme/storage") && strings.Contains(joined, "head=") {
				return githubobserver.CommandResponse{Stdout: []byte(`[{"number":3,"state":"open"}]`)}
			}
			return githubobserver.CommandResponse{Stdout: []byte("[]")}
		},
	})
	_, err := Discard(ctx, DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-one-pr"})
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || len(refused.Refusals) != 1 || !strings.HasPrefix(refused.Refusals[0], "acme/storage:") {
		t.Fatalf("dry run = %v", err)
	}
	for _, lane := range lanes {
		if _, err := os.Stat(lane.WorktreeDir); err != nil {
			t.Fatalf("%s checkout was removed: %v", lane.Repository, err)
		}
	}
}

// A repository that joins the task between the dry run and the apply
// changes the digest, so it is never deleted unseen.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesARepositoryThatJoinedAfterTheDryRun(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-joined")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-joined")
	storage := filepath.Join(fixture.projectsRoot, "acme", "storage")
	gitTest(t, filepath.Dir(storage), "clone", fixture.remote, storage)
	configureGitUser(t, storage)
	relocateDiscardRemote(t, fixture, storage, "acme/storage")
	if _, err := Create(context.Background(), []string{"acme/storage"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: "discard-joined", WorkLog: WorkLogOptions{Model: "unknown"},
	}); err != nil {
		t.Fatal(err)
	}

	_, err := discardApply(noPullRequests(), fixture, "discard-joined", plan.Plan)
	var planErr *DiscardPlanError
	if !errors.As(err, &planErr) {
		t.Fatalf("apply = %v", err)
	}
	assertDiscardUntouched(t, fixture, lane, head)
}

// Opus probe P3: a sibling task whose name shares a prefix survives.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardLeavesASiblingTaskWithASharedPrefix(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "pfx")
	sibling := discardLane(t, fixture, "pfx-two")
	siblingHead := gitTestOutput(t, sibling.WorktreeDir, "rev-parse", "HEAD")
	plan := discardDryRun(t, noPullRequests(), fixture, "pfx")
	if outcome, err := discardApply(noPullRequests(), fixture, "pfx", plan.Plan); err != nil || len(outcome.Repositories) != 1 {
		t.Fatalf("apply = %+v, %v", outcome, err)
	}
	assertDiscardUntouched(t, fixture, sibling, siblingHead)
	if remoteHeadForTest(t, fixture.canonical, lane.Branch) != "" {
		t.Fatal("positive control: the discarded remote survived")
	}
}

// Opus probe P4: an adopted external checkout on a long-lived branch is
// refused outright.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesAnAdoptedExternalCheckout(t *testing.T) {
	fixture := newDiscardFixture(t)
	gitTest(t, fixture.canonical, "switch", "-c", "release")
	gitTest(t, fixture.canonical, "push", "-u", "origin", "release")
	gitTest(t, fixture.canonical, "switch", "main")
	external := filepath.Join(filepath.Dir(fixture.projectsRoot), "ext-release")
	gitTest(t, fixture.canonical, "worktree", "add", external, "release")
	results, err := Adopt(context.Background(), AdoptOptions{ProjectsRoot: fixture.projectsRoot, Path: external, Apply: true})
	if err != nil || len(results) != 1 || results[0].Task == "" {
		t.Fatalf("adopt = %+v, %v", results, err)
	}
	head := remoteHeadForTest(t, fixture.canonical, "release")

	_, err = Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: results[0].Task})
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "adopted from outside WB") {
		t.Fatalf("dry run = %v", err)
	}
	if got := remoteHeadForTest(t, fixture.canonical, "release"); got != head {
		t.Fatalf("origin/release = %q, want %q", got, head)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesABranchAnotherCheckoutHolds(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-shared")
	gitTest(t, fixture.canonical, "worktree", "add", "--force", filepath.Join(filepath.Dir(fixture.projectsRoot), "other"), lane.Branch)

	_, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-shared"})
	if err == nil || !strings.Contains(err.Error(), "is also checked out at") {
		t.Fatalf("dry run = %v", err)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesAnOriginWithASeparatePushDestination(t *testing.T) {
	fixture := newDiscardFixture(t)
	discardLane(t, fixture, "discard-pushurl")
	gitTest(t, fixture.canonical, "config", "remote.origin.pushurl", filepath.Join(filepath.Dir(fixture.remote), "mirror", "app.git"))

	_, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-pushurl"})
	if err == nil || !strings.Contains(err.Error(), "a discard needs one destination") {
		t.Fatalf("dry run = %v", err)
	}
	gitTest(t, fixture.canonical, "config", "--unset", "remote.origin.pushurl")
	gitTest(t, fixture.canonical, "remote", "set-url", "origin", filepath.Join(filepath.Dir(fixture.remote), "..", "remote.git"))
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-pushurl"}); err == nil || !strings.Contains(err.Error(), "does not identify acme/app") {
		t.Fatalf("dry run against a foreign origin = %v", err)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesALockedOrBusyCheckout(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-locked")
	gitTest(t, fixture.canonical, "worktree", "lock", lane.WorktreeDir)
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-locked"}); err == nil || !strings.Contains(err.Error(), "git worktree lock") {
		t.Fatalf("dry run of a locked checkout = %v", err)
	}
	gitTest(t, fixture.canonical, "worktree", "unlock", lane.WorktreeDir)
	writeDiscardFile(t, filepath.Join(gitAdminDirectoryFor(lane.WorktreeDir), "index.lock"), "")
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-locked"}); err == nil || !strings.Contains(err.Error(), "index.lock") {
		t.Fatalf("dry run of a busy checkout = %v", err)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardOfAnUnknownTaskFails(t *testing.T) {
	fixture := newDiscardFixture(t)
	var notFound *discardTaskNotFoundError
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "never-created"}); !errors.As(err, &notFound) {
		t.Fatalf("dry run = %v", err)
	}
}

// An apply interrupted after a checkout was removed leaves only its journal;
// the rerun's dry run shows what is left and its plan finishes the job.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardResumesAfterTheCheckoutWasRemoved(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-resume")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-resume")
	ports := productionDiscardPorts()
	interrupted := ports
	interrupted.mutate.deleteBranch = func(context.Context, DiscardEvidence) error { return errors.New("interrupted") }
	options := DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-resume", Apply: true, Plan: plan.Plan}
	if _, err := discardWithPorts(noPullRequests(), options, interrupted); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("interrupted apply = %v", err)
	}
	if _, err := os.Stat(lane.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("the checkout survived the interrupted apply: %v", err)
	}

	resumed := discardDryRun(t, noPullRequests(), fixture, "discard-resume")
	evidence := resumed.Repositories[0]
	if !evidence.CheckoutGone || evidence.LocalBranchSHA != head || evidence.RemoteSHA != "" {
		t.Fatalf("resumed evidence = %+v", evidence)
	}
	options.Plan = resumed.Plan
	if outcome, err := discardWithPorts(noPullRequests(), options, ports); err != nil || !outcome.Completed {
		t.Fatalf("resumed apply = %+v, %v", outcome, err)
	}
	if exists, err := localBranchExists(context.Background(), fixture.canonical, lane.Branch); err != nil || exists {
		t.Fatalf("local branch exists=%t err=%v", exists, err)
	}
	if terminals := discardTerminals(t, fixture, "discard-resume"); len(terminals) != 1 || terminals[0]["worktree_disposition"] != "discarded" {
		t.Fatalf("terminals = %v", terminals)
	}
}

// A journaled repository whose local branch moved after its checkout was
// removed, or whose directory came back unregistered, refuses.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardResumeRefusesAMovedBranchOrAnUnregisteredDirectory(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-residue")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-residue")
	interrupted := productionDiscardPorts()
	interrupted.mutate.deleteBranch = func(context.Context, DiscardEvidence) error { return errors.New("interrupted") }
	if _, err := discardWithPorts(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-residue", Apply: true, Plan: plan.Plan}, interrupted); err == nil {
		t.Fatal("the interrupted apply finished")
	}
	if err := os.MkdirAll(lane.WorktreeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-residue"}); err == nil || !strings.Contains(err.Error(), "no longer registers it") {
		t.Fatalf("dry run over residue = %v", err)
	}
	if err := os.Remove(lane.WorktreeDir); err != nil {
		t.Fatal(err)
	}
	moved := gitTestOutput(t, fixture.canonical, "commit-tree", head+"^{tree}", "-p", head, "-m", "moved")
	gitTest(t, fixture.canonical, "update-ref", "refs/heads/"+lane.Branch, moved)
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-residue"}); err == nil || !strings.Contains(err.Error(), "moved from") {
		t.Fatalf("dry run over a moved branch = %v", err)
	}
}

// TestE2EDiscardHelperProcessAppliesUntilKilled is the child the kill test
// runs: it applies a plan and blocks after the remote deletion until killed.
//
//nolint:paralleltest // runs only as the kill test's child process.
func TestE2EDiscardHelperProcessAppliesUntilKilled(t *testing.T) {
	marker := os.Getenv("WB_DISCARD_KILL_MARKER")
	if marker == "" {
		t.Skip("runs only as the child of TestE2EDiscardRecoversFromAProcessKilledBetweenThePushAndTheRemoval")
	}
	_, err := discardApply(noPullRequests(), &gitFixture{projectsRoot: os.Getenv("WB_DISCARD_KILL_ROOT")}, os.Getenv("WB_DISCARD_KILL_TASK"), os.Getenv("WB_DISCARD_KILL_PLAN"), func(options *DiscardOptions) {
		options.afterRemoteDelete = func(string) error {
			if err := os.WriteFile(marker, []byte("pushed"), 0o600); err != nil {
				return err
			}
			time.Sleep(time.Hour)
			return nil
		}
	})
	t.Fatalf("the helper was not killed: %v", err)
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRecoversFromAProcessKilledBetweenThePushAndTheRemoval(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-killed")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-killed")
	marker := filepath.Join(t.TempDir(), "pushed")
	child := exec.Command(os.Args[0], "-test.run=^TestE2EDiscardHelperProcessAppliesUntilKilled$", "-test.v")
	child.Env = append(os.Environ(), "WB_DISCARD_KILL_MARKER="+marker, "WB_DISCARD_KILL_ROOT="+fixture.projectsRoot,
		"WB_DISCARD_KILL_TASK=discard-killed", "WB_DISCARD_KILL_PLAN="+plan.Plan)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = child.Process.Kill()
			t.Fatal("the child never reached the remote deletion")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if remote := remoteHeadForTest(t, fixture.canonical, lane.Branch); remote != "" {
		t.Fatalf("the remote survived the push: %s", remote)
	}
	if _, err := os.Stat(lane.WorktreeDir); err != nil {
		t.Fatalf("the checkout went before the kill: %v", err)
	}

	resumed := discardDryRun(t, noPullRequests(), fixture, "discard-killed")
	if evidence := resumed.Repositories[0]; evidence.RemoteSHA != "" || evidence.LockNote == "" {
		t.Fatalf("evidence after the kill = %+v", evidence)
	}
	outcome, err := discardApply(noPullRequests(), fixture, "discard-killed", resumed.Plan)
	if err != nil || !outcome.Completed {
		t.Fatalf("apply after the kill = %+v, %v", outcome, err)
	}
	if _, err := os.Stat(lane.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("the checkout survived: %v", err)
	}
}

// discardFailingGit fails the first Git read whose arguments contain match.
func discardFailingGit(base discardPorts, match string) discardPorts {
	inner := base.git
	base.git = func(ctx context.Context, dir string, environment []string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), match) {
			return "", fmt.Errorf("injected failure of %s", match)
		}
		return inner(ctx, dir, environment, args...)
	}
	return base
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardStopsAtEachFailedGitRead(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-reads")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	advanceDiscardMain(t, fixture)
	for _, test := range []struct{ match, want string }{
		{"worktree list", "list the canonical clone's checkouts"},
		{"--get-regexp", "origin is not configured"},
		{"get-url --all origin", "read origin"},
		{"--symref", "read origin's default branch"},
		{"status --porcelain", "list dirty files"},
		{"ls-remote " + fixture.remote + " refs/heads/" + lane.Branch, "inspect origin/"},
		{"ls-remote " + fixture.remote + " refs/heads/main", "read origin/main"},
		{"--git-common-dir", "locate the canonical clone's objects"},
		{"fetch", "fetch origin/main"},
		{"rev-list", "count commits not in origin/main"},
		{"refs/tags/retired", "list retired tags on origin"},
	} {
		ports := discardFailingGit(productionDiscardPorts(), test.match)
		_, err := discardWithPorts(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-reads", KeepTag: true}, ports)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("failed %q: %v, want %q", test.match, err, test.want)
		}
	}
	assertDiscardUntouched(t, fixture, lane, head)
}

// discardRunDirectory is the Work Log run directory of a planned claim.
func discardRunDirectory(fixture *gitFixture, claim discardClaim) string {
	return filepath.Join(fixture.home, "worklogs", claim.EffortID, "runs", claim.RunID)
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardReadsAnExistingTerminalOfTheClaim(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-terminal")
	evidence := discardDryRun(t, noPullRequests(), fixture, "discard-terminal").Repositories[0]
	claim, head := evidence.claim, evidence.HeadSHA
	if claim.ClaimID == "" {
		t.Fatal("positive control: the lane has no Work Log claim")
	}
	missing := claim
	missing.ClaimID = "missing-claim"
	if _, err := discardTerminalState(fixture.home, lane.WorktreeDir, missing, head); err == nil {
		t.Fatal("read a claim that does not exist")
	}
	if _, err := discardTerminalState(fixture.home, "/elsewhere", claim, head); err == nil || !strings.Contains(err.Error(), "not this checkout") {
		t.Fatalf("claim of another checkout = %v", err)
	}
	otherTask := claim
	otherTask.Task = "another-task"
	if _, err := discardTerminalState(fixture.home, lane.WorktreeDir, otherTask, head); err == nil || !strings.Contains(err.Error(), `names task "discard-terminal"`) {
		t.Fatalf("claim of another task = %v", err)
	}
	terminals := filepath.Join(discardRunDirectory(fixture, claim), "terminals")
	writeDiscardFile(t, terminals, "not a directory")
	if _, err := discardTerminalState(fixture.home, lane.WorktreeDir, claim, head); err == nil {
		t.Fatal("read terminals from a file")
	}
	if err := os.Remove(terminals); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(terminals, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := discardTerminalState(fixture.home, lane.WorktreeDir, claim, head); err != nil || got.Sealed {
		t.Fatalf("no terminal yet = %+v, %v", got, err)
	}
	terminal := filepath.Join(terminals, claim.ClaimID+".json")
	writeDiscardFile(t, terminal, "{")
	if _, err := discardTerminalState(fixture.home, lane.WorktreeDir, claim, head); err == nil {
		t.Fatal("decoded a broken terminal")
	}
	writeDiscardFile(t, terminal, `{"worktree_disposition":"landed","final_commit":"`+head+`"}`)
	if _, err := discardTerminalState(fixture.home, lane.WorktreeDir, claim, head); err == nil || !strings.Contains(err.Error(), `already sealed "landed"`) {
		t.Fatalf("landed terminal = %v", err)
	}
	writeDiscardFile(t, terminal, `{"worktree_disposition":"discarded","final_commit":"`+head+`"}`)
	if got, err := discardTerminalState(fixture.home, lane.WorktreeDir, claim, head); err != nil || !got.Sealed {
		t.Fatalf("discarded terminal = %+v, %v", got, err)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardSealRefusesAClaimThatDoesNotMatchTheCheckout(t *testing.T) {
	fixture := newDiscardFixture(t)
	discardLane(t, fixture, "discard-seal")
	evidence := discardDryRun(t, noPullRequests(), fixture, "discard-seal").Repositories[0]
	missing := evidence
	missing.claim.ClaimID = "missing-claim"
	if err := sealDiscardClaim(fixture.home, "discard-seal", missing); err == nil {
		t.Fatal("sealed a claim that does not exist")
	}
	if err := sealDiscardClaim(fixture.home, "another-task", evidence); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("seal for another task = %v", err)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardCheckoutRemovalStopsAtEachFailedStep(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-removal")
	evidence := discardDryRun(t, noPullRequests(), fixture, "discard-removal").Repositories[0]
	lock, err := acquireDiscardLock(evidence.lockRoot, "discard-removal")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.release()
	failing := errors.New("injected")
	for name, test := range map[string]struct {
		change func(*discardCheckoutOps, *DiscardEvidence)
		want   string
	}{
		"validate": {func(ops *discardCheckoutOps, _ *DiscardEvidence) {
			ops.validate = func(*cleanupWorktreeHandle) error { return failing }
		}, "injected"},
		"branch read": {func(ops *discardCheckoutOps, _ *DiscardEvidence) {
			read := ops.read
			ops.read = func(ctx context.Context, dir string, args ...string) (string, error) {
				if args[0] == "branch" {
					return "", failing
				}
				return read(ctx, dir, args...)
			}
		}, "injected"},
		"head read": {func(ops *discardCheckoutOps, _ *DiscardEvidence) {
			read := ops.read
			ops.read = func(ctx context.Context, dir string, args ...string) (string, error) {
				if args[0] == "rev-parse" {
					return "", failing
				}
				return read(ctx, dir, args...)
			}
		}, "injected"},
		"moved head": {func(_ *discardCheckoutOps, evidence *DiscardEvidence) {
			evidence.HeadSHA = strings.Repeat("0", 40)
		}, "dry-run again"},
		"canonical": {func(ops *discardCheckoutOps, _ *DiscardEvidence) {
			ops.openCanonical = func(string) (*canonicalRepository, error) { return nil, failing }
		}, "injected"},
		"remove": {func(ops *discardCheckoutOps, _ *DiscardEvidence) {
			ops.remove = func(context.Context, *canonicalRepository, *cleanupWorktreeHandle, string) error { return failing }
		}, "injected"},
		"open": {func(_ *discardCheckoutOps, evidence *DiscardEvidence) {
			evidence.entry.WorktreeDir = filepath.Join(filepath.Dir(evidence.entry.WorktreeDir), "missing")
		}, ""},
		"registry read": {func(ops *discardCheckoutOps, _ *DiscardEvidence) {
			read := ops.read
			ops.read = func(ctx context.Context, dir string, args ...string) (string, error) {
				if args[0] == "worktree" {
					return "", failing
				}
				return read(ctx, dir, args...)
			}
		}, "injected"},
	} {
		ops, changed := productionDiscardCheckoutOps(), evidence
		test.change(&ops, &changed)
		if err := discardRemoveCheckout(ops)(context.Background(), lock, changed); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
		if _, err := os.Stat(lane.WorktreeDir); err != nil {
			t.Fatalf("%s removed the checkout: %v", name, err)
		}
	}
	if os.Geteuid() == 0 || filepath.Separator == '\\' {
		return // directory permissions are not enforced here
	}
	unreadable := filepath.Join(lane.WorktreeDir, "unreadable")
	if err := os.Mkdir(unreadable, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o700) })
	if err := discardRemoveCheckout(productionDiscardCheckoutOps())(context.Background(), lock, evidence); err == nil || !strings.Contains(err.Error(), "look for nested repositories") {
		t.Fatalf("removal over a directory it cannot search = %v", err)
	}
	if _, err := os.Stat(lane.WorktreeDir); err != nil {
		t.Fatalf("the unsearchable checkout was removed: %v", err)
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardBranchAndRemoteDeletionRefuseWhatTheyCannotProve(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-refs")
	evidence := discardDryRun(t, noPullRequests(), fixture, "discard-refs").Repositories[0]
	if err := discardDeleteBranch(context.Background(), evidence); err == nil || !strings.Contains(err.Error(), "is checked out at") {
		t.Fatalf("delete a branch a checkout holds = %v", err)
	}
	notARepository := evidence
	notARepository.Canonical = t.TempDir()
	if err := discardDeleteBranch(context.Background(), notARepository); err == nil {
		t.Fatal("deleted a branch outside a repository")
	}
	unheld := evidence
	unheld.Branch = "unheld-branch"
	for key, value := range map[string]string{"ACTION": "worktree.retire", "BRANCH": "approved-elsewhere", "HEAD": evidence.HeadSHA, "REMOTE": evidence.RemoteSHA} {
		t.Setenv("WB_COCKPIT_APPROVED_"+key, value)
	}
	if err := discardDeleteBranch(context.Background(), unheld); err == nil || !strings.Contains(err.Error(), "Cockpit approval changed") {
		t.Fatalf("delete outside the Cockpit approval = %v", err)
	}
	if err := discardDeleteRemote(context.Background(), evidence); err == nil || !strings.Contains(err.Error(), "Cockpit approval changed") {
		t.Fatalf("remote delete outside the Cockpit approval = %v", err)
	}
	assertDiscardUntouched(t, fixture, lane, evidence.RemoteSHA)
	tagged := evidence
	tagged.TagRef = "refs/tags/retired/20261220-discard-refs-" + shortSHA(evidence.HeadSHA)
	outside := tagged
	outside.Canonical = t.TempDir()
	if err := discardPushTag(context.Background(), outside); err == nil {
		t.Fatal("pushed a tag from outside a repository")
	}
	config := filepath.Join(fixture.canonical, ".git", "config")
	original, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	writeDiscardFile(t, config, string(original)+"[broken\n")
	err = discardPushTag(context.Background(), tagged)
	writeDiscardFile(t, config, string(original))
	if err == nil || !strings.Contains(err.Error(), "read the Git configuration") {
		t.Fatalf("push under an unreadable Git configuration = %v", err)
	}
	if got := gitTestOutput(t, fixture.canonical, "ls-remote", fixture.remote, tagged.TagRef); got != "" {
		t.Fatalf("the tag was pushed: %s", got)
	}
}

//nolint:paralleltest // sets TMPDIR for the process.
func TestE2EDiscardScratchFailsWithoutATemporaryDirectory(t *testing.T) {
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if _, err := discardScratch(); err == nil {
		t.Fatal("made a scratch directory under a missing TMPDIR")
	}
}

//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRecordFailsInAnUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 || filepath.Separator == '\\' {
		t.Skip("directory permissions are not enforced here")
	}
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })
	if err := discardWriteFile(directory, "a.json", []byte("1"), true); err == nil {
		t.Fatal("wrote an append-only record into an unreadable directory")
	}
}

// An apply that stops after its last seal, before the completion record,
// is finished by a dry run and an apply of its finishing plan.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardFinishesARunThatStoppedAfterItsLastSeal(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-unfinished")
	plan := discardDryRun(t, noPullRequests(), fixture, "discard-unfinished")
	stopped := productionDiscardPorts()
	write := stopped.write
	stopped.write = func(directory, name string, content []byte, exclusive bool) error {
		if strings.HasPrefix(name, "completed-") {
			return errors.New("interrupted")
		}
		return write(directory, name, content, exclusive)
	}
	options := DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-unfinished", Apply: true, Plan: plan.Plan}
	if _, err := discardWithPorts(noPullRequests(), options, stopped); err == nil || !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("interrupted apply = %v", err)
	}
	if terminals := discardTerminals(t, fixture, "discard-unfinished"); len(terminals) != 1 {
		t.Fatalf("positive control: the claim was not sealed: %v", terminals)
	}
	finishing := discardDryRun(t, noPullRequests(), fixture, "discard-unfinished")
	if !finishing.Finishing || len(finishing.Repositories) != 0 {
		t.Fatalf("dry run after the last seal = %+v", finishing)
	}
	outcome, err := discardApply(noPullRequests(), fixture, "discard-unfinished", finishing.Plan)
	if err != nil || !outcome.Completed || outcome.CompletionPath == "" {
		t.Fatalf("finishing apply = %+v, %v", outcome, err)
	}
	var journal discardJournal
	readDiscardJSON(t, filepath.Join(fixture.home, "founder-discards", "discard-unfinished", "journal.json"), &journal)
	if len(journal.Members) != 1 || journal.Members[0].Worktree != lane.WorktreeDir || !journal.Members[0].Sealed {
		t.Fatalf("the finishing run rewrote the journal: %+v", journal)
	}
	if rerun, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-unfinished"}); err != nil || !rerun.AlreadyDiscarded {
		t.Fatalf("rerun = %+v, %v", rerun, err)
	}
}

// discardExpectPlanRefused applies an old plan and requires the plan
// refusal with the checkout, branch and remote all left.
func discardExpectPlanRefused(t *testing.T, fixture *gitFixture, lane CreateResult, task, plan, remote string) {
	t.Helper()
	_, err := discardApply(noPullRequests(), fixture, task, plan)
	var planErr *DiscardPlanError
	if !errors.As(err, &planErr) {
		t.Fatalf("apply with the old plan = %v, want a plan refusal", err)
	}
	assertDiscardUntouched(t, fixture, lane, remote)
}

// A dirty file the dry run never showed, swapped in for one it did show,
// changes the plan even though the count stays the same.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesADirtyFileSwappedAfterTheDryRun(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-swap")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "shown.txt"), "shown")
	dry := discardDryRun(t, noPullRequests(), fixture, "discard-swap")
	if evidence := dry.Repositories[0]; evidence.DirtyCount != 1 || evidence.ContentDigest == "" {
		t.Fatalf("dry run evidence = %+v", evidence)
	}
	if err := os.Remove(filepath.Join(lane.WorktreeDir, "shown.txt")); err != nil {
		t.Fatal(err)
	}
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "never-shown-important.txt"), "hours of work")
	discardExpectPlanRefused(t, fixture, lane, "discard-swap", dry.Plan, dry.Repositories[0].RemoteSHA)
	if _, err := os.Stat(filepath.Join(lane.WorktreeDir, "never-shown-important.txt")); err != nil {
		t.Fatalf("the unseen file was deleted: %v", err)
	}
}

// Rewriting a shown dirty file, or adding a file inside an ignored
// directory the dry run showed as one entry, changes the plan.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesDirtyContentRewrittenAfterTheDryRun(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-rewrite")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "one.txt"), "small edit")
	gitTest(t, lane.WorktreeDir, "rm", "--cached", "--quiet", "two.txt")
	if err := os.MkdirAll(filepath.Join(lane.WorktreeDir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, ".gitignore"), "secrets/\n")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "secrets", "a.env"), "A=1")
	if err := os.Symlink("one.txt", filepath.Join(lane.WorktreeDir, "secrets", "link")); err != nil {
		t.Fatal(err)
	}
	remote := remoteHeadForTest(t, fixture.canonical, lane.Branch)
	dry := discardDryRun(t, noPullRequests(), fixture, "discard-rewrite")
	if evidence := dry.Repositories[0]; evidence.IgnoredCount != 2 || evidence.IgnoredFiles[0] != "secrets/a.env" {
		t.Fatalf("dry run evidence = %+v", evidence)
	}
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "one.txt"), "small edit plus a much larger rewrite done after the dry run")
	discardExpectPlanRefused(t, fixture, lane, "discard-rewrite", dry.Plan, remote)

	dry = discardDryRun(t, noPullRequests(), fixture, "discard-rewrite")
	writeDiscardFile(t, filepath.Join(lane.WorktreeDir, "secrets", "b.env"), "B=2")
	discardExpectPlanRefused(t, fixture, lane, "discard-rewrite", dry.Plan, remote)

	dry = discardDryRun(t, noPullRequests(), fixture, "discard-rewrite")
	if err := os.Remove(filepath.Join(lane.WorktreeDir, "secrets", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("two.txt", filepath.Join(lane.WorktreeDir, "secrets", "link")); err != nil {
		t.Fatal(err)
	}
	discardExpectPlanRefused(t, fixture, lane, "discard-rewrite", dry.Plan, remote)

	dry = discardDryRun(t, noPullRequests(), fixture, "discard-rewrite")
	if outcome, err := discardApply(noPullRequests(), fixture, "discard-rewrite", dry.Plan); err != nil || !outcome.Completed {
		t.Fatalf("positive control: an unchanged plan = %+v, %v", outcome, err)
	}
}

// pushInsteadOf rewrites a push of the literal validated URL, even when
// origin's URL and push URL agree: the dry run refuses, and a rule added
// after the dry run refuses at the push itself, so the mirror keeps its
// branch.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesAPushInsteadOfRewriteOfTheValidatedOrigin(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-rewrite-url")
	gitTest(t, fixture.canonical, "config", "remote.origin.pushurl", fixture.remote)
	mirror := filepath.Join(t.TempDir(), "mirror.git")
	gitTest(t, filepath.Dir(mirror), "clone", "--bare", "--quiet", fixture.remote, mirror)
	remote := remoteHeadForTest(t, fixture.canonical, lane.Branch)
	rule := "url." + mirror + ".pushInsteadOf"
	gitTest(t, fixture.canonical, "config", rule, fixture.remote)
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-rewrite-url"}); err == nil || !strings.Contains(err.Error(), "rewrites "+fixture.remote) {
		t.Fatalf("dry run under a pushInsteadOf rule = %v", err)
	}
	gitTest(t, fixture.canonical, "config", "--unset", rule)
	dry := discardDryRun(t, noPullRequests(), fixture, "discard-rewrite-url")
	_, err := discardApply(noPullRequests(), fixture, "discard-rewrite-url", dry.Plan, func(options *DiscardOptions) {
		options.beforeRemoteDelete = func(string) { gitTest(t, fixture.canonical, "config", rule, fixture.remote) }
	})
	if err == nil || !strings.Contains(err.Error(), "rewrites "+fixture.remote) {
		t.Fatalf("apply after a pushInsteadOf rule appeared = %v", err)
	}
	assertDiscardUntouched(t, fixture, lane, remote)
	if got := gitTestOutput(t, mirror, "rev-parse", "refs/heads/"+lane.Branch); got != remote {
		t.Fatalf("the mirror's branch = %s, want %s", got, remote)
	}
}

// interruptDiscardBeforeTheBranch applies a plan that stops after the
// checkout is removed, before the local branch is deleted.
func interruptDiscardBeforeTheBranch(t *testing.T, fixture *gitFixture, task string) {
	t.Helper()
	plan := discardDryRun(t, noPullRequests(), fixture, task)
	interrupted := productionDiscardPorts()
	interrupted.mutate.deleteBranch = func(context.Context, DiscardEvidence) error { return errors.New("interrupted") }
	if _, err := discardWithPorts(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: task, Apply: true, Plan: plan.Plan}, interrupted); err == nil {
		t.Fatal("the interrupted apply finished")
	}
}

// A task branch replaced by a symbolic ref to another branch refuses, and
// the deletion itself never follows one.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesASymbolicBranchRef(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-symref")
	head := gitTestOutput(t, lane.WorktreeDir, "rev-parse", "HEAD")
	interruptDiscardBeforeTheBranch(t, fixture, "discard-symref")
	gitTest(t, fixture.canonical, "branch", "victim", head)
	gitTest(t, fixture.canonical, "symbolic-ref", "refs/heads/"+lane.Branch, "refs/heads/victim")
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-symref"}); err == nil || !strings.Contains(err.Error(), "is a symbolic ref to refs/heads/victim") {
		t.Fatalf("dry run over a symbolic ref = %v", err)
	}
	evidence := DiscardEvidence{Canonical: fixture.canonical, Branch: lane.Branch, HeadSHA: head}
	if err := discardDeleteBranch(context.Background(), evidence); err == nil || !strings.Contains(err.Error(), "symbolic ref") {
		t.Fatalf("delete a symbolic ref = %v", err)
	}
	if got := gitTestOutput(t, fixture.canonical, "rev-parse", "refs/heads/victim"); got != head {
		t.Fatalf("the symbolic ref's target = %s, want %s", got, head)
	}
}

// After an interrupted run deleted the remote branch, a branch recreated at
// the same SHA is not deleted again, neither by the old plan nor by a new
// one; once it is gone, the retry keeps the steps already done.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesARemoteRecreatedAfterItsJournaledDeletion(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-replay")
	dry := discardDryRun(t, noPullRequests(), fixture, "discard-replay")
	remote := dry.Repositories[0].RemoteSHA
	_, err := discardApply(noPullRequests(), fixture, "discard-replay", dry.Plan, func(options *DiscardOptions) {
		options.afterRemoteDelete = func(string) error { return errors.New("interrupted") }
	})
	if err == nil || remoteHeadForTest(t, fixture.canonical, lane.Branch) != "" {
		t.Fatalf("interrupted apply = %v", err)
	}
	gitTest(t, lane.WorktreeDir, "push", "origin", remote+":refs/heads/"+lane.Branch)
	for _, plan := range []string{dry.Plan, ""} {
		if plan == "" {
			_, err = Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-replay"})
		} else {
			_, err = discardApply(noPullRequests(), fixture, "discard-replay", plan)
		}
		if err == nil || !strings.Contains(err.Error(), "exists again") {
			t.Fatalf("discard over the recreated remote (plan %q) = %v", plan, err)
		}
		assertDiscardUntouched(t, fixture, lane, remote)
	}
	gitTest(t, lane.WorktreeDir, "push", "origin", ":refs/heads/"+lane.Branch)
	resumed := discardDryRun(t, noPullRequests(), fixture, "discard-replay")
	stopped := productionDiscardPorts()
	stopped.mutate.deleteBranch = func(context.Context, DiscardEvidence) error { return errors.New("interrupted") }
	options := DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-replay", Apply: true, Plan: resumed.Plan}
	if _, err := discardWithPorts(noPullRequests(), options, stopped); err == nil {
		t.Fatal("the second interrupted apply finished")
	}
	var journal discardJournal
	readDiscardJSON(t, filepath.Join(fixture.home, "founder-discards", "discard-replay", "journal.json"), &journal)
	if len(journal.Members) != 1 || !journal.Members[0].RemoteDeleted || !journal.Members[0].CheckoutRemoved {
		t.Fatalf("the retry lost completed steps: %+v", journal)
	}
}

// Reusing a task name after a completed discard starts a new generation:
// the finished run's journal does not refuse it.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardOfAReusedTaskNameIsNotRefusedByTheFinishedJournal(t *testing.T) {
	fixture := newDiscardFixture(t)
	discardLane(t, fixture, "discard-reuse")
	first := discardDryRun(t, noPullRequests(), fixture, "discard-reuse")
	if outcome, err := discardApply(noPullRequests(), fixture, "discard-reuse", first.Plan); err != nil || !outcome.Completed {
		t.Fatalf("first discard = %+v, %v", outcome, err)
	}
	discardLane(t, fixture, "discard-reuse")
	second := discardDryRun(t, noPullRequests(), fixture, "discard-reuse")
	if outcome, err := discardApply(noPullRequests(), fixture, "discard-reuse", second.Plan); err != nil || !outcome.Completed {
		t.Fatalf("second discard = %+v, %v", outcome, err)
	}
}

// A task checkout switched to another branch refuses whether or not it
// still has its Work Log claim: only a claim recording the live branch at
// creation proves the branch is the task's.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesACheckoutSwitchedToABranchItsClaimDoesNotRecord(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-release")
	gitTest(t, lane.WorktreeDir, "checkout", "--quiet", "-b", "release")
	gitTest(t, lane.WorktreeDir, "push", "--quiet", "origin", "release")
	release := remoteHeadForTest(t, fixture.canonical, "release")
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-release"}); err == nil || !strings.Contains(err.Error(), `recorded branch "discard-release" at creation, but the checkout is on "release"`) {
		t.Fatalf("dry run of a claimed checkout switched to release = %v", err)
	}
	if err := os.RemoveAll(filepath.Join(lane.WorktreeDir, ".wb-worklog")); err != nil {
		t.Fatal(err)
	}
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-release"}); err == nil || !strings.Contains(err.Error(), "no Work Log claim") {
		t.Fatalf("dry run of an unclaimed checkout switched to release = %v", err)
	}
	if got := remoteHeadForTest(t, fixture.canonical, "release"); got != release {
		t.Fatalf("origin/release = %q, want %q", got, release)
	}
}

// Another repository or a registered checkout inside the checkout refuses
// before anything is deleted, and one planted after preflight refuses at
// the removal.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesANestedCheckoutOrRepository(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-nested")
	inner := filepath.Join(lane.WorktreeDir, "vendor", "inner")
	gitTest(t, fixture.canonical, "worktree", "add", "--quiet", "-b", "inner-work", inner)
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-nested"}); err == nil || !strings.Contains(err.Error(), "inside the checkout") {
		t.Fatalf("dry run over a registered nested checkout = %v", err)
	}
	gitTest(t, fixture.canonical, "worktree", "remove", "--force", inner)
	nested := filepath.Join(lane.WorktreeDir, "scratch", "repo")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, nested, "init", "--quiet")
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-nested"}); err == nil || !strings.Contains(err.Error(), "inside the checkout") {
		t.Fatalf("dry run over a nested repository = %v", err)
	}
	if err := os.RemoveAll(filepath.Join(lane.WorktreeDir, "scratch")); err != nil {
		t.Fatal(err)
	}
	dry := discardDryRun(t, noPullRequests(), fixture, "discard-nested")
	planted := filepath.Join(lane.WorktreeDir, "late", ".git")
	_, err := discardApply(noPullRequests(), fixture, "discard-nested", dry.Plan, func(options *DiscardOptions) {
		options.beforeRemoval = func(string) {
			if err := os.MkdirAll(planted, 0o755); err != nil {
				t.Error(err)
			}
		}
	})
	if err == nil || !strings.Contains(err.Error(), "inside the checkout") {
		t.Fatalf("apply over a repository planted after preflight = %v", err)
	}
	if _, err := os.Stat(planted); err != nil {
		t.Fatalf("the planted repository was deleted: %v", err)
	}
}

// A remote named after the validated URL, with its own pushurl, redirects a
// push of that literal URL. Origin is a file:// URL here, because Git
// refuses a remote name that starts with "/". The probe proves Git would
// select the mirror's transport with every transport disabled; the dry run
// refuses, and a remote added after it refuses at the push, leaving the
// mirror's branch.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesARemoteNamedAfterTheValidatedURL(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-named-url")
	remote := remoteHeadForTest(t, fixture.canonical, lane.Branch)
	origin := "file://" + filepath.ToSlash(fixture.remote)
	gitTest(t, fixture.canonical, "remote", "set-url", "origin", origin)
	key := "remote." + origin + ".pushurl"
	probe := func() string {
		command := exec.Command("git", "-C", fixture.canonical, "-c", "protocol.allow=never", "push", "--dry-run", origin, ":refs/heads/"+lane.Branch)
		output, _ := command.CombinedOutput()
		return string(output)
	}
	if got := probe(); !strings.Contains(got, "transport 'file' not allowed") {
		t.Fatalf("positive control: the literal URL push selects %q", got)
	}
	gitTest(t, fixture.canonical, "config", key, "https://mirror.invalid/acme/app.git")
	if got := probe(); !strings.Contains(got, "transport 'https' not allowed") {
		t.Fatalf("the remote named after the URL did not redirect the push: %q", got)
	}
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-named-url"}); err == nil || !strings.Contains(err.Error(), "a remote named") {
		t.Fatalf("dry run under a remote named after the URL = %v", err)
	}
	gitTest(t, fixture.canonical, "config", "--unset", key)
	mirror := filepath.Join(t.TempDir(), "mirror.git")
	gitTest(t, filepath.Dir(mirror), "clone", "--bare", "--quiet", fixture.remote, mirror)
	dry := discardDryRun(t, noPullRequests(), fixture, "discard-named-url")
	_, err := discardApply(noPullRequests(), fixture, "discard-named-url", dry.Plan, func(options *DiscardOptions) {
		options.beforeRemoteDelete = func(string) { gitTest(t, fixture.canonical, "config", key, mirror) }
	})
	if err == nil || !strings.Contains(err.Error(), "a remote named") {
		t.Fatalf("apply after a remote named after the URL appeared = %v", err)
	}
	assertDiscardUntouched(t, fixture, lane, remote)
	if got := gitTestOutput(t, mirror, "rev-parse", "refs/heads/"+lane.Branch); got != remote {
		t.Fatalf("the mirror's branch = %s, want %s", got, remote)
	}
}

// File names holding a unit separator or a newline stay bound to their
// content: rewriting one after the dry run refuses the old plan.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardBindsDirtyFilesWithSeparatorBytesInTheirNames(t *testing.T) {
	if filepath.Separator == '\\' {
		t.Skip("Windows file names cannot hold these bytes")
	}
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-odd-names")
	remote := remoteHeadForTest(t, fixture.canonical, lane.Branch)
	for _, name := range []string{"notes\x1fprivate.txt", "notes\nprivate.txt"} {
		path := filepath.Join(lane.WorktreeDir, name)
		writeDiscardFile(t, path, "shown")
		dry := discardDryRun(t, noPullRequests(), fixture, "discard-odd-names")
		writeDiscardFile(t, path, "rewritten after the dry run")
		discardExpectPlanRefused(t, fixture, lane, "discard-odd-names", dry.Plan, remote)
	}
}

// A bare repository or a case-variant .GIT directory inside the checkout
// refuses: the forced removal would delete it.
//
//nolint:paralleltest // native Git fixtures configure process-wide Git and WB environment.
func TestE2EDiscardRefusesABareOrCaseVariantRepositoryInsideTheCheckout(t *testing.T) {
	fixture := newDiscardFixture(t)
	lane := discardLane(t, fixture, "discard-bare")
	backup := filepath.Join(lane.WorktreeDir, "scratch", "backup.git")
	gitTest(t, lane.WorktreeDir, "init", "--quiet", "--bare", backup)
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-bare"}); err == nil || !strings.Contains(err.Error(), backup+" is another Git checkout or repository") {
		t.Fatalf("dry run over a bare repository = %v", err)
	}
	if err := os.RemoveAll(filepath.Join(lane.WorktreeDir, "scratch")); err != nil {
		t.Fatal(err)
	}
	upper := filepath.Join(lane.WorktreeDir, "vendor", ".GIT")
	if err := os.MkdirAll(upper, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Discard(noPullRequests(), DiscardOptions{ProjectsRoot: fixture.projectsRoot, Task: "discard-bare"}); err == nil || !strings.Contains(err.Error(), "inside the checkout") {
		t.Fatalf("dry run over a .GIT directory = %v", err)
	}
	if _, err := os.Stat(upper); err != nil {
		t.Fatalf("the .GIT directory was deleted: %v", err)
	}
}
