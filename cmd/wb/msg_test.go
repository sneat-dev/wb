package main

import (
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
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
		result := runWB(t, "msg", "inbox", "--projects-root", root, "--format", "json")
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
	result := runWB(t, "msg", "inbox", "--projects-root", root, "--format", "json")
	if result.exitCode != exitOK || !strings.Contains(result.stdout, `"status":"empty"`) || !strings.Contains(result.stdout, `"cursor":`) {
		t.Fatalf("authorized empty board = %+v", result)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("authorized board not opened with owner-only permissions: %v, %v", info, err)
	}
}
