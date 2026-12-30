package githubobserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/progress"
	"github.com/sneat-dev/wb/internal/unixcompat"
)

const (
	cacheSchemaVersion   = 2
	defaultMaxAttempts   = 4
	defaultBaseBackoff   = 250 * time.Millisecond
	defaultMaxBackoff    = 5 * time.Second
	defaultCommandTimout = 15 * time.Second

	// defaultMinAPIAttemptTimeout floors the per-attempt exec timeout for `gh
	// api` and `gh pr view` commands. A saturated host that would otherwise
	// kill the gh subprocess by signal before GitHub answers gets a full
	// attempt instead of losing the whole retry budget to one slow call.
	defaultMinAPIAttemptTimeout = 30 * time.Second

	// defaultMaxRetryElapsed caps the total wall-clock time an in-process
	// retry loop spends recovering from transient GitHub read failures, so a
	// persistently saturated host still fails (and reports resumable
	// guidance) within a bound instead of retrying indefinitely.
	defaultMaxRetryElapsed = 45 * time.Second
)

// ErrTransientRetriesExhausted marks an error returned after every in-process
// retry attempt for a transient GitHub read failure was exhausted (attempt
// cap or elapsed budget). Callers that can name a resumable command (for
// example `wb pr land` or `wb ci wait`) should check for it with errors.Is
// and append that guidance; the observer package has no such context.
var ErrTransientRetriesExhausted = errors.New("github transient read retries exhausted")

// ErrTransientMutationOutcomeUnknown marks a GitHub write whose command
// failed for a transient transport/provider reason. WB must not blindly retry
// the mutation: GitHub may have accepted it before the response was lost.
// Callers first re-read authoritative state, then leave the operation
// resumable when that read cannot prove the write landed.
var ErrTransientMutationOutcomeUnknown = errors.New("github transient mutation outcome unknown")

// RetryTelemetry accumulates the in-process GitHub read retries performed
// while it is attached to a context via WithRetryTelemetry. Count is the
// number of retries attempted (not the number of calls), and LastReason
// records the most recent retry's classified cause.
type RetryTelemetry struct {
	Count      int
	LastReason string
}

type retryTelemetryContextKey struct{}

// WithRetryTelemetry attaches a RetryTelemetry accumulator to ctx. Every
// retried GitHub read (Get/apiGet and Read) made below the returned context
// increments it, so a caller can report `github_read_retries` on its own
// receipt after the call returns, whether the call ultimately succeeded or
// failed.
func WithRetryTelemetry(ctx context.Context, telemetry *RetryTelemetry) context.Context {
	if telemetry == nil {
		return ctx
	}
	return context.WithValue(ctx, retryTelemetryContextKey{}, telemetry)
}

func recordRetryTelemetry(ctx context.Context, cause string) {
	telemetry, _ := ctx.Value(retryTelemetryContextKey{}).(*RetryTelemetry)
	if telemetry == nil {
		return
	}
	telemetry.Count++
	telemetry.LastReason = cause
}

type GetRequest struct {
	Dir         string
	Repository  string
	Target      string
	Head        string
	Endpoint    string
	Query       map[string]string
	Accept      string
	FreshWindow time.Duration
	Progress    progress.Reporter
}

type Response struct {
	Body        []byte
	StatusCode  int
	Headers     map[string]string
	Cached      bool
	ObservedAt  time.Time
	CacheKey    string
	RequestHash string
}

type CommandResponse struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Err      error
}

type Observer struct {
	StateDir string
	// Locate is asked at each call for the path of the gh to run
	// (KeepExecutable). Nil runs the one PATH names.
	Locate      func() (string, error)
	Now         func() time.Time
	Sleep       func(context.Context, time.Duration) error
	RandomIntn  func(int64) int64
	Run         func(context.Context, string, ...string) commandResult
	MaxAttempts int
	BaseBackoff time.Duration
	MaxBackoff  time.Duration
	// MinAPIAttemptTimeout floors the per-attempt exec timeout for `gh api`
	// and `gh pr view` commands. Defaults to defaultMinAPIAttemptTimeout (30s)
	// when unset; never applied when the caller's own context already carries
	// an explicit deadline, which remains authoritative.
	MinAPIAttemptTimeout time.Duration
	// MaxRetryElapsed caps the total wall-clock time spent retrying a single
	// GitHub read across all attempts. Defaults to defaultMaxRetryElapsed
	// (45s) when unset.
	MaxRetryElapsed time.Duration
}

type commandResult struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
	Err      error
}

type cacheEntry struct {
	SchemaVersion int       `json:"schema_version"`
	Repository    string    `json:"repository,omitempty"`
	Target        string    `json:"target,omitempty"`
	Head          string    `json:"head,omitempty"`
	Endpoint      string    `json:"endpoint"`
	RequestHash   string    `json:"request_hash"`
	StatusCode    int       `json:"status_code"`
	Body          []byte    `json:"body"`
	BodySHA256    string    `json:"body_sha256"`
	ETag          string    `json:"etag,omitempty"`
	Link          string    `json:"link,omitempty"`
	LastModified  string    `json:"last_modified,omitempty"`
	ObservedAt    time.Time `json:"observed_at"`
}

