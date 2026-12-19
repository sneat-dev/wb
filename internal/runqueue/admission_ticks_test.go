package runqueue

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// These tests drive, on every run, the paths that the package's older tests
// reach only when a real timer, ticker or deadline happens to fire in time:
// lease heartbeats and the reaping of stale records (Acquire's retry of a
// busy slot is in admission_ticks_unix_test.go). They run in testing/synctest
// bubbles, whose fake clock moves only when every goroutine in it is
// blocked, so no wall-clock pause can change their outcome.
//
// Their argv is not a go command, whose classification also reads GOFLAGS
// (-race or -cover there makes `go test` a race-or-cover job): golangci-lint
// with a broad scope is always a broad job, and staticcheck always focused.
var (
	broadLintArgv   = []string{"golangci-lint", "run", "./..."}
	focusedLintArgv = []string{"staticcheck", "./internal/runqueue"}
)

// holderUpdates returns the UpdatedAt of every record in dir.
func holderUpdates(t *testing.T, dir string) []time.Time {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var updates []time.Time
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var holder Holder
		if err := json.Unmarshal(raw, &holder); err != nil {
			t.Fatal(err)
		}
		updates = append(updates, holder.UpdatedAt)
	}
	return updates
}

//nolint:paralleltest // SetNumCPUForTest changes the package-wide admission CPU count.
func TestHeavyLeaseHeartbeatRefreshesItsHolderRecordOnEachTick(t *testing.T) {
	defer SetNumCPUForTest(18)()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		admission, err := Admit(context.Background(), root, broadLintArgv, heavyTestParticipant("heavy"), nil)
		if err != nil || admission.Lease == nil || admission.Units == 0 {
			t.Fatalf("heavy admission = %+v, %v", admission, err)
		}
		start := time.Now().UTC()
		for tick := 1; tick <= 2; tick++ {
			time.Sleep(leaseHeartbeatInterval)
			synctest.Wait()
			want := start.Add(time.Duration(tick) * leaseHeartbeatInterval)
			if updates := holderUpdates(t, heavyRunningDir(root)); len(updates) != 1 || !updates[0].Equal(want) {
				t.Fatalf("after %d heartbeat intervals the holder records were updated at %v, want one at %v", tick, updates, want)
			}
		}
		admission.Lease.Release()
		if holders := readHeavyHolders(root); len(holders) != 0 {
			t.Fatalf("holders after Release = %+v", holders)
		}
	})
}

//nolint:paralleltest // SetNumCPUForTest changes the package-wide admission CPU count.
func TestSmallMachineAdmissionHeartbeatsItsAnnouncementOnEachTick(t *testing.T) {
	defer SetNumCPUForTest(4)()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		admission, err := Admit(context.Background(), root, broadLintArgv, Participant{PID: os.Getpid(), Summary: "small"}, nil)
		if err != nil || admission.Lease == nil || admission.Units != smallMachineUnits(KindBroad, Budget()) {
			t.Fatalf("small-machine admission = %+v, %v", admission, err)
		}
		holders := readHolders(root, Budget())
		if len(holders) != admission.Units {
			t.Fatalf("announced holders = %d, want one per held slot (%d)", len(holders), admission.Units)
		}
		start := time.Now().UTC()
		time.Sleep(leaseHeartbeatInterval)
		synctest.Wait()
		beaten := readHolders(root, Budget())
		if len(beaten) != admission.Units {
			t.Fatalf("holders after one heartbeat interval = %d, want %d", len(beaten), admission.Units)
		}
		for _, holder := range beaten {
			if want := start.Add(leaseHeartbeatInterval); !holder.UpdatedAt.Equal(want) {
				t.Fatalf("announcement updated at %v after one heartbeat interval, want %v", holder.UpdatedAt, want)
			}
		}
		admission.Lease.Release()
		if holders := readHolders(root, Budget()); len(holders) != 0 {
			t.Fatalf("holders after Release = %+v", holders)
		}
	})
}

//nolint:paralleltest // SetNumCPUForTest changes the package-wide admission CPU count.
func TestFocusedJobOnALargeMachineIsAdmittedAtOnceWithItsShare(t *testing.T) {
	defer SetNumCPUForTest(18)()
	root := t.TempDir()
	admission, err := Admit(context.Background(), root, focusedLintArgv, heavyTestParticipant("focused"), nil)
	if err != nil || admission.Lease == nil || admission.Units != focusedShare() || admission.Waited != 0 {
		t.Fatalf("focused admission = %+v, %v; want %d units at once", admission, err, focusedShare())
	}
	admission.Lease.Release()
}

// TestReadHeavyHoldersReapsStaleTempFilesAndAgedRecordsAtOnce runs in a
// synctest bubble, so "now" is the bubble's fixed clock for both the records
// it writes and the staleness readHeavyHolders judges: the fresh entries are
// exactly zero old, the aged ones decades older than staleAfter.
func TestReadHeavyHoldersReapsStaleTempFilesAndAgedRecordsAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		dir := heavyRunningDir(root)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		write := func(name string, data []byte, modified time.Time) string {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, modified, modified); err != nil {
				t.Fatal(err)
			}
			return path
		}
		now := time.Now()
		freshTemp := write(".tmp-fresh", []byte("{"), now)
		staleTemp := write(".tmp-stale", []byte("{"), time.Unix(1, 0))
		aged, err := json.Marshal(Holder{Participant: Participant{PID: os.Getpid()}, Units: 1, StartedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0)})
		if err != nil {
			t.Fatal(err)
		}
		agedRecord := write("aged.json", aged, now)
		live, err := json.Marshal(Holder{Participant: Participant{PID: os.Getpid()}, Units: 2, StartedAt: now.UTC(), UpdatedAt: now.UTC()})
		if err != nil {
			t.Fatal(err)
		}
		write("live.json", live, now)

		holders := readHeavyHolders(root)
		if len(holders) != 1 || holders[0].Units != 2 {
			t.Fatalf("holders = %+v, want only the live one", holders)
		}
		for path, wantKept := range map[string]bool{freshTemp: true, staleTemp: false, agedRecord: false} {
			if _, err := os.Stat(path); (err == nil) != wantKept {
				t.Errorf("%s kept = %t, want %t", filepath.Base(path), err == nil, wantKept)
			}
		}
	})
}
