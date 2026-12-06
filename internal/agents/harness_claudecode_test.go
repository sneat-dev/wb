package agents

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestClaudeCodeLaunchKeepsTaskOnStdinAndPreservesPermissionModes(t *testing.T) {
	t.Parallel()
	adapter, err := HarnessFor(HarnessClaudeCode)
	if err != nil || adapter.Name() != HarnessClaudeCode {
		t.Fatalf("adapter: %v %v", adapter, err)
	}
	if got := HarnessCapabilityFor(HarnessClaudeCode); got != EffortConfig {
		t.Fatalf("capability = %q, want %q", got, EffortConfig)
	}
	caps := adapter.Capabilities()
	if !caps.JSONEvents || caps.TaskDelivery != TaskDeliveryStdin || caps.TokenUsage != UsageFromEvents || caps.Cost != CostHarnessEstimated || caps.Effort != EffortConfig || caps.Credential != CredentialHarnessStore || caps.Isolation != IsolationUserHome {
		t.Fatalf("capabilities = %+v", caps)
	}

	launch := Launch{
		WorktreeDir: t.TempDir(),
		Model:       "claude-sonnet-4-6",
		Effort:      "high",
		Task:        "private task\nwith exact bytes",
	}
	prepared, err := adapter.Prepare(launch)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(prepared.Argv, " ")
	for _, required := range []string{"--print", "--output-format stream-json", "--verbose", "--no-session-persistence", "--permission-mode acceptEdits", "--model claude-sonnet-4-6", "--effort high"} {
		if !strings.Contains(joined, required) {
			t.Errorf("missing %q in %v", required, prepared.Argv)
		}
	}
	if strings.Contains(joined, launch.Task) || strings.Contains(joined, "dangerously-skip-permissions") || prepared.Stdin != launch.Task || !prepared.SplitStderr {
		t.Fatalf("unsafe launch: %+v", prepared)
	}

	// Read-only launches use plan mode and omit --effort when unset.
	launch.ReadOnly = true
	launch.Effort = ""
	readOnlyPrepared, err := adapter.Prepare(launch)
	if err != nil {
		t.Fatal(err)
	}
	roJoined := strings.Join(readOnlyPrepared.Argv, " ")
	if !strings.Contains(roJoined, "--permission-mode plan") || strings.Contains(roJoined, "--effort") {
		t.Fatalf("read-only argv = %v", readOnlyPrepared.Argv)
	}

	for _, invalid := range []Launch{
		{Model: "m", Task: "t"},
		{WorktreeDir: t.TempDir(), Task: "t"},
		{WorktreeDir: t.TempDir(), Model: "m"},
	} {
		if _, err := adapter.Prepare(invalid); err == nil {
			t.Fatalf("accepted invalid launch %+v", invalid)
		}
	}
}

