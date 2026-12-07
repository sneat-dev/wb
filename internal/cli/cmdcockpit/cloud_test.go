package cmdcockpit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/api/cockpit"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/cockpitcloud"
)

var cloudNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func runCloud(t *testing.T, deps Dependencies, args ...string) (string, string, error) {
	t.Helper()
	if deps.IsTerminal == nil {
		deps.IsTerminal = func(any) bool { return false }
	}
	deps.Cloud.Now = func() time.Time { return cloudNow }
	runtime := shared.Runtime{
		Flags:     func() shared.Flags { return shared.Flags{ProjectsRoot: "/projects"} },
		ExitError: func(code int, message string) error { return &testCodedError{code: code, message: message} },
	}
	command := New(runtime, deps)
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetIn(strings.NewReader("piped"))
	command.SetArgs(args)
	err := command.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

func TestConnectPassesFlagsAndRendersTheResult(t *testing.T) {
	t.Parallel()
	var got cockpitcloud.ConnectRequest
	deps := Dependencies{IsTerminal: func(any) bool { return true }, Cloud: CloudOperations{
		Connect: func(_ context.Context, request cockpitcloud.ConnectRequest) (cockpitcloud.ConnectResult, error) {
			got = request
			_, _ = io.WriteString(request.Notice, "open the address\n")
			return cockpitcloud.ConnectResult{Machine: "macbook", CockpitURL: "https://cockpit.sneat.dev", PersonalSpaceID: "p1",
				Shares: []cockpit.Share{{SpaceID: "team1", Level: cockpit.ShareFull, State: cockpit.SharePending}}, Detail: cockpit.LevelFull,
				CredentialFile: "/c/cockpit.token", TaskKeyID: "abcd", TaskKeyCreated: true, ConfigPath: "/c/wb.yaml", DaemonRestarted: true}, nil
		},
	}}
	stdout, stderr, err := runCloud(t, deps, "connect", "--detail", "full", "--space", "team1", "--machine", "macbook",
		"--url", "https://cockpit.example", "--no-browser", "--no-restart", "--task-key-stdin")
	if err != nil {
		t.Fatal(err)
	}
	if got.ProjectsRoot != "/projects" || got.Detail != cockpit.LevelFull || !got.DetailChanged || got.SpaceHint != "team1" ||
		got.Machine != "macbook" || got.CockpitURL != "https://cockpit.example" || !got.NoBrowser || !got.NoRestart || !got.TaskKeyStdin || !got.CanOpen {
		t.Fatalf("request = %+v", got)
	}
	if piped, _ := io.ReadAll(got.Input); string(piped) != "piped" {
		t.Fatalf("stdin is passed through, got %q", piped)
	}
	if !strings.Contains(stdout, "team1 (full, pending)") || !strings.Contains(stdout, "abcd (new)") || !strings.Contains(stderr, "open the address") {
		t.Fatalf("stdout %q stderr %q", stdout, stderr)
	}
	stdout, _, _ = runCloud(t, deps, "connect", "--json")
	var decoded cockpitcloud.ConnectResult
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil || decoded.Machine != "macbook" {
		t.Fatalf("json = %q", stdout)
	}
	if got.DetailChanged {
		t.Fatal("--detail is changed only when given")
	}
}

func TestConnectRendersADetailChangeAndPassesErrors(t *testing.T) {
	t.Parallel()
	detailOnly := Dependencies{Cloud: CloudOperations{Connect: func(context.Context, cockpitcloud.ConnectRequest) (cockpitcloud.ConnectResult, error) {
		return cockpitcloud.ConnectResult{DetailOnly: true, Detail: cockpit.LevelFull, ConfigPath: "/c/wb.yaml"}, nil
	}}}
	if stdout, _, err := runCloud(t, detailOnly, "connect", "--detail", "full"); err != nil || !strings.Contains(stdout, "Cockpit detail is now full") || !strings.Contains(stdout, "run wb daemon restart") {
		t.Fatalf("detail change = %q, %v", stdout, err)
	}
	failing := Dependencies{Cloud: CloudOperations{Connect: func(context.Context, cockpitcloud.ConnectRequest) (cockpitcloud.ConnectResult, error) {
		return cockpitcloud.ConnectResult{}, &testCodedError{code: 1, message: "denied"}
	}}}
	if _, _, err := runCloud(t, failing, "connect"); testExitCode(err) != 1 {
		t.Fatalf("error = %v", err)
	}
	if _, _, err := runCloud(t, failing, "connect", "extra"); err == nil {
		t.Fatal("connect takes no arguments")
	}
}

func TestStatusExitsOneOnFindings(t *testing.T) {
	t.Parallel()
	at := cloudNow.Add(-90 * time.Second)
	cases := []struct {
		name   string
		result cockpitcloud.StatusResult
		code   int
		want   []string
	}{
		{"not connected", cockpitcloud.StatusResult{Fix: "wb cockpit connect"}, 1, []string{"Not connected", "wb cockpit connect"}},
		{"healthy", cockpitcloud.StatusResult{Connected: true, CockpitURL: "https://cockpit.sneat.dev", Machine: "macbook", MachineID: "m1", Detail: cockpit.LevelRepositories,
			PersonalSpaceID: "p1", Shares: []cockpit.Share{{SpaceID: "team1", Level: cockpit.ShareSummary, State: cockpit.ShareActive}},
			LastSnapshotAt: &at}, 0, []string{"machine     macbook (m1)", "team1 (summary, active)", "published   1m30s ago", "heartbeat   never"}},
		{"revoked", cockpitcloud.StatusResult{Connected: true, MachineID: "m1", CockpitError: cockpit.ErrorRevoked, Fix: "wb cockpit connect"}, 1, []string{"machine     m1", "cockpit_error  revoked", "fix         wb cockpit connect"}},
		{"unreachable", cockpitcloud.StatusResult{Connected: true, CockpitError: cockpit.ErrorUnreachable}, 1, []string{"cockpit_error  unreachable"}},
		{"paused", cockpitcloud.StatusResult{Connected: true, Machine: "macbook", Paused: true}, 0, []string{"machine     macbook\n", "publishing  paused"}},
		{"local problem", cockpitcloud.StatusResult{Connected: true, Problem: "the credential file is bad", Fix: "chmod 600 x"}, 1, []string{"problem     the credential file is bad", "fix         chmod 600 x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			deps := Dependencies{Cloud: CloudOperations{Status: func(context.Context) (cockpitcloud.StatusResult, error) { return tc.result, nil }}}
			stdout, _, err := runCloud(t, deps, "status")
			if testExitCode(err) != tc.code {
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
	jsonOps := Dependencies{Cloud: CloudOperations{Status: func(context.Context) (cockpitcloud.StatusResult, error) {
		return cockpitcloud.StatusResult{Connected: true}, nil
	}}}
	if stdout, _, err := runCloud(t, jsonOps, "status", "--format", "json"); err != nil || !strings.Contains(stdout, `"connected":true`) {
		t.Fatalf("json = %q, %v", stdout, err)
	}
	failing := Dependencies{Cloud: CloudOperations{Status: func(context.Context) (cockpitcloud.StatusResult, error) {
		return cockpitcloud.StatusResult{}, &testCodedError{code: 2}
	}}}
	if _, _, err := runCloud(t, failing, "status"); testExitCode(err) != 2 {
		t.Fatalf("error = %v", err)
	}
}

func TestDisconnectExitsOneWhenCockpitCouldNotRevoke(t *testing.T) {
	t.Parallel()
	for _, revoked := range []bool{true, false} {
		var noRestart bool
		deps := Dependencies{Cloud: CloudOperations{Disconnect: func(_ context.Context, root string, skip bool) (cockpitcloud.DisconnectResult, error) {
			noRestart = skip
			return cockpitcloud.DisconnectResult{Revoked: revoked, CredentialFile: "/c/cockpit.token", ConfigPath: "/c/wb.yaml"}, nil
		}}}
		stdout, _, err := runCloud(t, deps, "disconnect", "--no-restart")
		if (testExitCode(err) == 1) == revoked || !noRestart || !strings.Contains(stdout, "Disconnected from Cockpit") {
			t.Fatalf("revoked=%t: %q, %v", revoked, stdout, err)
		}
	}
	jsonOps := Dependencies{Cloud: CloudOperations{Disconnect: func(context.Context, string, bool) (cockpitcloud.DisconnectResult, error) {
		return cockpitcloud.DisconnectResult{Revoked: true}, nil
	}}}
	if stdout, _, err := runCloud(t, jsonOps, "disconnect", "--json"); err != nil || !strings.Contains(stdout, `"revoked":true`) {
		t.Fatalf("json = %q, %v", stdout, err)
	}
	failing := Dependencies{Cloud: CloudOperations{Disconnect: func(context.Context, string, bool) (cockpitcloud.DisconnectResult, error) {
		return cockpitcloud.DisconnectResult{}, &testCodedError{code: 1}
	}}}
	if _, _, err := runCloud(t, failing, "disconnect"); testExitCode(err) != 1 {
		t.Fatalf("error = %v", err)
	}
}

func TestTaskKeyExportTellsTheOperationWhetherStdoutIsATerminal(t *testing.T) {
	t.Parallel()
	var terminal bool
	deps := Dependencies{IsTerminal: func(any) bool { return true }, Cloud: CloudOperations{
		ExportTaskKey: func(out io.Writer, isTerminal bool) error {
			terminal = isTerminal
			_, err := io.WriteString(out, "key\n")
			return err
		},
	}}
	if stdout, _, err := runCloud(t, deps, "task-key", "export"); err != nil || !terminal || stdout != "key\n" {
		t.Fatalf("export = %q, %v, terminal %t", stdout, err, terminal)
	}
}

func TestCloudOutputFailuresAreReported(t *testing.T) {
	t.Parallel()
	deps := Dependencies{IsTerminal: func(any) bool { return false }, Cloud: CloudOperations{
		Now: func() time.Time { return cloudNow },
		Status: func(context.Context) (cockpitcloud.StatusResult, error) {
			return cockpitcloud.StatusResult{Connected: true}, nil
		},
		Disconnect: func(context.Context, string, bool) (cockpitcloud.DisconnectResult, error) {
			return cockpitcloud.DisconnectResult{Revoked: true}, nil
		},
	}}
	runtime := shared.Runtime{Flags: func() shared.Flags { return shared.Flags{} }, ExitError: func(code int, message string) error { return &testCodedError{code, message} }}
	for _, verb := range []string{"status", "disconnect"} {
		command := New(runtime, deps)
		command.SetOut(cockpitFailingWriter{})
		command.SetErr(io.Discard)
		command.SetArgs([]string{verb})
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "closed pipe") && !strings.Contains(err.Error(), "stdout closed") {
			t.Errorf("%s with a broken stdout = %v", verb, err)
		}
	}
}

func TestPushPublishesThroughTheOperationAndRendersIt(t *testing.T) {
	t.Parallel()
	var root string
	deps := Dependencies{Cloud: CloudOperations{Push: func(_ context.Context, projectsRoot string) (cockpitcloud.PushResult, error) {
		root = projectsRoot
		return cockpitcloud.PushResult{CockpitURL: "https://cockpit.sneat.dev", Detail: cockpit.LevelRepositories, Hash: "sha256:ab", Heartbeat: false}, nil
	}}}
	stdout, _, err := runCloud(t, deps, "push")
	if err != nil || root != "/projects" || !strings.Contains(stdout, "sha256:ab") || !strings.Contains(stdout, "the daemon will retry") {
		t.Fatalf("push = %q, %v", stdout, err)
	}
	if stdout, _, _ := runCloud(t, deps, "push", "--json"); !strings.Contains(stdout, `"hash":"sha256:ab"`) {
		t.Fatalf("json = %q", stdout)
	}
	warned := Dependencies{Cloud: CloudOperations{Push: func(context.Context, string) (cockpitcloud.PushResult, error) {
		return cockpitcloud.PushResult{Detail: cockpit.LevelFull, Hash: "sha256:cd", Heartbeat: true, Warnings: []string{"task key unusable"}}, nil
	}}}
	if stdout, _, err := runCloud(t, warned, "push"); err != nil || !strings.Contains(stdout, "  warning     task key unusable\n") {
		t.Fatalf("a push warning is shown: %q, %v", stdout, err)
	}
	failing := Dependencies{Cloud: CloudOperations{Push: func(context.Context, string) (cockpitcloud.PushResult, error) {
		return cockpitcloud.PushResult{}, &testCodedError{code: 1}
	}}}
	if _, _, err := runCloud(t, failing, "push"); testExitCode(err) != 1 {
		t.Fatalf("error = %v", err)
	}
}
