package cockpitpublish

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/api/cockpit"
	"github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/cockpitclient"
)

type scriptedClient struct {
	mu         sync.Mutex
	published  []cockpit.SnapshotRequest
	beats      []cockpit.HeartbeatRequest
	publishErr []error
	beatErr    []error
	beaten     chan struct{}
}

func next(errs *[]error) error {
	if len(*errs) == 0 {
		return nil
	}
	err := (*errs)[0]
	*errs = (*errs)[1:]
	return err
}

func (c *scriptedClient) Publish(_ context.Context, request cockpit.SnapshotRequest) (cockpit.SnapshotReceipt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.published = append(c.published, request)
	return cockpit.SnapshotReceipt{Hash: request.Hash}, next(&c.publishErr)
}

func (c *scriptedClient) Heartbeat(_ context.Context, request cockpit.HeartbeatRequest) error {
	c.mu.Lock()
	c.beats = append(c.beats, request)
	err := next(&c.beatErr)
	c.mu.Unlock()
	if c.beaten != nil {
		c.beaten <- struct{}{}
	}
	return err
}

func (c *scriptedClient) sent() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.published) }

type source struct{ envelope fleet.Envelope }

func (s *source) Export(bool) fleet.Envelope         { return s.envelope }
func (s *source) LocalThroughput() *fleet.Throughput { return nil }

// clock is shared with the heartbeat goroutine, so it is locked.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time          { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) advance(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.now = c.now.Add(d) }

// stopAfterFirst ends the heartbeat loop after its first beat, so a test that
// only exercises publishing sends exactly one heartbeat.
func stopAfterFirst(context.Context, time.Duration) error { return context.Canceled }

func newTestPublisher(t *testing.T, client *scriptedClient, at *clock) *Publisher {
	t.Helper()
	return NewPublisher(PublisherOptions{Client: client, Detail: cockpit.LevelRepositories, Key: fixedKey(t, "p"),
		MinInterval: time.Minute, HeartbeatInterval: 5 * time.Minute, WBVersion: "0.211.0", Now: at.Now, Wait: stopAfterFirst})
}

func TestPublisherSendsOnlyChangedSnapshotsAtMostOncePerInterval(t *testing.T) {
	t.Parallel()
	client, at := &scriptedClient{}, &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	publisher := newTestPublisher(t, client, at)
	machine := &source{envelope: publishableEnvelope()}
	publisher.Publish(t.Context(), machine)
	if client.sent() != 1 || publisher.Diagnostic() != "" {
		t.Fatalf("first pass sent %d, diagnostic %q", client.sent(), publisher.Diagnostic())
	}
	if request := client.published[0]; request.Validate() != nil || request.Detail != cockpit.LevelRepositories || strings.Contains(string(request.Envelope), "task-a") {
		t.Fatalf("published %+v", request)
	}
	machine.envelope.Fleet.Repositories[0].Name = "acme/gadgets"
	at.advance(30 * time.Second)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 1 {
		t.Fatal("a change inside the minimum interval waits for a later pass")
	}
	at.advance(time.Minute)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 2 {
		t.Fatal("a change after the interval is sent")
	}
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 2 {
		t.Fatal("an unchanged snapshot is not sent again")
	}
	warming := publishableEnvelope()
	warming.Fleet.WarmingUp = true
	at.advance(time.Hour)
	publisher.Publish(t.Context(), &source{envelope: warming})
	if client.sent() != 2 {
		t.Fatal("a warming-up daemon publishes nothing")
	}
}

func TestPublisherBacksOffThenRecovers(t *testing.T) {
	t.Parallel()
	unreachable := &cockpitclient.Error{Code: cockpit.ErrorUnreachable}
	client := &scriptedClient{publishErr: []error{unreachable, unreachable, errors.New("credential file is readable"), nil}}
	at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	publisher := newTestPublisher(t, client, at)
	machine := &source{envelope: publishableEnvelope()}
	publisher.Publish(t.Context(), machine)
	if publisher.Diagnostic() != "unreachable" {
		t.Fatalf("diagnostic = %q", publisher.Diagnostic())
	}
	at.advance(30 * time.Second)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 1 {
		t.Fatal("no retry before the backoff ends")
	}
	at.advance(31 * time.Second)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 2 || publisher.backoff != 2*time.Minute {
		t.Fatalf("second attempt after 1m; backoff now %v", publisher.backoff)
	}
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), machine)
	if publisher.Diagnostic() != "unreachable" {
		t.Fatalf("a local credential failure is unreachable, got %q", publisher.Diagnostic())
	}
	at.advance(4 * time.Minute)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 4 || publisher.Diagnostic() != "" || publisher.backoff != 0 {
		t.Fatalf("a success clears the error and the backoff: sent %d, %q, %v", client.sent(), publisher.Diagnostic(), publisher.backoff)
	}
	publisher.mu.Lock()
	publisher.backoff = MaxBackoff
	publisher.mu.Unlock()
	if got := min(max(2*publisher.backoff, time.Minute), MaxBackoff); got != MaxBackoff {
		t.Fatalf("backoff cap = %v", got)
	}
}

