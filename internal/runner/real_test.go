package runner_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// TestRunnerHelperProcess is the child half of every real_test.go case
// below: it is inert unless WB_RUNNER_HELPER is set, so an ordinary suite
// run treats it as a passing no-op, exactly like internal/process's own
// TestProcessHelper. WB_RUNNER_SLEEP keeps it alive long enough for a
// parent test to signal it before it would otherwise exit on its own.
func TestRunnerHelperProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("WB_RUNNER_HELPER") != "1" {
		return
	}
	if _, err := fmt.Fprint(os.Stdout, os.Getenv("WB_RUNNER_STDOUT")); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	if _, err := fmt.Fprint(os.Stderr, os.Getenv("WB_RUNNER_STDERR")); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	if os.Getenv("WB_RUNNER_SLEEP") == "1" {
		time.Sleep(10 * time.Second)
	}
	code, _ := strconv.Atoi(os.Getenv("WB_RUNNER_EXIT"))
	os.Exit(code)
}

// helperArgs is the argv real_test.go's cases pass to re-run this test
// binary as TestRunnerHelperProcess.
func helperArgs() []string {
	return []string{"-test.run=^TestRunnerHelperProcess$"}
}

// assertStrictUnitTierPolicy verifies the real-process boundary in both test
// tiers. The e2e tier deliberately permits a real helper subprocess even
// when the strict-unit environment variable is set.
func assertStrictUnitTierPolicy(t *testing.T, call func() error) {
	t.Helper()
	t.Setenv("WB_RUNNER_STRICT_UNIT_TIER", "1")
	t.Setenv("WB_RUNNER_ALLOW_REAL_PROCESS", "0")
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "0")
	err := call()
	if strictUnitTierBlocksRealProcess {
		if err != runner.ErrRealProcessBlocked {
			t.Fatalf("real-process call error = %v, want runner.ErrRealProcessBlocked in the unit tier", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("real-process helper failed in the e2e tier: %v", err)
	}
}

func TestRealRunCapturesStdoutStderrAndExitStatus(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_STDOUT", "hello-stdout")
	t.Setenv("WB_RUNNER_STDERR", "hello-stderr")
	t.Setenv("WB_RUNNER_EXIT", "0")

	result, err := runner.New().Run(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Stdout != "hello-stdout" || result.Stderr != "hello-stderr" || result.ExitCode != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestRealRunReportsNonZeroExitStatus(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "7")

	result, err := runner.New().Run(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
	if err == nil {
		t.Fatal("want an error for a non-zero exit")
	}
	if result.ExitCode != 7 {
		t.Fatalf("ExitCode = %d, want 7", result.ExitCode)
	}
}

func TestRealRunReportsAStartFailureWithZeroExitCode(t *testing.T) {
	runnertest.AllowRealProcess(t)
	result, err := runner.New().Run(context.Background(), t.TempDir(), "wb-runner-does-not-exist-anywhere")
	if err == nil {
		t.Fatal("want an error for a program that does not exist")
	}
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0 for a start failure (never reached a process exit)", result.ExitCode)
	}
}

// A context that ended before Cmd.Start ran nothing: the failure carries the
// context's error but is NotStarted, never Indeterminate. One that ends after
// the start stopped a running child: that outcome is Indeterminate.
//
//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunTellsACancelledStartFromACancelledRun(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "0")
	t.Setenv("WB_RUNNER_SLEEP", "1")
	before, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := runner.New().Run(before, t.TempDir(), os.Args[0], helperArgs()...)
	if err == nil || !errors.Is(err, context.Canceled) || !runner.NotStarted(err) || runner.Indeterminate(err) {
		t.Fatalf("cancelled before start = %v (not started %v, indeterminate %v), want a definite start failure", err, runner.NotStarted(err), runner.Indeterminate(err))
	}
	after, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stop()
	_, err = runner.New().Run(after, t.TempDir(), os.Args[0], helperArgs()...)
	if err == nil || runner.NotStarted(err) || !runner.Indeterminate(err) {
		t.Fatalf("cancelled after start = %v (not started %v, indeterminate %v), want an indeterminate outcome", err, runner.NotStarted(err), runner.Indeterminate(err))
	}
}

// TestRunnerHelperProcessLeavesAGrandchildHoldingItsStdio is the child half
// of TestRealRunReportsIncompleteOutputWhenOnlyAGrandchildKeepsThePipeOpen and its
// non-zero-exit sibling below: it starts a grandchild that inherits its own
// stdout/stderr -- the same fds runner.Real's Run captured via a pipe --
// and lets that grandchild sleep well past WaitDelay, then this process
// itself exits immediately with WB_RUNNER_EXIT. This reproduces an ssh
// ControlPersist master (started by `git ls-remote`/`fetch` over ssh) or a
// credential helper that outlives a successful child while still holding
// its inherited stdout/stderr open.
func TestRunnerHelperProcessLeavesAGrandchildHoldingItsStdio(t *testing.T) {
	t.Parallel()
	sleepMS := os.Getenv("WB_RUNNER_GRANDCHILD_SLEEP_MS")
	if sleepMS == "" {
		return
	}
	grandchild := exec.Command(os.Args[0], "-test.run=^TestRunnerHelperProcessSleepsInheritingStdio$") //nolint:gosec // helper-process fixture re-running this same test binary
	grandchild.Env = append(os.Environ(), "WB_RUNNER_SLEEP_MS="+sleepMS)
	grandchild.Stdout = os.Stdout
	grandchild.Stderr = os.Stderr
	if err := grandchild.Start(); err != nil {
		os.Exit(9)
	}
	// Deliberately not waited on: the grandchild outliving this process,
	// while still holding its inherited stdout/stderr open, is exactly the
	// scenario under test.
	code, _ := strconv.Atoi(os.Getenv("WB_RUNNER_EXIT"))
	os.Exit(code)
}

// TestRunnerHelperProcessSleepsInheritingStdio is the grandchild half of the
// same scenario: it holds whatever stdout/stderr fds it inherited open for
// WB_RUNNER_SLEEP_MS -- long enough to outlast WaitDelay -- then exits on
// its own. No parent test ever waits on it; it is bounded by its own sleep
// only, never used as synchronization.
func TestRunnerHelperProcessSleepsInheritingStdio(t *testing.T) {
	t.Parallel()
	ms, err := strconv.Atoi(os.Getenv("WB_RUNNER_SLEEP_MS"))
	if err != nil {
		return
	}
	time.Sleep(time.Duration(ms) * time.Millisecond)
}

// TestRealRunReportsIncompleteOutputWhenOnlyAGrandchildKeepsThePipeOpen
// covers runner/real.go's per-stream wait: internal/process sets WaitDelay
// (250ms) on every non-interactive child (command_unix.go), so when the
// direct child exits 0 but a grandchild it started keeps stdout open past
// that delay, the runner closes the pipe. Stdout is Run's answer, so it
// reports ErrOutputIncomplete (sneat-dev/wb#1127). The assertion on elapsed time proves the call returns
// around WaitDelay rather than blocking for the grandchild's full (much
// longer) sleep.
func TestRealRunReportsIncompleteOutputWhenOnlyAGrandchildKeepsThePipeOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("WaitDelay is only set on darwin/linux (internal/process/command_unix.go); Windows has no forced pipe-close to race")
	}
	runnertest.AllowRealProcess(t)
	// The grandchild's sleep is deliberately much longer than WaitDelay
	// (250ms): the bound below only needs it to still be sleeping when Run
	// returns, with headroom for -race's slower subprocess startup, not to
	// double as a synchronization primitive.
	t.Setenv("WB_RUNNER_GRANDCHILD_SLEEP_MS", "4000")
	t.Setenv("WB_RUNNER_EXIT", "0")

	start := time.Now()
	result, err := runner.New().Run(context.Background(), t.TempDir(), os.Args[0], "-test.run=^TestRunnerHelperProcessLeavesAGrandchildHoldingItsStdio$")
	elapsed := time.Since(start)

	if !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("Run: %v, want ErrOutputIncomplete -- a grandchild held the captured pipe past the wait delay", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Run took %s, want it to return well before the grandchild's 4s sleep (bounded by WaitDelay plus subprocess startup, not the full sleep)", elapsed)
	}
}

