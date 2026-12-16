package wbupdate

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/strongo/cli-helpers/selfupdate"
)

// The shared selfupdate library sends its GitHub release lookup without
// credentials, so an unauthenticated caller shares GitHub's 60-requests-per-
// hour limit with everything else on its IP address (sneat-dev/wb#1094). The
// library's own extension point for this is Config.HTTPClient; WithGitHubAuth
// fills it with a transport that adds a bearer token to api.github.com
// requests only (REQ: authenticated-release-lookup).

// githubAPIHost is the only host the token is ever sent to. Release assets
// download from github.com (Config.DownloadURL's default) and are redirected
// to a storage host from there; neither is this host, so neither ever sees
// the token, and a redirect away from this host drops it because the header
// is added per request rather than copied from the first one.
const githubAPIHost = "api.github.com"

// ghTokenTimeout bounds `gh auth token`, so a gh that waits on something
// cannot hold the release lookup hostage. Expiry means "no token".
const ghTokenTimeout = 10 * time.Second

// Token sources, in the order GitHubTokenResolver tries them. They name where
// a token came from; the token itself is never part of any message.
const (
	TokenSourceGHToken     = "GH_TOKEN"
	TokenSourceGitHubToken = "GITHUB_TOKEN"
	TokenSourceGHCLI       = "gh auth token"
)

// GitHubTokenResolver finds a GitHub token for api.github.com: GH_TOKEN, then
// GITHUB_TOKEN, then `gh auth token --hostname github.com` (the same order gh
// itself honors). Getenv and Runner are seams so a test never reads the
// developer's real environment or gh credentials.
type GitHubTokenResolver struct {
	Getenv func(string) string
	Runner runner.Runner
}

// Resolve returns the token and the name of its source, or two empty strings
// when no source yields one. A failing or missing gh is not an error: the
// lookup then simply goes out unauthenticated. gh's output is never echoed.
func (r GitHubTokenResolver) Resolve(ctx context.Context) (token, source string) {
	for _, name := range []string{TokenSourceGHToken, TokenSourceGitHubToken} {
		if value := strings.TrimSpace(r.Getenv(name)); value != "" {
			return value, name
		}
	}
	ctx, cancel := context.WithTimeout(ctx, ghTokenTimeout)
	defer cancel()
	result, err := r.Runner.Run(ctx, "", "gh", "auth", "token", "--hostname", "github.com")
	if err != nil || result.ExitCode != 0 {
		return "", ""
	}
	if value := strings.TrimSpace(result.Stdout); value != "" {
		return value, TokenSourceGHCLI
	}
	return "", ""
}

// WithGitHubAuth returns cfg with an HTTPClient whose api.github.com requests
// carry the resolver's token. An HTTPClient cfg already has is copied and its
// transport wrapped, never mutated. The token is resolved on the first
// api.github.com request, not here, so building the command tree never runs gh.
func WithGitHubAuth(cfg selfupdate.Config, resolver GitHubTokenResolver) selfupdate.Config {
	client := &http.Client{}
	if cfg.HTTPClient != nil {
		copied := *cfg.HTTPClient
		client = &copied
	}
	client.Transport = &githubAuthTransport{base: client.Transport, resolve: resolver.Resolve}
	cfg.HTTPClient = client
	return cfg
}

type githubAuthTransport struct {
	base    http.RoundTripper
	resolve func(context.Context) (string, string)

	once   sync.Once
	token  string
	source string
}

func (t *githubAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	if req.URL.Scheme != "https" || req.URL.Host != githubAPIHost {
		return base.RoundTrip(req)
	}
	t.once.Do(func() { t.token, t.source = t.resolve(req.Context()) })
	if t.token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+t.token)
	} else if blankCredential(req.Header.Get("Authorization")) && len(req.Header.Values("Authorization")) > 0 {
		// A wrapper further out set an empty "Bearer " from a blank variable;
		// GitHub rejects that, so it must not go out. A non-blank header
		// someone else set is left alone.
		req = req.Clone(req.Context())
		req.Header.Del("Authorization")
	}
	resp, err := base.RoundTrip(req)
	if err != nil || !rateLimited(resp) {
		return resp, err
	}
	if resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
	}
	limit := &RateLimitError{Authenticated: t.token != "", Source: t.source, HadRetryAfter: resp.Header.Get("Retry-After") != ""}
	// With no quota left the earliest retry is the later of Retry-After and
	// the primary reset; otherwise (a secondary limit) Retry-After alone.
	reset := rateLimitReset(resp.Header)
	retryAfter := resp.Header.Get("Retry-After")
	if resp.Header.Get("X-RateLimit-Remaining") == "0" && (retryAfter == "" || !reset.IsZero() && !retryAfterDeadline(retryAfter, time.Now()).After(reset)) {
		limit.Reset = reset
	} else {
		limit.Wait = secondaryLimitWait(resp.Header.Get("Retry-After"))
	}
	return nil, limit
}

