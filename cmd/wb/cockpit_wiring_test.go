package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cockpitrun"
	"github.com/sneat-dev/wb/internal/daemonruntime"
)

func TestCockpitRootHostedConfigurationUsesRealValidation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(path, []byte("cockpit:\n  hosted_url: https://cockpit.example.test/wb/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	url, err := loadHostedCockpitURL(path)
	if err != nil || url != "https://cockpit.example.test/wb/" {
		t.Fatalf("url=%q err=%v", url, err)
	}
	if err := os.WriteFile(path, []byte("cockpit:\n  hosted_url: not a url\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if url, err := loadHostedCockpitURL(path); err == nil || !strings.Contains(err.Error(), "hosted_url") {
		t.Fatalf("url=%q err=%v", url, err)
	}
}

func TestCockpitRootDefaultLocalRefusesWithoutStartingDaemon(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	deps := newCockpitDependencies()
	_, err := deps.Local(context.Background(), cockpitrun.LocalRequest{Root: root, Listen: "not-an-address"})
	var coded *exitError
	if !errors.As(err, &coded) || coded.code != exitUsage {
		t.Fatalf("actual default refusal=%v", err)
	}
	// NewController resolves its store before Start acquires the lifecycle lock;
	// Start validates the address only after that bookkeeping. Refusal must leave
	// no lifecycle record or socket, and release its temporary process ownership.
	location, err := daemonruntime.ResolveLocation(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{location.StatePath, location.SocketPath} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("refusal left daemon state or endpoint at %s: %v", path, err)
		}
	}
	owner, err := os.ReadFile(filepath.Join(location.RuntimeDir, "daemon.lifecycle.owner"))
	if err != nil || string(owner) != "pid=0\n" {
		t.Fatalf("refusal did not release lifecycle ownership: %q %v", owner, err)
	}
}
func TestCockpitRootHostedUsesActualConfigurationDefaults(t *testing.T) {
	t.Parallel()
	command := newCockpitCmd(testInvocation(t, t.TempDir()))
	command.SetArgs([]string{"--hosted", "--json"})
	var stdout bytes.Buffer
	command.SetOut(&stdout)
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var result struct {
		URL   string `json:"url"`
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.URL == "" || result.Scope != "hosted" {
		t.Fatalf("stdout=%q err=%v", stdout.String(), err)
	}
}

func TestCockpitApplyActionRequiresExecutableAndSignedInput(t *testing.T) {
	t.Parallel()
	unavailable := errors.New("cannot locate this executable")
	command := newCockpitApplyActionCmd(func() (string, error) { return "", unavailable })
	command.SilenceUsage, command.SilenceErrors = true, true
	command.SetArgs([]string{"--", "-leading-dash-public-key", "receipt"})
	if err := command.Execute(); !errors.Is(err, unavailable) {
		t.Fatalf("missing executable error = %v", err)
	}
	root := newCockpitCmd(testInvocation(t, t.TempDir()))
	root.SilenceUsage, root.SilenceErrors = true, true
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"apply-action", "invalid-key", "invalid-action"})
	if err := root.Execute(); err == nil || !strings.Contains(out.String(), `"state":"failed"`) {
		t.Fatalf("invalid action outcome = %q, %v", out.String(), err)
	}
}

func TestCockpitNamesTheMachineAsTheFleetDocumentDoes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configured := filepath.Join(dir, "wb.yaml")
	if err := os.WriteFile(configured, []byte("remote:\n  provider: git\n  repo: acme/wb-state\n  machine: studio-mac\ncockpit:\n  cloud:\n    machine: custom-cloud\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := func() (string, error) { return "host-1", nil }
	if got := cockpitMachineName(configured, host); got != "studio-mac" {
		t.Fatalf("remote.machine wins, got %q", got)
	}
	cloudOnly := filepath.Join(dir, "cloud.yaml")
	if err := os.WriteFile(cloudOnly, []byte("cockpit:\n  cloud:\n    machine: custom-cloud\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := cockpitMachineName(cloudOnly, host); got != "custom-cloud" {
		t.Fatalf("cockpit.cloud.machine wins when no remote exists, got %q", got)
	}
	missing := filepath.Join(dir, "none.yaml")
	if got := cockpitMachineName(missing, host); got != "host-1" {
		t.Fatalf("then the hostname, got %q", got)
	}
	if got := cockpitMachineName(missing, func() (string, error) { return "", errors.New("no name") }); got != "local" {
		t.Fatalf("then local, got %q", got)
	}
	if deps := defaultCockpitCloudDependencies(); deps.MachineName(missing) == "" || deps.WBVersion == "" {
		t.Fatalf("default dependencies = %+v", deps)
	} else if id, err := deps.MachineID(t.TempDir()); err != nil || len(id) != 32 {
		t.Fatalf("machine id = %q, %v", id, err)
	}
	command := newCockpitCmd(&invocation{})
	for _, sub := range []string{"connect", "status", "push", "disconnect", "task-key", "export"} {
		if found, _, err := command.Find([]string{sub}); err != nil || found == nil || found.Name() != sub {
			t.Fatalf("wb cockpit missing subcommand %q: %v", sub, err)
		}
	}
}
