//go:build !windows

package messageboard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestLocalCursorKeyIsPublishedAtomicallyAndNeverChanges(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read before creation = %v", err)
	}
	var keys [8][]byte
	var failures [8]error
	var running sync.WaitGroup
	for index := range keys {
		running.Go(func() { keys[index], failures[index] = LocalKey(root, true) })
	}
	running.Wait()
	for index, key := range keys {
		if failures[index] != nil || len(key) != 32 || !bytes.Equal(key, keys[0]) {
			t.Fatalf("creator %d returned key length %d and error %v", index, len(key), failures[index])
		}
	}
	for path, mode := range map[string]os.FileMode{
		home: 0o755, filepath.Join(home, localBoardName): 0o700,
		filepath.Join(home, localBoardName, localKeyName): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("%s expected mode %o: %v %v", path, mode, info, err)
		}
	}
	names, err := os.ReadDir(home)
	if err != nil || len(names) != 1 || names[0].Name() != localBoardName {
		t.Fatalf("publication left extra workspace entries: %v, %v", names, err)
	}
}

func TestLocalCursorKeyRefusesUntrustedExistingState(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	board := filepath.Join(home, localBoardName)
	key := filepath.Join(board, localKeyName)
	if _, err := LocalKey(root, true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing home: %v", err)
	}
	if err := os.MkdirAll(board, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("isolated directory accepted as default board: %v", err)
	}
	if err := os.Symlink(home, key); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, true); err == nil {
		t.Fatal("symlinked key accepted")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("short cursor key: %v", err)
	}
	if err := os.WriteFile(key, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(key, filepath.Join(board, "linked-key")); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("hard-linked key: %v", err)
	}
	if err := os.Chmod(board, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("shared-readable board directory: %v", err)
	}
	if err := os.Chmod(home, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("shared-writable home: %v", err)
	}
}

func TestLocalBoardPublicationFailureKeepsTheFinalDirectoryAbsent(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := openLocalHome(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	refusal := errors.New("injected SQLite startup error")
	if err := publishLocalKey(held, root, func(*os.File, string) error { return refusal }); !errors.Is(err, refusal) {
		t.Fatalf("publication returned %v", err)
	}
	after, err := os.ReadDir(home)
	if err != nil || len(after) != 0 {
		t.Fatalf("failed publication left %v, %v", after, err)
	}
	if _, err := LocalKey(root, true); err != nil {
		t.Fatalf("retry after failed publication: %v", err)
	}
	db := filepath.Join(home, localBoardName, "board.sqlite")
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	if _, err := LocalKey(root, true); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing SQLite board was recreated during create: %v", err)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("verification created the missing board: %v", err)
	}
}

func TestOpenLocalRejectsMissingOrTruncatedSQLiteWithoutRecreating(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, ".wb")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := LocalKey(root, true)
	if err != nil {
		t.Fatal(err)
	}
	authority := &testAuthority{}
	board, err := OpenLocal(t.Context(), root, authority, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := board.Close(); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(home, localBoardName, "board.sqlite")
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLocal(t.Context(), root, authority, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("opened missing SQLite workspace: %v", err)
	}
	if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary open recreated the database: %v", err)
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLocal(t.Context(), root, authority, key); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("opened truncated SQLite workspace: %v", err)
	}
	if info, err := os.Stat(db); err != nil || info.Size() != 0 {
		t.Fatalf("ordinary open rewrote the truncated database: %v, %v", info, err)
	}
}
