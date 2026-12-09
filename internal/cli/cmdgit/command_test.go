package cmdgit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

type codedError struct {
	code int
	msg  string
}

func (e *codedError) Error() string { return e.msg }

func testRuntime(flags shared.Flags) shared.Runtime {
	return shared.Runtime{
		Flags: func() shared.Flags { return flags },
		ExitError: func(code int, message string) error {
			return &codedError{code: code, msg: message}
		},
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestGitCommandExposesOnlyCommitAndPush(t *testing.T) {
	t.Parallel()
	cmd := New(testRuntime(shared.Flags{}), Dependencies{})
	var names []string
	for _, sub := range cmd.Commands() {
		names = append(names, sub.Name())
	}
	if len(names) != 2 || names[0] != "commit" || names[1] != "push" {
		t.Fatalf("wb git must expose ONLY commit and push (not read-only status/diff/log/show), got %v", names)
	}
	// Bare `wb git` prints help cleanly.
	var helpOut bytes.Buffer
	cmd.SetOut(&helpOut)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("bare wb git help: %v", err)
	}
	if !strings.Contains(helpOut.String(), "commit") || !strings.Contains(helpOut.String(), "push") {
		t.Fatalf("expected help output listing commit and push:\n%s", helpOut.String())
	}
	// Write failure in JSON output propagates cleanly for both commit and push.
	cmdWriteFail := New(testRuntime(shared.Flags{}), Dependencies{
		Commit: func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			return gitwrite.CommitResult{CommitSHA: "abc"}, nil
		},
		Push: func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error) {
			return gitwrite.PushResult{CommitSHA: "abc"}, nil
		},
	})
	cmdWriteFail.SetOut(failingWriter{})
	cmdWriteFail.SetArgs([]string{"commit", "-m", "x", "--json"})
	if err := cmdWriteFail.Execute(); err == nil {
		t.Fatal("expected JSON write failure on commit")
	}
	cmdWriteFail.SetArgs([]string{"push", "--json"})
	if err := cmdWriteFail.Execute(); err == nil {
		t.Fatal("expected JSON write failure on push")
	}
}

