package wbconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/api/cockpit"
)

const cloudMachine = "0123456789abcdef0123456789abcdef"

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCockpitCloudSectionAbsentMeansNotConnected(t *testing.T) {
	t.Parallel()
	missing, err := LoadCockpitCloud(filepath.Join(t.TempDir(), "none.yaml"))
	if err != nil || missing.Connected() || missing.URL != cockpit.DefaultURL || missing.Detail != cockpit.LevelRepositories {
		t.Fatalf("missing file = %+v, %v", missing, err)
	}
	other, err := LoadCockpitCloud(writeConfig(t, "remote:\n  provider: git\n"))
	if err != nil || other.Connected() || other.PublishMinInterval != DefaultCockpitCloudPublishMinInterval || other.HeartbeatInterval != DefaultCockpitCloudHeartbeatInterval {
		t.Fatalf("no cockpit.cloud section = %+v, %v", other, err)
	}
	empty, err := LoadCockpitCloud(writeConfig(t, "cockpit:\n  cloud:\n"))
	if err != nil || empty.Connected() {
		t.Fatalf("empty cockpit.cloud section = %+v, %v", empty, err)
	}
}

func TestCockpitCloudSectionParsesEveryField(t *testing.T) {
	t.Parallel()
	config, err := LoadCockpitCloud(writeConfig(t, `cockpit:
  cloud:
    url: http://127.0.0.1:8080/
    machine: studio-mac
    machine_id: `+cloudMachine+`
    space_id: personal1
    shared_space_ids: [team1]
    credential_file: /home/me/.config/wb/credentials/cockpit-mac.token
    detail: full
    publish:
      min_interval: 10s
    heartbeat:
      interval: 2m
`))
	if err != nil {
		t.Fatal(err)
	}
	if !config.Connected() || config.URL != "http://127.0.0.1:8080" || config.Machine != "studio-mac" || config.Detail != cockpit.LevelFull ||
		config.SpaceID != "personal1" || len(config.SharedSpaceIDs) != 1 ||
		config.PublishMinInterval != MinCockpitCloudPublishMinInterval || config.HeartbeatInterval != 2*time.Minute {
		t.Fatalf("config = %+v", config)
	}
	disabled, err := LoadCockpitCloud(writeConfig(t, "cockpit:\n  cloud:\n    enabled: false\n    machine_id: "+cloudMachine+"\n    credential_file: /x\n    heartbeat:\n      interval: 1s\n    publish: {}\n"))
	if err != nil || disabled.Connected() || !disabled.Installed() || disabled.HeartbeatInterval != MinCockpitCloudHeartbeatInterval || disabled.PublishMinInterval != DefaultCockpitCloudPublishMinInterval {
		t.Fatalf("disabled = %+v, %v", disabled, err)
	}
}

// TestTheDefaultPublishIntervalStaysWithinCockpitsHourlyLimit pins the default
// against the hosted limit of 12 snapshots an hour, and that an interval the
// operator set, even a shorter one, is kept as it was written.
func TestTheDefaultPublishIntervalStaysWithinCockpitsHourlyLimit(t *testing.T) {
	t.Parallel()
	const acceptedAnHour = 12
	for name, body := range map[string]string{
		"no section":      "remote:\n  provider: git\n",
		"no interval":     "cockpit:\n  cloud:\n    publish: {}\n",
		"only a url":      "cockpit:\n  cloud:\n    url: https://api.sneat.cloud\n",
		"heartbeat alone": "cockpit:\n  cloud:\n    heartbeat:\n      interval: 1m\n",
	} {
		config, err := LoadCockpitCloud(writeConfig(t, body))
		if err != nil || config.PublishMinInterval != 300*time.Second || time.Hour/config.PublishMinInterval > acceptedAnHour {
			t.Errorf("%s: publish interval = %v, %v; want 5m", name, config.PublishMinInterval, err)
		}
	}
	explicit, err := LoadCockpitCloud(writeConfig(t, "cockpit:\n  cloud:\n    publish:\n      min_interval: 60s\n"))
	if err != nil || explicit.PublishMinInterval != time.Minute {
		t.Errorf("an explicit 60s = %v, %v", explicit.PublishMinInterval, err)
	}
}

