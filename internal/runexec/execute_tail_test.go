package runexec

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runlog"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func managedRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}
	manifest := worktrees.Manifest{
		Version: 1, EffortID: "tail", EffortKind: worktrees.EffortKindFeature,
		Repository: "acme/app", Worktree: root, Branch: "tail", Base: "main",
		BaseSHA: strings.Repeat("a", 40), CreatedAt: time.Now().UTC(),
		RunID: "run-1", ClaimID: strings.Repeat("b", 64), Provenance: worktrees.ProvenanceCreated,
	}
	if err := worktrees.WriteManifest(root, manifest); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestExecuteKeepsTheOutputTailOfANonTerminalRun(t *testing.T) {
	t.Parallel()
	for name, nilStdout := range map[string]bool{"stdout and stderr": false, "no stdout writer": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := managedRoot(t)
			argv := []string{"go", "test", "./..."}
			ops := fakeExecuteOperations(t)
			ops.Getwd = func() (string, error) { return root, nil }
			ops.Begin = runlog.Begin
			var finished *runlog.Recorder
			ops.Finish = func(recorder *runlog.Recorder, code int, user, system time.Duration, at time.Time) error {
				finished = recorder
				return recorder.Finish(code, user, system, at)
			}
			ops.StartChild = func(_ context.Context, request ExecuteRequest, _ []string, _ bool) (func() childResult, error) {
				_, _ = io.WriteString(request.Stdout, "=== RUN\n")
				_, _ = io.WriteString(request.Stderr, "FAIL x\n")
				return func() childResult { return childResult{} }, nil
			}
			var stdout, stderr bytes.Buffer
			request := ExecuteRequest{Argv: argv, Stdout: &stdout, Stderr: &stderr}
			if nilStdout {
				request.Stdout = nil
			}
			if _, err := (Executor{QueueHeartbeat: time.Millisecond, CourtesyHeartbeat: time.Millisecond, ops: &ops}).Run(context.Background(), request); err != nil {
				t.Fatal(err)
			}
			if stderr.String() != "FAIL x\n" || (!nilStdout && stdout.String() != "=== RUN\n") {
				t.Fatalf("child output not passed through: %q / %q", stdout.String(), stderr.String())
			}
			tail, ok := runlog.ReadOutputTail(root, runlog.ArgsDigest(argv), finished.OperationID)
			if !ok || tail != "=== RUN\nFAIL x\n" {
				t.Fatalf("tail = %q, ok = %v", tail, ok)
			}
		})
	}
}

func TestExecuteLeavesATerminalRunsOutputUntouched(t *testing.T) {
	t.Parallel()
	root := managedRoot(t)
	ops := fakeExecuteOperations(t)
	ops.Getwd = func() (string, error) { return root, nil }
	ops.Begin = runlog.Begin
	ops.Interactive = func(io.Writer) bool { return true }
	ops.Ticker = func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }
	var stdout bytes.Buffer
	ops.StartChild = func(_ context.Context, request ExecuteRequest, _ []string, interactive bool) (func() childResult, error) {
		if request.Stdout != &stdout || !interactive {
			t.Fatal("a terminal run's stdout was wrapped")
		}
		return func() childResult { return childResult{} }, nil
	}
	if _, err := (Executor{ops: &ops}).Run(context.Background(), ExecuteRequest{Argv: []string{"go", "vet"}, Stdout: &stdout, Stderr: io.Discard}); err != nil {
		t.Fatal(err)
	}
}

func TestAChildThatLeavesABackgroundProcessStillSucceedsPromptly(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	var stdout bytes.Buffer
	tail := &runlog.OutputTail{}
	request := ExecuteRequest{Argv: []string{"sh", "-c", "sleep 5 & echo started"}, Stdout: teeTail(&stdout, tail), Stderr: io.Discard}
	started := time.Now()
	wait, err := startChild(context.Background(), request, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	result := wait()
	if result.Err != nil || result.ExitCode != 0 || time.Since(started) > 3*time.Second || !strings.Contains(tail.String(), "started") {
		t.Fatalf("result = %+v after %s, tail %q", result, time.Since(started), tail.String())
	}
}
