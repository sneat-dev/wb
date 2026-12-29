package messageboard

import (
	"context"
	"path/filepath"
	"testing"
)

type testAuthority struct{ roster Roster }

func (a *testAuthority) Lock(_ context.Context, _ string, f func(Roster) error) error {
	return f(a.roster)
}

func (a *testAuthority) Joined(_ context.Context, actor string) ([]string, error) {
	if a.roster.Members[actor] == "" {
		return nil, nil
	}
	return []string{a.roster.CheckoutID}, nil
}

func testBoard(t *testing.T) (*Board, *testAuthority) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	auth := &testAuthority{Roster{CheckoutID: "checkout", Incarnation: "inc", Revision: 1, Members: map[string]string{"alice": "j1", "bob": "j2"}}}
	board, err := Open(t.Context(), root, auth, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := board.Close(); err != nil {
			t.Error(err)
		}
	})
	return board, auth
}

func TestSendRecordsIndependentDeliveriesAndReplaysFrozenBroadcast(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	req := SendRequest{Worktree: "checkout", Key: "example", Body: "hello peers"}
	receipt, err := board.Send(t.Context(), "alice", req)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.ID == "" || len(receipt.Recipients) != 1 || receipt.Recipients[0] != "bob" {
		t.Fatalf("first receipt: %+v", receipt)
	}
	auth.roster.Members["carol"] = "j3"
	second, err := board.Send(t.Context(), "alice", req)
	if err != nil || second.ID != receipt.ID || !second.Replay || len(second.Recipients) != 1 {
		t.Fatalf("replay %+v: %v", second, err)
	}
}
