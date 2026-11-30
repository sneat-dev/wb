package wbconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/api/console"
)

const consoleMachine = "0123456789abcdef0123456789abcdef"

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConsoleSectionAbsentMeansNotConnected(t *testing.T) {
	t.Parallel()
	missing, err := LoadConsole(filepath.Join(t.TempDir(), "none.yaml"))
	if err != nil || missing.Connected() || missing.URL != console.DefaultURL || missing.Detail != console.LevelRepositories {
		t.Fatalf("missing file = %+v, %v", missing, err)
	}
	other, err := LoadConsole(writeConfig(t, "remote:\n  provider: git\n"))
	if err != nil || other.Connected() || other.PublishMinInterval != DefaultConsolePublishMinInterval || other.HeartbeatInterval != DefaultConsoleHeartbeatInterval {
		t.Fatalf("no console section = %+v, %v", other, err)
	}
	empty, err := LoadConsole(writeConfig(t, "console:\n"))
	if err != nil || empty.Connected() {
		t.Fatalf("empty console section = %+v, %v", empty, err)
	}
}

func TestConsoleSectionParsesEveryField(t *testing.T) {
	t.Parallel()
	config, err := LoadConsole(writeConfig(t, `console:
  url: http://127.0.0.1:8080/
  machine: studio-mac
  machine_id: `+consoleMachine+`
  space_id: personal1
  shared_space_ids: [team1]
  credential_file: /home/me/.config/wb/credentials/console-mac.token
  detail: full
  publish:
    min_interval: 10s
  heartbeat:
    interval: 2m
`))
	if err != nil {
		t.Fatal(err)
	}
	if !config.Connected() || config.URL != "http://127.0.0.1:8080" || config.Machine != "studio-mac" || config.Detail != console.LevelFull ||
		config.SpaceID != "personal1" || len(config.SharedSpaceIDs) != 1 ||
		config.PublishMinInterval != MinConsolePublishMinInterval || config.HeartbeatInterval != 2*time.Minute {
		t.Fatalf("config = %+v", config)
	}
	disabled, err := LoadConsole(writeConfig(t, "console:\n  enabled: false\n  machine_id: "+consoleMachine+"\n  credential_file: /x\n  heartbeat:\n    interval: 1s\n  publish: {}\n"))
	if err != nil || disabled.Connected() || !disabled.Installed() || disabled.HeartbeatInterval != MinConsoleHeartbeatInterval || disabled.PublishMinInterval != DefaultConsolePublishMinInterval {
		t.Fatalf("disabled = %+v, %v", disabled, err)
	}
}

