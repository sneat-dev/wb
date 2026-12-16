package wbupdate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/strongo/cli-helpers/selfupdate"
)

const testToken = "ghp_test-token-must-never-leak"

var ghAuthTokenArgv = []string{"gh", "auth", "token", "--hostname", "github.com"}

// recordingTransport is an in-process GitHub: it records every request it
// receives and answers it with respond. No request ever leaves the process.
type recordingTransport struct {
	mu       sync.Mutex
	requests []*http.Request
	respond  func(*http.Request) (*http.Response, error)
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.mu.Unlock()
	return r.respond(req)
}

func (r *recordingTransport) authorizations() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	values := make([]string, 0, len(r.requests))
	for _, req := range r.requests {
		values = append(values, req.Header.Get("Authorization"))
	}
	return values
}

func releasesOK(*http.Request) (*http.Response, error) {
	return textResponse(http.StatusOK, nil, `[{"tag_name":"v9.9.9","prerelease":false,"draft":false}]`), nil
}

func textResponse(status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = make(http.Header)
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func envOf(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

// authConfig is wb's self-update Config as cmd/wb builds it, with only the
// network transport replaced by the in-process fake. ReleasesAPIURL keeps
// its real api.github.com default, so the host check is exercised as is.
func authConfig(base http.RoundTripper, resolver GitHubTokenResolver) selfupdate.Config {
	cfg := Config("0.1.0")
	cfg.HTTPClient = &http.Client{Transport: base}
	return WithGitHubAuth(cfg, resolver)
}

func TestReleaseLookupSendsTokenFromFirstAvailableSource(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		env  map[string]string
		gh   *runner.Result
	}{
		{"GH_TOKEN wins over GITHUB_TOKEN", map[string]string{"GH_TOKEN": testToken, "GITHUB_TOKEN": "other"}, nil},
		{"GITHUB_TOKEN when GH_TOKEN is unset", map[string]string{"GITHUB_TOKEN": " " + testToken + "\n"}, nil},
		{"gh auth token when no variable is set", map[string]string{"GH_TOKEN": "  "}, &runner.Result{Stdout: testToken + "\n"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			gh := runnertest.New(t)
			if testCase.gh != nil {
				gh.ExpectArgv(ghAuthTokenArgv, *testCase.gh, nil)
			}
			github := &recordingTransport{respond: releasesOK}
			cfg := authConfig(github, GitHubTokenResolver{Getenv: envOf(testCase.env), Runner: gh})

			tag, err := cfg.LatestRelease(context.Background())
			if err != nil || tag != "v9.9.9" {
				t.Fatalf("LatestRelease() = %q, %v; want v9.9.9", tag, err)
			}
			if got := github.authorizations(); len(got) != 1 || got[0] != "Bearer "+testToken {
				t.Fatalf("Authorization headers = %q, want one bearer token", got)
			}
		})
	}
}

func TestReleaseLookupIsUnauthenticatedWhenNoTokenSourceYieldsOne(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		result runner.Result
		err    error
	}{
		{"gh is missing", runner.Result{}, errors.New("exec: \"gh\": executable file not found in $PATH")},
		{"gh is not logged in", runner.Result{ExitCode: 1, Stderr: "no oauth token"}, nil},
		{"gh prints nothing", runner.Result{Stdout: "\n"}, nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			gh := runnertest.New(t).ExpectArgv(ghAuthTokenArgv, testCase.result, testCase.err)
			github := &recordingTransport{respond: releasesOK}
			cfg := authConfig(github, GitHubTokenResolver{Getenv: envOf(nil), Runner: gh})

			if _, err := cfg.LatestRelease(context.Background()); err != nil {
				t.Fatalf("LatestRelease(): %v", err)
			}
			if _, err := cfg.LatestRelease(context.Background()); err != nil {
				t.Fatalf("second LatestRelease(): %v", err)
			}
			if got := github.authorizations(); len(got) != 2 || got[0] != "" || got[1] != "" {
				t.Fatalf("Authorization headers = %q, want none", got)
			}
			if gh.CallCount() != 1 {
				t.Fatalf("gh auth token ran %d times, want once per command", gh.CallCount())
			}
		})
	}
}

