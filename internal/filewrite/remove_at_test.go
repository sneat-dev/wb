package filewrite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveAtUnlinksRelativeToTheHeldDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	if err := RemoveAt(held, "a.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file remains: %v", err)
	}
	if err := RemoveAt(held, "a.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("absent file error = %v", err)
	}
}
