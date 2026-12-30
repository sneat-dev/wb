package messageboard

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func localRetentionFixture(t *testing.T) (*Board, *testAuthority, *time.Time) {
	t.Helper()
	board, authority := testBoard(t)
	clock := time.Now().UTC().Truncate(time.Second).Add(time.Minute)
	board.local = true
	board.now = func() time.Time { return clock }
	return board, authority, &clock
}

func readAndAck(t *testing.T, board *Board, actor, id string) {
	t.Helper()
	if err := board.Read(t.Context(), actor, id, "checkout"); err != nil {
		t.Fatal(err)
	}
	if err := board.Ack(t.Context(), actor, id, "checkout"); err != nil {
		t.Fatal(err)
	}
}

func agedAck(t *testing.T, board *Board, id, actor string, at time.Time) {
	t.Helper()
	simulateSQLite(t, board.path, fmt.Sprintf(`UPDATE workbenchEntries SET ackAt='%s'
WHERE messageID='%s' AND actorID='%s' AND pendingAck=0`, at.Format(time.RFC3339Nano), id, actor))
}

func historyCount(t *testing.T, board *Board, actor string, count int) Page {
	t.Helper()
	page, err := board.List(t.Context(), actor, ListRequest{})
	if err != nil || len(page.Messages) != count {
		t.Fatalf("%s history has %d messages, want %d: %v", actor, len(page.Messages), count, err)
	}
	return page
}

func TestLocalRetentionUsesLastRecipientAcknowledgmentAtExactBoundary(t *testing.T) {
	t.Parallel()
	board, authority, clock := localRetentionFixture(t)
	authority.roster.Members["carol"] = "j3"
	send := SendRequest{Worktree: "checkout", Key: "broadcast", Body: "retain each delivery"}
	simulateSQLite(t, board.path, "UPDATE workbenchAllowances SET started = 1")
	receipt := sendTestMessage(t, board, send)
	readAndAck(t, board, "bob", receipt.ID)
	readAndAck(t, board, "carol", receipt.ID)
	boundary := clock.Add(2 * localSweepInterval)
	agedAck(t, board, receipt.ID, "bob", boundary.Add(-localRetention-time.Hour))
	agedAck(t, board, receipt.ID, "carol", boundary.Add(-localRetention))
	*clock = boundary.Add(-time.Nanosecond)
	historyCount(t, board, "alice", 1)
	// A sweep due earlier than the boundary may not run again until the
	// interval passes. Reset its existing watermark to model another due run.
	simulateSQLite(t, board.path, fmt.Sprintf("UPDATE workbenchAllowances SET started = %d WHERE sliceID=0", -boundary.Add(-localSweepInterval).Unix()))
	*clock = boundary
	historyCount(t, board, "alice", 0)
	historyCount(t, board, "bob", 0)
	historyCount(t, board, "carol", 0)
	if _, err := board.Send(t.Context(), "alice", send); !errors.Is(err, ErrDenied) {
		t.Fatalf("expired key: %v", err)
	}
	send.Body = "different content"
	if _, err := board.Send(t.Context(), "alice", send); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed expired key: %v", err)
	}

	allowances, err := query(t.Context(), board.db,
		"SELECT chargedKiB, posts FROM workbenchAllowances WHERE sliceID = ?", allowanceSlice("alice"))
	if err != nil || len(allowances) != 1 || allowances[0][0] != int64(2) || allowances[0][1] != int64(0) {
		t.Fatalf("expected board and tombstone charge only: %v, %v", allowances, err)
	}
	requests, err := query(t.Context(), board.db, "SELECT operation FROM workbenchRequests")
	if err != nil || len(requests) != 1 || requests[0][0] != "expired:broadcast" {
		t.Fatalf("expected compact original request only: %v, %v", requests, err)
	}
	sendTestMessage(t, board, SendRequest{Session: "bob", Body: "after retention"})
	next := historyCount(t, board, "bob", 1)
	if next.covered != 2 {
		t.Fatalf("new sequence was reused: covered %d", next.covered)
	}
}

