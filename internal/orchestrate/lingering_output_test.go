package orchestrate

// sneat-dev/wb#1127: a descendant that keeps only stderr open past the
// runner's wait delay -- an ssh ControlPersist master, a credential helper,
// a hook's background job -- must never turn a command that succeeded into a
// failure, a retry or a fallback; and a command that exited 0 is never
// replayed. The real-process cases, which run real git through the real
// runner, are in lingering_output_e2e_test.go.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

func TestRunCommandOptsNeverReplaysACommandThatExitedZero(t *testing.T) {
	t.Parallel()
	fake := runnertest.New(t)
	for range 4 {
		fake.Expect(func(runnertest.Call) bool { return true }, runner.Result{Stdout: "partial"}, runner.ErrOutputIncomplete)
	}
	_, attempts, err := runCommandOpts(context.Background(), fake, runner.RunOptions{}, 0, 3, "/repo", "git", "commit", "-m", "once")
	if attempts != 1 || fake.CallCount() != 1 {
		t.Fatalf("attempts = %d, calls = %d, want exactly one: the commit already ran", attempts, fake.CallCount())
	}
	if !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("err = %v, want ErrOutputIncomplete reported, not swallowed", err)
	}
}

// Only a definitive failure -- a non-zero exit under a live context with
// every stream complete -- is replayed. A non-zero exit whose output was
// cut, or one observed after the deadline or a cancellation, has an unknown
// outcome: a fetch or push it was may already have changed something.
func TestRunCommandOptsReplaysOnlyADefinitiveFailure(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name     string
		result   runner.Result
		err      error
		attempts int
	}{
		{"definitive exit 1", runner.Result{ExitCode: 1}, errors.New("exit status 1"), 3},
		{"exit 1 with cut output", runner.Result{ExitCode: 1}, fmt.Errorf("%w: %w", errors.New("exit status 1"), runner.ErrOutputIncomplete), 1},
		{"exit 1 with undelivered stdin", runner.Result{ExitCode: 1}, fmt.Errorf("%w: %w", errors.New("exit status 1"), runner.ErrInputIncomplete), 1},
		{"exit 1 after the deadline", runner.Result{ExitCode: 1}, fmt.Errorf("%w: %w", errors.New("exit status 1"), context.DeadlineExceeded), 1},
		{"stopped by cancellation", runner.Result{ExitCode: -1}, fmt.Errorf("%w: %w", errors.New("signal: terminated"), context.Canceled), 1},
		{"exit 0 after the deadline", runner.Result{}, context.DeadlineExceeded, 1},
		{"killed by a signal under a live context", runner.Result{ExitCode: -1}, errors.New("signal: terminated"), 1},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := runnertest.New(t)
			for range 3 {
				fake.Expect(func(runnertest.Call) bool { return true }, row.result, row.err)
			}
			_, attempts, err := runCommandOpts(context.Background(), fake, runner.RunOptions{}, 0, 2, "/repo", "git", "fetch")
			if attempts != row.attempts || fake.CallCount() != row.attempts || err == nil {
				t.Fatalf("attempts = %d, calls = %d, err = %v, want %d attempts and an error", attempts, fake.CallCount(), err, row.attempts)
			}
		})
	}
}

// deadlineRunner answers only after its call's deadline has passed, the way
// a git that exited before the deadline is still reported after it when a
// descendant holds one of its pipes into the wait delay.
type deadlineRunner struct {
	runner.Runner
	result runner.Result
	err    error
	calls  int
}

func (r *deadlineRunner) RunOpts(ctx context.Context, _ string, _ runner.RunOptions, _ string, _ ...string) (runner.Result, error) {
	r.calls++
	<-ctx.Done()
	return r.result, r.err
}