func TestConsoleSectionRefusesUnsafeOrUnknownValues(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"not yaml":            "console: [",
		"unknown key":         "console:\n  token: abc\n",
		"plain http":          "console:\n  url: http://console.sneat.dev\n",
		"bad machine":         "console:\n  machine: not a name\n",
		"empty machine":       "console:\n  machine: ''\n",
		"bad machine id":      "console:\n  machine_id: XYZ\n",
		"bad space":           "console:\n  space_id: a/b\n",
		"bad shared space":    "console:\n  shared_space_ids: ['x y']\n",
		"relative file":       "console:\n  credential_file: console.token\n",
		"summary detail":      "console:\n  detail: summary\n",
		"bad publish":         "console:\n  publish:\n    min_interval: soon\n",
		"negative interval":   "console:\n  heartbeat:\n    interval: -1m\n",
		"interval over a day": "console:\n  heartbeat:\n    interval: 24h1s\n",
	} {
		if _, err := LoadConsole(writeConfig(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	unreadable := filepath.Join(t.TempDir(), "directory")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConsole(unreadable); err == nil || !strings.Contains(err.Error(), "read config") {
		t.Fatalf("a directory as config = %v", err)
	}
}

func TestSetConsoleOwnsOnlyItsKeysAndClearConsoleRemovesThem(t *testing.T) {
	t.Parallel()
	path := writeConfig(t, "# my settings\nremote:\n  provider: git\nconsole:\n  enabled: true\n  heartbeat:\n    interval: 10m\n  shared_space_ids: [old]\n")
	connection := ConsoleConnection{URL: "https://console.sneat.dev", Machine: "macbook", MachineID: consoleMachine, SpaceID: "personal1",
		SharedSpaceIDs: []string{"team1", "team2"}, CredentialFile: "/c/console.token", Detail: console.LevelRepositories}
	if err := SetConsole(path, connection); err != nil {
		t.Fatal(err)
	}
	config, err := LoadConsole(path)
	if err != nil || !config.Connected() || config.Machine != "macbook" || config.HeartbeatInterval != 10*time.Minute || strings.Join(config.SharedSpaceIDs, ",") != "team1,team2" {
		t.Fatalf("after SetConsole = %+v, %v", config, err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "# my settings") || !strings.Contains(string(raw), "provider: git") || strings.Contains(string(raw), "old") {
		t.Fatalf("other settings must survive and stale shares must go:\n%s", raw)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	connection.SharedSpaceIDs = nil
	if err := SetConsole(path, connection); err != nil {
		t.Fatal(err)
	}
	if err := SetConsoleDetail(path, console.LevelFull); err != nil {
		t.Fatal(err)
	}
	if config, _ = LoadConsole(path); config.Detail != console.LevelFull || len(config.SharedSpaceIDs) != 0 {
		t.Fatalf("after detail change = %+v", config)
	}
	if err := ClearConsole(path); err != nil {
		t.Fatal(err)
	}
	if config, _ = LoadConsole(path); config.Connected() || config.Machine != "" || config.HeartbeatInterval != 10*time.Minute {
		t.Fatalf("ClearConsole keeps the operator's settings only: %+v", config)
	}
	raw, _ = os.ReadFile(path)
	if strings.Contains(string(raw), "machine") || !strings.Contains(string(raw), "enabled") {
		t.Fatalf("after ClearConsole:\n%s", raw)
	}
}

func TestClearConsoleRemovesAnEmptiedSectionAndToleratesAbsence(t *testing.T) {
	t.Parallel()
	if err := ClearConsole(filepath.Join(t.TempDir(), "none.yaml")); err != nil {
		t.Fatalf("a missing file is already clear: %v", err)
	}
	if err := ClearConsole(writeConfig(t, "remote:\n  provider: git\n")); err != nil {
		t.Fatalf("a missing section is already clear: %v", err)
	}
	path := writeConfig(t, "console:\n  url: https://console.sneat.dev\n  machine_id: "+consoleMachine+"\n")
	if err := ClearConsole(path); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "console") {
		t.Fatalf("an emptied section is removed:\n%s", raw)
	}
	scalarSection := writeConfig(t, "console: off\n")
	if err := ClearConsole(scalarSection); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(scalarSection); strings.Contains(string(raw), "console") {
		t.Fatalf("a non-mapping section is removed:\n%s", raw)
	}
	if err := ClearConsole(writeConfig(t, "- a list\n")); err == nil {
		t.Fatal("a non-mapping file must be refused")
	}
}

func TestConsoleWritersRefuseAMalformedFile(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"list": "- a\n", "scalar console": "console: off\n"} {
		path := writeConfig(t, body)
		if err := SetConsole(path, ConsoleConnection{}); err == nil {
			t.Errorf("SetConsole on %s accepted", name)
		}
		if err := SetConsoleDetail(path, console.LevelFull); err == nil {
			t.Errorf("SetConsoleDetail on %s accepted", name)
		}
	}
	if err := SetConsoleDetail(filepath.Join(t.TempDir(), "new.yaml"), console.LevelFull); err != nil {
		t.Fatalf("SetConsoleDetail creates the file: %v", err)
	}
}

// A heartbeat interval of exactly a day is accepted, and that bound is the
// one the Console contract sets for the interval a heartbeat reports.
func TestConsoleHeartbeatIntervalIsBoundedByTheContract(t *testing.T) {
	t.Parallel()
	config, err := LoadConsole(writeConfig(t, "console:\n  heartbeat:\n    interval: 24h\n"))
	if err != nil || config.HeartbeatInterval != MaxConsoleHeartbeatInterval {
		t.Fatalf("a day-long interval = %v, %v", config.HeartbeatInterval, err)
	}
	if int(MaxConsoleHeartbeatInterval/time.Second) != console.MaxHeartbeatIntervalSeconds {
		t.Fatalf("MaxConsoleHeartbeatInterval %s differs from the contract's %ds", MaxConsoleHeartbeatInterval, console.MaxHeartbeatIntervalSeconds)
	}
}