type httpResponse struct {
	StatusCode int
	Headers    map[string]string
	Body       []byte
}

var (
	defaultOnce     sync.Once
	defaultObserver *Observer
)

type progressContextKey struct{}

// WithProgress attaches one transport-neutral progress sink to GitHub reads
// made below ctx. An explicit GetRequest.Progress takes precedence.
func WithProgress(ctx context.Context, reporter progress.Reporter) context.Context {
	if reporter == nil {
		return ctx
	}
	return context.WithValue(ctx, progressContextKey{}, reporter)
}

func Default() *Observer {
	defaultOnce.Do(func() {
		defaultObserver = &Observer{}
	})
	return defaultObserver
}

// Reader replaces the GitHub reads made below one context: Get answers Get and
// GetPages, Read answers Read, Execute answers Execute; a nil function leaves that call to the
// real observer. It is the seam a unit test uses to count and answer every read
// of a caller without a `gh` binary, a process or the network.
type Reader struct {
	Get     func(ctx context.Context, request GetRequest) (Response, error)
	Read    func(ctx context.Context, dir string, args ...string) ([]byte, error)
	Execute func(ctx context.Context, dir string, args ...string) CommandResponse
}

type readerContextKey struct{}

// WithReader makes every Get, GetPages and Execute below ctx go to reader.
func WithReader(ctx context.Context, reader Reader) context.Context {
	return context.WithValue(ctx, readerContextKey{}, reader)
}

func readerOf(ctx context.Context) Reader {
	reader, _ := ctx.Value(readerContextKey{}).(Reader)
	return reader
}

func Get(ctx context.Context, request GetRequest) (Response, error) {
	if reader := readerOf(ctx); reader.Get != nil {
		return reader.Get(ctx, request)
	}
	return Default().Get(ctx, request)
}

func Read(ctx context.Context, dir string, args ...string) ([]byte, error) {
	if reader := readerOf(ctx); reader.Read != nil {
		return reader.Read(ctx, dir, args...)
	}
	return Default().Read(ctx, dir, args...)
}

func Execute(ctx context.Context, dir string, args ...string) CommandResponse {
	if reader := readerOf(ctx); reader.Execute != nil {
		return reader.Execute(ctx, dir, args...)
	}
	return Default().Execute(ctx, dir, args...)
}

