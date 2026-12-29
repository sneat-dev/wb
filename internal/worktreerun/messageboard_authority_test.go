package worktreerun

import (
	"path/filepath"
	"testing"

	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func TestPilotAuthorityJoinedBeforeAnyCheckoutJoins(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	authority := PilotAuthority{Service: worktreecollab.Service{Store: worktreecollab.NewStore(home)}}
	joined, err := authority.Joined(t.Context(), "pilot-member")
	if err != nil || len(joined) != 0 {
		t.Fatalf("new pilot returned joined checkouts: %v, %v", joined, err)
	}
}
