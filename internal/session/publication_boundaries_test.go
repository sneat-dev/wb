package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
)

func registeredBoundarySession(t *testing.T) (string, Record, []byte) {
	t.Helper()
	dir := t.TempDir()
	record, err := Register(dir, Record{PID: os.Getpid(), WBSessionID: "wbs-boundary", Machine: "test-machine"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(recordPath(dir, record.PID))
	if err != nil {
		t.Fatal(err)
	}
	return dir, record, raw
}

func TestRegistrationPublicationFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("hostname unavailable")
	for _, tc := range []struct {
		name     string
		hostname func() (string, error)
		want     string
	}{
		{"hostname error", func() (string, error) { return "", failure }, "resolve session machine"},
		{"empty hostname", func() (string, error) { return " \t", nil }, "hostname is empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			_, err := registerWithMachine(dir, Record{PID: os.Getpid()}, tc.hostname, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v", err)
			}
			if _, err := os.Stat(recordPath(dir, os.Getpid())); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected registration: %v", err)
			}
		})
	}
	t.Run("invalid timestamp preserves registration", func(t *testing.T) {
		t.Parallel()
		dir, record, prior := registeredBoundarySession(t)
		record.StartedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		if _, err := Register(dir, record); err == nil {
			t.Fatal("invalid year accepted")
		}
		got, err := os.ReadFile(recordPath(dir, record.PID))
		if err != nil || !bytes.Equal(got, prior) {
			t.Fatalf("registration changed: %v", err)
		}
	})
	for _, step := range []filewrite.Step{
		filewrite.StepOpenOrCreate, filewrite.StepChmod, filewrite.StepWrite, filewrite.StepSync, filewrite.StepClose, filewrite.StepRename,
	} {
		t.Run("a failed "+string(step)+" keeps the good record", func(t *testing.T) {
			t.Parallel()
			dir, record, prior := registeredBoundarySession(t)
			path := recordPath(dir, record.PID)
			changed := record
			changed.Model = "corrected-model"
			failure := errors.New("no space left")
			_, err := registerWithMachine(dir, changed, os.Hostname, &filewrite.Injector{Step: step, Err: failure})
			if !errors.Is(err, failure) || !strings.Contains(err.Error(), "write session record") {
				t.Fatalf("error = %v", err)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, prior) {
				t.Fatalf("a failed write changed the registration: %q, %v", got, err)
			}
			assertNoTemporaryFiles(t, dir)
			written, err := Register(dir, Record{PID: record.PID, Model: "corrected-model"})
			if err != nil || written.WBSessionID != record.WBSessionID {
				t.Fatalf("registration after recovery = %+v, %v; want session %s kept", written, err, record.WBSessionID)
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
				t.Fatalf("replaced record mode = %v, %v; LookupExact needs 0644", info, err)
			}
		})
	}
	t.Run("a reader never sees a half-written record", func(t *testing.T) {
		t.Parallel()
		dir, record, _ := registeredBoundarySession(t)
		changed := record
		changed.Model = "corrected-model"
		observed := false
		inj := &filewrite.Injector{Step: filewrite.StepSync, Hook: func() {
			observed = true
			if got, ok := readRecord(recordPath(dir, record.PID)); !ok || got.WBSessionID != record.WBSessionID || got.Model != record.Model {
				t.Errorf("reader saw %+v, %t while the record was being replaced", got, ok)
			}
			if views, err := List(dir); err != nil || len(views) != 1 {
				t.Errorf("list during replacement = %+v, %v; want the one session", views, err)
			}
		}}
		if _, err := registerWithMachine(dir, changed, os.Hostname, inj); err != nil || !observed {
			t.Fatalf("replacement = %v, observed %t", err, observed)
		}
		if got, ok := readRecord(recordPath(dir, record.PID)); !ok || got.Model != "corrected-model" {
			t.Fatalf("replaced record = %+v, %t", got, ok)
		}
	})
}

// A lost or half-written record would drop the thread binding with it, and the
// next thread could take the inbox over. So a failed write has to keep both.
func TestAFailedWriteDoesNotReleaseACodexThreadBinding(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bound, err := Register(dir, Record{PID: os.Getpid(), Runtime: "codex", NativeHarnessID: "thread-a"})
	if err != nil {
		t.Fatal(err)
	}
	if bound.ProcessStartedAt.IsZero() {
		t.Skip("no native process generation")
	}
	prior, err := os.ReadFile(recordPath(dir, bound.PID))
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("no space left")
	if _, err := registerWithMachine(dir, Record{PID: bound.PID, Runtime: "codex", Model: "corrected-model"}, os.Hostname, &filewrite.Injector{Step: filewrite.StepWrite, Err: failure}); !errors.Is(err, failure) {
		t.Fatalf("error = %v, want the write failure", err)
	}
	if _, err := RegisterWithThread(dir, Record{PID: bound.PID, Runtime: "codex", NativeHarnessID: "thread-b"}, ""); err == nil || !strings.Contains(err.Error(), "another Codex thread") {
		t.Fatalf("another thread after the failed write = %v, want a refusal", err)
	}
	if got, err := os.ReadFile(recordPath(dir, bound.PID)); err != nil || !bytes.Equal(got, prior) {
		t.Fatalf("record changed: %q, %v", got, err)
	}
	assertNoTemporaryFiles(t, dir)
}

// assertNoTemporaryFiles proves that a failed publication cleaned up after itself.
func assertNoTemporaryFiles(t *testing.T, directory string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), "tmp") {
			t.Fatalf("temporary file %s left in %s", entry.Name(), directory)
		}
	}
}

