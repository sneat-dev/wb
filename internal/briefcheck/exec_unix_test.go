//go:build unix

package briefcheck

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/execfile"
)

// fakeExecutable writes a shell script standing in for codex; no test runs
// the real harness.
func fakeExecutable(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "codex")
	if err := execfile.WriteExecutableFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExecRunnerDeliversThePromptOnStdinAndClosesIt(t *testing.T) {
	t.Parallel()
	captured := filepath.Join(t.TempDir(), "stdin")
	path := fakeExecutable(t, `cat > "$1"; echo '{"type":"turn.completed"}'`)
	stdout, err := ExecRunner(context.Background(), Command{Path: path, Args: []string{captured}, Stdin: "the prompt"})
	if err != nil || string(stdout) != "{\"type\":\"turn.completed\"}\n" {
		t.Fatalf("stdout = %q, err = %v", stdout, err)
	}
	if got, _ := os.ReadFile(captured); string(got) != "the prompt" {
		t.Fatalf("stdin = %q", got)
	}
}

func TestExecRunnerReportsAFailedHarnessWithOnlyItsErrorLines(t *testing.T) {
	t.Parallel()
	path := fakeExecutable(t, `cat >/dev/null; echo "user" >&2; echo "the brief" >&2; echo "ERROR: unauthorized" >&2; exit 4`)
	_, err := ExecRunner(context.Background(), Command{Path: path, Stdin: "the brief"})
	var exitErr *HarnessExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 4 || !reflect.DeepEqual(exitErr.Diagnostics, []string{"ERROR: unauthorized"}) {
		t.Fatalf("err = %#v", err)
	}
}

func TestExecRunnerStopsAtTheDeadline(t *testing.T) {
	t.Parallel()
	path := fakeExecutable(t, "exec sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := ExecRunner(ctx, Command{Path: path})
	var exitErr *HarnessExitError
	if err == nil || errors.As(err, &exitErr) || time.Since(started) > 10*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(started))
	}
}

func TestExecRunnerReportsAMissingExecutable(t *testing.T) {
	t.Parallel()
	if _, err := ExecRunner(context.Background(), Command{Path: filepath.Join(t.TempDir(), "absent")}); err == nil {
		t.Fatal("missing executable ran")
	}
}
