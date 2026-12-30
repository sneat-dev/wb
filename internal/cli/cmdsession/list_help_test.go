package cmdsession

import (
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
)

func TestListHelpSaysWhatTheCommandContactsAndWrites(t *testing.T) {
	t.Parallel()
	help := strings.Join(strings.Fields(NewList(shared.Runtime{}, Dependencies{}).Long), " ")
	want := "It contacts no remote. Like every wb command, it records a heartbeat for the checkout that it runs in."
	if !strings.Contains(help, want) {
		t.Fatalf("help = %q, want %q", help, want)
	}
	if strings.Contains(help, "does not change the worktrees") {
		t.Fatalf("help promises no change, but the heartbeat can be in a listed checkout: %q", help)
	}
}