// A push near its deadline, with retries allowed, runs exactly once whether
// it is status-only (exit 0 is success, whatever the deadline did while
// stderr drained) or create-only (exit 0 with its porcelain cut is
// indeterminate, never replayed).
func TestRunCommandNeverReplaysAPushThatExitedZeroNearItsDeadline(t *testing.T) {
	t.Parallel()
	push := []string{"push", "--no-verify", "origin", "HEAD:refs/heads/main"}
	status := &deadlineRunner{result: runner.Result{Stderr: "remote: processing"}}
	if attempts, err := runCommandStatus(context.Background(), status, 10*time.Millisecond, 2, "/repo", "git", push...); err != nil || attempts != 1 || status.calls != 1 {
		t.Fatalf("status-only push = attempts %d, calls %d, %v, want one successful attempt", attempts, status.calls, err)
	}
	createOnly := &deadlineRunner{result: runner.Result{Stdout: "To origin\n"}, err: runner.ErrOutputIncomplete}
	output, attempts, err := runCommandOpts(context.Background(), createOnly, runner.RunOptions{}, 10*time.Millisecond, 2, "/repo", "git", "push", "--porcelain", "origin", "HEAD:refs/heads/candidate")
	if !errors.Is(err, runner.ErrOutputIncomplete) || attempts != 1 || createOnly.calls != 1 {
		t.Fatalf("create-only push = attempts %d, calls %d, %v, want one attempt reported as cut", attempts, createOnly.calls, err)
	}
	if porcelainCreated(output, "refs/heads/candidate") {
		t.Fatalf("cut porcelain %q proved a creation", output)
	}
}

// A parsed answer is stdout alone: a diagnostic on stderr -- an ssh banner,
// "[new branch]" in a progress line, an ambiguous-refname warning -- never
// becomes a SHA or proves a creation.
func TestParsedAnswersNeverReadStderr(t *testing.T) {
	t.Parallel()
	fake := runnertest.New(t).
		ExpectArgv([]string{"git", "ls-remote", "--heads", "origin", "refs/heads/main"}, runner.Result{Stderr: "Warning: Permanently added 'example.test' (ED25519) to the list of known hosts.\n"}, nil).
		ExpectArgv([]string{"git", "push", "--porcelain", "origin", "HEAD:refs/heads/candidate"}, runner.Result{Stdout: "To origin\n=\tHEAD:refs/heads/candidate\t[up to date]\nDone\n", Stderr: "*\tHEAD:refs/heads/candidate\t[new branch]\n"}, nil)
	remote, _, err := runCommandOpts(context.Background(), fake, runner.RunOptions{}, 0, 0, "/repo", "git", "ls-remote", "--heads", "origin", "refs/heads/main")
	if err != nil || remote != "" {
		t.Fatalf("ls-remote = %q, %v, want the empty stdout alone", remote, err)
	}
	if tip, err := lsRemoteRefSHA(remote, "refs/heads/main"); err != nil || tip != strings.Repeat("0", 40) {
		t.Fatalf("ls-remote tip = %q, %v, want the zero id for an absent ref", tip, err)
	}
	pushed, _, err := runCommandOpts(context.Background(), fake, runner.RunOptions{}, 0, 0, "/repo", "git", "push", "--porcelain", "origin", "HEAD:refs/heads/candidate")
	if err != nil || porcelainCreated(pushed, "refs/heads/candidate") {
		t.Fatalf("push = %q, %v: a [new branch] line on stderr proved a creation", pushed, err)
	}
}

func TestPorcelainCreatedNamesExactlyTheDestinationRef(t *testing.T) {
	t.Parallel()
	rows := map[string]bool{
		"To origin\n*\tabc:refs/heads/candidate\t[new branch]\nDone\n":   true,
		"To origin\n*\tabc:refs/heads/candidate-2\t[new branch]\nDone\n": false,
		"To origin\n=\tabc:refs/heads/candidate\t[up to date]\nDone\n":   false,
		"To origin\n \tabc:refs/heads/candidate\t1..2\nDone\n":           false,
		"*\tabc\t[new branch]\n":              false,
		"[new branch] refs/heads/candidate\n": false,
	}
	for stdout, want := range rows {
		if got := porcelainCreated(stdout, "refs/heads/candidate"); got != want {
			t.Errorf("porcelainCreated(%q) = %v, want %v", stdout, got, want)
		}
	}
}

func TestLsRemoteRefSHAReadsOnlyTheExactRef(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	if tip, err := lsRemoteRefSHA(sha+"\trefs/heads/main\n", "refs/heads/main"); err != nil || tip != sha {
		t.Fatalf("tip = %q, %v", tip, err)
	}
	for _, stdout := range []string{sha + "\trefs/heads/main-2\n", "fatal: no\n", "abc\trefs/heads/main\n"} {
		if tip, err := lsRemoteRefSHA(stdout, "refs/heads/main"); err == nil {
			t.Errorf("lsRemoteRefSHA(%q) = %q, want an error", stdout, tip)
		}
	}
}