func TestTokenIsSentOnlyToGitHubAPIOverHTTPS(t *testing.T) {
	t.Parallel()
	for _, url := range []string{
		"https://github.com/sneat-dev/wb/releases/download/v9.9.9/wb_9.9.9_checksums.txt",
		"https://objects.githubusercontent.com/asset",
		"http://api.github.com/repos/sneat-dev/wb/releases",
		"https://api.github.com.example.com/repos/sneat-dev/wb/releases",
	} {
		t.Run(url, func(t *testing.T) {
			t.Parallel()
			github := &recordingTransport{respond: releasesOK}
			resolver := GitHubTokenResolver{Getenv: envOf(map[string]string{"GH_TOKEN": testToken}), Runner: runnertest.New(t)}
			client := authConfig(github, resolver).HTTPClient

			resp, err := client.Get(url)
			if err != nil {
				t.Fatalf("GET %s: %v", url, err)
			}
			_ = resp.Body.Close()
			if got := github.authorizations(); len(got) != 1 || got[0] != "" {
				t.Fatalf("Authorization headers = %q, want none for %s", got, url)
			}
		})
	}
}

func TestRedirectFromGitHubAPIToForeignHostDropsToken(t *testing.T) {
	t.Parallel()
	github := &recordingTransport{respond: func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == githubAPIHost {
			header := http.Header{"Location": []string{"https://objects.githubusercontent.com/redirected"}}
			return textResponse(http.StatusFound, header, ""), nil
		}
		return releasesOK(req)
	}}
	resolver := GitHubTokenResolver{Getenv: envOf(map[string]string{"GH_TOKEN": testToken}), Runner: runnertest.New(t)}
	cfg := authConfig(github, resolver)

	if _, err := cfg.LatestRelease(context.Background()); err != nil {
		t.Fatalf("LatestRelease(): %v", err)
	}
	got := github.authorizations()
	if len(got) != 2 || got[0] != "Bearer "+testToken || got[1] != "" {
		t.Fatalf("Authorization headers = %q, want the token on api.github.com only", got)
	}
}

func TestRedirectWithinGitHubAPIKeepsToken(t *testing.T) {
	t.Parallel()
	github := &recordingTransport{respond: func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/repositories/1/releases" {
			header := http.Header{"Location": []string{"https://api.github.com/repositories/1/releases"}}
			return textResponse(http.StatusMovedPermanently, header, ""), nil
		}
		return releasesOK(req)
	}}
	resolver := GitHubTokenResolver{Getenv: envOf(map[string]string{"GH_TOKEN": testToken}), Runner: runnertest.New(t)}
	cfg := authConfig(github, resolver)

	if _, err := cfg.LatestRelease(context.Background()); err != nil {
		t.Fatalf("LatestRelease(): %v", err)
	}
	got := github.authorizations()
	if len(got) != 2 || got[0] != "Bearer "+testToken || got[1] != "Bearer "+testToken {
		t.Fatalf("Authorization headers = %q, want the token on both api.github.com hops", got)
	}
}

func TestForbiddenWithNilBodyIsNotARateLimitAndDoesNotPanic(t *testing.T) {
	t.Parallel()
	github := &recordingTransport{respond: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header)}, nil
	}}
	cfg := authConfig(github, GitHubTokenResolver{Getenv: envOf(map[string]string{"GH_TOKEN": testToken}), Runner: runnertest.New(t)})

	_, err := cfg.LatestRelease(context.Background())
	var rateLimit *RateLimitError
	if err == nil || errors.As(err, &rateLimit) {
		t.Fatalf("LatestRelease() error = %v, want a plain failure", err)
	}
}