func TestLocalRetentionKeepsUnreadAndUnacknowledgedMail(t *testing.T) {
	t.Parallel()
	board, _, clock := localRetentionFixture(t)
	unread := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "acked only"})
	unacknowledged := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "read only"})
	if err := board.Ack(t.Context(), "bob", unread.ID, "checkout"); err != nil {
		t.Fatal(err)
	}
	if err := board.Read(t.Context(), "bob", unacknowledged.ID, "checkout"); err != nil {
		t.Fatal(err)
	}
	agedAck(t, board, unread.ID, "bob", clock.Add(-localRetention))
	*clock = clock.Add(localRetention)
	historyCount(t, board, "bob", 2)
}

func TestLocalRetentionPrunesRepliesWithoutRemovingRootNeededByLiveReply(t *testing.T) {
	t.Parallel()
	board, _, clock := localRetentionFixture(t)
	root := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "root"})
	old, err := board.Reply(t.Context(), "bob", root.ID, "old", "old reply")
	if err != nil {
		t.Fatal(err)
	}
	recent, err := board.Reply(t.Context(), "alice", root.ID, "recent", "unread reply")
	if err != nil {
		t.Fatal(err)
	}
	readAndAck(t, board, "bob", root.ID)
	readAndAck(t, board, "alice", old.ID)
	agedAck(t, board, root.ID, "bob", clock.Add(-localRetention))
	agedAck(t, board, old.ID, "alice", clock.Add(-localRetention))
	*clock = clock.Add(localSweepInterval)
	page, err := board.List(t.Context(), "bob", ListRequest{Thread: root.ID})
	if err != nil || len(page.Messages) != 2 || page.Messages[0].ID != root.ID || page.Messages[1].ID != recent.ID {
		t.Fatalf("retained thread: %+v, %v", page, err)
	}
	if _, err := board.Reply(t.Context(), "bob", root.ID, "old", "old reply"); !errors.Is(err, ErrDenied) {
		t.Fatalf("retained root allowed replay of expired reply: %v", err)
	}
	readAndAck(t, board, "bob", recent.ID)
	agedAck(t, board, recent.ID, "bob", clock.Add(-localRetention))
	*clock = clock.Add(localSweepInterval)
	historyCount(t, board, "bob", 0)
	if _, err := board.Reply(t.Context(), "bob", root.ID, "new", "dangling reply"); !errors.Is(err, ErrDenied) {
		t.Fatalf("reply to expired root: %v", err)
	}
	for _, body := range []string{"old reply", "changed expired reply"} {
		if _, err := board.Reply(t.Context(), "bob", root.ID, "old", body); !errors.Is(err, ErrDenied) {
			t.Fatalf("reply status exposed a key after its root expired: %v", err)
		}
	}
}

func TestLocalRetentionRollsBackWhenAReceiptCannotBeExpired(t *testing.T) {
	t.Parallel()
	board, _, clock := localRetentionFixture(t)
	expired := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "an expired message"})
	readAndAck(t, board, "bob", expired.ID)
	agedAck(t, board, expired.ID, "bob", clock.Add(-localRetention))
	simulateSQLite(t, board.path, `CREATE TRIGGER block_retention BEFORE UPDATE OF operation ON workbenchRequests
BEGIN SELECT RAISE(IGNORE); END`)
	*clock = clock.Add(localSweepInterval)
	if _, err := board.List(t.Context(), "alice", ListRequest{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ignored update: %v", err)
	}
	rows, err := query(t.Context(), board.db, "SELECT count(*) FROM workbenchRequests")
	if err != nil || rows[0][0] != int64(3) {
		t.Fatalf("pruning partially committed: %v, %v", rows, err)
	}
	simulateSQLite(t, board.path, "DROP TRIGGER block_retention")
	historyCount(t, board, "alice", 0)
}

