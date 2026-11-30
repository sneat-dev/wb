package fleet

import (
	"context"
	"slices"

	"github.com/sneat-dev/wb/api/console"
)

// ConsoleSource is what the Console publisher reads from the snapshotter: this
// machine's export and its throughput block, which the export leaves out
// (console-connect#req:publish-on-change).
type ConsoleSource interface {
	Export(metricsOnly bool) Envelope
	LocalThroughput() *Throughput
}

// ConsolePublisher publishes this machine's state to Sneat Dev Console after a
// successful pass. Its Diagnostic is a console.ErrorCode or empty; any other text
// is never shown.
type ConsolePublisher interface {
	Publish(ctx context.Context, source ConsoleSource)
	Diagnostic() string
}

// consoleStarter is a Console publisher with work of its own from the daemon's start,
// such as heartbeats, which must not wait for a full pass
// (console-connect#req:heartbeat).
type consoleStarter interface{ Start(ctx context.Context) }

// LocalThroughput is this machine's throughput block, nil until one is known.
func (s *Snapshotter) LocalThroughput() *Throughput {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.throughput
}

func consoleErrorCode(diagnostic string) string {
	if slices.Contains(console.ErrorCodes(), console.ErrorCode(diagnostic)) {
		return diagnostic
	}
	return ""
}

// startConsolePublish hands the pass to the Console publisher off the pass, one
// hand-off at a time, and shows its diagnostic on this machine's entry
// (console-connect#req:revocation-is-respected).
func (s *Snapshotter) startConsolePublish(ctx context.Context) {
	if s.console == nil || !s.consoleBusy.CompareAndSwap(false, true) {
		return
	}
	s.side.Add(1)
	go func() {
		defer s.side.Done()
		defer s.consoleBusy.Store(false)
		_ = catch(func() error { s.console.Publish(ctx, s); return nil })
		diagnostic := consoleErrorCode(s.console.Diagnostic())
		s.mu.Lock()
		defer s.mu.Unlock()
		if diagnostic != s.consoleDiag {
			s.consoleDiag = diagnostic
			s.publishMaybeLocked()
		}
	}()
}
