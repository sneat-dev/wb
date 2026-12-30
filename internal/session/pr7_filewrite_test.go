package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sneat-dev/wb/internal/filewrite"
)

// errBoomPR7 is task-9 PR-7's sentinel injected failure, distinct from any
// other package's or task's sentinel so errors.Is never accidentally
// matches a different test's error by coincidence.
var errBoomPR7 = errors.New("pr7 boom")

// markerPublicationSteps are the steps before a marker becomes visible.
var markerPublicationSteps = []filewrite.Step{
	filewrite.StepOpenOrCreate, filewrite.StepChmod, filewrite.StepWrite, filewrite.StepSync, filewrite.StepClose, filewrite.StepLink,
}

// TestMarkParkedInjectedHonoursInjectedFailures stops the parked marker before
// each step of its publication: no marker may become visible, and the same call
// must work once the fault is gone.
func TestMarkParkedInjectedHonoursInjectedFailures(t *testing.T) {
	t.Parallel()
	for _, step := range markerPublicationSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			registered, err := Register(dir, Record{PID: os.Getpid(), WBSessionID: "pr7-park-" + string(step), Runtime: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			inj := &filewrite.Injector{Step: step, Err: errBoomPR7}
			if _, err := markParkedInjected(dir, registered.PID, "pr7-parked", inj); !errors.Is(err, errBoomPR7) {
				t.Fatalf("markParkedInjected(%s failure) = %v, want errBoomPR7", step, err)
			}
			if _, err := os.Lstat(parkedMarkerPath(dir, registered.WBSessionID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed %s left a marker behind: %v", step, err)
			}
			assertNoTemporaryFiles(t, filepath.Join(dir, "lifecycle"))
			if record, err := MarkParked(dir, registered.PID, "pr7-parked"); err != nil || record.Lifecycle != "parked" {
				t.Fatalf("MarkParked after the fault = %+v, %v", record, err)
			}
		})
	}
}

// TestMarkResumedInjectedHonoursInjectedFailures mirrors the park test above
// for the resumed marker.
func TestMarkResumedInjectedHonoursInjectedFailures(t *testing.T) {
	t.Parallel()
	for _, step := range markerPublicationSteps {
		t.Run(string(step), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			registered, err := Register(dir, Record{PID: os.Getpid(), WBSessionID: "pr7-resume-" + string(step), Runtime: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := markParkedInjected(dir, registered.PID, "pr7-parked", nil); err != nil {
				t.Fatal(err)
			}
			inj := &filewrite.Injector{Step: step, Err: errBoomPR7}
			if _, err := markResumedInjected(dir, registered.PID, "pr7-parked", "wbs-pr7-successor", inj); !errors.Is(err, errBoomPR7) {
				t.Fatalf("markResumedInjected(%s failure) = %v, want errBoomPR7", step, err)
			}
			if _, err := os.Lstat(resumedMarkerPath(dir, registered.WBSessionID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a failed %s left a marker behind: %v", step, err)
			}
			assertNoTemporaryFiles(t, filepath.Join(dir, "lifecycle"))
			if record, err := MarkResumed(dir, registered.PID, "pr7-parked", "wbs-pr7-successor"); err != nil || record.Lifecycle != "resumed" {
				t.Fatalf("MarkResumed after the fault = %+v, %v", record, err)
			}
		})
	}
}

// TestMarkParkedInjectedPublishesAt0600 asserts the mode of the published
// marker: only the owner may read which session was parked.
func TestMarkParkedInjectedPublishesAt0600(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	registered, err := Register(dir, Record{PID: os.Getpid(), WBSessionID: "pr7-mode", Runtime: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := markParkedInjected(dir, registered.PID, "pr7-parked", nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "lifecycle", registered.WBSessionID+".parked.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("published parked marker mode = %v, want 0600", info.Mode().Perm())
	}
}
