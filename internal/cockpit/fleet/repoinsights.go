package fleet

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxInsightArtifactBytes = 512 * 1024
	maxIngrScanRows         = 1500
	maxHotspotFiles         = 6
	maxProjectedSymbols     = 40
	secureReadBoundaryNote  = "Read-only metadata projection (secureread & labelguard): protected PII/secret fields are masked and never returned."
)

// RepoInsights is the read-only projection of optional CodeGrapher index
// artifacts (Effort 006 / IG-2) and masked DataTug project metadata
// (Effort 008 / IG-3) for a repository.
type RepoInsights struct {
	Present     bool                `json:"present"`
	CodeGrapher *CodeGrapherInsight `json:"codegrapher,omitempty"`
	DataTug     *DataTugInsight     `json:"datatug,omitempty"`
}

// CodeGrapherInsight summarizes symbol hotspots and top symbols parsed from
// bounded local INGR artifacts without invoking external binaries.
type CodeGrapherInsight struct {
	FilesPath    string                 `json:"files_path,omitempty"`
	NodesPath    string                 `json:"nodes_path,omitempty"`
	TotalFiles   int                    `json:"total_files"`
	TotalSymbols int                    `json:"total_symbols"`
	Languages    []CodeGrapherLangStat  `json:"languages,omitempty"`
	Hotspots     []CodeGrapherHotspot   `json:"hotspots,omitempty"`
	Symbols      []CodeGrapherSymbolRef `json:"symbols,omitempty"`
}

// CodeGrapherLangStat counts indexed files for one language.
type CodeGrapherLangStat struct {
	Language string `json:"language"`
	Files    int    `json:"files"`
}

// CodeGrapherHotspot summarizes one high-density file by repo-relative path.
type CodeGrapherHotspot struct {
	Path        string `json:"path"`
	Language    string `json:"language"`
	SymbolCount int    `json:"symbol_count"`
}

// CodeGrapherSymbolRef is a projected symbol locator inside a repository.
type CodeGrapherSymbolRef struct {
	Name          string `json:"name"`
	QualifiedName string `json:"qualified_name"`
	Kind          string `json:"kind"`
	FilePath      string `json:"file_path"`
	Line          int    `json:"line"`
	Exported      bool   `json:"exported"`
}

// DataTugInsight summarizes a repository's DataTug project descriptor with
// all sensitive/credential/PII keys redacted and counted (secureread).
type DataTugInsight struct {
	ProjectPath          string              `json:"project_path"`
	ProjectID            string              `json:"project_id,omitempty"`
	Title                string              `json:"title,omitempty"`
	Access               string              `json:"access,omitempty"`
	Environments         []string            `json:"environments,omitempty"`
	DBModels             []DataTugModelCount `json:"db_models,omitempty"`
	Databases            []string            `json:"databases,omitempty"`
	MaskedFieldCount     int                 `json:"masked_field_count"`
	SecurityBoundaryNote string              `json:"security_boundary_note"`
}

// DataTugModelCount summarizes schema/table/view counts for one DataTug dbModel.
type DataTugModelCount struct {
	ID      string `json:"id"`
	Schemas int    `json:"schemas"`
	Tables  int    `json:"tables"`
	Views   int    `json:"views"`
}

func (s *Snapshotter) serveRepoInsights(writer http.ResponseWriter, request *http.Request) {
	repo, _, found := s.readmeTarget(request.URL.Query().Get(readmeQuery))
	if !found {
		writeError(writer, http.StatusNotFound, "unknown_repository")
		return
	}
	insights := DiscoverRepoInsights(repo.Path)
	body, _ := json.Marshal(insights)
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(append(body, '\n'))
}

// DiscoverRepoInsights inspects optional CodeGrapher INGR and DataTug project
// metadata under repoRoot read-only and returns {Present: false} when absent (I3).
func DiscoverRepoInsights(repoRoot string) RepoInsights {
	out := RepoInsights{}
	if cg := readCodeGrapherInsight(repoRoot); cg != nil {
		out.Present = true
		out.CodeGrapher = cg
	}
	if dt := readDataTugInsight(repoRoot); dt != nil {
		out.Present = true
		out.DataTug = dt
	}
	return out
}

