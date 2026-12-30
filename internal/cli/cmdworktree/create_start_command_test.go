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
// the command WB prints, in each mode it prints, and runs it through the real
// Work Log checks: what an agent copies while it is blocked must not be
// refused.
func TestPrintedStartCommandPassesTheArgumentChecks(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"", " --mode manual --initiator <human>", " --mode agent"} {
		t.Run("mode"+mode, func(t *testing.T) {
			t.Parallel()
			filled := strings.NewReplacer(
				"<task>", "demo",
				"<owner/repo>", "acme/app",
				"<exact model, or unknown>", "unknown",
				"<private file, or - for stdin>", "-",
				"<human>", "alex",
			).Replace(checkoutmarker.StartCommand + mode)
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
			if created.Operation != "demo" || created.WorkLog.Model != "unknown" || created.SessionRequired != (mode == " --mode agent") {
				t.Fatalf("creation options = %+v", created)
			}
		})
	}
}

// TestFollowingTheRefusalKeepsWhatWasTyped appends what the refusal asks for to
// the command that was typed: the base, the runtime and the mode must survive,
// or the worktree is cut from another branch than the caller chose.
func TestFollowingTheRefusalKeepsWhatWasTyped(t *testing.T) {
	t.Parallel()
	deps := recordingCreate()
	var created worktrees.CreateOptions
	deps.Run = func(_ context.Context, _ []string, options worktrees.CreateOptions) ([]worktrees.CreateResult, error) {
		created = options
		return nil, nil
	}
	typed := []string{"demo", "acme/app", "--mode", "auto", "--agent-runtime", "codex", "--base", "release", "--original-prompt-file", "/private/prompt"}
	err := createExecute(NewCreate(createRuntime(), deps), strings.NewReader(""), io.Discard, io.Discard, typed...)
	if err == nil {
		t.Fatal("creation without --model was accepted")
	}
	_, rest, found := strings.Cut(err.Error(), "\nadd to your command: ")
	add, _, _ := strings.Cut(rest, "\n")
	if !found || add != "--model <exact model, or unknown>" {
		t.Fatalf("refusal %q asks to add %q, want only the model", err, add)
	}
	followed := append(typed, strings.Fields(strings.Replace(add, "<exact model, or unknown>", "unknown", 1))...)
	if err := createExecute(NewCreate(createRuntime(), deps), strings.NewReader(""), io.Discard, io.Discard, followed...); err != nil {
		t.Fatal(err)
	}
	if created.Base != "release" || created.WorkLog.AgentRuntime != "codex" || !created.SessionRequired || created.WorkLog.OriginalPrompt != "/private/prompt" || created.WorkLog.Model != "unknown" {
		t.Fatalf("creation options = %+v", created)
	}
}

// TestCreateWithOnlyTheSessionMissingCreatesNothing keeps the session a state
// check in front of creation: with every input given, its absence is a finding
// and not a rejected call.
func TestCreateWithOnlyTheSessionMissingCreatesNothing(t *testing.T) {
	t.Parallel()
	deps := recordingCreate()
	deps.RegisteredIdentity = func() (worktrees.AgentIdentity, bool) { return worktrees.AgentIdentity{}, false }
	deps.PrepareLog = func(_, _ string, options worktrees.WorkLogOptions) (worktrees.WorkLogOptions, error) {
		t.Errorf("creation went on with %+v", options)
		return options, nil
	}
	err := createExecute(NewCreate(createRuntime(), deps), strings.NewReader("the request"), io.Discard, io.Discard,
		"demo", "acme/app", "--mode", "agent", "--model", "unknown", "--original-prompt-file", "-")
	var coded *activeCodeError
	if err == nil || !strings.Contains(err.Error(), "requires a live registered session") || errors.As(err, &coded) {
		t.Fatalf("missing session = %v, want an uncoded refusal that names it", err)
	}
}