// IsTransientCommandFailure applies the observer's existing transient
// transport/provider classification to a single non-read command result. It
// classifies only; it never retries a mutation whose outcome may be unknown.
func IsTransientCommandFailure(ctx context.Context, response CommandResponse) bool {
	if response.Err == nil {
		return false
	}
	// Execute has already dispatched the mutation. If the caller deadline or
	// cancellation fired while it was in flight, the provider may have
	// accepted the write before the local process stopped observing it.
	if ctx.Err() != nil {
		return true
	}
	message := commandFailureMessage(response)
	lower := strings.ToLower(message)
	for _, marker := range []string{"http 500", "status code 500"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	_, retryable := retryableReadFailure(ctx, false, response, message)
	return retryable
}

func (o *Observer) Get(ctx context.Context, request GetRequest) (response Response, err error) {
	return o.getWithLock(ctx, request, acquireLock)
}

func (o *Observer) getWithLock(ctx context.Context, request GetRequest, lock func(string) (func() error, error)) (response Response, err error) {
	if request.Progress == nil {
		request.Progress, _ = ctx.Value(progressContextKey{}).(progress.Reporter)
	}
	request.Endpoint = strings.TrimSpace(request.Endpoint)
	if request.Endpoint == "" {
		return Response{}, errors.New("GitHub endpoint is required")
	}
	requestStartedAt := o.now()
	key := cacheKey(request.Repository, request.Target, request.Head, request.Endpoint, request.Query, request.Accept)
	cachePath, lockPath, err := o.pathsForKey(key)
	if err != nil {
		return Response{}, err
	}
	unlock, err := lock(lockPath)
	if err != nil {
		return Response{}, err
	}
	defer func() {
		if unlockErr := unlock(); unlockErr != nil {
			err = errors.Join(err, fmt.Errorf("release GitHub observer lock %s: %w", lockPath, unlockErr))
		}
	}()

	checkedAt := o.now()
	freshWindow := request.FreshWindow
	entry, cacheErr := readCacheEntry(cachePath)
	if cacheErr != nil {
		entry = nil
	}
	if entry != nil && len(entry.Body) > 0 {
		reuse := false
		if freshWindow > 0 && checkedAt.Sub(entry.ObservedAt) <= freshWindow {
			reuse = true
		}
		if freshWindow <= 0 && !entry.ObservedAt.Before(requestStartedAt) {
			reuse = true
		}
		if reuse {
			return Response{
				Body:       append([]byte(nil), entry.Body...),
				StatusCode: entry.StatusCode,
				Headers: map[string]string{
					"etag":          entry.ETag,
					"last-modified": entry.LastModified,
					"link":          entry.Link,
				},
				Cached:      true,
				ObservedAt:  entry.ObservedAt,
				CacheKey:    key,
				RequestHash: entry.RequestHash,
			}, nil
		}
	}

	headers := map[string]string{}
	if entry != nil {
		if entry.ETag != "" {
			headers["If-None-Match"] = entry.ETag
		}
		if entry.LastModified != "" {
			headers["If-Modified-Since"] = entry.LastModified
		}
	}
	httpResult, err := o.apiGet(ctx, request, headers)
	if err != nil {
		return Response{}, err
	}
	observedAt := o.now()
	switch httpResult.StatusCode {
	case 304:
		if entry == nil || len(entry.Body) == 0 {
			return Response{}, fmt.Errorf("GitHub returned 304 for %s without a cached body", request.Endpoint)
		}
		entry.Link = normalizeHeaders(httpResult.Headers, entry)["link"]
		entry.ObservedAt = observedAt
		if writeErr := writeCacheEntry(cachePath, entry); writeErr != nil {
			return Response{}, writeErr
		}
		return Response{
			Body:        append([]byte(nil), entry.Body...),
			StatusCode:  200,
			Headers:     normalizeHeaders(httpResult.Headers, entry),
			Cached:      true,
			ObservedAt:  entry.ObservedAt,
			CacheKey:    key,
			RequestHash: entry.RequestHash,
		}, nil
	case 200:
		updated := &cacheEntry{
			SchemaVersion: cacheSchemaVersion,
			Repository:    request.Repository,
			Target:        request.Target,
			Head:          request.Head,
			Endpoint:      request.Endpoint,
			RequestHash:   requestHash(request.Endpoint, request.Query, request.Accept),
			StatusCode:    httpResult.StatusCode,
			Body:          append([]byte(nil), httpResult.Body...),
			BodySHA256:    digest(httpResult.Body),
			ETag:          strings.TrimSpace(httpResult.Headers["etag"]),
			Link:          strings.TrimSpace(httpResult.Headers["link"]),
			LastModified:  strings.TrimSpace(httpResult.Headers["last-modified"]),
			ObservedAt:    observedAt,
		}
		if updated.ETag != "" || updated.LastModified != "" || len(updated.Body) > 0 {
			if writeErr := writeCacheEntry(cachePath, updated); writeErr != nil {
				return Response{}, writeErr
			}
		}
		return Response{
			Body:        append([]byte(nil), httpResult.Body...),
			StatusCode:  httpResult.StatusCode,
			Headers:     normalizeHeaders(httpResult.Headers, updated),
			ObservedAt:  updated.ObservedAt,
			CacheKey:    key,
			RequestHash: updated.RequestHash,
		}, nil
	default:
		return Response{}, fmt.Errorf("GitHub returned unexpected HTTP %d for %s", httpResult.StatusCode, request.Endpoint)
	}
}

func (o *Observer) Read(ctx context.Context, dir string, args ...string) ([]byte, error) {
	reporter, _ := ctx.Value(progressContextKey{}).(progress.Reporter)
	maxAttempts := o.maxAttempts()
	floor := o.attemptTimeoutFloor(args)
	startedAt := o.now()
	var lastCause string
	attemptsUsed := 0
	for attempt := 0; attempt < maxAttempts; attempt++ {
		// The remaining budget is checked BEFORE starting this attempt, and
		// the attempt's own timeout is clamped to it, so a stalling attempt
		// can never push total wall-clock time past MaxRetryElapsed: checking
		// only after an attempt completes let one attempt run the full
		// per-attempt floor even when that floor alone was under the cap,
		// then still permit a further full attempt afterward.
		remaining := o.remainingBudget(startedAt)
		if remaining <= 0 {
			break
		}
		attemptTimeout := floor
		if remaining < attemptTimeout {
			attemptTimeout = remaining
		}
		attemptsUsed = attempt + 1
		attemptCtx, cancelAttempt := o.attemptContext(ctx, attemptTimeout)
		result := o.Execute(attemptCtx, dir, args...)
		timedOut := errors.Is(attemptCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancelAttempt()
		if result.Err == nil {
			return append([]byte(nil), result.Stdout...), nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			// The caller's own context is cancelled or expired; that is
			// authoritative and must never be reported as a saturated-host
			// transient failure, which would be decorated with resume
			// guidance the caller never asked for.
			return nil, ctxErr
		}
		message := commandFailureMessage(result)
		cause, retryable := retryableReadFailure(ctx, timedOut, result, message)
		lastCause = cause
		elapsedExceeded := o.remainingBudget(startedAt) <= 0
		if !retryable || attempt+1 >= maxAttempts || elapsedExceeded {
			if retryable && attemptsUsed > 1 {
				return nil, fmt.Errorf("%w: gh %s failed after %d attempts (last cause: %s): %s",
					ErrTransientRetriesExhausted, strings.Join(args, " "), attemptsUsed, lastCause, message)
			}
			return nil, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), result.Err, message)
		}
		delay, reason := o.retryDelay(attempt, nil)
		delay = min(delay, max(0, o.remainingBudget(startedAt)))
		recordRetryTelemetry(ctx, cause)
		reportRetryProgress(reporter, repositoryArgument(args), "github_read", attempt+1, maxAttempts, cause, delay, reason)
		if sleepErr := o.sleep(ctx, delay); sleepErr != nil {
			return nil, fmt.Errorf("gh %s retry after %s: %w", strings.Join(args, " "), cause, sleepErr)
		}
	}
	return nil, fmt.Errorf("%w: gh %s did not return a response after %d attempts (last cause: %s)",
		ErrTransientRetriesExhausted, strings.Join(args, " "), attemptsUsed, lastCause)
}

