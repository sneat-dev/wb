package fleet

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// SpecsContext is the read-only projection of a repository's optional
// SpecsCore metadata (specscore.yaml project grouping per ARG-09/HQ-6,
// spec/efforts per Effort 003a/E15/E18/E24, and spec/decisions per E19).
//
// When a repository carries no SpecsCore files, DiscoverSpecsContext returns
// SpecsContext{Present: false} with zero errors so standalone WB and Local
// Cockpit remain fully functional without SpecsCore (I3).
type SpecsContext struct {
	Present   bool            `json:"present"`
	Project   *SpecsProject   `json:"project,omitempty"`
	Efforts   []SpecsEffort   `json:"efforts,omitempty"`
	Decisions []SpecsDecision `json:"decisions,omitempty"`
}

// SpecsProject mirrors the logical project grouping declared in specscore.yaml.
type SpecsProject struct {
	ID           string             `json:"id,omitempty"`
	Name         string             `json:"name,omitempty"`
	Projects     []string           `json:"projects,omitempty"`
	Repositories []SpecsProjectRepo `json:"repositories,omitempty"`
}

// SpecsProjectRepo is one repository role declared under specscore.yaml project.repositories.
type SpecsProjectRepo struct {
	Repo string `json:"repo" yaml:"repo"`
	Role string `json:"role,omitempty" yaml:"role,omitempty"`
}

// SpecsEffort is a read-only summary of a SpecsCore Effort with separated state
// dimensions (E18) and explicit completion suggestion (E15, E24).
type SpecsEffort struct {
	Slug                string   `json:"slug"`
	Title               string   `json:"title"`
	Type                string   `json:"type,omitempty"`
	Lifecycle           string   `json:"lifecycle"`
	Execution           string   `json:"execution,omitempty"`
	Readiness           string   `json:"readiness,omitempty"`
	Attention           string   `json:"attention,omitempty"`
	Epic                string   `json:"epic,omitempty"`
	Parent              string   `json:"parent,omitempty"`
	DependsOn           []string `json:"depends_on,omitempty"`
	Projects            []string `json:"projects,omitempty"`
	Stage               string   `json:"stage,omitempty"`
	ChildTotal          int      `json:"child_total"`
	ChildCompleted      int      `json:"child_completed"`
	ActiveBlockers      []string `json:"active_blockers,omitempty"`
	CompletionSuggested bool     `json:"completion_suggested"`
}

// SpecsDecision is a read-only summary of a first-class SpecsCore Decision (E19).
type SpecsDecision struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status,omitempty"`
	Date   string `json:"date,omitempty"`
	Owner  string `json:"owner,omitempty"`
}

type rawSpecscoreConfig struct {
	Project struct {
		ID           string             `yaml:"id"`
		Name         string             `yaml:"name"`
		Projects     []string           `yaml:"projects"`
		Repositories []SpecsProjectRepo `yaml:"repositories"`
	} `yaml:"project"`
	Projects []string `yaml:"projects"`
}

// serveSpecsContext answers the read-only SpecsCore project, efforts, and
// decisions projection for a known discovered repository id (Effort 003b).
// Repositories without SpecsCore files return {present: false} (I3).
func (s *Snapshotter) serveSpecsContext(writer http.ResponseWriter, request *http.Request) {
	repo, _, found := s.readmeTarget(request.URL.Query().Get(readmeQuery))
	if !found {
		writeError(writer, http.StatusNotFound, "unknown_repository")
		return
	}
	ctx := DiscoverSpecsContext(repo.Path)
	body, _ := json.Marshal(ctx)
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(append(body, '\n'))
}

// DiscoverSpecsContext reads optional SpecsCore project, effort, and decision
// files from repoRoot without modifying anything on disk.
func DiscoverSpecsContext(repoRoot string) SpecsContext {
	ctx := SpecsContext{}
	if proj, ok := readSpecsProject(filepath.Join(repoRoot, "specscore.yaml")); ok {
		ctx.Present = true
		ctx.Project = proj
	}
	specDir := filepath.Join(repoRoot, "spec")
	if efforts := readSpecsEfforts(filepath.Join(specDir, "efforts")); len(efforts) > 0 {
		ctx.Present = true
		ctx.Efforts = efforts
	}
	if decisions := readSpecsDecisions(filepath.Join(specDir, "decisions")); len(decisions) > 0 {
		ctx.Present = true
		ctx.Decisions = decisions
	}
	return ctx
}

