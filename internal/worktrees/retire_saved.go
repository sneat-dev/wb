package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/session"
	unix "github.com/sneat-dev/wb/internal/unixcompat"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreepolicy"
	"github.com/sneat-dev/wb/internal/worktreeretire"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

// savedRefusalPrefix starts every saved-head retirement refusal; the rest of
// the message names the one unmet condition.
const savedRefusalPrefix = "saved retirement refused: "

func savedRefusal(format string, args ...any) error {
	return fmt.Errorf(savedRefusalPrefix+format, args...)
}

// retireSavedPorts are the boundaries only saved-head retirement crosses. They
// are scoped to one call so every refusal is testable without real Git.
type retireSavedPorts struct {
	checkCustody retireCustodyCheck
	cacheDirs    func() ([]string, error)
	verifyCaches func(worktree string, relatives []string) error
	listFiles    func(ctx context.Context, dir string, args ...string) (string, error)
	readTerminal func(home, worktree string) (*workLogTerminalRecord, error)
	sealWorkLog  func(home, worktree, head string) error
	checkpoint   func(ctx context.Context, worktree, task, head string) error
	publishPin   func(context.Context, *RetireResult) error
	writeReport  func(RetireResult) error
	// quarantine renames the held checkout to a WB-owned name beside it and
	// returns that name; restore moves it back; captureLocal copies its
	// .wb/local into the receipt's private directory; discard deletes the
	// quarantined tree and prunes its registration; finish removes the
	// parent and local branch.
	quarantine   func(held *cleanupWorktreeHandle) (string, error)
	restore      func(held *cleanupWorktreeHandle, name string) error
	captureLocal func(source, destination string) (string, error)
	discard      func(ctx context.Context, held *cleanupWorktreeHandle, name, canonical string) error
	finish       func(ctx context.Context, held *cleanupWorktreeHandle, result *RetireResult, afterPhase func(string) error) error
}

func productionRetireSavedPorts() retireSavedPorts {
	return retireSavedPorts{
		checkCustody: retireCheckSavedCustody,
		cacheDirs:    configuredRetireCacheDirs,
		verifyCaches: retireCacheDirs,
		listFiles:    retireGitRaw,
		readTerminal: readRetirementTerminal,
		sealWorkLog:  sealRetirementWorkLog,
		checkpoint:   retirePushVerifiedCheckpoint,
		publishPin: func(ctx context.Context, result *RetireResult) error {
			return worktreeretire.PublishSource(ctx, result, retireTransactionPorts())
		},
		writeReport:  writeRetireReport,
		quarantine:   retireQuarantineCheckout,
		restore:      retireRestoreCheckout,
		captureLocal: retireCaptureLocalLog,
		discard:      retireDiscardQuarantined,
		finish:       retireSavedFinishLocal,
	}
}

// configuredRetireCacheDirs reads worktrees.cache_dirs from the machine-local
// user policy and falls back to the documented defaults.
func configuredRetireCacheDirs() ([]string, error) {
	config, found, path, err := configuredUserWorktreesConfig()
	if err != nil {
		return nil, fmt.Errorf("read worktrees config %s: %w", path, err)
	}
	if found && config.Worktrees.CacheDirs != nil {
		return append([]string(nil), *config.Worktrees.CacheDirs...), nil
	}
	return worktreepolicy.DefaultCacheDirs(), nil
}

// retirePushVerifiedCheckpoint pushes refs/wb/checkpoints/<task> at the exact
// head and then reads the ref back from origin: a push that reported success
// is not the proof, the observed remote ref is.
func retirePushVerifiedCheckpoint(ctx context.Context, worktree, task, head string) error {
	return retirePushVerifiedCheckpointWith(ctx, worktree, task, head, PushRemoteCheckpoint, retireRemoteSHA)
}

func retirePushVerifiedCheckpointWith(ctx context.Context, worktree, task, head string,
	push func(context.Context, PushRemoteCheckpointOptions) (RemoteCheckpointResult, error),
	observe func(context.Context, string, string, string) (string, error)) error {
	pushed, err := push(ctx, PushRemoteCheckpointOptions{Root: worktree, Task: task, HeadSHA: head})
	if err != nil {
		return err
	}
	observed, err := observe(ctx, worktree, "origin", pushed.Ref)
	if err != nil {
		return err
	}
	if observed != head {
		return fmt.Errorf("remote checkpoint %s holds %q, not %s", pushed.Ref, observed, head)
	}
	return nil
}

// retireGitRaw runs Git and returns its stdout byte for byte. The shared git
// wrapper trims whitespace, which would eat the leading space of the first
// name in a NUL-delimited file listing. Every pathspec is literal.
func retireGitRaw(ctx context.Context, dir string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "--literal-pathspecs"}, args...)...)
	command.Env = console.Env()
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w", strings.Join(args, " "), dir, err)
	}
	return string(output), nil
}

