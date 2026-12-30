package integration

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/sessionrun"
)

func TestSessionRegisterAcceptsPreallocatedSuccessorIdentity(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, ".wb")

	deps := sessionrun.DefaultRegisterDependencies()
	deps.CurrentPID = func() int { return -1 }
	deps.RuntimeProcess = func(pid int, runtime string) bool { return pid == os.Getpid() && runtime == "codex" }
	command := registerCommand(root, deps)
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetArgs([]string{
		"--pid", strconv.Itoa(os.Getpid()),
		"--wb-session-id", "wbs-successor",
		"--machine", "hetzner-vm1",
		"--runtime", "codex",
		"--native-harness-id", "native-123",
		"--tmux-name", "wb-session-wbs-successor",
		"--predecessor-wb-session-id", "wbs-source",
		"--handoff-id", "handoff-123",
	})
	if err := command.Execute(); err != nil {
		t.Fatalf("session register: %v", err)
	}

	record, ok := session.Lookup(filepath.Join(home, session.DirName), os.Getpid())
	if !ok {
		t.Fatal("registered successor was not readable")
	}
	if record.WBSessionID != "wbs-successor" || record.Machine != "hetzner-vm1" ||
		record.NativeHarnessID != "native-123" || record.TmuxName != "wb-session-wbs-successor" ||
		record.PredecessorWBSessionID != "wbs-source" || record.HandoffID != "handoff-123" {
		t.Fatalf("record = %+v", record)
	}
}

func TestSessionRegisterWithoutAPIDNamesTheFlag(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--runtime", "codex"}, {"--runtime", "codex", "--pid", "-7"}} {
		root := t.TempDir()
		command := registerCommand(root, sessionrun.DefaultRegisterDependencies())
		command.SetArgs(args)
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "--pid $PPID") {
			t.Fatalf("register %v error = %v, want the --pid $PPID flag named", args, err)
		}
		if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
			t.Fatalf("refused registration wrote %v, %v", entries, err)
		}
	}
}

func TestSessionRegisterRejectsOwnPID(t *testing.T) {
	t.Parallel()
	command := registerCommand(t.TempDir(), sessionrun.DefaultRegisterDependencies())
	command.SetArgs([]string{"--pid", strconv.Itoa(os.Getpid()), "--runtime", "codex"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "WB itself") {
		t.Fatalf("register own PID error = %v, want self-registration rejection", err)
	}
}

func TestSessionRegisterRejectsImmediateShellPID(t *testing.T) {
	t.Parallel()
	command := registerCommand(t.TempDir(), sessionrun.DefaultRegisterDependencies())
	command.SetArgs([]string{"--pid", strconv.Itoa(os.Getppid()), "--runtime", "codex"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "intermediate shell") {
		t.Fatalf("register immediate parent error = %v, want intermediate-shell rejection", err)
	}
}