func readSpecsProject(path string) (*SpecsProject, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var cfg rawSpecscoreConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return &SpecsProject{}, true
	}
	proj := &SpecsProject{
		ID:           strings.TrimSpace(cfg.Project.ID),
		Name:         strings.TrimSpace(cfg.Project.Name),
		Repositories: cfg.Project.Repositories,
	}
	if len(cfg.Project.Projects) > 0 {
		proj.Projects = cfg.Project.Projects
	} else if len(cfg.Projects) > 0 {
		proj.Projects = cfg.Projects
	}
	return proj, true
}

func readSpecsEfforts(dir string) []SpecsEffort {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []SpecsEffort
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name(), "README.md"))
		if err != nil {
			continue
		}
		out = append(out, parseSpecsEffort(entry.Name(), string(raw)))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })

	bySlug := make(map[string]SpecsEffort, len(out))
	for _, ef := range out {
		bySlug[ef.Slug] = ef
	}
	for i := range out {
		for _, child := range out {
			if child.Parent == out[i].Slug {
				out[i].ChildTotal++
				if child.Lifecycle == "Completed" {
					out[i].ChildCompleted++
				}
			}
		}
		for _, dep := range out[i].DependsOn {
			if d, ok := bySlug[dep]; ok && d.Lifecycle != "Completed" {
				out[i].ActiveBlockers = append(out[i].ActiveBlockers, dep)
			}
		}
		sort.Strings(out[i].ActiveBlockers)
		if out[i].ChildTotal > 0 && out[i].ChildCompleted == out[i].ChildTotal &&
			len(out[i].ActiveBlockers) == 0 && out[i].Lifecycle != "Completed" && out[i].Lifecycle != "Cancelled" {
			out[i].CompletionSuggested = true
		}
	}
	return out
}

func parseSpecsEffort(slug, content string) SpecsEffort {
	ef := SpecsEffort{Slug: slug}
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if ef.Title == "" && strings.HasPrefix(trimmed, "# ") {
			title := strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			if _, rest, ok := strings.Cut(title, ":"); ok {
				ef.Title = strings.TrimSpace(rest)
			} else {
				ef.Title = title
			}
			continue
		}
		key, val, ok := parseBoldField(trimmed)
		if !ok {
			continue
		}
		switch key {
		case "Type":
			ef.Type = val
		case "Lifecycle":
			ef.Lifecycle = val
		case "Execution":
			ef.Execution = val
		case "Readiness":
			ef.Readiness = val
		case "Attention":
			ef.Attention = val
		case "Epic":
			ef.Epic = val
		case "Parent":
			ef.Parent = val
		case "Depends on":
			ef.DependsOn = splitSpecsCSV(val)
		case "Projects":
			ef.Projects = splitSpecsCSV(val)
		case "Stage":
			ef.Stage = val
		}
	}
	return ef
}

func readSpecsDecisions(dir string) []SpecsDecision {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []SpecsDecision
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || name == "README.md" || !strings.HasSuffix(name, ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		id := strings.TrimSuffix(name, ".md")
		dec := SpecsDecision{ID: id}
		for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if dec.Title == "" && strings.HasPrefix(trimmed, "# ") {
				title := strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
				if _, rest, ok := strings.Cut(title, ":"); ok {
					dec.Title = strings.TrimSpace(rest)
				} else {
					dec.Title = title
				}
				continue
			}
			key, val, ok := parseBoldField(trimmed)
			if !ok {
				continue
			}
			switch key {
			case "Status":
				dec.Status = val
			case "Date":
				dec.Date = val
			case "Owner":
				dec.Owner = val
			}
		}
		out = append(out, dec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func parseBoldField(line string) (string, string, bool) {
	if !strings.HasPrefix(line, "**") {
		return "", "", false
	}
	idx := strings.Index(line, ":**")
	if idx <= 2 {
		return "", "", false
	}
	val := strings.TrimSpace(line[idx+3:])
	if val == "—" || val == "-" {
		val = ""
	}
	return strings.TrimSpace(line[2:idx]), val, true
}

func splitSpecsCSV(val string) []string {
	if val == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(val, ",") {
		p := strings.TrimSpace(part)
		if p != "" && p != "—" && p != "-" {
			out = append(out, p)
		}
	}
	return out
}
