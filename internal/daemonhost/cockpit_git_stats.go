package daemonhost

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/sneat-dev/wb/internal/cockpit"
	"github.com/sneat-dev/wb/internal/gitwrite"
)

const gitWorkflowStatsPath = cockpit.APIPrefix + "git-workflow-stats"

type gitTelemetryReader func(projectsRoot string) ([]gitwrite.TelemetryEvent, error)

// registerCockpitGitWorkflowStats mounts the local owner-only endpoint that
// aggregates governed Git commit/push/CI/landing metrics for Cockpit.
func registerCockpitGitWorkflowStats(server *cockpit.Server, projectsRoot string) {
	server.HandleOwner(http.MethodGet, gitWorkflowStatsPath, "", gitWorkflowStatsHandler(projectsRoot, gitwrite.ReadTelemetryForProjectsRoot, time.Now))
}

func gitWorkflowStatsHandler(projectsRoot string, read gitTelemetryReader, now func() time.Time) cockpit.OwnerHandler {
	return func(writer http.ResponseWriter, request *http.Request) {
		days := 30
		if raw := request.URL.Query().Get("days"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || (parsed != 7 && parsed != 30 && parsed != 90) {
				writer.Header().Set("Cache-Control", "no-store")
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = writer.Write([]byte("{\"error\":\"invalid_days\"}\n"))
				return
			}
			days = parsed
		}
		events, err := read(projectsRoot)
		if err != nil {
			writer.Header().Set("Cache-Control", "no-store")
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(http.StatusServiceUnavailable)
			_, _ = writer.Write([]byte("{\"error\":\"git_workflow_stats_unavailable\"}\n"))
			return
		}
		since := now().UTC().AddDate(0, 0, -days)
		body, _ := json.Marshal(struct {
			gitwrite.WorkflowMetrics
			WindowDays int `json:"window_days"`
		}{gitwrite.SummarizeMetrics(events, since), days})
		writer.Header().Set("Content-Type", "application/json")
		cockpit.ServePrivatePayload(writer, request, cockpit.NewPayload(body, cockpit.Gzip))
	}
}
