package messageboard

import (
	"errors"
	"fmt"
	"testing"
)

func TestUnreadSummaryCountsOnlyCurrentPendingDeliveries(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	ctx := t.Context()
	if _, _, err := board.UnreadSummary(ctx, ""); !errors.Is(err, ErrUsage) {
		t.Fatal(err)
	}
	check := func(actor string, n, seq int64) {
		t.Helper()
		count, newest, err := board.UnreadSummary(ctx, actor)
		if err != nil || count != n || newest != seq {
			t.Fatalf("summary for %s: %d %d %v, want %d %d", actor, count, newest, err, n, seq)
		}
	}
	check("bob", 0, 0)
	old := sendTestMessage(t, board, SendRequest{Session: "bob", AboutWorktree: "checkout", Body: "old join"})
	check("bob", 1, 1)
	check("bob", 1, 1)
	check("alice", 0, 0)
	auth.roster.Members["bob"] = "new"
	check("bob", 0, 0)
	twoCheckouts(board, auth)
	var last Receipt
	for i := range pageSize + 1 {
		last = sendTestMessage(t, board, SendRequest{Session: "bob", AboutWorktree: "checkout", Body: fmt.Sprint(i)})
	}
	other := sendTestMessage(t, board, SendRequest{Session: "bob", AboutWorktree: "second", Body: "next"})
	check("bob", pageSize+2, pageSize+3)
	if err := board.Read(ctx, "bob", other.ID, "second"); err != nil {
		t.Fatal(err)
	}
	if err := board.Ack(ctx, "bob", last.ID, "checkout"); err != nil {
		t.Fatal(err)
	}
	check("bob", pageSize, pageSize+1)
	if err := board.Read(ctx, "bob", old.ID, "checkout"); err == nil {
		t.Fatal("old join became accessible")
	}
	simulateSQLite(t, board.path, "DROP TABLE workbenchEntries")
	if _, _, err := board.UnreadSummary(ctx, "bob"); err == nil {
		t.Fatal("ignored database failure")
	}
}