// retireCacheDirs requires every cache root to be a real directory. Each
// component is opened relative to a descriptor of the checkout with
// O_NOFOLLOW|O_DIRECTORY, so a symlinked ancestor is refused instead of
// followed, and a regular file or link named like a cache is untracked work.
// Nothing is deleted here: the ignored files go with the checkout when Git
// removes it.
func retireCacheDirs(worktree string, relatives []string) error {
	root, err := openAbsoluteDirectoryNoFollow(worktree, false)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, relative := range relatives {
		if err := retireCacheDirAt(root, relative); err != nil {
			return err
		}
	}
	return nil
}

func retireCacheDirAt(root *os.File, relative string) error {
	clean := filepath.ToSlash(filepath.Clean(relative))
	if filepath.IsAbs(relative) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return fmt.Errorf("cache directory %q is outside the checkout", relative)
	}
	segments := strings.Split(clean, "/")
	parent := root
	for _, segment := range segments[:len(segments)-1] {
		next, err := openDirectoryAtNoFollow(int(parent.Fd()), segment, segment, "open cache ancestor "+segment, "")
		if parent != root {
			_ = parent.Close()
		}
		if err != nil {
			return fmt.Errorf("cache directory %q has a missing, symlinked or non-directory ancestor: %w", relative, err)
		}
		parent = next
	}
	if parent != root {
		defer func() { _ = parent.Close() }()
	}
	var stat unix.Stat_t
	if err := unix.Fstatat(int(parent.Fd()), segments[len(segments)-1], &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return savedRefusal("%q is a file or link named like a cache directory, so it is untracked work and is not discarded", relative)
	}
	return nil
}

// retireCheckSavedCustody is the owner condition of saved-head retirement:
// the invoking session owns the checkout, or the recorded owner provably
// exited. Every other observation refuses exactly as ordinary retirement does.
func retireCheckSavedCustody(ctx context.Context, projectsRoot, home string, entry ListResult) (retireCustodyFence, error) {
	ports := productionRetireCustodyPorts()
	ports.allowExitedOwner = true
	ports.ownerExited = retireSessionProvablyExited
	return retireCheckCustodyWith(ctx, projectsRoot, home, entry, ports)
}

// retireSessionProvablyExited reports whether the registered session is
// recorded as gone: its process no longer exists, or is a zombie (#1022).
func retireSessionProvablyExited(home, sessionID string) (bool, error) {
	return retireSessionProvablyExitedWith(home, sessionID, session.List)
}

// retireSavedCacheSet returns the configured cache directory names as a set.
func retireSavedCacheSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// retireCacheRoot returns the worktree-relative path up to and including the
// first cache directory component of path, and whether there is one. A
// trailing slash (a collapsed directory entry) is ignored.
func retireCacheRoot(path string, caches map[string]bool) (string, bool) {
	segments := strings.Split(strings.TrimSuffix(path, "/"), "/")
	for index, segment := range segments {
		if caches[segment] {
			return strings.Join(segments[:index+1], "/"), true
		}
	}
	return "", false
}

