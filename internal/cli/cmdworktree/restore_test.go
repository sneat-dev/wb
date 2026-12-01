package cmdworktree

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

func TestRestoreCommandReportsEachOutcomeAndMarksOnlyNewCheckouts(t *testing.T) {
	t.Parallel()
	finding := errors.New("finding")
	runtime := createRuntime()
	runtime.ExitError = func(code int, message string) error {
		if code != shared.ExitFindings || !strings.Contains(message, "could not be restored") {
			t.Fatalf("exit %d, %s", code, message)
		}
		return finding
	}
	create := recordingCreate()
	var marked []string
	create.AfterCreate = func(_ *cobra.Command, base string, results []worktrees.CreateResult) {
		if base != "develop" || len(results) != 1 {
			t.Fatal(base, results)
		}
		marked = append(marked, results[0].Repository)
	}
	restore := func(_ context.Context, refs []string, options worktrees.RestoreOptions) ([]worktrees.RestoreResult, error) {
		if !reflect.DeepEqual(refs, []string{"acme/app:topic", "acme/lib@pin", "acme/web#7"}) ||
			options.ProjectsRoot != "projects" || options.Task != "task" || options.Base != "develop" || options.BeforeCreate == nil ||
			options.WorkLog.Model != "m" || !options.WorkLog.RequireOriginalPrompt {
			t.Fatalf("restore %v %+v", refs, options)
		}
		return []worktrees.RestoreResult{
			{CreateResult: worktrees.CreateResult{Repository: "acme/app", Action: "already", WorktreeDir: "/app"}, SHA: "0123456789abcdef"},
			{CreateResult: worktrees.CreateResult{Repository: "acme/lib", Action: "restored", WorktreeDir: "/lib", Base: "develop"}, SHA: "fedcba9876543210"},
			{CreateResult: worktrees.CreateResult{Repository: "acme/web", Action: "refused", WorktreeDir: "/web"}, SHA: "0123456789abcdef", Err: errors.New("injected creation failure")},
		}, nil
	}
	var out, stderr bytes.Buffer
	err := createExecute(NewRestore(runtime, restore, create), strings.NewReader("private prompt"), &out, &stderr,
		"task", "acme/app:topic", "acme/lib@pin", "acme/web#7", "--base", "develop", "--model", "m", "--original-prompt-file", "-")
	want := "already acme/app 0123456789ab /app\nrestored acme/lib fedcba987654 /lib\nrefused acme/web 0123456789ab /web\n"
	if !errors.Is(err, finding) || out.String() != want || stderr.String() != "acme/web: injected creation failure\n" ||
		!reflect.DeepEqual(marked, []string{"acme/lib"}) {
		t.Fatalf("err=%v stdout=%q stderr=%q marked=%v", err, out.String(), stderr.String(), marked)
	}
}

func TestRestoreCommandLeavesStdoutEmptyWhenPreflightFails(t *testing.T) {
	t.Parallel()
	preflight := errors.New("origin has no refs/heads/topic")
	restore := func(context.Context, []string, worktrees.RestoreOptions) ([]worktrees.RestoreResult, error) {
		return nil, preflight
	}
	var out bytes.Buffer
	args := []string{"task", "acme/app:topic"}
	err := createExecute(NewRestore(createRuntime(), restore, recordingCreate()), strings.NewReader(""), &out, io.Discard, args...)
	if !errors.Is(err, preflight) || out.Len() != 0 {
		t.Fatalf("preflight = %v, stdout=%q", err, out.String())
	}
	err = createExecute(NewRestore(createRuntime(), restore, recordingCreate()), strings.NewReader(""), &out, io.Discard,
		append(args, "--original-prompt-file", "-")...)
	if err == nil || errors.Is(err, preflight) || out.Len() != 0 {
		t.Fatalf("empty prompt = %v, stdout=%q", err, out.String())
	}
}

func TestRestoreCommandReturnsSuccessOrRowWriteError(t *testing.T) {
	t.Parallel()
	restore := func(context.Context, []string, worktrees.RestoreOptions) ([]worktrees.RestoreResult, error) {
		return []worktrees.RestoreResult{{
			CreateResult: worktrees.CreateResult{Repository: "acme/app", Action: "already", WorktreeDir: "/app"}, SHA: "0123456789abcdef",
		}}, nil
	}
	fault := errors.New("stdout failed")
	args := []string{"task", "acme/app:topic"}
	err := createExecute(NewRestore(createRuntime(), restore, recordingCreate()), strings.NewReader(""), io.Discard, io.Discard, args...)
	if err != nil {
		t.Fatal(err)
	}
	err = createExecute(NewRestore(createRuntime(), restore, recordingCreate()), strings.NewReader(""), createRejectedIO{fault}, io.Discard, args...)
	if !errors.Is(err, fault) {
		t.Fatalf("write failed with %v", err)
	}
}