func TestRunStatusDiscardsStdoutAndReportsTheExitStatus(t *testing.T) {
	t.Parallel()
	fake := runnertest.New(t)
	fake.Expect(func(runnertest.Call) bool { return true }, runner.Result{ExitCode: 1, Stderr: "why\n"}, errors.New("exit status 1"))
	code, err := runStatus(context.Background(), fake, "/repo", "git", "cat-file", "-e", "x")
	if code != 1 || err == nil || !strings.Contains(err.Error(), "why") {
		t.Fatalf("runStatus = %d, %v, want exit status 1 with the stderr diagnostic", code, err)
	}
	if call := fake.Calls()[0]; !call.Opts.DiscardStdout || call.Opts.DiscardStderr {
		t.Fatalf("opts = %+v, want stdout discarded and stderr kept", call.Opts)
	}
}

func TestEnsureCanonicalFallsBackToTheDefaultBranchOnlyForAMissingRef(t *testing.T) {
	t.Parallel()
	canonical := t.TempDir()
	fetch := []string{"git", "fetch", "--quiet", "origin"}
	verify := []string{"git", "rev-parse", "--verify", "--quiet", "origin/release^{commit}"}
	fake := runnertest.New(t)
	fake.ExpectArgv(fetch, runner.Result{}, nil)
	fake.ExpectArgv(verify, runner.Result{ExitCode: 128, Stderr: "fatal: something else\n"}, errors.New("exit status 128"))
	options := Options{Ref: "release", run: fake}
	resolved, err := EnsureCanonical(context.Background(), Repository{Slug: "acme/app", Path: canonical}, canonical, options)
	if err == nil || resolved.Fallback || !strings.Contains(err.Error(), "something else") {
		t.Fatalf("resolved = %+v, err = %v, want an error and no fallback: the ref was not shown missing", resolved, err)
	}
	if fake.CallCount() != 2 {
		t.Fatalf("calls = %v, want no default-branch lookup after a failure that is not a missing ref", fake.Calls())
	}
}

// cutExit is a non-zero exit whose stdout the wait delay cut: the answer an
// exit status such as 1 normally carries may be only a prefix.
func cutExit(code int) (runner.Result, error) {
	return runner.Result{ExitCode: code}, fmt.Errorf("%w: %w", fmt.Errorf("exit status %d", code), runner.ErrOutputIncomplete)
}

func TestExitOneAnswersAreRefusedWhenTheirOutputWasCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	answer := func(code int) *runnertest.Fake {
		fake := runnertest.New(t)
		result, err := cutExit(code)
		fake.Expect(func(runnertest.Call) bool { return true }, result, err)
		return fake
	}
	if _, err := syncIgnoreGit(ctx, answer(1), "/repo", nil, true, "check-ignore", "--stdin"); !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("syncIgnoreGit = %v, want the cut no-match answer refused", err)
	}
	merge := integrationCommit{SHA: strings.Repeat("a", 40), Parents: []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}}
	if _, err := mergeDelta(ctx, batchGit{run: answer(1), dir: "/repo"}, merge, false); !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("mergeDelta = %v, want the cut conflicted merge-tree answer refused", err)
	}
	if name, err := unusedTemporaryGitRemoteName(ctx, answer(1), "/repo"); name != "" || err == nil || !strings.Contains(err.Error(), "output incomplete") {
		t.Fatalf("unusedTemporaryGitRemoteName = %q, %v, want a cut no-match refused", name, err)
	}
}

func TestKeepCommitsBuildPassesWhenABuildServerHoldsTheOutputPipe(t *testing.T) {
	t.Parallel()
	source := SourceCommit{SHA: strings.Repeat("a", 40), Subject: "kept"}
	held := runnertest.New(t)
	held.Expect(func(runnertest.Call) bool { return true }, runner.Result{CombinedOutput: "BUILD SUCCESSFUL"}, runner.ErrOutputIncomplete)
	if refusal := buildAt(context.Background(), held, "/repo", source, []string{"./gradlew", "build"}); refusal != nil {
		t.Fatalf("buildAt = %+v, want a pass: the build exited 0 and its output is only a diagnostic", refusal)
	}
	failed := runnertest.New(t)
	result, err := cutExit(2)
	failed.Expect(func(runnertest.Call) bool { return true }, result, err)
	if refusal := buildAt(context.Background(), failed, "/repo", source, []string{"./gradlew", "build"}); refusal == nil || refusal.code != LandRefusalKeepDoesNotBuild {
		t.Fatalf("buildAt = %+v, want a does-not-build refusal for a non-zero exit", refusal)
	}
	// A zero exit after the build was cancelled -- a build that trapped the
	// stop -- with its output cut is no proof it built.
	stopped := runnertest.New(t)
	stopped.Expect(func(runnertest.Call) bool { return true }, runner.Result{}, fmt.Errorf("%w: %w", context.Canceled, runner.ErrOutputIncomplete))
	if refusal := buildAt(context.Background(), stopped, "/repo", source, []string{"./gradlew", "build"}); refusal == nil || refusal.code != LandRefusalKeepDoesNotBuild {
		t.Fatalf("buildAt = %+v, want a refusal: the cut output is joined with a cancellation", refusal)
	}
}

