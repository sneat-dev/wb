package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/session"
)

func TestMsgIsolatedPilotRequiresOptInKeyAndRegisteredProcessBeforeOpeningBoard(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root := newPilotTestRoot(t)
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".wb", "messageboard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "board.sqlite")
	t.Setenv("WB_MESSAGEBOARD_PILOT_ROOT", "")
	t.Setenv(messageboardPilotKeyEnv, "")
	for _, tc := range []struct {
		selected, key, want string
	}{
		{"", "", "WB_MESSAGEBOARD_PILOT_ROOT"},
		{root, "bad key", messageboardPilotKeyEnv},
		{root, strings.Repeat("12", 32), "live registered ancestor"},
	} {
		t.Setenv("WB_MESSAGEBOARD_PILOT_ROOT", tc.selected)
		t.Setenv(messageboardPilotKeyEnv, tc.key)
		result := runMsgInProcess("msg", "inbox", "--projects-root", root, "--format", "json")
		if result.exitCode == exitOK || !strings.Contains(result.stderr, tc.want) {
			t.Fatalf("pilot opening refusal = %+v, want %q", result, tc.want)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("board created while refusing authorization: %v", err)
		}
	}
	sessions := filepath.Join(root, ".wb", session.DirName)
	if _, err := session.Register(sessions, session.Record{PID: os.Getpid(), WBSessionID: "wbs-cli-fixture"}); err != nil {
		t.Fatal(err)
	}
	result := runMsgInProcess("msg", "inbox", "--projects-root", root, "--format", "json")
	if result.exitCode != exitOK || !strings.Contains(result.stdout, `"status":"empty"`) || !strings.Contains(result.stdout, `"cursor":`) {
		t.Fatalf("authorized empty board = %+v", result)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("authorized board not opened with owner-only permissions: %v, %v", info, err)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	result = runMsgInProcess("msg", "inbox", "--projects-root", root, "--format", "json")
	if result.exitCode == exitOK || !strings.Contains(result.stderr, "private regular file") {
		t.Fatalf("shared-readable local board accepted: %+v", result)
	}
}

func TestMsgSharedFixtureRefusesLocalBroadcastBeforeConnecting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root := newPilotTestRoot(t)
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Register(filepath.Join(root, ".wb", session.DirName), session.Record{PID: os.Getpid(), WBSessionID: "wbs-shared-cli-test"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fixture.json")
	t.Setenv("WB_MESSAGEBOARD_SHARED_PILOT", path)
	for _, test := range []struct{ url, want string }{
		{"https://example.invalid", "invalid messageboard request"},
		{"http://127.0.0.1:31123", "unavailable on the isolated shared MessageBoard"},
	} {
		data := fmt.Sprintf(`{"board":"fixture","base_url":%q,"space_id":"synthetic","session_id":"wbs-shared-cli-test","token":"test-only-token"}`, test.url)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		result := runMsgInProcess("msg", "send", "--projects-root", root, "--board", "fixture", "--to-worktree", ".", "private local message")
		if result.exitCode == exitOK || !strings.Contains(result.stderr, test.want) || strings.Contains(result.stderr, "test-only-token") {
			t.Fatalf("shared route did not fail before network dispatch: %+v", result)
		}
	}
}

func runMsgInProcess(args ...string) smokeResult {
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return smokeResult{stdout: stdout.String(), stderr: stderr.String(), exitCode: code}
}

// newPilotTestRoot uses the real system temporary directory. Caller-selected
// TMPDIR is not an authority for the pilot's isolation boundary.
func newPilotTestRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "wb-messageboard-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove isolated pilot test root: %v", err)
		}
	})
	actual, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return actual
}