// TestRealRunKeepsTheErrorWhenTheChildExitsNonZeroWhileAGrandchildKeepsThePipeOpen
// is TestRealRunReportsIncompleteOutputWhenOnlyAGrandchildKeepsThePipeOpen's
// non-zero-exit sibling: the child's real failure stays an *exec.ExitError
// with its exact status, and the cut stdout is reported alongside it, so a
// caller that accepts some non-zero status as an answer can tell its output
// may be a prefix.
func TestRealRunKeepsTheErrorWhenTheChildExitsNonZeroWhileAGrandchildKeepsThePipeOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("WaitDelay is only set on darwin/linux (internal/process/command_unix.go); Windows has no forced pipe-close to race")
	}
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_GRANDCHILD_SLEEP_MS", "4000")
	t.Setenv("WB_RUNNER_EXIT", "7")

	start := time.Now()
	result, err := runner.New().Run(context.Background(), t.TempDir(), os.Args[0], "-test.run=^TestRunnerHelperProcessLeavesAGrandchildHoldingItsStdio$")
	elapsed := time.Since(start)

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("Run: %v, want the child's *exec.ExitError with exit status 7", err)
	}
	if !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("Run: %v, want ErrOutputIncomplete too -- the grandchild held stdout, so the output may be a prefix", err)
	}
	if result.ExitCode != 7 {
		t.Fatalf("ExitCode = %d, want 7", result.ExitCode)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Run took %s, want it to return well before the grandchild's 4s sleep", elapsed)
	}
}

