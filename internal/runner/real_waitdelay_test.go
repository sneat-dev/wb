package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func TestOutcomeAddsEachIncompleteConditionToWhateverElseIsReported(t *testing.T) {
	t.Parallel()
	exitErr := &exec.ExitError{}
	other := errors.New("start failed")
	for _, tc := range []struct {
		name                string
		runErr              error
		outputCut, inputCut bool
		wantIs              []error
		wantNil             bool
	}{
		{name: "a clean run stays clean", wantNil: true},
		{name: "a cut answer after a zero exit is incomplete output", outputCut: true, wantIs: []error{ErrOutputIncomplete, exec.ErrWaitDelay}},
		{name: "undelivered stdin after a zero exit is incomplete input", inputCut: true, wantIs: []error{ErrInputIncomplete}},
		{name: "both conditions are reported together", outputCut: true, inputCut: true, wantIs: []error{ErrOutputIncomplete, ErrInputIncomplete}},
		{name: "a cut answer after a non-zero exit keeps the exit error", runErr: exitErr, outputCut: true, wantIs: []error{exitErr, ErrOutputIncomplete}},
		{name: "undelivered stdin after a non-zero exit keeps the exit error", runErr: exitErr, inputCut: true, wantIs: []error{exitErr, ErrInputIncomplete}},
		{name: "any other error is untouched", runErr: other, wantIs: []error{other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := outcome(tc.runErr, tc.outputCut, tc.inputCut)
			if tc.wantNil != (got == nil) {
				t.Fatalf("outcome = %v, want nil=%v", got, tc.wantNil)
			}
			for _, want := range tc.wantIs {
				if !errors.Is(got, want) {
					t.Fatalf("outcome = %v, want it to match %v", got, want)
				}
			}
			if tc.runErr == nil && tc.outputCut && !tc.inputCut && got != ErrOutputIncomplete { //nolint:errorlint // identity is the contract under test
				t.Fatalf("a zero exit with only a cut answer must be exactly ErrOutputIncomplete, got %v", got)
			}
			if errors.Is(got, ErrOutputIncomplete) != tc.outputCut || errors.Is(got, ErrInputIncomplete) != tc.inputCut {
				t.Fatalf("outcome = %v: each condition must appear exactly when it happened", got)
			}
		})
	}
}

func TestStoppedJoinsAnEndedContextToTheExitOnlyOnce(t *testing.T) {
	t.Parallel()
	exitErr := &exec.ExitError{}
	if got := stopped(nil, nil); got != nil {
		t.Fatalf("stopped(nil, nil) = %v, want nil", got)
	}
	if got := stopped(exitErr, nil); got != exitErr { //nolint:errorlint // identity is the contract under test
		t.Fatalf("a live context must leave the exit untouched, got %v", got)
	}
	if got := stopped(nil, context.Canceled); got != context.Canceled { //nolint:errorlint // identity is the contract under test
		t.Fatalf("a zero exit after the context ended must be the context error, got %v", got)
	}
	if got := stopped(exitErr, context.DeadlineExceeded); !errors.Is(got, context.DeadlineExceeded) || !errors.Is(got, exitErr) {
		t.Fatalf("a non-zero exit after the deadline must keep both, got %v", got)
	}
	if got := stopped(context.Canceled, context.Canceled); got != context.Canceled { //nolint:errorlint // identity is the contract under test
		t.Fatalf("an error that already is the context error must not be joined twice, got %v", got)
	}
}

func TestIncompleteSentinelsMatchTheWaitDelaySentinel(t *testing.T) {
	t.Parallel()
	for _, sentinel := range []error{ErrOutputIncomplete, ErrInputIncomplete} {
		if !errors.Is(sentinel, exec.ErrWaitDelay) {
			t.Fatalf("%v must wrap exec.ErrWaitDelay so errors.Is matches either", sentinel)
		}
	}
	if errors.Is(ErrInputIncomplete, ErrOutputIncomplete) {
		t.Fatal("undelivered stdin must not read as incomplete output")
	}
}

//nolint:paralleltest // replaces the package-level openPipe seam
func TestRunOptsReportsAPipeThatCannotBeOpenedWithoutStartingTheChild(t *testing.T) {
	broken := errors.New("no more descriptors")
	original := openPipe
	t.Cleanup(func() { openPipe = original })
	withGuardOverride(t, &isTesting, false)
	// failOn makes the nth pipe fail and every earlier one real, so each
	// pipe's failure is reached with the pipes before it already running.
	failOn := func(n int) {
		calls := 0
		openPipe = func() (*os.File, *os.File, error) {
			calls++
			if calls == n {
				return nil, nil, broken
			}
			return original()
		}
	}
	for _, tc := range []struct {
		name string
		opts RunOptions
		n    int
	}{
		{"stdout", RunOptions{}, 1},
		{"stderr after stdout", RunOptions{}, 2},
		{"stdin", RunOptions{Stdin: []byte("input")}, 1},
		{"stdout after stdin", RunOptions{Stdin: []byte("input")}, 2},
		{"combined", RunOptions{CaptureCombined: true}, 1},
	} {
		failOn(tc.n)
		if _, err := (Real{}).RunOpts(context.Background(), t.TempDir(), tc.opts, "a-program-that-must-never-start"); !errors.Is(err, broken) {
			t.Fatalf("RunOpts (%s pipe) error = %v, want the pipe failure", tc.name, err)
		}
	}
	failOn(1)
	if _, err := (Real{}).Start(context.Background(), t.TempDir(), "a-program-that-must-never-start"); !errors.Is(err, broken) {
		t.Fatalf("Start error = %v, want the pipe failure", err)
	}
}

func TestIndeterminateNamesEveryOutcomeThatAnsweredNothing(t *testing.T) {
	t.Parallel()
	exit := errors.New("exit status 1")
	for name, row := range map[string]struct {
		err  error
		want bool
	}{
		"success":           {nil, false},
		"definitive exit":   {exit, false},
		"output cut":        {ErrOutputIncomplete, true},
		"input undelivered": {fmt.Errorf("%w: %w", exit, ErrInputIncomplete), true},
		"cancelled":         {fmt.Errorf("%w: %w", exit, context.Canceled), true},
		"deadline":          {context.DeadlineExceeded, true},
		"output too large":  {ErrOutputTooLarge, false},
		"process blocked":   {ErrRealProcessBlocked, false},
	} {
		if got := Indeterminate(row.err); got != row.want {
			t.Errorf("%s: Indeterminate(%v) = %v, want %v", name, row.err, got, row.want)
		}
	}
}
