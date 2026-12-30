package messageboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestWatchTreatsLostEventsAndCoordinationReplacementAsResync(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	events := make(chan fsnotify.Event, 2)
	failures := make(chan error, 1)
	watch := &fsnotify.Watcher{Events: events, Errors: failures}
	deadline := make(chan time.Time, 1)
	failures <- errors.New("fixture watcher overflow")
	if timedOut, err := board.awaitActivity(t.Context(), watch, deadline, false); timedOut || !errors.Is(err, ErrResync) {
		t.Fatalf("overflow = %v, %v", timedOut, err)
	}
	coord := filepath.Join(filepath.Dir(filepath.Dir(board.path)), "worktree-collaboration")
	events <- fsnotify.Event{Name: coord, Op: fsnotify.Create}
	if timedOut, err := board.awaitActivity(t.Context(), watch, deadline, false); timedOut || !errors.Is(err, ErrResync) {
		t.Fatalf("coordination replacement = %v, %v", timedOut, err)
	}
	events <- fsnotify.Event{Name: filepath.Join(coord, "owner.lock"), Op: fsnotify.Write}
	events <- fsnotify.Event{Name: filepath.Join(coord, "checkout.json"), Op: fsnotify.Rename}
	if timedOut, err := board.awaitActivity(t.Context(), watch, deadline, false); timedOut || err != nil {
		t.Fatalf("atomic snapshot replacement = %v, %v", timedOut, err)
	}
	close(events)
	if timedOut, err := board.awaitActivity(t.Context(), watch, deadline, false); timedOut || !errors.Is(err, ErrResync) {
		t.Fatalf("watcher ended = %v, %v", timedOut, err)
	}
}

func TestWaitChecksBackloggedPointersWithoutAnotherFilesystemEvent(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	stale, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	simulateSQLite(t, board.path, `
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<21)
INSERT INTO workbenchEntries(actorID,messageID,seq,thread,checkoutID,checkoutIncarnation,joinID,pendingAck,unread)
SELECT 'bob','stale-'||n,n,'stale-'||n,'checkout','inc','different-join',1,1 FROM seq;
INSERT INTO workbenchActors VALUES('bob',21);
`)
	fresh := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "after backlog"})
	wake, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: stale.Cursor}, time.Second)
	if err != nil || len(wake.Messages) != 1 || wake.Messages[0].ID != fresh.ID {
		t.Fatalf("resume %+v: %v", wake, err)
	}
}

func TestWaitRequiresResyncOnNewCoordinationDirectory(t *testing.T) {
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
	result := make(chan error, 1)
	go func() {
		_, err := board.Wait(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"}, 2*time.Second)
		result <- err
	}()
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("subscription never locked its checkout")
	}
	state := filepath.Dir(filepath.Dir(board.path))
	if err := os.Mkdir(filepath.Join(state, "worktree-collaboration"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrResync) {
		t.Fatalf("watcher detected no resync: %v", err)
	}
}

func TestWaitObservesSQLiteChangesAndIgnoresMetadataOnlyEvents(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	if board.relevantEvent(fsnotify.Event{Name: board.path, Op: fsnotify.Chmod}, "") {
		t.Fatal("a permissions-only change must not wake a waiter")
	}
	if !board.relevantEvent(fsnotify.Event{Name: board.path + "-journal", Op: fsnotify.Create}, "") {
		t.Fatal("SQLite transaction journal changes must wake a waiter")
	}
}
