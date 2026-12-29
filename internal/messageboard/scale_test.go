package messageboard

import (
	"testing"
	"time"
)

func TestLargeBoardUsesBoundedCheckoutPagesAndResumesNewActivity(t *testing.T) {
	t.Parallel()
	board, _ := testBoard(t)
	// Synthetic historical rows from a revoked join establish a test fixture
	// at the pilot board's message ceiling. No normal writer skips its budgets.
	simulateSQLite(t, board.path, `
BEGIN;
CREATE TEMP TABLE fixture_slots(n INTEGER PRIMARY KEY);
WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<100000)
INSERT INTO fixture_slots SELECT n FROM seq;
INSERT INTO workbenchMessages(messageID,checkoutID,checkoutIncarnation,body,value)
SELECT 'fixture-'||n, 'checkout', 'inc', 'revoked fixture',
       json_object('schema',1,'value',json_object('id','fixture-'||n,'thread','fixture-'||n,
          'kind','peer','author','alice','at','2026-12-29T00:00:00Z','checkout','checkout',
          'audience',json_array(json_object('actor','bob','join','revoked'))),'revision',1)
FROM fixture_slots;
INSERT INTO workbenchEntries(actorID,messageID,seq,thread,checkoutID,checkoutIncarnation,joinID,pendingAck,unread)
SELECT 'bob','fixture-'||n,n,'fixture-'||n,'checkout','inc','revoked',1,1 FROM fixture_slots;
INSERT INTO workbenchActors VALUES('bob',100000);
COMMIT;
`)
	initial, err := board.List(t.Context(), "bob", ListRequest{Inbox: true, Worktree: "checkout"})
	if err != nil || len(initial.Messages) != 0 || initial.NextPage == "" || initial.Cursor == "" {
		t.Fatalf("first page of 100,000 rows %+v: %v", initial, err)
	}
	first, err := board.decodeCursor("bob", initial.NextPage, true)
	if err != nil || first.Last != pageSize || first.High != 100000 {
		t.Fatalf("cursor scanned beyond its bounded page %+v: %v", first, err)
	}
	next := sendTestMessage(t, board, SendRequest{Worktree: "checkout", Body: "after large snapshot"})
	woken, err := board.Wait(t.Context(), "bob", ListRequest{Cursor: initial.Cursor}, time.Second)
	if err != nil || len(woken.Messages) != 1 || woken.Messages[0].ID != next.ID {
		t.Fatalf("new activity after 100,000 historical messages %+v: %v", woken, err)
	}
}
