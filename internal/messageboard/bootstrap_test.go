package messageboard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo/recordset"
	"github.com/dal-go/dalgo2sql"
	"github.com/dal-go/dalgo2sqlite"
	"github.com/fsnotify/fsnotify"
)

func TestUnavailableSQLiteOrWatcherConnectorProducesNoBoard(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	driverFailure := errors.New("fixture connector unavailable")
	auth := &testAuthority{}
	b, err := open(t.Context(), root, auth, make([]byte, 32),
		func(string, dal.Schema, dalgo2sql.DbOptions) (*dalgo2sqlite.Database, error) {
			return nil, driverFailure
		})
	if b != nil || !errors.Is(err, driverFailure) {
		t.Fatalf("DALgo connector refusal %+v: %v", b, err)
	}
	err = initialize(t.Context(), "board", func(string, string) (*sql.DB, error) { return nil, driverFailure })
	if !errors.Is(err, driverFailure) {
		t.Fatalf("SQLite bootstrap connector: %v", err)
	}
	watcher, err := (new(Board)).watch(func() (*fsnotify.Watcher, error) { return nil, driverFailure })
	if watcher != nil || !errors.Is(err, driverFailure) {
		t.Fatalf("watcher allocation %+v: %v", watcher, err)
	}
}

type faultRecordsetReader struct {
	dal.RecordsetReader
	row recordset.Row
	err error
}

func (r faultRecordsetReader) Next() (recordset.Row, recordset.Recordset, error) {
	return r.row, nil, r.err
}
func (r faultRecordsetReader) Close() error { return nil }

type faultRow struct {
	recordset.Row
	err error
}

func (r faultRow) Data(recordset.Recordset) ([]any, error) { return nil, r.err }

type faultReadSession struct {
	dal.ReadSession
	reader dal.RecordsetReader
}

func (s faultReadSession) ExecuteQueryToRecordsetReader(context.Context, dal.Query, ...recordset.Option) (dal.RecordsetReader, error) {
	return s.reader, nil
}

func TestDALgoRecordsetErrorsDoNotProducePartialResults(t *testing.T) {
	t.Parallel()
	driverFailure := errors.New("fixture produces a failed recordset")
	for _, r := range []faultRecordsetReader{{err: driverFailure}, {row: faultRow{err: driverFailure}}} {
		got, err := query(t.Context(), faultReadSession{reader: r}, "SELECT fixture")
		if !errors.Is(err, driverFailure) || len(got) != 0 {
			t.Errorf("driver result %+v: %v", got, err)
		}
	}
}

func TestEncodedRecordOverflowAndInvalidTimestampAbortBeforeStorage(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	q := outgoing{key: "fixture", kind: "peer", author: "alice", body: "message", roster: auth.roster,
		members: []Member{{Actor: "alice", Join: "j1"}, {Actor: "bob", Join: "j2"}}}
	at := time.Date(10002, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, now := range []time.Time{at, time.Now().UTC()} {
		if i == 1 {
			q.body = strings.Repeat("x", 100<<10)
		}
		err := board.db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, err := q.commit(ctx, tx, now)
			if r.ID != "" {
				t.Errorf("invalid content generated receipt %+v", r)
			}
			return err
		})
		if err == nil || i == 1 && !errors.Is(err, ErrCapacity) {
			t.Errorf("invalid content error %d: %v", i, err)
		}
	}
	p, err := board.List(t.Context(), "bob", ListRequest{Inbox: true})
	if err != nil || len(p.Messages) != 0 {
		t.Fatalf("invalid content became visible %+v: %v", p, err)
	}
}

func TestCheckoutQuotaCannotProceedWhenItsLedgerIsUnavailable(t *testing.T) {
	t.Parallel()
	board, auth := testBoard(t)
	simulateSQLite(t, board.path, "DROP TABLE workbenchRequests")
	req := outgoing{kind: "peer", roster: auth.roster}
	if err := req.verifyLimits(t.Context(), board.db); err == nil {
		t.Fatal("missing quota ledger accepted a send")
	}
}
