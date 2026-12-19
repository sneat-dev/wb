package runqueue

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestLeaseHeartbeatRunsOnEachTickUntilRelease covers armHeartbeat's tick
// without relying on a real ticker winning a race against Release: in a
// synctest bubble, sleeping one interval fires the ticker exactly once, and
// Release then stops the loop so no further heartbeat runs.
func TestLeaseHeartbeatRunsOnEachTickUntilRelease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var beats atomic.Int32
		lease := &Lease{}
		lease.armHeartbeat(func() { beats.Add(1) })
		synctest.Wait()
		if got := beats.Load(); got != 0 {
			t.Fatalf("heartbeats before the first interval = %d, want 0", got)
		}
		for want := int32(1); want <= 2; want++ {
			time.Sleep(leaseHeartbeatInterval)
			synctest.Wait()
			if got := beats.Load(); got != want {
				t.Fatalf("heartbeats after %d intervals = %d", want, got)
			}
		}
		lease.Release()
		time.Sleep(3 * leaseHeartbeatInterval)
		synctest.Wait()
		if got := beats.Load(); got != 2 {
			t.Fatalf("heartbeats after Release = %d, want 2", got)
		}
	})
}