func readBoundedRepoFile(repoRoot string, candidates []string) (rel string, content string, ok bool) {
	for _, candidate := range candidates {
		full := filepath.Join(repoRoot, candidate)
		info, err := os.Stat(full)
		if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxInsightArtifactBytes {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		return filepath.ToSlash(candidate), string(raw), true
	}
	return "", "", false
}

func readCodeGrapherInsight(repoRoot string) *CodeGrapherInsight {
	filesRel, filesText, hasFiles := readBoundedRepoFile(repoRoot, []string{
		filepath.Join("codegraph", "files", "files.ingr"),
		filepath.Join(".codegraph", "files", "files.ingr"),
		filepath.Join(".codegraph", "files.ingr"),
		"files.ingr",
	})
	nodesRel, nodesText, hasNodes := readBoundedRepoFile(repoRoot, []string{
		filepath.Join("codegraph", "nodes", "nodes.ingr"),
		filepath.Join(".codegraph", "nodes", "nodes.ingr"),
		filepath.Join(".codegraph", "nodes.ingr"),
		"nodes.ingr",
	})
	if !hasFiles && !hasNodes {
		return nil
	}

	filesRows := parseIngrRows(filesText, maxIngrScanRows)
	nodesRows := parseIngrRows(nodesText, maxIngrScanRows)
	if len(filesRows) == 0 && len(nodesRows) == 0 {
		return nil
	}

	langMap := map[string]int{}
	var hotspots []CodeGrapherHotspot
	for _, row := range filesRows {
		path := ingrString(row["id"])
		if path == "" {
			path = ingrString(row["file_path"])
		}
		if path == "" {
			continue
		}
		lang := ingrString(row["language"])
		if lang == "" {
			lang = "unknown"
		}
		langMap[lang]++
		if symCount := ingrInt(row["node_count"]); symCount > 0 {
			hotspots = append(hotspots, CodeGrapherHotspot{
				Path:        path,
				Language:    lang,
				SymbolCount: symCount,
			})
		}
	}

	var symbols []CodeGrapherSymbolRef
	symbolsByFile := map[string]int{}
	for _, row := range nodesRows {
		name := ingrString(row["name"])
		filePath := ingrString(row["file_path"])
		if filePath != "" {
			symbolsByFile[filePath]++
		}
		if name == "" {
			continue
		}
		qname := ingrString(row["qualified_name"])
		if qname == "" {
			qname = name
		}
		kind := ingrString(row["kind"])
		if kind == "" {
			kind = "symbol"
		}
		exported, _ := row["is_exported"].(bool)
		symbols = append(symbols, CodeGrapherSymbolRef{
			Name:          name,
			QualifiedName: qname,
			Kind:          kind,
			FilePath:      filePath,
			Line:          ingrInt(row["start_line"]),
			Exported:      exported,
		})
	}

	if len(hotspots) == 0 && len(symbolsByFile) > 0 {
		for filePath, count := range symbolsByFile {
			hotspots = append(hotspots, CodeGrapherHotspot{
				Path:        filePath,
				Language:    "unknown",
				SymbolCount: count,
			})
		}
	}

	sort.Slice(hotspots, func(i, j int) bool {
		if hotspots[i].SymbolCount != hotspots[j].SymbolCount {
			return hotspots[i].SymbolCount > hotspots[j].SymbolCount
		}
		return hotspots[i].Path < hotspots[j].Path
	})
	if len(hotspots) > maxHotspotFiles {
		hotspots = hotspots[:maxHotspotFiles]
	}

	sort.Slice(symbols, func(i, j int) bool {
		if symbols[i].Exported != symbols[j].Exported {
			return symbols[i].Exported
		}
		if symbols[i].Name != symbols[j].Name {
			return symbols[i].Name < symbols[j].Name
		}
		return symbols[i].FilePath < symbols[j].FilePath
	})
	if len(symbols) > maxProjectedSymbols {
		symbols = symbols[:maxProjectedSymbols]
	}

	var languages []CodeGrapherLangStat
	for lang, files := range langMap {
		languages = append(languages, CodeGrapherLangStat{Language: lang, Files: files})
	}
	sort.Slice(languages, func(i, j int) bool {
		if languages[i].Files != languages[j].Files {
			return languages[i].Files > languages[j].Files
		}
		return languages[i].Language < languages[j].Language
	})

	totalFiles := len(filesRows)
	if totalFiles == 0 {
		totalFiles = len(symbolsByFile)
	}
	totalSymbols := len(nodesRows)
	if totalSymbols == 0 {
		for _, h := range hotspots {
			totalSymbols += h.SymbolCount
		}
	}

	return &CodeGrapherInsight{
		FilesPath:    filesRel,
		NodesPath:    nodesRel,
		TotalFiles:   totalFiles,
		TotalSymbols: totalSymbols,
		Languages:    languages,
		Hotspots:     hotspots,
		Symbols:      symbols,
	}
}

func parseIngrRows(text string, limit int) []map[string]any {
	if strings.TrimSpace(text) == "" || limit <= 0 {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var cols []string
	startIdx := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(trimmed, "#") {
			return nil
		}
		rest, ok := strings.CutPrefix(trimmed, "#")
		rest = strings.TrimSpace(rest)
		if !ok || !strings.HasPrefix(strings.ToUpper(rest), "INGR.IO") {
			return nil
		}
		_, afterColon, hasColon := strings.Cut(rest, ":")
		if !hasColon {
			return nil
		}
		for _, col := range strings.Split(afterColon, ",") {
			name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(col), "$"), ":")
			name = strings.ToLower(strings.TrimSpace(name))
			if name != "" {
				cols = append(cols, name)
			}
		}
		startIdx = i + 1
		break
	}
	if startIdx < 0 || len(cols) == 0 {
		return nil
	}

	var values []string
	for _, line := range lines[startIdx:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		values = append(values, trimmed)
	}

	complete := len(values) / len(cols)
	if complete > limit {
		complete = limit
	}
	rows := make([]map[string]any, 0, complete)
	for r := 0; r < complete; r++ {
		row := make(map[string]any, len(cols))
		valid := true
		for c, col := range cols {
			var decoded any
			if err := json.Unmarshal([]byte(values[r*len(cols)+c]), &decoded); err != nil {
				valid = false
				break
			}
			row[col] = decoded
		}
		if valid {
			rows = append(rows, row)
		}
	}
	return rows
}