func TestAuthorizationHeaderHandling(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		token  string
		header []string
		want   []string
	}{
		{"our token replaces an existing header", testToken, []string{"Bearer other"}, []string{"Bearer " + testToken}},
		{"blank bearer is removed when we have no token", "", []string{"Bearer "}, nil},
		{"empty header is removed when we have no token", "", []string{""}, nil},
		{"scheme-only header is removed when we have no token", "", []string{"Bearer"}, nil},
		{"non-blank foreign header is kept when we have no token", "", []string{"Bearer foreign"}, []string{"Bearer foreign"}},
		{"no header stays absent", "", nil, nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			var seen []string
			base := &recordingTransport{respond: func(req *http.Request) (*http.Response, error) {
				seen = req.Header.Values("Authorization")
				return releasesOK(req)
			}}
			client := &http.Client{Transport: &githubAuthTransport{base: base, resolve: func(context.Context) (string, string) { return testCase.token, "GH_TOKEN" }}}
			req, err := http.NewRequest(http.MethodGet, "https://api.github.com/x", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header["Authorization"] = testCase.header
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if strings.Join(seen, "|") != strings.Join(testCase.want, "|") {
				t.Fatalf("Authorization = %q, want %q", seen, testCase.want)
			}
		})
	}
}

func TestWithGitHubAuthKeepsExistingClientUntouched(t *testing.T) {
	t.Parallel()
	github := &recordingTransport{respond: releasesOK}
	original := &http.Client{Transport: github, Timeout: time.Minute}
	cfg := Config("0.1.0")
	cfg.HTTPClient = original

	authed := WithGitHubAuth(cfg, GitHubTokenResolver{Getenv: envOf(map[string]string{"GH_TOKEN": testToken}), Runner: runnertest.New(t)})

	if original.Transport != http.RoundTripper(github) {
		t.Fatal("WithGitHubAuth replaced the caller's own client transport")
	}
	if authed.HTTPClient == original || authed.HTTPClient.Timeout != time.Minute {
		t.Fatalf("WithGitHubAuth did not copy the existing client: %+v", authed.HTTPClient)
	}
}

func TestWithGitHubAuthFallsBackToDefaultTransport(t *testing.T) {
	t.Parallel()
	cfg := WithGitHubAuth(Config("0.1.0"), GitHubTokenResolver{Getenv: envOf(nil), Runner: runnertest.New(t)})
	transport, ok := cfg.HTTPClient.Transport.(*githubAuthTransport)
	if !ok || transport.base != nil {
		t.Fatalf("HTTPClient.Transport = %#v, want an auth transport over the default transport", cfg.HTTPClient.Transport)
	}
	// http.DefaultTransport refuses an unsupported scheme before any
	// connection, so this proves the nil base resolves to it without network.
	req, _ := http.NewRequest(http.MethodGet, "unsupported://github.com/x", nil)
	if _, err := transport.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "unsupported protocol scheme") {
		t.Fatalf("RoundTrip over the default transport = %v, want its unsupported-scheme refusal", err)
	}
}

