// Package tui holds the bubbletea models for `wb sync`'s progress display.
package tui

import (
	"fmt"
	"sort"
	"strings"

	"charm.land/bubbles/v2/progress"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sneat-dev/wb/internal/fleetsync"
)

var (
	headerStyle = lipgloss.NewStyle().Bold(true)
	dimStyle    = lipgloss.NewStyle().Faint(true)
)

// DiscoveryStage updates the status line shown while `wb sync` discovers
// repositories before the sync worker pool begins.
type DiscoveryStage struct{ Stage string }

// SyncPlan transitions a discovering ProgressModel into the per-org sync
// progress display once repository discovery finishes.
type SyncPlan struct{ OrgTotal map[string]int }

// RepoStarted signals a worker began processing org/name.
type RepoStarted struct{ Org, Name string }

// RepoDone signals a worker finished processing a repo.
type RepoDone struct{ Result fleetsync.Result }

// SyncDone signals every repo has been processed; the program should quit.
type SyncDone struct{}

type inFlight struct{ org, name string }

// ProgressModel renders an overall bar, one bar per org, and a bounded live
// tail of in-flight repos while a sync runs. When started via
// NewDiscoveringModel it renders an immediate discovery status view until
// SyncPlan arrives.
type ProgressModel struct {
	overall     progress.Model
	orgBars     map[string]progress.Model
	orgOrder    []string
	orgTotal    map[string]int
	orgDone     map[string]int
	total, done int
	updated     int
	inFlight    []inFlight
	maxInFlight int
	Results     []fleetsync.Result
	discovering bool
	stage       string
	quitting    bool
}

func initOrgBars(orgTotal map[string]int) ([]string, map[string]progress.Model, int) {
	orgs := make([]string, 0, len(orgTotal))
	total := 0
	for org, n := range orgTotal {
		orgs = append(orgs, org)
		total += n
	}
	sort.Strings(orgs)
	bars := make(map[string]progress.Model, len(orgs))
	for _, org := range orgs {
		bars[org] = progress.New(progress.WithDefaultBlend())
	}
	return orgs, bars, total
}

// NewDiscoveringModel builds a ProgressModel that opens the alternate screen
// immediately with a live discovery status until SyncPlan arrives.
func NewDiscoveringModel(stage string, maxInFlight int) ProgressModel {
	return ProgressModel{
		overall:     progress.New(progress.WithDefaultBlend()),
		orgBars:     map[string]progress.Model{},
		orgTotal:    map[string]int{},
		orgDone:     map[string]int{},
		maxInFlight: maxInFlight,
		discovering: true,
		stage:       stage,
	}
}

// NewProgressModel builds a ProgressModel for the given per-org repo counts
// (orgTotal) and the worker count (maxInFlight, the live-tail row limit).
func NewProgressModel(orgTotal map[string]int, maxInFlight int) ProgressModel {
	orgs, bars, total := initOrgBars(orgTotal)
	return ProgressModel{
		overall:     progress.New(progress.WithDefaultBlend()),
		orgBars:     bars,
		orgOrder:    orgs,
		orgTotal:    orgTotal,
		orgDone:     map[string]int{},
		total:       total,
		maxInFlight: maxInFlight,
	}
}

func (m ProgressModel) Init() tea.Cmd { return nil }

func (m ProgressModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case DiscoveryStage:
		m.stage = msg.Stage
		return m, nil
	case SyncPlan:
		orgs, bars, total := initOrgBars(msg.OrgTotal)
		m.discovering = false
		m.orgOrder = orgs
		m.orgBars = bars
		m.orgTotal = msg.OrgTotal
		m.orgDone = map[string]int{}
		m.total = total
		return m, nil
	case RepoStarted:
		m.inFlight = append(m.inFlight, inFlight{msg.Org, msg.Name})
		return m, nil
	case RepoDone:
		m.done++
		org := msg.Result.Repo.Org
		m.orgDone[org]++
		if msg.Result.Updated {
			m.updated++
		}
		m.Results = append(m.Results, msg.Result)
		for i, f := range m.inFlight {
			if f.org == org && f.name == msg.Result.Repo.Name {
				m.inFlight = append(m.inFlight[:i], m.inFlight[i+1:]...)
				break
			}
		}
		return m, nil
	case SyncDone:
		m.quitting = true
		return m, tea.Quit
	case tea.KeyMsg:
		if msg.String() == "ctrl+c" {
			m.quitting = true
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m ProgressModel) View() tea.View {
	if m.quitting {
		return tea.NewView("")
	}
	if m.discovering {
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n\n", headerStyle.Render("wb sync"))
		b.WriteString("Discovering repositories…\n")
		if m.stage != "" {
			fmt.Fprintf(&b, "%s\n", dimStyle.Render("  … "+m.stage))
		}
		view := tea.NewView(b.String())
		view.AltScreen = true
		return view
	}
	var b strings.Builder
	pct := 0.0
	if m.total > 0 {
		pct = float64(m.done) / float64(m.total)
	}
	fmt.Fprintf(&b, "%s %s %d/%d · updated from remote %d\n\n", headerStyle.Render("Overall"), m.overall.ViewAs(pct), m.done, m.total, m.updated)
	for _, org := range m.orgOrder {
		p := 0.0
		if m.orgTotal[org] > 0 {
			p = float64(m.orgDone[org]) / float64(m.orgTotal[org])
		}
		bar := m.orgBars[org]
		fmt.Fprintf(&b, "%-20s %s %d/%d\n", org, bar.ViewAs(p), m.orgDone[org], m.orgTotal[org])
	}
	b.WriteString("\n")
	shown := m.inFlight
	if len(shown) > m.maxInFlight {
		shown = shown[len(shown)-m.maxInFlight:]
	}
	for _, f := range shown {
		fmt.Fprintf(&b, "%s\n", dimStyle.Render("  … "+f.org+"/"+f.name))
	}
	view := tea.NewView(b.String())
	view.AltScreen = true
	return view
}