func (o *Observer) Execute(ctx context.Context, dir string, args ...string) CommandResponse {
	if len(args) == 0 {
		return CommandResponse{Err: errors.New("GitHub command is required"), ExitCode: 2}
	}
	result := o.runner()(ctx, dir, args...)
	return CommandResponse{Stdout: append([]byte(nil), result.Stdout...), Stderr: append([]byte(nil), result.Stderr...), ExitCode: result.ExitCode, Err: result.Err}
}

func (o *Observer) apiGet(ctx context.Context, request GetRequest, conditional map[string]string) (httpResponse, error) {
	dir := request.Dir
	endpoint := request.Endpoint
	query := request.Query
	accept := request.Accept
	args := []string{"api", endpoint, "--include"}
	if len(query) > 0 {
		args = append(args, "--method", "GET")
	}
	if accept != "" {
		args = append(args, "-H", "Accept: "+accept)
	}
	keys := make([]string, 0, len(query))
	for key := range query {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "-f", key+"="+query[key])
	}
	conditionalKeys := make([]string, 0, len(conditional))
	for key := range conditional {
		conditionalKeys = append(conditionalKeys, key)
	}
	sort.Strings(conditionalKeys)
	for _, key := range conditionalKeys {
		if conditional[key] != "" {
			args = append(args, "-H", key+": "+conditional[key])
		}
	}
	var lastErr error
	maxAttempts := o.maxAttempts()
	floor := o.minAPIAttemptTimeout()
	startedAt := o.now()
	for attempt := 0; attempt < maxAttempts; attempt++ {
		// See the matching comment in Read: the remaining budget is checked
		// BEFORE this attempt starts, and the attempt's timeout is clamped to
		// it, so MaxRetryElapsed bounds real wall-clock time instead of being
		// checked only after an attempt that was itself under the cap.
		remaining := o.remainingBudget(startedAt)
		if remaining <= 0 {
			break
		}
		attemptTimeout := floor
		if remaining < attemptTimeout {
			attemptTimeout = remaining
		}
		attemptCtx, cancelAttempt := o.attemptContext(ctx, attemptTimeout)
		result := o.runner()(attemptCtx, dir, args...)
		timedOut := errors.Is(attemptCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancelAttempt()
		if ctxErr := ctx.Err(); ctxErr != nil {
			// The caller's own context is cancelled or expired; that is
			// authoritative and must never be reported as a saturated-host
			// transient failure (ErrTransientRetriesExhausted), which would be
			// decorated with resume guidance the caller never asked for.
			return httpResponse{}, ctxErr
		}
		elapsedExceeded := o.remainingBudget(startedAt) <= 0
		response, parseErr := parseIncludedResponse(result.Stdout)
		commandOK := result.Err == nil && result.ExitCode == 0
		if parseErr != nil && commandOK {
			return httpResponse{StatusCode: 200, Headers: map[string]string{}, Body: append([]byte(nil), result.Stdout...)}, nil
		}
		// gh returns a non-zero exit status for conditional requests whose
		// response is HTTP 304. The included response is authoritative in this
		// case; retain command failures for every other parsed status.
		if parseErr == nil && (commandOK || response.StatusCode == 304) {
			return response, nil
		}
		if parseErr == nil && isRetryableHTTPResponse(response) {
			delay, reason := o.retryDelay(attempt, response.Headers)
			// Provider backoff must not outlive this read's retry budget.
			delay = min(delay, max(0, o.remainingBudget(startedAt)))
			cause := fmt.Sprintf("HTTP %d", response.StatusCode)
			if attempt+1 >= maxAttempts || elapsedExceeded {
				return httpResponse{}, fmt.Errorf("%w: GitHub %s returned %s after %d attempts",
					ErrTransientRetriesExhausted, endpoint, cause, attempt+1)
			}
			recordRetryTelemetry(ctx, cause)
			reportRetry(request, attempt+1, maxAttempts, cause, delay, reason)
			if sleepErr := o.sleep(ctx, delay); sleepErr != nil {
				return httpResponse{}, fmt.Errorf("GitHub %s retry after %s: %w", endpoint, cause, sleepErr)
			}
			lastErr = fmt.Errorf("%w: GitHub %s returned %s", ErrTransientRetriesExhausted, endpoint, cause)
			continue
		}
		if parseErr == nil {
			message := strings.TrimSpace(string(result.Stderr))
			if message == "" {
				message = strings.TrimSpace(string(response.Body))
			}
			err := fmt.Errorf("GitHub %s returned HTTP %d: %s", endpoint, response.StatusCode, message)
			if response.StatusCode == 401 {
				err = causedError{err, ErrGHNotSignedIn}
			}
			return httpResponse{}, err
		}
		if result.Err != nil {
			message := strings.TrimSpace(string(result.Stderr))
			if message == "" {
				message = strings.TrimSpace(string(result.Stdout))
			}
			if isTemporaryCommandFailure(ctx, timedOut, result.Err, message) {
				delay, reason := o.retryDelay(attempt, nil)
				delay = min(delay, max(0, o.remainingBudget(startedAt)))
				cause := temporaryFailureCause(message, result.Err)
				if attempt+1 >= maxAttempts || elapsedExceeded {
					return httpResponse{}, fmt.Errorf("%w: gh api %s failed temporarily after %d attempts: %s",
						ErrTransientRetriesExhausted, endpoint, attempt+1, cause)
				}
				recordRetryTelemetry(ctx, cause)
				reportRetry(request, attempt+1, maxAttempts, cause, delay, reason)
				if sleepErr := o.sleep(ctx, delay); sleepErr != nil {
					return httpResponse{}, fmt.Errorf("GitHub %s retry after %s: %w", endpoint, cause, sleepErr)
				}
				lastErr = fmt.Errorf("%w: gh api %s failed temporarily: %s", ErrTransientRetriesExhausted, endpoint, cause)
				continue
			}
			return httpResponse{}, fmt.Errorf("gh api %s: %w: %s", endpoint, result.Err, message)
		}
		return httpResponse{}, parseErr
	}
	if lastErr != nil {
		return httpResponse{}, lastErr
	}
	return httpResponse{}, fmt.Errorf("GitHub did not return a response for %s", endpoint)
}

