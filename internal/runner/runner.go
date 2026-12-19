// Package runner is spec/plans/coverage-to-100/README.md task-8's command
// runner: the one seam every caller uses to start an external program,
// built on internal/process rather than beside it
// (rule:reuse-existing-sneat-code). Production code depends on the Runner
// interface, never on os/exec directly, so a unit test substitutes
// runnertest's scriptable fake instead of starting a real process.
//
// Runner has four operations, exactly as the plan defines them, plus two
// gaps the plan's own text names and invites filling when a real site needs
// them (see task-8's "If the runner cannot express something a site needs"
// note): RunWithInput and RunOpts.
//
//   - Run captures stdout, stderr and the exit status -- most git and gh
//     calls.
//   - RunWithInput is Run with the child's stdin supplied by the caller,
//     for the rare site that must pass a request body a remote or local
//     child reads from stdin instead of argv (added for remotessh's SSH
//     boundary).
//   - RunOpts is Run with a RunOptions value -- a per-call environment
//     and/or a WaitDelay -- for the several sites that build a filtered or
//     augmented child environment (internal/console.Env()/CommandEnv(), a
//     GOWORK=off override, an extra credential) or that must bound how
//     long a child's inherited pipes are allowed to stay open after the
//     child itself has exited (os/exec.Cmd.WaitDelay). RunOptions carries
//     an optional Stdin too, so a caller needing both input and a custom
//     environment does not have to choose between RunWithInput and RunOpts.
//   - Start returns a Handle with Wait and Signal, for a long-running child
//     wb supervises.
//   - Detach starts a process that outlives wb -- daemon launch,
//     browser.go, lifecycle hooks.
//   - Interactive passes stdio through -- `wb run -- …`, tmux, agent
//     harnesses.
//
// Every captured answer is complete or reported as incomplete. The runner
// owns each output pipe it reads and tracks end of file per stream. On darwin
// and linux internal/process gives each child a WaitDelay; a pipe a
// descendant still holds that long after the child exited is closed. When
// that cut the caller's answer -- stdout, or the capture as a whole with
// CaptureCombined -- the call returns what was read with
// [ErrOutputIncomplete], never as a success: a command that relays its
// output through a descendant would otherwise hand the caller an empty or
// truncated stdout with a nil error (sneat-dev/wb#1127). Standard error
// captured on its own is diagnostics: an ssh ControlPersist master, a
// credential helper or a hook's background job that keeps only stderr open
// never fails the call. A discarded stream has no pipe at all, so an
// exit-status-only call (DiscardStdout) can never fail on lingering output.
// The runner writes stdin itself too, so os/exec starts no goroutine and the
// wait delay is one deadline for stdin and every output pipe together.
//
// An exit observed after the call's context ended answers nothing: the
// runner may have stopped the child, and a child that traps SIGTERM can exit
// with any status. The context's error is then joined to whatever the call
// reports, so a caller reading an exit status such as 1 as "no" sees the
// cancellation instead.
//
// The real implementation ([Real]) carries task-24's runtime guard: when
// WB_RUNNER_STRICT_UNIT_TIER=1, it refuses to start a process while
// testing.Testing() is true, unless the binary is built with the e2e tag,
// the calling test named itself on
// runnertest's allow/pending list by calling AllowRealProcess, or the
// process is the Go helper-process re-exec of the test binary itself. See
// guard.go.
package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// Indeterminate reports whether err leaves a call's outcome unknown: output
// cut by the wait delay, stdin left undelivered, or an exit observed after
// the call's context ended -- possibly because the runner stopped the child.
// Such a call answered nothing: its exit status is no "no", its output is no
// evidence of absence or equality, and a mutation it ran may have happened.
//
// A call whose process never started (see NotStarted) is never
// indeterminate, even when what stopped the start was its context: it ran
// nothing, so its failure is a definite answer.
func Indeterminate(err error) bool {
	if NotStarted(err) {
		return false
	}
	return errors.Is(err, ErrOutputIncomplete) || errors.Is(err, ErrInputIncomplete) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// notStartedError marks a failure that happened before the child existed:
// the executable missing, a pipe that could not be made, or a context that
// had already ended when Cmd.Start was called. Its message and unwrapping are
// the cause's own.
type notStartedError struct{ error }

func (e notStartedError) Unwrap() error { return e.error }

// NotStarted reports whether err, from Run, RunWithInput, RunOpts or Start,
// failed before any process was started.
func NotStarted(err error) bool {
	var marked notStartedError
	return errors.As(err, &marked)
}

// ErrOutputTooLarge is what RunOpts returns when a child's standard output
// passed RunOptions.StdoutLimit.
var ErrOutputTooLarge = errors.New("runner: child output passed its limit")

// ErrOutputIncomplete is what Run, RunWithInput, RunOpts and Handle.Wait
// add to their result when a descendant still held the stream that is the
// caller's answer (stdout, or a combined capture) when the wait delay
// elapsed, so the pipe was cut and the captured output may be only a prefix
// of what the command meant to print. The partial Result is returned with
// it. After a zero exit it is the whole error; after a non-zero exit it is
// joined to the *exec.ExitError, which errors.As still finds. It wraps
// exec.ErrWaitDelay, so errors.Is matches either.
var ErrOutputIncomplete = fmt.Errorf("runner: output incomplete: a descendant held the output pipe past the wait delay: %w", exec.ErrWaitDelay)

// ErrInputIncomplete is what a call with stdin adds to its result when the
// child exited before its input was delivered while a descendant still held
// stdin open, unread, past the wait delay. The child decided its exit status
// without the whole input. A child that exits without reading, closing
// stdin, is not reported: it chose not to read. Like ErrOutputIncomplete it
// is joined to a non-zero exit, and it wraps exec.ErrWaitDelay.
var ErrInputIncomplete = fmt.Errorf("runner: input incomplete: the child exited before its stdin was delivered: %w", exec.ErrWaitDelay)

// Result is one Run or Start/Wait call's captured output.
type Result struct {
	Stdout string
	Stderr string
	// CombinedOutput is populated only when RunOptions.CaptureCombined is set.
	CombinedOutput string
	ExitCode       int
}

// RunOptions customizes a RunOpts call beyond dir/argv.
type RunOptions struct {
	// CaptureCombined sends stdout and stderr to one pipe and preserves their
	// observed order, as exec.Cmd.CombinedOutput does. When set, the capture
	// is returned in Result.CombinedOutput instead of Stdout and Stderr.
	// Sharing one pipe, the two streams cannot be told apart, so a descendant
	// holding only stderr open makes the whole capture incomplete: a caller
	// that parses stdout captures the streams separately instead.
	CaptureCombined bool
	// Env overrides the child's environment. Nil inherits the calling
	// process's own environment, matching os/exec.Cmd's own default when
	// Env is left nil. RunWithInput does the same; Real.Run supplies
	// console.Env() instead.
	Env []string
	// Stdin is written to the child's stdin before its output is read, like
	// RunWithInput's input. Nil/empty gives the child no stdin (the same as
	// Run).
	Stdin []byte
	// WaitDelay bounds how long RunOpts waits for the child's I/O pipes to
	// drain after the process itself has exited (os/exec.Cmd.WaitDelay).
	// Zero uses the underlying implementation's own default -- Real inherits
	// internal/process's, not zero/unbounded -- so a caller that genuinely
	// needs a specific bound (a package-manager launcher that hands off to a
	// grandchild and exits early) sets one explicitly rather than relying on
	// whatever internal/process happens to default to today. When the delay
	// cuts the stream that is the caller's answer, the call returns
	// ErrOutputIncomplete.
	WaitDelay time.Duration
	// StdoutLimit, when positive, caps the standard output RunOpts buffers:
	// the first write that would pass it is refused, nothing beyond the cap
	// is ever held, the child is stopped by its closed pipe or by ctx, and
	// RunOpts returns ErrOutputTooLarge with Result.Stdout holding only what
	// fitted. It does not apply with CaptureCombined.
	StdoutLimit int
	// DiscardStderr sends the child's standard error to the null device
	// instead of buffering it: Result.Stderr stays empty. For a caller that
	// runs a child it does not trust and must neither hold nor surface what
	// that child prints there.
	DiscardStderr bool
	// DiscardStdout sends the child's standard output to the null device
	// instead of buffering it: Result.Stdout stays empty and StdoutLimit does
	// not apply. It does not apply with CaptureCombined. The call then has
	// no answer stream a descendant could hold open, so lingering output can
	// never make it fail: for a caller that needs the exit status alone,
	// keeping stderr for a failure's diagnostic.
	DiscardStdout bool
}

// Handle is a process started by Start: callers wait for it or signal it
// without depending on os/exec directly.
type Handle interface {
	// Wait blocks until the process exits and returns its captured output.
	Wait() (Result, error)
	// Signal delivers signal to the process. Once the process has already
	// been waited on, it reports an error (never a panic) rather than
	// signalling an unrelated, possibly-reused pid.
	Signal(signal os.Signal) error
	// Pid reports the started process's process id.
	Pid() int
}

// Runner is task-8's command-runner port.
type Runner interface {
	// Run starts name with args in dir, waits for it to exit, and returns
	// its captured stdout, stderr and exit status.
	Run(ctx context.Context, dir, name string, args ...string) (Result, error)
	// RunWithInput is Run with input written to the child's stdin before its
	// output is read. See the package doc's note on why this exists
	// alongside Run rather than folding input into it.
	RunWithInput(ctx context.Context, dir string, input []byte, name string, args ...string) (Result, error)
	// RunOpts is Run with a RunOptions value: a per-call environment,
	// stdin, and/or WaitDelay. See the package doc's note on RunOpts.
	RunOpts(ctx context.Context, dir string, opts RunOptions, name string, args ...string) (Result, error)
	// Start begins name with args in dir and returns a Handle without
	// waiting for it to exit.
	Start(ctx context.Context, dir, name string, args ...string) (Handle, error)
	// Detach starts name with args in dir as a process that outlives the
	// caller, and reports its process id.
	Detach(dir, name string, args ...string) (pid int, err error)
	// Interactive starts name with args in dir with stdio passed through to
	// the caller's own, and waits for it to exit.
	Interactive(ctx context.Context, dir, name string, args ...string) error
}
