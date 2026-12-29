package messageboard

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func simulateSQLite(t *testing.T, path, text string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), text); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFanoutRollsBackOnThirdEntryFailure(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	auth.roster.Members["carol"] = "j3"
	simulateSQLite(t, board.path, `CREATE TRIGGER broken_recipient BEFORE INSERT ON workbenchEntries
WHEN NEW.actorID = 'carol' BEGIN SELECT RAISE(ABORT, 'fixture insert error'); END`)
	req := SendRequest{Worktree: "checkout", Key: "atomic-fanout", Body: "everyone or nobody"}
	if got, err := board.Send(t.Context(), "alice", req); err == nil || got.ID != "" {
		t.Fatalf("refusal %+v: %v", got, err)
	}
	for _, actor := range []string{"alice", "bob", "carol"} {
		p, err := board.List(t.Context(), actor, ListRequest{})
		if err != nil || len(p.Messages) != 0 {
			t.Fatalf("%s inbox %+v: %v", actor, p, err)
		}
	}
	simulateSQLite(t, board.path, "DROP TRIGGER broken_recipient")
	got := sendTestMessage(t, board, req)
	if len(got.Recipients) != 2 || got.Replay {
		t.Fatalf("retry %+v", got)
	}
}

func TestPilotExpiryAllowsCommittedRetriesAndFirstConsumption(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	req := SendRequest{Session: "bob", AboutWorktree: "checkout", Key: "already-committed", Body: "mail before expiry"}
	old := sendTestMessage(t, board, req)
	simulateSQLite(t, board.path, "UPDATE workbenchAllowances SET started = 1")
	if _, err := board.Send(t.Context(), "alice", SendRequest{Worktree: "checkout", Body: "after expiry"}); !errors.Is(err, ErrCapacity) {
		t.Fatalf("expired send: %v", err)
	}
	if got := sendTestMessage(t, board, req); got.ID != old.ID || !got.Replay {
		t.Fatalf("expired retry %+v", got)
	}
	if err := board.Read(t.Context(), "bob", old.ID, "checkout"); err != nil {
		t.Fatal(err)
	}
	if err := board.Ack(t.Context(), "bob", old.ID, "checkout"); err != nil {
		t.Fatal(err)
	}
	p, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Unread: true})
	if err != nil || len(p.Messages) != 0 {
		t.Fatalf("expired inbox %+v: %v", p, err)
	}
}

func TestReplayedKeyRejectsChangedContentOrDifferentActor(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	req := SendRequest{Session: "bob", AboutWorktree: "checkout", Key: "shared-key", Body: "first body"}
	got := sendTestMessage(t, board, req)
	b := req
	b.Body = "changed"
	if r, err := board.Send(t.Context(), "alice", b); !errors.Is(err, ErrConflict) || r.ID != "" {
		t.Fatalf("changed body %+v: %v", r, err)
	}
	b.Session = "alice"
	if r, err := board.Send(t.Context(), "bob", b); !errors.Is(err, ErrConflict) || r.ID != "" {
		t.Fatalf("another actor %+v: %v", r, err)
	}
	auth.roster.Members["alice"] = "new-join"
	if r, err := board.Send(t.Context(), "alice", req); !errors.Is(err, ErrDenied) || r.ID != "" {
		t.Fatalf("rejoined sender %+v: %v", r, err)
	}
	inbox, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || len(inbox.Messages) != 1 || inbox.Messages[0].ID != got.ID {
		t.Fatalf("existing delivery %+v: %v", inbox, err)
	}
}