// stoppedProbeRunner answers the probe it holds only once the probe's
// context has ended, with the exit status 1 a wrapper that traps SIGTERM may
// exit with, and no context error joined -- os/exec drops it for any
// non-zero exit. Every other call goes to the fake.
type stoppedProbeRunner struct {
	*runnertest.Fake
	probe string
}

func (r stoppedProbeRunner) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	if strings.Join(args, " ") == r.probe {
		<-ctx.Done()
		return runner.Result{ExitCode: 1}, errors.New("exit status 1")
	}
	return r.Fake.RunOpts(ctx, dir, opts, name, args...)
}

func TestEnsureCanonicalNeverFallsBackOnAProbeStoppedByItsDeadline(t *testing.T) {
	t.Parallel()
	canonical := t.TempDir()
	fake := runnertest.New(t).ExpectArgv([]string{"git", "fetch", "--quiet", "origin"}, runner.Result{}, nil)
	run := stoppedProbeRunner{Fake: fake, probe: "rev-parse --verify --quiet origin/release^{commit}"}
	options := Options{Ref: "release", Timeout: 20 * time.Millisecond, run: run}
	resolved, err := EnsureCanonical(context.Background(), Repository{Slug: "acme/app", Path: canonical}, canonical, options)
	if err == nil || resolved.Fallback || errors.Is(err, errRemoteRefMissing) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("resolved = %+v, err = %v, want the stopped probe's error and no fallback", resolved, err)
	}
	if fake.CallCount() != 1 {
		t.Fatalf("calls = %v, want no default-branch lookup after a stopped probe", fake.Calls())
	}
}

// A tree lookup reports a path absent only from a complete, empty answer
// about a revision git could read; every other outcome is an error, so two
// interrupted lookups can never compare equal.
func TestGitBlobAtPathReportsAbsenceOnlyFromACompleteAnswer(t *testing.T) {
	t.Parallel()
	blob := strings.Repeat("b", 40)
	rows := []struct {
		name    string
		result  runner.Result
		err     error
		object  string
		present bool
		fails   bool
	}{
		{"present", runner.Result{Stdout: "100644 blob " + blob + "\tdir/file.txt\x00"}, nil, blob, true, false},
		{"absent", runner.Result{}, nil, "", false, false},
		{"cut", runner.Result{}, runner.ErrOutputIncomplete, "", false, true},
		{"stopped", runner.Result{ExitCode: -1}, fmt.Errorf("%w: %w", errors.New("signal: terminated"), context.Canceled), "", false, true},
		{"unreadable revision", runner.Result{ExitCode: 128, Stderr: "fatal: not a tree object\n"}, errors.New("exit status 128"), "", false, true},
		{"another entry", runner.Result{Stdout: "100644 blob " + blob + "\tdir/other.txt\x00"}, nil, "", false, true},
		{"malformed entry", runner.Result{Stdout: "garbage\tdir/file.txt\x00"}, nil, "", false, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := runnertest.New(t).ExpectArgv([]string{"git", "--literal-pathspecs", "ls-tree", "--full-tree", "-z", "HEAD", "--", "dir/file.txt"}, row.result, row.err)
			object, present, err := gitBlobAtPath(context.Background(), fake, "/repo", "HEAD", "dir/file.txt")
			if object != row.object || present != row.present || (err != nil) != row.fails {
				t.Fatalf("gitBlobAtPath = %q, %v, %v, want %q, %v, fails=%v", object, present, err, row.object, row.present, row.fails)
			}
		})
	}
	both := runnertest.New(t)
	for range 2 {
		both.Expect(func(runnertest.Call) bool { return true }, runner.Result{}, runner.ErrOutputIncomplete)
	}
	if equal, err := sameObjectAtPath(context.Background(), both, "/repo", "source", "target", "go.mod"); equal || !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("sameObjectAtPath = %v, %v, want an error, never equality", equal, err)
	}
}