func TestCockpitCloudSectionRefusesUnsafeOrUnknownValues(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"not yaml":            "cockpit: [",
		"unknown key":         "cockpit:\n  cloud:\n    token: abc\n",
		"plain http":          "cockpit:\n  cloud:\n    url: http://api.sneat.cloud\n",
		"bad machine":         "cockpit:\n  cloud:\n    machine: not a name\n",
		"empty machine":       "cockpit:\n  cloud:\n    machine: ''\n",
		"bad machine id":      "cockpit:\n  cloud:\n    machine_id: XYZ\n",
		"bad space":           "cockpit:\n  cloud:\n    space_id: a/b\n",
		"bad shared space":    "cockpit:\n  cloud:\n    shared_space_ids: ['x y']\n",
		"relative file":       "cockpit:\n  cloud:\n    credential_file: cockpit.token\n",
		"summary detail":      "cockpit:\n  cloud:\n    detail: summary\n",
		"bad publish":         "cockpit:\n  cloud:\n    publish:\n      min_interval: soon\n",
		"negative interval":   "cockpit:\n  cloud:\n    heartbeat:\n      interval: -1m\n",
		"interval over a day": "cockpit:\n  cloud:\n    heartbeat:\n      interval: 24h1s\n",
	} {
		if _, err := LoadCockpitCloud(writeConfig(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	unreadable := filepath.Join(t.TempDir(), "directory")
	if err := os.Mkdir(unreadable, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCockpitCloud(unreadable); err == nil || !strings.Contains(err.Error(), "read config") {
		t.Fatalf("a directory as config = %v", err)
	}
}

func TestSetCockpitCloudOwnsOnlyItsKeysAndClearRemovesThem(t *testing.T) {
	t.Parallel()
	path := writeConfig(t, "# my settings\nremote:\n  provider: git\ncockpit:\n  hosted_url: https://cockpit.sneat.dev/\n  cloud:\n    enabled: true\n    heartbeat:\n      interval: 10m\n    shared_space_ids: [old]\n")
	connection := CockpitCloudConnection{URL: "https://api.sneat.cloud", Machine: "macbook", MachineID: cloudMachine, SpaceID: "personal1",
		SharedSpaceIDs: []string{"team1", "team2"}, CredentialFile: "/c/cockpit.token", Detail: cockpit.LevelRepositories}
	if err := SetCockpitCloud(path, connection); err != nil {
		t.Fatal(err)
	}
	config, err := LoadCockpitCloud(path)
	if err != nil || !config.Connected() || config.Machine != "macbook" || config.HeartbeatInterval != 10*time.Minute || strings.Join(config.SharedSpaceIDs, ",") != "team1,team2" {
		t.Fatalf("after SetCockpitCloud = %+v, %v", config, err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "# my settings") || !strings.Contains(string(raw), "provider: git") || !strings.Contains(string(raw), "hosted_url") || strings.Contains(string(raw), "old") {
		t.Fatalf("other settings must survive and stale shares must go:\n%s", raw)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	connection.SharedSpaceIDs = nil
	if err := SetCockpitCloud(path, connection); err != nil {
		t.Fatal(err)
	}
	if err := SetCockpitCloudDetail(path, cockpit.LevelFull); err != nil {
		t.Fatal(err)
	}
	if config, _ = LoadCockpitCloud(path); config.Detail != cockpit.LevelFull || len(config.SharedSpaceIDs) != 0 {
		t.Fatalf("after detail change = %+v", config)
	}
	if err := ClearCockpitCloud(path); err != nil {
		t.Fatal(err)
	}
	if config, _ = LoadCockpitCloud(path); config.Connected() || config.Machine != "" || config.HeartbeatInterval != 10*time.Minute {
		t.Fatalf("ClearCockpitCloud keeps the operator's settings only: %+v", config)
	}
	raw, _ = os.ReadFile(path)
	if strings.Contains(string(raw), "machine") || !strings.Contains(string(raw), "enabled") || !strings.Contains(string(raw), "hosted_url") {
		t.Fatalf("after ClearCockpitCloud:\n%s", raw)
	}
}

func TestClearCockpitCloudRemovesAnEmptiedSectionAndToleratesAbsence(t *testing.T) {
	t.Parallel()
	if err := ClearCockpitCloud(filepath.Join(t.TempDir(), "none.yaml")); err != nil {
		t.Fatalf("a missing file is already clear: %v", err)
	}
	if err := ClearCockpitCloud(writeConfig(t, "remote:\n  provider: git\n")); err != nil {
		t.Fatalf("a missing section is already clear: %v", err)
	}
	if err := ClearCockpitCloud(writeConfig(t, "cockpit:\n  hosted_url: https://cockpit.sneat.dev/\n")); err != nil {
		t.Fatalf("a missing cloud subsection is already clear: %v", err)
	}
	path := writeConfig(t, "cockpit:\n  cloud:\n    url: https://api.sneat.cloud\n    machine_id: "+cloudMachine+"\n")
	if err := ClearCockpitCloud(path); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "cockpit") {
		t.Fatalf("an emptied section is removed:\n%s", raw)
	}
	keepCockpit := writeConfig(t, "cockpit:\n  hosted_url: https://cockpit.sneat.dev/\n  cloud:\n    url: https://api.sneat.cloud\n")
	if err := ClearCockpitCloud(keepCockpit); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(keepCockpit); strings.Contains(string(raw), "cloud") || !strings.Contains(string(raw), "hosted_url") {
		t.Fatalf("only emptied cloud subsection is removed:\n%s", raw)
	}
	scalarSection := writeConfig(t, "cockpit:\n  cloud: off\n")
	if err := ClearCockpitCloud(scalarSection); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(scalarSection); strings.Contains(string(raw), "cloud") {
		t.Fatalf("a non-mapping subsection is removed:\n%s", raw)
	}
	if err := ClearCockpitCloud(writeConfig(t, "- a list\n")); err == nil {
		t.Fatal("a non-mapping file must be refused")
	}
}

func TestCockpitCloudWritersRefuseAMalformedFile(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{"list": "- a\n", "scalar cockpit": "cockpit: off\n", "scalar cloud": "cockpit:\n  cloud: off\n"} {
		path := writeConfig(t, body)
		if err := SetCockpitCloud(path, CockpitCloudConnection{}); err == nil {
			t.Errorf("SetCockpitCloud on %s accepted", name)
		}
		if err := SetCockpitCloudDetail(path, cockpit.LevelFull); err == nil {
			t.Errorf("SetCockpitCloudDetail on %s accepted", name)
		}
	}
	if err := SetCockpitCloudDetail(filepath.Join(t.TempDir(), "new.yaml"), cockpit.LevelFull); err != nil {
		t.Fatalf("SetCockpitCloudDetail creates the file: %v", err)
	}
}

// A heartbeat interval of exactly a day is accepted, and that bound is the
// one the Cockpit contract sets for the interval a heartbeat reports.
func TestCockpitCloudHeartbeatIntervalIsBoundedByTheContract(t *testing.T) {
	t.Parallel()
	config, err := LoadCockpitCloud(writeConfig(t, "cockpit:\n  cloud:\n    heartbeat:\n      interval: 24h\n"))
	if err != nil || config.HeartbeatInterval != MaxCockpitCloudHeartbeatInterval {
		t.Fatalf("a day-long interval = %v, %v", config.HeartbeatInterval, err)
	}
	if int(MaxCockpitCloudHeartbeatInterval/time.Second) != cockpit.MaxHeartbeatIntervalSeconds {
		t.Fatalf("MaxCockpitCloudHeartbeatInterval %s differs from the contract's %ds", MaxCockpitCloudHeartbeatInterval, cockpit.MaxHeartbeatIntervalSeconds)
	}
}
