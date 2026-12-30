package messageboard

import (
	"context"
	"crypto/cipher"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2sql"
	"github.com/dal-go/dalgo2sqlite"
	"github.com/dal-go/record"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

//go:embed schema.sql
var schemaSQL string

type Board struct {
	db        *dalgo2sqlite.Database
	authority Authority
	path      string
	cursor    cipher.AEAD
	local     bool
	now       func() time.Time
}

// Open initializes a board in a caller-verified isolated projects root.
// The CLI must never select this constructor for an existing operational root.
func Open(ctx context.Context, root string, authority Authority, key []byte) (*Board, error) {
	return open(ctx, root, authority, key, dalgo2sqlite.NewDatabaseWithOptions)
}

// OpenLocal opens the default board without changing existing directory modes.
func OpenLocal(ctx context.Context, root string, authority Authority, key []byte) (*Board, error) {
	return openWithDirectory(ctx, root, authority, key, dalgo2sqlite.NewDatabaseWithOptions, openLocalDirectory, true)
}

func open(ctx context.Context, root string, authority Authority, key []byte,
	connect func(string, dal.Schema, dalgo2sql.DbOptions) (*dalgo2sqlite.Database, error),
) (*Board, error) {
	return openWithDirectory(ctx, root, authority, key, connect, openPilotDirectory, false)
}

func openWithDirectory(ctx context.Context, root string, authority Authority, key []byte,
	connect func(string, dal.Schema, dalgo2sql.DbOptions) (*dalgo2sqlite.Database, error),
	openDirectory func(string) (*os.File, error), local bool,
) (*Board, error) {
	if !filepath.IsAbs(root) || authority == nil {
		return nil, ErrUsage
	}
	cursor, err := cursorCipher(key)
	if err != nil {
		return nil, err
	}
	dir, err := openDirectory(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()

	path := filepath.Join(root, ".wb", "messageboard", "board.sqlite")
	dsn := boardDSN(path)
	if local {
		if err := verifyExistingLocalBoard(ctx, dir, dsn); err != nil {
			return nil, err
		}
		dsn += "&mode=rw"
	} else {
		if err := preparePrivateFile(dir, path); err != nil {
			return nil, err
		}
		if err := initialize(ctx, dsn, sql.Open); err != nil {
			return nil, fmt.Errorf("%w: initialize SQLite: %w", ErrUnavailable, err)
		}
	}

	options := dalgo2sql.DbOptions{Recordsets: map[string]*dalgo2sql.Recordset{}}
	for table, keys := range map[string][]string{
		"workbenchActors": {"actorID"}, "workbenchMessages": {"messageID"}, "workbenchEntries": {"actorID", "messageID"},
		"workbenchRequests": {"requestID"}, "workbenchAllowances": {"sliceID"},
	} {
		var fields []dal.FieldRef
		for _, key := range keys {
			fields = append(fields, dal.Field(key))
		}
		options.Recordsets[table] = dalgo2sql.NewRecordset(table, dalgo2sql.Table, fields)
	}
	db, err := connect(dsn, dal.NewSchema(nil, nil), options)
	if err != nil {
		return nil, err
	}
	return &Board{db: db, authority: authority, path: path, cursor: cursor, local: local, now: time.Now}, nil
}

func boardDSN(path string) string {
	return (&url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)&_txlock=immediate"}).String()
}

func (b *Board) Close() error { return b.db.Close() }

func initialize(ctx context.Context, dsn string, connect func(string, string) (*sql.DB, error)) error {
	db, err := connect("sqlite", dsn)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var version, records int
	const schemaStatus = "SELECT user_version, (SELECT count(*) FROM sqlite_schema) FROM pragma_user_version"
	if err := tx.QueryRowContext(ctx, schemaStatus).Scan(&version, &records); err != nil {
		return err
	}
	switch version {
	case 1:
		return tx.Commit()
	case 0:
		if records != 0 {
			return errors.New("unrecognized SQLite board schema")
		}
	default:
		return fmt.Errorf("unrecognized SQLite board version %d", version)
	}
	if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
		return err
	}
	return tx.Commit()
}

type fields = map[string]any

func put(ctx context.Context, tx dal.ReadwriteTransaction, table string, key any, data fields) error {
	return tx.Insert(ctx, record.NewRecordWithData(record.NewKeyWithID(table, key), data))
}

// query keeps SQLite-specific indexed range queries and composite-key updates
// in the same DALgo transaction as the portable record operations.
func query(ctx context.Context, tx dal.ReadSession, text string, args ...any) ([][]any, error) {
	parameters := make([]dal.QueryArg, 0, len(args))
	for _, arg := range args {
		parameters = append(parameters, dal.QueryArg{Value: arg})
	}
	reader, err := tx.ExecuteQueryToRecordsetReader(ctx, dal.NewTextQuery(text, nil, parameters...))
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()
	var result [][]any
	for {
		row, rs, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) {
			return result, nil
		}
		if err != nil {
			return nil, err
		}
		values, err := row.Data(rs)
		if err != nil {
			return nil, err
		}
		result = append(result, values)
	}
}

func openPilotDirectory(root string) (*os.File, error) {
	base, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(root, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = base.Close() }()
	validate := func(name string) bool { return name == ".wb" || name == "messageboard" }
	state, err := worktreesecure.OpenPrivateChild(base, ".wb", true, validate)
	if err != nil {
		return nil, err
	}
	defer func() { _ = state.Close() }()
	return worktreesecure.OpenPrivateChild(state, "messageboard", true, validate)
}