// A batch fetch or merge answers by its exit status: stdout is discarded, so
// a post-merge hook's background job cannot report a committed merge as
// failed, and a failure carries stderr.
func TestBatchMutationsDiscardStdout(t *testing.T) {
	t.Parallel()
	fake := runnertest.New(t).
		ExpectArgv([]string{"git", "merge", "--no-ff", "lane"}, runner.Result{}, nil).
		ExpectArgv([]string{"git", "fetch", "--quiet", "origin", "gone"}, runner.Result{ExitCode: 128, Stderr: "fatal: couldn't find remote ref gone\n"}, errors.New("exit status 128"))
	git := batchGit{run: fake, dir: "/repo"}
	if _, err := git.mutate(context.Background(), "merge", "--no-ff", "lane"); err != nil {
		t.Fatalf("merge: %v", err)
	}
	result, err := git.mutate(context.Background(), "fetch", "--quiet", "origin", "gone")
	if err == nil || !strings.Contains(err.Error(), "couldn't find remote ref") || !strings.Contains(result.Stderr, "couldn't find remote ref") {
		t.Fatalf("fetch = %+v, %v, want the stderr diagnostic", result, err)
	}
	for _, call := range fake.Calls() {
		if !call.Opts.DiscardStdout || call.Opts.CaptureCombined {
			t.Fatalf("%q: DiscardStdout=%v CaptureCombined=%v, want stdout discarded", call.Argv(), call.Opts.DiscardStdout, call.Opts.CaptureCombined)
		}
	}
}

// A merge stopped before it answered is an error, never a conflict: the
// unmerged paths it may have left are not read as its verdict.
func TestBatchMergeStoppedBeforeItAnsweredIsNeverAConflict(t *testing.T) {
	t.Parallel()
	stopped := fmt.Errorf("%w: %w", errors.New("exit status 1"), context.DeadlineExceeded)
	isMerge := func(call runnertest.Call) bool { return len(call.Args) > 0 && slices.Contains(call.Args, "merge") }
	t.Run("lane merge", func(t *testing.T) {
		t.Parallel()
		fake := runnertest.New(t).Expect(isMerge, runner.Result{ExitCode: 1}, stopped)
		lane := &LaneMerge{Branch: "lane", SHA: strings.Repeat("a", 40)}
		conflicts, err := IntegrationOptions{Integration: "integration"}.mergeLane(context.Background(), batchGit{run: fake, dir: "/repo"}, lane, ReviewerIdentity{})
		if conflicts != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("mergeLane = %v, %v, want the stopped merge's error", conflicts, err)
		}
	})
	t.Run("refresh merge", func(t *testing.T) {
		t.Parallel()
		tip := strings.Repeat("c", 40)
		fake := runnertest.New(t).
			Expect(func(call runnertest.Call) bool { return slices.Contains(call.Args, "fetch") }, runner.Result{}, nil).
			Expect(func(call runnertest.Call) bool { return slices.Contains(call.Args, "merge-base") }, runner.Result{ExitCode: 1}, errors.New("exit status 1")).
			Expect(func(call runnertest.Call) bool { return slices.Contains(call.Args, "rev-parse") }, runner.Result{Stdout: tip + "\n"}, nil).
			Expect(isMerge, runner.Result{ExitCode: 1}, stopped)
		options := IntegrationOptions{Integration: "integration", To: "main", operator: func() ReviewerIdentity { return ReviewerIdentity{} }}
		_, _, finding, err := options.refreshFromTarget(context.Background(), batchGit{run: fake, dir: "/repo"})
		if finding != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("refreshFromTarget = finding %v, %v, want the stopped merge's error", finding != nil, err)
		}
	})
}