// retireSavedCleanProof proves the checkout is clean apart from ignored files
// inside cache directories: no tracked change, no untracked file, and no
// ignored file outside a cache root. It reads raw NUL-delimited Git output
// with literal pathspecs, and refuses a cache root that holds a tracked entry.
// It returns the cache roots; Git's own worktree removal discards them.
func retireSavedCleanProof(ctx context.Context, list func(context.Context, string, ...string) (string, error), worktree string, cacheDirs []string) ([]string, error) {
	caches := retireSavedCacheSet(cacheDirs)
	tracked, err := list(ctx, worktree, "diff", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return nil, savedRefusal("cannot inspect tracked changes: %w", err)
	}
	if names := retireSavedPathList(tracked); names != "" {
		return nil, savedRefusal("the checkout has tracked changes: %s", names)
	}
	flags, err := list(ctx, worktree, "ls-files", "-v", "-z")
	if err != nil {
		return nil, savedRefusal("cannot inspect index flags: %w", err)
	}
	var hidden []string
	for _, record := range strings.Split(flags, "\x00") {
		// "<tag> <path>": a lowercase tag is assume-unchanged, S is
		// skip-worktree. Both make Git trust the index over the file.
		if len(record) > 2 && (record[0] == 'S' || record[0] >= 'a' && record[0] <= 'z') {
			hidden = append(hidden, record[2:])
		}
	}
	if len(hidden) != 0 {
		return nil, savedRefusal("the index hides changes (assume-unchanged or skip-worktree) for: %s", strings.Join(hidden, ", "))
	}
	roots := map[string]bool{}
	var blocking []string
	// place files one path as known WB metadata, an ignored path inside a
	// cache root, or a blocker.
	place := func(path string, ignored bool) {
		if path == "" || retireSavedKnownLocalPath(path) {
			return
		}
		if root, ok := retireCacheRoot(path, caches); ok && ignored {
			roots[root] = true
			return
		}
		blocking = append(blocking, path)
	}
	untracked, err := list(ctx, worktree, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, savedRefusal("cannot inspect untracked files: %w", err)
	}
	for _, path := range strings.Split(untracked, "\x00") {
		place(path, false)
	}
	ignored, err := list(ctx, worktree, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, savedRefusal("cannot inspect ignored files: %w", err)
	}
	for _, path := range strings.Split(ignored, "\x00") {
		_, inCache := retireCacheRoot(path, caches)
		if !strings.HasSuffix(path, "/") || inCache || retireSavedKnownLocalPath(path) {
			place(path, true)
			continue
		}
		// A collapsed ignored directory hides its files: list them so WB's own
		// metadata is recognised and anything else is named exactly.
		inner, err := list(ctx, worktree, "ls-files", "--others", "--ignored", "--exclude-standard", "-z", "--", path)
		if err != nil {
			return nil, savedRefusal("cannot inspect ignored files: %w", err)
		}
		for _, file := range strings.Split(inner, "\x00") {
			place(file, true)
		}
	}
	if len(blocking) != 0 {
		sort.Strings(blocking)
		return nil, savedRefusal("the checkout has untracked or ignored files outside the cache directories: %s", strings.Join(blocking, ", "))
	}
	sorted := make([]string, 0, len(roots))
	for root := range roots {
		sorted = append(sorted, root)
	}
	sort.Strings(sorted)
	for _, root := range sorted {
		held, err := list(ctx, worktree, "ls-files", "-z", "--", root)
		if err != nil {
			return nil, savedRefusal("cannot inspect tracked files in %s: %w", root, err)
		}
		if names := retireSavedPathList(held); names != "" {
			return nil, savedRefusal("cache directory %s holds tracked files, which would be lost: %s", root, names)
		}
	}
	return sorted, nil
}

// retireSavedProveQuarantined proves the quarantined checkout again, ignored
// files included, and copies its local Work Log into the receipt's private
// directory. Nothing can have been written to it by path since the rename.
func retireSavedProveQuarantined(ctx context.Context, ports retireEntryPorts, entry ListResult, quarantined string, cacheDirs []string, result *RetireResult) error {
	if head, err := ports.git(ctx, quarantined, "rev-parse", "HEAD"); err != nil || head != entry.HeadSHA {
		return savedRefusal("the quarantined checkout is not at %s: %w", shortSHA(entry.HeadSHA), errors.Join(err, fmt.Errorf("HEAD is %q", head)))
	}
	if err := retireSavedProveClean(ctx, ports.saved, quarantined, cacheDirs); err != nil {
		return err
	}
	destination := strings.TrimSuffix(result.ReportPath, ".json") + ".local"
	// A copy left by an earlier refused attempt is ours to replace.
	_ = os.RemoveAll(destination)
	digest, err := ports.saved.captureLocal(filepath.Join(quarantined, ".wb", "local"), destination)
	if err != nil {
		return savedRefusal("cannot preserve the local Work Log: %w", err)
	}
	if digest != "" {
		result.LocalLogDir, result.LocalLogDigest = destination, digest
	}
	return ports.saved.writeReport(*result)
}

// retireSavedProveClean runs the clean proof and requires every cache root it
// found to be a real directory.
func retireSavedProveClean(ctx context.Context, ports retireSavedPorts, worktree string, cacheDirs []string) error {
	roots, err := retireSavedCleanProof(ctx, ports.listFiles, worktree, cacheDirs)
	if err != nil {
		return err
	}
	return ports.verifyCaches(worktree, roots)
}

// retireSavedKnownLocalPath is the same allowance retireCheckIgnored makes for
// WB's own checkout metadata.
func retireSavedKnownLocalPath(path string) bool {
	return path == ".worktree.md" || path == ".wb-worklog.json" || strings.HasPrefix(path, ".wb/local/") || strings.HasPrefix(path, ".wb-worklog/")
}

