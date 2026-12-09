package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/sneat-dev/wb/internal/discover"
	"github.com/sneat-dev/wb/internal/fleetsync"
)

func TestProgressModelTracksCounts(t *testing.T) {
	t.Parallel()
	m := NewProgressModel(map[string]int{"acme": 2, "beta": 1}, 4)

	updated, _ := m.Update(RepoStarted{Org: "acme", Name: "widgets"})
	m = updated.(ProgressModel)
	if len(m.inFlight) != 1 {
		t.Fatalf("inFlight = %d, want 1", len(m.inFlight))
	}

	res := fleetsync.Result{Repo: discover.Repo{Org: "acme", Name: "widgets"}, Status: fleetsync.Pulled, PullAttempted: true, PullSucceeded: true, Updated: true}
	updated, _ = m.Update(RepoDone{Result: res})
	m = updated.(ProgressModel)

	if m.done != 1 {
		t.Errorf("done = %d, want 1", m.done)
	}
	if m.orgDone["acme"] != 1 {
		t.Errorf("orgDone[acme] = %d, want 1", m.orgDone["acme"])
	}
	if len(m.inFlight) != 0 {
		t.Errorf("inFlight = %d, want 0 after RepoDone", len(m.inFlight))
	}
	if len(m.Results) != 1 || m.Results[0].Status != fleetsync.Pulled {
		t.Errorf("Results = %+v, want [Pulled]", m.Results)
	}
	if m.updated != 1 || !strings.Contains(m.View().Content, "updated from remote 1") {
		t.Errorf("updated = %d, view = %q", m.updated, m.View().Content)
	}
}

func TestProgressModelInFlightBounded(t *testing.T) {
	t.Parallel()
	m := NewProgressModel(map[string]int{"acme": 5}, 2)
	for i := 0; i < 5; i++ {
		updated, _ := m.Update(RepoStarted{Org: "acme", Name: fmt.Sprintf("repo%d", i)})
		m = updated.(ProgressModel)
	}
	view := m.View().Content
	if got := strings.Count(view, "…"); got != 2 {
		t.Errorf("live-tail rows in view = %d, want 2 (bounded by maxInFlight)", got)
	}
}

func TestProgressModelSyncDoneQuits(t *testing.T) {
	t.Parallel()
	m := NewProgressModel(nil, 4)
	updated, cmd := m.Update(SyncDone{})
	m = updated.(ProgressModel)
	if !m.quitting {
		t.Error("expected quitting=true after SyncDone")
	}
	if cmd == nil {
		t.Error("expected a non-nil tea.Cmd (tea.Quit) after SyncDone")
	}
}

func TestProgressModelUsesAlternateScreen(t *testing.T) {
	t.Parallel()
	model := NewProgressModel(map[string]int{"sneat-dev": 1}, 1)
	if !model.View().AltScreen {
		t.Fatal("sync progress view must use the alternate screen")
	}
}

func TestProgressModelCtrlCQuits(t *testing.T) {
	t.Parallel()
	m := NewProgressModel(nil, 4)
	updated, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = updated.(ProgressModel)
	if !m.quitting {
		t.Error("expected quitting=true after ctrl+c")
	}
	if cmd == nil {
		t.Error("expected a non-nil tea.Cmd (tea.Quit) after ctrl+c")
	}
}

func TestDiscoveringModelRendersStageAndTransitionsToSyncPlan(t *testing.T) {
	t.Parallel()
	m := NewDiscoveringModel("Starting sync…", 2)
	view := m.View()
	if !view.AltScreen {
		t.Fatal("discovering view must use the alternate screen")
	}
	if !strings.Contains(view.Content, "Discovering repositories") || !strings.Contains(view.Content, "Starting sync…") {
		t.Fatalf("initial discovering view = %q", view.Content)
	}

	updated, cmd := m.Update(DiscoveryStage{Stage: ""})
	if cmd != nil {
		t.Fatalf("DiscoveryStage produced unexpected cmd %v", cmd)
	}
	m = updated.(ProgressModel)
	if strings.Contains(m.View().Content, "Starting sync…") {
		t.Fatalf("cleared stage still rendered: %q", m.View().Content)
	}

	updated, _ = m.Update(DiscoveryStage{Stage: "Reconciling 3 repositories…"})
	m = updated.(ProgressModel)
	if !strings.Contains(m.View().Content, "Reconciling 3 repositories…") {
		t.Fatalf("updated stage missing from view: %q", m.View().Content)
	}

	updated, cmd = m.Update(SyncPlan{OrgTotal: map[string]int{"acme": 2, "beta": 1}})
	if cmd != nil {
		t.Fatalf("SyncPlan produced unexpected cmd %v", cmd)
	}
	m = updated.(ProgressModel)
	planView := m.View()
	if !planView.AltScreen || !strings.Contains(planView.Content, "Overall") || !strings.Contains(planView.Content, "0/3") || !strings.Contains(planView.Content, "acme") || !strings.Contains(planView.Content, "beta") {
		t.Fatalf("post-plan view = %q (altScreen=%t)", planView.Content, planView.AltScreen)
	}
}
