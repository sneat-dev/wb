package cockpitoptions

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/consolepublish"
	"github.com/sneat-dev/wb/internal/consolerun"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

const consoleMachineID = "0123456789abcdef0123456789abcdef"

func consoleConfig(t *testing.T, detail string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "wb.yaml")
	body := "console:\n  url: https://console.example\n  machine_id: " + consoleMachineID + "\n  credential_file: " + filepath.Join(dir, "console.token") + "\n  detail: " + detail + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheDaemonPublishesToConsoleOnlyWhenConnected(t *testing.T) {
	t.Parallel()
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, format) }
	random := func() *strings.Reader { return strings.NewReader(strings.Repeat("k", consolepublish.TaskKeyBytes)) }
	if got := consolePublisher(filepath.Join(t.TempDir(), "none.yaml"), "1", random(), logf, newConsoleClient); got != nil {
		t.Fatal("no configuration, no publisher")
	}
	notConnected := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(notConnected, []byte("console:\n  detail: full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := consolePublisher(notConnected, "1", random(), logf, newConsoleClient); got != nil {
		t.Fatal("an unconnected console section, no publisher")
	}
	if len(logs) != 0 {
		t.Fatalf("an unconnected machine logs nothing: %v", logs)
	}
	malformed := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(malformed, []byte("console:\n  detail: everything\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := consolePublisher(malformed, "1", random(), logf, newConsoleClient); got != nil || len(logs) != 1 {
		t.Fatalf("a malformed section is logged and publishes nothing: %v", logs)
	}
	full := consoleConfig(t, "full")
	if got := consolePublisher(full, "1", random(), logf, newConsoleClient); got == nil {
		t.Fatal("a connected machine at full detail publishes")
	}
	if info, err := os.Stat(consolerun.TaskKeyPath(full)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("full detail loads or creates a private task key: %v", err)
	}
	repositories := consoleConfig(t, "repositories")
	if got := consolePublisher(repositories, "1", random(), logf, newConsoleClient); got == nil {
		t.Fatal("a connected machine at repositories detail publishes")
	}
	if info, err := os.Stat(consolerun.TaskKeyPath(repositories)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("repositories detail creates a private task key: %v", err)
	}
	if err := os.Chmod(consolerun.TaskKeyPath(repositories), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := consolePublisher(repositories, "1", random(), logf, newConsoleClient); got != nil {
		t.Fatal("a readable task key is refused")
	}
	if err := os.Chmod(consolerun.TaskKeyPath(full), 0o644); err != nil {
		t.Fatal(err)
	}
	logs = nil
	if got := consolePublisher(full, "1", random(), logf, newConsoleClient); got == nil || len(logs) != 2 ||
		!strings.Contains(logs[0], "without its repositories copy") {
		t.Fatalf("an unusable task key at full detail is a warning and the machine still publishes: %v", logs)
	}
	refuse := func(string, string) (consolepublish.Client, error) { return nil, errors.New("no client") }
	if got := consolePublisher(full, "1", random(), logf, refuse); got != nil {
		t.Fatal("a client that cannot be built publishes nothing")
	}
}

func TestDaemonUsesConsoleMachineWhenNoRemoteConfigExists(t *testing.T) {
	t.Parallel()
	root, home := t.TempDir(), t.TempDir()
	host := func() (string, error) { return "the-host", nil }
	cfg := wbconfig.DefaultCockpitConfig()

	consoleOnly := cockpitConfigFile(t, "console:\n  machine: custom-console\n  machine_id: "+consoleMachineID+"\n  credential_file: /tmp/console.token\n")()
	got := testOptions(root, home, consoleOnly, cfg, io.Discard, host, SSH{})
	if got.Machine != "custom-console" {
		t.Fatalf("machine with console.machine and no remote = %q, want custom-console", got.Machine)
	}

	both := cockpitConfigFile(t, "remote:\n  provider: git\n  repo: acme/wb-state\n  machine: remote-box\nconsole:\n  machine: custom-console\n")()
	got = testOptions(root, home, both, cfg, io.Discard, host, SSH{})
	if got.Machine != "remote-box" {
		t.Fatalf("remote.machine wins over console.machine, got %q", got.Machine)
	}
}
