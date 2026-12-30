package cockpitpublish

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sneat-dev/wb/api/cockpit"
	"github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/cockpitclient"
)

// MaxBackoff caps the wait after repeated failures
// (cockpit-connect#req:publishing-never-blocks-local-work).
const MaxBackoff = 15 * time.Minute

// Client is the part of the Cockpit client the daemon publisher uses.
type Client interface {
	Publish(context.Context, cockpit.SnapshotRequest) (cockpit.SnapshotReceipt, error)
	Heartbeat(context.Context, cockpit.HeartbeatRequest) error
}

// PublisherOptions configures a Publisher.
type PublisherOptions struct {
	Client            Client
	Detail            cockpit.Level
	Key               TaskKey
	MinInterval       time.Duration
	HeartbeatInterval time.Duration
	WBVersion         string
	Now               func() time.Time
	// Wait waits d or until ctx ends (tests replace it).
	Wait func(ctx context.Context, d time.Duration) error
	Logf func(format string, args ...any)
}

// Publisher is the daemon's Cockpit Cloud publisher: it implements fleet.CloudPublisher,
// publishing the reduced export when it changed, and, from the first pass on,
// sends a heartbeat on its own cadence (cockpit-connect#req:publish-on-change,
// cockpit-connect#req:heartbeat).
type Publisher struct {
	options   PublisherOptions
	heartbeat sync.Once

	mu sync.Mutex
	// lastHash is the hash Cockpit last accepted; lastReduced is the hash of the
	// reduction that publish came from, which differs when its repositories
	// copy was dropped to fit the size bounds.
	lastHash    string
	lastReduced string
	lastSent    time.Time
	nextTry     time.Time
	backoff     time.Duration
	publishErr  cockpit.ErrorCode
	beatErr     cockpit.ErrorCode
	stopped     bool
}

// NewPublisher returns a Publisher.
func NewPublisher(options PublisherOptions) *Publisher {
	if options.Now == nil {
		options.Now = time.Now
	}
	if options.Wait == nil {
		options.Wait = wait
	}
	if options.Logf == nil {
		options.Logf = func(string, ...any) {}
	}
	return &Publisher{options: options}
}

func wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Diagnostic is the code of the last failed publish or of the last failed
// heartbeat, else empty; lastError says which comes first.
func (p *Publisher) Diagnostic() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.lastError())
}

// endsPublishing reports whether failure stops every further request, so that
// nothing is tried again until a person acts
// (cockpit-connect#req:revocation-is-respected).
func endsPublishing(failure cockpit.ErrorCode) bool {
	return failure == cockpit.ErrorRevoked || failure == cockpit.ErrorSchemaUnsupported
}

// lastError is the current failure code; the caller holds mu. A publish failure
// comes first, with two exceptions. A heartbeat that ended publishing does,
// because nothing is tried again. And any failed heartbeat comes before a refused
// publish rate, which says only when the next publish may be sent and would hide
// that Cockpit cannot be reached.
func (p *Publisher) lastError() cockpit.ErrorCode {
	if p.publishErr == "" || endsPublishing(p.beatErr) || (p.publishErr == cockpit.ErrorRateLimited && p.beatErr != "") {
		return p.beatErr
	}
	return p.publishErr
}

// reportedError is the publish failure a heartbeat reports to Cockpit; the
// caller holds mu. A refused publish rate is not one: Cockpit answered, and said
// when the next publish may be sent, not that the machine is failing. It stays
// visible on this machine (Diagnostic).
func (p *Publisher) reportedError() cockpit.ErrorCode {
	if p.publishErr == cockpit.ErrorRateLimited {
		return ""
	}
	return p.publishErr
}

// code is err as a cockpit.ErrorCode; a failure that is not Cockpit's (a missing or
// unprotected credential file) cannot reach Cockpit, so it is unreachable.
func code(err error) cockpit.ErrorCode {
	if typed := cockpitclient.CodeOf(err); typed != "" {
		return typed
	}
	return cockpit.ErrorUnreachable
}

// fail records a failure; the caller holds mu.
func (p *Publisher) fail(err error, now time.Time) cockpit.ErrorCode {
	failure := code(err)
	if endsPublishing(failure) {
		p.stopped = true
	}
	p.backoff = min(max(2*p.backoff, p.options.MinInterval), MaxBackoff)
	var typed *cockpitclient.Error
	if errors.As(err, &typed) && typed.Code == cockpit.ErrorRateLimited && typed.RetryAfter > p.backoff {
		p.nextTry = now.Add(typed.RetryAfter)
	} else {
		p.nextTry = now.Add(p.backoff)
	}
	return failure
}

// Start begins the heartbeats when the daemon starts, so a machine whose
// passes do not complete is still seen as running (cockpit-connect#req:heartbeat).
func (p *Publisher) Start(ctx context.Context) {
	p.heartbeat.Do(func() { go p.heartbeats(ctx) })
}