// TestCreateNamesEveryMissingInputInOneRefusal also proves that the refusal
// comes before anything is read or resolved, that it says exactly what to add
// to the command that was typed, and that the model of the registered session
// never stands in for --model: the child can run on another one.
//
// The printed texts are spelled out here, not taken from the constants that
// print them: an emptied constant must fail this test.
func TestCreateNamesEveryMissingInputInOneRefusal(t *testing.T) {
	t.Parallel()
	const (
		task, model = "name the task", "--model is required"
		prompt      = "--original-prompt-file is required"
		initiator   = "manual execution mode requires --initiator"
		session     = "requires a live registered session"

		addTask      = " <task>"
		addInitiator = " --initiator <human>"
		addModel     = " --model <exact model, or unknown>"
		addPrompt    = " --original-prompt-file <private file, or - for stdin>"

		general       = "wb create <task> <owner/repo> --model <exact model, or unknown> --original-prompt-file <private file, or - for stdin>"
		generalManual = general + " --mode manual --initiator <human>"
		generalAgent  = general + " --mode agent"
	)
	for _, tc := range []struct {
		name         string
		args         []string
		want, absent []string
		add, general string
		noSession    bool
	}{
		{"nothing given", nil, []string{task, model, prompt}, []string{initiator, session}, addTask + addModel + addPrompt, general, true},
		{"manual mode, nothing else given", []string{"--mode", "manual"}, []string{task, initiator, model, prompt}, []string{session}, addTask + addInitiator + addModel + addPrompt, generalManual, true},
		{"manual mode without its inputs", []string{"demo", "acme/app", "--mode", "manual"}, []string{initiator, model, prompt}, []string{task, session}, addInitiator + addModel + addPrompt, generalManual, true},
		{"manual mode, only the initiator missing", []string{"demo", "acme/app", "--mode", "manual", "--model", "unknown", "--original-prompt-file", "-"}, []string{initiator}, []string{task, model, prompt}, addInitiator, generalManual, false},
		{"manual mode with a named initiator", []string{"demo", "acme/app", "--mode", "manual", "--initiator", "alex"}, []string{model, prompt}, []string{task, initiator}, addModel + addPrompt, generalManual, false},
		{"agent mode, nothing else given", []string{"--mode", "agent"}, []string{task, model, prompt, session}, []string{initiator}, addTask + addModel + addPrompt, generalAgent, true},
		{"agent mode without a session or its flags", []string{"demo", "acme/app", "--mode", "agent"}, []string{model, prompt, session}, []string{task, initiator}, addModel + addPrompt, generalAgent, true},
		{"agent runtime without a session or its flags", []string{"demo", "acme/app", "--agent-runtime", "codex"}, []string{model, prompt, session}, []string{task, initiator}, addModel + addPrompt, general, true},
		{"both flags missing", []string{"demo", "acme/app"}, []string{model, prompt}, []string{task, session}, addModel + addPrompt, general, true},
		{"both flags missing, repository derived", []string{"demo"}, []string{model, prompt}, []string{task}, addModel + addPrompt, general, false},
		{"model missing", []string{"demo", "acme/app", "--original-prompt-file", "-"}, []string{model}, []string{task, prompt}, addModel, general, false},
		{"model missing in a session that has one", []string{"demo", "acme/app", "--mode", "agent", "--original-prompt-file", "-"}, []string{model}, []string{task, prompt, session}, addModel, generalAgent, false},
		{"prompt missing", []string{"demo", "acme/app", "--model", "unknown"}, []string{prompt}, []string{task, model}, addPrompt, general, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := recordingCreate()
			deps.RegisteredIdentity = func() (worktrees.AgentIdentity, bool) {
				return worktrees.AgentIdentity{Model: "session-model"}, !tc.noSession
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
			if want := "\nadd to your command:" + tc.add + "\ngeneral form: " + tc.general; !strings.HasSuffix(err.Error(), want) {
				t.Errorf("refusal %q does not end with %q", err, want)
			}
			for _, want := range tc.want {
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