func reportRetry(request GetRequest, attempt, maxAttempts int, cause string, delay time.Duration, delayReason string) {
	reportRetryProgress(request.Progress, request.Repository, "github_api", attempt, maxAttempts, cause, delay, delayReason)
}

func reportRetryProgress(reporter progress.Reporter, repository, operation string, attempt, maxAttempts int, cause string, delay time.Duration, delayReason string) {
	detail := fmt.Sprintf("attempt %d/%d failed: %s; retrying in %s", attempt, maxAttempts, cause, delay)
	if delayReason != "" {
		detail += " (" + delayReason + ")"
	}
	progress.Report(reporter, progress.Event{
		Operation: operation, Phase: "retry", Repository: repository,
		Detail: detail, State: progress.Waiting,
	})
}

func commandFailureMessage(result CommandResponse) string {
	message := strings.TrimSpace(string(result.Stderr))
	if stdout := strings.TrimSpace(string(result.Stdout)); stdout != "" {
		if message != "" {
			message += ": "
		}
		message += stdout
	}
	if message == "" && result.Err != nil {
		message = result.Err.Error()
	}
	return message
}

func retryableReadFailure(outerCtx context.Context, timedOut bool, result CommandResponse, message string) (string, bool) {
	if outerCtx.Err() != nil {
		// The caller's own context is already cancelled or expired; that is
		// authoritative and must never be reclassified as a transient,
		// retryable GitHub read failure just because the last observed
		// output also happened to mention an HTTP status or rate limit.
		return "", false
	}
	lower := strings.ToLower(message)
	for _, status := range []int{429, 502, 503, 504} {
		for _, marker := range []string{fmt.Sprintf("http %d", status), fmt.Sprintf("status code %d", status)} {
			if strings.Contains(lower, marker) {
				return fmt.Sprintf("HTTP %d", status), true
			}
		}
	}
	if strings.Contains(lower, "secondary rate limit") || strings.Contains(lower, "rate limit exceeded") {
		return "GitHub rate limit", true
	}
	if isTemporaryCommandFailure(outerCtx, timedOut, result.Err, message) {
		return temporaryFailureCause(message, result.Err), true
	}
	return "", false
}

func repositoryArgument(args []string) string {
	for index, arg := range args {
		if arg == "--repo" && index+1 < len(args) {
			return strings.TrimSpace(args[index+1])
		}
		if strings.HasPrefix(arg, "--repo=") {
			return strings.TrimSpace(strings.TrimPrefix(arg, "--repo="))
		}
	}
	return ""
}

func isRetryableHTTPResponse(response httpResponse) bool {
	switch response.StatusCode {
	case 429, 502, 503, 504:
		return true
	case 403:
		if strings.TrimSpace(response.Headers["retry-after"]) != "" {
			return true
		}
		if strings.TrimSpace(response.Headers["x-ratelimit-remaining"]) == "0" {
			return true
		}
		body := strings.ToLower(string(response.Body))
		return strings.Contains(body, "secondary rate limit") || strings.Contains(body, "rate limit exceeded")
	default:
		return false
	}
}