// Publish implements fleet.CloudPublisher. It also starts the heartbeats, for a
// caller that never called Start.
func (p *Publisher) Publish(ctx context.Context, source fleet.CloudSource) {
	p.Start(ctx)
	p.mu.Lock()
	now := p.options.Now()
	if p.stopped || now.Before(p.nextTry) || (!p.lastSent.IsZero() && now.Sub(p.lastSent) < p.options.MinInterval) {
		p.mu.Unlock()
		return
	}
	lastReduced := p.lastReduced
	p.mu.Unlock()
	snapshot, err := Reduce(source.Export(false), source.LocalThroughput(), p.options.Detail, p.options.Key)
	if errors.Is(err, ErrNothingToPublish) {
		// Cockpit keeps the last accepted snapshot and nothing newer is waiting
		// to be sent, so an earlier failure no longer describes the machine.
		p.clearPublishFailure()
		return
	}
	if err != nil {
		p.options.Logf("cockpit: cannot reduce this machine's snapshot: %v", err)
		return
	}
	if snapshot.Hash == lastReduced {
		// The fleet is back to what Cockpit last accepted: Cockpit is current.
		p.clearPublishFailure()
		return
	}
	sent, _, fellBack, err := PublishFalling(ctx, p.options.Client, snapshot, now)
	if fellBack {
		p.options.Logf("cockpit: %s", FallbackWarning)
	}
	if err != nil && ctx.Err() != nil {
		// The daemon is stopping: that is no Cockpit failure to show or back off from.
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.publishErr = p.fail(err, now)
		p.options.Logf("cockpit: publish failed: %s", p.publishErr)
		return
	}
	p.lastHash, p.lastReduced, p.lastSent = sent.Hash, snapshot.Hash, now
	p.publishErr, p.backoff, p.nextTry = "", 0, time.Time{}
}

// FallbackWarning says a `full` snapshot was sent without its repositories
// copy because Cockpit refused the pair as too large.
const FallbackWarning = "snapshot with its repositories copy is too large; published the full envelope alone"

// Publishing is the part of a Cockpit client that publishes snapshots.
type Publishing interface {
	Publish(context.Context, cockpit.SnapshotRequest) (cockpit.SnapshotReceipt, error)
}

// PublishFalling publishes snapshot observed at now. When Cockpit refuses a
// `full` snapshot with its repositories copy as too large, it publishes the
// full envelope alone, which a `full` request without the copy may always
// be (cockpit-connect#req:bounded-payload). It reports what was sent and
// whether it fell back. The daemon and `wb cockpit push` share it.
func PublishFalling(ctx context.Context, client Publishing, snapshot Snapshot, now time.Time) (Snapshot, cockpit.SnapshotReceipt, bool, error) {
	receipt, err := client.Publish(ctx, snapshot.Request(now))
	if cockpitclient.CodeOf(err) != cockpit.ErrorTooLarge || len(snapshot.RepositoriesEnvelope) == 0 {
		return snapshot, receipt, false, err
	}
	alone := snapshot.WithoutRepositories()
	receipt, err = client.Publish(ctx, alone.Request(now))
	return alone, receipt, true, err
}

// clearPublishFailure clears a recorded publish failure and its backoff.
func (p *Publisher) clearPublishFailure() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.publishErr, p.backoff, p.nextTry = "", 0, time.Time{}
}

// beat sends one heartbeat; it reports whether heartbeats should continue.
// Its last_error is the current publish failure only (reportedError): a failed heartbeat is
// shown locally (Diagnostic) and never reported by a later one, which would
// only arrive once heartbeats work again.
func (p *Publisher) beat(ctx context.Context) bool {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return false
	}
	now := p.options.Now()
	// Configuration bounds the interval to the contract's range, so this is
	// what the daemon really waits; a zero option sends no interval.
	intervalSeconds := max(0, int(p.options.HeartbeatInterval/time.Second))
	request := cockpit.HeartbeatRequest{SchemaVersion: cockpit.SchemaVersion, ObservedAt: now,
		WBVersion: p.options.WBVersion, LastSnapshotHash: p.lastHash,
		IntervalSeconds: intervalSeconds, LastError: p.reportedError()}
	p.mu.Unlock()
	err := p.options.Client.Heartbeat(ctx, request)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil {
		p.beatErr = ""
		return true
	}
	if ctx.Err() != nil {
		return false
	}
	p.beatErr = code(err)
	if endsPublishing(p.beatErr) {
		p.stopped = true
		p.options.Logf("cockpit: heartbeat refused: %s; publishing stopped", p.beatErr)
		return false
	}
	return true
}

func (p *Publisher) heartbeats(ctx context.Context) {
	for p.beat(ctx) {
		if p.options.Wait(ctx, p.options.HeartbeatInterval) != nil {
			return
		}
	}
}
