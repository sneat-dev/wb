package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/sneat-dev/wb/internal/console"
	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/gitremote"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreebranches"
	"github.com/sneat-dev/wb/internal/worktreeproof"
	"github.com/sneat-dev/wb/internal/worktreeretire"
)

// discardClaim names the Work Log claim a discard seals.
type discardClaim struct {
	EffortID string `json:"effort_id"`
	RunID    string `json:"run_id"`
	ClaimID  string `json:"claim_id"`
	// Task and Branch are what the claim must name: a claim of another task,
	// or one whose recorded creation branch is not the checkout's live
	// branch, refuses before anything is deleted.
	Task   string `json:"task,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Sealed says a terminal "discarded" record at the bound head already
	// exists, so only an interrupted earlier apply is being finished.
	Sealed bool `json:"sealed,omitempty"`
}

type discardPorts struct {
	resolve   func(string) (wbhome.Resolution, error)
	inventory func(context.Context, string, string) (ListOutcome, error)
	journal   func(string, string) (*discardJournal, error)
	completed func(string, string) bool
	scratch   func() (string, error)
	removeAll func(string)
	// git runs a read-only Git command and returns its raw stdout.
	git      func(context.Context, string, []string, ...string) (string, error)
	openPRs  func(context.Context, string, string, string) ([]int, error)
	workLog  func(string, ListResult) (discardClaim, error)
	terminal func(string, string, discardClaim, string) (discardClaim, error)
	lockHeld func(string, wbhome.Layout, string) (bool, error)
	acquire  func(string, string) (*discardLock, error)
	mutate   discardMutations
	write    func(string, string, []byte, bool) error
	readlink func(string) (string, error)
}

func productionDiscardPorts() discardPorts {
	return discardPorts{
		resolve: wbhome.Resolve, inventory: discardInventory, journal: readDiscardJournal,
		completed: discardCompleted, scratch: discardScratch, removeAll: func(path string) { _ = os.RemoveAll(path) },
		git: discardGit, openPRs: discardOpenPullRequests, workLog: discardWorkLogClaim(readWorkLogProjectionForReadOnlyClaim, discardTerminalState, corroborateWorkLogProjection),
		terminal: discardTerminalState, lockHeld: inspectLifecycleTaskLock, acquire: acquireDiscardLock,
		mutate: productionDiscardMutations(), write: discardWriteFile, readlink: os.Readlink,
	}
}

// discardInventory lists the task's checkouts without housekeeping writes
// and without the network evidence a cleanup gathers.
func discardInventory(ctx context.Context, projectsRoot, task string) (ListOutcome, error) {
	return ListWithDiagnostics(ctx, ListOptions{
		ProjectsRoot: projectsRoot, Task: task, IncludeDetached: true,
		ownershipOnly: true, readOnly: true,
	})
}

// discardGit runs one Git read. It takes no optional locks, so a status
// never refreshes the index, and ignores replacement objects and grafts.
func discardGit(ctx context.Context, dir string, environment []string, args ...string) (string, error) {
	options := runner.RunOptions{Env: append(rawHistoryGitEnvironment(console.Env()), environment...)}
	result, err := runner.New().RunOpts(ctx, "", options, "git", append([]string{"--no-optional-locks", "-C", dir}, args...)...)
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w", strings.Join(args, " "), dir, err)
	}
	return result.Stdout, nil
}

func discardScratch() (string, error) {
	directory, err := os.MkdirTemp("", "wb-discard-objects-")
	if err != nil {
		return "", err
	}
	return directory, nil
}

// discardMember is one repository of the task: a live checkout from the
// inventory, or one an interrupted apply already removed, from its journal.
type discardMember struct {
	ListResult
	lockRoot string
	gone     bool
	journal  *discardJournalMember
}

func discardMembers(ctx context.Context, ports discardPorts, resolution wbhome.Resolution, projectsRoot, task string) ([]discardMember, []ListDiagnostic, error) {
	home := resolution.Write.Home
	listed, err := ports.inventory(ctx, projectsRoot, task)
	if err != nil {
		return nil, nil, err
	}
	journal, err := ports.journal(home, task)
	if err != nil {
		return nil, nil, err
	}
	var members []discardMember
	live := map[string]bool{}
	for _, entry := range listed.Results {
		if entry.Task != task {
			continue
		}
		layout := abortResultLayout(resolution, entry)
		member := discardMember{ListResult: entry, lockRoot: lifecycleTaskLockRoot(home, layout)}
		if journal != nil {
			// A sealed member is a finished run's; a live checkout at its path
			// is a new generation of the task.
			if recorded := journal.member(entry.Repository, entry.WorktreeDir); recorded != nil && !recorded.Sealed {
				member.journal = recorded
			}
		}
		live[filepath.Clean(entry.WorktreeDir)] = true
		members = append(members, member)
	}
	if journal != nil {
		for index := range journal.Members {
			recorded := &journal.Members[index]
			if live[filepath.Clean(recorded.Worktree)] || recorded.Sealed {
				continue
			}
			members = append(members, discardMember{ListResult: ListResult{
				Task: task, Repository: recorded.Repository, CanonicalDir: recorded.Canonical,
				WorktreeDir: recorded.Worktree, WorktreesRoot: recorded.WorktreesRoot,
				Branch: recorded.Branch, Base: recorded.Base, HeadSHA: recorded.HeadSHA,
			}, lockRoot: recorded.LockRoot, gone: true, journal: recorded})
		}
	}
	var diagnostics []ListDiagnostic
	for _, diagnostic := range listed.Diagnostics {
		if diagnostic.Task == task {
			diagnostics = append(diagnostics, diagnostic)
		}
	}
	sort.SliceStable(members, func(i, j int) bool {
		if members[i].Repository != members[j].Repository {
			return members[i].Repository < members[j].Repository
		}
		return members[i].WorktreeDir < members[j].WorktreeDir
	})
	return members, diagnostics, nil
}

// gatherDiscardEvidence reads what discarding one repository would delete.
// It writes nothing outside scratch: Git reads take no optional locks and
// the base fetch and merge-tree write only into a private object directory.
func gatherDiscardEvidence(ctx context.Context, ports discardPorts, home, scratch string, options DiscardOptions, member discardMember) (DiscardEvidence, error) {
	evidence := DiscardEvidence{
		Repository: member.Repository, Canonical: member.CanonicalDir, Worktree: member.WorktreeDir,
		Branch: member.Branch, Base: member.Base, HeadSHA: member.HeadSHA, CheckoutGone: member.gone,
		WorktreeGone: member.gone, worktreesRoot: member.WorktreesRoot, lockRoot: member.lockRoot, entry: member.ListResult,
	}
	if refusal := discardIdentityRefusal(member, options.Task); refusal != "" {
		evidence.Refusal = refusal
		return evidence, nil
	}
	held, err := ports.lockHeld(home, wbhome.Layout{WorktreesRoot: member.WorktreesRoot, Local: member.Local}, options.Task)
	if err != nil {
		return evidence, fmt.Errorf("inspect the task lock: %w", err)
	}
	if held && !options.underLock {
		evidence.LockNote = "a task lock is present; --apply reclaims it only after proving the process that held it is dead"
	}
	registry, err := ports.git(ctx, member.CanonicalDir, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return evidence, fmt.Errorf("list the canonical clone's checkouts: %w", err)
	}
	checkouts := parseDiscardCheckouts(registry)
	if refusal := discardCheckoutRefusal(member, checkouts); refusal != "" {
		evidence.Refusal = refusal
		return evidence, nil
	}
	if !member.gone {
		if refusal, err := discardNestedRefusal(member.WorktreeDir, checkouts); err != nil || refusal != "" {
			evidence.Refusal = refusal
			return evidence, err
		}
	}
	if member.Branch != "" {
		local, symref, err := discardLocalBranch(ctx, ports, member.CanonicalDir, member.Branch)
		if err != nil {
			return evidence, err
		}
		if symref != "" {
			evidence.Refusal = fmt.Sprintf("refs/heads/%s is a symbolic ref to %s; discard deletes only a plain branch", member.Branch, symref)
			return evidence, nil
		}
		if member.gone {
			evidence.LocalBranchSHA = local
		}
	}
	remoteURL, err := discardOriginURL(ctx, ports, options.ProjectsRoot, member.CanonicalDir, member.Repository)
	if err != nil {
		evidence.Refusal = err.Error()
		return evidence, nil
	}
	evidence.RemoteURL = remoteURL
	if refusal, err := discardProtectedRefusal(ctx, ports, member, remoteURL, checkouts); err != nil || refusal != "" {
		evidence.Refusal = refusal
		return evidence, err
	}
	if member.gone {
		evidence.recorded = member.journal
		if err := discardGoneMemberState(ctx, ports, home, options.Task, member, &evidence); err != nil || evidence.Refusal != "" {
			return evidence, err
		}
	} else {
		claim, err := ports.workLog(home, member.ListResult)
		if err != nil {
			evidence.Refusal = "the Work Log claim cannot be sealed: " + err.Error()
			return evidence, nil
		}
		evidence.claim = claim
		if member.journal != nil && member.journal.Claim.ClaimID != claim.ClaimID {
			member.journal = nil // an earlier generation's interrupted run
		}
		evidence.recorded = member.journal
		if err := discardDirtyEvidence(ctx, ports, member.WorktreeDir, &evidence); err != nil {
			return evidence, err
		}
	}
	evidence.WorkLogClaim = evidence.claim.ClaimID
	if member.Branch != "" {
		if err := discardRemoteEvidence(ctx, ports, member, &evidence); err != nil || evidence.Refusal != "" {
			return evidence, err
		}
	}
	if err := discardBaseEvidence(ctx, ports, scratch, member, &evidence); err != nil {
		return evidence, err
	}
	if options.KeepTag {
		if err := planDiscardTag(ctx, ports, options, &evidence); err != nil {
			return evidence, err
		}
	}
	return evidence, nil
}

// discardIdentityRefusal accepts only a checkout WB created for this task
// under its task directory. Adopted external checkouts are refused outright.
func discardIdentityRefusal(member discardMember, task string) string {
	switch {
	case member.CanonicalDir == "" || member.WorktreeDir == "" || member.WorktreesRoot == "":
		return "the task holds only a reservation, not a checkout; nothing here is a discard's to delete"
	case member.External:
		return "the checkout was adopted from outside WB; discard deletes only checkouts WB created for the task"
	case filepath.Clean(member.WorktreeDir) == filepath.Clean(member.CanonicalDir):
		return "the checkout is the canonical clone"
	}
	taskRoot := filepath.Join(member.WorktreesRoot, task) + string(filepath.Separator)
	if !strings.HasPrefix(filepath.Clean(member.WorktreeDir)+string(filepath.Separator), taskRoot) {
		return fmt.Sprintf("the checkout %s is not under the task directory %s", member.WorktreeDir, taskRoot)
	}
	return ""
}

// discardCheckout is one entry of `git worktree list --porcelain`.
type discardCheckout struct {
	path   string
	branch string
	locked bool
}

func parseDiscardCheckouts(porcelain string) []discardCheckout {
	var checkouts []discardCheckout
	for _, block := range strings.Split(strings.TrimSpace(porcelain), "\n\n") {
		var checkout discardCheckout
		for _, line := range strings.Split(block, "\n") {
			key, value, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				checkout.path = value
			case "branch":
				checkout.branch = strings.TrimPrefix(value, "refs/heads/")
			case "locked":
				checkout.locked = true
			}
		}
		if checkout.path != "" {
			checkouts = append(checkouts, checkout)
		}
	}
	return checkouts
}

func sameDiscardPath(left, right string) bool {
	if resolved, err := filepath.EvalSymlinks(left); err == nil {
		left = resolved
	}
	if resolved, err := filepath.EvalSymlinks(right); err == nil {
		right = resolved
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

// discardCheckoutRefusal refuses the primary worktree, a locked checkout,
// a residue directory Git no longer registers, and a branch another
// checkout holds.
func discardCheckoutRefusal(member discardMember, checkouts []discardCheckout) string {
	registered := false
	for index, checkout := range checkouts {
		same := sameDiscardPath(checkout.path, member.WorktreeDir)
		switch {
		case same && index == 0:
			return "the checkout is the canonical clone's primary worktree"
		case same && checkout.locked:
			return "Git has the checkout locked (git worktree lock); unlock it first"
		case same:
			registered = true
		case member.Branch != "" && checkout.branch == member.Branch:
			return fmt.Sprintf("branch %s is also checked out at %s", member.Branch, checkout.path)
		}
	}
	if member.gone {
		if registered {
			return "an interrupted discard recorded the checkout as removed, but Git still registers it; inspect it by hand"
		}
		if _, err := os.Lstat(member.WorktreeDir); err == nil {
			return fmt.Sprintf("%s still exists but Git no longer registers it; inspect and remove it by hand", member.WorktreeDir)
		}
		return ""
	}
	if !registered {
		return "Git does not register the checkout in its canonical clone"
	}
	if _, err := os.Lstat(filepath.Join(gitAdminDirectoryFor(member.WorktreeDir), "index.lock")); err == nil {
		return "the checkout has a Git index.lock; another Git process may be running in it"
	}
	return ""
}

// gitAdminDirectoryFor names a linked checkout's private Git directory from
// its .git file, falling back to the checkout's own .git directory.
func gitAdminDirectoryFor(worktree string) string {
	content, err := os.ReadFile(filepath.Join(worktree, ".git"))
	if err != nil {
		return filepath.Join(worktree, ".git")
	}
	directory := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(content)), "gitdir:"))
	if !filepath.IsAbs(directory) {
		directory = filepath.Join(worktree, directory)
	}
	return directory
}

// discardOriginURL is the one URL a discard reads from and pushes to: the
// push destination must be a single URL, equal to the single fetch URL, and
// it must identify the task's recorded owner/repository.
func discardOriginURL(ctx context.Context, ports discardPorts, projectsRoot, canonical, repository string) (string, error) {
	configured, err := ports.git(ctx, canonical, nil, "config", "--null", "--get-regexp", `^remote\.origin\.(url|pushurl)$`)
	if err != nil {
		return "", fmt.Errorf("origin is not configured: %v", err)
	}
	fetches, pushes := 0, 0
	for _, record := range strings.Split(strings.TrimSuffix(configured, "\x00"), "\x00") {
		key, _, _ := strings.Cut(record, "\n")
		switch key {
		case "remote.origin.url":
			fetches++
		case "remote.origin.pushurl":
			pushes++
		}
	}
	if fetches != 1 || pushes > 1 {
		return "", fmt.Errorf("origin configures %d fetch and %d push URLs; a discard needs exactly one destination", fetches, pushes)
	}
	var effective []string
	for _, args := range [][]string{{"remote", "get-url", "--all", "origin"}, {"remote", "get-url", "--push", "--all", "origin"}} {
		raw, err := ports.git(ctx, canonical, nil, args...)
		if err != nil {
			return "", fmt.Errorf("read origin: %v", err)
		}
		lines := strings.Fields(raw)
		if len(lines) != 1 {
			return "", fmt.Errorf("origin resolves to %d URLs; a discard needs exactly one destination", len(lines))
		}
		effective = append(effective, lines[0])
	}
	if effective[0] != effective[1] {
		return "", fmt.Errorf("origin pushes to %s but fetches from %s; a discard needs one destination", effective[1], effective[0])
	}
	remote, err := gitremote.Parse(effective[1])
	if err != nil || !strings.EqualFold(remote.Identity.Repository, repository) {
		return "", fmt.Errorf("origin %s does not identify %s", effective[1], repository)
	}
	// A host-qualified canonical clone names its forge; a two-level clone
	// names none, so only owner/repository can be compared there.
	host, _, _, err := canonicalCoordinates(projectsRoot, canonical)
	if err != nil {
		return "", fmt.Errorf("locate the canonical clone's forge: %v", err)
	}
	if host != "" && !strings.EqualFold(remote.Identity.Host(), host) {
		return "", fmt.Errorf("origin %s is not on %s, the forge the canonical clone %s names", effective[1], host, canonical)
	}
	config, err := ports.git(ctx, canonical, nil, "config", "--null", "--list")
	if err != nil {
		return "", fmt.Errorf("read the Git configuration: %v", err)
	}
	if refusal := discardRewriteRefusal(config, effective[1]); refusal != "" {
		return "", errors.New(refusal)
	}
	return effective[1], nil
}

// discardRewriteRefusal names configuration, in any scope Git reads, under
// which a push of the validated literal URL would go elsewhere: a
// url.<base>.insteadOf or pushInsteadOf rule whose prefix matches it, or a
// remote whose name is that URL or looks like one (contains ':' or '/'),
// since Git resolves a push argument naming a configured remote through
// that remote's own pushurl.
func discardRewriteRefusal(config, url string) string {
	for _, record := range strings.Split(config, "\x00") {
		key, value, _ := strings.Cut(record, "\n")
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "remote.") && strings.Count(key, ".") >= 2 {
			name := key[len("remote."):strings.LastIndex(key, ".")]
			if name == url || strings.ContainsAny(name, ":/") {
				return fmt.Sprintf("Git configuration defines a remote named %q, which Git would use instead of the literal URL %s; rename or remove that remote first", name, url)
			}
			continue
		}
		if !strings.HasPrefix(lower, "url.") || !strings.HasSuffix(lower, ".insteadof") && !strings.HasSuffix(lower, ".pushinsteadof") {
			continue
		}
		if strings.HasPrefix(url, value) {
			return fmt.Sprintf("Git configuration %s=%s rewrites %s, so a push would not reach the validated origin; remove the rule first", key, value, url)
		}
	}
	return ""
}

// discardProtectedRefusal refuses the recorded base, origin's default
// branch, WB's protected branch names and the canonical clone's HEAD.
func discardProtectedRefusal(ctx context.Context, ports discardPorts, member discardMember, remoteURL string, checkouts []discardCheckout) (string, error) {
	if member.Branch == "" {
		return "", nil
	}
	symref, err := ports.git(ctx, member.CanonicalDir, nil, "ls-remote", "--symref", remoteURL, "HEAD")
	if err != nil {
		return "", fmt.Errorf("read origin's default branch: %w", err)
	}
	defaultBranch, err := worktreeproof.ParseRemoteDefaultBranch(symref, func(branch string) bool { return validBranch(ctx, branch) })
	if err != nil {
		return "", fmt.Errorf("read origin's default branch: %w", err)
	}
	if member.Branch == defaultBranch {
		return fmt.Sprintf("branch %s is origin's default branch", member.Branch), nil
	}
	canonicalHEAD := ""
	if len(checkouts) != 0 {
		canonicalHEAD = checkouts[0].branch
	}
	if worktreebranches.IsProtectedBranch(member.Branch, member.Base, canonicalHEAD) {
		return fmt.Sprintf("branch %s %s", member.Branch, worktreebranches.ProtectedEvidence(member.Branch, member.Base, canonicalHEAD)), nil
	}
	return "", nil
}

// discardGoneMemberState reads what an interrupted apply left of a
// repository whose checkout it already removed.
func discardGoneMemberState(ctx context.Context, ports discardPorts, home, task string, member discardMember, evidence *DiscardEvidence) error {
	if member.Branch != "" {
		if evidence.LocalBranchSHA != "" && member.journal.BranchDeleted {
			evidence.Refusal = fmt.Sprintf("local branch %s exists again at %s after an earlier run of this discard deleted it; whoever recreated it owns it, so delete it by hand if it should go, then rerun", member.Branch, evidence.LocalBranchSHA)
			return nil
		}
		if evidence.LocalBranchSHA != "" && evidence.LocalBranchSHA != member.HeadSHA {
			evidence.Refusal = fmt.Sprintf("local branch %s moved from %s to %s after its checkout was removed", member.Branch, member.HeadSHA, evidence.LocalBranchSHA)
			return nil
		}
	}
	expected := member.journal.Claim
	expected.Task, expected.Branch = task, member.Branch
	claim, err := ports.terminal(home, member.WorktreeDir, expected, member.HeadSHA)
	if err != nil {
		evidence.Refusal = "the Work Log claim cannot be sealed: " + err.Error()
		return nil
	}
	evidence.claim = claim
	return nil
}

// discardLocalBranch reads exactly refs/heads/<branch>: its object, and the
// ref it points to when it is symbolic. A missing branch reads as empty.
func discardLocalBranch(ctx context.Context, ports discardPorts, canonical, branch string) (string, string, error) {
	ref := "refs/heads/" + branch
	listing, err := ports.git(ctx, canonical, nil, discardLocalBranchArgs(ref)...)
	if err != nil {
		return "", "", fmt.Errorf("read local branch %s: %w", branch, err)
	}
	object, symref := parseDiscardLocalBranch(listing, ref)
	return object, symref, nil
}

func discardLocalBranchArgs(ref string) []string {
	return []string{"for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", ref}
}

// parseDiscardLocalBranch takes the exact ref's line of a for-each-ref
// listing, never a ref nested under it.
func parseDiscardLocalBranch(listing, ref string) (string, string) {
	for _, line := range strings.Split(listing, "\n") {
		if fields := strings.Split(line, "\x00"); len(fields) == 3 && fields[0] == ref {
			return fields[1], fields[2]
		}
	}
	return "", ""
}

func discardDirtyEvidence(ctx context.Context, ports discardPorts, worktree string, evidence *DiscardEvidence) error {
	status, err := ports.git(ctx, worktree, nil, "--literal-pathspecs", "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored")
	if err != nil {
		return fmt.Errorf("list dirty files: %w", err)
	}
	dirty, ignored, entries := discardStatusPaths(status)
	evidence.DirtyCount, evidence.IgnoredCount = len(dirty), len(ignored)
	evidence.DirtyFiles = dirty[:min(len(dirty), discardNameCap)]
	evidence.IgnoredFiles = ignored[:min(len(ignored), discardNameCap)]
	digest, err := discardContentDigest(ctx, ports, worktree, entries)
	if err != nil {
		return err
	}
	evidence.ContentDigest = digest
	return nil
}

// discardStatusPaths parses `git status --porcelain=v1 -z --ignored` into
// dirty and ignored paths, dropping WB's own checkout metadata, and returns
// every record with its status code for the content digest.
func discardStatusPaths(status string) ([]string, []string, []discardStatusEntry) {
	var dirty, ignored []string
	var entries []discardStatusEntry
	records := strings.Split(status, "\x00")
	for index := 0; index < len(records); index++ {
		record := records[index]
		if len(record) < 4 {
			continue
		}
		if record[0] == 'R' || record[0] == 'C' {
			index++ // the next record is the rename or copy source
		}
		path := record[3:]
		switch {
		case retireSavedKnownLocalPath(strings.TrimSuffix(path, "/")):
		case record[:2] == "!!":
			ignored = append(ignored, path)
			entries = append(entries, discardStatusEntry{code: record[:2], path: path})
		default:
			dirty = append(dirty, path)
			entries = append(entries, discardStatusEntry{code: record[:2], path: path})
		}
	}
	sort.Strings(dirty)
	sort.Strings(ignored)
	return dirty, ignored, entries
}

// discardRemoteEvidence reads the remote branch at the bound URL and the
// pull requests that deleting it would orphan.
func discardRemoteEvidence(ctx context.Context, ports discardPorts, member discardMember, evidence *DiscardEvidence) error {
	ref := "refs/heads/" + member.Branch
	listing, err := ports.git(ctx, member.CanonicalDir, nil, "ls-remote", evidence.RemoteURL, ref)
	if err != nil {
		return fmt.Errorf("inspect origin/%s: %w", member.Branch, err)
	}
	for _, line := range strings.Split(listing, "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[1] == ref {
			evidence.RemoteSHA = fields[0]
		}
	}
	if evidence.RemoteSHA == "" {
		return nil
	}
	if member.journal != nil && member.journal.RemoteDeleted {
		// The lease cannot tell two generations of a ref at one SHA apart.
		evidence.Refusal = fmt.Sprintf("origin/%s exists again at %s after an earlier run of this discard deleted it; whoever recreated it owns it, so delete it by hand if it should go, then rerun", member.Branch, evidence.RemoteSHA)
		return nil
	}
	directory := member.WorktreeDir
	if member.gone {
		directory = member.CanonicalDir
	}
	pulls, err := ports.openPRs(ctx, directory, member.Repository, member.Branch)
	if err != nil {
		return fmt.Errorf("inspect open pull requests: %w", err)
	}
	evidence.OpenPullRequests = pulls
	if len(pulls) != 0 {
		evidence.Refusal = discardPullRequestRefusal(member.Branch, pulls)
	}
	return nil
}

func discardPullRequestRefusal(branch string, pulls []int) string {
	return fmt.Sprintf("branch %s has open pull request(s) %s; close them first, then rerun", branch, formatPullRequestNumbers(pulls))
}

// discardBaseEvidence reads origin/<base> and measures the head against
// it. Objects it fetches or merge-tree writes stay in a private object
// directory that borrows the canonical clone's objects.
func discardBaseEvidence(ctx context.Context, ports discardPorts, scratch string, member discardMember, evidence *DiscardEvidence) error {
	ref := "refs/heads/" + member.Base
	listing, err := ports.git(ctx, member.CanonicalDir, nil, "ls-remote", evidence.RemoteURL, ref)
	if err != nil {
		return fmt.Errorf("read origin/%s: %w", member.Base, err)
	}
	for _, line := range strings.Split(listing, "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && fields[1] == ref {
			evidence.BaseSHA = fields[0]
		}
	}
	if evidence.BaseSHA == "" {
		evidence.Containment = "unknown: origin/" + member.Base + " does not exist"
		return nil
	}
	common, err := ports.git(ctx, member.CanonicalDir, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return fmt.Errorf("locate the canonical clone's objects: %w", err)
	}
	objects := filepath.Join(scratch, strconv.Itoa(len(evidence.Repository))+"-"+strings.ReplaceAll(evidence.Repository, "/", "_"), "objects")
	if err := os.MkdirAll(filepath.Join(objects, "pack"), 0o700); err != nil {
		return fmt.Errorf("create a private object directory: %w", err)
	}
	isolated := []string{"GIT_OBJECT_DIRECTORY=" + objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(strings.TrimSpace(common), "objects")}
	if _, err := ports.git(ctx, member.CanonicalDir, isolated, "cat-file", "-e", evidence.BaseSHA+"^{commit}"); err != nil {
		if _, err := ports.git(ctx, member.CanonicalDir, isolated, "-c", "gc.auto=0", "-c", "maintenance.auto=false",
			"fetch", "--no-write-fetch-head", "--no-tags", "--no-recurse-submodules", evidence.RemoteURL, ref); err != nil {
			return fmt.Errorf("fetch origin/%s: %w", member.Base, err)
		}
		if _, err := ports.git(ctx, member.CanonicalDir, isolated, "cat-file", "-e", evidence.BaseSHA+"^{commit}"); err != nil {
			evidence.Containment = "unknown: origin/" + member.Base + " moved while it was read"
			return nil
		}
	}
	count, err := ports.git(ctx, member.CanonicalDir, isolated, "rev-list", "--count", evidence.BaseSHA+".."+member.HeadSHA)
	if err != nil {
		return fmt.Errorf("count commits not in origin/%s: %w", member.Base, err)
	}
	evidence.UnmergedCommits, _ = strconv.Atoi(strings.TrimSpace(count))
	merged, mergeErr := ports.git(ctx, member.CanonicalDir, isolated, "merge-tree", "--write-tree", "--no-messages", evidence.BaseSHA, member.HeadSHA)
	target, targetErr := ports.git(ctx, member.CanonicalDir, isolated, "rev-parse", evidence.BaseSHA+"^{tree}")
	// A conflicted or failed merge proves nothing, so it reports "not
	// contained".
	evidence.Containment = "not contained"
	if mergeErr == nil && targetErr == nil && strings.TrimSpace(merged) == strings.TrimSpace(target) {
		evidence.Containment = "contained"
	}
	return nil
}

// planDiscardTag names the retired/* pin. A pin an interrupted run already
// pushed for this exact head is reused, so a resume on a later day does not
// push a second one.
func planDiscardTag(ctx context.Context, ports discardPorts, options DiscardOptions, evidence *DiscardEvidence) error {
	listing, err := ports.git(ctx, evidence.Canonical, nil, "ls-remote", evidence.RemoteURL, "refs/tags/retired/*")
	if err != nil {
		return fmt.Errorf("list retired tags on origin: %w", err)
	}
	suffix := "-" + options.Task + "-" + shortSHA(evidence.HeadSHA)
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != evidence.HeadSHA {
			continue
		}
		stem := strings.TrimPrefix(fields[1], "refs/tags/retired/")
		if date := strings.TrimSuffix(stem, suffix); strings.HasSuffix(stem, suffix) && len(date) == 8 && strings.Trim(date, "0123456789") == "" {
			evidence.TagRef, evidence.TagPushed = fields[1], true
			return nil
		}
	}
	evidence.TagRef = "refs/tags/" + worktreeretire.SavedRetiredRef(options.Now(), options.Task, evidence.HeadSHA)
	return nil
}

func formatPullRequestNumbers(numbers []int) string {
	labels := make([]string, len(numbers))
	for index, number := range numbers {
		labels[index] = "#" + strconv.Itoa(number)
	}
	return strings.Join(labels, ", ")
}

// discardWorkLogClaim proves a live checkout's Work Log claim can be sealed
// "discarded" at its head: the claim corroborates against live Git, names
// this task and the live branch, and carries no conflicting terminal. The
// claim is what proves the branch is the task's, so a checkout without one
// (older than the Work Log, or made by hand) refuses.
// The projection read, terminal read and corroboration are parameters so each
// refusal can be proved without forging Work Log state.
func discardWorkLogClaim(
	readProjection func(string) (workLogProjection, error),
	terminalState func(string, string, discardClaim, string) (discardClaim, error),
	corroborate func(string, string, string, workLogProjection) error,
) func(string, ListResult) (discardClaim, error) {
	return func(home string, entry ListResult) (discardClaim, error) {
		projection, err := readProjection(entry.WorktreeDir)
		if errors.Is(err, errWorkLogProjectionNotFound) {
			return discardClaim{}, errors.New("the checkout has no Work Log claim, so nothing proves its branch is the task's; discard deletes only a claimed task branch")
		}
		if err != nil {
			return discardClaim{}, err
		}
		claim := discardClaim{EffortID: projection.EffortID, RunID: projection.RunID, ClaimID: projection.ClaimID, Task: entry.Task, Branch: entry.Branch}
		sealed, err := terminalState(home, entry.WorktreeDir, claim, entry.HeadSHA)
		if err != nil || sealed.Sealed {
			return sealed, err
		}
		if err := corroborate(home, entry.WorktreeDir, entry.HeadSHA, projection); err != nil {
			return discardClaim{}, err
		}
		return claim, nil
	}
}

// discardTerminalState reads the claim and any terminal it already has. The
// claim must name the task and, as its recorded creation branch, the branch
// being deleted. A terminal other than "discarded" at the bound head
// conflicts.
func discardTerminalState(home, worktree string, claim discardClaim, head string) (discardClaim, error) {
	if claim.ClaimID == "" {
		return claim, errors.New("no Work Log claim proves the branch is the task's")
	}
	runDir, _, err := openWorkLogRun(home, claim.EffortID, claim.RunID, false)
	if err != nil {
		return claim, fmt.Errorf("open Work Log run: %w", err)
	}
	defer func() { _ = runDir.Close() }()
	recorded, err := readWorkLogClaimAt(runDir, claim.ClaimID)
	if err != nil {
		return claim, err
	}
	if filepath.Clean(recorded.Worktree) != filepath.Clean(worktree) {
		return claim, fmt.Errorf("claim %s belongs to %s, not this checkout", claim.ClaimID, recorded.Worktree)
	}
	if recorded.Task != claim.Task {
		return claim, fmt.Errorf("claim %s names task %q, not %q", claim.ClaimID, recorded.Task, claim.Task)
	}
	if recorded.Branch != claim.Branch {
		return claim, fmt.Errorf("claim %s recorded branch %q at creation, but the checkout is on %q", claim.ClaimID, recorded.Branch, claim.Branch)
	}
	terminals, err := openPrivateChild(runDir, "terminals", false)
	if errors.Is(err, os.ErrNotExist) {
		return claim, nil
	}
	if err != nil {
		return claim, err
	}
	defer func() { _ = terminals.Close() }()
	var terminal struct {
		FinalCommit string `json:"final_commit"`
		Disposition string `json:"worktree_disposition"`
	}
	if err := readJSONAt(terminals, claim.ClaimID+".json", &terminal); errors.Is(err, os.ErrNotExist) {
		return claim, nil
	} else if err != nil {
		return claim, err
	}
	if terminal.Disposition != string(AbortDiscarded) || terminal.FinalCommit != head {
		return claim, fmt.Errorf("claim %s is already sealed %q at %s", claim.ClaimID, terminal.Disposition, terminal.FinalCommit)
	}
	claim.Sealed = true
	return claim, nil
}

// discardOpenPullRequests lists open pull requests with the branch as their
// head, then one with it as their base: either would be orphaned.
func discardOpenPullRequests(ctx context.Context, worktree, repository, branch string) ([]int, error) {
	owner, _, _ := strings.Cut(repository, "/")
	query := url.Values{"head": []string{owner + ":" + branch}, "state": []string{"open"}}.Encode()
	response := githubobserver.Execute(ctx, worktree, "api", "--paginate", "repos/"+repository+"/pulls?"+query)
	if response.Err != nil {
		return nil, fmt.Errorf("query open pull requests with head %s: %w", branch, response.Err)
	}
	var pulls []githubPullRequest
	if err := json.Unmarshal(response.Stdout, &pulls); err != nil {
		return nil, fmt.Errorf("decode open pull requests with head %s: %w", branch, err)
	}
	var numbers []int
	for _, pull := range pulls {
		if strings.EqualFold(pull.State, "open") {
			numbers = append(numbers, pull.Number)
		}
	}
	based, err := openPullRequestUsingBranchAsBase(ctx, worktree, repository, branch)
	if err != nil {
		return nil, err
	}
	if based != nil {
		numbers = append(numbers, based.Number)
	}
	return numbers, nil
}
