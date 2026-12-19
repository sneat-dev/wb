//go:build unix

package runqueue

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	unix "github.com/sneat-dev/wb/internal/unixcompat"
)

// Acquire's retry of a busy slot needs real flock contention, which the
// Windows build of unixcompat does not have (its Flock is a no-op), so this
// test is unix-only. The coverage ratchet measures this package on Linux.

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