// A pin's fetch that failed for any reason but a missing remote ref -- or
// that said so only after it was stopped -- is an error, never a refusal
// that origin has no such branch.
func TestVerifyPinsReadsAMissingBranchOnlyFromADefinitiveFetch(t *testing.T) {
	t.Parallel()
	fetch := []string{"git", "fetch", "--quiet", "origin", "+refs/heads/lane:refs/remotes/origin/lane"}
	missing := "fatal: couldn't find remote ref refs/heads/lane\n"
	for name, outcome := range map[string]struct {
		result runner.Result
		err    error
	}{
		"other failure": {runner.Result{ExitCode: 128, Stderr: "fatal: unable to access origin\n"}, errors.New("exit status 128")},
		"stopped fetch": {runner.Result{ExitCode: 128, Stderr: missing}, fmt.Errorf("%w: %w", errors.New("exit status 128"), context.Canceled)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := runnertest.New(t).ExpectArgv(fetch, outcome.result, outcome.err)
			options := IntegrationOptions{operator: func() ReviewerIdentity { return ReviewerIdentity{} }}
			lanes, issues, err := options.verifyPins(context.Background(), batchGit{run: fake, dir: "/repo"}, []LanePin{{Branch: "lane", SHA: strings.Repeat("a", 40)}})
			if err == nil || lanes != nil || issues != nil || !strings.Contains(err.Error(), "fetch origin lane") {
				t.Fatalf("verifyPins = %v, %v, %v, want the fetch error", lanes, issues, err)
			}
		})
	}
}

// A pin's rev-parse that never answered -- git exited 0 with its stdout cut,
// or was stopped -- is an infrastructure error, never "not a unique commit".
// Only a definitive exit 1 is that refusal.
func TestVerifyPinsReadsANonCommitOnlyFromADefinitiveRevParse(t *testing.T) {
	t.Parallel()
	pin := strings.Repeat("a", 40)
	fetch := []string{"git", "fetch", "--quiet", "origin", "+refs/heads/lane:refs/remotes/origin/lane"}
	revParse := []string{"git", "rev-parse", "--verify", "--quiet", pin + "^{commit}"}
	for name, outcome := range map[string]struct {
		result  runner.Result
		err     error
		refused bool
	}{
		"cut answer":     {runner.Result{Stdout: pin + "\n"}, runner.ErrOutputIncomplete, false},
		"stopped exit 1": {runner.Result{ExitCode: 1}, fmt.Errorf("%w: %w", errors.New("exit status 1"), context.DeadlineExceeded), false},
		"broken git":     {runner.Result{ExitCode: 128}, errors.New("exit status 128"), false},
		"definitive no":  {runner.Result{ExitCode: 1}, errors.New("exit status 1"), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := runnertest.New(t).ExpectArgv(fetch, runner.Result{}, nil).ExpectArgv(revParse, outcome.result, outcome.err)
			options := IntegrationOptions{operator: func() ReviewerIdentity { return ReviewerIdentity{} }}
			lanes, issues, err := options.verifyPins(context.Background(), batchGit{run: fake, dir: "/repo"}, []LanePin{{Branch: "lane", SHA: pin}})
			if outcome.refused {
				if err != nil || len(issues) != 1 || issues[0].Code != BatchRefusalSourceNotOnBranch {
					t.Fatalf("verifyPins = %v, %v, %v, want the not-a-commit refusal", lanes, issues, err)
				}
				return
			}
			if err == nil || lanes != nil || issues != nil || !strings.Contains(err.Error(), "resolve pin") {
				t.Fatalf("verifyPins = %v, %v, %v, want the rev-parse error", lanes, issues, err)
			}
		})
	}
}

// The pre-push gate reads the remote tip only from a line for exactly the
// pushed ref; anything else is an error, never a guessed previous tip.
func TestPrePushGateRefusesAnLsRemoteLineForAnotherRef(t *testing.T) {
	t.Parallel()
	fake := runnertest.New(t).ExpectArgv([]string{"git", "ls-remote", "--heads", "origin", "refs/heads/main"},
		runner.Result{Stdout: strings.Repeat("b", 40) + "\trefs/heads/main-old\n"}, nil)
	gate, err := runWorktreeMergePrePushGateWithRunner(context.Background(), fake, "/repo", strings.Repeat("a", 40), "refs/heads/main", 0, 0, nil)
	if gate != nil || err == nil || !strings.Contains(err.Error(), "unexpected ls-remote line") {
		t.Fatalf("gate = %+v, %v, want the unexpected line refused", gate, err)
	}
}

