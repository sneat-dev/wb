package wbconfig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

// GitAuthor configures a commit author/committer identity for `wb git commit`.
type GitAuthor struct {
	Name  string `yaml:"name" json:"name,omitempty"`
	Email string `yaml:"email" json:"email,omitempty"`
}

// GitPreflightConfig controls fast-fail CI-parity checks before `wb git push`.
type GitPreflightConfig struct {
	GoModSumCheck        bool `json:"go_mod_sum_check"`
	DisallowLocalReplace bool `json:"disallow_local_replace"`
}

// GitScopePolicy configures org- or repo-scoped overrides under wb.yaml's git: section.
type GitScopePolicy struct {
	Author        GitAuthor
	AllowNoVerify *bool
	Trailers      *bool
	Preflight     *GitPreflightOverride
}

// GitPreflightOverride allows partial override of individual preflight checks.
type GitPreflightOverride struct {
	GoModSumCheck        *bool `yaml:"go_mod_sum_check"`
	DisallowLocalReplace *bool `yaml:"disallow_local_replace"`
}

// GitConfig is the decoded git: section of ~/.config/wb/wb.yaml.
type GitConfig struct {
	Author        GitAuthor
	AllowNoVerify bool
	Trailers      bool
	Preflight     GitPreflightConfig
	Organizations map[string]GitScopePolicy
	Repositories  map[string]GitScopePolicy
}

// ResolvedGitPolicy is the effective policy for one owner/repository checkout.
type ResolvedGitPolicy struct {
	Author        GitAuthor          `json:"author,omitempty"`
	AllowNoVerify bool               `json:"allow_no_verify"`
	Trailers      bool               `json:"trailers"`
	Preflight     GitPreflightConfig `json:"preflight"`
}

type gitScopeSection struct {
	Author        GitAuthor             `yaml:"author"`
	AllowNoVerify *bool                 `yaml:"allow_no_verify"`
	Trailers      *bool                 `yaml:"trailers"`
	Preflight     *GitPreflightOverride `yaml:"preflight"`
}

type gitSection struct {
	Author        GitAuthor                  `yaml:"author"`
	AllowNoVerify *bool                      `yaml:"allow_no_verify"`
	Trailers      *bool                      `yaml:"trailers"`
	Preflight     *GitPreflightOverride      `yaml:"preflight"`
	Organizations map[string]gitScopeSection `yaml:"organizations"`
	Repositories  map[string]gitScopeSection `yaml:"repositories"`
}

type repoGitFile struct {
	Version       int                   `yaml:"version"`
	Author        GitAuthor             `yaml:"author"`
	AllowNoVerify *bool                 `yaml:"allow_no_verify"`
	Trailers      *bool                 `yaml:"trailers"`
	Preflight     *GitPreflightOverride `yaml:"preflight"`
}

// DefaultGitConfig returns conservative defaults when wb.yaml sets no git: section.
func DefaultGitConfig() GitConfig {
	return GitConfig{
		AllowNoVerify: false,
		Trailers:      true,
		Preflight: GitPreflightConfig{
			GoModSumCheck:        true,
			DisallowLocalReplace: true,
		},
	}
}

