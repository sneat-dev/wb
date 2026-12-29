package messageboard

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func sendTestMessage(t *testing.T, board *Board, req SendRequest) Receipt {
	t.Helper()
	receipt, err := board.Send(t.Context(), "alice", req)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func TestInboxPagesKeepSnapshotAndAllowOutOfOrderConsumption(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	ids := make([]string, 0, pageSize+2)
	for i := range pageSize + 2 {
		r := sendTestMessage(t, board, SendRequest{Session: "bob", AboutWorktree: "checkout", Key: fmt.Sprint(i), Body: fmt.Sprint(i)})
		ids = append(ids, r.ID)
	}
	first, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"})
	if err != nil || len(first.Messages) != pageSize || first.NextPage == "" || first.Cursor == "" || first.Messages[0].ID != ids[0] {
		t.Fatalf("first inbox %+v: %v", first, err)
	}
	if err := board.Read(t.Context(), "bob", ids[pageSize], "checkout"); err != nil {
		t.Fatal(err)
	}
	if err := board.Ack(t.Context(), "bob", ids[pageSize+1], "checkout"); err != nil {
		t.Fatal(err)
	}
	next := sendTestMessage(t, board, SendRequest{Session: "bob", AboutWorktree: "checkout", Body: "after snapshot"})
	second, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Page: first.NextPage})
	if err != nil || len(second.Messages) != 1 || second.Messages[0].ID != ids[pageSize] || second.Messages[0].Unread ||
		!second.Messages[0].PendingAck || second.NextPage != "" {
		t.Fatalf("next inbox %+v: %v", second, err)
	}
	activity, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: second.Cursor}, time.Second)
	if err != nil || len(activity.Messages) != 1 || activity.Messages[0].ID != next.ID {
		t.Fatalf("activity after drain %+v: %v", activity, err)
	}
	history, err := board.List(t.Context(), "bob", ListRequest{Thread: ids[pageSize+1]})
	if err != nil || len(history.Messages) != 1 || history.Messages[0].PendingAck {
		t.Fatalf("history %+v: %v", history, err)
	}
	if err := board.Ack(t.Context(), "bob", ids[pageSize+1], "checkout"); err != nil {
		t.Fatal(err)
	}
	unauth, err := board.List(t.Context(), "missing", ListRequest{Thread: ids[0]})
	if !errors.Is(err, ErrDenied) || len(unauth.Messages) != 0 {
		t.Fatalf("unrelated actor %+v: %v", unauth, err)
	}
}

func TestLeaveAndRejoinInvalidateMailboxAndPreventReplies(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	auth.roster.Members["carol"] = "j3"
	root := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "old group"})
	initial, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"})
	if err != nil || len(initial.Messages) != 1 {
		t.Fatalf("initial inbox %+v: %v", initial, err)
	}
	auth.roster.Members["bob"] = "j4"
	later, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"})
	if err != nil || len(later.Messages) != 0 {
		t.Fatalf("new membership inbox %+v: %v", later, err)
	}
	if err := board.Ack(t.Context(), "bob", root.ID, ""); !errors.Is(err, ErrDenied) {
		t.Fatalf("revoked ack: %v", err)
	}
	if _, err := board.Reply(t.Context(), "carol", root.ID, "reply", "original member removed"); !errors.Is(err, ErrConflict) {
		t.Fatalf("revoked reply: %v", err)
	}
	out, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: initial.Cursor}, time.Second)
	if !errors.Is(err, ErrResync) || len(out.Messages) != 0 {
		t.Fatalf("revoked cursor %+v: %v", out, err)
	}
	carol, err := board.List(t.Context(), "carol", ListRequest{Thread: root.ID})
	if err != nil || len(carol.Messages) != 1 {
		t.Fatalf("remaining member lost history %+v: %v", carol, err)
	}
}

func TestFreshWaitDoesNotConsumeOlderPendingMail(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	old := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "already pending"})
	p, err := board.Wait(t.Context(), "bob", ListRequest{}, 20*time.Millisecond)
	if err != nil || p.Status != "timeout" || p.Cursor == "" || len(p.Messages) != 0 {
		t.Fatalf("wait %+v: %v", p, err)
	}
	inbox, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || len(inbox.Messages) != 1 || inbox.Messages[0].ID != old.ID {
		t.Fatalf("inbox %+v: %v", inbox, err)
	}
	if _, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: p.Cursor, Worktree: "checkout"}, time.Millisecond); !errors.Is(err, ErrResync) {
		t.Fatalf("filter mismatch: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cancelled, err := board.Wait(ctx, "bob", ListRequest{}, time.Second)
	if !errors.Is(err, context.Canceled) || cancelled.Status != "cancelled" {
		t.Fatalf("cancelled %+v: %v", cancelled, err)
	}
}

func TestRepliesAndSearchPreserveTheOriginalAudience(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	root := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "first message"})
	auth.roster.Members["carol"] = "late"
	reply, err := board.Reply(t.Context(), "bob", root.ID, "follow-up", "Second MESSAGE")
	if err != nil || len(reply.Recipients) != 1 || reply.Recipients[0] != "alice" {
		t.Fatalf("reply %+v: %v", reply, err)
	}
	retry, err := board.Reply(t.Context(), "bob", root.ID, "follow-up", "Second MESSAGE")
	if err != nil || !retry.Replay || retry.ID != reply.ID {
		t.Fatalf("retry %+v: %v", retry, err)
	}
	if _, err := board.Reply(t.Context(), "bob", root.ID, "follow-up", "changed"); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed replay: %v", err)
	}
	got, err := board.List(t.Context(), "alice", ListRequest{Search: "second message"})
	if err != nil || len(got.Messages) != 1 || got.Messages[0].ID != reply.ID {
		t.Fatalf("search %+v: %v", got, err)
	}
	out, err := board.List(t.Context(), "carol", ListRequest{Search: "message"})
	if err != nil || len(out.Messages) != 0 {
		t.Fatalf("outsider search %+v: %v", out, err)
	}
}