func TestIsolatedPilotDoesNotExpireAcknowledgedMessagesOrRenew(t *testing.T) {
	t.Parallel()
	pilot, _ := testBoard(t)
	expired := sendTestMessage(t, pilot, SendRequest{Session: "bob", Body: "pilot history"})
	readAndAck(t, pilot, "bob", expired.ID)
	agedAck(t, pilot, expired.ID, "bob", time.Now().Add(-localRetention))
	simulateSQLite(t, pilot.path, "UPDATE workbenchAllowances SET started = 1")
	historyCount(t, pilot, "alice", 1)
	if _, err := pilot.Send(t.Context(), "alice", SendRequest{Session: "bob", Body: "past deadline"}); !errors.Is(err, ErrCapacity) {
		t.Fatalf("pilot accepted new mail after its deadline: %v", err)
	}
}

func TestLocalRetentionRetiresExpiredRequestKeysAndTheirChargeAfterRetryWindow(t *testing.T) {
	t.Parallel()
	board, _, clock := localRetentionFixture(t)
	send := SendRequest{Session: "bob", Key: "retry-window", Body: "first delivery"}
	original := sendTestMessage(t, board, send)
	readAndAck(t, board, "bob", original.ID)
	agedAck(t, board, original.ID, "bob", clock.Add(-localRetention))
	*clock = clock.Add(localSweepInterval)
	historyCount(t, board, "alice", 0)

	retryEnd := clock.Add(localRetention)
	*clock = retryEnd.Add(-time.Nanosecond)
	if _, err := board.Send(t.Context(), "alice", send); !errors.Is(err, ErrDenied) {
		t.Fatalf("expired key just before retry window end: %v", err)
	}
	simulateSQLite(t, board.path, fmt.Sprintf("UPDATE workbenchAllowances SET started = %d WHERE sliceID=0", -retryEnd.Add(-localSweepInterval).Unix()))
	*clock = retryEnd
	historyCount(t, board, "alice", 0)
	rows, err := query(t.Context(), board.db,
		"SELECT chargedKiB, posts FROM workbenchAllowances WHERE sliceID = ?", allowanceSlice("alice"))
	if err != nil || len(rows) != 1 || rows[0][0] != int64(1) || rows[0][1] != int64(0) {
		t.Fatalf("expired retry receipt still consumes capacity: %v, %v", rows, err)
	}
	if next := sendTestMessage(t, board, send); next.Replay || next.ID == original.ID {
		t.Fatalf("key after the retry window was not a new delivery: %+v", next)
	}
}

func TestLocalRetentionWaitAndMutationsHonorSweepFailuresAndMissingMail(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"reply", "read", "ack", "send", "wait"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			board, _, clock := localRetentionFixture(t)
			receipt := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "aged"})
			readAndAck(t, board, "bob", receipt.ID)
			agedAck(t, board, receipt.ID, "bob", clock.Add(-localRetention))
			*clock = clock.Add(localSweepInterval)
			invoke := func() error {
				switch name {
				case "reply":
					_, err := board.Reply(t.Context(), "bob", receipt.ID, "reply", "write into the thread")
					return err
				case "read":
					return board.Read(t.Context(), "bob", receipt.ID, "")
				case "ack":
					return board.Ack(t.Context(), "bob", receipt.ID, "")
				case "send":
					_, err := board.Send(t.Context(), "bob", SendRequest{Session: "alice", Body: "new"})
					return err
				default:
					_, err := board.Wait(t.Context(), "bob", ListRequest{}, time.Millisecond)
					return err
				}
			}
			simulateSQLite(t, board.path, "UPDATE workbenchAllowances SET sliceID=-1 WHERE sliceID=0")
			if err := invoke(); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("operation ran without maintenance state: %v", err)
			}
			simulateSQLite(t, board.path, "UPDATE workbenchAllowances SET sliceID=0 WHERE sliceID=-1")
			err := invoke()
			wantDenied := name == "reply" || name == "read" || name == "ack"
			if wantDenied && !errors.Is(err, ErrDenied) || !wantDenied && err != nil {
				t.Fatalf("operation after expiry: %v", err)
			}
		})
	}
}

