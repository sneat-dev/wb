package fleet

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"

	"github.com/sneat-dev/wb/internal/agentdiscover"
)

// DiscoveredAgents performs bounded, opt-in local discovery of independently
// launched unregistered agent sessions correlated to the snapshotter's current
// WB worktrees (Effort 004b). When DiscoverLocalAgents is false, it returns
// {Enabled: false} immediately without touching the filesystem.
func (s *Snapshotter) DiscoveredAgents() agentdiscover.Result {
	if !s.discoverAgents {
		return agentdiscover.Result{Enabled: false}
	}
	homeDir := strings.TrimSpace(s.discoverHomeDir)
	if homeDir == "" {
		resolved, err := os.UserHomeDir()
		if err != nil {
			return agentdiscover.Result{Enabled: true}
		}
		homeDir = resolved
	}

	s.mu.RLock()
	var worktreeRefs []agentdiscover.WorktreeRef
	for _, state := range s.repos {
		slug := state.repo.Slug()
		identity := state.repo.Identity()
		for _, item := range state.recorded {
			branch := firstNonEmpty(item.linked.Branch, item.record.Branch)
			id := entryID(kindWorktree, s.machine, identity, item.record.Task, branch)
			worktreeRefs = append(worktreeRefs, agentdiscover.WorktreeRef{
				ID:         id,
				Repository: slug,
				Task:       item.record.Task,
				Path:       item.linked.Path,
			})
		}
	}
	registeredPIDs := make(map[int]bool, len(s.agents))
	for _, rec := range s.agents {
		if rec.pid > 0 {
			registeredPIDs[rec.pid] = true
		}
	}
	s.mu.RUnlock()

	return agentdiscover.Discover(agentdiscover.Options{
		Enabled:        true,
		HomeDir:        homeDir,
		Worktrees:      worktreeRefs,
		RegisteredPIDs: registeredPIDs,
		IsPIDAlive:     s.discoverPIDAlive,
	})
}

// serveDiscoveredAgents serves the owner-only opt-in discovered-agents
// projection. Every returned session is tagged `discovered (inferred)` and
// structurally omits prompts, transcripts, env secrets, and host paths.
func (s *Snapshotter) serveDiscoveredAgents(writer http.ResponseWriter, _ *http.Request) {
	result := s.DiscoveredAgents()
	body, _ := json.Marshal(result)
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(append(body, '\n'))
}
