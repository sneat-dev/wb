package wbconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadGitDefaultsWhenMissingOrAbsentSection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	cfg, err := LoadGit(filepath.Join(dir, "missing.yaml"))
	if err != nil {
		t.Fatalf("LoadGit missing: %v", err)
	}
	if cfg.AllowNoVerify || !cfg.Trailers || !cfg.Preflight.GoModSumCheck || !cfg.Preflight.DisallowLocalReplace {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	emptyPath := filepath.Join(dir, "wb.yaml")
	if err := os.WriteFile(emptyPath, []byte("disk:\n  minimum_available: 0.2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadGit(emptyPath)
	if err != nil {
		t.Fatalf("LoadGit without git section: %v", err)
	}
	if !cfg.Trailers || !cfg.Preflight.GoModSumCheck {
		t.Fatalf("expected defaults when git section omitted: %+v", cfg)
	}

	cfg, err = LoadGit("")
	if err != nil {
		t.Fatalf("LoadGit empty path: %v", err)
	}
	if !cfg.Trailers {
		t.Fatalf("expected defaults for empty path: %+v", cfg)
	}
}

func TestLoadGitRejectsUnknownFieldsAndNonRegularFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	badYAML := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badYAML, []byte("git: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGit(badYAML); err == nil {
		t.Fatal("expected parse error for invalid YAML")
	}

	unknownField := filepath.Join(dir, "unknown.yaml")
	if err := os.WriteFile(unknownField, []byte("git:\n  typo_key: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadGit(unknownField); err == nil || !strings.Contains(err.Error(), "typo_key") {
		t.Fatalf("expected unknown field error, got %v", err)
	}

	if _, err := LoadGit(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("expected non-regular file error for directory, got %v", err)
	}

	unreadable := filepath.Join(dir, "unreadable.yaml")
	if err := os.WriteFile(unreadable, []byte("git:\n  trailers: false\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if _, err := LoadGit(unreadable); err == nil {
			t.Fatal("expected read error for unreadable config")
		}
	}
}

func TestResolveGitPolicyPrecedenceAndRepoOverlay(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wbYAML := filepath.Join(dir, "wb.yaml")
	content := `git:
  author:
    name: "Global Bot"
    email: "global@example.com"
  allow_no_verify: true
  trailers: true
  preflight:
    go_mod_sum_check: true
    disallow_local_replace: true
  organizations:
    Acme:
      author:
        name: "Acme Org Bot"
        email: "org@acme.example"
      allow_no_verify: true
      trailers: false
      preflight:
        go_mod_sum_check: false
  repositories:
    acme/special:
      author:
        email: "special@acme.example"
      allow_no_verify: false
      trailers: true
      preflight:
        disallow_local_replace: false
`
	if err := os.WriteFile(wbYAML, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".wb"), 0o755); err != nil {
		t.Fatal(err)
	}
	repoYAML := `version: 1
author:
  name: "Repo Fallback"
  email: "repo@acme.example"
allow_no_verify: false
trailers: true
preflight:
  go_mod_sum_check: true
`
	if err := os.WriteFile(filepath.Join(repoDir, ".wb", "git.yaml"), []byte(repoYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// Org + repo .wb/git.yaml overlay.
	p, err := ResolveGitPolicy(wbYAML, repoDir, "acme/regular")
	if err != nil {
		t.Fatalf("ResolveGitPolicy acme/regular: %v", err)
	}
	if p.Author.Name != "Acme Org Bot" || p.Author.Email != "org@acme.example" {
		t.Fatalf("unexpected org author: %+v", p.Author)
	}
	if p.AllowNoVerify {
		t.Fatal("expected repo .wb/git.yaml allow_no_verify: false to restrict org true")
	}
	if !p.Trailers {
		t.Fatal("expected repo .wb/git.yaml trailers: true to override org false")
	}
	if !p.Preflight.GoModSumCheck || !p.Preflight.DisallowLocalReplace {
		t.Fatalf("expected repo preflight override: %+v", p.Preflight)
	}

	// Repo-specific wb.yaml wins over org and .wb/git.yaml.
	p2, err := ResolveGitPolicy(wbYAML, repoDir, "acme/special")
	if err != nil {
		t.Fatalf("ResolveGitPolicy acme/special: %v", err)
	}
	if p2.Author.Name != "Acme Org Bot" || p2.Author.Email != "special@acme.example" {
		t.Fatalf("unexpected repo author: %+v", p2.Author)
	}
	if p2.AllowNoVerify || !p2.Trailers || p2.Preflight.DisallowLocalReplace {
		t.Fatalf("unexpected repo policy: %+v", p2)
	}

	// Repo fallback author when user config has no author.
	emptyWB := filepath.Join(dir, "empty.yaml")
	if err := os.WriteFile(emptyWB, []byte("git: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p3, err := ResolveGitPolicy(emptyWB, repoDir, "other/repo")
	if err != nil {
		t.Fatalf("ResolveGitPolicy fallback: %v", err)
	}
	if p3.Author.Name != "Repo Fallback" || p3.Author.Email != "repo@acme.example" {
		t.Fatalf("expected repo fallback author, got %+v", p3.Author)
	}

	// Missing repo root is fine.
	p4, err := ResolveGitPolicy(wbYAML, "", "unmatched/repo")
	if err != nil {
		t.Fatalf("ResolveGitPolicy no repoRoot: %v", err)
	}
	if p4.Author.Name != "Global Bot" {
		t.Fatalf("expected global author, got %+v", p4.Author)
	}
}

func TestResolveGitPolicyErrorsOnBadUserOrRepoConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	badUser := filepath.Join(dir, "bad-user.yaml")
	if err := os.WriteFile(badUser, []byte("git:\n  unknown: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveGitPolicy(badUser, dir, "acme/app"); err == nil {
		t.Fatal("expected error for bad user config")
	}

	repoBad := filepath.Join(dir, "repo-bad")
	if err := os.MkdirAll(filepath.Join(repoBad, ".wb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoBad, ".wb", "git.yaml"), []byte("version: 99\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveGitPolicy(filepath.Join(dir, "missing.yaml"), repoBad, "acme/app"); err == nil || !strings.Contains(err.Error(), "unsupported version") {
		t.Fatalf("expected unsupported version error, got %v", err)
	}

	if err := os.WriteFile(filepath.Join(repoBad, ".wb", "git.yaml"), []byte("bad_key: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveGitPolicy(filepath.Join(dir, "missing.yaml"), repoBad, "acme/app"); err == nil {
		t.Fatal("expected unknown field error for repo git.yaml")
	}

	// Non-regular repo .wb/git.yaml (a directory) returns error.
	repoDirAsFile := filepath.Join(dir, "repo-dir-config")
	if err := os.MkdirAll(filepath.Join(repoDirAsFile, ".wb", "git.yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveGitPolicy(filepath.Join(dir, "missing.yaml"), repoDirAsFile, "acme/app"); err == nil {
		t.Fatal("expected error when .wb/git.yaml is a directory")
	}
}