// TestRunnerHelperProcessEchoesStdin is the child half of
// TestRealRunWithInputWritesToTheChildsStdin: it copies its stdin to
// stdout, so the parent can assert the exact bytes RunWithInput wrote
// reached the child.
func TestRunnerHelperProcessEchoesStdin(t *testing.T) {
	t.Parallel()
	if os.Getenv("WB_RUNNER_ECHO_STDIN") != "1" {
		return
	}
	if _, err := io.Copy(os.Stdout, os.Stdin); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	os.Exit(0)
}

func TestRealRunWithInputWritesToTheChildsStdin(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_ECHO_STDIN", "1")

	result, err := runner.New().RunWithInput(context.Background(), t.TempDir(), []byte("hello-stdin"), os.Args[0], "-test.run=^TestRunnerHelperProcessEchoesStdin$")
	if err != nil {
		t.Fatalf("RunWithInput: %v", err)
	}
	if result.Stdout != "hello-stdin" {
		t.Fatalf("result.Stdout = %q, want the echoed stdin %q", result.Stdout, "hello-stdin")
	}
}

func TestRealRunWithInputReportsNonZeroExitStatus(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "7")

	result, err := runner.New().RunWithInput(context.Background(), t.TempDir(), nil, os.Args[0], helperArgs()...)
	if err == nil {
		t.Fatal("want an error for a non-zero exit")
	}
	if result.ExitCode != 7 {
		t.Fatalf("ExitCode = %d, want 7", result.ExitCode)
	}
}

func TestRealRunWithInputHonorsStrictUnitTierPolicy(t *testing.T) {
	assertStrictUnitTierPolicy(t, func() error {
		_, err := runner.New().RunWithInput(context.Background(), t.TempDir(), nil, os.Args[0], helperArgs()...)
		return err
	})
}

// TestRunnerHelperProcessEchoesAnEnvironmentVariable is the child half of
// TestRealRunOptsAppliesACustomEnvironment: it prints WB_RUNNER_PROBE, which
// exists in its environment only if RunOpts' Env override actually replaced
// the inherited one (the parent process never sets it).
func TestRunnerHelperProcessEchoesAnEnvironmentVariable(t *testing.T) {
	t.Parallel()
	if os.Getenv("WB_RUNNER_ECHO_ENV") != "1" {
		return
	}
	if _, err := fmt.Fprint(os.Stdout, os.Getenv("WB_RUNNER_PROBE")); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	os.Exit(0)
}

func TestRealRunOptsAppliesACustomEnvironment(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_ECHO_ENV", "1")

	opts := runner.RunOptions{Env: append(os.Environ(), "WB_RUNNER_ECHO_ENV=1", "WB_RUNNER_PROBE=from-runopts")}
	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), opts, os.Args[0], "-test.run=^TestRunnerHelperProcessEchoesAnEnvironmentVariable$")
	if err != nil {
		t.Fatalf("RunOpts: %v", err)
	}
	if result.Stdout != "from-runopts" {
		t.Fatalf("result.Stdout = %q, want the RunOpts-supplied WB_RUNNER_PROBE", result.Stdout)
	}
}

func TestRealRunOptsWithoutEnvInheritsTheParentEnvironmentLikeRun(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_STDOUT", "opts-inherited")
	t.Setenv("WB_RUNNER_EXIT", "0")

	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{}, os.Args[0], helperArgs()...)
	if err != nil {
		t.Fatalf("RunOpts: %v", err)
	}
	if result.Stdout != "opts-inherited" {
		t.Fatalf("result.Stdout = %q, want the parent's inherited WB_RUNNER_STDOUT", result.Stdout)
	}
}