func TestClaudeCodeSummaryParsesUsageCostToolsAndErrorsHonestly(t *testing.T) {
	t.Parallel()
	stream := strings.Join([]string{
		"non-json diagnostic line",
		`{"type":"assistant"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Working on it"},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}},{"type":"tool_use","name":"Edit","input":{}}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"All tests pass.","total_cost_usd":0.042,"usage":{"input_tokens":120,"output_tokens":45,"cache_read_input_tokens":80,"cache_creation_input_tokens":10}}`,
	}, "\n")

	adapter := claudeCodeHarness{}
	summary := adapter.Summarize(strings.NewReader(stream))
	if !summary.TurnCompleted || summary.TurnFailed || summary.FinalMessage != "All tests pass." || summary.ToolCalls != 2 {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.Tokens == nil || *summary.Tokens.Input != 120 || *summary.Tokens.Output != 45 || *summary.Tokens.CacheRead != 80 || *summary.Tokens.CacheWrite != 10 {
		t.Fatalf("tokens = %+v", summary.Tokens)
	}
	if summary.CostUSD == nil || *summary.CostUSD != 0.042 || summary.CostNote != "" {
		t.Fatalf("cost = %v note=%q", summary.CostUSD, summary.CostNote)
	}

	actions := adapter.Actions(strings.NewReader(stream), 1)
	if len(actions) != 1 || actions[0] != "called tool Edit" {
		t.Fatalf("actions(1) = %#v", actions)
	}
	actions = adapter.Actions(strings.NewReader(stream), 5)
	if len(actions) != 2 || actions[0] != "ran: go test ./..." {
		t.Fatalf("actions(5) = %#v", actions)
	}
	if actions := adapter.Actions(strings.NewReader(stream), 0); len(actions) != 0 {
		t.Fatalf("actions(0) = %#v", actions)
	}

	// Subscription zero-cost run: never fabricates $0; sets honest CostNote and falls back to lastText.
	subStream := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Fallback final text"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"","total_cost_usd":0,"usage":{"input_tokens":50,"output_tokens":20}}`,
	}, "\n")
	sub := adapter.Summarize(strings.NewReader(subStream))
	if !sub.TurnCompleted || sub.FinalMessage != "Fallback final text" || sub.CostUSD != nil || !strings.Contains(sub.CostNote, "subscription plan") {
		t.Fatalf("subscription summary = %+v", sub)
	}

	// Failed result event.
	failed := adapter.Summarize(strings.NewReader(`{"type":"result","subtype":"error_max_turns","is_error":true,"result":"hit turn limit"}`))
	if failed.TurnCompleted || !failed.TurnFailed || len(failed.Diagnostics) != 1 || !strings.Contains(failed.Diagnostics[0], "error_max_turns") {
		t.Fatalf("failed result = %+v", failed)
	}

	// Top-level error event & malformed JSON line.
	errStream := "{malformed\n" + `{"type":"error","error":{"type":"rate_limit","message":"slow down"}}`
	errored := adapter.Summarize(strings.NewReader(errStream))
	if !errored.TurnFailed || errored.TurnCompleted || errored.MalformedLines != 1 || len(errored.Diagnostics) != 1 || errored.Diagnostics[0] != "rate_limit: slow down" {
		t.Fatalf("errored = %+v", errored)
	}
	errActions := adapter.Actions(strings.NewReader(errStream), 5)
	if len(errActions) != 1 || errActions[0] != "error: rate_limit: slow down" {
		t.Fatalf("errActions = %#v", errActions)
	}

	// Scanner read error.
	if readErr := adapter.Summarize(failingClaudeReader{}); !readErr.TurnFailed || readErr.TurnCompleted || len(readErr.Diagnostics) != 1 {
		t.Fatalf("scanner error = %+v", readErr)
	}
}

type failingClaudeReader struct{}

func (failingClaudeReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestClaudeCodeProfilesAndPreflight(t *testing.T) {
	t.Parallel()
	config := Config{Profiles: map[string]Profile{"cc": {Harness: HarnessClaudeCode, Model: "claude-sonnet-4-6", Effort: "xhigh"}}}
	resolved, err := config.Resolve("cc")
	if err != nil || resolved.Provider != "" || resolved.Harness != HarnessClaudeCode {
		t.Fatalf("resolve = %+v %v", resolved, err)
	}
	if _, err := config.resolveProfile("bad", Profile{Harness: HarnessClaudeCode, Model: "m", Provider: "anthropic"}); err == nil {
		t.Fatal("accepted explicit provider on claude-code")
	}

	deps := PreflightDeps{
		LookPath: func(name string) (string, error) {
			if name != "claude" {
				t.Errorf("executable = %q, want claude", name)
			}
			return "/usr/local/bin/claude", nil
		},
		Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if args[0] == "--help" {
				return []byte("--print --output-format --verbose --no-session-persistence --permission-mode --model --effort"), nil
			}
			return []byte("2.1.0 (Claude Code)\n"), nil
		},
	}
	if err := Preflight(context.Background(), resolved, deps); err != nil {
		t.Fatal(err)
	}
	if got := DetectVersion(context.Background(), HarnessClaudeCode, deps); got != "2.1.0 (Claude Code)" {
		t.Fatalf("version = %q", got)
	}

	deps.Run = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("probe failed") }
	if err := Preflight(context.Background(), resolved, deps); err == nil {
		t.Fatal("ignored probe failure")
	}
	deps.Run = func(context.Context, string, ...string) ([]byte, error) { return []byte("old cli"), nil }
	if err := Preflight(context.Background(), resolved, deps); err == nil {
		t.Fatal("accepted missing claude-code capabilities")
	}
}
