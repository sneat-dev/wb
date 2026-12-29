package messageboard

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDriverWriteFailuresNeverPublishAReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, table, action string
	}{
		{name: "allowance debit", table: "workbenchAllowances", action: "UPDATE"},
		{name: "first actor sequence", table: "workbenchActors", action: "INSERT"},
		{name: "message body", table: "workbenchMessages", action: "INSERT"},
		{name: "request receipt", table: "workbenchRequests", action: "INSERT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board, _ := testBoard(t)
			simulateSQLite(t, board.path, "CREATE TRIGGER refusal BEFORE "+tc.action+" ON "+tc.table+" BEGIN SELECT RAISE(ABORT, 'fixture write failure'); END")
			req := SendRequest{Worktree: "checkout", Key: "stable-key", Body: "aborted attempt"}
			if r, err := board.Send(t.Context(), "alice", req); err == nil || r.ID != "" {
				t.Fatalf("write failure exposed a receipt %+v: %v", r, err)
			}
			bob, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
			if err != nil || len(bob.Messages) != 0 {
				t.Fatalf("uncommitted mail %+v: %v", bob, err)
			}
			simulateSQLite(t, board.path, "DROP TRIGGER refusal")
			r := sendTestMessage(t, board, req)
			if r.Replay || r.ID == "" {
				t.Fatalf("first successful delivery %+v", r)
			}
		})
	}
}

func TestDriverReadErrorsStayDistinctFromEmptyMail(t *testing.T) {
	t.Parallel()
	for _, table := range []string{"workbenchActors", "workbenchMessages", "workbenchEntries", "workbenchRequests"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			board, _ := testBoard(t)
			req := SendRequest{Worktree: "checkout", Key: "read-failure", Body: "retained message"}
			r := sendTestMessage(t, board, req)
			simulateSQLite(t, board.path, "DROP TABLE "+table)
			switch table {
			case "workbenchActors":
				for _, view := range []func() (Page, error){
					func() (Page, error) { return board.List(t.Context(), "bob", ListRequest{Inbox: true}) },
					func() (Page, error) { return board.Wait(t.Context(), "bob", ListRequest{}, time.Millisecond) },
				} {
					if got, err := view(); err == nil || got.Status == "empty" {
						t.Errorf("broken sequence view %+v: %v", got, err)
					}
				}
			case "workbenchMessages":
				if got, err := board.Send(t.Context(), "alice", req); err == nil || got.ID != "" {
					t.Errorf("broken replay %+v: %v", got, err)
				}
				if got, err := board.List(t.Context(), "bob", ListRequest{Inbox: true}); err == nil || got.Status == "empty" {
					t.Errorf("broken inbox %+v: %v", got, err)
				}
			case "workbenchEntries":
				if err := board.Ack(t.Context(), "bob", r.ID, ""); err == nil {
					t.Error("acknowledged against missing entries")
				}
				if got, err := board.List(t.Context(), "bob", ListRequest{Inbox: true}); err == nil || got.Status == "empty" {
					t.Errorf("broken inbox %+v: %v", got, err)
				}
				if got, err := board.Send(t.Context(), "alice", SendRequest{Worktree: "checkout", Body: "cannot verify cap"}); err == nil || got.ID != "" {
					t.Errorf("broken allowance %+v: %v", got, err)
				}
			case "workbenchRequests":
				if got, err := board.Send(t.Context(), "alice", req); err == nil || got.ID != "" {
					t.Errorf("missing request authority %+v: %v", got, err)
				}
				if got, err := board.Send(t.Context(), "alice", SendRequest{Session: "bob", Body: "inferred audience"}); err == nil || got.ID != "" {
					t.Errorf("broken inference %+v: %v", got, err)
				}
			}
		})
	}
}

