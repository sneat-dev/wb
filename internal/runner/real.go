package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/process"
)

// Real is the production Runner, built on internal/process. Every operation
// checks guardRealProcess first.
type Real struct{}

var _ Runner = Real{}

// New returns the production Runner.
func New() Real { return Real{} }

// Run starts name with args in dir, waits for it to exit, and returns its
// captured stdout, stderr and exit status.
//
// Run is documented as the operation "most git and gh calls" use, so its
// child always carries console.Env(): the non-interactive settings every
// direct exec.Command git/gh call site in this repository has set by hand
// (nonInteractiveChildEnv, GIT_SSH_COMMAND), so a consumer that migrates
// onto Run keeps the same "never hangs on a prompt" guarantee without
// reproducing that env-building itself.
func (r Real) Run(ctx context.Context, dir, name string, args ...string) (Result, error) {
	return r.RunOpts(ctx, dir, RunOptions{Env: console.Env()}, name, args...)
}

// RunWithInput writes input to the child's stdin and inherits the parent
// environment. Use RunOpts to supply both input and a custom environment.
func (r Real) RunWithInput(ctx context.Context, dir string, input []byte, name string, args ...string) (Result, error) {
	return r.RunOpts(ctx, dir, RunOptions{Stdin: input}, name, args...)
}

// RunOpts is Run with a RunOptions value: a per-call environment, stdin,
// and/or WaitDelay.
func (Real) RunOpts(ctx context.Context, dir string, opts RunOptions, name string, args ...string) (Result, error) {
	if err := guardRealProcess(); err != nil {
		return Result{}, err
	}
	command := process.CommandContext(ctx, name, args...)
	command.Dir = dir
	if opts.Env != nil {
		command.Env = opts.Env
	}
	if opts.WaitDelay > 0 {
		command.WaitDelay = opts.WaitDelay
	}
	capture, err := startCapture(ctx, command, opts)
	if err != nil {
		return Result{}, err
	}
	return capture.wait()
}

// limitedWriter forwards writes to dst until one would pass max bytes in
// total, then refuses it and every later one, so an oversized output is never
// held in full.
type limitedWriter struct {
	dst      *bytes.Buffer
	max      int
	exceeded bool
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.dst.Len()+len(p) > w.max {
		w.exceeded = true
		return 0, ErrOutputTooLarge
	}
	return w.dst.Write(p)
}

// openPipe is os.Pipe, replaceable by a test that must reach a pipe failure.
var openPipe = os.Pipe

// stream is one output pipe the runner reads itself rather than through
// os/exec, so it knows whether that pipe -- and not merely some pipe of the
// child's -- reached end of file (sneat-dev/wb#1127).
type stream struct {
	read *os.File
	// consumed marks a stream whose bytes are the caller's answer: stdout,
	// or a combined capture. Standard error captured on its own is
	// diagnostics: whatever arrived is kept, and a descendant holding it
	// open never makes the call fail.
	consumed bool
	done     chan struct{}
	// err is io.Copy's result once done is closed: nil only when the pipe
	// reached end of file.
	err error
}

func (s *stream) copy(dst io.Writer) {
	_, s.err = io.Copy(dst, s.read)
	// Closing here, as os/exec does, stops a child that keeps writing after
	// a refused write (StdoutLimit) on a broken pipe.
	_ = s.read.Close()
	close(s.done)
}

// input is the stdin pipe the runner writes itself. Owning it, rather than
// letting os/exec copy it, means os/exec starts no goroutine at all, so
// Cmd.Wait returns when the child exits and one wait-delay deadline covers
// stdin and every output pipe together.
type input struct {
	write *os.File
	done  chan struct{}
}

// deliver writes data and closes the pipe. A write the child refuses by
// exiting (a broken pipe) ends delivery as os/exec's own stdin copy does:
// the child chose not to read. Only a write still blocked at the deadline,
// because a descendant holds stdin without reading it, is incomplete input.
func (in *input) deliver(data []byte) {
	_, _ = in.write.Write(data)
	_ = in.write.Close()
	close(in.done)
}

