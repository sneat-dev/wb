package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubPeerBearerResolver struct {
	machine Machine
}

func (s stubPeerBearerResolver) ResolveMachineBearer(_ *http.Request) (Machine, error) {
	return s.machine, nil
}

func TestAuthorizedForCoverage_RejectsPeerScopedTokenAndDaemonFailClosed(t *testing.T) {
	t.Run("peer-scoped machine token denied on coverage and metrics reads", func(t *testing.T) {
		handler := NewHandler(HandlerOptions{
			MachineBearer: stubPeerBearerResolver{
				machine: Machine{
					ID:         "peer-1",
					IdentityID: "owner-1",
					Scopes:     []MachineScope{ScopePeerSession},
				},
			},
		})
		for _, path := range []string{CoveragePath, MetricsPath} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer peer-token")
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s with peer token: got %d, want 401", path, rr.Code)
			}
		}
	})

	t.Run("daemon-hosted hub fails closed when auth resolvers are nil", func(t *testing.T) {
		handler := NewHandler(HandlerOptions{
			OperatorWrites: &OperatorWrites{OwnerIdentityID: "owner-1"},
		})
		req := httptest.NewRequest(http.MethodGet, CoveragePath, nil)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s with OperatorWrites and nil resolvers: got %d, want 401", CoveragePath, rr.Code)
		}
	})

	t.Run("openerOrigin uses AllowedOrigin when configured", func(t *testing.T) {
		h := apiHandler{options: HandlerOptions{AllowedOrigin: "https://cockpit.sneat.dev"}}
		if got := h.openerOrigin(); got != "https://cockpit.sneat.dev" {
			t.Fatalf("openerOrigin() = %q, want %q", got, "https://cockpit.sneat.dev")
		}
		rr := httptest.NewRecorder()
		writeInstallationOpenerPageForOrigin(rr, h.openerOrigin(), "st", "ch", false)
		if !strings.Contains(rr.Body.String(), `"https://cockpit.sneat.dev"`) {
			t.Fatalf("opener page missing configured AllowedOrigin: %s", rr.Body.String())
		}
	})
}

func TestAuthorizedForCoverage_FailsClosedWhenAuthResolversNil(t *testing.T) {
	t.Parallel()

	backend := newFirestoreMemoryBackend()
	coverageStore := NewRepositoryCoverageStore(backend)
	metricsStore := NewRepositoryMetricsStore(backend, coverageStore)
	handler := NewHandler(HandlerOptions{
		Coverage: coverageStore,
		Metrics:  metricsStore,
	})

	requests := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, CoveragePath, ""},
		{http.MethodGet, CoveragePath + "/sneat-dev/wb", ""},
		{http.MethodPost, CoveragePath, `{}`},
		{http.MethodGet, MetricsPath, ""},
		{http.MethodGet, MetricsPath + "/types", ""},
		{http.MethodGet, MetricsPath + "/sneat-dev/wb", ""},
		{http.MethodPost, MetricsPath, `{}`},
	}

	for _, tc := range requests {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with nil auth resolvers: got %d, want 401", tc.method, tc.path, rr.Code)
		}
	}
}