// isTemporaryCommandFailure classifies a failed gh invocation as transient or
// authoritative. outerCtx is the context the caller passed in for the whole
// (possibly multi-attempt) operation, never the per-attempt context: if
// outerCtx is already done, that cancellation or deadline is authoritative
// and nothing is retryable. timedOut reports that THIS attempt's own bounded
// per-attempt timeout expired (the gh subprocess was killed by signal because
// its exec context ran out, typically surfacing as "signal: killed") while
// outerCtx was still live — that is exactly the transient case a saturated
// host produces, and it is safe to retry with a fresh per-attempt timeout.
func isTemporaryCommandFailure(outerCtx context.Context, timedOut bool, err error, message string) bool {
	if err == nil {
		return false
	}
	if outerCtx.Err() != nil {
		// The caller's own context is cancelled or has run out of time; that
		// is authoritative and never a reason to keep retrying in-process.
		return false
	}
	if timedOut {
		return true
	}
	// "signal: killed" and "deadline exceeded" are checked against err.Error()
	// ONLY, never against combined stdout+stderr: those two fragments name the
	// exact process-kill semantics the timedOut check above already detects
	// reliably from exec.CommandContext, and command OUTPUT (a PR title, body,
	// or log line quoting that literal text) is attacker- or author-influenced
	// content that must never be able to make an authoritative failure look
	// like a saturated host that is safe to retry.
	errText := strings.ToLower(strings.TrimSpace(err.Error()))
	if strings.Contains(errText, "signal: killed") || strings.Contains(errText, "deadline exceeded") {
		return true
	}
	var networkError net.Error
	if errors.As(err, &networkError) && networkError.Timeout() {
		return true
	}
	combined := strings.ToLower(strings.TrimSpace(message + " " + err.Error()))
	for _, fragment := range []string{
		"error connecting to api.github.com",
		"connection reset",
		"connection refused",
		"connection closed",
		"server closed idle connection",
		"temporary failure",
		"temporarily unavailable",
		"tls handshake timeout",
		"i/o timeout",
		"unexpected eof",
	} {
		if strings.Contains(combined, fragment) {
			return true
		}
	}
	return false
}

func temporaryFailureCause(message string, err error) string {
	// Mirrors isTemporaryCommandFailure above: "signal: killed" and "deadline
	// exceeded" are matched against err.Error() only, never against command
	// output, so the reported cause always agrees with what actually made the
	// failure retryable.
	errText := strings.ToLower(strings.TrimSpace(err.Error()))
	for _, cause := range []string{"signal: killed", "deadline exceeded"} {
		if strings.Contains(errText, cause) {
			return cause
		}
	}
	combined := strings.ToLower(strings.TrimSpace(message + " " + err.Error()))
	for _, cause := range []string{
		"error connecting to api.github.com",
		"connection reset",
		"connection refused",
		"connection closed",
		"server closed idle connection",
		"temporary failure",
		"temporarily unavailable",
		"tls handshake timeout",
		"i/o timeout",
		"unexpected eof",
	} {
		if strings.Contains(combined, cause) {
			return cause
		}
	}
	return "temporary network failure"
}

