package cockpitoptions

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cockpitcloud"
	"github.com/sneat-dev/wb/internal/cockpitpublish"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

const cloudMachineID = "0123456789abcdef0123456789abcdef"

func cloudConfig(t *testing.T, detail string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "wb.yaml")
	body := "cockpit:\n  cloud:\n    url: https://cockpit.example\n    machine_id: " + cloudMachineID + "\n    credential_file: " + filepath.Join(dir, "cockpit.token") + "\n    detail: " + detail + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheDaemonPublishesToCockpitCloudOnlyWhenConnected(t *testing.T) {
	t.Parallel()
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, format) }
	random := func() *strings.Reader { return strings.NewReader(strings.Repeat("k", cockpitpublish.TaskKeyBytes)) }
	if got := cloudPublisher(filepath.Join(t.TempDir(), "none.yaml"), "1", random(), logf, newCockpitClient); got != nil {
		t.Fatal("no configuration, no publisher")
	}
	notConnected := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(notConnected, []byte("cockpit:\n  cloud:\n    detail: full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cloudPublisher(notConnected, "1", random(), logf, newCockpitClient); got != nil {
		t.Fatal("an unconnected cockpit.cloud section, no publisher")
	}
	if len(logs) != 0 {
		t.Fatalf("an unconnected machine logs nothing: %v", logs)
	}
	malformed := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(malformed, []byte("cockpit:\n  cloud:\n    detail: everything\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cloudPublisher(malformed, "1", random(), logf, newCockpitClient); got != nil || len(logs) != 1 {
		t.Fatalf("a malformed section is logged and publishes nothing: %v", logs)
	}
	full := cloudConfig(t, "full")
	if got := cloudPublisher(full, "1", random(), logf, newCockpitClient); got == nil {
		t.Fatal("a connected machine at full detail publishes")
	}
	if info, err := os.Stat(cockpitcloud.TaskKeyPath(full)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("full detail loads or creates a private task key: %v", err)
	}
	repositories := cloudConfig(t, "repositories")
	if got := cloudPublisher(repositories, "1", random(), logf, newCockpitClient); got == nil {
		t.Fatal("a connected machine at repositories detail publishes")
	}
	if info, err := os.Stat(cockpitcloud.TaskKeyPath(repositories)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("repositories detail creates a private task key: %v", err)
	}
	if err := os.Chmod(cockpitcloud.TaskKeyPath(repositories), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := cloudPublisher(repositories, "1", random(), logf, newCockpitClient); got != nil {
		t.Fatal("a readable task key is refused")
	}
	if err := os.Chmod(cockpitcloud.TaskKeyPath(full), 0o644); err != nil {
		t.Fatal(err)
	}
	logs = nil
	if got := cloudPublisher(full, "1", random(), logf, newCockpitClient); got == nil || len(logs) != 2 ||
		!strings.Contains(logs[0], "without its repositories copy") {
		t.Fatalf("an unusable task key at full detail is a warning and the machine still publishes: %v", logs)
	}
	refuse := func(string, string) (cockpitpublish.Client, error) { return nil, errors.New("no client") }
	if got := cloudPublisher(full, "1", random(), logf, refuse); got != nil {
		t.Fatal("a client that cannot be built publishes nothing")
	}
}

func TestDaemonUsesCockpitCloudMachineWhenNoRemoteConfigExists(t *testing.T) {
	t.Parallel()
	root, home := t.TempDir(), t.TempDir()
	host := func() (string, error) { return "the-host", nil }
	cfg := wbconfig.DefaultCockpitConfig()

	cloudOnly := cockpitConfigFile(t, "cockpit:\n  cloud:\n    machine: custom-cloud\n    machine_id: "+cloudMachineID+"\n    credential_file: /tmp/cockpit.token\n")()
	got := testOptions(root, home, cloudOnly, cfg, io.Discard, host, SSH{})
	if got.Machine != "custom-cloud" {
		t.Fatalf("machine with cockpit.cloud.machine and no remote = %q, want custom-cloud", got.Machine)
	}

	both := cockpitConfigFile(t, "remote:\n  provider: git\n  repo: acme/wb-state\n  machine: remote-box\ncockpit:\n  cloud:\n    machine: custom-cloud\n")()
	got = testOptions(root, home, both, cfg, io.Discard, host, SSH{})
	if got.Machine != "remote-box" {
		t.Fatalf("remote.machine wins over cockpit.cloud.machine, got %q", got.Machine)
	}
}
