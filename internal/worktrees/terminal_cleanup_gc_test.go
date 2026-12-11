package worktrees

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gcProofFixture is one isolated projects root holding a checkout that
// `wb worktree gc` retired, exactly as gc files its delegated cleanup receipt.
type gcProofFixture struct {
	t                                  *testing.T
	root, worktree                     string
	repository, task, target, branch   string
	result                             CleanupResult
	sweptAt, retiredAt                 time.Time
	gcRoot, cleanupRoot, gcReceiptPath string
}

func newGCProofFixture(t *testing.T) *gcProofFixture {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	f := &gcProofFixture{
		t: t, root: root, repository: "acme/app", task: "merge-acme-app-main-1", target: "main", branch: "wb/integration/main/1",
		// A gc sweep names its directory when it starts; the checkout's own
		// cleanup transaction finishes minutes later, as on 2026-12-09.
		sweptAt:   time.Date(2026, 9, 26, 18, 57, 52, 904669000, time.UTC),
		retiredAt: time.Date(2026, 9, 26, 19, 1, 39, 686877000, time.UTC),
	}
	f.worktree = filepath.Join(root, ".worktrees", f.task, "github.com", "acme", "app")
	canonical, err := CanonicalRepositoryPath(root, f.repository)
	if err != nil {
		t.Fatal(err)
	}
	f.result = CleanupResult{ListResult: ListResult{
		Task: f.task, Repository: f.repository, WorktreeDir: f.worktree, CanonicalDir: canonical,
		Branch: f.branch, Base: f.target, HeadSHA: "head", RemoteTargetSHA: "target",
		Clean: true, IntegratedAtOrigin: true,
	}, Eligible: true, Applied: true, WorktreeGone: true, BranchDeleted: true}
	f.gcRoot = filepath.Join(root, ".wb", "reports", "worktree-gc")
	f.cleanupRoot = filepath.Join(root, ".wb", "reports", "worktree-cleanup")
	f.gcReceiptPath = f.writeGC(f.sweptAt, f.task, "acme-app", f.report(f.retiredAt))
	return f
}

func (f *gcProofFixture) report(at time.Time) cleanupReport {
	return cleanupReport{GeneratedAt: at, Phase: "applied", Apply: true, Task: f.task, Filter: f.repository, Results: []CleanupResult{f.result}}
}

func (f *gcProofFixture) writeJSON(path string, report cleanupReport) string {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	contents, err := json.Marshal(report)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *gcProofFixture) gcDir(sweptAt time.Time, task, repositorySegment string) string {
	return filepath.Join(f.gcRoot, sweptAt.Format(cleanupReportTimestampLayout), task, repositorySegment)
}

func (f *gcProofFixture) writeGC(sweptAt time.Time, task, repositorySegment string, report cleanupReport) string {
	f.t.Helper()
	return f.writeJSON(filepath.Join(f.gcDir(sweptAt, task, repositorySegment), "cleanup.json"), report)
}

func (f *gcProofFixture) writeCleanup(at time.Time, report cleanupReport) string {
	f.t.Helper()
	return f.writeJSON(filepath.Join(f.cleanupRoot, at.Format(cleanupReportTimestampLayout), "cleanup.json"), report)
}

func (f *gcProofFixture) lookup() (*TerminalCleanupProof, error) {
	f.t.Helper()
	return FindTerminalCleanupProof(f.root, f.repository, f.target, f.task, f.worktree, f.branch)
}

// mkdirAt creates a receipt directory and dates it, so the test does not
// depend on the host clock relative to the fixture's fixed instants.
func (f *gcProofFixture) mkdirAt(path string, at time.Time) {
	f.t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		f.t.Fatal(err)
	}
}

