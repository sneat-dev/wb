//go:build e2e

package orchestrate

// Real-process cases for sneat-dev/wb#1127: real git, real hooks and a real
// ssh stand-in, through the real runner. The fake-based cases are in
// lingering_output_test.go.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/gitcli"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/testenv"
)

// lingeringGit is a real-git fixture: a bare remote and a clone with one
// pushed commit, under a private git identity.
type lingeringGit struct {
	git, remote, clone, head string
}

func newLingeringGit(t *testing.T) lingeringGit {
	t.Helper()
	runnertest.AllowRealProcess(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	for key, value := range map[string]string{
		"GIT_AUTHOR_NAME": "WB Test", "GIT_AUTHOR_EMAIL": "wb@example.test",
		"GIT_COMMITTER_NAME": "WB Test", "GIT_COMMITTER_EMAIL": "wb@example.test",
	} {
		t.Setenv(key, value)
	}
	root := t.TempDir()
	f := lingeringGit{git: gitPath, remote: filepath.Join(root, "remote.git"), clone: filepath.Join(root, "clone")}
	runEngineGit(t, root, "init", "-q", "--bare", "-b", "main", f.remote)
	testenv.ConfigureGitAutoMaintenanceOff(t, f.remote)
	runEngineGit(t, root, "clone", "-q", f.remote, f.clone)
	f.commit(t, "a.txt")
	runEngineGit(t, f.clone, "push", "-q", "origin", "HEAD:refs/heads/main")
	return f
}

func (f *lingeringGit) commit(t *testing.T, name string) {
	t.Helper()
	writeEngineFile(t, filepath.Join(f.clone, name), name+"\n")
	runEngineGit(t, f.clone, "add", "-A")
	runEngineGit(t, f.clone, "commit", "-qm", "add "+name)
	f.head = strings.TrimSpace(runEngineGit(t, f.clone, "rev-parse", "HEAD"))
}

// holdStderrInHook installs a hook that leaves a background job holding the
// stderr git gives every hook.
func (f lingeringGit) holdStderrInHook(t *testing.T, hook string) {
	t.Helper()
	if err := testenv.WriteExecutableFile(filepath.Join(f.clone, ".git", "hooks", hook), []byte("#!/bin/sh\n(sleep 2) &\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// holdStderrInSSH reaches the remote through an ssh stand-in that, like a
// ControlPersist master, leaves a background job holding only the stderr it
// inherited from git; the remote command itself runs locally.
func (f lingeringGit) holdStderrInSSH(t *testing.T) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "fake-ssh")
	if err := testenv.WriteExecutableFile(script, []byte("#!/bin/sh\nfor last; do :; done\n(sleep 2) >/dev/null </dev/null &\nexec sh -c \"$last\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", script)
	runEngineGit(t, f.clone, "remote", "set-url", "origin", "ssh://fakehost"+f.remote)
}

// relayThroughWrapper puts a git wrapper first on PATH that logs each call,
// runs the real git, and leaves a background job holding every inherited
// stream -- stdout included -- for 2s. It returns the call log.
func (f lingeringGit) relayThroughWrapper(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>%q\n%q \"$@\"\nrc=$?\n(sleep 2) &\nexit $rc\n", log, f.git)
	if err := testenv.WriteExecutableFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func (f lingeringGit) remoteRef(t *testing.T, ref string) string {
	t.Helper()
	command := exec.Command(f.git, "-C", f.remote, "rev-parse", "--verify", "--quiet", ref)
	output, _ := command.Output()
	return strings.TrimSpace(string(output))
}

//nolint:paralleltest // t.Setenv pins the git identity for this real-git fixture.
func TestE2ECommitUnderABackgroundingPostCommitHookSucceedsOnceWithRetriesEnabled(t *testing.T) {
	f := newLingeringGit(t)
	f.holdStderrInHook(t, "post-commit")
	writeEngineFile(t, filepath.Join(f.clone, "b.txt"), "b\n")
	runEngineGit(t, f.clone, "add", "-A")
	attempts, err := runCommandStatus(context.Background(), runner.New(), 0, 2, f.clone, "git", "commit", "-m", "second")
	if err != nil || attempts != 1 {
		t.Fatalf("commit = attempts %d, err %v, want one successful attempt", attempts, err)
	}
	if subjects := runEngineGit(t, f.clone, "log", "--format=%s", "-3"); subjects != "second\nadd a.txt\n" {
		t.Fatalf("history = %q, want exactly one new commit", subjects)
	}
}

// TestE2EHookRunningPushesSucceedUnderABackgroundingPrePushHook covers every
// push that runs the pre-push hook. Git hands that hook its own stdout, so
// the hook's background job holds stdout as well as stderr; each push reads
// neither as its answer, and the push that succeeded must report success.
//
//nolint:paralleltest // t.Setenv pins the git identity for this real-git fixture.
func TestE2EHookRunningPushesSucceedUnderABackgroundingPrePushHook(t *testing.T) {
	f := newLingeringGit(t)
	f.holdStderrInHook(t, "pre-push")
	ctx := context.Background()
	if result, err := (batchGit{run: runner.New(), dir: f.clone}).push(ctx, "--quiet", "origin", f.head+":refs/heads/integration/x"); err != nil {
		t.Fatalf("integration push = %+v, %v, want success", result, err)
	}
	if attempts, err := runCommandStatus(ctx, runner.New(), 0, 2, f.clone, "git", "push", "-u", "origin", "HEAD:refs/heads/operation"); err != nil || attempts != 1 {
		t.Fatalf("operation push = attempts %d, %v, want one successful attempt", attempts, err)
	}
	if err := (gitcli.Client{Runner: runner.New()}).PushForceWithLeaseHead(ctx, f.clone, "rewritten", ""); err != nil {
		t.Fatalf("lease push: %v", err)
	}
	for _, ref := range []string{"integration/x", "operation", "rewritten"} {
		if got := f.remoteRef(t, "refs/heads/"+ref); got != f.head {
			t.Fatalf("remote %s = %q, want %s", ref, got, f.head)
		}
	}
	if _, err := runGitPushDeleteWithLease(ctx, runner.New(), f.clone, f.remote, "refs/heads/operation", f.head); err != nil {
		t.Fatalf("lease delete: %v", err)
	}
	if got := f.remoteRef(t, "refs/heads/operation"); got != "" {
		t.Fatalf("remote operation = %q after the delete, want it gone", got)
	}
}

//nolint:paralleltest // t.Setenv pins the git identity and GIT_SSH_COMMAND for this real-git fixture.
func TestE2ENetworkVerbsSucceedWithCompleteOutputUnderAnSSHHolderOfStderr(t *testing.T) {
	f := newLingeringGit(t)
	f.holdStderrInSSH(t)
	f.commit(t, "n.txt")
	ctx := context.Background()

	// The direct landing route: the pre-push gate's ls-remote, then the
	// target push. Either failing is what records a conflict receipt.
	gate, err := runWorktreeMergePrePushGate(ctx, f.clone, f.head, "refs/heads/main", 0, 0)
	if err != nil || gate.Status != "passed" || gate.PreviousRemoteSHA == strings.Repeat("0", 40) {
		t.Fatalf("pre-push gate = %+v, %v, want a pass that read the remote tip", gate, err)
	}
	if err := pushWorktreeMergeRef(ctx, f.clone, f.head, "refs/heads/main", false, 0, 0); err != nil {
		t.Fatalf("landing push: %v, want success", err)
	}
	if got := f.remoteRef(t, "refs/heads/main"); got != f.head {
		t.Fatalf("remote main = %q, want the pushed %s", got, f.head)
	}
	if err := pushWorktreeMergeRefWithExpectedAbsent(ctx, f.clone, f.head, "refs/heads/candidate", false, true, 0, 0); err != nil {
		t.Fatalf("create-only push: %v, want success proven by complete porcelain", err)
	}
	output, _, err := runCommand(ctx, runner.New(), 0, 0, f.clone, "git", "ls-remote", "--heads", "origin", "refs/heads/main")
	if err != nil || !strings.HasPrefix(output, f.head+"\trefs/heads/main") {
		t.Fatalf("ls-remote = %q, %v, want the complete answer", output, err)
	}
	if _, err := (batchGit{run: runner.New(), dir: f.clone}).out(ctx, "fetch", "--quiet", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		t.Fatalf("integration fetch: %v", err)
	}
	if err := (gitcli.Client{Runner: runner.New()}).Fetch(ctx, f.clone, "origin"); err != nil {
		t.Fatalf("gitcli fetch: %v", err)
	}
}

//nolint:paralleltest // t.Setenv pins the git identity and PATH for this real-git fixture.
func TestE2EExitStatusProbesAnswerThroughAWrapperThatHoldsEveryStream(t *testing.T) {
	f := newLingeringGit(t)
	runEngineGit(t, f.clone, "push", "-q", "origin", "HEAD:refs/heads/release")
	runEngineGit(t, f.clone, "fetch", "-q", "origin")
	f.relayThroughWrapper(t)
	ctx := context.Background()

	// The clone was fetched just above; the memo keeps EnsureCanonical's own
	// fetch, whose stdout the wrapper would hold, out of this base check.
	memo := NewFetchMemo()
	memo.MarkFetched(f.clone)
	options := Options{Ref: "release", FetchMemoDiscovery: true, FetchMemo: memo}
	if err := verifyRemoteRef(ctx, f.clone, options, "release"); err != nil {
		t.Fatalf("verifyRemoteRef(release): %v, want the present ref verified", err)
	}
	resolved, err := EnsureCanonical(ctx, Repository{Slug: "acme/app", Path: f.clone}, f.clone, options)
	if err != nil || resolved.Ref != "release" || resolved.Fallback {
		t.Fatalf("EnsureCanonical = %+v, %v, want the requested base release kept", resolved, err)
	}
	if err := verifyRemoteRef(ctx, f.clone, options, "absent"); !errors.Is(err, errRemoteRefMissing) {
		t.Fatalf("verifyRemoteRef(absent) = %v, want errRemoteRefMissing", err)
	}
	if !validMergeBranch(ctx, f.clone, "release") {
		t.Fatal("check-ref-format rejected a valid branch name")
	}
	git := batchGit{run: runner.New(), dir: f.clone}
	if yes, err := git.test(ctx, "merge-base", "--is-ancestor", f.head, f.head); err != nil || !yes {
		t.Fatalf("batchGit.test = %v, %v, want yes", yes, err)
	}
	client := gitcli.Client{Runner: runner.New()}
	if yes, err := client.IsAncestor(ctx, f.clone, f.head, f.head); err != nil || !yes {
		t.Fatalf("IsAncestor = %v, %v, want yes", yes, err)
	}
	if exists, err := client.CommitObjectExists(ctx, f.clone, f.head); err != nil || !exists {
		t.Fatalf("CommitObjectExists = %v, %v, want true", exists, err)
	}
	// A parsed answer whose stdout the wrapper held stays strict.
	if _, err := client.RevParse(ctx, f.clone, "HEAD"); !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("RevParse through a stdout relay = %v, want ErrOutputIncomplete", err)
	}
}

//nolint:paralleltest // t.Setenv pins the git identity and PATH for this real-git fixture.
func TestE2ECreateOnlyPushWithCutPorcelainIsIndeterminateAndNeverReplayed(t *testing.T) {
	f := newLingeringGit(t)
	log := f.relayThroughWrapper(t)
	started := time.Now()
	err := pushWorktreeMergeRefWithExpectedAbsent(context.Background(), f.clone, f.head, "refs/heads/candidate", false, true, 0, 2)
	if err == nil || !strings.Contains(err.Error(), "indeterminate") || !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("create-only push = %v, want an explicit indeterminate error", err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if pushes := strings.Count(string(calls), "push "); pushes != 1 {
		t.Fatalf("git push ran %d times with retries enabled, want once: %q", pushes, calls)
	}
	if got := f.remoteRef(t, "refs/heads/candidate"); got != f.head {
		t.Fatalf("remote candidate = %q: the push itself ran and created it", got)
	}
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("create-only push took %s", elapsed)
	}
}

// TestE2EStatusOnlyMutationsSucceedThroughAWrapperThatHoldsEveryStream is
// the shape of a git shim, or a hook git hands its own stdout, whose
// background job holds stdout past the wait delay. Each mutation here is
// answered by its exit status alone: the landing push that advanced the
// target reports success -- the error that would record a conflict receipt
// -- and so do the fetches, clone and commit, each run exactly once.
//
//nolint:paralleltest // t.Setenv pins the git identity and PATH for this real-git fixture.
func TestE2EStatusOnlyMutationsSucceedThroughAWrapperThatHoldsEveryStream(t *testing.T) {
	f := newLingeringGit(t)
	f.commit(t, "landing.txt")
	ctx := context.Background()
	// The gate's ls-remote is a parsed answer: it runs before the wrapper.
	gate, err := runWorktreeMergePrePushGate(ctx, f.clone, f.head, "refs/heads/main", 0, 0)
	if err != nil || gate.Status != "passed" {
		t.Fatalf("pre-push gate = %+v, %v", gate, err)
	}
	log := f.relayThroughWrapper(t)
	if err := pushWorktreeMergeRef(ctx, f.clone, f.head, "refs/heads/main", false, 0, 2); err != nil {
		t.Fatalf("landing push: %v, want success: it advanced the target", err)
	}
	if got := f.remoteRef(t, "refs/heads/main"); got != f.head {
		t.Fatalf("remote main = %q, want the pushed %s", got, f.head)
	}
	client := gitcli.Client{Runner: runner.New()}
	if err := client.Fetch(ctx, f.clone, "origin"); err != nil {
		t.Fatalf("gitcli fetch: %v", err)
	}
	if err := client.FetchRefs(ctx, f.clone, "origin", "refs/heads/main"); err != nil {
		t.Fatalf("gitcli fetch refs: %v", err)
	}
	if _, err := runCommandStatus(ctx, runner.New(), 0, 2, f.clone, "git", "fetch", "--quiet", "origin"); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if _, err := runCommandStatus(ctx, runner.New(), 0, 2, t.TempDir(), "git", "clone", "--quiet", f.remote, filepath.Join(t.TempDir(), "second")); err != nil {
		t.Fatalf("clone: %v", err)
	}
	writeEngineFile(t, filepath.Join(f.clone, "c.txt"), "c\n")
	runEngineGit(t, f.clone, "add", "-A")
	if err := client.CommitNoVerify(ctx, f.clone, "third"); err != nil {
		t.Fatalf("commit: %v", err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for verb, want := range map[string]int{"push ": 1, "clone ": 1, "commit ": 1, "fetch ": 3} {
		if got := strings.Count(string(calls), verb); got != want {
			t.Errorf("git %sran %d times, want %d: %q", verb, got, want, calls)
		}
	}
}

// TestE2EParsedAnswersNeverReadAStderrWarning runs real git into an
// ambiguous refname: git warns on stderr, and the parsed SHA is stdout alone.
//
//nolint:paralleltest // t.Setenv pins the git identity for this real-git fixture.
func TestE2EParsedAnswersNeverReadAStderrWarning(t *testing.T) {
	f := newLingeringGit(t)
	runEngineGit(t, f.clone, "tag", "main", f.head)
	client := gitcli.Client{Runner: runner.New()}
	sha, err := client.RevParse(context.Background(), f.clone, "main")
	if err != nil || sha != f.head {
		t.Fatalf("RevParse(ambiguous main) = %q, %v, want exactly %s", sha, err, f.head)
	}
	output, _, err := runCommand(context.Background(), runner.New(), 0, 0, f.clone, "git", "rev-parse", "main")
	if err != nil || strings.TrimSpace(output) != f.head {
		t.Fatalf("runCommand(rev-parse ambiguous main) = %q, %v, want exactly %s", output, err, f.head)
	}
}

// TestE2EAStoppedRefProbeNeverSendsTheRunToTheDefaultBranch runs the base
// check through a git wrapper that, for the probe, traps SIGTERM and exits 1
// -- git's "no" -- once the probe's deadline stops it. That exit is no answer:
// the run must fail with the stop, and never look up the default branch.
//
//nolint:paralleltest // t.Setenv pins the git identity and PATH for this real-git fixture.
func TestE2EAStoppedRefProbeNeverSendsTheRunToTheDefaultBranch(t *testing.T) {
	f := newLingeringGit(t)
	runEngineGit(t, f.clone, "fetch", "-q", "origin")
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>%q\ncase \"$*\" in *rev-parse*) trap 'exit 1' TERM; while :; do sleep 0.05; done;; esac\nexec %q \"$@\"\n", log, f.git)
	if err := testenv.WriteExecutableFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	memo := NewFetchMemo()
	memo.MarkFetched(f.clone)
	options := Options{Ref: "release", Timeout: 500 * time.Millisecond, FetchMemoDiscovery: true, FetchMemo: memo}
	resolved, err := EnsureCanonical(context.Background(), Repository{Slug: "acme/app", Path: f.clone}, f.clone, options)
	if err == nil || resolved.Fallback || errors.Is(err, errRemoteRefMissing) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("EnsureCanonical = %+v, %v, want the stopped probe's deadline and no fallback", resolved, err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if lines := strings.Split(strings.TrimSpace(string(calls)), "\n"); len(lines) != 1 || !strings.Contains(lines[0], "rev-parse") {
		t.Fatalf("git calls = %q, want only the stopped probe: no default-branch lookup", calls)
	}
}

// observedOutput is what a wrapped production call captured: stdout for a
// command run with separate streams (runCommand, sneat-dev/wb#1127), the
// combined capture for one that still asks for it.
func observedOutput(result runner.Result) string {
	return result.Stdout + result.CombinedOutput
}

// TestE2EDirectLandingThroughAPushHolderRecordsLanded drives a whole direct
// landing with a git wrapper whose background job holds every stream of
// `git push` -- the push answers by its exit status alone. The push advances
// the target, and the receipt must record the landing, not a conflict.
//
//nolint:paralleltest // t.Setenv pins PATH and the gh fixture for this real-git landing.
func TestE2EDirectLandingThroughAPushHolderRecordsLanded(t *testing.T) {
	fixture := newEngineFixture(t)
	writeEngineGoModule(t, fixture.canonical, "package app\n")
	runEngineGit(t, fixture.canonical, "add", "go.mod", "app.go")
	runEngineGit(t, fixture.canonical, "commit", "-m", "test: add Go validation fixture")
	runEngineGit(t, fixture.canonical, "push", "origin", "main")
	source := createMergeSource(t, fixture, "push-holder-source", "feature/push-holder", "held.txt", "held\n")
	receipt, err := PrepareWorktreeMerge(context.Background(), WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	})
	if err != nil || receipt.Status != WorktreeMergePrepared {
		t.Fatalf("prepared = %+v, %v", receipt, err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "pushes.log")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = push ]; then\n  echo \"$*\" >>%q\n  %q \"$@\"\n  rc=$?\n  (sleep 2) &\n  exit $rc\nfi\nexec %q \"$@\"\n", log, gitPath, gitPath)
	if err := testenv.WriteExecutableFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	landed, err := ResumeWorktreeMerge(context.Background(), WorktreeMergeLandOptions{
		ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Route: WorktreeMergeRouteDirect,
		Timeout: 10 * time.Second, Retry: 2, CheckPollInterval: time.Millisecond,
	})
	if err != nil || landed.Status != WorktreeMergeLanded || landed.LandingSHA != receipt.Candidate.SHA {
		t.Fatalf("landing = %+v, %v, want the candidate %s recorded as landed", landed, err, receipt.Candidate.SHA)
	}
	persisted, err := readWorktreeMergeReceipt(receipt.ReceiptPath)
	if err != nil || persisted.Status != WorktreeMergeLanded || persisted.Failure != "" {
		t.Fatalf("persisted receipt = %+v, %v, want landed with no failure", persisted, err)
	}
	if got := strings.TrimSpace(runEngineGit(t, fixture.canonical, "ls-remote", "origin", "refs/heads/main")); !strings.HasPrefix(got, receipt.Candidate.SHA+"\t") {
		t.Fatalf("remote main = %q, want the landed candidate %s", got, receipt.Candidate.SHA)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if pushes := strings.Count(string(calls), "refs/heads/main"); pushes != 1 {
		t.Fatalf("target push ran %d times with retries enabled, want once: %q", pushes, calls)
	}
}

// TestE2EAPushWhoseWrapperDiesBySignalAfterPushingRunsOnce: the wrapper
// finishes the real push and then dies by SIGTERM while the caller's context
// is live. Exit code -1 is no answer of the push's own, so retries never
// replay it, and the push it already made stands.
//
//nolint:paralleltest // t.Setenv pins PATH and the git identity for this real-git fixture.
func TestE2EAPushWhoseWrapperDiesBySignalAfterPushingRunsOnce(t *testing.T) {
	f := newLingeringGit(t)
	f.commit(t, "signalled.txt")
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >>%q\n%q \"$@\"\nkill -TERM $$\n", log, f.git)
	if err := testenv.WriteExecutableFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	attempts, err := runCommandStatus(context.Background(), runner.New(), 0, 2, f.clone, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
	if err == nil || attempts != 1 {
		t.Fatalf("push = %d attempts, %v, want one attempt and its error", attempts, err)
	}
	if got := f.remoteRef(t, "refs/heads/main"); got != f.head {
		t.Fatalf("remote main = %q, want the push the wrapper made before dying: %s", got, f.head)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := strings.Count(string(calls), "push "); got != 1 {
		t.Fatalf("git push ran %d times with retries enabled, want once: %q", got, calls)
	}
}

// TestE2EDirectLandingWhosePushDiesBySignalReconcilesAgainstTheRemote: the
// git wrapper dies by SIGTERM around the target push, so the push answers
// nothing. When it pushed first, the exact remote ref equals the candidate
// and the receipt records Landed. When it died before pushing, the receipt
// keeps its resumable prepared status -- never conflict -- and a plain resume
// lands the candidate.
//
//nolint:paralleltest // t.Setenv pins PATH and the gh fixture for this real-git landing.
func TestE2EDirectLandingWhosePushDiesBySignalReconcilesAgainstTheRemote(t *testing.T) {
	for _, pushedFirst := range []bool{true, false} {
		//nolint:paralleltest // Process-wide PATH changes; rows stay sequential.
		t.Run(fmt.Sprintf("pushed first %v", pushedFirst), func(t *testing.T) {
			fixture := newEngineFixture(t)
			writeEngineGoModule(t, fixture.canonical, "package app\n")
			runEngineGit(t, fixture.canonical, "add", "go.mod", "app.go")
			runEngineGit(t, fixture.canonical, "commit", "-m", "test: add Go validation fixture")
			runEngineGit(t, fixture.canonical, "push", "origin", "main")
			source := createMergeSource(t, fixture, "signal-source", "feature/signal", "signal.txt", "signal\n")
			receipt, err := PrepareWorktreeMerge(context.Background(), WorktreeMergePrepareOptions{
				ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
			})
			if err != nil || receipt.Status != WorktreeMergePrepared {
				t.Fatalf("prepared = %+v, %v", receipt, err)
			}
			gitPath, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			log := filepath.Join(dir, "pushes.log")
			push := fmt.Sprintf("%q \"$@\"\n  kill -TERM $$", gitPath)
			if !pushedFirst {
				push = "kill -TERM $$"
			}
			script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = push ]; then\n  echo \"$*\" >>%q\n  %s\nfi\nexec %q \"$@\"\n", log, push, gitPath)
			if err := testenv.WriteExecutableFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			installWorktreeMergeDirectGH(t)
			t.Setenv("WB_TEST_REMOTE", fixture.repository.CloneURL)
			path := os.Getenv("PATH")
			t.Setenv("PATH", dir+string(os.PathListSeparator)+path)
			options := WorktreeMergeLandOptions{
				ProjectsRoot: fixture.githubDir, Receipt: receipt.ReceiptPath, Route: WorktreeMergeRouteDirect,
				Timeout: 10 * time.Second, Retry: 2, CheckPollInterval: time.Millisecond,
			}
			landed, err := ResumeWorktreeMerge(context.Background(), options)
			if calls, _ := os.ReadFile(log); strings.Count(string(calls), "refs/heads/main") != 1 {
				t.Fatalf("target push ran %q, want once with retries enabled", calls)
			}
			if pushedFirst {
				if err != nil || landed.Status != WorktreeMergeLanded || landed.LandingSHA != receipt.Candidate.SHA || landed.Failure != "" {
					t.Fatalf("landing = status %s landing %s failure %q err %v, want the remote's candidate recorded as landed", landed.Status, landed.LandingSHA, landed.Failure, err)
				}
				if stored, readErr := readWorktreeMergeReceipt(receipt.ReceiptPath); readErr != nil || stored.Status != WorktreeMergeLanded || stored.Failure != "" {
					t.Fatalf("persisted landing = status %s failure %q (read %v), want landed with no failure", stored.Status, stored.Failure, readErr)
				}
				return
			}
			persisted, readErr := readWorktreeMergeReceipt(receipt.ReceiptPath)
			if err == nil || !strings.Contains(err.Error(), "left its outcome unknown") || readErr != nil || persisted.Status != WorktreeMergePrepared || persisted.LandingSHA != "" {
				t.Fatalf("unanswered push = status %s err %v (read %v), want the prepared receipt held, never conflict", persisted.Status, err, readErr)
			}
			t.Setenv("PATH", path)
			resumed, err := ResumeWorktreeMerge(context.Background(), options)
			if err != nil || resumed.Status != WorktreeMergeLanded || resumed.LandingSHA != receipt.Candidate.SHA || resumed.Failure != "" {
				t.Fatalf("resume = status %s landing %s failure %q err %v, want the candidate landed and the unknown outcome resolved", resumed.Status, resumed.LandingSHA, resumed.Failure, err)
			}
			if stored, readErr := readWorktreeMergeReceipt(receipt.ReceiptPath); readErr != nil || stored.Status != WorktreeMergeLanded || stored.Failure != "" {
				t.Fatalf("persisted resume = status %s failure %q (read %v), want landed with no failure", stored.Status, stored.Failure, readErr)
			}
		})
	}
}

// TestE2EAnInterruptedCandidateMergeIsHeldPreparingNeverConflict: the git
// wrapper dies by SIGTERM in the candidate's source merge, so the merge
// answers nothing. The receipt keeps its interrupted preparing status --
// never conflict -- with the failure named, and the candidate is left clean
// at the head it had before the merge. It recovers as a crashed prepare
// does: merge resume, then prepare.
//
//nolint:paralleltest // t.Setenv pins PATH for this real-git prepare.
func TestE2EAnInterruptedCandidateMergeIsHeldPreparingNeverConflict(t *testing.T) {
	fixture := newEngineFixture(t)
	writeEngineGoModule(t, fixture.canonical, "package app\n")
	runEngineGit(t, fixture.canonical, "add", "go.mod", "app.go")
	runEngineGit(t, fixture.canonical, "commit", "-m", "test: add Go validation fixture")
	runEngineGit(t, fixture.canonical, "push", "origin", "main")
	source := createMergeSource(t, fixture, "interrupted-merge-source", "feature/interrupted-merge", "merged.txt", "merged\n")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = merge ] && [ \"$2\" != --abort ]; then kill -TERM $$; fi\nexec %q \"$@\"\n", gitPath)
	if err := testenv.WriteExecutableFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+path)
	options := WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir, Sources: []string{source.WorktreeDir}, Target: "main", Model: "test-model", AgentRuntime: "test",
	}
	held, err := PrepareWorktreeMerge(context.Background(), options)
	if err == nil || !strings.Contains(err.Error(), "left its outcome unknown") {
		t.Fatalf("interrupted merge = %v, want its unknown outcome reported", err)
	}
	persisted, readErr := readWorktreeMergeReceipt(held.ReceiptPath)
	if readErr != nil || persisted.Status != WorktreeMergePreparing || held.Status != WorktreeMergePreparing || !strings.Contains(persisted.Failure, "left its outcome unknown") {
		t.Fatalf("held receipt = status %s / %s failure %q (read %v), want preparing with the unknown outcome named, never conflict", held.Status, persisted.Status, persisted.Failure, readErr)
	}
	t.Setenv("PATH", path)
	if status := strings.TrimSpace(runEngineGit(t, persisted.Candidate.Worktree, "status", "--porcelain")); status != "" {
		t.Fatalf("candidate left dirty: %q", status)
	}
	if head := strings.TrimSpace(runEngineGit(t, persisted.Candidate.Worktree, "rev-parse", "HEAD")); head != persisted.TargetSHA {
		t.Fatalf("candidate head %s, want the target %s it was cut from: the merge never ran", head, persisted.TargetSHA)
	}
	// Recovery is the interrupted-prepare path a crash takes: a plain rerun
	// refuses to refresh a receipt still preparing; merge resume re-observes
	// that no prepared candidate exists and closes the receipt; prepare then
	// re-integrates from the current heads.
	if rerun, rerunErr := PrepareWorktreeMerge(context.Background(), options); rerunErr == nil || rerun.Status != WorktreeMergePreparing {
		t.Fatalf("plain rerun = status %s err %v, want the preparing receipt refused", rerun.Status, rerunErr)
	}
	if _, resumeErr := ResumeWorktreeMerge(context.Background(), WorktreeMergeLandOptions{ProjectsRoot: fixture.githubDir, Receipt: held.ReceiptPath}); resumeErr == nil || !strings.Contains(resumeErr.Error(), "no recoverable prepared candidate") {
		t.Fatalf("resume = %v, want the missing candidate observed", resumeErr)
	}
	if again, againErr := PrepareWorktreeMerge(context.Background(), options); againErr != nil || again.Status != WorktreeMergePrepared {
		t.Fatalf("prepare after resume = status %s err %v, want the candidate prepared", again.Status, againErr)
	}
}