func retireSavedPathList(nulSeparated string) string {
	var paths []string
	for _, path := range strings.Split(nulSeparated, "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return strings.Join(paths, ", ")
}

// retireSavedCheckStash refuses while any stash entry was created from this
// worktree's branch. Stashes live in the repository shared by every worktree,
// and their subject names the branch they were made on.
func retireSavedCheckStash(ctx context.Context, gitRun func(context.Context, string, ...string) (string, error), entry ListResult) error {
	output, err := gitRun(ctx, entry.WorktreeDir, "stash", "list", "--format=%gs")
	if err != nil {
		return savedRefusal("cannot list stash entries: %w", err)
	}
	for _, subject := range strings.Split(output, "\n") {
		if strings.HasPrefix(subject, "WIP on "+entry.Branch+":") || strings.HasPrefix(subject, "On "+entry.Branch+":") {
			return savedRefusal("stash entry created from this worktree would be lost: %q; apply or drop it first", subject)
		}
	}
	return nil
}

type retireSavedProof struct {
	ref string
	sha string
}

// retireSavedProve requires the exact head to be reachable from a freshly
// fetched remote ref: the branch's own origin branch, or the one named with
// --contained-in. WB never searches other branches.
func retireSavedProve(ctx context.Context, ports retireEntryPorts, options RetireOptions, entry ListResult) (retireSavedProof, error) {
	target := entry.Branch
	hint := "; name a remote branch that contains it with --contained-in"
	if options.ContainedIn != "" {
		target, hint = options.ContainedIn, ""
		if !validBranch(ctx, target) {
			return retireSavedProof{}, savedRefusal("--contained-in %q is not a valid branch name", options.ContainedIn)
		}
	}
	ref := "refs/heads/" + target
	sha, err := retireSavedContain(ctx, ports.remoteSHA, ports.git, entry.CanonicalDir, entry.HeadSHA, ref, hint)
	if err != nil {
		return retireSavedProof{}, err
	}
	return retireSavedProof{ref: ref, sha: sha}, nil
}

// retireSavedContain observes origin's ref, fetches it, and requires the
// commit the fetch actually wrote to equal that observation before testing
// ancestry against it: a ref force-pushed between the two steps cannot be
// proven by a commit that merely already exists locally.
func retireSavedContain(ctx context.Context, remoteSHA func(context.Context, string, string, string) (string, error),
	gitRun func(context.Context, string, ...string) (string, error), canonical, head, ref, hint string) (string, error) {
	target := strings.TrimPrefix(ref, "refs/heads/")
	sha, err := remoteSHA(ctx, canonical, "origin", ref)
	if err != nil {
		return "", savedRefusal("head %s is not proven saved: %w", shortSHA(head), err)
	}
	if sha == "" {
		return "", savedRefusal("head %s is not saved remotely: origin has no branch %s%s", shortSHA(head), target, hint)
	}
	if _, err := gitRun(ctx, canonical, "fetch", "--no-tags", "origin", ref); err != nil {
		return "", savedRefusal("cannot fetch origin/%s: %w", target, err)
	}
	fetched, err := gitRun(ctx, canonical, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return "", savedRefusal("cannot resolve the fetched origin/%s: %w", target, err)
	}
	if fetched != sha {
		return "", savedRefusal("origin/%s moved while it was fetched: observed %s, fetched %s", target, shortSHA(sha), shortSHA(fetched))
	}
	if _, err := gitRun(ctx, canonical, "merge-base", "--is-ancestor", head, fetched); err != nil {
		return "", savedRefusal("head %s is not contained in the freshly fetched origin/%s at %s%s", shortSHA(head), target, shortSHA(fetched), hint)
	}
	return fetched, nil
}

// retireSavedSeal satisfies the Work Log condition: the log is already sealed
// at the exact head (as `wb worktree end` leaves it), WB seals it now, or the
// head is pushed as the checkpoint ref and read back from origin.
func retireSavedSeal(ctx context.Context, ports retireSavedPorts, home string, entry ListResult) (string, error) {
	if terminal, err := ports.readTerminal(home, entry.WorktreeDir); err == nil && terminal != nil && terminal.FinalCommit == entry.HeadSHA {
		return worktreeretire.SavedLogTerminal, nil
	}
	sealErr := ports.sealWorkLog(home, entry.WorktreeDir, entry.HeadSHA)
	if sealErr == nil {
		return worktreeretire.SavedLogTerminal, nil
	}
	if err := ports.checkpoint(ctx, entry.WorktreeDir, entry.Task, entry.HeadSHA); err != nil {
		return "", savedRefusal("the work log is not sealed (%v) and was not pushed as the checkpoint ref (%v)", sealErr, err)
	}
	return worktreeretire.SavedLogCheckpoint, nil
}

// corroborateSavedReceipt binds a prior saved receipt to the checkout in front
// of us before a retry adopts it.
func corroborateSavedReceipt(prior, planned RetireResult) error {
	if prior.Preserve != worktreeretire.PreserveSaved || prior.Phase == "complete" ||
		prior.Task != planned.Task || prior.Repository != planned.Repository || prior.Worktree != planned.Worktree ||
		prior.Canonical != planned.Canonical || prior.WorktreesRoot != planned.WorktreesRoot || prior.Branch != planned.Branch ||
		prior.SourceSHA != planned.SourceSHA || prior.SavedProofRef != planned.SavedProofRef ||
		prior.ClaimID != planned.ClaimID || prior.EffortID != planned.EffortID || prior.RunID != planned.RunID ||
		(prior.PinTagRef != "") != (planned.PinTagRef != "") {
		return fmt.Errorf("retirement receipt conflicts with current checkout")
	}
	return nil
}

// retireSaved retires one checkout whose work is saved on the remote: it
// removes the worktree and its local branch and keeps the remote branch and
// every pull request. Nothing is committed, archived or deleted remotely.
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
	inventory, err := ports.inventory(ctx, ListOptions{ProjectsRoot: root, Task: options.Task, Filter: options.Repository, Workers: 1})
	if err != nil {
		return RetireResult{}, err
	}
	inventory.Diagnostics = preservationDiagnostics(home, inventory.Diagnostics)
	entry, resumeRemoved, err := selectRetirementEntry(inventory, options)
	if err != nil {
		return RetireResult{}, err
	}
	if resumeRemoved {
		return retireResumeRemoved(ctx, home, options)
	}
	saved := ports.saved
	fence, err := saved.checkCustody(ctx, root, home, entry)
	if err != nil {
		return RetireResult{}, savedRefusal("the owner condition is not met: %w", err)
	}
	if options.RemoteOwnership == nil {
		return RetireResult{}, fmt.Errorf("retirement requires an authoritative remote owner check")
	}
	if err := options.RemoteOwnership(ctx, options.Task); err != nil {
		return RetireResult{}, fmt.Errorf("retirement remote owner preflight: %w", err)
	}
	proof, err := retireSavedProve(ctx, ports, options, entry)
	if err != nil {
		return RetireResult{}, err
	}
	if err := retireSavedCheckStash(ctx, ports.git, entry); err != nil {
		return RetireResult{}, err
	}
	claim, projection, err := ports.readClaim(home, entry.WorktreeDir)
	if err != nil {
		return RetireResult{}, savedRefusal("the work log is not readable: %w", err)
	}
	if claim.Task != entry.Task || claim.Repository != entry.Repository || claim.Branch != entry.Branch || projection.ClaimID != claim.ClaimID {
		return RetireResult{}, fmt.Errorf("work log claim does not bind the selected checkout")
	}
	cacheDirs, err := saved.cacheDirs()
	if err != nil {
		return RetireResult{}, err
	}
	if err := retireSavedProveClean(ctx, saved, entry.WorktreeDir, cacheDirs); err != nil {
		return RetireResult{}, err
	}
	result := RetireResult{Version: 1, Task: entry.Task, Repository: entry.Repository,
		Worktree: entry.WorktreeDir, Canonical: entry.CanonicalDir, WorktreesRoot: lifecycleTaskLockRoot(home, wbhome.Layout{WorktreesRoot: entry.WorktreesRoot, Local: entry.Local}), Local: entry.Local,
		Branch: entry.Branch, Preserve: worktreeretire.PreserveSaved, SourceSHA: entry.HeadSHA,
		ClaimID: claim.ClaimID, EffortID: claim.EffortID, RunID: claim.RunID, Phase: "planned",
		SavedProofRef: proof.ref, SavedProofSHA: proof.sha}
	result.RetiredRef = worktreeretire.SavedRetiredRef(options.Now(), entry.Task, entry.HeadSHA)
	if options.ContainedIn != "" {
		result.PinTagRef = "refs/tags/" + result.RetiredRef
	}
	result.ReportPath = retireReportPath(home, result)
	if !options.Apply {
		return result, nil
	}
	prior, priorErr := ports.readReport(result.ReportPath)
	if priorErr != nil && !errors.Is(priorErr, os.ErrNotExist) {
		return RetireResult{}, priorErr
	}
	if priorErr == nil {
		if err := corroborateSavedReceipt(prior, result); err != nil {
			return RetireResult{}, err
		}
		result = prior
	}
	task, err := ports.acquireTask(result.WorktreesRoot, options.Task)
	if err != nil {
		return RetireResult{}, fmt.Errorf("acquire retirement task lock: %w", err)
	}
	defer task.close()
	defer func() { _ = task.lock.release() }()
	if err := ports.validateTask(task); err != nil {
		return RetireResult{}, err
	}
	if err := options.RemoteOwnership(ctx, options.Task); err != nil {
		return RetireResult{}, fmt.Errorf("retirement remote owner recheck: %w", err)
	}
	held, err := ports.openWorktree(task, CleanupResult{ListResult: entry})
	if err != nil {
		return RetireResult{}, err
	}
	defer held.close()
	if err := ports.validateHeld(held); err != nil {
		return RetireResult{}, err
	}
	if entry.Owners, err = ports.ownerViews(entry.WorktreeDir); err != nil {
		return RetireResult{}, err
	}
	lockedFence, err := saved.checkCustody(ctx, root, home, entry)
	if err != nil {
		return RetireResult{}, savedRefusal("the owner condition is not met: %w", err)
	}
	if !fence.same(lockedFence) {
		return RetireResult{}, fmt.Errorf("retirement custody changed while acquiring the checkout lock")
	}
	if current, err := ports.git(ctx, entry.WorktreeDir, "rev-parse", "HEAD"); err != nil || current != entry.HeadSHA {
		return RetireResult{}, fmt.Errorf("checkout HEAD changed before retirement")
	}
	if branch, err := ports.git(ctx, entry.WorktreeDir, "branch", "--show-current"); err != nil || branch != entry.Branch {
		return RetireResult{}, fmt.Errorf("checkout branch changed before retirement")
	}
	// Re-prove everything that can change after the first observation, now
	// that this task holds the checkout.
	if proof, err = retireSavedProve(ctx, ports, options, entry); err != nil {
		return RetireResult{}, err
	}
	if err := retireSavedCheckStash(ctx, ports.git, entry); err != nil {
		return RetireResult{}, err
	}
	if err := retireSavedProveClean(ctx, saved, entry.WorktreeDir, cacheDirs); err != nil {
		return RetireResult{}, err
	}
	result.SavedProofSHA = proof.sha
	result.Phase = worktreeretire.SavedPhaseVerified
	if err := saved.writeReport(result); err != nil {
		return result, err
	}
	if result.PinTagRef != "" {
		if err := saved.publishPin(ctx, &result); err != nil {
			return result, err
		}
		result.Phase = worktreeretire.SavedPhasePinned
		if err := saved.writeReport(result); err != nil {
			return result, err
		}
	}
	logProof, err := retireSavedSeal(ctx, saved, home, entry)
	if err != nil {
		return result, err
	}
	result.SavedLogProof = logProof
	result.Phase = worktreeretire.SavedPhaseSealed
	if err := saved.writeReport(result); err != nil {
		return result, err
	}
	if options.afterPhase != nil {
		if err := options.afterPhase(result.Phase); err != nil {
			return result, err
		}
	}
	if err := options.RemoteOwnership(ctx, options.Task); err != nil {
		return result, fmt.Errorf("retirement remote owner final recheck: %w", err)
	}
	// The destructive boundary: re-read the owners and their liveness from
	// the journal (the inventory's copy is stale by now), prove the save and
	// the cleanliness again, and only then let Git remove the checkout.
	if entry.Owners, err = ports.ownerViews(entry.WorktreeDir); err != nil {
		return result, err
	}
	finalFence, err := saved.checkCustody(ctx, root, home, entry)
	if err != nil {
		return result, savedRefusal("the owner condition is not met: %w", err)
	}
	if !fence.same(finalFence) {
		return result, fmt.Errorf("retirement custody changed before deletion")
	}
	if _, err := retireSavedProve(ctx, ports, options, entry); err != nil {
		return result, err
	}
	if err := retireSavedCheckStash(ctx, ports.git, entry); err != nil {
		return result, err
	}
	if err := retireSavedProveClean(ctx, saved, entry.WorktreeDir, cacheDirs); err != nil {
		return result, err
	}
	// Close the window between the proofs above and the deletion: after the
	// last proof, move the held checkout out of its path so nothing can be
	// created in it by name, prove it again where it now stands, and only
	// then delete it. Unproven content is never deleted.
	if options.afterPhase != nil {
		if err := options.afterPhase("quarantine_ready"); err != nil {
			return result, err
		}
	}
	name, err := saved.quarantine(held)
	if err != nil {
		return result, err
	}
	quarantined := filepath.Join(held.parentPath, name)
	if err := retireSavedProveQuarantined(ctx, ports, entry, quarantined, cacheDirs, &result); err != nil {
		if restoreErr := saved.restore(held, name); restoreErr != nil {
			return result, fmt.Errorf("%w; the checkout is left in quarantine at %s (restore failed: %v)", err, quarantined, restoreErr)
		}
		return result, err
	}
	if err := saved.discard(ctx, held, name, entry.CanonicalDir); err != nil {
		return result, fmt.Errorf("discard the proven checkout in quarantine at %s: %w", quarantined, err)
	}
	if err := saved.finish(ctx, held, &result, options.afterPhase); err != nil {
		return result, err
	}
	if err := saved.writeReport(result); err != nil {
		return result, err
	}
	return result, nil
}