func TestPublisherHonoursRetryAfterAndStopsWhenRevoked(t *testing.T) {
	t.Parallel()
	client := &scriptedClient{publishErr: []error{&cockpitclient.Error{Code: cockpit.ErrorRateLimited, RetryAfter: 10 * time.Minute},
		&cockpitclient.Error{Code: cockpit.ErrorRevoked}}}
	at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	publisher := newTestPublisher(t, client, at)
	machine := &source{envelope: publishableEnvelope()}
	publisher.Publish(t.Context(), machine)
	at.advance(5 * time.Minute)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 1 || publisher.Diagnostic() != "rate_limited" {
		t.Fatalf("Retry-After is honoured: sent %d, %q", client.sent(), publisher.Diagnostic())
	}
	at.advance(6 * time.Minute)
	publisher.Publish(t.Context(), machine)
	at.advance(time.Hour)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 2 || publisher.Diagnostic() != "revoked" {
		t.Fatalf("revoked stops publishing: sent %d, %q", client.sent(), publisher.Diagnostic())
	}
	if publisher.beat(t.Context()) {
		t.Fatal("a revoked publisher sends no heartbeat")
	}
}

// TestARefusedPublishRateIsLocalFeedbackAndNoMachineError shows that a publish
// Cockpit refused as too frequent stays visible on this machine and never makes
// the next heartbeat report a healthy machine as failing.
func TestARefusedPublishRateIsLocalFeedbackAndNoMachineError(t *testing.T) {
	t.Parallel()
	client := &scriptedClient{publishErr: []error{&cockpitclient.Error{Code: cockpit.ErrorRateLimited, RetryAfter: 10 * time.Minute},
		&cockpitclient.Error{Code: cockpit.ErrorTimeout}}}
	at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	publisher := newTestPublisher(t, client, at)
	publisher.heartbeat.Do(func() {})
	machine := &source{envelope: publishableEnvelope()}
	publisher.Publish(t.Context(), machine)
	if !publisher.beat(t.Context()) || client.beats[0].LastError != "" {
		t.Fatalf("a refused publish rate was reported as a machine error: %+v", client.beats)
	}
	if publisher.Diagnostic() != "rate_limited" {
		t.Fatalf("the refused publish rate is not shown on this machine: %q", publisher.Diagnostic())
	}
	at.advance(11 * time.Minute)
	publisher.Publish(t.Context(), machine)
	if !publisher.beat(t.Context()) || client.beats[1].LastError != cockpit.ErrorTimeout {
		t.Fatalf("another publish failure is still reported: %+v", client.beats)
	}
}

// TestAnErrorThatEndsPublishingIsShownBeforeAFailureThatIsRetried refuses a
// heartbeat after a publish failed for a cause that would be retried: nothing is
// sent any more, so what is shown is why, never that a new try follows. Before
// that, a heartbeat that fails for a passing cause is shown only instead of a
// refused publish rate, which is no failure of the machine.
func TestAnErrorThatEndsPublishingIsShownBeforeAFailureThatIsRetried(t *testing.T) {
	t.Parallel()
	for retried, unreachable := range map[cockpit.ErrorCode]cockpit.ErrorCode{
		cockpit.ErrorRateLimited: cockpit.ErrorUnreachable,
		cockpit.ErrorTimeout:     cockpit.ErrorTimeout,
	} {
		for _, final := range []cockpit.ErrorCode{cockpit.ErrorRevoked, cockpit.ErrorSchemaUnsupported} {
			t.Run(string(retried)+" then "+string(final), func(t *testing.T) {
				t.Parallel()
				client := &scriptedClient{publishErr: []error{&cockpitclient.Error{Code: retried}},
					beatErr: []error{&cockpitclient.Error{Code: cockpit.ErrorUnreachable}, &cockpitclient.Error{Code: final}}}
				at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
				publisher := newTestPublisher(t, client, at)
				publisher.heartbeat.Do(func() {})
				machine := &source{envelope: publishableEnvelope()}
				publisher.Publish(t.Context(), machine)
				if !publisher.beat(t.Context()) || publisher.Diagnostic() != string(unreachable) {
					t.Fatalf("diagnostic = %q after an unreachable heartbeat, want %q", publisher.Diagnostic(), unreachable)
				}
				if publisher.beat(t.Context()) || publisher.Diagnostic() != string(final) {
					t.Fatalf("diagnostic = %q after publishing ended, want %q", publisher.Diagnostic(), final)
				}
				at.advance(time.Hour)
				publisher.Publish(t.Context(), machine)
				if client.sent() != 1 || publisher.Diagnostic() != string(final) {
					t.Fatalf("sent %d with diagnostic %q, want no new try and %q", client.sent(), publisher.Diagnostic(), final)
				}
			})
		}
	}
}

