package messageboard

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestPendingCapacityRefusesWholeFanoutAndAckReleasesRoom(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	auth.roster.Members["carol"] = "j3"
	for i := range 128 {
		sendTestMessage(t, board, SendRequest{Session: "bob", Body: fmt.Sprintf("pending %d", i)})
	}
	req := SendRequest{Worktree: "checkout", Key: "after-ack", Body: "everyone should receive this together"}
	if _, err := board.Send(t.Context(), "alice", req); !errors.Is(err, ErrCapacity) {
		t.Fatalf("partial send: %v", err)
	}
	before, err := board.List(t.Context(), "carol", ListRequest{Inbox: true})
	if err != nil || len(before.Messages) != 0 {
		t.Fatalf("uncommitted mail %+v: %v", before, err)
	}
	inbox, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || len(inbox.Messages) != pageSize {
		t.Fatalf("bob inbox %+v: %v", inbox, err)
	}
	if err := board.Ack(t.Context(), "bob", inbox.Messages[0].ID, ""); err != nil {
		t.Fatal(err)
	}
	got := sendTestMessage(t, board, req)
	if got.Replay || len(got.Recipients) != 2 {
		t.Fatalf("retry %+v", got)
	}
}

func TestInvalidInputAndUnsupportedDriverFailBeforeDelivery(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	for _, req := range []SendRequest{
		{Session: "bob", Body: ""}, {Session: "bob", Body: "\xff"}, {Session: "bob", Body: strings.Repeat("x", MaxBody+1)},
		{Session: "alice", Body: "self"}, {Session: "bob", Worktree: "checkout", Body: "two audiences"},
	} {
		if _, err := board.Send(t.Context(), "alice", req); !errors.Is(err, ErrUsage) {
			t.Errorf("invalid input accepted: %v", err)
		}
	}
	if err := board.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := board.Send(t.Context(), "alice", SendRequest{Worktree: "checkout", Body: "driver closed"}); err == nil || got.ID != "" {
		t.Errorf("closed board returned %+v: %v", got, err)
	}
}