// retireResumeSavedRemoved finishes a saved retirement whose checkout is gone
// but whose local branch may remain. It trusts only the receipt and exact refs.
func retireResumeSavedRemoved(ctx context.Context, home string, options RetireOptions, result RetireResult, ports retireRemovedPorts) (RetireResult, error) {
	if err := ports.validateSavedClaim(home, result); err != nil {
		return result, err
	}
	task, err := ports.acquireTask(result.WorktreesRoot, result.Task)
	if err != nil {
		return result, err
	}
	defer task.close()
	defer func() { _ = task.lock.release() }()
	if err := ports.validateTask(task); err != nil {
		return result, err
	}
	if options.RemoteOwnership == nil {
		return result, fmt.Errorf("retirement requires an authoritative remote owner check")
	}
	if err := options.RemoteOwnership(ctx, options.Task); err != nil {
		return result, fmt.Errorf("retirement remote owner recheck: %w", err)
	}
	if _, err := ports.lstat(result.Worktree); !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("checkout path still exists or cannot be inspected: %w", err)
	}
	registered, err := ports.git(ctx, result.Canonical, "worktree", "list", "--porcelain")
	if err != nil {
		return result, err
	}
	if strings.Contains(registered, "worktree "+result.Worktree+"\n") {
		return result, fmt.Errorf("checkout is still registered")
	}
	canonical, err := ports.openCanonical(result.Canonical)
	if err != nil {
		return result, err
	}
	defer canonical.close()
	if exists, err := ports.branchExists(ctx, result.Canonical, result.Branch); err != nil {
		return result, err
	} else if exists {
		if sha, err := ports.git(ctx, result.Canonical, "rev-parse", "refs/heads/"+result.Branch); err != nil || sha != result.SourceSHA {
			return result, fmt.Errorf("local source branch changed: %w", err)
		}
		if err := retireSavedResumeProof(ctx, result, ports); err != nil {
			return result, err
		}
		if err := retireBranchNotCheckedOut(ctx, ports.git, result.Canonical, result.Branch); err != nil {
			return result, err
		}
		if err := ports.deleteBranch(ctx, canonical, result); err != nil {
			return result, err
		}
	}
	result.Phase = "complete"
	if err := ports.writeReport(result); err != nil {
		return result, err
	}
	return result, nil
}

