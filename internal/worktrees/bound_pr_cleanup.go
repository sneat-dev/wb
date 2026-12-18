package worktrees

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/gitremote"
)

// BoundPullRequestCleanupProof reconciles one explicitly named registered
// producer of an already merged same-repository PR. A current origin is a
// destination check, never evidence of a historical repository transfer.
// Local repository names, claims, paths and Git registrations are not rewritten.
func BoundPullRequestCleanupProof(ctx context.Context, projectsRoot, path, repository string, number int, branch, head, target, landing string) (MergeReceiptCleanupProof, error) {
	proof := MergeReceiptCleanupProof{RemoteRepository: repository, PullRequest: number,
		SourceBranch: branch, SourceSHA: head, CandidateSHA: head, Target: target, LandingSHA: landing}
	root, err := absoluteProjectsRoot(projectsRoot)
	if err != nil {
		return proof, err
	}
	guard, err := Guard(ctx, path, GuardOptions{ProjectsRoot: root})
	if err != nil {
		return proof, err
	}
	if guard.Kind != "linked" || guard.Transient || guard.Branch != branch || !filepath.IsAbs(path) || filepath.Clean(path) != guard.Path {
		return proof, fmt.Errorf("bound cleanup requires the exact registered source worktree and branch")
	}
	proof.SourceWorktree, proof.CanonicalDir = guard.Path, guard.CanonicalDir
	manifest, err := ReadManifest(guard.Path)
	if err != nil {
		return proof, err
	}
	proof.Repository = manifest.Repository
	if err := boundCleanupOrigins(ctx, proof); err != nil {
		return proof, err
	}
	identity, err := boundCleanupRepository(ctx, proof)
	if err != nil {
		return proof, err
	}
	proof.RemoteRepositoryID = identity
	if err := verifyBoundCleanupRemote(ctx, proof); err != nil {
		return proof, err
	}
	listed, err := listSourceInCanonical(ctx, SourceListOptions{ProjectsRoot: root, Repository: proof.Repository, Branch: branch, HeadSHA: head}, root, guard.CanonicalDir)
	if err != nil {
		return proof, err
	}
	if len(listed.Diagnostics) != 0 || len(listed.Results) != 1 {
		return proof, fmt.Errorf("bound cleanup requires one unambiguous registered producer; found %d producers and %d diagnostics", len(listed.Results), len(listed.Diagnostics))
	}
	entry := listed.Results[0]
	if entry.WorktreeDir != proof.SourceWorktree || entry.HeadSHA != head || !entry.Clean {
		return proof, fmt.Errorf("bound cleanup producer is dirty or does not match the exact reviewed path and head")
	}
	proof.SourceTask = entry.Task
	if err := verifyBoundCleanupRemote(ctx, proof); err != nil {
		return proof, err
	}
	return proof, nil
}

// Every invocation rereads origin rather than using the command's Git memo.
// Configured and effective fetch/push identities must all agree: neither an
// insteadOf redirect nor a separate push URL may substitute a foreign target.
func boundCleanupOrigins(ctx context.Context, proof MergeReceiptCleanupProof) error {
	if _, _, err := splitRepository(proof.RemoteRepository); err != nil {
		return err
	}
	return originsAgree(ctx, proof.CanonicalDir, "bound cleanup origin", func(raw string) error { return boundCleanupURL(proof, raw) })
}

// originsAgree requires exactly one configured fetch URL and at most one push
// URL for origin in dir, and every configured and effective (insteadOf
// rewritten) fetch and push URL to pass accept.
func originsAgree(ctx context.Context, dir, what string, accept func(string) error) error {
	configured, err := git(ctx, dir, "config", "--null", "--get-regexp", `^remote\.origin\.(url|pushurl)$`)
	if err != nil {
		return fmt.Errorf("read configured %ss: %w", what, err)
	}
	fetches, pushes := 0, 0
	for _, record := range strings.Split(strings.TrimSuffix(configured, "\x00"), "\x00") {
		key, value, found := strings.Cut(record, "\n")
		if !found {
			return fmt.Errorf("%s configuration is malformed", what)
		}
		switch key {
		case "remote.origin.url":
			fetches++
		case "remote.origin.pushurl":
			pushes++
		default:
			return fmt.Errorf("%s configuration has an unexpected key", what)
		}
		if err := accept(value); err != nil {
			return err
		}
	}
	if fetches != 1 || pushes > 1 {
		return fmt.Errorf("%s configuration is ambiguous", what)
	}
	for _, args := range [][]string{{"remote", "get-url", "--all", "origin"}, {"remote", "get-url", "--push", "--all", "origin"}} {
		raw, err := git(ctx, dir, args...)
		if err != nil {
			return fmt.Errorf("read %s: %w", what, err)
		}
		if err := accept(strings.TrimSpace(raw)); err != nil {
			return err
		}
	}
	return nil
}

