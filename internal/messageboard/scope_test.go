package messageboard

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func twoCheckouts(board *Board, test *testAuthority) {
	first := test.roster
	second := Roster{CheckoutID: "second", Incarnation: "other-inc", Members: map[string]string{"alice": "j3", "bob": "j4"}, Revision: 1}
	board.authority = failingAuthority{
		lock: func(_ context.Context, id string, f func(Roster) error) error {
			switch id {
			case "checkout":
				return f(first)
			case "second":
				return f(second)
			default:
				return ErrDenied
			}
		},
		joined: func(_ context.Context, actor string) ([]string, error) {
			if actor == "alice" || actor == "bob" {
				return []string{"checkout", "second"}, nil
			}
			return nil, nil
		},
	}
}

func TestFilteredWaitLeavesOtherCheckoutActivityPending(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	twoCheckouts(board, auth)
	filtered, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"})
	if err != nil || len(filtered.Messages) != 0 {
		t.Fatalf("filtered inbox %+v: %v", filtered, err)
	}
	other := sendTestMessage(t, board, SendRequest{Session: "bob", AboutWorktree: "second", Key: "repeat", Body: "second checkout"})
	if err := board.Ack(t.Context(), "bob", other.ID, "checkout"); !errors.Is(err, ErrDenied) {
		t.Fatalf("wrong checkout ack: %v", err)
	}
	if got, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: filtered.Cursor, Worktree: "second"}, time.Millisecond); !errors.Is(err, ErrResync) {
		t.Fatalf("changed checkout cursor %+v: %v", got, err)
	}
	dormant, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: filtered.Cursor}, 20*time.Millisecond)
	if err != nil || dormant.Status != "timeout" {
		t.Fatalf("unrelated activity %+v: %v", dormant, err)
	}
	first := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Key: "repeat", Body: "first checkout"})
	active, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: dormant.Cursor}, time.Second)
	if err != nil || len(active.Messages) != 1 || active.Messages[0].ID != first.ID {
		t.Fatalf("first checkout activity %+v: %v", active, err)
	}
	both, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || len(both.Messages) != 2 || both.Messages[0].ID != other.ID || both.Messages[1].ID != first.ID {
		t.Fatalf("all mail %+v: %v", both, err)
	}
}

func TestActivityCursorAdvancesOnlyAcrossDeliveredPage(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	p, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil {
		t.Fatal(err)
	}
	var last Receipt
	for i := range pageSize + 2 {
		last = sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: fmt.Sprintf("delivery %d", i)})
	}
	wake, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: p.Cursor}, time.Second)
	if err != nil || len(wake.Messages) != pageSize || wake.Messages[pageSize-1].ID == last.ID {
		t.Fatalf("first wake %+v: %v", wake, err)
	}
	catchup, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: wake.Cursor}, time.Second)
	if err != nil || len(catchup.Messages) != 2 || catchup.Messages[1].ID != last.ID {
		t.Fatalf("catch-up wake %+v: %v", catchup, err)
	}
}

func TestHistoryPagesBoundTheWorkToSkipStalePointers(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	for i := range pageSize + 1 {
		sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: fmt.Sprintf("old join %d", i)})
	}
	auth.roster.Members["bob"] = "new-join"
	current := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "new join"})
	first, err := board.List(t.Context(), "bob", ListRequest{})
	if err != nil || len(first.Messages) != 0 || first.NextPage == "" {
		t.Fatalf("bounded stale-pointer page %+v: %v", first, err)
	}
	visible, err := board.List(t.Context(), "bob", ListRequest{Page: first.NextPage})
	if err != nil || len(visible.Messages) != 1 || visible.Messages[0].ID != current.ID || visible.NextPage != "" {
		t.Fatalf("next history page %+v: %v", visible, err)
	}
	auth.roster.Members["bob"] = "another-join"
	if got, err := board.List(t.Context(), "bob", ListRequest{Page: first.NextPage}); !errors.Is(err, ErrResync) || len(got.Messages) != 0 {
		t.Fatalf("stale continuation %+v: %v", got, err)
	}
}

func TestOwnerEpochChangesWakeAResumedWatcherWithoutMail(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	before, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil {
		t.Fatal(err)
	}
	auth.roster.OwnerEpoch++
	auth.roster.Notices = map[string]OwnerNotice{
		"bob": {Previous: "alice", Current: "bob", Epoch: auth.roster.OwnerEpoch},
	}
	resumed, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: before.Cursor}, time.Second)
	if err != nil || resumed.Status != "owner_changed" || len(resumed.Messages) != 0 || resumed.Cursor == "" || len(resumed.Notices) != 1 || resumed.Notices[0].Current != "bob" {
		t.Fatalf("owner event %+v: %v", resumed, err)
	}
}

func TestListRejectsUnresolvedOrOverflowingCheckoutVector(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	board.authority = failingAuthority{lock: auth.Lock, joined: func(context.Context, string) ([]string, error) { return make([]string, 33), nil }}
	if _, err := board.List(t.Context(), "bob", ListRequest{Inbox: true}); !errors.Is(err, ErrResync) {
		t.Fatalf("oversized vector: %v", err)
	}
	board.authority = failingAuthority{lock: auth.Lock, joined: func(context.Context, string) ([]string, error) { return []string{"wrong-id"}, nil }}
	if _, err := board.List(t.Context(), "bob", ListRequest{}); !errors.Is(err, ErrResync) {
		t.Fatalf("mismatched checkout: %v", err)
	}
}

func TestInferredCheckoutDropsRacingMembershipAndRejoinedPeerCannotReply(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	board.authority = failingAuthority{
		lock: func(ctx context.Context, id string, f func(Roster) error) error {
			if id == "lost" {
				return f(Roster{CheckoutID: "lost", Incarnation: "prior"})
			}
			return auth.Lock(ctx, id, f)
		},
		joined: func(context.Context, string) ([]string, error) { return []string{"lost", "checkout"}, nil },
	}
	r := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "still-shared checkout"})
	board.authority = auth
	auth.roster.Members["bob"] = "new-join"
	if r, err := board.Reply(t.Context(), "bob", r.ID, "key", "no historical access"); !errors.Is(err, ErrDenied) || r.ID != "" {
		t.Fatalf("revoked original thread %+v: %v", r, err)
	}
}