func TestRateLimitErrorSaysWhetherLookupWasAuthenticated(t *testing.T) {
	t.Parallel()
	// Every deadline is relative to the test's clock so no fixture expires.
	now := time.Now().Truncate(time.Second)
	resetAt := now.Add(48 * time.Hour)
	resetHdr := strconv.FormatInt(resetAt.Unix(), 10)
	resetText := resetAt.UTC().Format(time.RFC3339)
	soonHdr := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	dateAt := now.Add(72 * time.Hour)
	dateHdr := dateAt.UTC().Format(http.TimeFormat)
	dateText := dateAt.UTC().Format(time.RFC3339)
	cases := []struct {
		name     string
		env      map[string]string
		header   http.Header
		status   int
		body     string
		want     []string
		unwanted []string
	}{
		{
			name:   "unauthenticated primary limit",
			header: http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{resetHdr}},
			status: http.StatusForbidden,
			want:   []string{"unauthenticated request", "resets at " + resetText, "GH_TOKEN or GITHUB_TOKEN", "gh auth login"},
		},
		{
			name:     "authenticated secondary limit",
			env:      map[string]string{"GITHUB_TOKEN": testToken},
			header:   http.Header{"Retry-After": []string{"60"}},
			status:   http.StatusTooManyRequests,
			want:     []string{"authenticated request (token from GITHUB_TOKEN)", "(wait 60 seconds)"},
			unwanted: []string{"unauthenticated", "resets at", "gh auth login", testToken},
		},
		{
			name:     "no quota left but Retry-After later than the reset honours Retry-After",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{"1"}, "Retry-After": []string{"90"}},
			status:   http.StatusForbidden,
			want:     []string{"(wait 90 seconds)"},
			unwanted: []string{"resets at"},
		},
		{
			name:     "no quota left and a reset later than Retry-After reports the reset",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{soonHdr}, "Retry-After": []string{"30"}},
			status:   http.StatusForbidden,
			want:     []string{"authenticated request (token from GH_TOKEN) (resets at"},
			unwanted: []string{"wait 30 seconds"},
		},
		{
			name:     "no quota left with an HTTP-date Retry-After after the reset reports the date",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{resetHdr}, "Retry-After": []string{dateHdr}},
			status:   http.StatusForbidden,
			want:     []string{"(retry after " + dateText + ")"},
			unwanted: []string{"resets at"},
		},
		{
			name:   "no quota left with an unparseable Retry-After reports the reset",
			header: http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{resetHdr}, "Retry-After": []string{"soon"}},
			status: http.StatusForbidden,
			want:   []string{"resets at " + resetText},
		},
		{
			name:     "a long Retry-After is reported as given, not truncated",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{soonHdr}, "Retry-After": []string{"172800"}},
			status:   http.StatusForbidden,
			want:     []string{"(wait 172800 seconds)"},
			unwanted: []string{"resets at"},
		},
		{
			name:     "a Retry-After too large for a duration is unparseable and falls back to the reset",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{soonHdr}, "Retry-After": []string{"9223372037"}},
			status:   http.StatusForbidden,
			want:     []string{"(resets at "},
			unwanted: []string{"9223372037", "wait "},
		},
		{
			name:   "unauthenticated zero quota with the reset winning over Retry-After still says how to authenticate",
			header: http.Header{"X-Ratelimit-Remaining": []string{"0"}, "X-Ratelimit-Reset": []string{resetHdr}, "Retry-After": []string{"30"}},
			status: http.StatusForbidden,
			want:   []string{"unauthenticated request (resets at " + resetText + ")", "gh auth login"},
		},
		{
			name:   "unauthenticated secondary limit says how to authenticate",
			header: http.Header{"Retry-After": []string{"30"}},
			status: http.StatusForbidden,
			want:   []string{"unauthenticated request (wait 30 seconds)", "gh auth login"},
		},
		{
			name:     "primary limit without a reset header prints no time",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"X-Ratelimit-Remaining": []string{"0"}},
			status:   http.StatusForbidden,
			want:     []string{"authenticated request (token from GH_TOKEN)"},
			unwanted: []string{"resets at", "wait 0", "one minute"},
		},
		{
			name:     "secondary limit with Retry-After seconds never prints the primary reset",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"Retry-After": []string{"90"}, "X-Ratelimit-Remaining": []string{"4999"}, "X-Ratelimit-Reset": []string{resetHdr}},
			status:   http.StatusForbidden,
			want:     []string{"(wait 90 seconds)"},
			unwanted: []string{"resets at", resetText},
		},
		{
			name:     "secondary limit with Retry-After HTTP date",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"Retry-After": []string{dateHdr}, "X-Ratelimit-Reset": []string{resetHdr}},
			status:   http.StatusTooManyRequests,
			want:     []string{"(retry after " + dateText + ")"},
			unwanted: []string{"resets at"},
		},
		{
			name:     "secondary limit without Retry-After says to wait a minute",
			env:      map[string]string{"GH_TOKEN": testToken},
			header:   http.Header{"X-Ratelimit-Reset": []string{resetHdr}, "X-Ratelimit-Remaining": []string{"7"}},
			status:   http.StatusForbidden,
			body:     `{"message":"secondary rate limit"}`,
			want:     []string{"(wait at least one minute)"},
			unwanted: []string{"resets at"},
		},
		{
			name:   "unauthenticated secondary limit named only in the body",
			status: http.StatusForbidden,
			body:   `{"message":"You have exceeded a Secondary Rate Limit. Please wait."}`,
			want:   []string{"unauthenticated request", "gh auth login"},
		},
		{
			name:     "authenticated 429 with no rate-limit headers, named in the body",
			env:      map[string]string{"GH_TOKEN": testToken},
			status:   http.StatusTooManyRequests,
			body:     `{"message":"secondary rate limit"}`,
			want:     []string{"authenticated request (token from GH_TOKEN)"},
			unwanted: []string{testToken},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			gh := runnertest.New(t)
			if testCase.env == nil {
				gh.ExpectArgv(ghAuthTokenArgv, runner.Result{ExitCode: 1}, nil)
			}
			github := &recordingTransport{respond: func(*http.Request) (*http.Response, error) {
				body := testCase.body
				if body == "" {
					body = `{"message":"API rate limit exceeded"}`
				}
				return textResponse(testCase.status, testCase.header, body), nil
			}}
			cfg := authConfig(github, GitHubTokenResolver{Getenv: envOf(testCase.env), Runner: gh})

			_, err := cfg.LatestRelease(context.Background())
			var rateLimit *RateLimitError
			if !errors.As(err, &rateLimit) || selfupdate.KindOf(err) != selfupdate.KindReleaseLookup {
				t.Fatalf("LatestRelease() error = %v, want a release-lookup *RateLimitError", err)
			}
			if strings.Contains(err.Error(), "higher limit") {
				t.Errorf("error %q offers a higher-limit token", err)
			}
			for _, want := range testCase.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			for _, unwanted := range testCase.unwanted {
				if strings.Contains(err.Error(), unwanted) {
					t.Errorf("error %q contains %q", err, unwanted)
				}
			}
		})
	}
}