func TestRealRunOptsWritesStdinAndHonorsWaitDelay(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_ECHO_STDIN", "1")

	opts := runner.RunOptions{Stdin: []byte("hello-opts-stdin"), WaitDelay: time.Second}
	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), opts, os.Args[0], "-test.run=^TestRunnerHelperProcessEchoesStdin$")
	if err != nil {
		t.Fatalf("RunOpts: %v", err)
	}
	if result.Stdout != "hello-opts-stdin" {
		t.Fatalf("result.Stdout = %q, want the echoed stdin", result.Stdout)
	}
}

func TestRealRunOptsHonorsStrictUnitTierPolicy(t *testing.T) {
	assertStrictUnitTierPolicy(t, func() error {
		_, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{}, os.Args[0], helperArgs()...)
		return err
	})
}

func TestRealStartAndHandleWaitReportOutputAndExitStatus(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_STDOUT", "started-then-waited")
	t.Setenv("WB_RUNNER_EXIT", "0")

	handle, err := runner.New().Start(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if handle.Pid() == 0 {
		t.Fatal("Pid() = 0, want the started process's real pid")
	}
	result, waitErr := handle.Wait()
	if waitErr != nil {
		t.Fatalf("Wait: %v", waitErr)
	}
	if result.Stdout != "started-then-waited" {
		t.Fatalf("result.Stdout = %q", result.Stdout)
	}
}

func TestRealStartReturnsAnErrorForAProgramThatDoesNotExist(t *testing.T) {
	runnertest.AllowRealProcess(t)
	if _, err := runner.New().Start(context.Background(), t.TempDir(), "wb-runner-does-not-exist-anywhere"); err == nil {
		t.Fatal("want an error for a program that does not exist")
	}
}

func TestRealHandleSignalDeliversToTheProcess(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_SLEEP", "1")

	handle, err := runner.New().Start(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := handle.Signal(os.Kill); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	if _, err := handle.Wait(); err == nil {
		t.Fatal("want a non-nil error after the process was killed")
	}
}

func TestRealDetachStartsAProcessAndReportsItsPid(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "0")

	pid, err := runner.New().Detach(t.TempDir(), os.Args[0], helperArgs()...)
	if err != nil {
		t.Fatalf("Detach: %v", err)
	}
	if pid == 0 {
		t.Fatal("Detach returned pid 0")
	}
}

func TestRealDetachReturnsAnErrorForAProgramThatDoesNotExist(t *testing.T) {
	runnertest.AllowRealProcess(t)
	if _, err := runner.New().Detach(t.TempDir(), "wb-runner-does-not-exist-anywhere"); err == nil {
		t.Fatal("want an error for a program that does not exist")
	}
}

func TestRealInteractiveRunsToCompletion(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "0")

	if err := runner.New().Interactive(context.Background(), t.TempDir(), os.Args[0], helperArgs()...); err != nil {
		t.Fatalf("Interactive: %v", err)
	}
}

func TestRealInteractiveReportsNonZeroExitStatus(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "3")

	if err := runner.New().Interactive(context.Background(), t.TempDir(), os.Args[0], helperArgs()...); err == nil {
		t.Fatal("want an error for a non-zero exit")
	}
}