// TestE2EForwardRepairRootConflictNamesTheConflictingFile: a required root
// that conflicts with the repair candidate fails naming the conflicting
// file. Git prints its CONFLICT lines on stdout, which the status-only merge
// discards, so the paths are read back from the index; the merge is then
// aborted, leaving the candidate clean.
func TestE2EForwardRepairRootConflictNamesTheConflictingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runEngineGit(t, dir, "init", "-q", "-b", "main")
	runEngineGit(t, dir, "config", "user.email", "test@example.com")
	runEngineGit(t, dir, "config", "user.name", "Test")
	writeEngineFile(t, filepath.Join(dir, "clash.txt"), "base\n")
	runEngineGit(t, dir, "add", "clash.txt")
	runEngineGit(t, dir, "commit", "-q", "-m", "base")
	runEngineGit(t, dir, "checkout", "-q", "-b", "root")
	writeEngineFile(t, filepath.Join(dir, "clash.txt"), "root side\n")
	runEngineGit(t, dir, "commit", "-q", "-am", "root")
	root := strings.TrimSpace(runEngineGit(t, dir, "rev-parse", "HEAD"))
	runEngineGit(t, dir, "checkout", "-q", "main")
	writeEngineFile(t, filepath.Join(dir, "clash.txt"), "candidate side\n")
	runEngineGit(t, dir, "commit", "-q", "-am", "candidate")
	err := mergePublishedForwardRepairRootsWithRunner(t.Context(), defaultRunner, dir, []WorktreeMergeValidationFailureSealRoot{{Kind: "receipt_target", SHA: root}}, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "merge required receipt_target root "+root) || !strings.Contains(err.Error(), "conflicting paths: clash.txt") {
		t.Fatalf("conflicting root = %v, want the conflicting file named", err)
	}
	if status := strings.TrimSpace(runEngineGit(t, dir, "status", "--porcelain")); status != "" {
		t.Fatalf("candidate left mid-merge: %q", status)
	}
}

// TestE2ECommandCancelledBeforeStartIsAnsweredNeverUnanswered: a context
// that ended before the process started ran nothing -- a definite failure,
// never unanswered -- while one that ends after the start stopped a running
// command, whose outcome is unanswered.
func TestE2ECommandCancelledBeforeStartIsAnsweredNeverUnanswered(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	before, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runCommandStatus(before, defaultRunner, 0, 2, dir, "sleep", "5"); err == nil || unanswered(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled before start = %v (unanswered %v), want a definite failure", err, unanswered(err))
	}
	if _, err := runCommandStatus(context.Background(), defaultRunner, 200*time.Millisecond, 0, dir, "sleep", "5"); err == nil || !unanswered(err) {
		t.Fatalf("cancelled after start = %v (unanswered %v), want an unknown outcome", err, unanswered(err))
	}
}
