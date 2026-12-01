package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
)

// RestoreOptions selects the task, lifecycle base, and new Work Log provenance.
type RestoreOptions struct {
	ProjectsRoot string
	Task         string
	Base         string
	WorkLog      WorkLogOptions
	BeforeCreate func(string, []string) error
}

// RestoreResult reports one repository's exact requested commit and outcome.
type RestoreResult struct {
	CreateResult
	SHA string
	Err error
}

type restorePin struct {
	sha, upstream string
	path          string
	beforeCreate  func(string, []string) error
}

type restoreRef struct {
	repository, selector string
	kind                 byte
}

type restoreCommand func(context.Context, string, string, ...string) (runner.Result, error)

// Restore resolves the entire request, then invokes Create independently for
// each repository. Create owns the task lock and all local checkout changes.
func Restore(ctx context.Context, refs []string, options RestoreOptions) ([]RestoreResult, error) {
	return restoreWith(ctx, refs, options, runner.New().Run, Create)
}

func restoreWith(ctx context.Context, refs []string, options RestoreOptions, run restoreCommand, create func(context.Context, []string, CreateOptions) ([]CreateResult, error)) ([]RestoreResult, error) {
	pins := make([]restorePin, len(refs))
	repositories := make([]string, len(refs))
	seen := make(map[string]bool, len(refs))
	var failures []error
	for i, raw := range refs {
		ref, err := parseRestoreRef(raw)
		key := strings.ToLower(ref.repository)
		if err == nil && seen[key] {
			err = fmt.Errorf("repository %q was supplied more than once", ref.repository)
		}
		if err == nil {
			seen[key] = true
			repositories[i] = ref.repository
			pins[i], err = resolveRestoreRef(ctx, ref, options, run)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", raw, err))
		}
	}
	if len(failures) != 0 {
		return nil, errors.Join(failures...)
	}

	results := make([]RestoreResult, 0, len(refs))
	for i, repository := range repositories {
		pin := &pins[i]
		pin.beforeCreate = options.BeforeCreate
		created, err := create(ctx, []string{repository}, CreateOptions{
			ProjectsRoot: options.ProjectsRoot, Operation: options.Task, Base: options.Base,
			Branch: pin.upstream, Resume: true, SessionRequired: true, WorkLog: options.WorkLog, restore: pin,
		})
		result := RestoreResult{SHA: pin.sha, Err: err}
		if err != nil {
			result.CreateResult = CreateResult{Repository: repository, WorktreeDir: pin.path, Action: "refused"}
		} else {
			result.CreateResult = created[0]
		}
		results = append(results, result)
	}
	return results, nil
}

func parseRestoreRef(raw string) (restoreRef, error) {
	split := strings.IndexAny(raw, "#:@")
	if split < 0 || split == len(raw)-1 || strings.Count(raw[:split], "/") != 1 {
		return restoreRef{}, fmt.Errorf("expected owner/repo#PR, owner/repo:branch, or owner/repo@tag")
	}
	ref := restoreRef{repository: raw[:split], selector: raw[split+1:], kind: raw[split]}
	return ref, nil
}

func resolveRestoreRef(ctx context.Context, ref restoreRef, options RestoreOptions, run restoreCommand) (restorePin, error) {
	root, err := absoluteProjectsRoot(options.ProjectsRoot)
	if err != nil {
		return restorePin{}, err
	}
	_, _, canonical, err := canonicalRepositoryPath(root, ref.repository)
	if err != nil {
		return restorePin{}, err
	}
	var pin restorePin
	if ref.kind == '#' {
		pin.sha, pin.upstream, err = restorePRHead(ctx, ref, run)
	} else {
		name := "refs/heads/" + ref.selector
		if ref.kind == '@' {
			name = "refs/tags/" + ref.selector
		} else {
			pin.upstream = ref.selector
		}
		args := []string{"-C", canonical, "ls-remote", "origin", name}
		if ref.kind == '@' {
			args = append(args, name+"^{}")
		}
		var observed runner.Result
		observed, err = run(ctx, "", "git", args...)
		if err != nil {
			return restorePin{}, fmt.Errorf("git ls-remote: %w: %s", err, strings.TrimSpace(observed.Stderr))
		}
		pin.sha, err = restoreRemoteCommit(observed.Stdout, name)
	}
	if err != nil {
		return restorePin{}, err
	}
	if pin.upstream != "" && !validBranch(ctx, pin.upstream) {
		return restorePin{}, fmt.Errorf("invalid source branch %q", pin.upstream)
	}
	// The create plan supplies the actual path once available. Predict it here
	// as well so a refusal before planning can still name the destination.
	pin.path = "-"
	if placement, placementErr := ResolveUserWorktreePlacement(root, canonical); placementErr == nil {
		if path, pathErr := placement.Path(strings.TrimSpace(options.Task), ref.repository); pathErr == nil {
			pin.path = path
		}
	}
	return pin, nil
}

