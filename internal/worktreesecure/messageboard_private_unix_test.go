//go:build !windows

package worktreesecure

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPilotDirectoryMetadataRefusesClosedDescriptor(t *testing.T) {
	t.Parallel()
	directory, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := directory.Close(); err != nil {
		t.Fatal(err)
	}
	if err := requirePrivatePilotDirectoryMetadata(directory, directory.Name()); err == nil {
		t.Fatal("unreadable pilot directory metadata was accepted")
	}
}

func TestPilotDirectoryRefusesMissingAndPublicPaths(t *testing.T) {
	t.Parallel()
	directory, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := RequirePrivatePilotDirectory(filepath.Join(directory, "missing")); err == nil {
		t.Fatal("pilot directory lookup accepted an unavailable path")
	}
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RequirePrivatePilotDirectory(directory); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("shared-readable pilot directory accepted: %v", err)
	}
}
