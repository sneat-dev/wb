package runqueue

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// cancelAtDoneCall is a context cancelled at its closeAt-th Done call: it
// has one Done channel, closed during that call, and Err reports
// context.Canceled from then on. admitHeavyWithLock calls Done once in the
// select at the top of each iteration and once in sleepOrDone, so closeAt 2
// lets the first iteration pass its top check and cancels just before that
// iteration's wait. The test runs in a synctest bubble, where the wait's
// time.After cannot fire while the admission goroutine is still running, so
// the closed Done always wins: whichever wait branch the arranged state
// selects is entered on every run, never by timing.
type cancelAtDoneCall struct {
	context.Context
	done    chan struct{}
	once    sync.Once
	calls   atomic.Int32
	closeAt int32
}

func newCancelAtDoneCall(closeAt int32) *cancelAtDoneCall {
	return &cancelAtDoneCall{Context: context.Background(), done: make(chan struct{}), closeAt: closeAt}
}

func (c *cancelAtDoneCall) Done() <-chan struct{} {
	if c.calls.Add(1) >= c.closeAt {
		c.once.Do(func() { close(c.done) })
	}
	return c.done
}

func (c *cancelAtDoneCall) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

// heavyWaiterAt registers a heavy waiter created at an explicit time. The
// queue orders waiters by creation time and only falls back to comparing
// file names on a tie, and a name carries the process-wide, unpadded ticket
// sequence, so equal times would order by how many tickets the process
// registered before. Every waiter here gets a distinct time instead.
func heavyWaiterAt(t *testing.T, root, summary string, createdAt time.Time) *Ticket {
	t.Helper()
	ticket := registerAtTime(root, namespaceHeavy, heavyWaitingDir(root), Participant{PID: os.Getpid(), Summary: summary}, createdAt)
	if ticket.pathLocked() == "" {
		t.Fatalf("register waiter %q", summary)
	}
	t.Cleanup(ticket.Forget)
	return ticket
}

// announceLiveHolder publishes a running heavy holder owned by this live
// process, as a native admission would. Holders are only counted and
// summed, never ordered, so their shared start time decides nothing.
func announceLiveHolder(t *testing.T, root string, units int, startedAt time.Time) {
	t.Helper()
	if _, ok := announceHeavyHolder(root, Participant{PID: os.Getpid(), Summary: "running"}, units, startedAt); !ok {
		t.Fatal("announce a running holder")
	}
}

// cancelPoint is where an admission is cancelled: closeAt is the Done call
// that cancels, and locks how many lock attempts the admission makes first.
type cancelPoint struct {
	name    string
	closeAt int32
	locks   int
}

// firstWait cancels during the first iteration's wait. afterOneRetry lets
// that wait end (in the bubble, the fake retry interval passes at once), so
// the branch's continue runs and the loop decides again, then cancels during
// the second iteration's wait.
func firstWait(locks int) cancelPoint     { return cancelPoint{"at the first wait", 2, locks} }
func afterOneRetry(locks int) cancelPoint { return cancelPoint{"after one retry", 4, locks} }

//nolint:paralleltest // SetNumCPUForTest changes the package-wide admission CPU count.
func TestHeavyAdmissionCancellationEntersEveryWaitBranch(t *testing.T) {
	defer SetNumCPUForTest(16)()
	realLock := tryLockHeavyAdmission
	for _, tc := range []struct {
		name string
		// arrange prepares root at the bubble's fixed time now, registers
		// the waiter that is admitted, and returns it with the lock function
		// the admission uses.
		arrange func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error))
		// waits are the cancellation points to drive, each on a fresh root.
		waits []cancelPoint
	}{
		{
			name:  "cancelled before the first check",
			waits: []cancelPoint{{"at the first check", 1, 0}},
			arrange: func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error)) {
				return heavyWaiterAt(t, root, "waiter", now), realLock
			},
		},
		{
			name:  "not the head of the queue",
			waits: []cancelPoint{firstWait(0), afterOneRetry(0)},
			arrange: func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error)) {
				// An older waiter is ahead, by creation time alone.
				heavyWaiterAt(t, root, "ahead", now.Add(-time.Second))
				return heavyWaiterAt(t, root, "behind", now), realLock
			},
		},
		{
			name:  "admission lock held elsewhere",
			waits: []cancelPoint{firstWait(1), afterOneRetry(2)},
			arrange: func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error)) {
				return heavyWaiterAt(t, root, "waiter", now), func(string) (*os.File, bool, error) { return nil, false, nil }
			},
		},
		{
			name: "queue changed under the lock",
			// The loop's top-of-iteration heartbeat writes the waiter's
			// file back, so the retry takes this branch again.
			waits: []cancelPoint{firstWait(1), afterOneRetry(2)},
			arrange: func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error)) {
				ticket := heavyWaiterAt(t, root, "waiter", now)
				return ticket, func(lockRoot string) (*os.File, bool, error) {
					if err := os.Remove(ticket.pathLocked()); err != nil {
						t.Fatal(err)
					}
					return realLock(lockRoot)
				}
			},
		},
		{
			name:  "defensive maximum of running jobs",
			waits: []cancelPoint{firstWait(1), afterOneRetry(2)},
			arrange: func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error)) {
				for range heavyDefensiveMax {
					announceLiveHolder(t, root, 1, now)
				}
				return heavyWaiterAt(t, root, "waiter", now), realLock
			},
		},
		{
			name:  "share below the floor",
			waits: []cancelPoint{firstWait(1), afterOneRetry(2)},
			arrange: func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error)) {
				// Two holders already allocate more than the 1.5N cap.
				announceLiveHolder(t, root, numCPU(), now)
				announceLiveHolder(t, root, numCPU(), now)
				return heavyWaiterAt(t, root, "waiter", now), realLock
			},
		},
		{
			name:  "announcing the holder fails",
			waits: []cancelPoint{firstWait(1), afterOneRetry(2)},
			arrange: func(t *testing.T, root string, now time.Time) (*Ticket, func(string) (*os.File, bool, error)) {
				ticket := heavyWaiterAt(t, root, "waiter", now)
				// A file where the running directory belongs: no holders
				// are read, and announcing one cannot create its record.
				if err := os.WriteFile(heavyRunningDir(root), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return ticket, realLock
			},
		},
	} {
		for _, wait := range tc.waits {
			t.Run(tc.name+"/"+wait.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					root := t.TempDir()
					ticket, lock := tc.arrange(t, root, time.Now().UTC())
					self := Participant{PID: os.Getpid(), Summary: "waiter"}
					locks := 0
					ctx := newCancelAtDoneCall(wait.closeAt)
					lease, units, _, err := admitHeavyWithLock(ctx, root, self, ticket, func(lockRoot string) (*os.File, bool, error) {
						locks++
						return lock(lockRoot)
					})
					if lease != nil {
						lease.Release()
					}
					if !errors.Is(err, context.Canceled) || lease != nil || units != 0 {
						t.Fatalf("lease=%v units=%d err=%v, want cancellation without custody", lease, units, err)
					}
					if calls := ctx.calls.Load(); calls != wait.closeAt || locks != wait.locks {
						t.Fatalf("Done calls=%d locks=%d, want %d and %d: the cancellation was not taken where arranged", calls, locks, wait.closeAt, wait.locks)
					}
					// The admission lock is free again after every cancelled wait.
					file, locked, err := tryLockHeavyAdmission(root)
					if err != nil || !locked {
						t.Fatalf("admission lock still held: locked=%t err=%v", locked, err)
					}
					unlockHeavyAdmission(file)
				})
			})
		}
	}
}
