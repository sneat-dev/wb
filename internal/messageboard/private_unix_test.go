//go:build !windows

package messageboard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateSQLitePathsRefuseSymlinksAndInaccessibleDirectoryHandles(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"board.sqlite", "board.sqlite-journal", "board.sqlite-wal", "board.sqlite-shm"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(root, ".wb", "messageboard")
			if err := os.MkdirAll(data, 0o700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, "irrelevant")
			if err := os.WriteFile(target, []byte("preserve"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(data, name)); err != nil {
				t.Fatal(err)
			}
			if board, err := Open(t.Context(), root, &testAuthority{}, make([]byte, 32)); err == nil {
				_ = board.Close()
				t.Fatal("SQLite followed a symlink")
			}
			contents, err := os.ReadFile(target)
			if err != nil || string(contents) != "preserve" {
				t.Fatalf("target changed: %q, %v", contents, err)
			}
		})
	}
}

func TestPrivateFileChecksRejectRevokedOrPublicDescriptors(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "board.sqlite")
	if err := preparePrivateFile(dir, path); !errors.Is(err, ErrDenied) {
		_ = dir.Close()
		t.Fatalf("public directory: %v", err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if err := preparePrivateFile(dir, path); err == nil {
		t.Error("closed directory was accepted")
	}
	if err := checkPrivateFile(-1); err == nil {
		t.Error("closed file was accepted")
	}
}

func TestBoardRefusesSymlinkedMessageBoardDirectory(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".wb")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "other")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(state, "messageboard")); err != nil {
		t.Fatal(err)
	}
	if b, err := Open(t.Context(), root, &testAuthority{}, make([]byte, 32)); err == nil {
		_ = b.Close()
		t.Fatal("SQLite followed a symlinked board directory")
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("target changed: %v, %v", entries, err)
	}
}

func TestSQLiteSidecarCanVanishWithoutRelaxingFileProtection(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	held, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	const name = "board.sqlite-journal"
	path := filepath.Join(directory, name)
	write := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte("journal"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remove := func() {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkPrivateSidecar(held, name, nil); err != nil {
		t.Fatalf("absent sidecar: %v", err)
	}
	write()
	if err := checkPrivateSidecar(held, name, nil); err != nil {
		t.Fatalf("private sidecar: %v", err)
	}
	if err := checkPrivateSidecar(held, name, remove); err != nil {
		t.Fatalf("unlinked SQLite journal: %v", err)
	}
	write()
	if err := checkPrivateSidecar(held, name, func() { remove(); write() }); !errors.Is(err, ErrDenied) {
		t.Fatalf("replacement sidecar: %v", err)
	}
	primary := filepath.Join(directory, "board.sqlite")
	if err := os.WriteFile(primary, []byte("primary"), 0o600); err != nil {
		t.Fatal(err)
	}
	database, err := os.Open(primary)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivateFile(int(database.Fd())); !errors.Is(err, ErrDenied) {
		t.Fatalf("unlinked primary database: %v", err)
	}
	if err := os.Link(path, filepath.Join(directory, "hardlink")); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivateSidecar(held, name, nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("hard-linked sidecar: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivateSidecar(held, name, nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("public sidecar: %v", err)
	}
}
