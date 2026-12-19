package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/runner"
)

// runCommand is this package's retrying, timeout-bounded external-command
// call: most of internal/orchestrate's git and gh invocations -- across
// engine.go, pr_create.go, worktree_merge.go and every neighbouring file --
// go through it. It runs run.RunOpts (spec/plans/coverage-to-100 task-17's
// migration of this package's own exec site) rather than exec.CommandContext
// directly, so every caller's git/gh traffic goes through task-24's runtime
// guard once run is production's runner.New() -- a unit test that reaches a
// migrated call site substitutes a runnertest.Fake instead (via each
// entry point's resolveRunner() accessor), or names itself on
// runnertest.AllowRealProcess when it deliberately exercises real git or a
// fake gh on PATH.
//
// It calls RunOpts with an explicit console.Env(), rather than plain Run,
// because the exec.CommandContext call this replaced always set
// command.Env = console.Env() itself (the non-interactive settings
// -- nonInteractiveChildEnv, GIT_SSH_COMMAND -- every direct git/gh exec
// site in this repository sets by hand): Run's own default is an
// unmodified inherited environment (matching os/exec.Cmd's own default
// when Env is nil), which is the right default for a generic runner but
// not byte-identical to what this specific call site did before migrating
// (coverage-to-100 rule 1).
//
// It captures stdout apart from stderr and returns stdout alone: the answer
// a caller parses. Stderr is diagnostics -- an ssh ControlPersist master, a
// credential helper or a hook's background job may keep it open past the
// wait delay -- so it never fails a call and never reaches the answer; a
// failure's error carries both streams.
//
// An attempt runs again only after a definitive failure: a non-zero exit,
// observed while the attempt's context was live, with every stream complete.
// Nothing else is replayed. A command that exited 0 ran -- a push landed, a
// commit was written, a pull request was opened -- even when its output was
// cut or its deadline passed while a descendant held a pipe; one whose
// output was cut, whose stdin was not delivered, or that was stopped by its
// deadline or cancellation has an unknown outcome. Replaying either would at
// best report a different outcome, so the call returns its error instead
// (sneat-dev/wb#1127).
func runCommand(ctx context.Context, run runner.Runner, timeout time.Duration, retry int, dir, name string, args ...string) (string, int, error) {
	return runCommandOpts(ctx, run, runner.RunOptions{Env: console.Env()}, timeout, retry, dir, name, args...)
}

// runCommandStatus is runCommand for a command answered by its exit status
// alone: a mutation such as a push, commit or fetch, or a probe whose output
// nobody reads. Stdout is discarded, so nothing a descendant holds open --
// a pre-push hook's background job is handed git push's own stdout -- can
// report a command that succeeded as failed; stderr stays in a failure's
// error.
func runCommandStatus(ctx context.Context, run runner.Runner, timeout time.Duration, retry int, dir, name string, args ...string) (int, error) {
	_, attempts, err := runCommandOpts(ctx, run, runner.RunOptions{Env: console.Env(), DiscardStdout: true}, timeout, retry, dir, name, args...)
	return attempts, err
}

func runCommandOpts(ctx context.Context, run runner.Runner, opts runner.RunOptions, timeout time.Duration, retry int, dir, name string, args ...string) (string, int, error) {
	attempts := 0
	for {
		attempts++
		attemptCtx := ctx
		cancel := func() {}
		if timeout > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, timeout)
		}
		result, err := run.RunOpts(attemptCtx, dir, opts, name, args...)
		timedOut := attemptCtx.Err() == context.DeadlineExceeded
		cancel()
		if err == nil {
			// The child exited 0 under a live context; a deadline that passed
			// only while a descendant held stderr does not undo that.
			return result.Stdout, attempts, nil
		}
		if attempts <= retry && definitiveFailure(err, result) {
			continue
		}
		if timedOut {
			err = fmt.Errorf("timed out after %s: %w", timeout, err)
		}
		err = fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(result.Stdout+result.Stderr))
		if runner.Indeterminate(err) || result.ExitCode < 0 {
			err = unansweredError{err}
		}
		return result.Stdout, attempts, err
	}
}

// unansweredError marks a failed call whose outcome is unknown: output cut,
// stdin not delivered, stopped by its deadline or cancellation, or killed by
// a signal or other abnormal termination. A mutation it ran may have
// happened, so a caller never classifies it as a refusal or conflict. A
// command that never started ran nothing, so its failure is not marked. Its
// message is the wrapped error's.
type unansweredError struct{ error }

func (e unansweredError) Unwrap() error { return e.error }

// unanswered reports whether err, from runCommand, runCommandStatus or
// runCommandOpts, left the call's outcome unknown.
func unanswered(err error) bool {
	var marked unansweredError
	return errors.As(err, &marked)
}

// definitiveFailure reports whether a failed call is known not to have done
// what it was asked: it exited with a positive status of its own, every
// stream it read was complete, and its context was live when it exited.
// Only such a failure is retried or read as an exit-status answer. A child
// killed by a signal (exit code -1) may have finished its work first -- a
// push that landed before its wrapper died -- so that is never definitive.
func definitiveFailure(err error, result runner.Result) bool {
	return result.ExitCode > 0 && !runner.Indeterminate(err)
}

// runStatus runs a command answered by its exit status alone and reports
// that status. Stdout is discarded, so nothing a descendant holds open can
// make the answer incomplete; stderr is kept for the error. The status is
// reported only when it is an answer: a definitive non-zero exit. Anything
// else -- a start failure, or an exit after the context ended -- reports
// -1 with its error, so a caller testing for a specific exit status (1 for
// "no") never reads a cancelled probe as "no".
func runStatus(ctx context.Context, run runner.Runner, dir, name string, args ...string) (int, error) {
	result, err := run.RunOpts(ctx, dir, runner.RunOptions{Env: console.Env(), DiscardStdout: true}, name, args...)
	if err == nil {
		return 0, nil
	}
	code := -1
	if definitiveFailure(err, result) {
		code = result.ExitCode
	}
	return code, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(result.Stderr))
}
