package worktrees

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeretire"
)

// Saved-head retirement removes only the LOCAL checkout and branch of work
// that already sits on origin. It proves the save, refuses anything the
// removal could lose, seals the Work Log like ordinary retirement and then
// hands off to the ordinary local removal and branch delete.
//
// Accepted limit: another process writing into the checkout while it is
// retired is not guarded against. The proofs run once, under the task lock.

// savedRefusalPrefix starts every saved-head retirement refusal.
const savedRefusalPrefix = "saved retirement refused: "

func savedRefusal(format string, args ...any) error {
	return fmt.Errorf(savedRefusalPrefix+format, args...)
}

// retireSavedCacheDirs are regenerable directories whose ignored contents do
// not block a saved retirement.
var retireSavedCacheDirs = map[string]bool{"node_modules": true, ".nx": true, "dist": true, "coverage": true, ".astro": true, ".codegraph": true}

// retireSavedPorts are the boundaries of one saved retirement.
type retireSavedPorts struct {
	// listFiles runs Git and returns stdout untrimmed, pathspecs literal.
	listFiles    func(ctx context.Context, dir string, args ...string) (string, error)
	readTerminal func(home, worktree string) (*workLogTerminalRecord, error)
	sealWorkLog  func(home, worktree, head string) error
	publishPin   func(context.Context, *RetireResult) error
	removeLocal  func(context.Context, *cleanupTaskHandle, ListResult, *RetireResult, func(string) error, string) error
	writeReport  func(RetireResult) error
}

func productionRetireSavedPorts() retireSavedPorts {
	return retireSavedPorts{
		listFiles:    retireGitRaw,
		readTerminal: readRetirementTerminal,
		sealWorkLog:  sealRetirementWorkLog,
		publishPin: func(ctx context.Context, result *RetireResult) error {
			return worktreeretire.PublishSource(ctx, result, retireTransactionPorts())
		},
		removeLocal: retireRemoveLocal,
		writeReport: writeRetireReport,
	}
}

// retireGitRaw returns Git's stdout byte for byte: the shared git wrapper
// trims whitespace, which would eat the leading space of the first name in a
// NUL-delimited listing. Every pathspec is literal, and replacement objects
// and grafts are ignored.
func retireGitRaw(ctx context.Context, dir string, args ...string) (string, error) {
	// Only -C names the directory, as before: a relative dir must not be
	// applied twice. Local replacement objects and grafts must not rewrite
	// ancestry.
	options := runner.RunOptions{Env: rawHistoryGitEnvironment(console.Env())}
	result, err := runner.New().RunOpts(ctx, "", options, "git", append([]string{"-C", dir, "--literal-pathspecs"}, args...)...)
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w", strings.Join(args, " "), dir, err)
	}
	return result.Stdout, nil
}

// rawHistoryGitEnvironment is the shared proof environment: local replacement
// refs and graft files never supply ancestry or object contents for retirement.
func rawHistoryGitEnvironment(environment []string) []string {
	return environmentWithValue(environmentWithValue(environment, "GIT_NO_REPLACE_OBJECTS", "1"), "GIT_GRAFT_FILE", os.DevNull)
}

// gitCanonicalRawHistory retains canonical descriptor/capability custody while
// applying the same raw-history policy as retireGitRaw. Output remains exact,
// including NUL-delimited paths; callers trim only scalar object IDs.
func gitCanonicalRawHistory(ctx context.Context, canonical *canonicalRepository, args ...string) (string, error) {
	output, err := runCanonicalGitBytes(ctx, canonical, SecureCanonicalGitHelperArgument, "canonical raw-history Git", func() []string { return rawHistoryGitEnvironment(secureHelperEnvironment(ctx)) }, args...)
	return string(output), err
}

