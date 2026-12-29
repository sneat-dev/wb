//go:build !windows

package worktreerun

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

func TestSharedPilotCredentialReadsAreBoundedAndUseOwnerPath(t *testing.T) {
	t.Parallel()
	root := newPilotTestRoot(t)
	if _, err := readSharedPilotConfiguration(filepath.Join(root, "vanished"), "credential.json"); err == nil {
		t.Fatal("read an unavailable credential root")
	}
	failure := errors.New("credential read interrupted")
	if _, err := readBoundedPilotConfiguration(iotest.ErrReader(failure)); !errors.Is(err, failure) {
		t.Fatalf("credential reader swallowed a read error: %v", err)
	}
	if result, err := readBoundedPilotConfiguration(strings.NewReader(strings.Repeat("x", maxPilotConfiguration+1))); err == nil || result != nil {
		t.Fatalf("oversized credential read accepted: %v", err)
	}
}
