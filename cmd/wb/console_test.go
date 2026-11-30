package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConsoleNamesTheMachineAsTheFleetDocumentDoes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configured := filepath.Join(dir, "wb.yaml")
	if err := os.WriteFile(configured, []byte("remote:\n  provider: git\n  repo: acme/wb-state\n  machine: studio-mac\nconsole:\n  machine: custom-console\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := func() (string, error) { return "host-1", nil }
	if got := consoleMachineName(configured, host); got != "studio-mac" {
		t.Fatalf("remote.machine wins, got %q", got)
	}
	consoleOnly := filepath.Join(dir, "console.yaml")
	if err := os.WriteFile(consoleOnly, []byte("console:\n  machine: custom-console\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := consoleMachineName(consoleOnly, host); got != "custom-console" {
		t.Fatalf("console.machine wins when no remote exists, got %q", got)
	}
	missing := filepath.Join(dir, "none.yaml")
	if got := consoleMachineName(missing, host); got != "host-1" {
		t.Fatalf("then the hostname, got %q", got)
	}
	if got := consoleMachineName(missing, func() (string, error) { return "", errors.New("no name") }); got != "local" {
		t.Fatalf("then local, got %q", got)
	}
	if deps := defaultConsoleDependencies(); deps.MachineName(missing) == "" || deps.WBVersion == "" {
		t.Fatalf("default dependencies = %+v", deps)
	} else if id, err := deps.MachineID(t.TempDir()); err != nil || len(id) != 32 {
		t.Fatalf("machine id = %q, %v", id, err)
	}
	if command := newConsoleCmd(&invocation{}); command.Name() != "console" || len(command.Commands()) != 5 {
		t.Fatalf("wb console = %v", command.Commands())
	}
}
