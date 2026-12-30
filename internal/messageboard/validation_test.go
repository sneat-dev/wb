package messageboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnreadAndThreadQueriesRejectIncompatibleSubscriptions(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	if got, err := board.List(t.Context(), "bob", ListRequest{Unread: true}); !errors.Is(err, ErrUsage) || got.Status != "" {
		t.Fatalf("unread history %+v: %v", got, err)
	}
	if got, err := board.Wait(t.Context(), "bob", ListRequest{Thread: "not-local-decisions"}, time.Second); !errors.Is(err, ErrUsage) || got.Status != "" {
		t.Fatalf("targeted wait %+v: %v", got, err)
	}
	if err := board.Ack(t.Context(), "bob", "invalid id", ""); !errors.Is(err, ErrUsage) {
		t.Fatalf("malformed ack: %v", err)
	}
	first := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "thread"})
	reply, err := board.Reply(t.Context(), "bob", first.ID, "reply-key", "reply")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := board.Reply(t.Context(), "alice", reply.ID, "another", "wrong root"); !errors.Is(err, ErrDenied) {
		t.Fatalf("reply to non-root: %v", err)
	}
	if err := board.Ack(t.Context(), "alice", first.ID, ""); !errors.Is(err, ErrDenied) {
		t.Fatalf("author acked without delivery: %v", err)
	}
	if _, err := board.List(t.Context(), "bob", ListRequest{Thread: "missing"}); !errors.Is(err, ErrDenied) {
		t.Fatalf("missing thread: %v", err)
	}
	for range pageSize {
		sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "grow inbox"})
	}
	page, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Unread: true})
	if err != nil || page.NextPage == "" {
		t.Fatalf("page %+v: %v", page, err)
	}
	if got, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Page: page.NextPage}); !errors.Is(err, ErrResync) || len(got.Messages) != 0 {
		t.Fatalf("changed unread continuation %+v: %v", got, err)
	}
	if got, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Unread: true, Page: page.NextPage, Worktree: "checkout"}); !errors.Is(err, ErrResync) || len(got.Messages) != 0 {
		t.Fatalf("narrowed continuation %+v: %v", got, err)
	}
}

func TestMismatchedOrDamagedImmutableRecordsDoNotRevealMessageText(t *testing.T) {
	t.Parallel()
	for _, record := range []struct {
		label, value string
		want         error
	}{
		{label: "invalid JSON", value: "{", want: nil},
		{label: "schema generation", value: `{"schema":999}`, want: ErrUnavailable},
		{label: "missing audience", value: `{"schema":1,"value":{"body":"private raw payload"}}`, want: ErrUnavailable},
	} {
		t.Run(record.label, func(t *testing.T) {
			t.Parallel()
			board, _ := testBoard(t)
			sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "original"})
			simulateSQLite(t, board.path, "UPDATE workbenchMessages SET value = '"+record.value+"'")
			p, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
			if err == nil || record.want != nil && !errors.Is(err, record.want) || len(p.Messages) != 0 {
				t.Fatalf("damaged record %+v: %v", p, err)
			}
		})
	}
}

func TestWaitReturnsCancellationWhileAnActualSubscriptionIsActive(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	ready := make(chan struct{}, 1)
	board.authority = failingAuthority{
		lock: func(ctx context.Context, id string, fn func(Roster) error) error {
			err := auth.Lock(ctx, id, fn)
			select {
			case ready <- struct{}{}:
			default:
			}
			return err
		},
		joined: auth.Joined,
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	result := make(chan error, 1)
	go func() {
		p, err := board.Wait(ctx, "bob", ListRequest{Inbox: true, Worktree: "checkout"}, time.Second)
		if p.Status != "cancelled" || p.Cursor == "" || !errors.Is(err, context.Canceled) {
			result <- errors.New("active cancellation lost its status or last valid cursor")
			return
		}
		result <- nil
	}()
	select {
	case <-ready:
		cancel()
	case <-time.After(time.Second):
		t.Fatal("subscription did not take a roster snapshot")
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestWaitWatcherRefusesAMissingDirectory(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	if err := os.Rename(filepath.Dir(board.path), filepath.Join(filepath.Dir(board.path), "..", "unavailable")); err != nil {
		t.Fatal(err)
	}
	if p, err := board.Wait(t.Context(), "bob", ListRequest{}, time.Millisecond); err == nil || p.Status != "" {
		t.Fatalf("unavailable watcher %+v: %v", p, err)
	}
}