func TestGitCommitCLITextQuietJSONAndErrors(t *testing.T) {
	t.Parallel()
	var gotReq gitwrite.CommitRequest
	fullResult := gitwrite.CommitResult{
		SchemaVersion:  1,
		Worktree:       "/wt/app",
		Branch:         "feat-x",
		CommitSHA:      "1234567890abcdef1234567890abcdef12345678",
		Author:         wbconfig.GitAuthor{Name: "Bot", Email: "bot@example.com"},
		HookRan:        true,
		HookPassed:     true,
		HookDurationMS: 42,
		Trailers:       []string{"Wb-Effort: eff-1"},
	}

	// Text mode.
	cmd := New(testRuntime(shared.Flags{ProjectsRoot: "/proj"}), Dependencies{
		Commit: func(_ context.Context, req gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			gotReq = req
			return fullResult, nil
		},
	})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"commit", "/wt/app", "-m", "fix: edge case", "--all", "--amend"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("commit text execute: %v", err)
	}
	if gotReq.WorkDir != "/wt/app" || !gotReq.All || !gotReq.Amend || gotReq.Message != "fix: edge case" {
		t.Fatalf("unexpected commit request: %+v", gotReq)
	}
	if !strings.Contains(out.String(), "committed 1234567890ab on feat-x") || !strings.Contains(out.String(), "Bot <bot@example.com>") || !strings.Contains(out.String(), "pre-commit hook: passed") || !strings.Contains(out.String(), "Wb-Effort: eff-1") {
		t.Fatalf("unexpected text output:\n%s", out.String())
	}

	// Quiet mode & bypassed hook rendering.
	out.Reset()
	cmdQuiet := New(testRuntime(shared.Flags{Quiet: true}), Dependencies{
		Commit: func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			return gitwrite.CommitResult{CommitSHA: "abcdef", Branch: "feat-x"}, nil
		},
	})
	cmdQuiet.SetOut(&out)
	cmdQuiet.SetArgs([]string{"commit", "-m", "fix"})
	if err := cmdQuiet.Execute(); err != nil {
		t.Fatalf("commit quiet execute: %v", err)
	}
	if strings.TrimSpace(out.String()) != "committed abcdef on feat-x" {
		t.Fatalf("unexpected quiet output: %q", out.String())
	}

	out.Reset()
	cmdBypass := New(testRuntime(shared.Flags{}), Dependencies{
		Commit: func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			return gitwrite.CommitResult{CommitSHA: "abcdef", Branch: "feat-x", Worktree: "/wt", NoVerify: true}, nil
		},
	})
	cmdBypass.SetOut(&out)
	cmdBypass.SetArgs([]string{"commit", "-m", "fix", "--no-verify", "--reason", "audit"})
	if err := cmdBypass.Execute(); err != nil {
		t.Fatalf("commit bypass execute: %v", err)
	}
	if !strings.Contains(out.String(), "bypassed (audited)") {
		t.Fatalf("expected bypassed hook line:\n%s", out.String())
	}

	// JSON mode success & refusal exit code mapping.
	out.Reset()
	cmdJSON := New(testRuntime(shared.Flags{}), Dependencies{
		Commit: func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			return fullResult, nil
		},
	})
	cmdJSON.SetOut(&out)
	cmdJSON.SetArgs([]string{"commit", "-m", "fix", "--format", "json"})
	if err := cmdJSON.Execute(); err != nil {
		t.Fatalf("commit json execute: %v", err)
	}
	var decoded gitwrite.CommitResult
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || decoded.CommitSHA != fullResult.CommitSHA {
		t.Fatalf("unexpected JSON output: %s err=%v", out.String(), err)
	}

	// JSON mode with Usage refusal -> ExitUsage (2).
	out.Reset()
	usageRefusal := &gitwrite.RefusalError{Code: gitwrite.RefusalInvalidInput, Reason: "missing msg", Usage: true}
	cmdUsage := New(testRuntime(shared.Flags{}), Dependencies{
		Commit: func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			return gitwrite.CommitResult{Refusal: usageRefusal}, usageRefusal
		},
	})
	cmdUsage.SetOut(&out)
	cmdUsage.SetArgs([]string{"commit", "--json"})
	err := cmdUsage.Execute()
	var ce *codedError
	if !errors.As(err, &ce) || ce.code != shared.ExitUsage {
		t.Fatalf("expected ExitUsage, got %v", err)
	}

	// Text mode with findings refusal -> ExitFindings (1), and non-refusal plain error.
	findingsRefusal := &gitwrite.RefusalError{Code: gitwrite.RefusalCanonicalClone, Reason: "canonical"}
	cmdFindings := New(testRuntime(shared.Flags{}), Dependencies{
		Commit: func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			return gitwrite.CommitResult{Refusal: findingsRefusal}, findingsRefusal
		},
	})
	cmdFindings.SetArgs([]string{"commit", "-m", "x"})
	err = cmdFindings.Execute()
	if !errors.As(err, &ce) || ce.code != shared.ExitFindings {
		t.Fatalf("expected ExitFindings, got %v", err)
	}

	cmdPlainErr := New(testRuntime(shared.Flags{}), Dependencies{
		Commit: func(context.Context, gitwrite.CommitRequest) (gitwrite.CommitResult, error) {
			return gitwrite.CommitResult{}, errors.New("boom")
		},
	})
	cmdPlainErr.SetArgs([]string{"commit", "-m", "x"})
	if err := cmdPlainErr.Execute(); err == nil || err.Error() != "boom" {
		t.Fatalf("expected plain error boom, got %v", err)
	}
}

