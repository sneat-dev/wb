//go:build unix

package briefcheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	stdout, err := ExecRunner(context.Background(), Command{Path: path, Args: []string{captured}, Env: []string{"PATH=/usr/bin:/bin"}, Stdin: "the prompt"})
	if err != nil || string(stdout) != "{\"type\":\"turn.completed\"}\n" {
		t.Fatalf("stdout = %q, err = %v", stdout, err)
	}
	if got, _ := os.ReadFile(captured); string(got) != "the prompt" {
		t.Fatalf("stdin = %q", got)
	}
}

// Opus m12: codex's stderr echoes the prompt, error lines included, so a
// failed harness is reported by its status alone.
func TestExecRunnerReportsAFailedHarnessByItsStatusAlone(t *testing.T) {
	t.Parallel()
	path := fakeExecutable(t, `cat >/dev/null; echo "user" >&2; echo "ERROR: the brief echoed" >&2; exit 4`)
	_, err := ExecRunner(context.Background(), Command{Path: path, Env: []string{"PATH=/usr/bin:/bin"}, Stdin: "the brief"})
	var exitErr *HarnessExitError
	if !errors.As(err, &exitErr) || exitErr.Code != 4 || err.Error() != "codex exited 4; check `codex login status`" {
		t.Fatalf("err = %#v", err)
	}
}

// Ruling 6: the child sees exactly the environment it is given, and an empty
// one rather than the parent's when none is given.
func TestExecRunnerGivesTheChildOnlyItsEnvironment(t *testing.T) {
	t.Parallel()
	path := fakeExecutable(t, "cat >/dev/null; /usr/bin/env\n")
	stdout, err := ExecRunner(context.Background(), Command{Path: path, Env: []string{"ONLY=this"}})
	if err != nil || !strings.Contains(string(stdout), "ONLY=this") || strings.Contains(string(stdout), "HOME=") {
		t.Fatalf("stdout = %q, err = %v", stdout, err)
	}
	stdout, err = ExecRunner(context.Background(), Command{Path: path})
	if err != nil || strings.Contains(string(stdout), "HOME=") {
		t.Fatalf("nil env: stdout = %q, err = %v", stdout, err)
	}
}

func TestExecRunnerStopsAtTheDeadline(t *testing.T) {
	t.Parallel()
	path := fakeExecutable(t, "exec sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	t.Cleanup(cancel)
	started := time.Now()
	_, err := ExecRunner(ctx, Command{Path: path})
	var exitErr *HarnessExitError
	if err == nil || errors.As(err, &exitErr) || time.Since(started) > 10*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(started))
	}
}

func TestExecRunnerReportsAMissingExecutable(t *testing.T) {
	t.Parallel()
	// Round 2 ruling 8: a process that never started is told apart, so it
	// is no attempt.
	var startErr *HarnessStartError
	if _, err := ExecRunner(context.Background(), Command{Path: filepath.Join(t.TempDir(), "absent")}); !errors.As(err, &startErr) {
		t.Fatalf("missing executable: err = %v", err)
	}
}

// Output parsed whole (the feature listing) is never cut to a tail.
func TestExecRunnerRefusesOverflowingOutputThatIsParsedWhole(t *testing.T) {
	t.Parallel()
	path := fakeExecutable(t, fmt.Sprintf("cat >/dev/null; head -c %d /dev/zero | tr '\\0' 'x'\n", stdoutLimit+1))
	if stdout, err := ExecRunner(context.Background(), Command{Path: path, Env: []string{"PATH=/usr/bin:/bin"}, WholeStdout: true}); err == nil || stdout != nil {
		t.Fatalf("whole: %d bytes, err = %v", len(stdout), err)
	}
	if stdout, err := ExecRunner(context.Background(), Command{Path: path, Env: []string{"PATH=/usr/bin:/bin"}}); err != nil || len(stdout) != stdoutLimit {
		t.Fatalf("tail: %d bytes, err = %v", len(stdout), err)
	}
}
