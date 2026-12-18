package runqueue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// These tests drive, on every run, the paths that the package's older tests
// reach only when a real timer, ticker or deadline happens to fire in time:
// lease heartbeats, Acquire's retry of a busy slot, and the reaping of stale
// records. Waiting runs in a testing/synctest bubble, whose fake clock moves
// only when every goroutine in it is blocked.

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
		admission, err := Admit(context.Background(), root, broadArgv, heavyTestParticipant("heavy"), nil)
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
		admission, err := Admit(context.Background(), root, broadArgv, Participant{PID: os.Getpid(), Summary: "small"}, nil)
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
		for _, holder := range readHolders(root, Budget()) {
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
	admission, err := Admit(context.Background(), root, []string{"go", "vet", "./internal/runqueue"}, heavyTestParticipant("focused"), nil)
	if err != nil || admission.Lease == nil || admission.Units != focusedShare() || admission.Waited != 0 {
		t.Fatalf("focused admission = %+v, %v; want %d units at once", admission, err, focusedShare())
	}
	admission.Lease.Release()
}

func TestAcquireRetriesABusySlotOnEachTickUntilCancelled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		root := t.TempDir()
		directory := queueRoot(root)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		// Another holder keeps the only slot: its own open file holds the
		// flock, as a concurrent WB command would.
		busy, err := os.OpenFile(filepath.Join(directory, "slot-00.lock"), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = busy.Close() })
		if err := unix.Flock(int(busy.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		// Acquire asks Done once per attempt: the first attempt's wait ends
		// with the fake retry interval, and the second is cancelled.
		ctx := newCancelAtDoneCall(2)
		lease, waited, err := Acquire(ctx, root, 1, 1)
		if !errors.Is(err, context.Canceled) || lease != nil {
			t.Fatalf("Acquire on a busy slot = %v, %v; want cancellation", lease, err)
		}
		if calls := ctx.calls.Load(); calls != 2 || waited != retryInterval {
			t.Fatalf("Done calls = %d, waited %v; want two attempts one retry interval apart", calls, waited)
		}
		// The slot is still the other holder's, and nothing was left locked.
		if err := unix.Flock(int(busy.Fd()), unix.LOCK_UN); err != nil {
			t.Fatal(err)
		}
		lease, _, err = Acquire(context.Background(), root, 1, 1)
		if err != nil || lease == nil {
			t.Fatalf("Acquire once the slot is free = %v, %v", lease, err)
		}
		lease.Release()
	})
}

func TestReadHeavyHoldersReapsStaleTempFilesAndAgedRecordsAtOnce(t *testing.T) {
	t.Parallel()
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
}