// retireValidateSavedRemovedClaim binds a saved receipt to its immutable
// claim. The receipt names the Work Log alternative that authorized the
// retirement: a terminal sealing exactly the saved head, which must still be
// there, or the checkpoint ref, which the remote proof checks instead (an
// older immutable terminal may legitimately exist beside it).
// Unlike an archived retirement any disposition is accepted, because
// `wb worktree end` seals logs too.
func retireValidateSavedRemovedClaim(home string, result RetireResult) error {
	return retireValidateSavedRemovedClaimWith(home, result, retireSavedClaimPorts{
		openRun:      openWorkLogRun,
		readClaim:    readWorkLogClaimAt,
		readTerminal: readWorkLogTerminalAt,
	})
}

type retireSavedClaimPorts struct {
	openRun      func(home, effort, run string, create bool) (*os.File, string, error)
	readClaim    func(*os.File, string) (workLogClaim, error)
	readTerminal func(*os.File, string) (workLogTerminalRecord, error)
}

func retireValidateSavedRemovedClaimWith(home string, result RetireResult, ports retireSavedClaimPorts) error {
	run, _, err := ports.openRun(home, result.EffortID, result.RunID, false)
	if err != nil {
		return err
	}
	defer func() { _ = run.Close() }()
	claim, err := ports.readClaim(run, result.ClaimID)
	if err != nil {
		return err
	}
	if claim.Task != result.Task || claim.Repository != result.Repository || claim.Branch != result.Branch || claim.ClaimID != result.ClaimID || claim.EffortID != result.EffortID || claim.RunID != result.RunID || filepath.Clean(claim.Worktree) != filepath.Clean(result.Worktree) {
		return fmt.Errorf("retirement receipt conflicts with immutable Work Log claim")
	}
	if result.SavedLogProof == worktreeretire.SavedLogCheckpoint {
		return nil
	}
	terminal, err := ports.readTerminal(run, result.ClaimID)
	if err != nil {
		return err
	}
	if terminal.FinalCommit != result.SourceSHA {
		return fmt.Errorf("retirement receipt conflicts with immutable Work Log terminal")
	}
	return nil
}

