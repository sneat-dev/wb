package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDeskNamesTheMachineAsTheFleetDocumentDoes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configured := filepath.Join(dir, "wb.yaml")
	if err := os.WriteFile(configured, []byte("remote:\n  provider: git\n  repo: acme/wb-state\n  machine: studio-mac\ndesk:\n  machine: custom-desk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := func() (string, error) { return "host-1", nil }
	if got := deskMachineName(configured, host); got != "studio-mac" {
		t.Fatalf("remote.machine wins, got %q", got)
	}
	deskOnly := filepath.Join(dir, "desk.yaml")
	if err := os.WriteFile(deskOnly, []byte("desk:\n  machine: custom-desk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := deskMachineName(deskOnly, host); got != "custom-desk" {
		t.Fatalf("desk.machine wins when no remote exists, got %q", got)
	}
	missing := filepath.Join(dir, "none.yaml")
	if got := deskMachineName(missing, host); got != "host-1" {
		t.Fatalf("then the hostname, got %q", got)
	}
	if got := deskMachineName(missing, func() (string, error) { return "", errors.New("no name") }); got != "local" {
		t.Fatalf("then local, got %q", got)
	}
	if deps := defaultDeskDependencies(); deps.MachineName(missing) == "" || deps.WBVersion == "" {
		t.Fatalf("default dependencies = %+v", deps)
	} else if id, err := deps.MachineID(t.TempDir()); err != nil || len(id) != 32 {
		t.Fatalf("machine id = %q, %v", id, err)
	}
	if command := newDeskCmd(&invocation{}); command.Name() != "desk" || len(command.Commands()) != 5 {
		t.Fatalf("wb desk = %v", command.Commands())
	}
}

func TestCockpitAndHistoricalDeskConnectionCommandsResolve(t *testing.T) {
	t.Parallel()
	root := newRootCmd()
	for _, name := range []string{"cockpit", "desk"} {
		for _, path := range [][]string{{"connect"}, {"disconnect"}, {"status"}, {"push"}, {"task-key", "export"}} {
			cmd, rest, err := root.Find(append([]string{name}, path...))
			if err != nil || len(rest) != 0 || cmd.Name() != path[len(path)-1] || !cmd.Runnable() {
				t.Fatalf("%s %v: command %v, remaining %v, error %v", name, path, cmd, rest, err)
			}
		}
	}
}