func TestNonRateLimitFailuresPassThroughWithoutToken(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		respond func(*http.Request) (*http.Response, error)
		want    string
	}{
		{"forbidden without rate-limit headers", func(*http.Request) (*http.Response, error) {
			return textResponse(http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": []string{"12"}}, "Resource not accessible"), nil
		}, "status 403: Resource not accessible"},
		{"secondary-limit wording beyond the 4 KiB probe", func(*http.Request) (*http.Response, error) {
			return textResponse(http.StatusForbidden, nil, strings.Repeat("x", rateLimitBodyProbe)+" secondary rate limit"), nil
		}, "status 403"},
		{"server error", func(*http.Request) (*http.Response, error) {
			return textResponse(http.StatusBadGateway, nil, "bad gateway"), nil
		}, "status 502"},
		{"transport failure", func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}, "connection refused"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			github := &recordingTransport{respond: testCase.respond}
			cfg := authConfig(github, GitHubTokenResolver{Getenv: envOf(map[string]string{"GH_TOKEN": testToken}), Runner: runnertest.New(t)})

			_, err := cfg.LatestRelease(context.Background())
			var rateLimit *RateLimitError
			if err == nil || errors.As(err, &rateLimit) || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("LatestRelease() error = %v, want a plain failure containing %q", err, testCase.want)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Fatalf("error leaks the token: %v", err)
			}
		})
	}
}
