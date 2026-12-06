package fleet

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverRepoInsights_StandaloneGracefulDegradation(t *testing.T) {
	t.Parallel()

	got := DiscoverRepoInsights(t.TempDir())
	if got.Present || got.CodeGrapher != nil || got.DataTug != nil {
		t.Fatalf("expected empty RepoInsights for standalone repo, got %+v", got)
	}
}

func TestDiscoverRepoInsights_CodeGrapherHotspotsAndSymbols(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	cgDir := filepath.Join(root, "codegraph")
	if err := os.MkdirAll(filepath.Join(cgDir, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cgDir, "nodes"), 0o755); err != nil {
		t.Fatal(err)
	}

	filesIngr := strings.Join([]string{
		"# INGR.io | files: $ID, language, node_count:int, size:int",
		`""`, `"go"`, `1`, `100`, // empty id skipped
		`"z/z.go"`, `"go"`, `4`, `200`,
		`"a/a.go"`, `""`, `12`, `900`,
		`"b/b.go"`, `"go"`, `4`, `300`,
		`"c/c.go"`, `"typescript"`, `8`, `500`,
		`"d/d.go"`, `"go"`, `6`, `400`,
		`"e/e.go"`, `"go"`, `5`, `350`,
		`"f/f.go"`, `"go"`, `7`, `450`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(cgDir, "files", "files.ingr"), []byte(filesIngr), 0o644); err != nil {
		t.Fatal(err)
	}

	var nodesBuilder strings.Builder
	nodesBuilder.WriteString("# INGR.io | nodes: $ID, kind, name, qualified_name, file_path, start_line:int, is_exported:bool\n")
	nodesBuilder.WriteString("\n# skip comment\n")
	// 1 empty name + 1 unexported + 42 exported symbols to exercise sorting & 40-symbol cap.
	nodesBuilder.WriteString("\"n0\"\n\"function\"\n\"\"\n\"\"\n\"a/a.go\"\n1\nfalse\n")
	nodesBuilder.WriteString("\"n1\"\n\"\"\n\"helper\"\n\"\"\n\"a/a.go\"\n2\nfalse\n")
	for i := 0; i < 42; i++ {
		letter := string(rune('a' + (i % 26)))
		nodesBuilder.WriteString("\n\"id\"\n\"function\"\n\"Sym" + letter + "\"\n\"pkg.Sym" + letter + "\"\n\"c/c.go\"\n10\ntrue\n")
	}
	if err := os.WriteFile(filepath.Join(cgDir, "nodes", "nodes.ingr"), []byte(nodesBuilder.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	got := DiscoverRepoInsights(root)
	if !got.Present || got.CodeGrapher == nil {
		t.Fatalf("expected CodeGrapher insight present, got %+v", got)
	}
	cg := got.CodeGrapher
	if cg.TotalFiles != 8 || cg.TotalSymbols != 44 {
		t.Fatalf("unexpected totals: files=%d symbols=%d", cg.TotalFiles, cg.TotalSymbols)
	}
	if len(cg.Hotspots) != maxHotspotFiles || cg.Hotspots[0].Path != "a/a.go" || cg.Hotspots[0].Language != "unknown" {
		t.Fatalf("unexpected hotspots: %+v", cg.Hotspots)
	}
	if len(cg.Symbols) != maxProjectedSymbols || !cg.Symbols[0].Exported {
		t.Fatalf("expected %d sorted exported-first symbols, got %d (%+v)", maxProjectedSymbols, len(cg.Symbols), cg.Symbols[:2])
	}
	if len(cg.Languages) != 3 || cg.Languages[0].Language != "go" {
		t.Fatalf("unexpected language breakdown: %+v", cg.Languages)
	}
}

func TestDiscoverRepoInsights_NodesOnlyFallbackAndParseEdgeCases(t *testing.T) {
	t.Parallel()

	// Nodes-only fallback derives TotalFiles and Hotspots from nodes.ingr.
	nodesOnly := t.TempDir()
	nodesIngr := strings.Join([]string{
		"",
		"# INGR.io | nodes: $ID, name, file_path, start_line:int",
		`"n1"`, `"Alpha"`, `"pkg/alpha.go"`, `12`,
		`"n2"`, `"Beta"`, `"pkg/beta.go"`, `-3`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(nodesOnly, "nodes.ingr"), []byte(nodesIngr), 0o644); err != nil {
		t.Fatal(err)
	}
	got := DiscoverRepoInsights(nodesOnly)
	if !got.Present || got.CodeGrapher == nil || got.CodeGrapher.TotalFiles != 2 || len(got.CodeGrapher.Hotspots) != 2 {
		t.Fatalf("expected nodes-only fallback, got %+v", got)
	}

	// Files-only without nodes.ingr sums hotspot SymbolCount.
	filesOnly := t.TempDir()
	filesIngr := "# INGR.io | files: $ID, file_path, language, node_count:int\n\"\"\n\"alt/path.go\"\n\"go\"\n3\n"
	if err := os.WriteFile(filepath.Join(filesOnly, "files.ingr"), []byte(filesIngr), 0o644); err != nil {
		t.Fatal(err)
	}
	fgot := DiscoverRepoInsights(filesOnly)
	if !fgot.Present || fgot.CodeGrapher == nil || fgot.CodeGrapher.TotalSymbols != 3 {
		t.Fatalf("expected files-only TotalSymbols=3, got %+v", fgot)
	}

	// Unparseable/invalid INGR headers & bad rows + unreadable file.
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "files.ingr"), []byte("not-ingr"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "nodes.ingr"), []byte("# other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if bad := DiscoverRepoInsights(badDir); bad.Present {
		t.Fatalf("expected bad INGR ignored, got %+v", bad)
	}
	if parseIngrRows("# INGR.io | files\n", 10) != nil {
		t.Fatal("expected nil on header without colon")
	}
	if parseIngrRows("# INGR.io | files: ,\n", 10) != nil {
		t.Fatal("expected nil on empty column list")
	}
	if rows := parseIngrRows("# INGR.io | files: $ID\n{invalid-json\n\"ok\"\n", 1); len(rows) != 0 {
		t.Fatalf("expected empty slice on row limit 1 + bad JSON, got %+v", rows)
	}

	unreadableDir := t.TempDir()
	p := filepath.Join(unreadableDir, "files.ingr")
	if err := os.WriteFile(p, []byte("# INGR.io | files: $ID\n\"a\"\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o644) })
	if readCodeGrapherInsight(unreadableDir) != nil {
		t.Fatal("expected nil on unreadable files.ingr")
	}
}

func TestDiscoverRepoInsights_DataTugMasksSecretsAndDegradesSafely(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sub := filepath.Join(root, "demo")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	// Hidden dir is skipped in ReadDir loop.
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	dtJSON := `{
  "id": "chinook",
  "title": "",
  "environments": ["prod", {"id": "staging"}, {"id": ""}, 42],
  "dbModels": [
    {"id": "core", "numberOf": {"schemas": 2, "tables": 14, "views": 3}},
    {"id": ""},
    "skip-non-object"
  ],
  "databases": [
    {"id": "pg-main", "dsn": "postgres://user:supersecret@db.internal/prod", "password": "pw1"},
    {"id": ""},
    "skip-db"
  ],
  "credentials": [
    {"apiKey": "sk-live-secret-999", "email": "alice@example.com"}
  ]
}`
	if err := os.WriteFile(filepath.Join(sub, "datatug-project.json"), []byte(dtJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	got := DiscoverRepoInsights(root)
	if !got.Present || got.DataTug == nil {
		t.Fatalf("expected DataTug insight present, got %+v", got)
	}
	dt := got.DataTug
	if dt.Title != "chinook" || dt.Access != "private" || dt.MaskedFieldCount != 3 {
		t.Fatalf("unexpected DataTug metadata/masking: %+v", dt)
	}
	if len(dt.Environments) != 2 || dt.Environments[0] != "prod" || len(dt.DBModels) != 1 || dt.DBModels[0].Tables != 14 || len(dt.Databases) != 1 {
		t.Fatalf("unexpected DataTug collections: %+v", dt)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	serialized := string(raw)
	for _, forbidden := range []string{"supersecret", "pw1", "sk-live-secret-999", "alice@example.com", root} {
		if strings.Contains(serialized, forbidden) {
			t.Fatalf("negative privacy failure: leaked %q in serialized response %s", forbidden, serialized)
		}
	}

	// Malformed JSON and empty metadata object return nil gracefully.
	badJSONDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badJSONDir, "datatug.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if readDataTugInsight(badJSONDir) != nil {
		t.Fatal("expected nil on invalid datatug JSON")
	}
	emptyObjDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyObjDir, "datatug.json"), []byte(`{"unrelated":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if readDataTugInsight(emptyObjDir) != nil {
		t.Fatal("expected nil on datatug JSON with no recognizable fields")
	}
}

func TestOwnerRepoInsightsEndpoint(t *testing.T) {
	t.Parallel()

	f := newReadmeFixture(t, func(*fakeRepo) {})

	// Anonymous session (missing owner session cookie) is rejected (401/403).
	unauth := f.server.get(RepoInsightsPath+"?repository="+url.QueryEscape(f.id), nil)
	if unauth.Code != http.StatusUnauthorized && unauth.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated status = %d, want 401/403", unauth.Code)
	}

	// Unknown repository returns 404.
	notFound := f.server.get(RepoInsightsPath+"?repository=unknown-repo", f.cookie)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unknown repo status = %d, want 404", notFound.Code)
	}

	// Known repository returns 200 {present: false} when absent (I3).
	okResp := f.server.get(RepoInsightsPath+"?repository="+url.QueryEscape(f.id), f.cookie)
	if okResp.Code != http.StatusOK {
		t.Fatalf("known repo status = %d, want 200; body=%s", okResp.Code, okResp.Body.String())
	}
	var got RepoInsights
	if err := json.Unmarshal(okResp.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got.Present {
		t.Fatalf("expected Present=false for standalone repo, got %+v", got)
	}
}
