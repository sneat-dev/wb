package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/wbhome"
)

func TestBranchCleanupCoordinatorFaultsPreserveReportOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	base := BranchCleanupOptions{ProjectsRoot: root, Scope: BranchScopeRemote, Apply: true, Now: func() time.Time { return now }}
	for _, tc := range []struct {
		name        string
		failWriteAt int
		wantWrites  int
		wantError   string
	}{
		{name: "initial report fails before apply", failWriteAt: 1, wantWrites: 1, wantError: "injected report failure"},
		{name: "final report failure propagates", failWriteAt: 2, wantWrites: 2, wantError: "injected report failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			options := base
			options.ReportDir = filepath.Join(t.TempDir(), "reports")
			writes := 0
			ports := branchCleanupCoordinatorPorts{
				resolveHome: wbhome.Resolve,
				writeReport: func(dir string, options BranchCleanupOptions, at time.Time, results []BranchCleanupResult) (string, error) {
					writes++
					if writes == tc.failWriteAt {
						return "", errors.New("injected report failure")
					}
					return writeBranchCleanupReport(dir, options, at, results)
				},
			}
			_, err := branchCleanupWithPorts(context.Background(), options, ports)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || writes != tc.wantWrites {
				t.Fatalf("coordinator fault: writes=%d err=%v", writes, err)
			}
			if tc.failWriteAt == 1 {
				if _, err := os.Stat(filepath.Join(options.ReportDir, "cleanup.json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("initial report unexpectedly exists: %v", err)
				}
			}
		})
	}
	t.Run("WB home failure precedes the first report", func(t *testing.T) {
		t.Parallel()
		options := base
		options.ReportDir = ""
		ports := branchCleanupCoordinatorPorts{
			resolveHome: func(string) (wbhome.Resolution, error) {
				return wbhome.Resolution{}, errors.New("injected home failure")
			},
			writeReport: func(string, BranchCleanupOptions, time.Time, []BranchCleanupResult) (string, error) {
				t.Fatal("report written after home resolution failed")
				return "", nil
			},
		}
		_, err := branchCleanupWithPorts(context.Background(), options, ports)
		if err == nil || !strings.Contains(err.Error(), "resolve WB home for branch cleanup report: injected home failure") {
			t.Fatalf("home failure = %v", err)
		}
	})
	t.Run("missing repository selector fails during classification", func(t *testing.T) {
		t.Parallel()
		options := base
		options.Repository = "acme/missing"
		_, err := BranchCleanup(context.Background(), options)
		if err == nil || !strings.Contains(err.Error(), "acme/missing") {
			t.Fatalf("missing repository classification = %v", err)
		}
	})
	t.Run("invalid options refuse before classification or report", func(t *testing.T) {
		t.Parallel()
		options := base
		options.Scope = "invalid"
		_, err := BranchCleanup(context.Background(), options)
		if err == nil || !strings.Contains(err.Error(), "unsupported --scope") {
			t.Fatalf("invalid cleanup scope = %v", err)
		}
	})
}

