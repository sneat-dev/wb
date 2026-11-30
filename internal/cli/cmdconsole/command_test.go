package cmdconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/api/console"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/consolerun"
)

type exit struct {
	code    int
	message string
}

func (e *exit) Error() string { return e.message }

var now = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func run(t *testing.T, operations Operations, args ...string) (string, string, error) {
	t.Helper()
	if operations.IsTerminal == nil {
		operations.IsTerminal = func(any) bool { return false }
	}
	operations.Now = func() time.Time { return now }
	runtime := shared.Runtime{
		Flags:     func() shared.Flags { return shared.Flags{ProjectsRoot: "/projects"} },
		ExitError: func(code int, message string) error { return &exit{code: code, message: message} },
	}
	command := New(runtime, operations)
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetIn(strings.NewReader("piped"))
	command.SetArgs(args)
	err := command.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

func code(err error) int {
	var e *exit
	if errors.As(err, &e) {
		return e.code
	}
	return 0
}

func TestConnectPassesFlagsAndRendersTheResult(t *testing.T) {
	t.Parallel()
	var got consolerun.ConnectRequest
	operations := Operations{IsTerminal: func(any) bool { return true },
		Connect: func(_ context.Context, request consolerun.ConnectRequest) (consolerun.ConnectResult, error) {
			got = request
			_, _ = io.WriteString(request.Notice, "open the address\n")
			return consolerun.ConnectResult{Machine: "macbook", ConsoleURL: "https://console.sneat.dev", PersonalSpaceID: "p1",
				Shares: []console.Share{{SpaceID: "team1", Level: console.ShareFull, State: console.SharePending}}, Detail: console.LevelFull,
				CredentialFile: "/c/console.token", TaskKeyID: "abcd", TaskKeyCreated: true, ConfigPath: "/c/wb.yaml", DaemonRestarted: true}, nil
		}}
	stdout, stderr, err := run(t, operations, "connect", "--detail", "full", "--space", "team1", "--machine", "macbook",
		"--console", "https://console.example", "--no-browser", "--no-restart", "--task-key-stdin")
	if err != nil {
		t.Fatal(err)
	}
	if got.ProjectsRoot != "/projects" || got.Detail != console.LevelFull || !got.DetailChanged || got.SpaceHint != "team1" ||
		got.Machine != "macbook" || got.ConsoleURL != "https://console.example" || !got.NoBrowser || !got.NoRestart || !got.TaskKeyStdin || !got.CanOpen {
		t.Fatalf("request = %+v", got)
	}
	if piped, _ := io.ReadAll(got.Input); string(piped) != "piped" {
		t.Fatalf("stdin is passed through, got %q", piped)
	}
	if !strings.Contains(stdout, "team1 (full, pending)") || !strings.Contains(stdout, "abcd (new)") || !strings.Contains(stderr, "open the address") {
		t.Fatalf("stdout %q stderr %q", stdout, stderr)
	}
	stdout, _, _ = run(t, operations, "connect", "--json")
	var decoded consolerun.ConnectResult
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil || decoded.Machine != "macbook" {
		t.Fatalf("json = %q", stdout)
	}
	if got.DetailChanged {
		t.Fatal("--detail is changed only when given")
	}
}

func TestConnectRendersADetailChangeAndPassesErrors(t *testing.T) {
	t.Parallel()
	detailOnly := Operations{Connect: func(context.Context, consolerun.ConnectRequest) (consolerun.ConnectResult, error) {
		return consolerun.ConnectResult{DetailOnly: true, Detail: console.LevelFull, ConfigPath: "/c/wb.yaml"}, nil
	}}
	if stdout, _, err := run(t, detailOnly, "connect", "--detail", "full"); err != nil || !strings.Contains(stdout, "Console detail is now full") || !strings.Contains(stdout, "run wb daemon restart") {
		t.Fatalf("detail change = %q, %v", stdout, err)
	}
	failing := Operations{Connect: func(context.Context, consolerun.ConnectRequest) (consolerun.ConnectResult, error) {
		return consolerun.ConnectResult{}, &exit{code: 1, message: "denied"}
	}}
	if _, _, err := run(t, failing, "connect"); code(err) != 1 {
		t.Fatalf("error = %v", err)
	}
	if _, _, err := run(t, failing, "connect", "extra"); err == nil {
		t.Fatal("connect takes no arguments")
	}
}

func TestStatusExitsOneOnFindings(t *testing.T) {
	t.Parallel()
	at := now.Add(-90 * time.Second)
	cases := []struct {
		name   string
		result consolerun.StatusResult
		code   int
		want   []string
	}{
		{"not connected", consolerun.StatusResult{Fix: "wb console connect"}, 1, []string{"Not connected", "wb console connect"}},
		{"healthy", consolerun.StatusResult{Connected: true, ConsoleURL: "https://console.sneat.dev", Machine: "macbook", MachineID: "m1", Detail: console.LevelRepositories,
			PersonalSpaceID: "p1", Shares: []console.Share{{SpaceID: "team1", Level: console.ShareSummary, State: console.ShareActive}},
			LastSnapshotAt: &at}, 0, []string{"machine     macbook (m1)", "team1 (summary, active)", "published   1m30s ago", "heartbeat   never"}},
		{"revoked", consolerun.StatusResult{Connected: true, MachineID: "m1", ConsoleError: console.ErrorRevoked, Fix: "wb console connect"}, 1, []string{"machine     m1", "console_error  revoked", "fix         wb console connect"}},
		{"unreachable", consolerun.StatusResult{Connected: true, ConsoleError: console.ErrorUnreachable}, 1, []string{"console_error  unreachable"}},
		{"paused", consolerun.StatusResult{Connected: true, Machine: "macbook", Paused: true}, 0, []string{"machine     macbook\n", "publishing  paused"}},
		{"local problem", consolerun.StatusResult{Connected: true, Problem: "the credential file is bad", Fix: "chmod 600 x"}, 1, []string{"problem     the credential file is bad", "fix         chmod 600 x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			operations := Operations{Status: func(context.Context) (consolerun.StatusResult, error) { return tc.result, nil }}
			stdout, _, err := run(t, operations, "status")
			if code(err) != tc.code {
				t.Fatalf("exit = %v", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(stdout, want) {
					t.Errorf("stdout lacks %q:\n%s", want, stdout)
				}
			}
			if tc.name == "unreachable" && strings.Contains(stdout, "fix") {
				t.Error("no fix line without a fix")
			}
		})
	}
	jsonOps := Operations{Status: func(context.Context) (consolerun.StatusResult, error) {
		return consolerun.StatusResult{Connected: true}, nil
	}}
	if stdout, _, err := run(t, jsonOps, "status", "--format", "json"); err != nil || !strings.Contains(stdout, `"connected":true`) {
		t.Fatalf("json = %q, %v", stdout, err)
	}
	failing := Operations{Status: func(context.Context) (consolerun.StatusResult, error) {
		return consolerun.StatusResult{}, &exit{code: 2}
	}}
	if _, _, err := run(t, failing, "status"); code(err) != 2 {
		t.Fatalf("error = %v", err)
	}
}

func TestDisconnectExitsOneWhenConsoleCouldNotRevoke(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{true, false} {
		var noRestart bool
		operations := Operations{Disconnect: func(_ context.Context, root string, skip bool) (consolerun.DisconnectResult, error) {
			noRestart = skip
			return consolerun.DisconnectResult{Revoked: revoked, CredentialFile: "/c/console.token", ConfigPath: "/c/wb.yaml"}, nil
		}}
		stdout, _, err := run(t, operations, "disconnect", "--no-restart")
		if (code(err) == 1) == revoked || !noRestart || !strings.Contains(stdout, "Disconnected from Console") {
			t.Fatalf("revoked=%t: %q, %v", revoked, stdout, err)
		}
	}
	jsonOps := Operations{Disconnect: func(context.Context, string, bool) (consolerun.DisconnectResult, error) {
		return consolerun.DisconnectResult{Revoked: true}, nil
	}}
	if stdout, _, err := run(t, jsonOps, "disconnect", "--json"); err != nil || !strings.Contains(stdout, `"revoked":true`) {
		t.Fatalf("json = %q, %v", stdout, err)
	}
	failing := Operations{Disconnect: func(context.Context, string, bool) (consolerun.DisconnectResult, error) {
		return consolerun.DisconnectResult{}, &exit{code: 1}
	}}
	if _, _, err := run(t, failing, "disconnect"); code(err) != 1 {
		t.Fatalf("error = %v", err)
	}
}

func TestTaskKeyExportTellsTheOperationWhetherStdoutIsATerminal(t *testing.T) {
	t.Parallel()
	var terminal bool
	operations := Operations{IsTerminal: func(any) bool { return true }, ExportTaskKey: func(out io.Writer, isTerminal bool) error {
		terminal = isTerminal
		_, err := io.WriteString(out, "key\n")
		return err
	}}
	if stdout, _, err := run(t, operations, "task-key", "export"); err != nil || !terminal || stdout != "key\n" {
		t.Fatalf("export = %q, %v, terminal %t", stdout, err, terminal)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("closed pipe") }

func TestOutputFailuresAreReported(t *testing.T) {
	t.Parallel()
	operations := Operations{IsTerminal: func(any) bool { return false }, Now: func() time.Time { return now },
		Status: func(context.Context) (consolerun.StatusResult, error) {
			return consolerun.StatusResult{Connected: true}, nil
		},
		Disconnect: func(context.Context, string, bool) (consolerun.DisconnectResult, error) {
			return consolerun.DisconnectResult{Revoked: true}, nil
		}}
	runtime := shared.Runtime{Flags: func() shared.Flags { return shared.Flags{} }, ExitError: func(code int, message string) error { return &exit{code, message} }}
	for _, verb := range []string{"status", "disconnect"} {
		command := New(runtime, operations)
		command.SetOut(brokenWriter{})
		command.SetErr(io.Discard)
		command.SetArgs([]string{verb})
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "closed pipe") {
			t.Errorf("%s with a broken stdout = %v", verb, err)
		}
	}
}

func TestPushPublishesThroughTheOperationAndRendersIt(t *testing.T) {
	t.Parallel()
	var root string
	operations := Operations{Push: func(_ context.Context, projectsRoot string) (consolerun.PushResult, error) {
		root = projectsRoot
		return consolerun.PushResult{ConsoleURL: "https://console.sneat.dev", Detail: console.LevelRepositories, Hash: "sha256:ab", Heartbeat: false}, nil
	}}
	stdout, _, err := run(t, operations, "push")
	if err != nil || root != "/projects" || !strings.Contains(stdout, "sha256:ab") || !strings.Contains(stdout, "the daemon will retry") {
		t.Fatalf("push = %q, %v", stdout, err)
	}
	if stdout, _, _ := run(t, operations, "push", "--json"); !strings.Contains(stdout, `"hash":"sha256:ab"`) {
		t.Fatalf("json = %q", stdout)
	}
	warned := Operations{Push: func(context.Context, string) (consolerun.PushResult, error) {
		return consolerun.PushResult{Detail: console.LevelFull, Hash: "sha256:cd", Heartbeat: true, Warnings: []string{"task key unusable"}}, nil
	}}
	if stdout, _, err := run(t, warned, "push"); err != nil || !strings.Contains(stdout, "  warning     task key unusable\n") {
		t.Fatalf("a push warning is shown: %q, %v", stdout, err)
	}
	failing := Operations{Push: func(context.Context, string) (consolerun.PushResult, error) {
		return consolerun.PushResult{}, &exit{code: 1}
	}}
	if _, _, err := run(t, failing, "push"); code(err) != 1 {
		t.Fatalf("error = %v", err)
	}
}