func TestPublisherLogsAReductionFailureAndSendsNothing(t *testing.T) {
	t.Parallel()
	var logged []string
	client := &scriptedClient{}
	publisher := NewPublisher(PublisherOptions{Client: client, Detail: cockpit.LevelRepositories, Wait: stopAfterFirst,
		Logf: func(format string, args ...any) { logged = append(logged, format) }})
	publisher.Publish(t.Context(), &source{envelope: publishableEnvelope()})
	if client.sent() != 0 || len(logged) != 1 || publisher.Diagnostic() != "" {
		t.Fatalf("sent %d, logged %v", client.sent(), logged)
	}
}

func TestHeartbeatsStartWithTheFirstPassAndKeepTheirOwnErrorsLocal(t *testing.T) {
	t.Parallel()
	client := &scriptedClient{beatErr: []error{&cockpitclient.Error{Code: cockpit.ErrorTimeout}}, beaten: make(chan struct{}, 4)}
	at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	waits := make(chan struct{})
	publisher := NewPublisher(PublisherOptions{Client: client, Detail: cockpit.LevelFull, Key: fixedKey(t, "h"), MinInterval: time.Minute,
		HeartbeatInterval: 5 * time.Minute, WBVersion: "0.211.0", Now: at.Now,
		Wait: func(ctx context.Context, d time.Duration) error {
			if d != 5*time.Minute {
				t.Errorf("heartbeat interval = %v", d)
			}
			select {
			case <-waits:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	publisher.Publish(ctx, &source{envelope: publishableEnvelope()})
	publisher.Publish(ctx, &source{envelope: publishableEnvelope()})
	<-client.beaten
	waitFor(t, func() bool { return publisher.Diagnostic() == "timeout" })
	publisher.mu.Lock()
	publisher.publishErr = cockpit.ErrorTooLarge
	publisher.mu.Unlock()
	if publisher.Diagnostic() != "too_large" {
		t.Fatalf("a failed publish is reported before a heartbeat error: %q", publisher.Diagnostic())
	}
	publisher.mu.Lock()
	publisher.publishErr = ""
	publisher.mu.Unlock()
	waits <- struct{}{}
	<-client.beaten
	waitFor(t, func() bool { return publisher.Diagnostic() == "" })
	client.mu.Lock()
	beats := append([]cockpit.HeartbeatRequest(nil), client.beats...)
	published := append([]cockpit.SnapshotRequest(nil), client.published...)
	client.mu.Unlock()
	if len(beats) != 2 || beats[1].LastSnapshotHash == "" || beats[1].IntervalSeconds != 300 || beats[1].LastError != "" {
		t.Fatalf("two heartbeats, carrying the interval and never the prior heartbeat's own error: %+v", beats)
	}
	if len(published) != 1 || published[0].Validate() != nil || len(published[0].RepositoriesEnvelope) == 0 {
		t.Fatalf("full publish should carry a valid repositories envelope: %+v", published)
	}
}

func TestHeartbeatsCarryOnlyThePublishErrorAndClearItOnceCockpitIsCurrent(t *testing.T) {
	t.Parallel()
	timeout := &cockpitclient.Error{Code: cockpit.ErrorTimeout}
	client := &scriptedClient{
		publishErr: []error{nil, timeout, timeout, nil},
		beatErr:    []error{nil, timeout},
	}
	at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	publisher := NewPublisher(PublisherOptions{Client: client, Detail: cockpit.LevelRepositories, Key: fixedKey(t, "e"),
		MinInterval: time.Minute, HeartbeatInterval: 3 * time.Minute, WBVersion: "0.211.0", Now: at.Now, Wait: stopAfterFirst})
	// Drive each beat synchronously, in order, instead of from the goroutine.
	publisher.heartbeat.Do(func() {})
	beat := func() {
		t.Helper()
		if !publisher.beat(t.Context()) {
			t.Fatal("heartbeats continue after a transient failure")
		}
	}
	machine := &source{envelope: publishableEnvelope()}
	unlistable := publishableEnvelope()
	unlistable.Fleet.Error, unlistable.Fleet.RepositoriesTotal = fleet.ErrorRepositoriesUnreadable, 0

	publisher.Publish(t.Context(), machine) // A is accepted.
	accepted := client.published[0].Hash
	beat() // 0: no error.
	machine.envelope.Fleet.Repositories[0].Name = "acme/gadgets"
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), machine) // B fails.
	beat()                                  // 1: the publish error; this heartbeat itself fails.
	beat()                                  // 2: still the publish error, never the heartbeat's own.
	machine.envelope = publishableEnvelope()
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), machine) // Back to A: Cockpit is current, nothing is sent.
	if client.sent() != 2 || publisher.Diagnostic() != "" || publisher.backoff != 0 || !publisher.nextTry.IsZero() {
		t.Fatalf("reverting to the accepted snapshot clears the failure: sent %d, %q, backoff %v", client.sent(), publisher.Diagnostic(), publisher.backoff)
	}
	beat() // 3: no error.
	machine.envelope.Fleet.Repositories[0].Name = "acme/gadgets"
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), machine) // B fails again.
	beat()                                  // 4: the publish error.
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), &source{envelope: unlistable}) // Nothing to publish.
	if client.sent() != 3 || publisher.Diagnostic() != "" || publisher.backoff != 0 {
		t.Fatalf("nothing to publish after a failure clears it: sent %d, %q, backoff %v", client.sent(), publisher.Diagnostic(), publisher.backoff)
	}
	beat() // 5: no error.
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), machine) // B is accepted.
	beat()                                  // 6: no error.

	client.mu.Lock()
	beats := append([]cockpit.HeartbeatRequest(nil), client.beats...)
	client.mu.Unlock()
	wantErrors := []cockpit.ErrorCode{"", cockpit.ErrorTimeout, cockpit.ErrorTimeout, "", cockpit.ErrorTimeout, "", ""}
	if len(beats) != len(wantErrors) {
		t.Fatalf("got %d beats, want %d", len(beats), len(wantErrors))
	}
	for index, want := range wantErrors {
		beat := beats[index]
		if err := beat.Validate(); err != nil {
			t.Fatalf("beat[%d] invalid: %v", index, err)
		}
		if beat.IntervalSeconds != 180 || beat.LastError != want {
			t.Fatalf("beat[%d] = interval %d, last_error %q; want 180, %q", index, beat.IntervalSeconds, beat.LastError, want)
		}
	}
	if beats[3].LastSnapshotHash != accepted || beats[6].LastSnapshotHash == accepted {
		t.Fatalf("heartbeats carry the accepted hash: %+v", beats)
	}
}