func TestLocalRetentionIgnoresAgedDeliveryInPartiallyUnreadBroadcast(t *testing.T) {
	t.Parallel()
	board, authority, clock := localRetentionFixture(t)
	authority.roster.Members["carol"] = "j3"
	send := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "partially read"})
	readAndAck(t, board, "bob", send.ID)
	agedAck(t, board, send.ID, "bob", clock.Add(-localRetention))
	// The qualifying scan cannot reach message decoding for this board. Use
	// a synthetic malformed value in a different checkout to detect a scan.
	simulateSQLite(t, board.path, `INSERT INTO workbenchMessages VALUES('unrelated','other','other',NULL,'body','malformed')`)
	*clock = clock.Add(localSweepInterval)
	historyCount(t, board, "carol", 1)
}

func TestLocalRetentionPreservesAmbiguousEvidence(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, mutation string
		wantError      bool
	}{
		{"wrong audience", "UPDATE workbenchEntries SET joinID='other' WHERE actorID='bob'", false},
		{"invalid audience", "UPDATE workbenchMessages SET value=json_set(value, '$.value.audience[1].join', '')", false},
		{"missing member entry", "DELETE FROM workbenchEntries WHERE actorID='bob'", false},
		{"wrong receipt pointer", "UPDATE workbenchRequests SET result='orphan' WHERE operation='peer'", false},
		{"reply lost its root", "DELETE FROM workbenchMessages WHERE json_extract(value, '$.value.kind')='peer'", false},
		{"reply root malformed", "UPDATE workbenchMessages SET value='garbage' WHERE json_extract(value, '$.value.kind')='peer'", true},
		{"extra receipt", "INSERT INTO workbenchRequests SELECT 'extra',actorID,operation,inputDigest,result,checkoutIncarnation,NULL,at FROM workbenchRequests WHERE operation='peer'", false},
		{"decision record", "UPDATE workbenchMessages SET value=json_set(value, '$.value.kind', 'ask')", false},
		{"malformed metadata", "UPDATE workbenchMessages SET value='garbage'", true},
		{"wrong metadata identity", "UPDATE workbenchMessages SET value=json_set(value, '$.value.id', 'other')", false},
		{"missing entry table", "ALTER TABLE workbenchEntries RENAME TO inaccessible", true},
		{"missing message table", "ALTER TABLE workbenchMessages RENAME TO inaccessible", true},
		{"missing original receipt", "DELETE FROM workbenchRequests WHERE operation='peer'", false},
		{"missing consumption receipt", "DELETE FROM workbenchRequests WHERE operation='ack'", true},
		{"mismatched entry", "UPDATE workbenchEntries SET thread='wrong'", false},
		{"missing root", "UPDATE workbenchEntries SET thread='wrong'; UPDATE workbenchMessages SET value=json_set(value, '$.value.thread', 'wrong')", false},
		{"unknown parent kind", "UPDATE workbenchMessages SET value=json_set(value, '$.value.kind', 'ask') WHERE json_extract(value, '$.value.kind')='peer'", false},
		{"entries deletion ignored", "CREATE TRIGGER refusal BEFORE DELETE ON workbenchEntries BEGIN SELECT RAISE(IGNORE); END", true},
		{"message deletion rejected", "CREATE TRIGGER refusal BEFORE DELETE ON workbenchMessages BEGIN SELECT RAISE(ABORT, 'message retained'); END", true},
		{"allowance too small", "UPDATE workbenchAllowances SET chargedKiB=1", true},
		{"watermark unavailable", "ALTER TABLE workbenchAllowances RENAME TO inaccessible", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			board, _, clock := localRetentionFixture(t)
			receipt := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "aged"})
			if tt.name == "unknown parent kind" || strings.HasPrefix(tt.name, "reply ") {
				reply, err := board.Reply(t.Context(), "alice", receipt.ID, "key", "synthetic decision reply")
				if err != nil {
					t.Fatal(err)
				}
				readAndAck(t, board, "bob", reply.ID)
				agedAck(t, board, reply.ID, "bob", clock.Add(-localRetention))
			}
			readAndAck(t, board, "bob", receipt.ID)
			agedAck(t, board, receipt.ID, "bob", clock.Add(-localRetention))
			*clock = clock.Add(localSweepInterval)
			simulateSQLite(t, board.path, tt.mutation)
			if err := board.maintain(t.Context()); (err != nil) != tt.wantError {
				t.Fatalf("maintenance result %v, want error %t", err, tt.wantError)
			}
			table := "workbenchMessages"
			if tt.name == "missing message table" {
				table = "inaccessible"
			}
			rows, err := query(t.Context(), board.db, "SELECT count(*) FROM "+table)
			if err != nil || rows[0][0] == int64(0) || tt.name == "unknown parent kind" && rows[0][0] != int64(2) {
				t.Fatalf("ambiguous messages were removed: %v, %v", rows, err)
			}
		})
	}
}

