//go:build !windows

package messageboard

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/worktreesecure"
	"golang.org/x/sys/unix"
)

const localKeyName = "cursor.key"

const localBoardName = "messageboard"

func LocalKey(root string, create bool) ([]byte, error) {
	home, err := openLocalHome(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = home.Close() }()
	dir, err := openLocalBoardChild(home)
	if create && errors.Is(err, os.ErrNotExist) {
		if err := publishLocalKey(home, root, initializeLocalBoard, nil); err != nil {
			return nil, err
		}
		dir, err = openLocalBoardChild(home)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	key, err := readLocalKey(dir)
	if err != nil {
		return nil, err
	}
	if create {
		proven, err := localBoardHeader(dir)
		if err != nil || !proven {
			return nil, fmt.Errorf("%w: existing local MessageBoard format is unavailable: %v", ErrUnavailable, err)
		}
	}
	return key, nil
}

// A staged directory makes cursor.key and the board's default-mode marker
// visible together. Losing creators open the winner; an isolated pilot
// directory is never overwritten or given a default key.
func publishLocalKey(home *os.File, root string, initialize func(*os.File, string) error, afterMkdir func(string)) error {
	parent := int(home.Fd())
	staging := ".messageboard-" + rand.Text()
	if err := unix.Mkdirat(parent, staging, 0o700); err != nil {
		return err
	}
	defer func() { _ = unix.Unlinkat(parent, staging, unix.AT_REMOVEDIR) }()
	if afterMkdir != nil {
		afterMkdir(staging)
	}
	dir, err := worktreesecure.OpenPrivateChild(home, staging, false, func(name string) bool { return name == staging })
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	published := false
	defer func() {
		if !published {
			_ = unix.Unlinkat(int(dir.Fd()), localKeyName, 0)
			_ = unix.Unlinkat(int(dir.Fd()), "board.sqlite", 0)
			_ = unix.Unlinkat(int(dir.Fd()), "board.sqlite-journal", 0)
		}
	}()
	key := make([]byte, 32)
	rand.Read(key)
	if err := filewrite.WriteBytesImmutableAt(dir, localKeyName, key, 0o600, false, nil); err != nil {
		return err
	}
	if err := initialize(dir, filepath.Join(root, ".wb", staging, "board.sqlite")); err != nil {
		return err
	}
	err = filewrite.RenameNoReplace(parent, staging, parent, localBoardName, nil)
	if err != nil && !errors.Is(err, unix.EEXIST) {
		return err
	}
	published = err == nil
	return filewrite.SyncDir(home, nil)
}

func openLocalDirectory(root string) (*os.File, error) {
	home, err := openLocalHome(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = home.Close() }()
	return openLocalBoardChild(home)
}

func openLocalHome(root string) (*os.File, error) {
	base, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(root, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = base.Close() }()
	if err := verifyLocalDirectory(base, 0o022); err != nil {
		return nil, err
	}
	home, err := worktreesecure.OpenPrivateChild(base, ".wb", false, func(name string) bool { return name == ".wb" })
	if err != nil {
		return nil, err
	}
	if err := verifyLocalDirectory(home, 0o022); err != nil {
		_ = home.Close()
		return nil, err
	}
	return home, nil
}

func openLocalBoardChild(home *os.File) (*os.File, error) {
	dir, err := worktreesecure.OpenPrivateChild(home, localBoardName, false, func(name string) bool { return name == localBoardName })
	if err != nil {
		return nil, err
	}
	if err := verifyLocalDirectory(dir, 0o077); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return dir, nil
}

func verifyLocalDirectory(dir *os.File, permissionMask uint32) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &stat); err != nil {
		return err
	}
	if stat.Uid != uint32(os.Geteuid()) || uint32(stat.Mode)&permissionMask != 0 {
		return fmt.Errorf("%w: unsafe permissions on %s", ErrDenied, dir.Name())
	}
	return nil
}

func readLocalKey(dir *os.File) ([]byte, error) {
	fd, err := unix.Openat(int(dir.Fd()), localKeyName, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), localKeyName)
	defer func() { _ = file.Close() }()
	if err := checkPrivateFile(fd); err != nil {
		return nil, err
	}
	key, err := io.ReadAll(io.LimitReader(file, 33))
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%w: invalid private MessageBoard cursor key: %v", ErrDenied, err)
	}
	return key, nil
}

const localApplicationID = 0x57424d42

func initializeLocalBoard(dir *os.File, path string) error {
	if err := preparePrivateFile(dir, path); err != nil {
		return err
	}
	ctx := context.Background()
	dsn := boardDSN(path)
	if err := initialize(ctx, dsn, sql.Open); err != nil {
		return err
	}
	return withLocalSQLite(ctx, dsn, sql.Open, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", localApplicationID))
		return err
	})
}

// LocalBoardFormat identifies a default workspace even after key loss. It
// reads only the existing private SQLite file header.
func LocalBoardFormat(root string) (bool, error) {
	dir, err := openLocalDirectory(root)
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	return localBoardHeader(dir)
}

func localBoardHeader(dir *os.File) (bool, error) {
	fd, err := unix.Openat(int(dir.Fd()), "board.sqlite", unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false, err
	}
	file := os.NewFile(uintptr(fd), "board.sqlite")
	defer func() { _ = file.Close() }()
	if err := checkPrivateFile(fd); err != nil {
		return false, err
	}
	var header [100]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return false, err
	}
	return string(header[:16]) == "SQLite format 3\x00" &&
		binary.BigEndian.Uint32(header[60:64]) == 1 &&
		binary.BigEndian.Uint32(header[68:72]) == localApplicationID, nil
}

func verifyExistingLocalBoard(ctx context.Context, dir *os.File, dsn string) error {
	if err := checkBoardFiles(dir, "board.sqlite", 0); err != nil {
		return err
	}
	proven, err := localBoardHeader(dir)
	if err != nil || !proven {
		return fmt.Errorf("%w: existing local MessageBoard format is unavailable: %v", ErrUnavailable, err)
	}
	// The no-create SQLite open must also confirm the durable schema. An
	// apparently valid copied header is not a recoverable empty workspace.
	return withLocalSQLite(ctx, dsn, sql.Open, func(ctx context.Context, db *sql.DB) error {
		var tables int
		err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name IN ('workbenchActors','workbenchMessages','workbenchEntries','workbenchRequests','workbenchAllowances')").Scan(&tables)
		if err != nil || tables != 5 {
			return fmt.Errorf("%w: local MessageBoard schema is unavailable: %v", ErrUnavailable, err)
		}
		return nil
	})
}

func withLocalSQLite(ctx context.Context, dsn string, connect func(string, string) (*sql.DB, error), action func(context.Context, *sql.DB) error) error {
	db, err := connect("sqlite", dsn+"&mode=rw")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return action(ctx, db)
}