// capture is one started child and the output it is collecting.
type capture struct {
	// ctx is the call's context: a child that exits after it ended may have
	// exited because the runner stopped it, so its exit decides nothing.
	ctx                      context.Context
	command                  *exec.Cmd
	stdout, stderr, combined bytes.Buffer
	limited                  *limitedWriter
	streams                  []*stream
	input                    *input
}

// startCapture attaches the pipes opts asks for and starts command. A
// discarded stream goes to the null device and has no pipe at all, so a call
// that discards both reads nothing a descendant could hold open.
func startCapture(ctx context.Context, command *exec.Cmd, opts RunOptions) (*capture, error) {
	c := &capture{ctx: ctx, command: command}
	var childEnds []*os.File
	attach := func(dst io.Writer, consumed bool, targets ...*io.Writer) error {
		read, write, err := openPipe()
		if err != nil {
			return err
		}
		s := &stream{read: read, consumed: consumed, done: make(chan struct{})}
		go s.copy(dst)
		for _, target := range targets {
			*target = write
		}
		c.streams = append(c.streams, s)
		childEnds = append(childEnds, write)
		return nil
	}
	err := func() error {
		if len(opts.Stdin) > 0 {
			read, write, err := openPipe()
			if err != nil {
				return err
			}
			c.input = &input{write: write, done: make(chan struct{})}
			go c.input.deliver(opts.Stdin)
			command.Stdin = read
			childEnds = append(childEnds, read)
		}
		if opts.CaptureCombined {
			// One pipe on both descriptors keeps the child's write order, as
			// exec.Cmd.CombinedOutput does, and the whole capture is the
			// answer.
			return attach(&c.combined, true, &command.Stdout, &command.Stderr)
		}
		if !opts.DiscardStdout {
			var dst io.Writer = &c.stdout
			if opts.StdoutLimit > 0 {
				c.limited = &limitedWriter{dst: &c.stdout, max: opts.StdoutLimit}
				dst = c.limited
			}
			if err := attach(dst, true, &command.Stdout); err != nil {
				return err
			}
		}
		if !opts.DiscardStderr {
			return attach(&c.stderr, false, &command.Stderr)
		}
		return nil
	}()
	if err == nil {
		err = command.Start()
	}
	// The child holds its own copies now. Closing the parent's ends is what
	// lets each output pipe reach end of file and a refused stdin write fail;
	// after a failed start it ends every goroutine already running.
	for _, end := range childEnds {
		_ = end.Close()
	}
	if err != nil {
		return nil, notStartedError{err}
	}
	return c, nil
}

// wait waits for the child, then for its pipes, and reports the result.
func (c *capture) wait() (Result, error) {
	runErr := c.command.Wait()
	// Read at the child's exit, before the drain: a context that ends only
	// while a descendant holds a pipe did not stop the child, and the drain
	// reports that pipe itself.
	ctxErr := c.ctx.Err()
	outputCut, inputCut := c.awaitStreams()
	result := Result{Stdout: c.stdout.String(), Stderr: c.stderr.String(), CombinedOutput: c.combined.String(), ExitCode: exitCodeOf(runErr)}
	if c.limited != nil && c.limited.exceeded {
		return result, ErrOutputTooLarge
	}
	return result, outcome(stopped(runErr, ctxErr), outputCut, inputCut)
}

// stopped adds ctxErr to runErr when the call's context had ended by the time
// the child exited. os/exec reports the context only when the child exited 0
// and prefers any exit status otherwise, so a child that traps the runner's
// SIGTERM and exits 1 would read as a genuine "no" from a status-only
// question. With ctxErr joined, an exit observed after the context ended is
// never mistaken for an answer; errors.As still finds the *exec.ExitError.
func stopped(runErr, ctxErr error) error {
	if ctxErr == nil || errors.Is(runErr, ctxErr) {
		return runErr
	}
	return withCondition(runErr, ctxErr)
}