func TestLocalRetentionConcurrentSweepsCreditEachExpiredMessageOnce(t *testing.T) {
	t.Parallel()
	board, auth, clock := localRetentionFixture(t)
	reopened, err := Open(t.Context(), filepath.Dir(filepath.Dir(filepath.Dir(board.path))), auth, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	reopened.local, reopened.now = true, board.now

	message := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "old mail"})
	readAndAck(t, board, "bob", message.ID)
	agedAck(t, board, message.ID, "bob", clock.Add(-localRetention))
	*clock = clock.Add(localSweepInterval)
	// Both instances observed the same due watermark. The write-side recheck
	// fences the other instance even when it begins after the first commits.
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, b := range []*Board{board, reopened} {
		go func() {
			<-start
			done <- b.runSweep(t.Context(), *clock)
		}()
	}
	close(start)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	rows, err := query(t.Context(), board.db,
		"SELECT chargedKiB, posts FROM workbenchAllowances WHERE sliceID = ?", allowanceSlice("alice"))
	if err != nil || len(rows) != 1 || rows[0][0] != int64(2) || rows[0][1] != int64(0) {
		t.Fatalf("concurrent prune allowance: %v, %v", rows, err)
	}
}

func TestLocalRetentionReportsMissingPostLedgerWithoutRemovingMail(t *testing.T) {
	t.Parallel()
	board, _, clock := localRetentionFixture(t)
	receipt := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "needs receipt"})
	readAndAck(t, board, "bob", receipt.ID)
	agedAck(t, board, receipt.ID, "bob", clock.Add(-localRetention))
	simulateSQLite(t, board.path, "ALTER TABLE workbenchRequests RENAME TO inaccessible")
	*clock = clock.Add(localSweepInterval)
	err := board.maintain(t.Context())
	if err == nil {
		t.Fatal("pruning without an original request ledger succeeded")
	}
	rows, err := query(t.Context(), board.db, "SELECT count(*) FROM workbenchMessages")
	if err != nil || rows[0][0] != int64(1) {
		t.Fatalf("mail disappeared when receipts could not be retired: %v, %v", rows, err)
	}
}

