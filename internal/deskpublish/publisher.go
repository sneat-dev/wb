package deskpublish

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sneat-dev/wb/api/desk"
	"github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/deskclient"
)

// MaxBackoff caps the wait after repeated failures
// (desk-connect#req:publishing-never-blocks-local-work).
const MaxBackoff = 15 * time.Minute

// Client is the part of the Cockpit client the daemon publisher uses.
type Client interface {
	Publish(context.Context, desk.SnapshotRequest) (desk.SnapshotReceipt, error)
	Heartbeat(context.Context, desk.HeartbeatRequest) error
}

// PublisherOptions configures a Publisher.
type PublisherOptions struct {
	Client            Client
	Detail            desk.Level
	Key               TaskKey
	MinInterval       time.Duration
	HeartbeatInterval time.Duration
	WBVersion         string
	Now               func() time.Time
	// Wait waits d or until ctx ends (tests replace it).
	Wait func(ctx context.Context, d time.Duration) error
	Logf func(format string, args ...any)
}

// Publisher is the daemon's Cockpit publisher: it implements fleet.DeskPublisher,
// publishing the reduced export when it changed, and, from the first pass on,
// sends a heartbeat on its own cadence (desk-connect#req:publish-on-change,
// desk-connect#req:heartbeat).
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
	publishErr  desk.ErrorCode
	beatErr     desk.ErrorCode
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

// Diagnostic is the code of the last failed publish, else of the last failed
// heartbeat, else empty.
func (p *Publisher) Diagnostic() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.lastError())
}

// lastError is the current failure code; the caller holds mu.
func (p *Publisher) lastError() desk.ErrorCode {
	if p.publishErr != "" {
		return p.publishErr
	}
	return p.beatErr
}

// code is err as a desk.ErrorCode; a failure that is not Cockpit's (a missing or
// unprotected credential file) cannot reach Cockpit, so it is unreachable.
func code(err error) desk.ErrorCode {
	if typed := deskclient.CodeOf(err); typed != "" {
		return typed
	}
	return desk.ErrorUnreachable
}

// fail records a failure; the caller holds mu. Revoked and an unsupported
// schema stop every further request (desk-connect#req:revocation-is-respected).
func (p *Publisher) fail(err error, now time.Time) desk.ErrorCode {
	failure := code(err)
	switch failure {
	case desk.ErrorRevoked, desk.ErrorSchemaUnsupported:
		p.stopped = true
	}
	p.backoff = min(max(2*p.backoff, p.options.MinInterval), MaxBackoff)
	var typed *deskclient.Error
	if errors.As(err, &typed) && typed.Code == desk.ErrorRateLimited && typed.RetryAfter > p.backoff {
		p.nextTry = now.Add(typed.RetryAfter)
	} else {
		p.nextTry = now.Add(p.backoff)
	}
	return failure
}

// Start begins the heartbeats when the daemon starts, so a machine whose
// passes do not complete is still seen as running (desk-connect#req:heartbeat).
func (p *Publisher) Start(ctx context.Context) {
	p.heartbeat.Do(func() { go p.heartbeats(ctx) })
}

// Publish implements fleet.DeskPublisher. It also starts the heartbeats, for a
// caller that never called Start.
func (p *Publisher) Publish(ctx context.Context, source fleet.DeskSource) {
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
		p.options.Logf("desk: cannot reduce this machine's snapshot: %v", err)
		return
	}
	if snapshot.Hash == lastReduced {
		// The fleet is back to what Cockpit last accepted: Cockpit is current.
		p.clearPublishFailure()
		return
	}
	sent, _, fellBack, err := PublishFalling(ctx, p.options.Client, snapshot, now)
	if fellBack {
		p.options.Logf("desk: %s", FallbackWarning)
	}
	if err != nil && ctx.Err() != nil {
		// The daemon is stopping: that is no Cockpit failure to show or back off from.
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.publishErr = p.fail(err, now)
		p.options.Logf("desk: publish failed: %s", p.publishErr)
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
	Publish(context.Context, desk.SnapshotRequest) (desk.SnapshotReceipt, error)
}

// PublishFalling publishes snapshot observed at now. When Cockpit refuses a
// `full` snapshot with its repositories copy as too large, it publishes the
// full envelope alone, which a `full` request without the copy may always
// be (desk-connect#req:bounded-payload). It reports what was sent and
// whether it fell back. The daemon and `wb cockpit push` share it.
func PublishFalling(ctx context.Context, client Publishing, snapshot Snapshot, now time.Time) (Snapshot, desk.SnapshotReceipt, bool, error) {
	receipt, err := client.Publish(ctx, snapshot.Request(now))
	if deskclient.CodeOf(err) != desk.ErrorTooLarge || len(snapshot.RepositoriesEnvelope) == 0 {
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
// Its last_error is the current publish failure only: a failed heartbeat is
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
	request := desk.HeartbeatRequest{SchemaVersion: desk.SchemaVersion, ObservedAt: now,
		WBVersion: p.options.WBVersion, LastSnapshotHash: p.lastHash,
		IntervalSeconds: intervalSeconds, LastError: p.publishErr}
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
	switch failure := code(err); failure {
	case desk.ErrorRevoked, desk.ErrorSchemaUnsupported:
		p.beatErr, p.stopped = failure, true
		p.options.Logf("desk: heartbeat refused: %s; publishing stopped", failure)
		return false
	default:
		p.beatErr = failure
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
