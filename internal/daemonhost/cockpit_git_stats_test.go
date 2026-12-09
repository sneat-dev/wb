package daemonhost

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/cockpit"
	"github.com/sneat-dev/wb/internal/gitwrite"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

func TestCockpitGitWorkflowStatsHandler(t *testing.T) {
	t.Parallel()
	now := func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) }

	t.Run("valid default and explicit windows", func(t *testing.T) {
		t.Parallel()
		events := []gitwrite.TelemetryEvent{
			{Timestamp: now().Add(-2 * time.Hour), EventType: gitwrite.EventTypeCommit, CommitSHA: "abc", Success: true},
			{Timestamp: now().Add(-1 * time.Hour), EventType: gitwrite.EventTypePush, CommitSHA: "abc", Repository: "acme/app", Branch: "feat", PRNumber: 7, CIOutcome: "passed", CIDurationMS: 5000, Success: true},
			{Timestamp: now().Add(-10 * time.Minute), EventType: gitwrite.EventTypeLand, CommitSHA: "abc", Repository: "acme/app", Branch: "feat", PRNumber: 7, Success: true},
		}
		handler := gitWorkflowStatsHandler("/tmp/projects", func(string) ([]gitwrite.TelemetryEvent, error) {
			return events, nil
		}, now)

		for _, query := range []string{"", "?days=7", "?days=30", "?days=90"} {
			req := httptest.NewRequest(http.MethodGet, gitWorkflowStatsPath+query, nil)
			rec := httptest.NewRecorder()
			handler(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("query %q: status=%d body=%s", query, rec.Code, rec.Body.String())
			}
			var decoded struct {
				gitwrite.WorkflowMetrics
				WindowDays int `json:"window_days"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if decoded.Commits != 1 || decoded.Pushes != 1 || decoded.LandedPRs != 1 || decoded.PushesPerLandedPR != 1 {
				t.Fatalf("unexpected stats payload: %+v", decoded)
			}
		}
	})

	t.Run("rejects invalid days", func(t *testing.T) {
		t.Parallel()
		handler := gitWorkflowStatsHandler("/tmp/projects", func(string) ([]gitwrite.TelemetryEvent, error) {
			return nil, nil
		}, now)
		for _, query := range []string{"?days=abc", "?days=14"} {
			req := httptest.NewRequest(http.MethodGet, gitWorkflowStatsPath+query, nil)
			rec := httptest.NewRecorder()
			handler(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("query %q: expected 400, got %d", query, rec.Code)
			}
		}
	})

	t.Run("returns 503 when telemetry store fails", func(t *testing.T) {
		t.Parallel()
		handler := gitWorkflowStatsHandler("/tmp/projects", func(string) ([]gitwrite.TelemetryEvent, error) {
			return nil, errors.New("disk read failed")
		}, now)
		req := httptest.NewRequest(http.MethodGet, gitWorkflowStatsPath, nil)
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d", rec.Code)
		}
	})

	t.Run("registers owner-only route on cockpit server and serves authenticated owner", func(t *testing.T) {
		t.Parallel()
		const address = "127.0.0.1:8766"
		root := t.TempDir()
		server := newCockpitServer(address, wbconfig.DefaultCockpitConfig())
		registerCockpitGitWorkflowStats(server, root)
		api := server.Mounts()[cockpit.APIPrefix]

		// Unauthenticated request is rejected.
		req := httptest.NewRequest(http.MethodGet, gitWorkflowStatsPath, nil)
		req.Host = address
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for unauthenticated owner route, got %d", rec.Code)
		}

		// Authenticated owner session succeeds.
		issued, err := server.MintLoginCode()
		if err != nil {
			t.Fatal(err)
		}
		loginReq := httptest.NewRequest(http.MethodGet, cockpit.LoginPath+"?code="+issued.Code, nil)
		loginReq.Host = address
		loginRec := httptest.NewRecorder()
		server.Mounts()[cockpit.PagePrefix].ServeHTTP(loginRec, loginReq)
		cookies := loginRec.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("expected login cookie, got %d", len(cookies))
		}
		authReq := httptest.NewRequest(http.MethodGet, gitWorkflowStatsPath+"?days=7", nil)
		authReq.Host = address
		authReq.AddCookie(cookies[0])
		authReq.Header.Set(cockpit.SessionKeyHeader, issued.Key)
		authRec := httptest.NewRecorder()
		api.ServeHTTP(authRec, authReq)
		if authRec.Code != http.StatusOK {
			t.Fatalf("expected 200 for owner session, got %d: %s", authRec.Code, authRec.Body.String())
		}
	})
}