//nolint:paralleltest // t.Setenv isolates WB home and cannot run with t.Parallel.
func TestFindTerminalCleanupProofAcceptsCheckoutRetiredByGC(t *testing.T) {
	f := newGCProofFixture(t)
	// Neighbours a gc sweep also writes must not be mistaken for this identity.
	other := f.result
	other.Task = "other-task"
	f.writeGC(f.sweptAt, "other-task", "acme-app", cleanupReport{GeneratedAt: f.retiredAt, Phase: "applied", Apply: true, Task: "other-task", Results: []CleanupResult{other}})
	if err := os.MkdirAll(filepath.Join(f.gcRoot, "not-a-sweep"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A later cleanup that only retired the empty task namespace selects the
	// task but proves nothing about, and does not cast doubt on, the checkout.
	later := f.retiredAt.Add(48 * time.Hour)
	f.writeCleanup(later, cleanupReport{GeneratedAt: later, Phase: "applied", Apply: true, Task: f.task})

	proof, err := f.lookup()
	if err != nil {
		t.Fatalf("gc-retired checkout has no terminal proof: %v", err)
	}
	if proof.ReportPath != f.gcReceiptPath || !proof.GeneratedAt.Equal(f.retiredAt) || proof.Result.HeadSHA != "head" || proof.ReportSHA256 == "" {
		t.Fatalf("gc proof = %+v", proof)
	}
}

//nolint:paralleltest // t.Setenv isolates WB home and cannot run with t.Parallel.
func TestFindTerminalCleanupProofGCReceiptFailsClosed(t *testing.T) {
	cases := map[string]struct {
		mutate func(f *gcProofFixture)
		want   string
	}{
		"a gc receipt for another repository is not proof": {
			mutate: func(f *gcProofFixture) {
				if err := os.Rename(f.gcDir(f.sweptAt, f.task, "acme-app"), f.gcDir(f.sweptAt, f.task, "acme-other")); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "no terminal cleanup receipt",
		},
		"a gc receipt whose own task differs from its directory is not proof": {
			mutate: func(f *gcProofFixture) {
				report := f.report(f.retiredAt)
				report.Task = "other-task"
				f.writeJSON(f.gcReceiptPath, report)
			},
			want: "no terminal cleanup receipt",
		},
		"a receipt dated before its sweep began is untrustworthy": {
			mutate: func(f *gcProofFixture) {
				f.writeJSON(f.gcReceiptPath, f.report(f.sweptAt.Add(-time.Second)))
				// An earlier sweep's genuine success for the same identity
				// cannot outrank the untrustworthy receipt that follows it.
				f.writeGC(f.sweptAt.Add(-time.Minute), f.task, "acme-app", f.report(f.sweptAt.Add(-30*time.Second)))
			},
			want: "later cleanup receipt",
		},
		"a malformed gc receipt written after a success blocks it": {
			mutate: func(f *gcProofFixture) {
				laterSweep := f.retiredAt.Add(time.Hour)
				path := f.writeGC(laterSweep, f.task, "acme-app", f.report(laterSweep.Add(time.Minute)))
				if err := os.WriteFile(path, []byte(`{"generated_at":`), 0o600); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "later cleanup receipt",
		},
		"a gc sweep that never finished writing its receipt blocks an older success": {
			mutate: func(f *gcProofFixture) {
				// The sweep directory predates the success, but the
				// abandoned receipt directory was made after it.
				f.mkdirAt(f.gcDir(f.sweptAt.Add(-time.Minute), f.task, "acme-app"), f.retiredAt.Add(time.Minute))
			},
			want: "later cleanup receipt",
		},
		"an abandoned receipt within filesystem time resolution of a success blocks it": {
			mutate: func(f *gcProofFixture) {
				f.mkdirAt(f.gcDir(f.sweptAt.Add(-time.Minute), f.task, "acme-app"), f.retiredAt.Add(-fileSystemTimeSlack/2))
			},
			want: "later cleanup receipt",
		},
		"a sweep entry that is not a directory refuses lookup": {
			mutate: func(f *gcProofFixture) {
				if err := os.WriteFile(filepath.Join(f.gcRoot, f.retiredAt.Add(time.Hour).Format(cleanupReportTimestampLayout)), nil, 0o600); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "is not a real directory",
		},
		"a symlinked task directory refuses lookup": {
			mutate: func(f *gcProofFixture) {
				laterSweep := f.retiredAt.Add(time.Hour)
				target := filepath.Join(f.root, "elsewhere")
				f.writeJSON(filepath.Join(target, "acme-app", "cleanup.json"), f.report(laterSweep.Add(time.Minute)))
				if err := os.MkdirAll(filepath.Join(f.gcRoot, laterSweep.Format(cleanupReportTimestampLayout)), 0o700); err != nil {
					f.t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(f.gcRoot, laterSweep.Format(cleanupReportTimestampLayout), f.task)); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "not an inspectable real directory",
		},
		"a symlinked repository directory refuses lookup": {
			mutate: func(f *gcProofFixture) {
				laterSweep := f.retiredAt.Add(time.Hour)
				target := filepath.Join(f.root, "elsewhere")
				f.writeJSON(filepath.Join(target, "cleanup.json"), f.report(laterSweep.Add(time.Minute)))
				taskDir := filepath.Join(f.gcRoot, laterSweep.Format(cleanupReportTimestampLayout), f.task)
				if err := os.MkdirAll(taskDir, 0o700); err != nil {
					f.t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(taskDir, "acme-app")); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "not an inspectable real directory",
		},
		"a gc receipt that is not a regular file refuses lookup": {
			mutate: func(f *gcProofFixture) {
				if err := os.Rename(f.gcReceiptPath, f.gcReceiptPath+".real"); err != nil {
					f.t.Fatal(err)
				}
				if err := os.Symlink(f.gcReceiptPath+".real", f.gcReceiptPath); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "not an inspectable regular file",
		},
		"an incomplete receipt sharing the latest instant with a gc success blocks it": {
			mutate: func(f *gcProofFixture) {
				report := f.report(f.retiredAt)
				report.Results[0].Clean = false
				f.writeCleanup(f.retiredAt, report)
			},
			want: "does not prove",
		},
		"a later incomplete gc retirement supersedes an earlier cleanup success": {
			mutate: func(f *gcProofFixture) {
				if err := os.RemoveAll(f.gcRoot); err != nil {
					f.t.Fatal(err)
				}
				earlier := f.sweptAt.Add(-time.Hour)
				f.writeCleanup(earlier, f.report(earlier))
				report := f.report(f.retiredAt)
				report.Results[0].Applied = false
				f.writeGC(f.sweptAt, f.task, "acme-app", report)
			},
			want: "does not prove",
		},
		"a later incomplete cleanup in the other layout supersedes gc success": {
			mutate: func(f *gcProofFixture) {
				later := f.retiredAt.Add(time.Hour)
				report := f.report(later)
				report.Results[0].WorktreeGone = false
				f.writeCleanup(later, report)
			},
			want: "does not prove",
		},
		"an incomplete gc retirement does not prove retirement": {
			mutate: func(f *gcProofFixture) {
				report := f.report(f.retiredAt)
				report.Results[0].BranchDeleted = false
				f.writeJSON(f.gcReceiptPath, report)
			},
			want: "does not prove",
		},
		"a gc report root that is not a real directory refuses lookup": {
			mutate: func(f *gcProofFixture) {
				if err := os.RemoveAll(f.gcRoot); err != nil {
					f.t.Fatal(err)
				}
				if err := os.Symlink(f.cleanupRoot, f.gcRoot); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "is not a real directory",
		},
		"an uninspectable report root refuses lookup": {
			mutate: func(f *gcProofFixture) {
				reports := filepath.Join(f.root, ".wb", "reports")
				if err := os.RemoveAll(reports); err != nil {
					f.t.Fatal(err)
				}
				if err := os.WriteFile(reports, nil, 0o600); err != nil {
					f.t.Fatal(err)
				}
			},
			want: "inspect terminal cleanup report root",
		},
	}
	for name, tc := range cases {
		//nolint:paralleltest // newGCProofFixture calls t.Setenv, which cannot run in a parallel descendant.
		t.Run(name, func(t *testing.T) {
			f := newGCProofFixture(t)
			tc.mutate(f)
			if proof, err := f.lookup(); err == nil || proof != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("lookup = %+v, %v; want error containing %q", proof, err, tc.want)
			}
		})
	}
}

//nolint:paralleltest // t.Setenv isolates WB home and cannot run with t.Parallel.
func TestFindTerminalCleanupProofIgnoresGCReceiptAbandonedBeforeSuccess(t *testing.T) {
	f := newGCProofFixture(t)
	// An earlier sweep that crashed before writing its receipt, dated by its
	// own filesystem evidence before the success, cannot block it.
	f.mkdirAt(f.gcDir(f.sweptAt.Add(-time.Minute), f.task, "acme-app"), f.sweptAt.Add(-time.Hour))
	proof, err := f.lookup()
	if err != nil || proof.ReportPath != f.gcReceiptPath {
		t.Fatalf("earlier abandoned sweep blocked later success: %+v, %v", proof, err)
	}
}