func boundCleanupURL(proof MergeReceiptCleanupProof, raw string) error {
	remote, err := gitremote.Parse(raw)
	if err != nil || remote.Identity.Host() != "github.com" || !strings.EqualFold(remote.Identity.Repository, proof.RemoteRepository) {
		return fmt.Errorf("bound cleanup origin does not identify the explicit GitHub repository %s", proof.RemoteRepository)
	}
	return nil
}

// ValidateBoundCleanupPush validates the exact URL handed to the leased push,
// then refreshes its current repository/PR/origin evidence. The push uses this
// captured URL, rather than resolving a mutable remote name after the check.
func ValidateBoundCleanupPush(ctx context.Context, proof MergeReceiptCleanupProof, pushURL string) error {
	if err := boundCleanupURL(proof, pushURL); err != nil {
		return err
	}
	return verifyBoundCleanupRemote(ctx, proof)
}

func boundCleanupGet(ctx context.Context, proof MergeReceiptCleanupProof, endpoint string, target any) error {
	result := githubobserver.Execute(ctx, proof.CanonicalDir, "api", endpoint)
	if result.Err != nil {
		return fmt.Errorf("read bound cleanup GitHub proof: %w", result.Err)
	}
	if err := json.Unmarshal(result.Stdout, target); err != nil {
		return fmt.Errorf("decode bound cleanup GitHub proof: %w", err)
	}
	return nil
}

func boundCleanupRepository(ctx context.Context, proof MergeReceiptCleanupProof) (int64, error) {
	var repository struct {
		ID   int64  `json:"id"`
		Name string `json:"full_name"`
	}
	if err := boundCleanupGet(ctx, proof, "repos/"+proof.RemoteRepository, &repository); err != nil {
		return 0, err
	}
	if repository.ID <= 0 || !strings.EqualFold(repository.Name, proof.RemoteRepository) {
		return 0, fmt.Errorf("bound cleanup GitHub repository identity is missing or contradictory")
	}
	return repository.ID, nil
}

func verifyBoundCleanupRemote(ctx context.Context, proof MergeReceiptCleanupProof) error {
	if proof.RemoteRepositoryID <= 0 || proof.PullRequest <= 0 || !isGitObjectID(proof.SourceSHA) || !isGitObjectID(proof.LandingSHA) || !validBranch(ctx, proof.SourceBranch) || !validBranch(ctx, proof.Target) || !filepath.IsAbs(proof.CanonicalDir) {
		return fmt.Errorf("bound cleanup pull-request proof is incomplete")
	}
	if err := boundCleanupOrigins(ctx, proof); err != nil {
		return err
	}
	identity, err := boundCleanupRepository(ctx, proof)
	if err != nil {
		return err
	}
	if identity != proof.RemoteRepositoryID {
		return fmt.Errorf("bound cleanup GitHub repository ID changed")
	}
	type reference struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			ID   int64  `json:"id"`
			Name string `json:"full_name"`
		} `json:"repo"`
	}
	var pull struct {
		Number int       `json:"number"`
		Merged bool      `json:"merged"`
		Merge  string    `json:"merge_commit_sha"`
		Head   reference `json:"head"`
		Base   reference `json:"base"`
	}
	if err := boundCleanupGet(ctx, proof, "repos/"+proof.RemoteRepository+"/pulls/"+strconv.Itoa(proof.PullRequest), &pull); err != nil {
		return err
	}
	if pull.Number != proof.PullRequest || !pull.Merged || pull.Merge != proof.LandingSHA || pull.Head.SHA != proof.SourceSHA || pull.Head.Ref != proof.SourceBranch || pull.Base.Ref != proof.Target || pull.Head.Repo.ID != identity || pull.Base.Repo.ID != identity || !strings.EqualFold(pull.Head.Repo.Name, proof.RemoteRepository) || !strings.EqualFold(pull.Base.Repo.Name, proof.RemoteRepository) {
		return fmt.Errorf("bound cleanup merged pull request does not match its exact source, target and repository identity")
	}
	evidence := openBranchPullRequests(ctx, proof.CanonicalDir, proof.RemoteRepository, proof.SourceBranch)
	if evidence.err != nil {
		return evidence.err
	}
	if evidence.openHead != nil || evidence.openBase != nil {
		return fmt.Errorf("bound cleanup source is the head or base of an open pull request")
	}
	return nil
}