func TestLocalRetentionRollsBackExpiredKeyRemovalWhenChargeCannotBeRefunded(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, mutation string
	}{
		{"delete refused", "CREATE TRIGGER refusal BEFORE DELETE ON workbenchRequests BEGIN SELECT RAISE(IGNORE); END"},
		{"charge missing", "UPDATE workbenchAllowances SET chargedKiB=1"},
		{"message ledger unavailable", "ALTER TABLE workbenchMessages RENAME TO inaccessible"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			board, _, clock := localRetentionFixture(t)
			receipt := sendTestMessage(t, board, SendRequest{Session: "bob", Key: "retain", Body: "aged"})
			readAndAck(t, board, "bob", receipt.ID)
			agedAck(t, board, receipt.ID, "bob", clock.Add(-localRetention))
			*clock = clock.Add(localSweepInterval)
			historyCount(t, board, "bob", 0)
			*clock = clock.Add(localRetention)
			simulateSQLite(t, board.path, tt.mutation)
			if err := board.maintain(t.Context()); err == nil || tt.name != "message ledger unavailable" && !errors.Is(err, ErrUnavailable) {
				t.Fatalf("unexpected accounting failure: %v", err)
			}
			rows, err := query(t.Context(), board.db, "SELECT operation FROM workbenchRequests")
			if err != nil || len(rows) != 1 || rows[0][0] != "expired:peer" {
				t.Fatalf("expired retry receipt lost on failure: %v, %v", rows, err)
			}
		})
	}
}

func TestLocalRetentionContinuesItsBoundedPassAfterReopenAndNewDelivery(t *testing.T) {
	t.Parallel()
	board, auth, clock := localRetentionFixture(t)
	head := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "first batch"})
	readAndAck(t, board, "bob", head.ID)
	agedAck(t, board, head.ID, "bob", clock.Add(-localRetention))
	simulateSQLite(t, board.path, fmt.Sprintf(`
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<%d)
INSERT INTO workbenchRequests(requestID,actorID,operation,inputDigest,result,checkoutIncarnation,at)
SELECT 'fixture-'||n,'alice','read','d','result','inc','synthetic' FROM seq
`, retentionBatchSize))
	tail := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "following batch"})
	readAndAck(t, board, "bob", tail.ID)
	agedAck(t, board, tail.ID, "bob", clock.Add(-localRetention))

	*clock = clock.Add(localSweepInterval)
	page := historyCount(t, board, "alice", 1)
	if page.Messages[0].ID != tail.ID {
		t.Fatalf("first batch expired the wrong message: %+v", page.Messages)
	}
	state, err := readSweepState(t.Context(), board.db)
	if err != nil || state.cursor <= 0 || state.horizon <= state.cursor {
		t.Fatalf("missing durable progress: %+v, %v", state, err)
	}
	reopened, err := Open(t.Context(), filepath.Dir(filepath.Dir(filepath.Dir(board.path))), auth, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	reopened.local, reopened.now = true, board.now
	newMail := sendTestMessage(t, reopened, SendRequest{Session: "bob", Body: "delivered during retention pass"})
	page = historyCount(t, reopened, "alice", 1)
	if page.Messages[0].ID != newMail.ID {
		t.Fatalf("pass disturbed its new delivery: %+v", page.Messages)
	}
	state, err = readSweepState(t.Context(), reopened.db)
	if err != nil || state.cursor != 0 || state.horizon != 0 {
		t.Fatalf("completed pass did not clear its progress: %+v, %v", state, err)
	}
}

func TestLocalRetentionReclaimsAllowanceAtCapacityBeforeSending(t *testing.T) {
	t.Parallel()
	board, _, clock := localRetentionFixture(t)
	expired := sendTestMessage(t, board, SendRequest{Session: "bob", Body: strings.Repeat("old reserved capacity ", 200)})
	readAndAck(t, board, "bob", expired.ID)
	agedAck(t, board, expired.ID, "bob", clock.Add(-localRetention))
	simulateSQLite(t, board.path, fmt.Sprintf(
		"UPDATE workbenchAllowances SET chargedKiB=131072, posts=6250 WHERE sliceID=%d", allowanceSlice("alice")))
	if _, err := board.Send(t.Context(), "alice", SendRequest{Session: "bob", Body: "send too early"}); !errors.Is(err, ErrCapacity) {
		t.Fatalf("saturated slice accepted a send before cleanup: %v", err)
	}
	*clock = clock.Add(localSweepInterval)
	next := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "reused reclaimed capacity"})
	page := historyCount(t, board, "alice", 1)
	if page.Messages[0].ID != next.ID {
		t.Fatalf("capacity was not reclaimed atomically: %+v", page.Messages)
	}
}