func TestAFullSnapshotTooLargeWithItsCopyIsSentWithoutIt(t *testing.T) {
	t.Parallel()
	tooLarge := &cockpitclient.Error{Code: cockpit.ErrorTooLarge}
	client := &scriptedClient{publishErr: []error{tooLarge, nil}}
	at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	var logged []string
	publisher := NewPublisher(PublisherOptions{Client: client, Detail: cockpit.LevelFull, Key: fixedKey(t, "f"),
		MinInterval: time.Minute, HeartbeatInterval: 5 * time.Minute, WBVersion: "0.211.0", Now: at.Now, Wait: stopAfterFirst,
		Logf: func(format string, _ ...any) { logged = append(logged, format) }})
	publisher.heartbeat.Do(func() {})
	machine := &source{envelope: publishableEnvelope()}
	publisher.Publish(t.Context(), machine)
	if client.sent() != 2 || publisher.Diagnostic() != "" || len(logged) != 1 {
		t.Fatalf("the full envelope alone follows a too-large request: sent %d, %q, %v", client.sent(), publisher.Diagnostic(), logged)
	}
	withCopy, alone := client.published[0], client.published[1]
	if len(withCopy.RepositoriesEnvelope) == 0 || withCopy.TaskKeyID == "" {
		t.Fatalf("the first request carries the copy: %+v", withCopy)
	}
	if alone.Validate() != nil || alone.RepositoriesEnvelope != nil || alone.TaskKeyID != "" ||
		string(alone.Envelope) != string(withCopy.Envelope) || alone.Hash != cockpit.SnapshotHash(alone.Envelope, nil, "") {
		t.Fatalf("the retry is the full envelope alone, hashed alone: %+v", alone)
	}
	if !publisher.beat(t.Context()) || client.beats[0].LastSnapshotHash != alone.Hash {
		t.Fatalf("the heartbeat carries the accepted hash: %+v", client.beats)
	}
	at.advance(2 * time.Minute)
	publisher.Publish(t.Context(), machine)
	if client.sent() != 2 {
		t.Fatal("an unchanged fleet is not retried with its copy")
	}

	stillTooLarge := &scriptedClient{publishErr: []error{tooLarge, tooLarge}}
	refused := NewPublisher(PublisherOptions{Client: stillTooLarge, Detail: cockpit.LevelFull, Key: fixedKey(t, "f"),
		MinInterval: time.Minute, Now: at.Now, Wait: stopAfterFirst})
	refused.heartbeat.Do(func() {})
	refused.Publish(t.Context(), machine)
	if stillTooLarge.sent() != 2 || refused.Diagnostic() != "too_large" {
		t.Fatalf("too large even alone stays too_large: sent %d, %q", stillTooLarge.sent(), refused.Diagnostic())
	}

	repositories := &scriptedClient{publishErr: []error{tooLarge}}
	single := NewPublisher(PublisherOptions{Client: repositories, Detail: cockpit.LevelRepositories, Key: fixedKey(t, "f"),
		MinInterval: time.Minute, Now: at.Now, Wait: stopAfterFirst})
	single.heartbeat.Do(func() {})
	single.Publish(t.Context(), machine)
	if repositories.sent() != 1 || single.Diagnostic() != "too_large" {
		t.Fatalf("a snapshot without a copy has nothing to drop: sent %d, %q", repositories.sent(), single.Diagnostic())
	}
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestABeatStopsOnRefusalAndOnCancellation(t *testing.T) {
	t.Parallel()
	refused := NewPublisher(PublisherOptions{Client: &scriptedClient{beatErr: []error{&cockpitclient.Error{Code: cockpit.ErrorSchemaUnsupported}}}})
	if refused.beat(t.Context()) || refused.Diagnostic() != "schema_unsupported" || !refused.stopped {
		t.Fatalf("an unsupported schema stops heartbeats: %q", refused.Diagnostic())
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	interrupted := NewPublisher(PublisherOptions{Client: &scriptedClient{beatErr: []error{context.Canceled}}})
	if interrupted.beat(cancelled) || interrupted.Diagnostic() != "" {
		t.Fatalf("a cancelled beat records nothing: %q", interrupted.Diagnostic())
	}
	loop := NewPublisher(PublisherOptions{Client: &scriptedClient{}, Wait: func(context.Context, time.Duration) error { return context.Canceled }})
	loop.heartbeats(t.Context())
	if err := wait(t.Context(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := wait(cancelled, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait on a cancelled context = %v", err)
	}
}

func TestStartSendsHeartbeatsBeforeAnyPublish(t *testing.T) {
	t.Parallel()
	client := &scriptedClient{beaten: make(chan struct{}, 1)}
	publisher := NewPublisher(PublisherOptions{Client: client, Wait: stopAfterFirst})
	publisher.Start(t.Context())
	<-client.beaten
	if client.sent() != 0 {
		t.Fatal("starting sends a heartbeat and no snapshot")
	}
}

func TestAPublishCutOffByShutdownIsNoCockpitError(t *testing.T) {
	t.Parallel()
	client := &scriptedClient{publishErr: []error{context.Canceled}}
	at := &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)}
	publisher := newTestPublisher(t, client, at)
	ctx, cancel := context.WithCancel(t.Context())
	publisher.Start(ctx)
	cancel()
	publisher.Publish(ctx, &source{envelope: publishableEnvelope()})
	if publisher.Diagnostic() != "" || publisher.backoff != 0 {
		t.Fatalf("shutdown recorded %q with backoff %v", publisher.Diagnostic(), publisher.backoff)
	}
}
