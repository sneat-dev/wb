package cmdhooks

import (
	"bytes"
	"context"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestInboxDelegatesHookStreamsAndProjectsRoot(t *testing.T) {
	t.Parallel()
	f := fakeCommands()
	f.agent.Inbox = func(_ context.Context, root string, in io.Reader, out io.Writer) {
		if raw, err := io.ReadAll(in); err != nil || string(raw) != "event" || root != "/projects" {
			t.Fatal(root, string(raw), err)
		}
		_, _ = io.WriteString(out, "reminder")
	}
	cmd := New(f.runtime, f.git, f.life, f.agent)
	cmd.SetArgs([]string{"agent", "inbox"})
	cmd.SetIn(strings.NewReader("event"))
	var b bytes.Buffer
	cmd.SetOut(&b)
	if err := cmd.Execute(); err != nil || b.String() != "reminder" {
		t.Fatal(b.String(), err)
	}
}

func TestInboxInstallTargetsOnlySelectedHarness(t *testing.T) {
	t.Parallel()
	f := fakeCommands()
	for _, tc := range []struct{ harness, env, dir, want string }{
		{"codex", "CODEX_HOME", "", "/home/.codex/hooks.json"},
		{"claude", "CLAUDE_CONFIG_DIR", "", "/home/.claude/settings.json"},
		{"codex", "CODEX_HOME", "/custom", "/custom/hooks.json"},
		{"claude", "CLAUDE_CONFIG_DIR", "/custom", "/custom/settings.json"},
	} {
		f.agent.Getenv = func(k string) string {
			if k != tc.env {
				t.Fatal(k)
			}
			return tc.dir
		}
		f.agent.MergeInbox = func(path, cmd string) ([]byte, bool, error) {
			if path != filepath.FromSlash(tc.want) || cmd != "/verified/wb hooks agent inbox 2>/dev/null; exit 0" {
				t.Fatal(path, cmd)
			}
			return []byte("preview"), true, nil
		}
		out, _, err := executeFamily(f, "agent", "install", "--inbox", tc.harness, "--dry-run")
		if err != nil || out != "preview" {
			t.Fatal(out, err)
		}
	}
	if _, _, err := executeFamily(f, "agent", "install", "--inbox", "other"); err == nil {
		t.Fatal("invalid harness accepted")
	}
}

func TestInboxInstallPinsExplicitRootAndHonorsSettingsLock(t *testing.T) {
	t.Parallel()
	f := fakeCommands()
	locked := false
	f.agent.LockInstall = func(path string) (func(), error) {
		if locked {
			return nil, io.ErrClosedPipe
		}
		locked = true
		return func() { locked = false }, nil
	}
	f.agent.MergeInbox = func(path, cmd string) ([]byte, bool, error) {
		if !locked || !strings.Contains(cmd, "--projects-root "+f.agent.Quote(filepath.Dir(path))+" 2>/dev/null; exit 0") {
			t.Fatal(cmd)
		}
		return nil, false, nil
	}
	run := func(root string) error {
		f.runtime.Flags = func() shared.Flags { return shared.Flags{ProjectsRoot: root} }
		cmd := New(f.runtime, f.git, f.life, f.agent)
		cmd.PersistentFlags().String("projects-root", "", "")
		cmd.SilenceUsage = true
		cmd.SetArgs([]string{"agent", "install", "--inbox", "codex", "--settings", filepath.Join(root, "hooks.json"), "--projects-root", root})
		return cmd.Execute()
	}
	dir := filepath.Join(t.TempDir(), "with space")
	if err := run("relative"); err == nil {
		t.Fatal("accepted relative root")
	}
	if err := run(dir); err != nil || locked {
		t.Fatal(err, locked)
	}
	locked = true
	if err := run(dir); err == nil {
		t.Fatal("ignored settings lock")
	}
}
