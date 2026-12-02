package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/sneat-dev/wb/internal/prwatch"
	"github.com/sneat-dev/wb/internal/worktrees"
	"strings"
	"time"
)

// ReviewTarget is resolved from local observations, never client supplied paths.
type ReviewTarget struct {
	Repository, Branch, Label, Path  string
	RepositoryID, Task, Head, Digest string
	Number                           int
	Canonical                        bool
}

// ResolveReviewTarget refuses remote identities and branches with active owners.
func (s *Snapshotter) ResolveReviewTarget(kind, id, repository string) (ReviewTarget, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var repoID, branch, label, task string
	number := 0
	switch kind {
	case "worktree":
		for _, item := range s.doc.Worktrees {
			if item.ID == id && item.Route == RouteLocal && item.OwnerState != OwnerActive {
				repoID, branch, label, task = item.Repository, item.Branch, item.Name, item.Task
			}
		}
	case "branch":
		if state, ok := s.repos[repository]; ok && state.scanned {
			for _, item := range state.entries.branches {
				if item.ID == id && item.Scope == BranchLocal && item.Route == RouteLocal {
					repoID, branch, label, task = repository, item.Name, item.Name, item.Task
				}
			}
		}
	case "pull_request":
		for _, item := range s.doc.PullRequests {
			if item.ID == id && item.Route == RouteLocal {
				repoID, branch, label, number = item.Repository, item.Branch, item.URL, item.Number
			}
		}
	}
	state, ok := s.repos[repoID]
	if !ok || !state.scanned || state.repo.Archived || branch == "" {
		return ReviewTarget{}, false
	}
	for _, item := range state.entries.worktrees {
		if item.Branch == branch && item.OwnerState == OwnerActive {
			return ReviewTarget{}, false
		}
	}
	path := state.repo.Path
	canonical := true
	matches := []string{}
	for _, linked := range state.linked {
		if linked.Branch == branch {
			matches = append(matches, linked.Path)
		}
	}
	if len(matches) == 1 {
		path = matches[0]
		canonical = false
	}
	if len(matches) > 1 {
		path = ""
		if kind == "worktree" {
			for _, recorded := range state.recorded {
				if recorded.record.Task == task && recorded.linked.Branch == branch {
					if path != "" {
						return ReviewTarget{}, false
					}
					path = recorded.linked.Path
					canonical = false
				}
			}
		}
		if path == "" {
			return ReviewTarget{}, false
		}
	}
	return ReviewTarget{Repository: state.repo.Slug(), Branch: branch, Label: label, Path: path, Canonical: canonical, RepositoryID: repoID, Task: task, Number: number}, true
}

// AssessReviewTarget pins the local ref and dirty content, and for a PR the
// freshly observed provider head. A same-named local branch is never treated
// as proof of a fork PR's head. Missing objects and unavailable provider reads
// refuse the review rather than reviewing different code.
func (s *Snapshotter) AssessReviewTarget(ctx context.Context, kind, id, repository string) (ReviewTarget, error) {
	target, ok := s.ResolveReviewTarget(kind, id, repository)
	if !ok || target.Path == "" {
		return ReviewTarget{}, fmt.Errorf("target unavailable or held by an active owner")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.gitTooOld() {
		return ReviewTarget{}, fmt.Errorf("a supported read-only Git runtime is required")
	}
	if !target.Canonical && s.collectors.Records != nil {
		record, found := s.collectors.Records.Record(target.Path)
		if !found || (record.Owner != worktrees.OwnerGone && record.Owner != worktrees.OwnerUnstated) || (target.Task != "" && record.Task != target.Task) || record.Branch != target.Branch {
			return ReviewTarget{}, fmt.Errorf("worktree ownership cannot be proven idle")
		}
	}
	ref := "refs/heads/" + target.Branch
	if kind == "pull_request" {
		if s.pullObserver == nil {
			return ReviewTarget{}, fmt.Errorf("pull request provider is unavailable")
		}
		// The provider is asked only for a binding already resolved by the local
		// inventory; client text never selects a URL or command.
		outcome, err := s.pullObserver.Evaluate(ctx, worktrees.RegisteredPullRequestBinding{Repository: target.Repository, PullRequest: target.Number})
		if err != nil || outcome.Kind == prwatch.KindUnavailable || outcome.Snapshot.Err != nil || !reviewSHA(outcome.Snapshot.Head) {
			return ReviewTarget{}, fmt.Errorf("exact pull request head could not be verified")
		}
		ref = outcome.Snapshot.Head
	}
	head, err := ReadLocalGit(ctx, s.reviewGit, "git", target.Path, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil || !reviewSHA(strings.TrimSpace(string(head))) {
		return ReviewTarget{}, fmt.Errorf("selected commit is unavailable locally")
	}
	target.Head = strings.TrimSpace(string(head))
	if kind == "pull_request" && target.Head != ref {
		return ReviewTarget{}, fmt.Errorf("local object differs from the provider head")
	}
	status, err := ReadLocalGit(ctx, s.reviewGit, "git", target.Path, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return ReviewTarget{}, fmt.Errorf("working content cannot be assessed")
	}
	digest := sha256.Sum256(status)
	target.Digest = hex.EncodeToString(digest[:])
	return target, nil
}
func reviewSHA(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, char := range value {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}
