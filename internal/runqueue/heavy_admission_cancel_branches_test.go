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

// announceLiveHolder publishes a running heavy holder owned by this live
// process, as a native admission would.
func announceLiveHolder(t *testing.T, root string, units int) {
	t.Helper()
	if _, ok := announceHeavyHolder(root, Participant{PID: os.Getpid(), Summary: "running"}, units, time.Now().UTC()); !ok {
		t.Fatal("announce a running holder")
	}
}

//nolint:paralleltest // SetNumCPUForTest changes the package-wide admission CPU count.
func TestHeavyAdmissionCancellationEntersEveryWaitBranch(t *testing.T) {
	defer SetNumCPUForTest(16)()
	realLock := tryLockHeavyAdmission
	for _, tc := range []struct {
		name string
		// arrange prepares root around the registered waiter and returns
		// the lock function the admission uses.
		arrange func(t *testing.T, root string, ticket *Ticket) func(string) (*os.File, bool, error)
		// closeAt is the Done call that cancels: 1 is the top-of-loop
		// check, 2 the first iteration's wait.
		closeAt   int32
		wantLocks int
	}{
		{
			name:    "cancelled before the first check",
			closeAt: 1,
			arrange: func(*testing.T, string, *Ticket) func(string) (*os.File, bool, error) { return realLock },
		},
		{
			name:    "not the head of the queue",
			closeAt: 2,
			arrange: func(t *testing.T, root string, ticket *Ticket) func(string) (*os.File, bool, error) {
				// An older waiter is ahead: re-register ours behind it.
				ticket.Forget()
				ahead := RegisterHeavy(root, Participant{PID: os.Getpid(), Summary: "ahead"})
				t.Cleanup(ahead.Forget)
				*ticket = *RegisterHeavy(root, Participant{PID: os.Getpid(), Summary: "behind"})
				return realLock
			},
		},
		{
			name:      "admission lock held elsewhere",
			closeAt:   2,
			wantLocks: 1,
			arrange: func(*testing.T, string, *Ticket) func(string) (*os.File, bool, error) {
				return func(string) (*os.File, bool, error) { return nil, false, nil }
			},
		},
		{
			name:      "queue changed under the lock",
			closeAt:   2,
			wantLocks: 1,
			arrange: func(t *testing.T, _ string, ticket *Ticket) func(string) (*os.File, bool, error) {
				return func(lockRoot string) (*os.File, bool, error) {
					if err := os.Remove(ticket.pathLocked()); err != nil {
						t.Fatal(err)
					}
					return realLock(lockRoot)
				}
			},
		},
		{
			name:      "defensive maximum of running jobs",
			closeAt:   2,
			wantLocks: 1,
			arrange: func(t *testing.T, root string, _ *Ticket) func(string) (*os.File, bool, error) {
				for range heavyDefensiveMax {
					announceLiveHolder(t, root, 1)
				}
				return realLock
			},
		},
		{
			name:      "share below the floor",
			closeAt:   2,
			wantLocks: 1,
			arrange: func(t *testing.T, root string, _ *Ticket) func(string) (*os.File, bool, error) {
				// Two holders already allocate more than the 1.5N cap.
				announceLiveHolder(t, root, numCPU())
				announceLiveHolder(t, root, numCPU())
				return realLock
			},
		},
		{
			name:      "announcing the holder fails",
			closeAt:   2,
			wantLocks: 1,
			arrange: func(t *testing.T, root string, _ *Ticket) func(string) (*os.File, bool, error) {
				// A file where the running directory belongs: no holders
				// are read, and announcing one cannot create its record.
				if err := os.WriteFile(heavyRunningDir(root), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				return realLock
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				root := t.TempDir()
				self := Participant{PID: os.Getpid(), Summary: "waiter"}
				ticket := RegisterHeavy(root, self)
				if ticket.pathLocked() == "" {
					t.Fatal("register the waiter")
				}
				lock := tc.arrange(t, root, ticket)
				t.Cleanup(ticket.Forget)
				locks := 0
				ctx := newCancelAtDoneCall(tc.closeAt)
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
				if calls := ctx.calls.Load(); calls != tc.closeAt || locks != tc.wantLocks {
					t.Fatalf("Done calls=%d locks=%d, want %d and %d: the cancellation was not taken where arranged", calls, locks, tc.closeAt, tc.wantLocks)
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