func restorePRHead(ctx context.Context, ref restoreRef, run restoreCommand) (sha, branch string, err error) {
	if !positiveDecimal(ref.selector) {
		return "", "", fmt.Errorf("invalid pull request number %q", ref.selector)
	}
	observed, err := run(ctx, "", "gh", "api", "repos/"+ref.repository+"/pulls/"+ref.selector)
	if err != nil {
		return "", "", fmt.Errorf("gh api: %w: %s", err, strings.TrimSpace(observed.Stderr))
	}
	type side struct {
		SHA  string
		Ref  string
		Repo struct {
			FullName string `json:"full_name"`
		}
	}
	var pr struct{ Head, Base side }
	if err := json.Unmarshal([]byte(observed.Stdout), &pr); err != nil {
		return "", "", fmt.Errorf("decode pull request: %w", err)
	}
	if !strings.EqualFold(pr.Base.Repo.FullName, ref.repository) || !strings.EqualFold(pr.Head.Repo.FullName, pr.Base.Repo.FullName) {
		return "", "", fmt.Errorf("pull request head repository %q differs from base repository %q (requested %s)", pr.Head.Repo.FullName, pr.Base.Repo.FullName, ref.repository)
	}
	if !isGitObjectID(pr.Head.SHA) || pr.Head.Ref == "" {
		return "", "", fmt.Errorf("pull request has no exact head SHA and branch")
	}
	return pr.Head.SHA, pr.Head.Ref, nil
}

func restoreRemoteCommit(output, ref string) (string, error) {
	var direct, peeled string
	for _, line := range strings.FieldsFunc(output, func(r rune) bool { return r == '\n' }) {
		fields := strings.Fields(line)
		if len(fields) != 2 || !isGitObjectID(fields[0]) {
			return "", fmt.Errorf("invalid remote observation for %s", ref)
		}
		switch fields[1] {
		case ref:
			direct = fields[0]
		case ref + "^{}":
			peeled = fields[0]
		}
	}
	if peeled != "" {
		return peeled, nil
	}
	if direct == "" {
		return "", fmt.Errorf("origin has no %s", ref)
	}
	return direct, nil
}

func locateRestoreCheckout(ctx context.Context, canonical *canonicalRepository, home, task, repository, predicted string) (string, error) {
	if exists, err := directoryExistsNoFollow(predicted); exists || err != nil {
		return predicted, err
	}
	return locateResumableWorktreeWithClaim(ctx, canonical, home, task, repository, predicted, activeWorkLogClaimReadOnly)
}

func checkRestoredCheckout(ctx context.Context, canonical *canonicalRepository, result CreateResult, sha string) ([]CreateResult, error) {
	path := result.WorktreeDir
	branch, err := git(ctx, path, "branch", "--show-current")
	if err != nil {
		return nil, err
	}
	if err := validateExistingWorktree(ctx, canonical, path, branch); err != nil {
		return nil, err
	}
	head, err := git(ctx, path, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return nil, err
	}
	if head != sha {
		return nil, fmt.Errorf("checkout has commit %s, expected %s", head, sha)
	}
	status, err := git(ctx, path, "--no-optional-locks", "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	if status != "" {
		return nil, fmt.Errorf("checkout has local changes")
	}
	result.Action = "already"
	return []CreateResult{result}, nil
}

func prepareRestoreCommit(ctx context.Context, run originBranchGit, pin restorePin, branch string, branchExists bool) error {
	if branchExists {
		tip, err := run(ctx, "rev-parse", "--verify", "refs/heads/"+branch)
		if err != nil {
			return err
		}
		if tip != pin.sha {
			return fmt.Errorf("local branch %q has commit %s, expected %s", branch, tip, pin.sha)
		}
	}
	if pin.upstream != "" {
		// Populate the normal remote-tracking ref when available. A PR
		// head can still be available after deletion of its named branch.
		_, _ = run(ctx, "fetch", "--no-tags", "--no-write-fetch-head", "origin", "refs/heads/"+pin.upstream)
	}
	object := pin.sha + "^{commit}"
	if commit, _ := run(ctx, "rev-parse", "--verify", object); commit == pin.sha {
		return nil
	}
	if _, err := run(ctx, "fetch", "--no-tags", "--no-write-fetch-head", "origin", pin.sha); err != nil {
		return fmt.Errorf("fetch pinned commit %s: %w", pin.sha, err)
	}
	if commit, _ := run(ctx, "rev-parse", "--verify", object); commit != pin.sha {
		return fmt.Errorf("pinned object %s is not a commit", pin.sha)
	}
	return nil
}

func configureRestoreUpstream(ctx context.Context, run originBranchGit, branch, upstream string) error {
	key := "branch." + branch
	if upstream != "" {
		if _, err := run(ctx, "config", "--local", "--replace-all", key+".remote", "origin"); err != nil {
			return err
		}
		_, err := run(ctx, "config", "--local", "--replace-all", key+".merge", "refs/heads/"+upstream)
		return err
	}
	keys, err := run(ctx, "config", "--local", "--name-only", "--list")
	if err != nil {
		return err
	}
	for _, existing := range strings.Split(keys, "\n") {
		if existing == key+".merge" {
			_, err := run(ctx, "branch", "--unset-upstream", "--", branch)
			return err
		}
	}
	return nil
}