// retireSaved retires one checkout whose work is saved on the remote.
func retireSaved(ctx context.Context, options RetireOptions, ports retireEntryPorts) (RetireResult, error) {
	root, err := ports.absoluteRoot(options.ProjectsRoot)
	if err != nil {
		return RetireResult{}, err
	}
	resolution, err := ports.resolve(root)
	if err != nil {
		return RetireResult{}, err
	}
	home := resolution.Write.Home
	inventory, err := ports.inventory(ctx, ListOptions{ProjectsRoot: root, Task: options.Task, Filter: options.Repository, Workers: 1, SkipBaseContainment: true})
	if err != nil {
		return RetireResult{}, err
	}
	inventory.Diagnostics = preservationDiagnostics(home, inventory.Diagnostics)
	entry, noCheckout, err := selectRetirementEntry(inventory, options)
	if err != nil {
		return RetireResult{}, err
	}
	if noCheckout {
		return RetireResult{}, savedRefusal("task %s has no checkout; a saved retirement does not resume, so delete a leftover local branch yourself", options.Task)
	}
	if options.RemoteOwnership == nil {
		return RetireResult{}, fmt.Errorf("retirement requires an authoritative remote owner check")
	}
	if err := options.RemoteOwnership(ctx, options.Task); err != nil {
		return RetireResult{}, fmt.Errorf("retirement remote owner check: %w", err)
	}
	if _, err := ports.checkCustody(ctx, root, home, entry); err != nil {
		return RetireResult{}, savedRefusal("the owner condition is not met: %w", err)
	}
	result := RetireResult{Version: 1, Task: entry.Task, Repository: entry.Repository,
		Worktree: entry.WorktreeDir, Canonical: entry.CanonicalDir, WorktreesRoot: lifecycleTaskLockRoot(home, wbhome.Layout{WorktreesRoot: entry.WorktreesRoot, Local: entry.Local}), Local: entry.Local,
		Branch: entry.Branch, Preserve: worktreeretire.PreserveSaved, LocalRetirementOnly: true, SourceSHA: entry.HeadSHA, Phase: "planned"}

	var task *cleanupTaskHandle
	if options.Apply {
		if task, err = ports.acquireTask(result.WorktreesRoot, options.Task); err != nil {
			return RetireResult{}, fmt.Errorf("acquire retirement task lock: %w", err)
		}
		defer task.close()
		defer func() { _ = task.lock.release() }()
		if err := ports.validateTask(task); err != nil {
			return RetireResult{}, err
		}
	}
	claim, projection, claimErr := ports.readClaim(home, entry.WorktreeDir)
	if claimErr != nil || claim.Task != entry.Task || claim.Repository != entry.Repository || claim.Branch != entry.Branch || claim.RunID == "" || claim.ClaimID == "" || projection.ClaimID != claim.ClaimID {
		return RetireResult{}, savedRefusal("cannot bind the saved ref to its exact work log claim")
	}
	result.RunID, result.EffortID, result.ClaimID = claim.RunID, claim.EffortID, claim.ClaimID
	result.RemoteOutcome, result.RemoteOwner, result.RemoteBase = "pending", claim.RunID, claim.Base
	if options.HandoffTo != "" {
		result.RemoteOutcome, result.RemoteOwner, result.HandoffReason = "handed_off", options.HandoffTo, options.HandoffReason
	}
	// A later run of the same task must not replace the only receipt for this head.
	id := sha256.Sum256([]byte(strings.Join([]string{result.Repository, result.Branch, result.RunID, result.ClaimID, result.SourceSHA}, "\x00")))
	result.ReportPath = strings.TrimSuffix(retireReportPath(home, result), ".json") + fmt.Sprintf(".saved-%x.json", id)
	// Retrying interrupted local removal cannot silently clear or transfer
	// the receiving owner's hold. Apply checks this under the task lock.
	previous, readErr := worktreeretire.ReadReportSnapshot(result.ReportPath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return RetireResult{}, savedRefusal("cannot check prior saved receipt: %w", readErr)
	}
	if prior := previous.Transaction; prior.RemoteOutcome == "handed_off" && (prior.RemoteOwner != options.HandoffTo || prior.HandoffReason != options.HandoffReason) {
		return RetireResult{}, savedRefusal("retry with the original --handoff-to and --handoff-reason for %q", prior.RemoteOwner)
	}
	if options.ContainedIn != "" && options.ContainedIn != result.Branch {
		result.OriginalRemoteSHA, err = ports.remoteSHA(ctx, entry.CanonicalDir, "origin", "refs/heads/"+entry.Branch)
		if err != nil {
			return RetireResult{}, savedRefusal("cannot establish the source branch head: %w", err)
		}
	}
	if result.SavedProofRef, result.SavedProofSHA, err = retireSavedProve(ctx, ports, options, entry); err != nil {
		return RetireResult{}, err
	}
	if err := retireSavedCheckLocal(ctx, ports, entry); err != nil {
		return RetireResult{}, err
	}
	if options.ContainedIn != "" {
		result.RetiredRef = worktreeretire.SavedRetiredRef(options.Now(), entry.Task, entry.HeadSHA)
		result.PinTagRef = "refs/tags/" + result.RetiredRef
	}
	if !options.Apply {
		return result, nil
	}
	saved := ports.saved
	if terminal, err := saved.readTerminal(home, entry.WorktreeDir); err != nil || terminal == nil || terminal.FinalCommit != entry.HeadSHA || terminal.Disposition != "retired" {
		if err := saved.sealWorkLog(home, entry.WorktreeDir, entry.HeadSHA); err != nil {
			return RetireResult{}, savedRefusal("the work log cannot be sealed: %w", err)
		}
	}
	if result.PinTagRef != "" {
		if err := saved.publishPin(ctx, &result); err != nil {
			return result, err
		}
	}
	// Do not publish an intent until sealing and pinning have succeeded.
	// The terminal already binds this run even if the final receipt write fails.
	result.Phase = "removing_local"
	if err := saved.writeReport(result); err != nil {
		return result, err
	}
	if err := saved.removeLocal(ctx, task, entry, &result, options.afterPhase, home); err != nil {
		return result, err
	}
	return result, saved.writeReport(result)
}

