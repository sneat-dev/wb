package fleet

import (
	"context"
	"slices"

	"github.com/sneat-dev/wb/api/cockpit"
)

// CloudSource is what the Cockpit Cloud publisher reads from the snapshotter: this
// machine's export and its throughput block, which the export leaves out
// (cockpit-connect#req:publish-on-change).
type CloudSource interface {
	Export(metricsOnly bool) Envelope
	LocalThroughput() *Throughput
}

// CloudPublisher publishes this machine's state to Sneat Dev Cockpit after a
// successful pass. Its Diagnostic is a cockpit.ErrorCode or empty; any other text
// is never shown.
type CloudPublisher interface {
	Publish(ctx context.Context, source CloudSource)
	Diagnostic() string
}

// cloudStarter is a Cockpit Cloud publisher with work of its own from the daemon's start,
// such as heartbeats, which must not wait for a full pass
// (cockpit-connect#req:heartbeat).
type cloudStarter interface{ Start(ctx context.Context) }

// LocalThroughput is this machine's throughput block, nil until one is known.
func (s *Snapshotter) LocalThroughput() *Throughput {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.throughput
}

func cloudErrorCode(diagnostic string) string {
	if slices.Contains(cockpit.ErrorCodes(), cockpit.ErrorCode(diagnostic)) {
		return diagnostic
	}
	return ""
}

// startCloudPublish hands the pass to the Cockpit Cloud publisher off the pass, one
// hand-off at a time, and shows its diagnostic on this machine's entry
// (cockpit-connect#req:revocation-is-respected).
func (s *Snapshotter) startCloudPublish(ctx context.Context) {
	if s.cloud == nil || !s.cloudBusy.CompareAndSwap(false, true) {
		return
	}
	s.side.Add(1)
	go func() {
		defer s.side.Done()
		defer s.cloudBusy.Store(false)
		_ = catch(func() error { s.cloud.Publish(ctx, s); return nil })
		diagnostic := cloudErrorCode(s.cloud.Diagnostic())
		s.mu.Lock()
		defer s.mu.Unlock()
		if diagnostic != s.cloudDiag {
			s.cloudDiag = diagnostic
			s.publishMaybeLocked()
		}
	}()
}