// blankCredential reports an Authorization value with no credential after the
// scheme ("", "Bearer", "Bearer ").
func blankCredential(value string) bool {
	_, credential, _ := strings.Cut(strings.TrimSpace(value), " ")
	return strings.TrimSpace(credential) == ""
}

// maxRetryAfterSeconds caps a numeric Retry-After (24h) so converting it to a
// time.Duration cannot overflow.
const maxRetryAfterSeconds = 24 * 60 * 60

// retryAfterDeadline is when a Retry-After value (seconds or an HTTP date)
// elapses; the zero time when it is absent or unparseable.
func retryAfterDeadline(retryAfter string, now time.Time) time.Time {
	retryAfter = strings.TrimSpace(retryAfter)
	if seconds, err := strconv.ParseInt(retryAfter, 10, 64); err == nil && seconds >= 0 {
		return now.Add(time.Duration(min(seconds, maxRetryAfterSeconds)) * time.Second)
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return at
	}
	return time.Time{}
}

// secondaryLimitWait words how long to wait after a secondary limit, from
// Retry-After (seconds or an HTTP date); the primary reset time is never used.
func secondaryLimitWait(retryAfter string) string {
	retryAfter = strings.TrimSpace(retryAfter)
	if seconds, err := strconv.ParseInt(retryAfter, 10, 64); err == nil && seconds >= 0 {
		return fmt.Sprintf("wait %d seconds", min(seconds, maxRetryAfterSeconds))
	}
	if at, err := http.ParseTime(retryAfter); err == nil {
		return "retry after " + at.UTC().Format(time.RFC3339)
	}
	return "wait at least one minute"
}

// rateLimitBodyProbe is how much of a 403/429 body is read to find GitHub's
// secondary-rate-limit wording.
const rateLimitBodyProbe = 4 << 10

// rateLimited reports GitHub's primary limit (403/429 with no requests
// remaining) and its secondary limit (403/429 with Retry-After, or whose body
// says "secondary rate limit"). It reads at most rateLimitBodyProbe bytes of
// the body and restores resp.Body so a non-limit response reaches the caller
// intact.
func rateLimited(resp *http.Response) bool {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return false
	}
	if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" {
		return true
	}
	if resp.Body == nil {
		return false
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, rateLimitBodyProbe))
	resp.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(head), resp.Body), Closer: resp.Body}
	return strings.Contains(strings.ToLower(string(head)), "secondary rate limit")
}

type readCloser struct {
	io.Reader
	io.Closer
}

func rateLimitReset(header http.Header) time.Time {
	seconds, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(seconds, 0).UTC()
}

// RateLimitError replaces a GitHub rate-limit response to an api.github.com
// request. It says whether the request carried a token and how to proceed,
// and never contains the token.
type RateLimitError struct {
	Authenticated bool
	// Source names where the token came from (e.g. "GH_TOKEN"); empty when
	// the request was unauthenticated.
	Source string
	// Reset is when GitHub says the limit resets; zero when it did not say.
	Reset time.Time
	// Wait is the retry advice for a secondary limit, which has no primary
	// reset time; empty for a primary limit.
	Wait string
	// HadRetryAfter is set when the response carried Retry-After, in which
	// case the message never suggests a higher-limit token.
	HadRetryAfter bool
}

func (e *RateLimitError) Error() string {
	if e.Wait != "" {
		// A secondary limit or an explicit Retry-After: wait advice only.
		wait := " (" + e.Wait + ")"
		if e.Authenticated {
			return fmt.Sprintf("GitHub API rate limit exceeded for an authenticated request (token from %s)%s", e.Source, wait)
		}
		return fmt.Sprintf("GitHub API rate limit exceeded for an unauthenticated request%s; authenticate by setting GH_TOKEN or GITHUB_TOKEN, or by running `gh auth login`", wait)
	}
	reset := ""
	if !e.Reset.IsZero() {
		reset = " (resets at " + e.Reset.Format(time.RFC3339) + ")"
	}
	if e.Authenticated && e.HadRetryAfter {
		return fmt.Sprintf("GitHub API rate limit exceeded for an authenticated request (token from %s)%s", e.Source, reset)
	}
	if e.Authenticated {
		return fmt.Sprintf("GitHub API rate limit exceeded for an authenticated request (token from %s)%s; wait for the reset or use a token with a higher limit", e.Source, reset)
	}
	return fmt.Sprintf("GitHub API rate limit exceeded for an unauthenticated request%s; authenticate by setting GH_TOKEN or GITHUB_TOKEN, or by running `gh auth login`", reset)
}