func TestIncompleteRosterRefusesSendAndRechecksUserAccess(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	for _, checked := range []struct {
		actor, join string
		want        error
	}{
		{"alice", "", ErrDenied},
		{"bob", "", ErrDenied},
	} {
		old := auth.roster.Members[checked.actor]
		auth.roster.Members[checked.actor] = checked.join
		if got, err := board.Send(t.Context(), "alice", SendRequest{Worktree: "checkout", Body: "incomplete roster"}); !errors.Is(err, checked.want) || got.ID != "" {
			t.Fatalf("incomplete audience %+v: %v", got, err)
		}
		auth.roster.Members[checked.actor] = old
	}
	delete(auth.roster.Members, "bob")
	if got, err := board.Send(t.Context(), "alice", SendRequest{Worktree: "checkout", Body: "empty audience"}); !errors.Is(err, ErrCapacity) || got.ID != "" {
		t.Fatalf("empty audience %+v: %v", got, err)
	}
	if got, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"}); !errors.Is(err, ErrDenied) || len(got.Messages) != 0 {
		t.Fatalf("unjoined member %+v: %v", got, err)
	}
	auth.roster.Members["bob"] = "j2"
	original := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "thread"})
	if got, err := board.Reply(t.Context(), "bob", original.ID, "", "answer"); err != nil || got.Key == "" {
		t.Fatalf("default-key reply %+v: %v", got, err)
	}
	if _, err := board.Reply(t.Context(), "outsider", original.ID, "key", "answer"); !errors.Is(err, ErrDenied) {
		t.Fatalf("unauthorized reply: %v", err)
	}
	if _, err := board.Reply(t.Context(), "bob", original.ID, "key", strings.Repeat("x", MaxBody+1)); !errors.Is(err, ErrUsage) {
		t.Fatalf("oversize reply: %v", err)
	}
	board.authority = failingAuthority{lock: auth.Lock, joined: func(context.Context, string) ([]string, error) { return nil, ErrUnavailable }}
	if _, err := board.List(t.Context(), "bob", ListRequest{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("authority error: %v", err)
	}
}

func TestCheckoutRequestCapPreservesReplayAndConsumption(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	send := SendRequest{Worktree: "checkout", Key: "last-slot", Body: "retained"}
	last := sendTestMessage(t, board, send)
	simulateSQLite(t, board.path, `
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<4095)
INSERT INTO workbenchRequests(requestID,actorID,operation,inputDigest,result,checkoutIncarnation,at)
SELECT 'fixture-'||n,'alice','peer','d','result','inc','synthetic' FROM seq
`)
	if r, err := board.Send(t.Context(), "alice", SendRequest{Worktree: "checkout", Body: "overflow"}); !errors.Is(err, ErrCapacity) || r.ID != "" {
		t.Fatalf("checkout cap %+v: %v", r, err)
	}
	if replay := sendTestMessage(t, board, send); !replay.Replay || replay.ID != last.ID {
		t.Fatalf("replay %+v", replay)
	}
	if err := board.Ack(t.Context(), "bob", last.ID, "checkout"); err != nil {
		t.Fatal(err)
	}
}

func TestUnreturnedActorSequencePreventsPartialDelivery(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	simulateSQLite(t, board.path, `CREATE TRIGGER actor_sequence BEFORE INSERT ON workbenchActors
WHEN NEW.actorID='bob' BEGIN SELECT RAISE(IGNORE); END`)
	if r, err := board.Send(t.Context(), "alice", SendRequest{Worktree: "checkout", Body: "missing actor sequence"}); !errors.Is(err, ErrUnavailable) || r.ID != "" {
		t.Fatalf("missing sequence %+v: %v", r, err)
	}
	for _, actor := range []string{"alice", "bob"} {
		if p, err := board.List(t.Context(), actor, ListRequest{}); err != nil || len(p.Messages) != 0 {
			t.Fatalf("%s after rollback %+v: %v", actor, p, err)
		}
	}
}

func TestSQLiteBootstrapRejectsAReadOnlyDiskAndCancelledTransaction(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "immutable.sqlite")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	uri := (&url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}).String()
	if err := initialize(t.Context(), uri, sql.Open); err == nil {
		t.Error("read-only initialization reported success")
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("read-only database changed: %v, %v", info, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := initialize(ctx, uri, sql.Open); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled initialization: %v", err)
	}
	if err := os.WriteFile(path, []byte("this is not SQLite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := initialize(t.Context(), uri, sql.Open); err == nil {
		t.Error("corrupt schema reported success")
	}
}
