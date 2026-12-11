package worktrees

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeSweepReport files a cleanup receipt through the production writer,
// exactly as `wb worktree retire` does and the historical
// `wb worktree cleanup --all-merged` sweep did, so a lookup
// reads what WB itself wrote rather than a hand-built fixture.
func (f *gcProofFixture) writeSweepReport(at time.Time, options CleanupOptions, results ...CleanupResult) string {
	f.t.Helper()
	options.ReportDir = filepath.Join(f.cleanupRoot, at.Format(cleanupReportTimestampLayout))
	path, err := writeCleanupReport(options, at, "applied", results, nil, nil, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return path
}

// Every shape the cleanup writer emits must be readable as terminal proof by
// the lookup that merge acknowledgement uses. On 2026-10-22 a fleet
// `wb worktree cleanup --all-merged` sweep wrote a receipt naming no task; the lookup refused it,
// leaving four landed merge receipts permanently unacknowledgeable.
//
//nolint:paralleltest // t.Setenv isolates WB home and cannot run with t.Parallel.
func TestFindTerminalCleanupProofReadsEveryShapeTheCleanupWriterEmits(t *testing.T) {
	neighbour := func(f *gcProofFixture) CleanupResult {
		other := f.result
		other.Task, other.Branch = "other-task", "other-task"
		other.WorktreeDir = filepath.Join(f.root, ".worktrees", "other-task", "github.com", "acme", "app")
		return other
	}
	for _, shape := range []struct {
		name    string
		options func(f *gcProofFixture) CleanupOptions
	}{
		{"named task", func(f *gcProofFixture) CleanupOptions {
			return CleanupOptions{Task: f.task, Tasks: []string{f.task}, Apply: true}
		}},
		{"several named tasks", func(f *gcProofFixture) CleanupOptions {
			return CleanupOptions{Tasks: []string{"other-task", f.task}, Apply: true}
		}},
		{"all-merged sweep", func(*gcProofFixture) CleanupOptions {
			return CleanupOptions{AllMerged: true, Apply: true}
		}},
		{"filtered all-merged sweep", func(f *gcProofFixture) CleanupOptions {
			return CleanupOptions{AllMerged: true, Apply: true, Filter: f.repository}
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			f := newGCProofFixture(t)
			at := f.retiredAt.Add(time.Hour)
			path := f.writeSweepReport(at, shape.options(f), neighbour(f), f.result)
			proof, err := f.lookup()
			if err != nil {
				t.Fatalf("%s receipt is not terminal proof: %v", shape.name, err)
			}
			if proof.ReportPath != path || !proof.GeneratedAt.Equal(at) || proof.Result.Task != f.task || proof.ReportSHA256 == "" {
				t.Fatalf("%s proof = %+v", shape.name, proof)
			}
		})
	}
}

// A sweep names no task, so only its result rows can bind it to an identity.
// Accepting it must not accept anything else: the row match stays exact, a
// later failed row still defeats an earlier success, and a task-less receipt
// that is not a sweep is still refused.
//
//nolint:paralleltest // t.Setenv isolates WB home and cannot run with t.Parallel.
func TestFindTerminalCleanupProofSweepBindsOnlyByExactResultRow(t *testing.T) {
	failed := func(f *gcProofFixture) CleanupResult {
		result := f.result
		result.Eligible, result.Applied, result.WorktreeGone, result.BranchDeleted = false, false, false, false
		result.Reason = "worktree has local changes"
		return result
	}
	sweep := CleanupOptions{AllMerged: true, Apply: true}

	t.Run("sweep without this identity proves nothing", func(t *testing.T) {
		f := newGCProofFixture(t)
		at := f.retiredAt.Add(time.Hour)
		other := f.result
		other.Task = "other-task"
		f.writeSweepReport(at, sweep, other)
		proof, err := f.lookup()
		if err != nil || proof.ReportPath != f.gcReceiptPath {
			t.Fatalf("foreign sweep row changed the proof: %+v, %v", proof, err)
		}
	})

	t.Run("duplicate rows for one identity are ambiguous", func(t *testing.T) {
		f := newGCProofFixture(t)
		at := f.retiredAt.Add(time.Hour)
		f.writeSweepReport(at, sweep, f.result, f.result)
		proof, err := f.lookup()
		if err != nil || proof.ReportPath != f.gcReceiptPath {
			t.Fatalf("ambiguous sweep became proof: %+v, %v", proof, err)
		}
	})

	t.Run("a later failed sweep row defeats an earlier success", func(t *testing.T) {
		f := newGCProofFixture(t)
		f.writeSweepReport(f.retiredAt.Add(time.Hour), sweep, failed(f))
		if proof, err := f.lookup(); err == nil || !strings.Contains(err.Error(), "does not prove") {
			t.Fatalf("stale success overrode a later failed sweep row: %+v, %v", proof, err)
		}
	})

	t.Run("an earlier failed sweep row yields to a later named retirement", func(t *testing.T) {
		f := newGCProofFixture(t)
		f.writeSweepReport(f.sweptAt.Add(-time.Hour), sweep, failed(f))
		at := f.retiredAt.Add(time.Hour)
		path := f.writeSweepReport(at, CleanupOptions{Task: f.task, Tasks: []string{f.task}, Apply: true}, f.result)
		proof, err := f.lookup()
		if err != nil || proof.ReportPath != path {
			t.Fatalf("named retirement after a failed sweep is not proof: %+v, %v", proof, err)
		}
	})

	t.Run("a task-less receipt that is not a sweep is refused", func(t *testing.T) {
		f := newGCProofFixture(t)
		at := f.retiredAt.Add(time.Hour)
		f.writeCleanup(at, cleanupReport{GeneratedAt: at, Phase: "applied", Apply: true, Results: []CleanupResult{failed(f)}})
		proof, err := f.lookup()
		if err != nil || proof.ReportPath != f.gcReceiptPath {
			t.Fatalf("task-less non-sweep receipt was read as evidence: %+v, %v", proof, err)
		}
	})

	t.Run("a sweep that also names a task selects only that task", func(t *testing.T) {
		f := newGCProofFixture(t)
		at := f.retiredAt.Add(time.Hour)
		f.writeCleanup(at, cleanupReport{GeneratedAt: at, Phase: "applied", Apply: true, AllMerged: true, Task: "other-task", Results: []CleanupResult{failed(f)}})
		proof, err := f.lookup()
		if err != nil || proof.ReportPath != f.gcReceiptPath {
			t.Fatalf("a sweep naming another task was read as evidence: %+v, %v", proof, err)
		}
	})
}