func TestResumeRejectsTamperedExpiredAndCrossActorCursors(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	p, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || p.Cursor == "" {
		t.Fatalf("empty snapshot %+v: %v", p, err)
	}
	expired, err := json.Marshal(streamCursor{Actor: "bob", Expires: time.Now().Add(-time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	bad := []string{"?", strings.Repeat("x", 32769), base64.RawURLEncoding.EncodeToString(board.cursor.Seal(nil, nil, expired, []byte(board.path)))}
	for _, token := range bad {
		if got, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: token}, time.Millisecond); !errors.Is(err, ErrResync) || len(got.Messages) != 0 {
			t.Errorf("bad cursor yielded %s: %v", got.Status, err)
		}
	}
	if got, err := board.Wait(t.Context(), "alice", ListRequest{Cursor: p.Cursor}, time.Millisecond); !errors.Is(err, ErrResync) || len(got.Messages) != 0 {
		t.Errorf("actor mismatch yielded %+v: %v", got, err)
	}
	if _, err := board.List(t.Context(), "bob", ListRequest{Page: p.Cursor}); !errors.Is(err, ErrResync) {
		t.Fatalf("activity cursor used for paging: %v", err)
	}
}

func TestBoardRefusesUnsafePathsCredentialsAndDatabaseVersions(t *testing.T) {
	t.Parallel()
	freshRoot := func() string {
		p, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	auth := &testAuthority{}
	key := make([]byte, 32)
	if _, err := Open(t.Context(), "relative", auth, key); !errors.Is(err, ErrUsage) {
		t.Errorf("relative root: %v", err)
	}
	good := freshRoot()
	if _, err := Open(t.Context(), good, auth, key[:16]); !errors.Is(err, ErrUsage) {
		t.Errorf("short key: %v", err)
	}
	if _, err := Open(t.Context(), filepath.Join(good, "absent"), auth, key); err == nil {
		t.Error("accepted absent root")
	}
	other := freshRoot()
	if err := os.Symlink(other, filepath.Join(good, ".wb")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), good, auth, key); err == nil {
		t.Error("accepted symlinked state")
	}
	for _, option := range []struct {
		file string
		mode os.FileMode
		sql  string
	}{
		{"board.sqlite", 0o644, ""},
		{"board.sqlite-journal", 0o644, ""},
		{"board.sqlite", 0o600, "CREATE TABLE foreignTable(x INTEGER)"},
		{"board.sqlite", 0o600, "PRAGMA user_version=9"},
	} {
		dir := freshRoot()
		store := filepath.Join(dir, ".wb", "messageboard")
		if err := os.MkdirAll(store, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(store, option.file)
		if err := os.WriteFile(path, nil, option.mode); err != nil {
			t.Fatal(err)
		}
		if option.sql != "" {
			simulateSQLite(t, path, option.sql)
		}
		if opened, err := Open(t.Context(), dir, auth, key); err == nil {
			_ = opened.Close()
			t.Errorf("accepted unsafe board in %s", path)
		}
	}
}

type failingAuthority struct {
	lock   func(context.Context, string, func(Roster) error) error
	joined func(context.Context, string) ([]string, error)
}

func (a failingAuthority) Lock(ctx context.Context, id string, task func(Roster) error) error {
	return a.lock(ctx, id, task)
}
func (a failingAuthority) Joined(ctx context.Context, actor string) ([]string, error) {
	return a.joined(ctx, actor)
}

func TestRosterAuthorityFailureAndInferredCheckoutAmbiguityLeaveNoMail(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	run := func(lock func(context.Context, string, func(Roster) error) error, joined func(context.Context, string) ([]string, error), want error) {
		t.Helper()
		board.authority = failingAuthority{lock: lock, joined: joined}
		if r, err := board.Send(t.Context(), "alice", SendRequest{Session: "bob", Body: "unsafe inference"}); !errors.Is(err, want) || r.ID != "" {
			t.Errorf("ambiguous or unavailable send yielded %+v: %v", r, err)
		}
	}
	run(auth.Lock, func(context.Context, string) ([]string, error) { return nil, ErrUnavailable }, ErrUnavailable)
	run(auth.Lock, func(context.Context, string) ([]string, error) { return make([]string, 33), nil }, ErrResync)
	run(func(context.Context, string, func(Roster) error) error { return ErrUnavailable }, auth.Joined, ErrUnavailable)
	many := func(context.Context, string) ([]string, error) { return []string{"a", "b"}, nil }
	run(func(_ context.Context, id string, f func(Roster) error) error {
		roster := auth.roster
		roster.CheckoutID, roster.Incarnation = id, fmt.Sprintf("checkout-%s", id)
		return f(roster)
	}, many, ErrDenied)
	board.authority = auth
	p, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || len(p.Messages) != 0 {
		t.Fatalf("inbox %+v: %v", p, err)
	}
}