// LoadGit reads the git: section from wb.yaml at path. Missing file or section
// returns DefaultGitConfig without error.
func LoadGit(path string) (GitConfig, error) {
	raw, found, err := readRegularConfigFile(path)
	if err != nil {
		return GitConfig{}, err
	}
	if !found {
		return DefaultGitConfig(), nil
	}
	cfg, err := parseGit(raw)
	if err != nil {
		return GitConfig{}, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// ResolveGitPolicy merges user config (wb.yaml) and optional repository config
// (<repoRoot>/.wb/git.yaml) for repository (<owner>/<name>).
//
// Author identity precedence:
//
//	wb.yaml repositories.<owner/repo> > wb.yaml organizations.<org> > wb.yaml git.author > repo .wb/git.yaml author
//
// Policy precedence for trailers and preflight:
//
//	wb.yaml repositories.<owner/repo> > repo .wb/git.yaml > wb.yaml organizations.<org> > wb.yaml defaults
//
// Security invariant: allow_no_verify is false unless allowed, and repo policy
// cannot weaken an explicit false from user/org/repo wb.yaml policy.
func ResolveGitPolicy(configPath, repoRoot, repository string) (ResolvedGitPolicy, error) {
	cfg, err := LoadGit(configPath)
	if err != nil {
		return ResolvedGitPolicy{}, err
	}
	repoCfg, err := loadRepoGitConfig(repoRoot)
	if err != nil {
		return ResolvedGitPolicy{}, err
	}

	resolved := ResolvedGitPolicy{
		Author:        cfg.Author,
		AllowNoVerify: cfg.AllowNoVerify,
		Trailers:      cfg.Trailers,
		Preflight:     cfg.Preflight,
	}

	repoKey := strings.ToLower(strings.TrimSpace(repository))
	orgKey := ""
	if slash := strings.Index(repoKey, "/"); slash > 0 {
		orgKey = repoKey[:slash]
	}

	// Repo .wb/git.yaml supplies fallback author when user config leaves fields blank.
	resolved.Author = mergeAuthorFallback(resolved.Author, repoCfg.Author)

	// Apply organization-level user policy.
	if orgPolicy, ok := lookupScope(cfg.Organizations, orgKey); ok {
		resolved = applyScopePolicy(resolved, orgPolicy)
	}

	// Apply repo-level .wb/git.yaml policy for trailers, preflight, and allow_no_verify restriction.
	if repoCfg.Trailers != nil {
		resolved.Trailers = *repoCfg.Trailers
	}
	if repoCfg.Preflight != nil {
		resolved.Preflight = applyPreflightOverride(resolved.Preflight, *repoCfg.Preflight)
	}
	if repoCfg.AllowNoVerify != nil && !*repoCfg.AllowNoVerify {
		resolved.AllowNoVerify = false
	}

	// Apply repository-specific user policy (highest precedence).
	if repoPolicy, ok := lookupScope(cfg.Repositories, repoKey); ok {
		resolved = applyScopePolicy(resolved, repoPolicy)
	}

	return resolved, nil
}

func applyScopePolicy(base ResolvedGitPolicy, scope GitScopePolicy) ResolvedGitPolicy {
	if name := strings.TrimSpace(scope.Author.Name); name != "" {
		base.Author.Name = name
	}
	if email := strings.TrimSpace(scope.Author.Email); email != "" {
		base.Author.Email = email
	}
	if scope.AllowNoVerify != nil {
		base.AllowNoVerify = *scope.AllowNoVerify
	}
	if scope.Trailers != nil {
		base.Trailers = *scope.Trailers
	}
	if scope.Preflight != nil {
		base.Preflight = applyPreflightOverride(base.Preflight, *scope.Preflight)
	}
	return base
}

func applyPreflightOverride(base GitPreflightConfig, ov GitPreflightOverride) GitPreflightConfig {
	if ov.GoModSumCheck != nil {
		base.GoModSumCheck = *ov.GoModSumCheck
	}
	if ov.DisallowLocalReplace != nil {
		base.DisallowLocalReplace = *ov.DisallowLocalReplace
	}
	return base
}

func mergeAuthorFallback(primary, fallback GitAuthor) GitAuthor {
	out := GitAuthor{
		Name:  strings.TrimSpace(primary.Name),
		Email: strings.TrimSpace(primary.Email),
	}
	if out.Name == "" {
		out.Name = strings.TrimSpace(fallback.Name)
	}
	if out.Email == "" {
		out.Email = strings.TrimSpace(fallback.Email)
	}
	return out
}

func lookupScope(scopes map[string]GitScopePolicy, key string) (GitScopePolicy, bool) {
	if key == "" || len(scopes) == 0 {
		return GitScopePolicy{}, false
	}
	for k, v := range scopes {
		if strings.ToLower(strings.TrimSpace(k)) == key {
			return v, true
		}
	}
	return GitScopePolicy{}, false
}

func parseGit(raw []byte) (GitConfig, error) {
	var file struct {
		Git yaml.Node `yaml:"git"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return GitConfig{}, fmt.Errorf("parse config: %w", err)
	}
	cfg := DefaultGitConfig()
	if file.Git.Kind == 0 {
		return cfg, nil
	}
	subtree, _ := yaml.Marshal(&file.Git)
	decoder := yaml.NewDecoder(bytes.NewReader(subtree))
	decoder.KnownFields(true)
	var section gitSection
	if err := decoder.Decode(&section); err != nil && !errors.Is(err, io.EOF) {
		return GitConfig{}, fmt.Errorf("parse git section: %w", err)
	}
	cfg.Author = GitAuthor{
		Name:  strings.TrimSpace(section.Author.Name),
		Email: strings.TrimSpace(section.Author.Email),
	}
	if section.AllowNoVerify != nil {
		cfg.AllowNoVerify = *section.AllowNoVerify
	}
	if section.Trailers != nil {
		cfg.Trailers = *section.Trailers
	}
	if section.Preflight != nil {
		cfg.Preflight = applyPreflightOverride(cfg.Preflight, *section.Preflight)
	}
	if len(section.Organizations) > 0 {
		cfg.Organizations = make(map[string]GitScopePolicy, len(section.Organizations))
		for k, v := range section.Organizations {
			cfg.Organizations[k] = toScopePolicy(v)
		}
	}
	if len(section.Repositories) > 0 {
		cfg.Repositories = make(map[string]GitScopePolicy, len(section.Repositories))
		for k, v := range section.Repositories {
			cfg.Repositories[k] = toScopePolicy(v)
		}
	}
	return cfg, nil
}

func toScopePolicy(s gitScopeSection) GitScopePolicy {
	return GitScopePolicy{
		Author: GitAuthor{
			Name:  strings.TrimSpace(s.Author.Name),
			Email: strings.TrimSpace(s.Author.Email),
		},
		AllowNoVerify: s.AllowNoVerify,
		Trailers:      s.Trailers,
		Preflight:     s.Preflight,
	}
}

func loadRepoGitConfig(repoRoot string) (repoGitFile, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return repoGitFile{}, nil
	}
	path := filepath.Join(repoRoot, ".wb", "git.yaml")
	raw, found, err := readRegularConfigFile(path)
	if err != nil || !found {
		return repoGitFile{}, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	var doc repoGitFile
	if err := decoder.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return repoGitFile{}, fmt.Errorf("config %s: %w", path, err)
	}
	if doc.Version != 0 && doc.Version != 1 {
		return repoGitFile{}, fmt.Errorf("config %s: unsupported version %d (want 1)", path, doc.Version)
	}
	return doc, nil
}

func readRegularConfigFile(path string) ([]byte, bool, error) {
	if strings.TrimSpace(path) == "" {
		return nil, false, nil
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	var raw []byte
	if err == nil {
		defer func() { _ = file.Close() }()
		if info, statErr := file.Stat(); statErr != nil || !info.Mode().IsRegular() {
			return nil, false, fmt.Errorf("config %s is not a regular file", path)
		}
		raw, err = io.ReadAll(file)
	}
	if err != nil {
		return nil, false, fmt.Errorf("read config %s: %w", path, err)
	}
	return raw, true, nil
}
