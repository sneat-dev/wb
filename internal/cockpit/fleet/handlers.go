package fleet

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sneat-dev/wb/internal/cockpit"
)

// Routes the read model serves under cockpit.APIPrefix. The README route has
// no path parameter, because Cockpit's owner routes are exact paths: the
// repository's stable id travels in the "repository" query parameter.
const (
	FleetRoute           = "fleet"
	BranchesRoute        = "branches"
	ReadmePath           = cockpit.APIPrefix + "readme"
	SpecsContextPath     = cockpit.APIPrefix + "specs-context"
	RepoInsightsPath     = cockpit.APIPrefix + "repo-insights"
	DiscoveredAgentsPath = cockpit.APIPrefix + "discovered-agents"
	readmeQuery          = "repository"
)

// Register adds the fleet, branches and machine-metrics metadata routes and the owner-only README route to
// server, and gives it the machines' SSH routes for an owner's session response. Call it before the server's mounts are taken.
func Register(server *cockpit.Server, snapshotter *Snapshotter) {
	server.HandleMetadata(FleetRoute, cockpit.CapabilityFleetRead, func(writer http.ResponseWriter, request *http.Request, principal cockpit.Principal) {
		snapshotter.serveFleet(writer, request, demandOf(server, request, principal))
	})
	server.HandleMetadata(BranchesRoute, cockpit.CapabilityBranchRead, snapshotter.serveBranches)
	server.HandleMetadata(MetricsRoute, cockpit.CapabilityMachineRead, func(writer http.ResponseWriter, request *http.Request, principal cockpit.Principal) {
		snapshotter.serveMetrics(writer, request, demandOf(server, request, principal))
	})
	server.SetMachineRoutes(snapshotter.MachineRoutes)
	server.HandleOwner(http.MethodGet, ReadmePath, cockpit.CapabilityRepoContentRead, snapshotter.serveReadme)
	server.HandleOwner(http.MethodGet, SpecsContextPath, cockpit.CapabilityRepoContentRead, snapshotter.serveSpecsContext)
	server.HandleOwner(http.MethodGet, RepoInsightsPath, cockpit.CapabilityRepoContentRead, snapshotter.serveRepoInsights)
	server.HandleOwner(http.MethodGet, DiscoveredAgentsPath, cockpit.CapabilityRepoContentRead, snapshotter.serveDiscoveredAgents)
}

// serveFleet answers the fleet read model from the last snapshot's prepared
// bytes: gzip or identity with each encoding's strong ETag and If-None-Match
// support. It reads memory only: no collector runs on a request and no
// compressor either. A read by a reader on this machine (not by the export verb,
// and not by the hosted page) is recorded as demand for the other machines'
// entries; nothing is fetched on the request.
//
// With the "scope" query parameter it answers this machine's part alone (see
// ScopeOwn and ScopeMachine), prepared once for each published document, with
// what it left out in ExportDropsHeader. That is how the export verb reads a
// machine whose document also shows many other machines: such a read is never
// demand for them.
func (s *Snapshotter) serveFleet(writer http.ResponseWriter, request *http.Request, from demand) {
	// When the document was last found current: on a 304 too, since a document
	// that did not change keeps its ETag.
	if checked := s.CheckedAt(); !checked.IsZero() {
		writer.Header().Set(cockpit.CheckedAtHeader, checked.UTC().Format(time.RFC3339))
	}
	scope := request.URL.Query().Get(scopeQuery)
	if scope == ScopeThroughput {
		// Like the scopes below it is this machine's own part, so it is never
		// demand for the other machines. The document types cannot fail to marshal.
		body, _ := json.Marshal(struct {
			Throughput *Throughput `json:"throughput,omitempty"`
		}{s.LocalThroughput()})
		cockpit.ServePayload(writer, request, cockpit.NewPayload(append(body, '\n'), s.compress))
		return
	}
	if scope != ScopeOwn && scope != ScopeMachine {
		s.fleetRead(from)
		cockpit.ServePayload(writer, request, s.Payload())
		return
	}
	own := s.ownFleetNow()
	writer.Header().Set(ExportDropsHeader, own.drops.Header())
	cockpit.ServePayload(writer, request, s.scopedPayload(own, scope))
}

// serveBranches answers the branches of the repository named by the
// "repository" query parameter, from the last scan (never from Git). An id
// this daemon does not know is a 404 with no data.
func (s *Snapshotter) serveBranches(writer http.ResponseWriter, request *http.Request, _ cockpit.Principal) {
	payload, found := s.Branches(request.URL.Query().Get(readmeQuery))
	if !found {
		writeError(writer, http.StatusNotFound, "unknown_repository")
		return
	}
	cockpit.ServePayload(writer, request, payload)
}

// serveReadme answers the README of the repository named by id, read from Git's
// object store, never from the working tree and never by a path from the
// request.
func (s *Snapshotter) serveReadme(writer http.ResponseWriter, request *http.Request) {
	data, status, code := s.readme(request.Context(), request.URL.Query().Get(readmeQuery))
	if status != 0 {
		writeError(writer, status, code)
		return
	}
	header := writer.Header()
	header.Set("Content-Type", "text/markdown; charset=utf-8")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, _ = writer.Write(data)
}

// writeError writes status with a JSON {"error": code} body.
func writeError(writer http.ResponseWriter, status int, code string) {
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]string{"error": code})
}