func TestLocalRetentionWaitAdvancesOnlyOneBatchDespiteItsOwnJournalEvents(t *testing.T) {
	t.Parallel()
	board, _, _ := localRetentionFixture(t)
	simulateSQLite(t, board.path, fmt.Sprintf(`
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<%d)
INSERT INTO workbenchRequests(requestID,actorID,operation,inputDigest,result,checkoutIncarnation,at)
SELECT 'fixture-'||n,'alice','read','d','result','inc','synthetic' FROM seq
`, 3*retentionBatchSize))
	page, err := board.Wait(t.Context(), "alice", ListRequest{}, 40*time.Millisecond)
	if err != nil || page.Status != "timeout" {
		t.Fatalf("wait with no arrivals: %s, %v", page.Status, err)
	}
	state, err := readSweepState(t.Context(), board.db)
	if err != nil || state.cursor != retentionBatchSize || state.horizon != 3*retentionBatchSize {
		t.Fatalf("wait advanced more than one retention batch: %+v, %v", state, err)
	}
}

func TestLocalRetentionRefusesInvalidProgressAndClock(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, mutation string
		badClock       bool
	}{
		{name: "negative cursor", mutation: "UPDATE workbenchAllowances SET started=10 WHERE sliceID=1"},
		{name: "invalid clock", mutation: "UPDATE workbenchAllowances SET started=1 WHERE sliceID=0", badClock: true},
		{name: "missing ledger during pass", mutation: "UPDATE workbenchAllowances SET started=-100 WHERE sliceID=2; ALTER TABLE workbenchRequests RENAME TO inaccessible"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			board, _, clock := localRetentionFixture(t)
			receipt := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "protected mail"})
			simulateSQLite(t, board.path, tt.mutation)
			if tt.badClock {
				*clock = time.Unix(0, 0)
			}
			if err := board.maintain(t.Context()); err == nil {
				t.Fatal("maintenance accepted corrupted progress")
			}
			if _, err := readMessage(t.Context(), board.db, receipt.ID); err != nil {
				t.Fatalf("progress error removed message: %v", err)
			}
		})
	}
}

func TestLocalRetentionCanExpireRootInPassAfterReplyOnAnotherPage(t *testing.T) {
	t.Parallel()
	board, _, clock := localRetentionFixture(t)
	root := sendTestMessage(t, board, SendRequest{Session: "bob", Body: "first batch root"})
	readAndAck(t, board, "bob", root.ID)
	agedAck(t, board, root.ID, "bob", clock.Add(-localRetention))
	simulateSQLite(t, board.path, fmt.Sprintf(`
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<%d)
INSERT INTO workbenchRequests(requestID,actorID,operation,inputDigest,result,checkoutIncarnation,at)
SELECT 'fixture-'||n,'alice','read','d','result','inc','synthetic' FROM seq
`, retentionBatchSize))
	reply, err := board.Reply(t.Context(), "alice", root.ID, "reply", "reply in second batch")
	if err != nil {
		t.Fatal(err)
	}
	readAndAck(t, board, "bob", reply.ID)
	agedAck(t, board, reply.ID, "bob", clock.Add(-localRetention))
	*clock = clock.Add(localSweepInterval)
	historyCount(t, board, "alice", 2)
	page := historyCount(t, board, "alice", 1)
	if page.Messages[0].ID != root.ID {
		t.Fatalf("first pass failed to leave the previously pinned root: %+v", page.Messages)
	}
	*clock = clock.Add(localSweepInterval)
	historyCount(t, board, "alice", 0)
}
