package filewrite

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertOnlyEntries(t *testing.T, directory string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("directory holds %v, want %v", names, want)
	}
}

func TestPublishNewPathPublishesCompleteContentOnce(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	path := filepath.Join(directory, "marker")
	if err := PublishNewPath(path, []byte("first"), 0o600, nil); err != nil {
		t.Fatal(err)
	}
	if err := PublishNewPath(path, []byte("second"), 0o600, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second publication = %v, want os.ErrExist", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "first" {
		t.Fatalf("published content = %q, %v; want the first kept", raw, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("published mode = %v, %v; want 0600", info, err)
	}
	assertOnlyEntries(t, directory, "marker")
}

func TestPublishNewPathNeverShowsAnUnfinishedFile(t *testing.T) {
	t.Parallel()
	fault := errors.New("stopped here")
	for _, step := range []Step{StepOpenOrCreate, StepChmod, StepWrite, StepSync, StepClose, StepLink} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			path := filepath.Join(directory, "marker")
			inj := &Injector{Step: step, Err: fault, Hook: func() {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unfinished file visible before %s: %v", step, err)
				}
			}}
			if err := PublishNewPath(path, []byte("content"), 0o600, inj); !errors.Is(err, fault) {
				t.Fatalf("publication = %v, want the injected fault", err)
			}
			assertOnlyEntries(t, directory)
			if err := PublishNewPath(path, []byte("content"), 0o600, nil); err != nil {
				t.Fatalf("publication after the fault: %v", err)
			}
		})
	}
}

func TestPublishNewPathReportsALostDirectorySyncAfterPublishing(t *testing.T) {
	t.Parallel()
	fault := errors.New("directory sync refused")
	for _, step := range []Step{StepOpenDirectory, StepDirSync} {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			path := filepath.Join(directory, "marker")
			if err := PublishNewPath(path, []byte("content"), 0o600, &Injector{Step: step, Err: fault}); !errors.Is(err, fault) {
				t.Fatalf("publication = %v, want the injected fault", err)
			}
			assertOnlyEntries(t, directory, "marker")
		})
	}
}
