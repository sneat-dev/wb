package main

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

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
}

func (r *releaseLookupRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host == "api.github.com" {
		r.mu.Lock()
		r.auth = append(r.auth, req.Header.Get("Authorization"))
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