func ingrString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func ingrInt(v any) int {
	f, _ := v.(float64)
	if f <= 0 {
		return 0
	}
	return int(f)
}

func readDataTugInsight(repoRoot string) *DataTugInsight {
	candidates := []string{
		"datatug-project.json",
		"datatug.json",
		"datatug-proj.json",
	}
	if entries, err := os.ReadDir(repoRoot); err == nil {
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			candidates = append(candidates, filepath.Join(entry.Name(), "datatug-project.json"))
		}
	}
	rel, rawText, ok := readBoundedRepoFile(repoRoot, candidates)
	if !ok {
		return nil
	}

	var root map[string]any
	if err := json.Unmarshal([]byte(rawText), &root); err != nil || root == nil {
		return nil
	}

	insight := &DataTugInsight{
		ProjectPath:          rel,
		ProjectID:            ingrString(root["id"]),
		Title:                ingrString(root["title"]),
		Access:               ingrString(root["access"]),
		MaskedFieldCount:     countSensitiveFieldsJSON(root),
		SecurityBoundaryNote: secureReadBoundaryNote,
	}
	if insight.Title == "" {
		insight.Title = insight.ProjectID
	}
	if insight.Access == "" {
		insight.Access = "private"
	}

	if envs, ok := root["environments"].([]any); ok {
		seen := map[string]struct{}{}
		for _, entry := range envs {
			var id string
			switch val := entry.(type) {
			case string:
				id = strings.TrimSpace(val)
			case map[string]any:
				id = ingrString(val["id"])
			}
			if id != "" {
				seen[id] = struct{}{}
			}
		}
		for id := range seen {
			insight.Environments = append(insight.Environments, id)
		}
		sort.Strings(insight.Environments)
	}

	if models, ok := root["dbModels"].([]any); ok {
		for _, entry := range models {
			obj, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			id := ingrString(obj["id"])
			if id == "" {
				continue
			}
			counts, _ := obj["numberOf"].(map[string]any)
			insight.DBModels = append(insight.DBModels, DataTugModelCount{
				ID:      id,
				Schemas: ingrInt(counts["schemas"]),
				Tables:  ingrInt(counts["tables"]),
				Views:   ingrInt(counts["views"]),
			})
		}
	}

	if dbs, ok := root["databases"].([]any); ok {
		for _, entry := range dbs {
			obj, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			id := ingrString(obj["id"])
			if id != "" {
				insight.Databases = append(insight.Databases, id)
			}
		}
		sort.Strings(insight.Databases)
	}

	if insight.ProjectID == "" && insight.Title == "" && len(insight.Environments) == 0 && len(insight.DBModels) == 0 && len(insight.Databases) == 0 {
		return nil
	}
	return insight
}

func countSensitiveFieldsJSON(val any) int {
	switch typed := val.(type) {
	case []any:
		total := 0
		for _, item := range typed {
			total += countSensitiveFieldsJSON(item)
		}
		return total
	case map[string]any:
		total := 0
		for key, child := range typed {
			if isSensitiveFieldName(key) {
				total++
				continue
			}
			total += countSensitiveFieldsJSON(child)
		}
		return total
	default:
		return 0
	}
}

func isSensitiveFieldName(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, needle := range []string{
		"password", "passwd", "passphrase", "secret", "token",
		"apikey", "api_key", "api-key", "credential", "dsn",
		"connectionstring", "connection_string", "connection-string",
		"auth", "private_key", "private-key", "ssn", "email", "phone",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
