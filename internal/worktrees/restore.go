package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/wbhome"
)

// RestoreOptions selects the task, lifecycle base, and new Work Log provenance.
type RestoreOptions struct {
	ProjectsRoot string
	Task         string
	Base         string
	WorkLog      WorkLogOptions
	BeforeCreate func(string, []string) error
	verifyTag    func(context.Context, string, string, string) error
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
	if options.verifyTag == nil {
		options.verifyTag = verifyRestoreTag
	}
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
		if err == nil && ref.kind == '@' {
			err = options.verifyTag(withProjectsRoot(ctx, root), canonical, name, pin.sha)
		}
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

// ls-remote peels tags to objects, which can be blobs or trees. Verify the
// exact object during resolution, without updating remote-tracking refs.
func verifyRestoreTag(ctx context.Context, canonicalPath, ref, sha string) error {
	canonical, err := openCanonicalRepository(canonicalPath)
	if err != nil {
		return err
	}
	defer canonical.close()
	run := func(ctx context.Context, args ...string) (string, error) {
		return gitCanonical(ctx, canonical, args...)
	}
	if err := fetchRestoreCommit(ctx, run, sha); err != nil {
		return fmt.Errorf("resolve %s: %w", ref, err)
	}
	return nil
}

// Inspect a possible idempotent retry before requiring a new session or
// writable task state. Create repeats discovery under its lock if it proceeds.
func inspectRestoreCheckout(ctx context.Context, ports createWorkflowPorts, policy userStorePolicy, home, canonicalPath, repository string, options CreateOptions) ([]CreateResult, error) {
	canonical, err := ports.openCanonical(canonicalPath)
	if err != nil {
		return nil, err
	}
	defer canonical.close()
	placement, err := ports.userPlacement(ctx, policy, options.ProjectsRoot, canonicalPath)
	if err != nil {
		return nil, err
	}
	predicted, err := ports.worktreePath(placement, options.Operation, repository)
	if err != nil {
		return nil, err
	}
	options.restore.path = predicted
	found, err := locateRestoreCheckout(ctx, canonical, home, options.Operation, repository, predicted)
	if err != nil || found == "" {
		return nil, err
	}
	options.restore.path = found
	// A checkout is visible before its creator publishes the Work Log.
	// Refuse a concurrent task operation rather than observe a partial restore.
	layout := wbhome.Layout{WorktreesRoot: filepath.Join(home, "worktrees")}
	locked, err := inspectLifecycleTaskLock(home, layout, options.Operation)
	if err != nil {
		return nil, fmt.Errorf("inspect restore task lock: %w", err)
	}
	if locked {
		return nil, fmt.Errorf("task %q is locked by another operation; retry once it finishes", options.Operation)
	}
	result := CreateResult{Repository: repository, CanonicalDir: canonicalPath, WorktreeDir: found, Base: options.Base}
	return checkExistingRestore(ctx, createPlan{canonical: canonical, result: result}, options, ports)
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

func checkExistingRestore(ctx context.Context, plan createPlan, options CreateOptions, ports createWorkflowPorts) ([]CreateResult, error) {
	pin := options.restore
	results, err := checkRestoredCheckout(ctx, plan.canonical, plan.result, pin.sha)
	if err != nil {
		return nil, err
	}
	branch := pin.upstream
	if branch == "" {
		base, err := fetchOriginBranchToPrivateRef(ctx, plan.result.Repository, options.Base,
			func(ctx context.Context, args ...string) (string, error) {
				if args[0] == "fetch" {
					args = append([]string{"fetch", "--refmap="}, args[1:]...)
				}
				return ports.git(ctx, plan.canonical, args...)
			}, nil)
		if err != nil {
			return nil, fmt.Errorf("verify lifecycle base for tag branch naming: %w", err)
		}
		branch, err = ports.deriveBranch(ctx, branchNamingOptions{
			Task: options.Operation, Canonical: plan.canonical, BaseRevision: base, Base: options.Base,
		})
		if err != nil {
			return nil, err
		}
	}
	exists, err := ports.branchExists(ctx, plan.canonical, branch)
	if err != nil {
		return nil, err
	}
	if exists {
		if err := checkRestoreBranch(ctx, ports, plan.canonical, branch, plan.result.WorktreeDir, pin.sha); err != nil {
			return nil, err
		}
	}
	return results, nil
}

func checkRestoreBranch(ctx context.Context, ports createWorkflowPorts, canonical *canonicalRepository, branch, checkout, sha string) error {
	occupied, path, err := ports.branchWorktree(ctx, canonical, branch)
	if err != nil {
		return err
	}
	if occupied && filepath.Clean(path) != filepath.Clean(checkout) {
		return fmt.Errorf("branch %q is already checked out at %s", branch, path)
	}
	tip, err := ports.git(ctx, canonical, "rev-parse", "--verify", "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if tip != sha {
		return fmt.Errorf("local branch %q has commit %s, expected %s", branch, tip, sha)
	}
	return nil
}

func prepareRestoreCommit(ctx context.Context, run originBranchGit, pin restorePin) error {
	if pin.upstream != "" {
		// Populate the normal remote-tracking ref when available. A PR
		// head can still be available after deletion of its named branch.
		_, _ = run(ctx, "fetch", "--no-tags", "--no-write-fetch-head", "origin", "refs/heads/"+pin.upstream)
	}
	return fetchRestoreCommit(ctx, run, pin.sha)
}

func fetchRestoreCommit(ctx context.Context, run originBranchGit, sha string) error {
	object := sha + "^{commit}"
	if commit, _ := run(ctx, "rev-parse", "--verify", object); commit == sha {
		return nil
	}
	if _, err := run(ctx, "fetch", "--no-tags", "--no-write-fetch-head", "--refmap=", "origin", sha); err != nil {
		return fmt.Errorf("fetch pinned commit %s: %w", sha, err)
	}
	if commit, _ := run(ctx, "rev-parse", "--verify", object); commit != sha {
		return fmt.Errorf("pinned object %s is not a commit", sha)
	}
	return nil
}

func configureRestoreUpstream(ctx context.Context, run originBranchGit, branch, upstream string) error {
	key := "branch." + branch
	config, err := run(ctx, "config", "--local", "--null", "--list")
	if err != nil {
		return err
	}
	var remotes []string
	hasMerge := false
	for entry := range strings.SplitSeq(config, "\x00") {
		name, value, _ := strings.Cut(entry, "\n")
		switch name {
		case key + ".remote":
			remotes = append(remotes, value)
		case key + ".merge":
			hasMerge = true
		}
	}
	if upstream == "" {
		if !hasMerge {
			return nil
		}
		_, err := run(ctx, "config", "--local", "--unset-all", key+".merge")
		return err
	}
	setRemote := len(remotes) != 1 || remotes[0] != "origin"
	if setRemote {
		if _, err := run(ctx, "config", "--local", "--replace-all", key+".remote", "origin"); err != nil {
			return err
		}
	}
	_, err = run(ctx, "config", "--local", "--replace-all", key+".merge", "refs/heads/"+upstream)
	if err != nil && setRemote {
		ctx, cancel := rollbackContext(ctx)
		defer cancel()
		return errors.Join(err, restorePreviousRemote(ctx, run, key+".remote", remotes))
	}
	return err
}

// Git changes one config key at a time. If setting merge fails, restore the
// remote key so a reused local branch retains its previous upstream.
func restorePreviousRemote(ctx context.Context, run originBranchGit, key string, remotes []string) error {
	if len(remotes) == 0 {
		_, err := run(ctx, "config", "--local", "--unset-all", key)
		return err
	}
	if _, err := run(ctx, "config", "--local", "--replace-all", key, remotes[0]); err != nil {
		return err
	}
	for _, remote := range remotes[1:] {
		if _, err := run(ctx, "config", "--local", "--add", key, remote); err != nil {
			return err
		}
	}
	return nil
}