// retireSavedProve requires the exact head to be an ancestor of a freshly
// fetched remote ref: the branch's own origin branch, or --contained-in.
func retireSavedProve(ctx context.Context, ports retireEntryPorts, options RetireOptions, entry ListResult) (string, string, error) {
	target, hint := entry.Branch, "; name a remote branch that contains it with --contained-in"
	if options.ContainedIn != "" {
		target, hint = options.ContainedIn, ""
		if !validBranch(ctx, target) {
			return "", "", savedRefusal("--contained-in %q is not a valid branch name", options.ContainedIn)
		}
	}
	ref := "refs/heads/" + target
	sha, err := ports.remoteSHA(ctx, entry.CanonicalDir, "origin", ref)
	if err != nil {
		return "", "", savedRefusal("head %s is not proven saved: %w", shortSHA(entry.HeadSHA), err)
	}
	if sha == "" {
		return "", "", savedRefusal("head %s is not saved remotely: origin has no branch %s%s", shortSHA(entry.HeadSHA), target, hint)
	}
	if _, err := ports.git(ctx, entry.CanonicalDir, "fetch", "--no-tags", "origin", ref); err != nil {
		return "", "", savedRefusal("cannot fetch origin/%s: %w", target, err)
	}
	fetched, err := ports.git(ctx, entry.CanonicalDir, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", "", savedRefusal("cannot resolve the fetched origin/%s: %w", target, err)
	}
	if fetched != sha {
		return "", "", savedRefusal("origin/%s moved while it was fetched: observed %s, fetched %s", target, shortSHA(sha), shortSHA(fetched))
	}
	if _, err := ports.saved.listFiles(ctx, entry.CanonicalDir, "merge-base", "--is-ancestor", entry.HeadSHA, fetched); err != nil {
		return "", "", savedRefusal("head %s is not contained in the freshly fetched origin/%s at %s%s", shortSHA(entry.HeadSHA), target, shortSHA(fetched), hint)
	}
	return ref, fetched, nil
}

// retireSavedCheckLocal refuses everything the local removal could lose.
func retireSavedCheckLocal(ctx context.Context, ports retireEntryPorts, entry ListResult) error {
	stashes, err := ports.git(ctx, entry.WorktreeDir, "stash", "list", "--format=%gs")
	if err != nil {
		return savedRefusal("cannot list stash entries: %w", err)
	}
	for _, subject := range strings.Split(stashes, "\n") {
		if strings.HasPrefix(subject, "WIP on "+entry.Branch+":") || strings.HasPrefix(subject, "On "+entry.Branch+":") {
			return savedRefusal("a stash entry was created on this branch and would be lost: %q; apply or drop it first", subject)
		}
	}
	listing, err := ports.saved.listFiles(ctx, entry.CanonicalDir, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return savedRefusal("cannot list worktrees: %w", err)
	}
	holder := ""
	for _, line := range strings.Split(listing, "\x00") {
		if strings.HasPrefix(line, "worktree ") {
			holder = strings.TrimPrefix(line, "worktree ")
		}
		if line == "branch refs/heads/"+entry.Branch && holder != entry.WorktreeDir {
			return savedRefusal("branch %s is also checked out at %s", entry.Branch, holder)
		}
	}
	return retireSavedCleanProof(ctx, ports.saved.listFiles, entry.WorktreeDir)
}