// retireSessionProvablyExitedWith finds the one registered session with the
// ID and reports whether it is recorded as gone. An unknown, ambiguous or
// unlisted session is never proof.
func retireSessionProvablyExitedWith(home, sessionID string, list func(string) ([]session.View, error)) (bool, error) {
	views, err := list(filepath.Join(home, session.DirName))
	if err != nil {
		return false, err
	}
	matches, gone := 0, false
	for _, view := range views {
		if view.WBSessionID == sessionID {
			matches++
			gone = view.State == session.StateGone
		}
	}
	return matches == 1 && gone, nil
}

// retireSavedResumeProof renews, before the local branch is deleted, one of
// the guarantees the original retirement relied on: the pin tag at the exact
// head, the checkpoint ref at it, or the saving branch still containing it.
func retireSavedResumeProof(ctx context.Context, result RetireResult, ports retireRemovedPorts) error {
	remoteSHA := ports.remote.RemoteSHA
	if result.SavedLogProof == worktreeretire.SavedLogCheckpoint {
		// The Work Log alternative that authorized this retirement was the
		// checkpoint ref, so that same ref must still hold the head.
		checkpoint, err := CheckpointRemoteRef(result.Task)
		if err != nil {
			return err
		}
		if sha, err := remoteSHA(ctx, result.Canonical, "origin", checkpoint); err != nil || sha != result.SourceSHA {
			return savedRefusal("checkpoint ref %s no longer holds %s: %w", checkpoint, shortSHA(result.SourceSHA), errors.Join(err, fmt.Errorf("observed %q", sha)))
		}
	}
	refs := []string{}
	if result.PinTagRef != "" {
		refs = append(refs, result.PinTagRef)
	}
	if checkpoint, err := CheckpointRemoteRef(result.Task); err == nil {
		refs = append(refs, checkpoint)
	}
	for _, ref := range refs {
		if sha, err := remoteSHA(ctx, result.Canonical, "origin", ref); err == nil && sha == result.SourceSHA {
			return nil
		}
	}
	_, err := retireSavedContain(ctx, remoteSHA, ports.git, result.Canonical, result.SourceSHA, result.SavedProofRef, "")
	return err
}

