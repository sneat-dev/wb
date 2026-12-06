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
// spec/efforts per Effort 003a/E15/E18/E24, spec/decisions per E19, and
// optional Rehearse verification evidence per Effort 007/IG-4).
//
// When a repository carries no SpecsCore files, DiscoverSpecsContext returns
// SpecsContext{Present: false} with zero errors so standalone WB and Local
// Cockpit remain fully functional without SpecsCore (I3).
type SpecsContext struct {
	Present   bool                   `json:"present"`
	Project   *SpecsProject          `json:"project,omitempty"`
	Efforts   []SpecsEffort          `json:"efforts,omitempty"`
	Decisions []SpecsDecision        `json:"decisions,omitempty"`
	Rehearse  *SpecsRehearseEvidence `json:"rehearse,omitempty"`
}

// SpecsRehearseEvidence is a read-only summary of a persisted Rehearse
// verification report with deterministic staleness evaluation (Effort 007/IG-4).
type SpecsRehearseEvidence struct {
	ReportPath       string   `json:"report_path"`
	RunnerVersion    string   `json:"runner_version,omitempty"`
	GitSHA           string   `json:"git_sha,omitempty"`
	GitDirty         bool     `json:"git_dirty,omitempty"`
	Environment      string   `json:"environment,omitempty"`
	BuildID          string   `json:"build_id,omitempty"`
	StartedAt        string   `json:"started_at,omitempty"`
	Staleness        string   `json:"staleness"`
	StalenessReason  string   `json:"staleness_reason,omitempty"`
	TotalScenarios   int      `json:"total_scenarios"`
	Passed           int      `json:"passed"`
	Failed           int      `json:"failed"`
	Skipped          int      `json:"skipped"`
	Inconclusive     int      `json:"inconclusive"`
	VerifiedCriteria []string `json:"verified_criteria,omitempty"`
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
	if rehearse := readSpecsRehearse(repoRoot); rehearse != nil {
		ctx.Present = true
		ctx.Rehearse = rehearse
	}
	return ctx
}

const maxRehearseReportBytes = 512 * 1024

type rawRehearseReport struct {
	RunnerVersion string `json:"runner_version"`
	GitSHA        string `json:"git_sha"`
	GitDirty      bool   `json:"git_dirty"`
	Environment   string `json:"environment"`
	BuildID       string `json:"build_id"`
	StartedAt     string `json:"started_at"`
	Scenarios     []struct {
		Status   string   `json:"status"`
		Verifies []string `json:"verifies"`
	} `json:"scenarios"`
}

// EvaluateRehearseStaleness deterministically classifies a persisted Rehearse
// report as "fresh", "stale", or "inconclusive" against the current repository
// HEAD SHA and working-tree cleanliness (Effort 007 / IG-4).
func EvaluateRehearseStaleness(reportSHA string, reportDirty bool, currentSHA string, currentDirty bool) (status, reason string) {
	rep := strings.TrimSpace(reportSHA)
	cur := strings.TrimSpace(currentSHA)
	if rep == "" || cur == "" {
		return "inconclusive", "missing_git_sha"
	}
	if reportDirty {
		return "stale", "recorded_from_dirty_worktree"
	}
	if rep != cur {
		return "stale", "head_advanced"
	}
	if currentDirty {
		return "stale", "worktree_dirty"
	}
	return "fresh", ""
}

func readSpecsRehearse(repoRoot string) *SpecsRehearseEvidence {
	candidates := []string{
		filepath.Join(".specscore", "rehearse-report.json"),
		filepath.Join("spec", "reports", "rehearse-report.json"),
	}
	for _, rel := range candidates {
		full := filepath.Join(repoRoot, rel)
		info, err := os.Stat(full)
		if err != nil || info.IsDir() || info.Size() > maxRehearseReportBytes {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		var rep rawRehearseReport
		if err := json.Unmarshal(raw, &rep); err != nil {
			continue
		}
		staleness, reason := EvaluateRehearseStaleness(rep.GitSHA, rep.GitDirty, readGitHeadSHA(repoRoot), false)
		ev := &SpecsRehearseEvidence{
			ReportPath:      filepath.ToSlash(rel),
			RunnerVersion:   strings.TrimSpace(rep.RunnerVersion),
			GitSHA:          strings.TrimSpace(rep.GitSHA),
			GitDirty:        rep.GitDirty,
			Environment:     strings.TrimSpace(rep.Environment),
			BuildID:         strings.TrimSpace(rep.BuildID),
			StartedAt:       strings.TrimSpace(rep.StartedAt),
			Staleness:       staleness,
			StalenessReason: reason,
			TotalScenarios:  len(rep.Scenarios),
		}
		seenCriteria := map[string]struct{}{}
		for _, sc := range rep.Scenarios {
			switch strings.ToLower(strings.TrimSpace(sc.Status)) {
			case "pass":
				ev.Passed++
			case "fail":
				ev.Failed++
			case "skipped":
				ev.Skipped++
			default:
				ev.Inconclusive++
			}
			for _, ac := range sc.Verifies {
				if trimmed := strings.TrimSpace(ac); trimmed != "" {
					seenCriteria[trimmed] = struct{}{}
				}
			}
		}
		for ac := range seenCriteria {
			ev.VerifiedCriteria = append(ev.VerifiedCriteria, ac)
		}
		sort.Strings(ev.VerifiedCriteria)
		return ev
	}
	return nil
}

func readGitHeadSHA(repoRoot string) string {
	gitEntry := filepath.Join(repoRoot, ".git")
	info, err := os.Stat(gitEntry)
	if err != nil {
		return ""
	}
	gitDir := gitEntry
	if !info.IsDir() {
		raw, err := os.ReadFile(gitEntry)
		if err != nil {
			return ""
		}
		line := strings.TrimSpace(string(raw))
		const prefix = "gitdir:"
		if !strings.HasPrefix(line, prefix) {
			return ""
		}
		target := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if !filepath.IsAbs(target) {
			target = filepath.Join(repoRoot, target)
		}
		gitDir = target
	}
	headBytes, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(headBytes))
	const refPrefix = "ref:"
	if !strings.HasPrefix(head, refPrefix) {
		return head
	}
	ref := strings.TrimSpace(strings.TrimPrefix(head, refPrefix))
	if refBytes, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(ref))); err == nil {
		return strings.TrimSpace(string(refBytes))
	}
	return ""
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