func TestBranchCleanupCheckpointsEachCandidateBeforeContinuing(t *testing.T) {
	t.Parallel()
	for _, failAt := range []int{1, 2} {
		results := []BranchCleanupResult{{BranchEntry: BranchEntry{Repository: "acme/one", Branch: "one"}, Eligible: true}, {BranchEntry: BranchEntry{Repository: "acme/two", Branch: "two"}, Eligible: true}}
		writes := 0
		err := applyBranchCleanupWithCheckpoint(context.Background(), results, nil, BranchCleanupOptions{}, func(int) error {
			writes++
			want := "attempting"
			if writes == 2 {
				want = "failed"
			}
			if results[0].Outcome != want || results[1].Outcome != "" {
				t.Fatalf("checkpoint not between candidates: %+v", results)
			}
			if writes == failAt {
				return errors.New("disk full")
			}
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "disk full") || writes != failAt || results[1].Outcome != "" {
			t.Fatalf("writes=%d results=%+v err=%v", writes, results, err)
		}
	}
}

func TestBranchCleanupCancellationKeepsLastCheckpointAndStopsNextCandidate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	results := []BranchCleanupResult{{BranchEntry: BranchEntry{Repository: "acme/one"}, Eligible: true}, {BranchEntry: BranchEntry{Repository: "acme/two"}, Eligible: true}}
	writes := 0
	err := applyBranchCleanupWithCheckpoint(ctx, results, nil, BranchCleanupOptions{}, func(int) error {
		writes++
		if writes == 2 {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || writes != 2 || results[0].Outcome != "failed" || results[1].Outcome != "" {
		t.Fatalf("writes=%d results=%+v err=%v", writes, results, err)
	}
}

func TestBranchCleanupCancellationDuringMutationCheckpointsUncertainOutcome(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	results := []BranchCleanupResult{{BranchEntry: BranchEntry{Repository: "acme/app", Branch: "done"}, Eligible: true}, {Eligible: true}}
	snapshots := []string{}
	calls := 0
	err := applyBranchCleanupCandidates(ctx, results, nil, BranchCleanupOptions{}, func(index int) error { snapshots = append(snapshots, results[index].Outcome); return nil }, func(_ context.Context, result *BranchCleanupResult, _ map[string]string, _ BranchCleanupOptions) {
		calls++
		result.Error = "stale info from transport"
		cancel()
	})
	if !errors.Is(err, context.Canceled) || calls != 1 || strings.Join(snapshots, ",") != "attempting,uncertain" || !strings.Contains(results[0].Error, "stale info from transport") || results[1].Outcome != "" {
		t.Fatalf("calls=%d snapshots=%v results=%+v err=%v", calls, snapshots, results, err)
	}
}

func TestBranchCleanupCheckpointDoesNotLookLikeAnAggregateReceipt(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path, err := writeBranchCleanupReportNamed(root, "checkpoint.json", BranchCleanupOptions{}, time.Now(), []BranchCleanupResult{{Applied: true}}, nil, syncDirectoryAndAncestors, syncDirectory)
	if err != nil || filepath.Base(path) != "checkpoint.json" {
		t.Fatalf("path=%s err=%v", path, err)
	}
	if _, err := os.Stat(filepath.Join(root, "cleanup.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checkpoint created aggregate report: %v", err)
	}
}

func TestBranchCleanupProgressNamesAttemptedRef(t *testing.T) {
	t.Parallel()
	var progress strings.Builder
	results := []BranchCleanupResult{{BranchEntry: BranchEntry{Repository: "acme/app", Branch: "done"}, Eligible: true}}
	applyBranchCleanup(context.Background(), results, nil, BranchCleanupOptions{Progress: &progress}, time.Now())
	if !strings.Contains(progress.String(), "acme/app done (1/1)") || results[0].Outcome != "failed" {
		t.Fatalf("progress=%s result=%+v", progress.String(), results)
	}
}

func TestBranchCleanupRecoveryBundleMustSucceedBeforeDeletion(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			result := BranchCleanupResult{BranchEntry: BranchEntry{Repository: "acme/app", Branch: "reviewed", Scope: BranchScopeLocal, SupersededAtOrigin: true}, Eligible: true}
			applyBranchCleanupCandidateWithArchive(ctx, &result, map[string]string{"acme/app": t.TempDir()}, BranchCleanupOptions{}, func(context.Context, string, string, BranchCleanupResult) (string, error) {
				cancel() // No native ref mutation is permitted by this test fixture.
				if fail {
					return "", errors.New("archive refused")
				}
				return "durable.bundle", nil
			})
			if result.Applied {
				t.Fatal("deleted a ref without native evidence")
			}
			if fail {
				if !strings.Contains(result.Error, "archive refused") || result.RecoveryBundle != "" {
					t.Fatalf("result=%+v", result)
				}
			} else if result.RecoveryBundle != "durable.bundle" {
				t.Fatalf("lost recovery bundle: %+v", result)
			}
		})
	}
}