func TestRealRunHonorsStrictUnitTierPolicy(t *testing.T) {
	assertStrictUnitTierPolicy(t, func() error {
		_, err := runner.New().Run(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
		return err
	})
}

func TestRealStartHonorsStrictUnitTierPolicy(t *testing.T) {
	assertStrictUnitTierPolicy(t, func() error {
		handle, err := runner.New().Start(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
		if err != nil {
			return err
		}
		_, err = handle.Wait()
		return err
	})
}

func TestRealDetachHonorsStrictUnitTierPolicy(t *testing.T) {
	assertStrictUnitTierPolicy(t, func() error {
		_, err := runner.New().Detach(t.TempDir(), os.Args[0], helperArgs()...)
		return err
	})
}

func TestRealInteractiveHonorsStrictUnitTierPolicy(t *testing.T) {
	assertStrictUnitTierPolicy(t, func() error {
		return runner.New().Interactive(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
	})
}

func TestRealHandleSignalAfterWaitReportsAnErrorRatherThanPanicking(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_EXIT", "0")

	handle, err := runner.New().Start(context.Background(), t.TempDir(), os.Args[0], helperArgs()...)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := handle.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if err := handle.Signal(os.Interrupt); err == nil {
		t.Fatal("want an error signalling an already-waited-on process, not a panic or a silent success")
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsStdoutLimitKeepsOnlyWhatFitted(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_STDOUT", strings.Repeat("x", 64))

	over, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{StdoutLimit: 8}, os.Args[0], helperArgs()...)
	if !errors.Is(err, runner.ErrOutputTooLarge) || len(over.Stdout) > 8 {
		t.Fatalf("over the limit = %q, %v, want ErrOutputTooLarge and at most 8 bytes held", over.Stdout, err)
	}
	within, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{StdoutLimit: 64}, os.Args[0], helperArgs()...)
	if err != nil || len(within.Stdout) != 64 {
		t.Fatalf("within the limit = %d bytes, %v, want all 64 and no error", len(within.Stdout), err)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsDiscardStderrKeepsNoStandardError(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_STDOUT", "out")
	t.Setenv("WB_RUNNER_STDERR", "private-path")

	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{DiscardStderr: true}, os.Args[0], helperArgs()...)
	if err != nil || result.Stdout != "out" || result.Stderr != "" {
		t.Fatalf("result = %+v, %v, want stdout kept and no standard error", result, err)
	}
}

// relayFirstLine and relayTail are what TestRunnerHelperProcessRelaysThroughADescendant
// and its descendant print: the child prints the first line itself, the
// descendant prints the tail only after relaySleepMS, long after WaitDelay
// (250ms) has cut the pipe.
const (
	relayFirstLine = "first line from the child\n"
	relayTail      = "tail from the descendant\n"
	relaySleepMS   = "2000"
)

// TestRunnerHelperProcessRelaysThroughADescendant is the child half of the
// relay cases below, reproducing sneat-dev/wb#1127's probe: it prints one
// line, starts a descendant that inherits its stdout and stderr, and exits
// WB_RUNNER_RELAY_EXIT (0 when unset) at once, so the rest of the command's
// output is still to come when the runner sees the child exit.
func TestRunnerHelperProcessRelaysThroughADescendant(t *testing.T) {
	t.Parallel()
	if os.Getenv("WB_RUNNER_RELAY") != "1" {
		return
	}
	if _, err := fmt.Fprint(os.Stdout, relayFirstLine); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	descendant := exec.Command(os.Args[0], "-test.run=^TestRunnerHelperProcessPrintsTheTailLater$") //nolint:gosec // helper-process fixture re-running this same test binary
	descendant.Env = append(os.Environ(), "WB_RUNNER_RELAY=", "WB_RUNNER_RELAY_TAIL_AFTER_MS="+relaySleepMS)
	descendant.Stdout = os.Stdout
	descendant.Stderr = os.Stderr
	if err := descendant.Start(); err != nil {
		os.Exit(9)
	}
	// Deliberately not waited on: the descendant still holding the inherited
	// pipes after this process exits is the scenario under test.
	code, _ := strconv.Atoi(os.Getenv("WB_RUNNER_RELAY_EXIT"))
	os.Exit(code)
}

// TestRunnerHelperProcessPrintsTheTailLater is the descendant half: it
// sleeps, then prints the tail to the stdout it inherited. No parent test
// waits on it; it is bounded by its own sleep only.
func TestRunnerHelperProcessPrintsTheTailLater(t *testing.T) {
	t.Parallel()
	ms, err := strconv.Atoi(os.Getenv("WB_RUNNER_RELAY_TAIL_AFTER_MS"))
	if err != nil {
		return
	}
	time.Sleep(time.Duration(ms) * time.Millisecond)
	_, _ = fmt.Fprint(os.Stdout, relayTail) //nolint:forbidigo // helper-process fixture
}

func relayArgs() []string {
	return []string{"-test.run=^TestRunnerHelperProcessRelaysThroughADescendant$"}
}

// startRelay prepares t for one relay case: it skips on Windows, where no
// WaitDelay cuts the pipe, and lets the helper run.
func startRelay(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("WaitDelay is only set on darwin/linux (internal/process/command_unix.go); Windows has no forced pipe-close to race")
	}
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_RELAY", "1")
}

// assertIncompleteRelay checks one call that read the relayed output: it
// must fail with ErrOutputIncomplete (matching exec.ErrWaitDelay too) and
// return exactly the prefix the child printed itself.
func assertIncompleteRelay(t *testing.T, call, got string, err error) {
	t.Helper()
	if !errors.Is(err, runner.ErrOutputIncomplete) || !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("%s error = %v, want ErrOutputIncomplete wrapping exec.ErrWaitDelay", call, err)
	}
	if got != relayFirstLine {
		t.Fatalf("%s output = %q, want exactly the child's own prefix %q without the descendant's tail", call, got, relayFirstLine)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunReportsIncompleteOutputWhenADescendantRelaysStdout(t *testing.T) {
	startRelay(t)
	result, err := runner.New().Run(context.Background(), t.TempDir(), os.Args[0], relayArgs()...)
	assertIncompleteRelay(t, "Run", result.Stdout, err)
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0: the child itself exited 0", result.ExitCode)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunWithInputReportsIncompleteOutputWhenADescendantRelaysStdout(t *testing.T) {
	startRelay(t)
	result, err := runner.New().RunWithInput(context.Background(), t.TempDir(), []byte("ignored"), os.Args[0], relayArgs()...)
	assertIncompleteRelay(t, "RunWithInput", result.Stdout, err)
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealHandleWaitReportsIncompleteOutputWhenADescendantRelaysStdout(t *testing.T) {
	startRelay(t)
	handle, err := runner.New().Start(context.Background(), t.TempDir(), os.Args[0], relayArgs()...)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	result, err := handle.Wait()
	assertIncompleteRelay(t, "Wait", result.Stdout, err)
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsReportsIncompleteOutputForEveryWayItReadsOutput(t *testing.T) {
	startRelay(t)
	for _, tc := range []struct {
		name   string
		opts   runner.RunOptions
		output func(runner.Result) string
	}{
		{"separate streams", runner.RunOptions{}, func(r runner.Result) string { return r.Stdout }},
		{"combined capture", runner.RunOptions{CaptureCombined: true}, func(r runner.Result) string { return r.CombinedOutput }},
		{"a stdout limit with stderr discarded", runner.RunOptions{StdoutLimit: 1 << 16, DiscardStderr: true}, func(r runner.Result) string { return r.Stdout }},
	} {
		result, err := runner.New().RunOpts(context.Background(), t.TempDir(), tc.opts, os.Args[0], relayArgs()...)
		assertIncompleteRelay(t, "RunOpts with "+tc.name, tc.output(result), err)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsDiscardingStdoutSucceedsWhenADescendantHoldsStderr(t *testing.T) {
	startRelay(t)
	// The relay's descendant inherits stderr as well. With stdout discarded
	// the call has no answer stream, so the cut stderr pipe must not fail it.
	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{DiscardStdout: true}, os.Args[0], relayArgs()...)
	if err != nil {
		t.Fatalf("RunOpts with stdout discarded: %v, want nil -- a held stderr is diagnostics", err)
	}
	if result.Stdout != "" || result.ExitCode != 0 {
		t.Fatalf("result = %+v, want no stdout and exit 0", result)
	}
}

// TestRunnerHelperProcessHoldsOneStream is the child half of the cases
// below that need a descendant holding exactly one of the child's streams:
// an ssh ControlPersist master or a credential helper keeping stderr, or a
// background job keeping stdin. It prints WB_RUNNER_STDOUT and
// WB_RUNNER_STDERR in full, starts a descendant that inherits only the
// stream WB_RUNNER_HOLD names (the others go to the null device), and exits
// WB_RUNNER_EXIT at once without reading stdin.
func TestRunnerHelperProcessHoldsOneStream(t *testing.T) {
	t.Parallel()
	hold := os.Getenv("WB_RUNNER_HOLD")
	if hold == "" {
		return
	}
	if _, err := fmt.Fprint(os.Stdout, os.Getenv("WB_RUNNER_STDOUT")); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	if _, err := fmt.Fprint(os.Stderr, os.Getenv("WB_RUNNER_STDERR")); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	descendant := exec.Command(os.Args[0], "-test.run=^TestRunnerHelperProcessSleepsInheritingStdio$") //nolint:gosec // helper-process fixture re-running this same test binary
	descendant.Env = append(os.Environ(), "WB_RUNNER_HOLD=", "WB_RUNNER_SLEEP_MS=4000")
	switch hold {
	case "stderr":
		descendant.Stderr = os.Stderr
	case "stdin":
		descendant.Stdin = os.Stdin
	case "stdin+stdout":
		descendant.Stdin = os.Stdin
		descendant.Stdout = os.Stdout
	}
	if err := descendant.Start(); err != nil {
		os.Exit(9)
	}
	// Deliberately not waited on: the descendant outliving this process
	// while holding the one stream is the scenario under test.
	code, _ := strconv.Atoi(os.Getenv("WB_RUNNER_EXIT"))
	os.Exit(code)
}

func holdArgs() []string {
	return []string{"-test.run=^TestRunnerHelperProcessHoldsOneStream$"}
}

// startHold prepares t for one held-stream case, like startRelay.
func startHold(t *testing.T, stream, exit string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("WaitDelay is only set on darwin/linux (internal/process/command_unix.go); Windows has no forced pipe-close to race")
	}
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HOLD", stream)
	t.Setenv("WB_RUNNER_EXIT", exit)
	t.Setenv("WB_RUNNER_STDOUT", "complete answer\n")
	t.Setenv("WB_RUNNER_STDERR", "diagnostic\n")
}

// assertPromptly fails t when a call waited for the 4s descendant instead
// of returning around the wait delay.
func assertPromptly(t *testing.T, call string, started time.Time) {
	t.Helper()
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("%s took %s, want it bounded by the wait delay, not the descendant's 4s sleep", call, elapsed)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealCallsSucceedWithCompleteStdoutWhenADescendantHoldsOnlyStderr(t *testing.T) {
	startHold(t, "stderr", "0")
	run := runner.New()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		call func() (runner.Result, error)
	}{
		{"Run", func() (runner.Result, error) { return run.Run(ctx, t.TempDir(), os.Args[0], holdArgs()...) }},
		{"RunWithInput", func() (runner.Result, error) {
			return run.RunWithInput(ctx, t.TempDir(), []byte("input"), os.Args[0], holdArgs()...)
		}},
		{"RunOpts", func() (runner.Result, error) {
			return run.RunOpts(ctx, t.TempDir(), runner.RunOptions{Env: os.Environ()}, os.Args[0], holdArgs()...)
		}},
		{"RunOpts with a stdout limit", func() (runner.Result, error) {
			return run.RunOpts(ctx, t.TempDir(), runner.RunOptions{StdoutLimit: 1 << 10}, os.Args[0], holdArgs()...)
		}},
		{"Start/Wait", func() (runner.Result, error) {
			handle, err := run.Start(ctx, t.TempDir(), os.Args[0], holdArgs()...)
			if err != nil {
				return runner.Result{}, err
			}
			return handle.Wait()
		}},
	} {
		started := time.Now()
		result, err := tc.call()
		if err != nil {
			t.Fatalf("%s: %v, want nil -- stdout reached end of file and only stderr was held", tc.name, err)
		}
		if result.Stdout != "complete answer\n" || result.Stderr != "diagnostic\n" || result.ExitCode != 0 {
			t.Fatalf("%s result = %+v, want the whole stdout, the stderr that arrived, and exit 0", tc.name, result)
		}
		assertPromptly(t, tc.name, started)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsCombinedCaptureReportsAHeldStderrWithTheNonZeroExit(t *testing.T) {
	startHold(t, "stderr", "5")
	started := time.Now()
	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{CaptureCombined: true}, os.Args[0], holdArgs()...)
	assertPromptly(t, "RunOpts", started)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 5 || result.ExitCode != 5 {
		t.Fatalf("RunOpts: %v (ExitCode %d), want the child's *exec.ExitError with exit status 5", err, result.ExitCode)
	}
	if !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("RunOpts: %v, want ErrOutputIncomplete -- one combined pipe cannot tell a held stderr from a held stdout", err)
	}
	if result.CombinedOutput != "complete answer\ndiagnostic\n" {
		t.Fatalf("CombinedOutput = %q, want what the child printed before exiting", result.CombinedOutput)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsReportsUndeliveredStdinApartFromOutput(t *testing.T) {
	startHold(t, "stdin", "0")
	// Far past any pipe buffer: the child never reads it and the descendant
	// keeps the read end open, so the copy into stdin blocks.
	input := []byte(strings.Repeat("x", 4<<20))
	opts := runner.RunOptions{Stdin: input, DiscardStdout: true, DiscardStderr: true}
	started := time.Now()
	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), opts, os.Args[0], holdArgs()...)
	assertPromptly(t, "RunOpts", started)
	if !errors.Is(err, runner.ErrInputIncomplete) {
		t.Fatalf("RunOpts: %v, want ErrInputIncomplete", err)
	}
	if errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("RunOpts: %v, must not report incomplete output -- no output was read", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", result.ExitCode)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsSpendsTheWaitDelayOnceWhenStdinAndStdoutAreBothHeld(t *testing.T) {
	startHold(t, "stdin+stdout", "0")
	const delay = 1200 * time.Millisecond
	opts := runner.RunOptions{Stdin: []byte(strings.Repeat("x", 4<<20)), WaitDelay: delay}
	started := time.Now()
	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), opts, os.Args[0], holdArgs()...)
	elapsed := time.Since(started)
	if !errors.Is(err, runner.ErrInputIncomplete) || !errors.Is(err, runner.ErrOutputIncomplete) {
		t.Fatalf("RunOpts: %v, want both undelivered stdin and a cut stdout reported", err)
	}
	if result.Stdout != "complete answer\n" || result.ExitCode != 0 {
		t.Fatalf("result = %q exit %d, want what arrived and exit 0", result.Stdout, result.ExitCode)
	}
	// One shared deadline: a second drain would take at least 2*delay.
	if elapsed < delay || elapsed >= 2*delay {
		t.Fatalf("RunOpts took %s, want one wait delay of %s spent once", elapsed, delay)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunReportsACutStdoutWithTheExactNonZeroExit(t *testing.T) {
	startRelay(t)
	t.Setenv("WB_RUNNER_RELAY_EXIT", "3")
	result, err := runner.New().Run(context.Background(), t.TempDir(), os.Args[0], relayArgs()...)
	assertIncompleteRelay(t, "Run", result.Stdout, err)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 || result.ExitCode != 3 {
		t.Fatalf("Run: %v (ExitCode %d), want the child's *exec.ExitError with exit status 3", err, result.ExitCode)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsDiscardStdoutKeepsNoStandardOutput(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_STDOUT", "private-output")
	t.Setenv("WB_RUNNER_STDERR", "diagnostic")

	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), runner.RunOptions{DiscardStdout: true}, os.Args[0], helperArgs()...)
	if err != nil || result.Stdout != "" || result.Stderr != "diagnostic" {
		t.Fatalf("result = %+v, %v, want no standard output and stderr kept", result, err)
	}
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunOptsCombinedCaptureIgnoresDiscardStdout(t *testing.T) {
	runnertest.AllowRealProcess(t)
	t.Setenv("WB_RUNNER_HELPER", "1")
	t.Setenv("WB_RUNNER_STDOUT", "combined-out")

	opts := runner.RunOptions{CaptureCombined: true, DiscardStdout: true, DiscardStderr: true}
	result, err := runner.New().RunOpts(context.Background(), t.TempDir(), opts, os.Args[0], helperArgs()...)
	if err != nil || result.CombinedOutput != "combined-out" {
		t.Fatalf("result = %+v, %v, want stdout kept in CombinedOutput: combined capture overrides the discards", result, err)
	}
}

// TestRunnerHelperProcessTrapsTerm is the child half of the cancellation
// cases: like a git wrapper that traps SIGTERM, it answers the runner's stop
// signal by exiting with WB_RUNNER_TRAP_EXIT instead of dying from it.
func TestRunnerHelperProcessTrapsTerm(t *testing.T) {
	t.Parallel()
	code := os.Getenv("WB_RUNNER_TRAP_EXIT")
	if code == "" {
		return
	}
	terms := make(chan os.Signal, 1)
	signal.Notify(terms, syscall.SIGTERM)
	if _, err := fmt.Fprint(os.Stdout, "answer before the stop\n"); err != nil { //nolint:forbidigo // helper-process fixture
		os.Exit(9)
	}
	// Only now is SIGTERM trapped: the parent stops the helper after this.
	if err := os.WriteFile(os.Getenv("WB_RUNNER_TRAP_READY"), nil, 0o600); err != nil {
		os.Exit(9)
	}
	select {
	case <-terms:
	case <-time.After(10 * time.Second):
	}
	exit, _ := strconv.Atoi(code)
	os.Exit(exit)
}

//nolint:paralleltest // AllowRealProcess and the helper-process variables are t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestRealRunReportsTheContextWhenTheChildExitsAfterBeingStopped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the runner stops a child with SIGTERM only on darwin/linux")
	}
	runnertest.AllowRealProcess(t)
	for _, exit := range []int{0, 1} {
		ready := filepath.Join(t.TempDir(), "ready")
		t.Setenv("WB_RUNNER_TRAP_EXIT", strconv.Itoa(exit))
		t.Setenv("WB_RUNNER_TRAP_READY", ready)
		// A race-instrumented helper otherwise sleeps a second at exit, past
		// the stop's grace, and is killed before its exit status is seen.
		t.Setenv("GORACE", "atexit_sleep_ms=0")
		// Stop the helper once it has trapped SIGTERM, however slowly it
		// starts (a race-instrumented test binary starts slowly).
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			for ctx.Err() == nil {
				if _, err := os.Stat(ready); err == nil {
					cancel()
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		result, err := runner.New().Run(ctx, t.TempDir(), os.Args[0], "-test.run=^TestRunnerHelperProcessTrapsTerm$")
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("exit %d after the stop: %v, want the cancellation reported -- this exit answers nothing", exit, err)
		}
		var exitErr *exec.ExitError
		if (exit != 0) != errors.As(err, &exitErr) || result.ExitCode != exit {
			t.Fatalf("exit %d after the stop: %v (ExitCode %d), want the exit status kept alongside the deadline", exit, err, result.ExitCode)
		}
	}
}