// retireSavedCleanProof proves the checkout holds nothing only it has: no
// tracked change, no index entry that hides one, no populated submodule, no
// untracked file, and no ignored file outside a cache directory. A cache
// root must be a real directory with no tracked entry. It reads raw
// NUL-delimited Git output.
func retireSavedCleanProof(ctx context.Context, list func(context.Context, string, ...string) (string, error), worktree string) error {
	listed := func(args ...string) ([]string, error) {
		output, err := list(ctx, worktree, args...)
		if err != nil {
			return nil, savedRefusal("cannot inspect the checkout: %w", err)
		}
		return strings.Split(output, "\x00"), nil
	}
	changed, err := listed("diff", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return err
	}
	if names := retireSavedNames(changed); names != "" {
		return savedRefusal("the checkout has tracked changes: %s", names)
	}
	flags, err := listed("ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	for _, record := range flags {
		// "<tag> <path>": a lowercase tag is assume-unchanged, S skip-worktree.
		if len(record) > 2 && (record[0] == 'S' || record[0] >= 'a' && record[0] <= 'z') {
			return savedRefusal("the index hides changes (assume-unchanged or skip-worktree) for: %s", record[2:])
		}
	}
	submodules, err := list(ctx, worktree, "submodule", "status")
	if err != nil {
		return savedRefusal("cannot inspect submodules: %w", err)
	}
	for _, line := range strings.Split(submodules, "\n") {
		if line != "" && line[0] != '-' {
			return savedRefusal("the checkout has a populated submodule: %s", strings.TrimSpace(line))
		}
	}
	untracked, err := listed("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	var blocking []string
	for _, path := range untracked {
		if path != "" && !retireSavedKnownLocalPath(path) {
			blocking = append(blocking, path)
		}
	}
	ignored, err := listed("ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return err
	}
	roots := map[string]bool{}
	top := len(ignored)
	for index := 0; index < len(ignored); index++ {
		path := ignored[index]
		root, inCache := retireCacheRoot(path)
		switch {
		case path == "" || retireSavedKnownLocalPath(path):
		case inCache:
			roots[root] = true
		case strings.HasSuffix(path, "/") && index < top:
			// A collapsed ignored directory hides its files: list them.
			inner, err := listed("ls-files", "--others", "--ignored", "--exclude-standard", "-z", "--", path)
			if err != nil {
				return err
			}
			ignored = append(ignored, inner...)
		default:
			blocking = append(blocking, path)
		}
	}
	if len(blocking) != 0 {
		sort.Strings(blocking)
		return savedRefusal("the checkout has untracked or ignored files outside the cache directories: %s", strings.Join(blocking, ", "))
	}
	for root := range roots {
		if info, err := os.Lstat(filepath.Join(worktree, filepath.FromSlash(root))); err != nil || !info.IsDir() {
			return savedRefusal("%s is named like a cache directory but is not a real directory", root)
		}
		held, err := listed("ls-files", "-z", "--", root)
		if err != nil {
			return err
		}
		if names := retireSavedNames(held); names != "" {
			return savedRefusal("cache directory %s holds tracked files: %s", root, names)
		}
	}
	return nil
}

// retireCacheRoot returns the path up to and including its first cache
// directory component, ignoring a collapsed directory's trailing slash.
func retireCacheRoot(path string) (string, bool) {
	segments := strings.Split(strings.TrimSuffix(path, "/"), "/")
	for index, segment := range segments {
		if retireSavedCacheDirs[segment] {
			return strings.Join(segments[:index+1], "/"), true
		}
	}
	return "", false
}

// retireSavedKnownLocalPath is the allowance retireCheckIgnored makes for
// WB's own checkout metadata.
func retireSavedKnownLocalPath(path string) bool {
	return path == ".worktree.md" || path == ".wb-worklog.json" || strings.HasPrefix(path, ".wb/local/") || strings.HasPrefix(path, ".wb-worklog/")
}

func retireSavedNames(entries []string) string {
	var names []string
	for _, name := range entries {
		if name != "" {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}