// awaitStreams waits for stdin delivery and for every output pipe to reach
// end of file, for at most the command's WaitDelay once the child has exited
// (without bound when that is zero, as os/exec itself waits). The runner
// owns every pipe, so Cmd.Wait returned at the child's exit and this one
// deadline is the whole drain: the wait delay is spent once, however many
// pipes a descendant holds. A pipe still open then is closed -- a descendant
// gets a broken pipe on its next write, the blocked stdin write returns --
// and awaitStreams reports whether a consumed stream was cut and whether
// stdin was left undelivered.
func (c *capture) awaitStreams() (outputCut, inputCut bool) {
	expired := context.Background()
	if delay := c.command.WaitDelay; delay > 0 {
		var cancel context.CancelFunc
		expired, cancel = context.WithTimeout(expired, delay)
		defer cancel()
	}
	if c.input != nil {
		select {
		case <-c.input.done:
		case <-expired.Done():
			inputCut = true
			_ = c.input.write.Close()
			<-c.input.done
		}
	}
	for _, s := range c.streams {
		select {
		case <-s.done:
		case <-expired.Done():
			_ = s.read.Close()
			<-s.done
		}
		outputCut = outputCut || (s.consumed && s.err != nil)
	}
	return outputCut, inputCut
}

// Start begins name with args in dir and returns a Handle without waiting
// for it to exit.
func (Real) Start(ctx context.Context, dir, name string, args ...string) (Handle, error) {
	if err := guardRealProcess(); err != nil {
		return nil, err
	}
	command := process.CommandContext(ctx, name, args...)
	command.Dir = dir
	capture, err := startCapture(ctx, command, RunOptions{})
	if err != nil {
		return nil, err
	}
	return &realHandle{capture: capture}, nil
}

// Detach starts name with args in dir as a process that outlives the
// caller, and reports its process id.
func (Real) Detach(dir, name string, args ...string) (int, error) {
	if err := guardRealProcess(); err != nil {
		return 0, err
	}
	command := exec.Command(name, args...)
	command.Dir = dir
	process.ConfigureDetached(command)
	if err := command.Start(); err != nil {
		return 0, err
	}
	pid := command.Process.Pid
	// A detached process is deliberately not waited on: it outlives this
	// call. Releasing it here avoids leaking this process's own resources
	// for tracking a child it will never Wait on.
	_ = command.Process.Release()
	return pid, nil
}

// Interactive starts name with args in dir with stdio passed through to the
// caller's own, and waits for it to exit.
func (Real) Interactive(ctx context.Context, dir, name string, args ...string) error {
	if err := guardRealProcess(); err != nil {
		return err
	}
	command := process.CommandContextInteractive(ctx, true, name, args...)
	command.Dir = dir
	command.Stdin = os.Stdin
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	return command.Run()
}

// realHandle is Real's Handle: a started child whose output accumulates in
// its capture until Wait reads it back.
type realHandle struct {
	capture *capture
}

func (h *realHandle) Wait() (Result, error) {
	return h.capture.wait()
}

// Signal and Pid are only ever called on a Handle Start returned, and Start
// never returns one until command.Start() has succeeded, so command.Process
// is always non-nil here.

func (h *realHandle) Signal(signal os.Signal) error {
	return h.capture.command.Process.Signal(signal)
}

func (h *realHandle) Pid() int {
	return h.capture.command.Process.Pid
}

// outcome is the error a call returns once its child and pipes are settled.
// Each condition is added to whatever else is reported, a non-zero exit
// included, so errors.As still finds the *exec.ExitError:
//
//   - stdin left undelivered at the deadline adds ErrInputIncomplete;
//   - a consumed stream cut at the deadline adds ErrOutputIncomplete, so a
//     caller that takes an exit status such as 1 as an answer can tell its
//     output may be a prefix.
func outcome(runErr error, outputCut, inputCut bool) error {
	err := runErr
	if inputCut {
		err = withCondition(err, ErrInputIncomplete)
	}
	if outputCut {
		err = withCondition(err, ErrOutputIncomplete)
	}
	return err
}

// withCondition reports condition alone, or joined to err.
func withCondition(err, condition error) error {
	if err == nil {
		return condition
	}
	return fmt.Errorf("%w: %w", err, condition)
}

// exitCodeOf reports err's process exit code, or 0 for a nil error (success)
// or an error that never reached a process exit (a start failure, a
// context cancellation before exec) -- exec.Cmd itself reports -1 in that
// case, and a caller that never checks err would otherwise misread that as
// a real exit status.
func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return 0
}
