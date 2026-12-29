//go:build !windows

package worktreesecure

import (
	"os"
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
