package worktrees

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingRegistrationIndexRequiresEveryExactStageAndPath(t *testing.T) {
	t.Parallel()
	tree := "100644 blob abcd\twith\ttab\x00160000 commit ef01\tsubmodule\x00"
	exact := "100644 abcd 0\twith\ttab\x00160000 ef01 0\tsubmodule\x00"
	for _, scenario := range []struct {
		name, index, tree string
		want              bool
	}{
		{"exact", exact, tree, true}, {"empty", "", "", true}, {"extra intent", "100644 abcd 0\tfile\x00", "", false}, {"conflict stage", "100644 abcd 1\twith\ttab\x00160000 ef01 0\tsubmodule\x00", tree, false}, {"changed path", exact, "100644 blob abcd\tdifferent\x00160000 commit ef01\tsubmodule\x00", false}, {"changed mode", exact, "100755 blob abcd\twith\ttab\x00160000 commit ef01\tsubmodule\x00", false}, {"bad tree", exact, "invalid\x00160000 commit ef01\tsubmodule\x00", false}, {"nonempty tail", exact + "tail", tree, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			if got := missingRegistrationIndexMatchesTree(scenario.index, scenario.tree); got != scenario.want {
				t.Fatalf("got %v want %v", got, scenario.want)
			}
		})
	}
}

func TestMissingRegistrationSnapshotRefusesUnavailableAndUnfamiliarMetadata(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"closed-admin", "missing-required", "unexpected", "symlink-file", "oversized", "bad-logs", "extra-log", "symlink-logs", "nonempty-refs", "symlink-refs"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			path := t.TempDir()
			for _, name := range []string{"HEAD", "commondir", "gitdir", "index"} {
				if err := os.WriteFile(filepath.Join(path, name), []byte("test\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "missing-required":
				if err := os.Remove(filepath.Join(path, "index")); err != nil {
					t.Fatal(err)
				}
			case "unexpected":
				if err := os.WriteFile(filepath.Join(path, "locked"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink-file":
				if err := os.Remove(filepath.Join(path, "index")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(path, "HEAD"), filepath.Join(path, "index")); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				file, err := os.OpenFile(filepath.Join(path, "index"), os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err := file.Truncate((16 << 20) + 1); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			case "bad-logs", "extra-log":
				if err := os.Mkdir(filepath.Join(path, "logs"), 0700); err != nil {
					t.Fatal(err)
				}
				if scenario == "extra-log" {
					if err := os.WriteFile(filepath.Join(path, "logs", "other"), nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "symlink-logs":
				if err := os.Symlink(path, filepath.Join(path, "logs")); err != nil {
					t.Fatal(err)
				}
			case "nonempty-refs":
				if err := os.Mkdir(filepath.Join(path, "refs"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "refs", "private"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink-refs":
				if err := os.Symlink(path, filepath.Join(path, "refs")); err != nil {
					t.Fatal(err)
				}
			}
			directory, err := openAbsoluteDirectoryNoFollow(path, false)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "closed-admin" {
				if err := directory.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				t.Cleanup(func() { _ = directory.Close() })
			}
			if _, err := readMissingRegistrationSnapshot(directory); err == nil {
				t.Fatal("unsafe snapshot accepted")
			}
		})
	}
}

func TestMissingRegistrationSnapshotBindsContentsAndFileIdentities(t *testing.T) {
	t.Parallel()
	path := t.TempDir()
	for _, name := range []string{"HEAD", "commondir", "gitdir", "index"} {
		if err := os.WriteFile(filepath.Join(path, name), []byte("test\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	directory, err := openAbsoluteDirectoryNoFollow(path, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = directory.Close() })
	before, err := readMissingRegistrationSnapshot(directory)
	if err != nil {
		t.Fatal(err)
	}
	if !sameMissingRegistrationSnapshot(before, before) {
		t.Fatal("snapshot not equal to itself")
	}
	if err := os.Rename(filepath.Join(path, "HEAD"), filepath.Join(t.TempDir(), "saved")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "HEAD"), before.files["HEAD"], 0600); err != nil {
		t.Fatal(err)
	}
	after, err := readMissingRegistrationSnapshot(directory)
	if err != nil {
		t.Fatal(err)
	}
	if sameMissingRegistrationSnapshot(before, after) {
		t.Fatal("same-byte inode replacement accepted")
	}
	after.files["HEAD"] = []byte("changed")
	if sameMissingRegistrationSnapshot(before, after) {
		t.Fatal("changed content accepted")
	}
}

func TestMissingRegistrationMetadataReadFailuresPreserveSources(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"directory-read", "log-stat", "log-read", "log-file-open", "file-read", "file-second-open", "file-identity"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			path := t.TempDir()
			for _, name := range []string{"HEAD", "commondir", "gitdir", "index"} {
				if err := os.WriteFile(filepath.Join(path, name), []byte("test\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(path, "logs"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "logs", "HEAD"), []byte("retained log"), 0600); err != nil {
				t.Fatal(err)
			}
			directory, err := openAbsoluteDirectoryNoFollow(path, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = directory.Close() })
			ports := missingRegistrationMetadataIO{}.defaults()
			base := ports
			marker := errors.New("fixture metadata unavailable")
			switch scenario {
			case "directory-read":
				ports.readNames = func(*os.File) ([]string, error) { return nil, marker }
			case "log-stat":
				ports.stat = func(f *os.File) (os.FileInfo, error) {
					if f.Name() == "wb-repair-logs" {
						return nil, marker
					}
					return base.stat(f)
				}
			case "log-read":
				ports.readNames = func(f *os.File) ([]string, error) {
					if f.Name() == "wb-repair-logs" {
						return nil, marker
					}
					return base.readNames(f)
				}
			case "log-file-open":
				ports.openFile = func(f *os.File, name string) (*os.File, error) {
					if f.Name() == "wb-repair-logs" {
						return nil, marker
					}
					return base.openFile(f, name)
				}
			case "file-read":
				ports.readContent = func(*os.File) ([]byte, error) { return nil, marker }
			case "file-second-open":
				calls := 0
				ports.openFile = func(f *os.File, name string) (*os.File, error) {
					calls++
					if calls == 2 {
						return nil, marker
					}
					return base.openFile(f, name)
				}
			case "file-identity":
				ports.readContent = func(f *os.File) ([]byte, error) {
					content, err := base.readContent(f)
					if err != nil {
						return nil, err
					}
					if err := os.Rename(filepath.Join(path, "HEAD"), filepath.Join(t.TempDir(), "saved")); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(path, "HEAD"), content, 0600); err != nil {
						t.Fatal(err)
					}
					return content, nil
				}
			}
			if _, err := readMissingRegistrationSnapshotWithIO(directory, ports); err == nil {
				t.Fatal("metadata read failure accepted")
			}
			if content, err := os.ReadFile(filepath.Join(path, "logs", "HEAD")); err != nil || string(content) != "retained log" {
				t.Fatalf("source log changed: %q %v", content, err)
			}
		})
	}
}