func (o *Observer) pathsForKey(key string) (cachePath, lockPath string, err error) {
	stateDir := o.stateDir()
	if err := os.MkdirAll(filepath.Join(stateDir, "cache"), 0o700); err != nil {
		return "", "", fmt.Errorf("create GitHub observer cache directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(stateDir, "locks"), 0o700); err != nil {
		return "", "", fmt.Errorf("create GitHub observer lock directory: %w", err)
	}
	return filepath.Join(stateDir, "cache", key+".json"), filepath.Join(stateDir, "locks", key+".lock"), nil
}

func (o *Observer) runner() func(context.Context, string, ...string) commandResult {
	if o.Run != nil {
		return o.Run
	}
	if o.Locate != nil {
		return func(ctx context.Context, dir string, args ...string) commandResult {
			path, err := o.Locate()
			if err != nil {
				return commandResult{ExitCode: 1, Err: err}
			}
			return runExecutable(ctx, path, dir, args...)
		}
	}
	return runGH
}

func (o *Observer) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func (o *Observer) sleep(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	if o.Sleep != nil {
		return o.Sleep(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (o *Observer) randomIntn(max int64) int64 {
	if max <= 0 {
		return 0
	}
	if o.RandomIntn != nil {
		return o.RandomIntn(max)
	}
	return time.Now().UnixNano() % max
}

func (o *Observer) maxAttempts() int {
	if o.MaxAttempts > 0 {
		return o.MaxAttempts
	}
	return defaultMaxAttempts
}

func (o *Observer) baseBackoff() time.Duration {
	if o.BaseBackoff > 0 {
		return o.BaseBackoff
	}
	return defaultBaseBackoff
}

func (o *Observer) maxBackoff() time.Duration {
	if o.MaxBackoff > 0 {
		return o.MaxBackoff
	}
	return defaultMaxBackoff
}

func (o *Observer) minAPIAttemptTimeout() time.Duration {
	if o.MinAPIAttemptTimeout > 0 {
		return o.MinAPIAttemptTimeout
	}
	return defaultMinAPIAttemptTimeout
}

func (o *Observer) maxRetryElapsed() time.Duration {
	if o.MaxRetryElapsed > 0 {
		return o.MaxRetryElapsed
	}
	return defaultMaxRetryElapsed
}

// remainingBudget returns how much of MaxRetryElapsed is left before
// startedAt's retry loop must stop, checked BEFORE an attempt starts so a
// stalling attempt itself can never push the loop's wall-clock time past the
// cap. A non-positive result means no further attempt may begin.
func (o *Observer) remainingBudget(startedAt time.Time) time.Duration {
	return o.maxRetryElapsed() - o.now().Sub(startedAt)
}

// attemptTimeoutFloor picks the per-attempt exec timeout floor for one gh
// invocation: `gh api` and `gh pr view` never get less than
// minAPIAttemptTimeout (a saturated host still owes those calls a real shot
// at GitHub answering); every other gh command keeps the shorter general
// default.
func (o *Observer) attemptTimeoutFloor(args []string) time.Duration {
	if isAPIOrPRViewCommand(args) {
		return o.minAPIAttemptTimeout()
	}
	return defaultCommandTimout
}

func isAPIOrPRViewCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "api" {
		return true
	}
	return args[0] == "pr" && len(args) > 1 && args[1] == "view"
}

func (o *Observer) stateDir() string {
	if strings.TrimSpace(o.StateDir) != "" {
		return o.StateDir
	}
	if stateHome := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); stateHome != "" {
		return filepath.Join(stateHome, "wb", "github-observer")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".wb", "github-observer")
	}
	return filepath.Join(home, ".local", "state", "wb", "github-observer")
}

func (o *Observer) retryDelay(attempt int, headers map[string]string) (time.Duration, string) {
	capDelay := o.baseBackoff()
	for i := 0; i < attempt; i++ {
		capDelay *= 2
		if capDelay >= o.maxBackoff() {
			capDelay = o.maxBackoff()
			break
		}
	}
	jitter := time.Duration(o.randomIntn(int64(capDelay) + 1))
	delay := jitter
	reason := "exponential full-jitter backoff"
	if retryAfter := parseRetryAfter(headers["retry-after"], o.now()); retryAfter > delay {
		delay = retryAfter
		reason = "Retry-After"
	}
	// GitHub also sends the quota reset time on ordinary service failures.
	// Only an exhausted quota makes that timestamp a required retry delay.
	if strings.TrimSpace(headers["x-ratelimit-remaining"]) == "0" {
		if reset := parseRateLimitReset(headers["x-ratelimit-reset"], o.now()); reset > delay {
			delay = reset
			reason = "X-RateLimit-Reset"
		}
	}
	if delay <= 0 {
		delay = o.baseBackoff()
	}
	return delay, reason
}

func runGH(ctx context.Context, dir string, args ...string) commandResult {
	return runExecutable(ctx, "gh", dir, args...)
}

func runExecutable(ctx context.Context, executable, dir string, args ...string) commandResult {
	command := exec.CommandContext(ctx, executable, args...) //nolint:gosec // gh, by name or at the path Locate gave; no shell
	command.Dir = dir
	command.Env = console.Env()
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	result := commandResult{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), Err: err}
	if err == nil {
		return result
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		result.ExitCode = exitErr.ExitCode()
	} else {
		result.ExitCode = 1
	}
	result.Err = commandError(err, result.ExitCode)
	return result
}

// attemptContext derives one attempt's bounded exec context, called fresh
// inside each retry-loop iteration so a killed or timed-out attempt never
// consumes the budget of the attempts that follow it. When the caller's own
// ctx already carries an explicit deadline, that deadline is authoritative
// and is not extended or shortened here — only its cancellation propagates.
func (o *Observer) attemptContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func readCacheEntry(path string) (*cacheEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read GitHub observer cache %s: %w", path, err)
	}
	var entry cacheEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return nil, fmt.Errorf("decode GitHub observer cache %s: %w", path, err)
	}
	if entry.SchemaVersion != cacheSchemaVersion {
		return nil, nil
	}
	if entry.BodySHA256 != digest(entry.Body) {
		return nil, fmt.Errorf("GitHub observer cache %s body digest mismatch", path)
	}
	return &entry, nil
}

func writeCacheEntry(path string, entry *cacheEntry) error {
	return writeCacheEntryInjected(path, entry, nil)
}

