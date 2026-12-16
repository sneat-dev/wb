package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/wbupdate"
	"github.com/spf13/cobra"
)

const hostConfigTestToken = "test-token-not-real"

// releaseLookupRecorder is an in-process GitHub that records the
// Authorization header of every api.github.com request.
type releaseLookupRecorder struct {
	mu   sync.Mutex
	auth []string
	// seen records api.github.com requests that carried an Authorization header.
	seen []string
}

func (r *releaseLookupRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "api.github.com" {
		r.mu.Lock()
		r.auth = append(r.auth, req.Header.Get("Authorization"))
		r.seen = append(r.seen, req.Header.Values("Authorization")...)
		r.mu.Unlock()
	}
	body := `[{"tag_name":"v0.0.1","prerelease":false,"draft":false}]`
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

// Not parallel: swaps the package-level host config seams.
func TestHostConfigAuthenticatesReleaseLookupForSelfUpdateAndUpgrade(t *testing.T) {
	cases := []struct {
		name string
		args []string
		cmd  func() *cobra.Command
	}{
		{"self-update", []string{"--check"}, newSelfUpdateCmd},
		{"upgrade wb", []string{"wb", "--check"}, newUpgradeCmd},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := &releaseLookupRecorder{}
			oldTransport, oldResolver := hostBaseTransport, hostTokenResolver
			t.Cleanup(func() { hostBaseTransport, hostTokenResolver = oldTransport, oldResolver })
			hostBaseTransport = recorder
			hostTokenResolver = func() wbupdate.GitHubTokenResolver {
				return wbupdate.GitHubTokenResolver{
					Getenv: func(name string) string {
						if name == wbupdate.TokenSourceGHToken {
							return hostConfigTestToken
						}
						return ""
					},
					Runner: runnertest.New(t),
				}
			}

			command := testCase.cmd()
			var out bytes.Buffer
			command.SetOut(&out)
			command.SetErr(&out)
			command.SetArgs(testCase.args)
			_ = command.Execute() // the exit outcome is irrelevant; the lookup request is what is asserted

			recorder.mu.Lock()
			defer recorder.mu.Unlock()
			if len(recorder.auth) == 0 {
				t.Fatalf("no api.github.com release lookup was made; output:\n%s", out.String())
			}
			for _, got := range recorder.auth {
				if got != "Bearer "+hostConfigTestToken {
					t.Errorf("api.github.com Authorization = %q, want the bearer token", got)
				}
			}
		})
	}
}

// With a whitespace-only GH_TOKEN and no other credential, the library's own
// upgrade wrapper sets an empty "Bearer " header; no request may carry it.
// Not parallel: it sets GH_TOKEN and swaps the host config seams.
func TestHostConfigSendsNoAuthorizationHeaderForBlankToken(t *testing.T) {
	cases := []struct {
		name string
		args []string
		cmd  func() *cobra.Command
	}{
		{"self-update", []string{"--check"}, newSelfUpdateCmd},
		{"upgrade wb", []string{"wb", "--check"}, newUpgradeCmd},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Setenv("GH_TOKEN", "  ")
			t.Setenv("GITHUB_TOKEN", "")
			recorder := &releaseLookupRecorder{}
			oldTransport, oldResolver := hostBaseTransport, hostTokenResolver
			t.Cleanup(func() { hostBaseTransport, hostTokenResolver = oldTransport, oldResolver })
			hostBaseTransport = recorder
			hostTokenResolver = func() wbupdate.GitHubTokenResolver {
				gh := runnertest.New(t)
				gh.ExpectArgv([]string{"gh", "auth", "token", "--hostname", "github.com"}, runner.Result{ExitCode: 1}, nil)
				return wbupdate.GitHubTokenResolver{Getenv: os.Getenv, Runner: gh}
			}

			command := testCase.cmd()
			var out bytes.Buffer
			command.SetOut(&out)
			command.SetErr(&out)
			command.SetArgs(testCase.args)
			_ = command.Execute()

			recorder.mu.Lock()
			defer recorder.mu.Unlock()
			if len(recorder.auth) == 0 {
				t.Fatalf("no api.github.com release lookup was made; output:\n%s", out.String())
			}
			if len(recorder.seen) != 0 {
				t.Errorf("api.github.com requests carried Authorization %q, want none", recorder.seen)
			}
		})
	}
}
