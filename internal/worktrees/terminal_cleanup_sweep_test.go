package worktrees

import (
	"os"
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
	options.ProjectsRoot = f.root
	normalized, err := normalizeCleanupOptions(options)
	if err != nil {
		f.t.Fatal(err)
	}
	normalized.ReportDir = filepath.Join(f.cleanupRoot, at.Format(cleanupReportTimestampLayout))
	path, err := writeCleanupReport(normalized, at, "applied", results, nil, nil, nil)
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
			return CleanupOptions{Task: f.task, Apply: true}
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
		//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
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

	//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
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

	//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
	t.Run("a sweep alone proves the checkout it retired", func(t *testing.T) {
		f := newGCProofFixture(t)
		if err := os.RemoveAll(f.gcRoot); err != nil {
			t.Fatal(err)
		}
		at := f.retiredAt.Add(time.Hour)
		path := f.writeSweepReport(at, sweep, failed(f), f.result)
		if proof, err := f.lookup(); err == nil || proof != nil || !strings.Contains(err.Error(), "no terminal cleanup receipt") {
			// failed(f) shares the identity, so the rows contradict.
			t.Fatalf("contradictory sweep rows became proof: %+v, %v", proof, err)
		}
		if err := os.RemoveAll(filepath.Dir(path)); err != nil {
			t.Fatal(err)
		}
		other := f.result
		other.Task = "other-task"
		path = f.writeSweepReport(at, sweep, other, f.result)
		proof, err := f.lookup()
		if err != nil || proof.ReportPath != path || !proof.GeneratedAt.Equal(at) {
			t.Fatalf("sole sweep receipt is not proof: %+v, %v", proof, err)
		}
	})

	for _, boundary := range []struct {
		name   string
		offset time.Duration
		blocks bool
	}{
		{"a later sweep with duplicate rows for one identity fails closed", time.Hour, true},
		{"a duplicate-row sweep at the proof's own instant fails closed", 0, true},
		{"an earlier duplicate-row sweep yields to a later exact proof", -time.Hour, false},
	} {
		//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
		t.Run(boundary.name, func(t *testing.T) {
			f := newGCProofFixture(t)
			f.writeSweepReport(f.retiredAt.Add(boundary.offset), sweep, f.result, f.result)
			proof, err := f.lookup()
			if boundary.blocks {
				if err == nil || proof != nil || !strings.Contains(err.Error(), "later cleanup receipt") {
					t.Fatalf("ambiguous sweep left the proof standing: %+v, %v", proof, err)
				}
				return
			}
			if err != nil || proof.ReportPath != f.gcReceiptPath {
				t.Fatalf("earlier ambiguous sweep blocked a later exact proof: %+v, %v", proof, err)
			}
		})
	}

	//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
	t.Run("a later failed sweep row defeats an earlier success", func(t *testing.T) {
		f := newGCProofFixture(t)
		f.writeSweepReport(f.retiredAt.Add(time.Hour), sweep, failed(f))
		if proof, err := f.lookup(); err == nil || !strings.Contains(err.Error(), "does not prove") {
			t.Fatalf("stale success overrode a later failed sweep row: %+v, %v", proof, err)
		}
	})

	//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
	t.Run("an earlier failed sweep row yields to a later named retirement", func(t *testing.T) {
		f := newGCProofFixture(t)
		f.writeSweepReport(f.sweptAt.Add(-time.Hour), sweep, failed(f))
		at := f.retiredAt.Add(time.Hour)
		path := f.writeSweepReport(at, CleanupOptions{Task: f.task, Apply: true}, f.result)
		proof, err := f.lookup()
		if err != nil || proof.ReportPath != path {
			t.Fatalf("named retirement after a failed sweep is not proof: %+v, %v", proof, err)
		}
	})

	// Receipts no writer emits: neither may authorize a retirement on its own,
	// nor cast doubt on an earlier exact proof.
	for _, malformed := range []struct {
		name   string
		report func(f *gcProofFixture, at time.Time, result CleanupResult) cleanupReport
	}{
		{"a task-less receipt that is not a sweep", func(_ *gcProofFixture, at time.Time, result CleanupResult) cleanupReport {
			return cleanupReport{GeneratedAt: at, Phase: "applied", Apply: true, Results: []CleanupResult{result}}
		}},
		{"a sweep that also names this task", func(f *gcProofFixture, at time.Time, result CleanupResult) cleanupReport {
			return cleanupReport{GeneratedAt: at, Phase: "applied", Apply: true, AllMerged: true, Task: f.task, Results: []CleanupResult{result}}
		}},
		{"a sweep that also lists this task", func(f *gcProofFixture, at time.Time, result CleanupResult) cleanupReport {
			return cleanupReport{GeneratedAt: at, Phase: "applied", Apply: true, AllMerged: true, Tasks: []string{f.task, "other-task"}, Results: []CleanupResult{result}}
		}},
		{"a sweep that also names another task", func(_ *gcProofFixture, at time.Time, result CleanupResult) cleanupReport {
			return cleanupReport{GeneratedAt: at, Phase: "applied", Apply: true, AllMerged: true, Task: "other-task", Results: []CleanupResult{result}}
		}},
	} {
		//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
		t.Run(malformed.name+" cannot authorize", func(t *testing.T) {
			f := newGCProofFixture(t)
			if err := os.RemoveAll(f.gcRoot); err != nil {
				t.Fatal(err)
			}
			at := f.retiredAt.Add(time.Hour)
			f.writeCleanup(at, malformed.report(f, at, f.result))
			if proof, err := f.lookup(); err == nil || proof != nil || !strings.Contains(err.Error(), "no terminal cleanup receipt") {
				t.Fatalf("malformed receipt authorized retirement: %+v, %v", proof, err)
			}
		})
		//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
		t.Run(malformed.name+" cannot block", func(t *testing.T) {
			f := newGCProofFixture(t)
			at := f.retiredAt.Add(time.Hour)
			f.writeCleanup(at, malformed.report(f, at, failed(f)))
			proof, err := f.lookup()
			if err != nil || proof.ReportPath != f.gcReceiptPath {
				t.Fatalf("malformed receipt was read as evidence: %+v, %v", proof, err)
			}
		})
	}
}