// writeCacheEntryInjected is writeCacheEntry's test seam (task-9 PR-8): every
// production call site reaches it only through writeCacheEntry, which always
// passes a nil *filewrite.Injector, so production behaviour is unchanged. A
// test passes its own Injector to reach the create/chmod/write/close/rename
// failure branches deterministically. The write-failure and close-failure
// branches deliberately share the same "write GitHub observer cache %s: %w"
// error text, matching the pre-migration original.
func writeCacheEntryInjected(path string, entry *cacheEntry, inj *filewrite.Injector) error {
	raw, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode GitHub observer cache %s: %w", path, err)
	}
	tmpFile, err := filewrite.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*", inj)
	if err != nil {
		return fmt.Errorf("create GitHub observer cache temp file for %s: %w", path, err)
	}
	tmp := tmpFile.Name()
	defer func() { _ = os.Remove(tmp) }()
	if err := filewrite.ChmodFile(tmpFile, 0o600, tmp, inj); err != nil {
		_ = filewrite.Close(tmpFile, tmp, inj)
		return fmt.Errorf("set GitHub observer cache temp permissions for %s: %w", path, err)
	}
	if err := filewrite.Write(tmpFile, raw, tmp, inj); err != nil {
		_ = filewrite.Close(tmpFile, tmp, inj)
		return fmt.Errorf("write GitHub observer cache %s: %w", path, err)
	}
	if err := filewrite.Close(tmpFile, tmp, inj); err != nil {
		return fmt.Errorf("write GitHub observer cache %s: %w", path, err)
	}
	if err := filewrite.Rename(tmp, path, inj); err != nil {
		return fmt.Errorf("activate GitHub observer cache %s: %w", path, err)
	}
	return nil
}

func cacheKey(repository, target, head, endpoint string, query map[string]string, accept string) string {
	var builder strings.Builder
	builder.WriteString(strings.TrimSpace(repository))
	builder.WriteByte('\n')
	builder.WriteString(strings.TrimSpace(target))
	builder.WriteByte('\n')
	builder.WriteString(strings.TrimSpace(head))
	builder.WriteByte('\n')
	builder.WriteString(requestHash(endpoint, query, accept))
	sum := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(sum[:])
}

func requestHash(endpoint string, query map[string]string, accept string) string {
	keys := make([]string, 0, len(query))
	for key := range query {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	builder.WriteString(strings.TrimSpace(endpoint))
	builder.WriteByte('\n')
	builder.WriteString(strings.TrimSpace(accept))
	for _, key := range keys {
		builder.WriteByte('\n')
		builder.WriteString(key)
		builder.WriteByte('=')
		builder.WriteString(query[key])
	}
	sum := sha256.Sum256([]byte(builder.String()))
	return hex.EncodeToString(sum[:])
}

func normalizeHeaders(headers map[string]string, entry *cacheEntry) map[string]string {
	normalized := map[string]string{}
	for key, value := range headers {
		normalized[strings.ToLower(strings.TrimSpace(key))] = value
	}
	if entry != nil {
		if entry.ETag != "" && normalized["etag"] == "" {
			normalized["etag"] = entry.ETag
		}
		if normalized["link"] == "" {
			normalized["link"] = entry.Link
		}
		if entry.LastModified != "" && normalized["last-modified"] == "" {
			normalized["last-modified"] = entry.LastModified
		}
	}
	return normalized
}

func digest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func parseIncludedResponse(raw []byte) (httpResponse, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return httpResponse{}, errors.New("empty GitHub response")
	}
	normalized := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	separator := []byte("\n\n")
	index := bytes.Index(normalized, separator)
	if index < 0 {
		return httpResponse{}, errors.New("GitHub response omitted headers")
	}
	headerBlock := string(normalized[:index])
	body := append([]byte(nil), normalized[index+len(separator):]...)
	lines := strings.Split(headerBlock, "\n")
	statusFields := strings.Fields(lines[0])
	if len(statusFields) < 2 {
		return httpResponse{}, fmt.Errorf("GitHub response status line malformed: %q", lines[0])
	}
	statusCode, err := strconv.Atoi(statusFields[1])
	if err != nil {
		return httpResponse{}, fmt.Errorf("GitHub response status line malformed: %q", lines[0])
	}
	headers := map[string]string{}
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		headers[strings.ToLower(strings.TrimSpace(line[:colon]))] = strings.TrimSpace(line[colon+1:])
	}
	return httpResponse{StatusCode: statusCode, Headers: headers, Body: body}, nil
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := httpTime(value); err == nil {
		delay := at.Sub(now.UTC())
		if delay > 0 {
			return delay
		}
	}
	return 0
}

func parseRateLimitReset(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds <= 0 {
		return 0
	}
	delay := time.Unix(seconds, 0).UTC().Sub(now.UTC())
	if delay > 0 {
		return delay
	}
	return 0
}

func httpTime(value string) (time.Time, error) {
	for _, layout := range []string{time.RFC1123, time.RFC1123Z, time.RFC850, time.ANSIC} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid HTTP time %q", value)
}

func acquireLock(path string) (func() error, error) {
	return acquireLockWithOps(path, unix.Flock, unix.Close)
}

func acquireLockWithOps(path string, flock func(int, int) error, closeFD func(int) error) (func() error, error) {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open GitHub observer lock %s: %w", path, err)
	}
	if err := flock(fd, unix.LOCK_EX); err != nil {
		_ = closeFD(fd)
		return nil, fmt.Errorf("lock GitHub observer lock %s: %w", path, err)
	}
	return func() error {
		if unlockErr := flock(fd, unix.LOCK_UN); unlockErr != nil {
			_ = closeFD(fd)
			return unlockErr
		}
		return closeFD(fd)
	}, nil
}