// The second lookup of a comparison failing is an error too.
func TestSameObjectAtPathRefusesWhenOnlyTheTargetLookupIsInterrupted(t *testing.T) {
	t.Parallel()
	blob := strings.Repeat("b", 40)
	fake := runnertest.New(t).
		Expect(func(call runnertest.Call) bool { return slices.Contains(call.Args, "source") }, runner.Result{Stdout: "100644 blob " + blob + "\tgo.mod\x00"}, nil).
		Expect(func(call runnertest.Call) bool { return slices.Contains(call.Args, "target") }, runner.Result{}, runner.ErrOutputIncomplete)
	if equal, err := sameObjectAtPath(context.Background(), fake, "/repo", "source", "target", "go.mod"); equal || !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("sameObjectAtPath = %v, %v, want the target lookup's error", equal, err)
	}
}

// TestWithConflictingMergePathsNamesOnlyADefinitiveConflict: git prints a
// merge's CONFLICT lines on stdout, which the status-only merge discards, so
// a definitive failure names the unmerged paths read back from the index
// (byte-exact, NUL-split). A failure that answered nothing is returned
// untouched with nothing read, and an index read that fails or finds
// nothing adds nothing.
func TestWithConflictingMergePathsNamesOnlyADefinitiveConflict(t *testing.T) {
	t.Parallel()
	diff := []string{"git", "diff", "--name-only", "-z", "--diff-filter=U"}
	merge := errors.New("git merge: exit status 1")
	if err := withConflictingMergePaths(context.Background(), runnertest.New(t), "/wt", nil); err != nil {
		t.Fatalf("no failure = %v", err)
	}
	cut := unansweredError{fmt.Errorf("git merge: %w", runner.ErrOutputIncomplete)}
	if err := withConflictingMergePaths(context.Background(), runnertest.New(t), "/wt", cut); !errors.Is(err, cut) || err.Error() != cut.Error() {
		t.Fatalf("unanswered merge = %v, want it untouched", err)
	}
	for _, tc := range []struct {
		name   string
		result runner.Result
		err    error
		want   string
	}{
		{"conflict", runner.Result{Stdout: "a.go\x00 b c.go \x00"}, nil, merge.Error() + "; conflicting paths: a.go,  b c.go "},
		{"no unmerged paths", runner.Result{}, nil, merge.Error()},
		{"index unreadable", runner.Result{ExitCode: 128}, errors.New("exit status 128"), merge.Error()},
	} {
		fake := runnertest.New(t).ExpectArgv(diff, tc.result, tc.err)
		err := withConflictingMergePaths(context.Background(), fake, "/wt", merge)
		if !errors.Is(err, merge) || err.Error() != tc.want || fake.CallCount() != 1 {
			t.Fatalf("%s = %v (calls %d), want %q", tc.name, err, fake.CallCount(), tc.want)
		}
	}
}

// TestHoldUnresolvedWorktreeMergeReceiptNeverPersistsAConflict: an unknown
// outcome keeps the resumable status the receipt had and names the failure;
// a receipt that was already a conflict is not written at all; a failed
// write is reported alongside the outcome.
func TestHoldUnresolvedWorktreeMergeReceiptNeverPersistsAConflict(t *testing.T) {
	t.Parallel()
	failure := errors.New("push left its outcome unknown")
	var saved []WorktreeMergeReceipt
	save := func(receipt WorktreeMergeReceipt) error { saved = append(saved, receipt); return nil }
	held, err := holdUnresolvedWorktreeMergeReceipt(WorktreeMergeReceipt{Status: WorktreeMergePrepared}, failure, save)
	if !errors.Is(err, failure) || held.Status != WorktreeMergePrepared || len(saved) != 1 || saved[0].Status != WorktreeMergePrepared || saved[0].Failure != failure.Error() {
		t.Fatalf("held = %s err %v saved %d", held.Status, err, len(saved))
	}
	if _, err := holdUnresolvedWorktreeMergeReceipt(WorktreeMergeReceipt{Status: WorktreeMergeConflict, Failure: "earlier"}, failure, save); !errors.Is(err, failure) || len(saved) != 1 {
		t.Fatalf("conflict receipt: err %v, saved %d times, want no write", err, len(saved))
	}
	broken := errors.New("disk full")
	if _, err := holdUnresolvedWorktreeMergeReceipt(WorktreeMergeReceipt{Status: WorktreeMergePreparing}, failure, func(WorktreeMergeReceipt) error { return broken }); !errors.Is(err, failure) || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("failed write = %v", err)
	}
}