func TestGitPushCLITextQuietJSONAndErrors(t *testing.T) {
	t.Parallel()
	var gotReq gitwrite.PushRequest
	fullResult := gitwrite.PushResult{
		SchemaVersion:       1,
		Worktree:            "/wt/app",
		Branch:              "wb/integration/main/b1",
		Remote:              "origin",
		CommitSHA:           "abcdef1234567890",
		SetUpstream:         true,
		PreflightPassed:     true,
		PreflightDurationMS: 55,
		PreflightChecks:     []gitwrite.PreflightCheckResult{{Name: "go-mod-sum", Status: "passed"}},
		HookRan:             true,
		HookPassed:          true,
		HookDurationMS:      110,
		MergeReceiptUpdated: true,
		MergeReceiptID:      "rcpt-1",
		MergeReceiptPath:    "/home/.wb/reports/worktree-merge/rcpt-1.json",
		CIWait:              &gitwrite.CIWaitSummary{Status: "passed", DurationMS: 3000},
	}

	// Text mode with --wait.
	cmd := New(testRuntime(shared.Flags{ProjectsRoot: "/proj", NonInteractive: true}), Dependencies{
		Push: func(_ context.Context, req gitwrite.PushRequest) (gitwrite.PushResult, error) {
			gotReq = req
			return fullResult, nil
		},
	})
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"push", "/wt/app", "--wait", "--force-with-lease", "--reason", "rebase", "--remote", "origin"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("push text execute: %v", err)
	}
	if gotReq.WorkDir != "/wt/app" || !gotReq.Wait || !gotReq.ForceWithLease || gotReq.Reason != "rebase" || gotReq.Progress == nil {
		t.Fatalf("unexpected push request: %+v", gotReq)
	}
	for _, want := range []string{"pushed abcdef123456 to origin/wb/integration/main/b1 (upstream set)", "preflight: 1 check(s) passed", "pre-push hook: passed", "merge receipt synced: rcpt-1", "ci wait: passed"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in push output:\n%s", want, out.String())
		}
	}

	// Skipped preflight text rendering.
	out.Reset()
	cmdSkip := New(testRuntime(shared.Flags{}), Dependencies{
		Push: func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error) {
			return gitwrite.PushResult{CommitSHA: "123456", Remote: "origin", Branch: "feat", PreflightSkipped: true}, nil
		},
	})
	cmdSkip.SetOut(&out)
	cmdSkip.SetArgs([]string{"push", "--skip-preflight"})
	if err := cmdSkip.Execute(); err != nil {
		t.Fatalf("push skip-preflight execute: %v", err)
	}
	if !strings.Contains(out.String(), "preflight: skipped (recorded)") {
		t.Fatalf("expected skipped preflight line:\n%s", out.String())
	}

	// Quiet mode with and without CIWait.
	out.Reset()
	cmdQuietCI := New(testRuntime(shared.Flags{Quiet: true}), Dependencies{
		Push: func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error) {
			return gitwrite.PushResult{CommitSHA: "abcdef", Remote: "origin", Branch: "feat", CIWait: &gitwrite.CIWaitSummary{Status: "passed"}}, nil
		},
	})
	cmdQuietCI.SetOut(&out)
	cmdQuietCI.SetArgs([]string{"push", "--wait"})
	if err := cmdQuietCI.Execute(); err != nil {
		t.Fatalf("push quiet ci execute: %v", err)
	}
	if strings.TrimSpace(out.String()) != "pushed abcdef to origin/feat (ci: passed)" {
		t.Fatalf("unexpected quiet ci output: %q", out.String())
	}

	out.Reset()
	cmdQuietPlain := New(testRuntime(shared.Flags{Quiet: true}), Dependencies{
		Push: func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error) {
			return gitwrite.PushResult{CommitSHA: "abcdef", Remote: "origin", Branch: "feat"}, nil
		},
	})
	cmdQuietPlain.SetOut(&out)
	cmdQuietPlain.SetArgs([]string{"push"})
	if err := cmdQuietPlain.Execute(); err != nil {
		t.Fatalf("push quiet execute: %v", err)
	}
	if strings.TrimSpace(out.String()) != "pushed abcdef to origin/feat" {
		t.Fatalf("unexpected quiet output: %q", out.String())
	}

	// JSON mode success and refusal error.
	out.Reset()
	cmdJSON := New(testRuntime(shared.Flags{}), Dependencies{
		Push: func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error) {
			return fullResult, nil
		},
	})
	cmdJSON.SetOut(&out)
	cmdJSON.SetArgs([]string{"push", "--format", "json"})
	if err := cmdJSON.Execute(); err != nil {
		t.Fatalf("push json execute: %v", err)
	}
	var decoded gitwrite.PushResult
	if err := json.Unmarshal(out.Bytes(), &decoded); err != nil || !decoded.MergeReceiptUpdated {
		t.Fatalf("unexpected push json: %s err=%v", out.String(), err)
	}

	out.Reset()
	refusal := &gitwrite.RefusalError{Code: gitwrite.RefusalProtectedBranch, Reason: "protected"}
	cmdPushErr := New(testRuntime(shared.Flags{}), Dependencies{
		Push: func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error) {
			return gitwrite.PushResult{Refusal: refusal}, refusal
		},
	})
	cmdPushErr.SetOut(&out)
	cmdPushErr.SetArgs([]string{"push", "--json"})
	err := cmdPushErr.Execute()
	var ce *codedError
	if !errors.As(err, &ce) || ce.code != shared.ExitFindings {
		t.Fatalf("expected ExitFindings for json refusal, got %v", err)
	}

	cmdTextErr := New(testRuntime(shared.Flags{}), Dependencies{
		Push: func(context.Context, gitwrite.PushRequest) (gitwrite.PushResult, error) {
			return gitwrite.PushResult{Refusal: refusal}, refusal
		},
	})
	cmdTextErr.SetArgs([]string{"push"})
	err = cmdTextErr.Execute()
	if !errors.As(err, &ce) || ce.code != shared.ExitFindings {
		t.Fatalf("expected ExitFindings for text refusal, got %v", err)
	}
}
