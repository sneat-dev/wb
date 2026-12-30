package cmdworktree

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/checkoutmarker"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// TestPrintedStartCommandPassesTheArgumentChecks fills in the placeholders of
// the command WB prints and runs it through the real Work Log checks: what an
// agent copies while it is blocked must not be refused.
func TestPrintedStartCommandPassesTheArgumentChecks(t *testing.T) {
	t.Parallel()
	filled := strings.NewReplacer(
		"<task>", "demo",
		"<owner/repo>", "acme/app",
		"<exact model, or unknown>", "unknown",
		"<private file, or - for stdin>", "-",
	).Replace(checkoutmarker.StartCommand)
	args, isCreate := strings.CutPrefix(filled, "wb create ")
	if !isCreate || strings.ContainsAny(args, "<>") {
		t.Fatalf("the start command left a placeholder this test does not fill in: %q", filled)
	}
	root := t.TempDir()
	deps := recordingCreate()
	deps.PrepareLog = func(_, task string, options worktrees.WorkLogOptions) (worktrees.WorkLogOptions, error) {
		return worktrees.PrepareWorkLogOptions(root, task, options)
	}
	var created worktrees.CreateOptions
	deps.Run = func(_ context.Context, _ []string, options worktrees.CreateOptions) ([]worktrees.CreateResult, error) {
		created = options
		return nil, nil
	}
	if err := createExecute(NewCreate(createRuntime(), deps), strings.NewReader("the request"), io.Discard, io.Discard, strings.Fields(args)...); err != nil {
		t.Fatalf("%s: %v", filled, err)
	}
	if created.Operation != "demo" || created.WorkLog.Model != "unknown" {
		t.Fatalf("creation options = %+v", created)
	}
}

// TestCreateNamesEveryMissingInputInOneRefusal also proves that the refusal
// comes before anything is read or resolved, and that the model of the
// registered session never stands in for --model: the child can run on
// another one.
func TestCreateNamesEveryMissingInputInOneRefusal(t *testing.T) {
	t.Parallel()
	const (
		task, model = "name the task", "--model is required"
		prompt      = "--original-prompt-file is required"
		initiator   = "manual execution mode requires --initiator"
	)
	for _, tc := range []struct {
		name         string
		args         []string
		want, absent []string
	}{
		{"nothing given", nil, []string{task, model, prompt}, []string{initiator}},
		{"manual mode, nothing else given", []string{"--mode", "manual"}, []string{task, initiator, model, prompt}, nil},
		{"manual mode without its inputs", []string{"demo", "acme/app", "--mode", "manual"}, []string{initiator, model, prompt}, []string{task}},
		{"manual mode, only the initiator missing", []string{"demo", "acme/app", "--mode", "manual", "--model", "unknown", "--original-prompt-file", "-"}, []string{initiator}, []string{task, model, prompt}},
		{"manual mode with a named initiator", []string{"demo", "acme/app", "--mode", "manual", "--initiator", "alex"}, []string{model, prompt}, []string{task, initiator}},
		{"both flags missing", []string{"demo", "acme/app"}, []string{model, prompt}, []string{task}},
		{"both flags missing, repository derived", []string{"demo"}, []string{model, prompt}, []string{task}},
		{"model missing", []string{"demo", "acme/app", "--original-prompt-file", "-"}, []string{model}, []string{task, prompt}},
		{"model missing in a session that has one", []string{"demo", "acme/app", "--mode", "agent", "--original-prompt-file", "-"}, []string{model}, []string{task, prompt}},
		{"prompt missing", []string{"demo", "acme/app", "--model", "unknown"}, []string{prompt}, []string{task, model}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := recordingCreate()
			deps.RegisteredIdentity = func() (worktrees.AgentIdentity, bool) {
				return worktrees.AgentIdentity{Model: "session-model"}, true
			}
			deps.OriginSlug = func(context.Context, string) (string, error) {
				t.Error("the repository was derived before the missing inputs were named")
				return "acme/app", nil
			}
			deps.PrepareLog = func(_, _ string, options worktrees.WorkLogOptions) (worktrees.WorkLogOptions, error) {
				t.Errorf("creation went on with %+v", options)
				return options, nil
			}
			stdin := strings.NewReader("the request")
			err := createExecute(NewCreate(createRuntime(), deps), stdin, io.Discard, io.Discard, tc.args...)
			if err == nil {
				t.Fatal("creation without its mandatory inputs was accepted")
			}
			var coded *activeCodeError
			if !errors.As(err, &coded) || coded.code != shared.ExitUsage {
				t.Errorf("refusal %v is not the coded usage error", err)
			}
			if stdin.Len() != len("the request") {
				t.Error("stdin was read before the missing inputs were named")
			}
			for _, want := range append(tc.want, checkoutmarker.StartCommand) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not contain %q", err, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(err.Error(), absent) {
					t.Errorf("refusal %q names %q, which was supplied", err, absent)
				}
			}
		})
	}
}

// TestFinishingHelpNamesTheTwoLandingCommands keeps the help of the first and
// the last verb of a task from teaching different ways to finish.
func TestFinishingHelpNamesTheTwoLandingCommands(t *testing.T) {
	t.Parallel()
	for name, long := range map[string]string{
		"create": NewCreate(createRuntime(), recordingCreate()).Long,
		"end":    NewEnd(createRuntime(), nil).Long,
	} {
		text := strings.Join(strings.Fields(long), " ")
		for _, want := range []string{"'wb land <worktree...>'", "'wb pr land <owner/repo#n>'"} {
			if !strings.Contains(text, want) {
				t.Errorf("wb worktree %s help does not name %s", name, want)
			}
		}
	}
	end := strings.Join(strings.Fields(NewEnd(createRuntime(), nil).Long), " ")
	if !strings.Contains(end, "closes a task without landing it") || strings.Contains(end, "how an agent finishes") {
		t.Errorf("wb worktree end help does not say that it lands nothing:\n%s", end)
	}
	if !strings.Contains(end, "retire eligible worktrees by default") {
		t.Errorf("wb worktree end help promises more than the landing commands do:\n%s", end)
	}
}

// TestCreateExamplesCarryBothMandatoryInputs keeps the copyable examples from
// being refused, and the request itself out of the shell history.
func TestCreateExamplesCarryBothMandatoryInputs(t *testing.T) {
	t.Parallel()
	examples := NewCreate(createRuntime(), recordingCreate()).Example
	for _, example := range strings.Split(examples, "\n\n") {
		for _, want := range []string{"--model ", "--original-prompt-file "} {
			if !strings.Contains(example, want) {
				t.Errorf("example lacks %s:\n%s", want, example)
			}
		}
	}
	for _, sessionOnly := range []string{"--agent ", "--agent-runtime"} {
		if strings.Contains(examples, sessionOnly) {
			t.Errorf("an example uses %s, which is refused without a registered session:\n%s", sessionOnly, examples)
		}
	}
	for _, leak := range []string{"printf", "echo"} {
		if strings.Contains(examples, leak) {
			t.Errorf("an example passes the request through %s, so it ends up in the shell history:\n%s", leak, examples)
		}
	}
}