// retireQuarantineCheckout renames the held checkout beside itself under a
// WB-owned name. The move is no-replace, and it refuses unless the entry is
// still the very directory held (same device and inode) before and after.
func retireQuarantineCheckout(held *cleanupWorktreeHandle) (string, error) {
	leaf := filepath.Base(held.worktreePath)
	name := ".wb-retiring-" + leaf + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	moved, err := worktreesecure.MoveExpectedDirectoryNoReplace(held.parent, leaf, held.parent, name, held.worktree, renameNoReplace, nil)
	if moved != nil {
		_ = moved.Close()
	}
	if err != nil {
		return "", fmt.Errorf("quarantine the checkout: %w", err)
	}
	return name, nil
}

// retireRestoreCheckout moves a quarantined checkout back to its own path.
func retireRestoreCheckout(held *cleanupWorktreeHandle, name string) error {
	return renameNoReplace(int(held.parent.Fd()), name, int(held.parent.Fd()), filepath.Base(held.worktreePath))
}

// retireCaptureLocalLog copies a checkout's .wb/local into destination and
// returns the SHA-256 over its sorted "path digest" lines. A checkout without
// one has nothing to preserve: the digest is empty.
func retireCaptureLocalLog(source, destination string) (string, error) {
	hashes := map[string]string{}
	err := worktreeretire.CaptureTree(source, destination, func(string) bool { return true }, hashes, "local")
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	paths := make([]string, 0, len(hashes))
	for path := range hashes {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	digest := sha256.New()
	for _, path := range paths {
		_, _ = fmt.Fprintf(digest, "%s %s\n", path, hashes[path])
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// retireDiscardQuarantined deletes the proven quarantined tree without
// following links and prunes the checkout's now-dangling registration.
func retireDiscardQuarantined(ctx context.Context, held *cleanupWorktreeHandle, name, canonical string) error {
	if err := retireRemoveTreeAt(held.parent, name); err != nil {
		return err
	}
	_, err := git(ctx, canonical, "worktree", "prune")
	return err
}

// retireRemoveTreeAt deletes one directory tree entry by entry through
// descriptors, never following a link: a symlink is unlinked as a link.
func retireRemoveTreeAt(parent *os.File, name string) error {
	directory, err := openDirectoryAtNoFollow(int(parent.Fd()), name, name, "open directory "+name, "")
	if err != nil {
		return err
	}
	// A listing error leaves entries behind and the final rmdir then fails.
	children, _ := directory.Readdirnames(-1)
	for _, child := range children {
		if unix.Unlinkat(int(directory.Fd()), child, 0) == nil {
			continue
		}
		if err := retireRemoveTreeAt(directory, child); err != nil {
			_ = directory.Close()
			return err
		}
	}
	_ = directory.Close()
	return unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR)
}

// retireSavedFinishLocal completes a saved retirement once the checkout is
// gone: the branch is deleted only if no registered checkout holds it.
func retireSavedFinishLocal(ctx context.Context, held *cleanupWorktreeHandle, result *RetireResult, afterPhase func(string) error) error {
	return retireSavedFinishLocalWith(ctx, held, result, afterPhase, productionRetireLocalRemovalPorts(), git)
}

func retireSavedFinishLocalWith(ctx context.Context, held *cleanupWorktreeHandle, result *RetireResult, afterPhase func(string) error,
	ports retireLocalRemovalPorts, gitRun func(context.Context, string, ...string) (string, error)) error {
	canonical, err := ports.openCanonical(result.Canonical)
	if err != nil {
		return err
	}
	defer canonical.close()
	if afterPhase != nil {
		if err := afterPhase("worktree_removed"); err != nil {
			return err
		}
	}
	if err := retireBranchNotCheckedOut(ctx, gitRun, result.Canonical, result.Branch); err != nil {
		return err
	}
	if err := ports.deleteBranch(ctx, canonical, *result); err != nil {
		return err
	}
	if err := ports.removeParent(held); err != nil {
		return err
	}
	result.Phase = "complete"
	return nil
}
