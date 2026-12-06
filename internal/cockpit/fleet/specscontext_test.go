package fleet

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverSpecsContext_StandaloneGracefulDegradation(t *testing.T) {
	t.Parallel()

	// Repo with zero SpecsCore files degrades gracefully (I3).
	ctx := DiscoverSpecsContext(t.TempDir())
	if ctx.Present || ctx.Project != nil || len(ctx.Efforts) != 0 || len(ctx.Decisions) != 0 {
		t.Fatalf("expected empty standalone context, got %+v", ctx)
	}
}

func TestDiscoverSpecsContext_ProjectEffortsAndDecisions(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	specscoreYAML := `# SpecsCore Repo Config Schema: https://specscore.md/repo-config
project:
  id: sneat-dev
  name: Sneat Dev
  projects:
    - sneat-dev
  repositories:
    - repo: sneat-dev/wb
      role: code
    - repo: sneat-co/sneat-specs
      role: specification
`
	if err := os.WriteFile(filepath.Join(root, "specscore.yaml"), []byte(specscoreYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	parentDir := filepath.Join(root, "spec", "efforts", "core-mvp")
	childDir := filepath.Join(root, "spec", "efforts", "specref-binding")
	blockedDir := filepath.Join(root, "spec", "efforts", "z-blocked")
	hiddenDir := filepath.Join(root, "spec", "efforts", ".hidden")
	emptyDir := filepath.Join(root, "spec", "efforts", "no-readme")
	decisionsDir := filepath.Join(root, "spec", "decisions")
	for _, d := range []string{parentDir, childDir, blockedDir, hiddenDir, emptyDir, decisionsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	parentDoc := `# Effort: Core MVP

**Type:** feature
**Lifecycle:** Active
**Execution:** running
**Readiness:** ready
**Attention:** none
**Epic:** sneat-dev-mvp
**Parent:** —
**Depends on:** —
**Projects:** sneat-dev
**Stage:** M1
**bad-bold-without-colon**
`
	childDoc := `# Plain Effort Title

**Type:** feature
**Lifecycle:** Completed
**Execution:** idle
**Readiness:** ready
**Attention:** none
**Parent:** core-mvp
**Depends on:** —
`
	blockedDoc := `# Effort: Blocked Effort

**Type:** feature
**Lifecycle:** Active
**Depends on:** core-mvp
`
	decisionDoc := `# Decision: Keep Manifest EffortID Path-Safe

**Status:** Approved
**Date:** 2026-12-06
**Owner:** @alex
`
	plainDecision := `# Plain Decision Title

**Status:** Draft
`
	if err := os.WriteFile(filepath.Join(parentDir, "README.md"), []byte(parentDoc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(childDir, "README.md"), []byte(childDoc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blockedDir, "README.md"), []byte(blockedDoc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decisionsDir, "0001-specref-boundary.md"), []byte(decisionDoc), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decisionsDir, "0002-plain.md"), []byte(plainDecision), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decisionsDir, "README.md"), []byte("# Decisions Index\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Directory and broken symlink ending with .md exercise both skip branches cleanly.
	if err := os.MkdirAll(filepath.Join(decisionsDir, "0003-dir.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(decisionsDir, "does-not-exist.md"), filepath.Join(decisionsDir, "0004-broken.md")); err != nil {
		t.Fatal(err)
	}

	ctx := DiscoverSpecsContext(root)
	if !ctx.Present || ctx.Project == nil {
		t.Fatalf("expected Present=true and Project populated, got %+v", ctx)
	}
	if ctx.Project.Name != "Sneat Dev" || len(ctx.Project.Repositories) != 2 || len(ctx.Project.Projects) != 1 {
		t.Fatalf("unexpected project: %+v", ctx.Project)
	}
	if len(ctx.Efforts) != 3 {
		t.Fatalf("expected 3 efforts, got %d", len(ctx.Efforts))
	}
	parent := ctx.Efforts[0]
	if parent.Slug != "core-mvp" || parent.ChildTotal != 1 || parent.ChildCompleted != 1 || !parent.CompletionSuggested || parent.Lifecycle != "Active" {
		t.Fatalf("expected E15 completion suggestion without auto-closing, got %+v", parent)
	}
	blocked := ctx.Efforts[2]
	if len(blocked.ActiveBlockers) != 1 || blocked.ActiveBlockers[0] != "core-mvp" {
		t.Fatalf("expected active blocker core-mvp, got %+v", blocked)
	}
	if len(ctx.Decisions) != 2 || ctx.Decisions[0].ID != "0001-specref-boundary" || ctx.Decisions[1].Title != "Plain Decision Title" {
		t.Fatalf("unexpected decisions: %+v", ctx.Decisions)
	}
}

func TestReadSpecsProjectEdgeCases(t *testing.T) {
	t.Parallel()

	// Top-level projects list fallback.
	dir1 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir1, "specscore.yaml"), []byte("projects:\n  - alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p1, ok := readSpecsProject(filepath.Join(dir1, "specscore.yaml"))
	if !ok || len(p1.Projects) != 1 || p1.Projects[0] != "alpha" {
		t.Fatalf("expected top-level projects fallback, got (%+v, %v)", p1, ok)
	}

	// Malformed YAML still degrades safely.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "specscore.yaml"), []byte(":::bad yaml\n\t["), 0o644); err != nil {
		t.Fatal(err)
	}
	if p2, ok := readSpecsProject(filepath.Join(dir2, "specscore.yaml")); !ok || p2 == nil {
		t.Fatalf("expected non-nil degraded project on malformed yaml, got (%+v, %v)", p2, ok)
	}
}

func TestOwnerSpecsContextEndpoint(t *testing.T) {
	t.Parallel()

	f := newReadmeFixture(t, func(*fakeRepo) {})

	// Unknown repository returns 404 without leaking host paths.
	notFound := f.server.get(SpecsContextPath+"?repository=unknown-repo", f.cookie)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unknown repo status = %d, want 404", notFound.Code)
	}

	// Known repository without SpecsCore files returns 200 {present: false} (I3).
	okResp := f.server.get(SpecsContextPath+"?repository="+url.QueryEscape(f.id), f.cookie)
	if okResp.Code != http.StatusOK {
		t.Fatalf("known repo status = %d, want 200; body=%s", okResp.Code, okResp.Body.String())
	}
	var got SpecsContext
	if err := json.Unmarshal(okResp.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got.Present {
		t.Fatalf("expected Present=false for standalone repo, got %+v", got)
	}
}
