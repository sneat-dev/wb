package ciaudit

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sneat-dev/wb/internal/quality"
)

// CompareCommandDocsPending is the cross-PR ratchet on
// internal/quality/testdata/command_docs.pending: the branch's list must be a
// subset of the base branch's committed copy, so the backlog only shrinks and
// cannot be traded (documenting one command while listing a new or renamed
// one keeps the count but adds a path). Each added path is one finding. The
// PR that creates the list is exempt. It follows
// CompareExecSitesPendingTotal's shape: fetch origin/<target> and read its
// copy with git show.
// specscore: feature/modern-cli-help-discovery#req:command-content-lint
func CompareCommandDocsPending(root, target string) ([]Finding, error) {
	return compareCommandDocsPending(root, target, gitOutput)
}

// compareCommandDocsPending is CompareCommandDocsPending's git-agnostic
// core.
func compareCommandDocsPending(root, target string, git unitTierGitRunner) ([]Finding, error) {
	if strings.TrimSpace(target) == "" {
		return nil, nil
	}
	currentBranch, err := git(root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("determine the current branch: %w", err)
	}
	if currentBranch == target {
		return nil, nil
	}
	if _, err := git(root, "fetch", "--quiet", "origin", target); err != nil {
		return nil, fmt.Errorf("fetch origin/%s: %w", target, err)
	}
	targetRef := "origin/" + target
	relativePath := quality.CommandDocsPendingPath
	local, err := quality.ParseCommandDocsPending(filepath.Join(root, filepath.FromSlash(relativePath)))
	if err != nil {
		return nil, fmt.Errorf("parse local %s: %w", relativePath, err)
	}
	targetContent, err := git(root, "show", targetRef+":"+relativePath)
	if err != nil {
		if isGitShowPathMissingOnTarget(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("show %s:%s: %w", targetRef, relativePath, err)
	}
	base, err := quality.ParseCommandDocsPendingBytes([]byte(targetContent), targetRef+":"+relativePath)
	if err != nil {
		return nil, fmt.Errorf("parse %s:%s: %w", targetRef, relativePath, err)
	}
	added := make([]string, 0, len(local))
	for path := range local {
		if !base[path] {
			added = append(added, path)
		}
	}
	sort.Strings(added)
	var findings []Finding
	for _, path := range added {
		findings = append(findings, Finding{
			Code: "command-docs-pending-added",
			Message: fmt.Sprintf(
				"command_docs.pending adds %s, which %s does not list; write docs/commands/…/index.en.md for it instead (the list only shrinks)",
				path, target,
			),
			File: relativePath,
		})
	}
	return findings, nil
}
