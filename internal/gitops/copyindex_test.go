package gitops

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCopyIndexKeepsTheContentAndTheModificationTime(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	source, destination := filepath.Join(directory, "index"), filepath.Join(directory, "copy")
	if err := os.WriteFile(source, []byte("entries"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_000, 0)
	if err := os.Chtimes(source, at, at); err != nil {
		t.Fatal(err)
	}
	if err := CopyIndex(source, destination); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(destination)
	if err != nil || string(data) != "entries" {
		t.Fatalf("copy = %q, %v", data, err)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(at) {
		t.Fatalf("the copy is dated %v, want %v: Git would trust times it must check", info.ModTime(), at)
	}
}

func TestCopyIndexReportsWhatItCannotCopy(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	index := filepath.Join(directory, "index")
	if err := os.WriteFile(index, []byte("entries"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, paths := range map[string][2]string{
		"missing source":           {filepath.Join(directory, "missing"), filepath.Join(directory, "a")},
		"source is a directory":    {directory, filepath.Join(directory, "b")},
		"destination has no place": {index, filepath.Join(directory, "missing", "c")},
	} {
		if err := CopyIndex(paths[0], paths[1]); err == nil {
			t.Errorf("%s: no error", name)
		}
		if _, err := os.Stat(paths[1]); err == nil {
			t.Errorf("%s: a failed copy left a file", name)
		}
	}
}