func TestLifecycleTimestampFailuresPreserveHistory(t *testing.T) {
	t.Parallel()
	for _, resumed := range []bool{false, true} {
		t.Run(map[bool]string{false: "park", true: "resume"}[resumed], func(t *testing.T) {
			t.Parallel()
			dir, record, prior := registeredBoundarySession(t)
			at := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			var err error
			var target string
			if resumed {
				if _, err := MarkParked(dir, record.PID, "parked"); err != nil {
					t.Fatal(err)
				}
				target = resumedMarkerPath(dir, record.WBSessionID)
				_, err = markResumedAt(dir, record.PID, "parked", "wbs-successor", nil, func() time.Time { return at })
			} else {
				target = parkedMarkerPath(dir, record.WBSessionID)
				_, err = markParkedAt(dir, record.PID, "parked", nil, func() time.Time { return at })
			}
			if err == nil {
				t.Fatal("invalid timestamp accepted")
			}
			if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("marker published: %v", err)
			}
			got, err := os.ReadFile(recordPath(dir, record.PID))
			if err != nil || !bytes.Equal(got, prior) {
				t.Fatalf("history changed: %v", err)
			}
		})
	}
}

func TestResumedPublicationBoundaries(t *testing.T) {
	t.Parallel()
	t.Run("marker directory unavailable", func(t *testing.T) {
		t.Parallel()
		dir, record, prior := registeredBoundarySession(t)
		if _, err := MarkParked(dir, record.PID, "parked"); err != nil {
			t.Fatal(err)
		}
		lifecycle := filepath.Join(dir, "lifecycle")
		inj := &filewrite.Injector{Step: filewrite.StepOpenDirectory, Hook: func() {
			if err := os.Rename(lifecycle, lifecycle+"-retained"); err != nil {
				t.Fatal(err)
			}
		}}
		_, err := markResumedInjected(dir, record.PID, "parked", "wbs-successor", inj)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("error = %v", err)
		}
		if _, err := os.Stat(filepath.Join(lifecycle+"-retained", record.WBSessionID+".resumed.json")); err != nil {
			t.Fatalf("published marker lost: %v", err)
		}
		got, err := os.ReadFile(recordPath(dir, record.PID))
		if err != nil || !bytes.Equal(got, prior) {
			t.Fatalf("history changed: %v", err)
		}
	})
	t.Run("directory sync failure", func(t *testing.T) {
		t.Parallel()
		dir, record, prior := registeredBoundarySession(t)
		if _, err := MarkParked(dir, record.PID, "parked"); err != nil {
			t.Fatal(err)
		}
		failure := errors.New("directory sync failure")
		_, err := markResumedInjected(dir, record.PID, "parked", "wbs-successor", &filewrite.Injector{Step: filewrite.StepDirSync, Err: failure})
		if !errors.Is(err, failure) {
			t.Fatalf("error = %v", err)
		}
		if marker, ok := readResumedMarker(dir, record.WBSessionID); !ok || marker.SuccessorWBSessionID != "wbs-successor" {
			t.Fatal("published marker lost")
		}
		got, err := os.ReadFile(recordPath(dir, record.PID))
		if err != nil || !bytes.Equal(got, prior) {
			t.Fatalf("history changed: %v", err)
		}
	})
	t.Run("identical concurrent publication", func(t *testing.T) {
		t.Parallel()
		dir, record, prior := registeredBoundarySession(t)
		if _, err := MarkParked(dir, record.PID, "parked"); err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC()
		marker := resumedLifecycleMarker{SchemaVersion: 1, WBSessionID: record.WBSessionID, ParkedSessionID: "parked", SuccessorWBSessionID: "wbs-successor", At: at}
		raw, err := json.MarshalIndent(marker, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, '\n')
		inj := &filewrite.Injector{Step: filewrite.StepOpenOrCreate, Hook: func() {
			if err := os.WriteFile(resumedMarkerPath(dir, record.WBSessionID), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}}
		got, err := markResumedAt(dir, record.PID, "parked", "wbs-successor", inj, func() time.Time { return at })
		if err != nil || got.Lifecycle != "resumed" {
			t.Fatalf("retry = %+v, %v", got, err)
		}
		stored, err := os.ReadFile(resumedMarkerPath(dir, record.WBSessionID))
		if err != nil || !bytes.Equal(stored, raw) {
			t.Fatalf("concurrent marker changed: %v", err)
		}
		stored, err = os.ReadFile(recordPath(dir, record.PID))
		if err != nil || !bytes.Equal(stored, prior) {
			t.Fatalf("history changed: %v", err)
		}
	})
}

func TestResumedMarkerDirectoryReplacementIsRefused(t *testing.T) {
	t.Parallel()
	dir, record, prior := registeredBoundarySession(t)
	if _, err := MarkParked(dir, record.PID, "parked"); err != nil {
		t.Fatal(err)
	}
	_, err := markResumedWithIO(dir, record.PID, "parked", "wbs-successor", nil, time.Now, func(path string, mode os.FileMode) error {
		if err := os.Rename(path, path+"-retained"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("replacement"), 0o600); err != nil {
			t.Fatal(err)
		}
		return os.MkdirAll(path, mode)
	})
	if err == nil {
		t.Fatal("directory replacement accepted")
	}
	got, err := os.ReadFile(recordPath(dir, record.PID))
	if err != nil || !bytes.Equal(got, prior) {
		t.Fatalf("history changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "lifecycle-retained", record.WBSessionID+".resumed.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resumed marker published: %v", err)
	}
}
