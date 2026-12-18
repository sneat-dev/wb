package worktrees

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/repopath"
	"github.com/sneat-dev/wb/internal/unixcompat"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

const lifecycleBacklogVersion = 1

const (
	lifecycleStageSealed              = "sealed"
	lifecycleStageRetiringRemote      = "retiring_remote"
	lifecycleStageRemoteRetired       = "remote_retired"
	lifecycleStageRemovingWorktree    = "removing_worktree"
	lifecycleStageWorktreeRemoved     = "worktree_removed"
	lifecycleStageRemovingLocalBranch = "removing_local_branch"
	lifecycleStageComplete            = "complete"
)

// lifecycleBacklogRecord is the durable, private recovery journal for the
// narrow destructive interval after a Work Log has been sealed. In
// particular, `removing_worktree` is persisted before Git removes the linked
// checkout, so a crash cannot make the remaining exact local branch invisible
// merely because live worktree inventory no longer finds it.
type lifecycleBacklogRecord struct {
	Version       int    `json:"version"`
	ID            string `json:"id"`
	Task          string `json:"task"`
	Repository    string `json:"repository"`
	ProjectsRoot  string `json:"projects_root"`
	CanonicalDir  string `json:"canonical_dir"`
	WorktreesRoot string `json:"worktrees_root"`
	WorktreeDir   string `json:"worktree_dir"`
	Branch        string `json:"branch"`
	Base          string `json:"base"`
	HeadSHA       string `json:"head_sha"`
	// External marks a backlog record for a worktree `wb worktree adopt`
	// registered without relocating it under WorktreesRoot — see
	// ListResult.External. It changes only which shape
	// validateLifecycleBacklog accepts for WorktreeDir.
	External bool `json:"external,omitempty"`
	Local    bool `json:"local,omitempty"`
	// Detached marks a record for a checkout with no branch of its own — the
	// shape every pull-request review creates. It changes only which branch
	// operations the record owes: a detached checkout has no ref to retire, so
	// resuming one must not go looking for a branch named "".
	Detached            bool   `json:"detached,omitempty"`
	Disposition         string `json:"disposition"`
	RecoveryKind        string `json:"recovery_kind,omitempty"`
	WorkLogEffort       string `json:"work_log_effort_id,omitempty"`
	WorkLogRun          string `json:"work_log_run_id,omitempty"`
	WorkLogClaim        string `json:"work_log_claim_id,omitempty"`
	PreserveLocalBranch bool   `json:"preserve_local_branch,omitempty"`
	Failure             string `json:"failure,omitempty"`
	RemoteHeadSHA       string `json:"remote_head_sha,omitempty"`
	// Retain the GC-only inactivity fence when a late refusal leaves recovery.
	GCFreshness *time.Duration `json:"gc_session_freshness,omitempty"`
	// LanesRetired is the lane-cut receipt's lane cleanup outcome, recorded
	// before the seal: every recorded lane was gone from origin, these
	// deleted by this cleanup (REQ lane-cut-cleanup).
	LanesRetired []string  `json:"lanes_retired,omitempty"`
	Stage        string    `json:"stage"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// DiscardedLifecycleBacklogProof is WB's durable proof that one exact
// unpublished worktree was deliberately discarded and its cleanup completed.
// Callers must still prove that its branch was never published and its commit
// did not reach the target before retiring any higher-level operation receipt.
type DiscardedLifecycleBacklogProof struct {
	FileSHA256 string
	Path       string
	Task       string
	Repository string
	Worktree   string
	Branch     string
	Target     string
	HeadSHA    string
}

// FindDiscardedLifecycleBacklogProof reads WB's private cleanup journal through
// its no-follow directory boundary and accepts only one exact completed
// discarded identity whose checkout is both absent and no longer registered.
func FindDiscardedLifecycleBacklogProof(ctx context.Context, projectsRoot, repository, target, task, worktree, branch, head string) (*DiscardedLifecycleBacklogProof, error) {
	return findDiscardedLifecycleBacklogProofWithRead(ctx, projectsRoot, repository, target, task, worktree, branch, head, readLifecycleBacklogEntries)
}

func findDiscardedLifecycleBacklogProofWithRead(ctx context.Context, projectsRoot, repository, target, task, worktree, branch, head string, readEntries func(*os.File) ([]os.DirEntry, error)) (*DiscardedLifecycleBacklogProof, error) {
	projectsRoot = filepath.Clean(projectsRoot)
	if _, _, err := splitRepository(repository); err != nil {
		return nil, fmt.Errorf("invalid discarded cleanup repository: %w", err)
	}
	if !validSafeSegment(task) || !filepath.IsAbs(worktree) || !validBranch(ctx, branch) || !validBranch(ctx, target) || !isGitObjectID(head) {
		return nil, errors.New("discarded cleanup lookup identity is incomplete")
	}
	resolution, err := wbhome.Resolve(projectsRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve WB home for discarded cleanup lookup: %w", err)
	}
	directory, err := openLifecycleBacklogDirectory(resolution.Write.Home, false)
	if err != nil {
		return nil, fmt.Errorf("open discarded cleanup backlog: %w", err)
	}
	defer func() { _ = directory.Close() }()
	entries, err := readEntries(directory)
	if err != nil {
		return nil, fmt.Errorf("read discarded cleanup backlog: %w", err)
	}
	type discardedMatch struct {
		digest string
		path   string
		record lifecycleBacklogRecord
	}
	var matches []discardedMatch
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		var record lifecycleBacklogRecord
		body, err := readBytesAt(directory, entry.Name())
		if err != nil || json.Unmarshal(body, &record) != nil {
			continue
		}
		if entry.Name() != record.ID+".json" || record.Task != task || record.Repository != repository ||
			filepath.Clean(record.ProjectsRoot) != projectsRoot || filepath.Clean(record.WorktreeDir) != filepath.Clean(worktree) ||
			record.Branch != branch || record.Base != target || record.HeadSHA != head {
			continue
		}
		if err := validateLifecycleBacklog(record); err != nil {
			return nil, fmt.Errorf("validate discarded cleanup backlog %s: %w", entry.Name(), err)
		}
		matches = append(matches, discardedMatch{digest: fmt.Sprintf("%x", sha256.Sum256(body)), path: filepath.Join(lifecycleBacklogDirectory(resolution.Write.Home), entry.Name()), record: record})
	}
	if len(matches) != 1 {
		return nil, fmt.Errorf("expected one discarded cleanup backlog for %s, found %d", worktree, len(matches))
	}
	match := matches[0]
	if match.record.Disposition != string(AbortDiscarded) || match.record.Stage != lifecycleStageComplete {
		return nil, fmt.Errorf("discarded cleanup backlog %s is not complete", match.path)
	}
	if _, err := os.Lstat(worktree); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return nil, fmt.Errorf("discarded worktree %s still exists", worktree)
		}
		return nil, fmt.Errorf("inspect discarded worktree %s: %w", worktree, err)
	}
	registered, err := worktreeStillRegistered(ctx, match.record.CanonicalDir, worktree)
	if err != nil {
		return nil, fmt.Errorf("inspect discarded worktree registration: %w", err)
	}
	if registered {
		return nil, fmt.Errorf("discarded worktree %s remains registered", worktree)
	}
	if gitReferenceExists(ctx, match.record.CanonicalDir, "refs/heads/"+branch) {
		return nil, fmt.Errorf("discarded candidate branch %s still exists locally", branch)
	}
	return &DiscardedLifecycleBacklogProof{
		FileSHA256: match.digest, Path: match.path, Task: task, Repository: repository, Worktree: worktree,
		Branch: branch, Target: target, HeadSHA: head,
	}, nil
}

func lifecycleBacklogID(result ListResult, disposition string) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{
		"wb-lifecycle-backlog-v1", result.Task, result.Repository, result.Branch,
		result.HeadSHA, result.CanonicalDir, result.WorktreeDir, disposition,
	}, "\x00")))
	return hex.EncodeToString(digest[:])
}

func newLifecycleBacklogRecord(projectsRoot string, result ListResult, disposition string) lifecycleBacklogRecord {
	now := time.Now().UTC()
	return lifecycleBacklogRecord{
		Version: lifecycleBacklogVersion, ID: lifecycleBacklogID(result, disposition),
		Task: result.Task, Repository: result.Repository, ProjectsRoot: filepath.Clean(projectsRoot),
		CanonicalDir: result.CanonicalDir, WorktreesRoot: result.WorktreesRoot, WorktreeDir: result.WorktreeDir,
		Branch: result.Branch, Base: result.Base, HeadSHA: result.HeadSHA, RemoteHeadSHA: result.RemoteHeadSHA,
		External: result.External, Local: result.Local, Detached: result.Detached,
		Disposition: disposition, Stage: lifecycleStageSealed, CreatedAt: now, UpdatedAt: now,
	}
}

func lifecycleBacklogDirectory(home string) string {
	return filepath.Join(home, "reports", "worktree-cleanup", "backlog")
}

func lifecycleBacklogPath(home, id string) string {
	return filepath.Join(lifecycleBacklogDirectory(home), id+".json")
}

// readLifecycleBacklogEntries reads the already-owned journal directory; callers retain its lifetime.
func readLifecycleBacklogEntries(directory *os.File) ([]os.DirEntry, error) {
	return directory.ReadDir(-1)
}

func openLifecycleBacklogDirectory(home string, create bool) (*os.File, error) {
	homeDirectory, err := openAbsoluteDirectoryNoFollow(home, create)
	if err != nil {
		return nil, err
	}
	defer func() { _ = homeDirectory.Close() }()
	current := homeDirectory
	for _, segment := range []string{"reports", "worktree-cleanup", "backlog"} {
		next, openErr := openPrivateChild(current, segment, create)
		if current != homeDirectory {
			_ = current.Close()
		}
		if openErr != nil {
			return nil, openErr
		}
		current = next
	}
	return current, nil
}

func persistLifecycleBacklog(home string, record *lifecycleBacklogRecord, stage string) error {
	if record == nil {
		return fmt.Errorf("lifecycle backlog record is unavailable")
	}
	record.Stage = stage
	record.UpdatedAt = time.Now().UTC()
	if err := validateLifecycleBacklog(*record); err != nil {
		return err
	}
	directory, err := openLifecycleBacklogDirectory(home, true)
	if err != nil {
		return fmt.Errorf("open lifecycle backlog: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := writeJSONAtomicAt(directory, record.ID+".json", record, 0o600); err != nil {
		return fmt.Errorf("persist lifecycle backlog %s: %w", record.ID, err)
	}
	return nil
}

func validateLifecycleBacklog(record lifecycleBacklogRecord) error {
	return validateLifecycleBacklogWithRel(record, filepath.Rel)
}

func validateLifecycleBacklogWithRel(record lifecycleBacklogRecord, relative func(string, string) (string, error)) error {
	if record.Version != lifecycleBacklogVersion || !validClaimID(record.ID) || !validSafeSegment(record.Task) {
		return fmt.Errorf("invalid lifecycle backlog identity")
	}
	if _, err := splitRepositoryAddress(record.Repository); err != nil {
		return fmt.Errorf("invalid lifecycle backlog repository: %w", err)
	}
	if !filepath.IsAbs(record.ProjectsRoot) || !filepath.IsAbs(record.CanonicalDir) || !filepath.IsAbs(record.WorktreesRoot) || !filepath.IsAbs(record.WorktreeDir) {
		return fmt.Errorf("lifecycle backlog paths must be absolute")
	}
	if !canonicalDirMatchesRepository(record.ProjectsRoot, record.Repository, record.CanonicalDir) {
		return fmt.Errorf("lifecycle backlog canonical path does not match repository")
	}
	if record.Local {
		if filepath.Clean(record.WorktreesRoot) != filepath.Join(filepath.Clean(record.CanonicalDir), ".worktrees") ||
			filepath.Clean(record.WorktreeDir) != filepath.Join(filepath.Clean(record.WorktreesRoot), record.Task) {
			return fmt.Errorf("lifecycle backlog local worktree path does not match canonical layout")
		}
	} else if record.External {
		// An adopted worktree was never relocated under WorktreesRoot — see
		// ListResult.External — so it has no <task>/<owner>/<repository>
		// shape to check here. The one thing recovery can and must still
		// prove from this record alone is that it is not lying about being
		// external: a genuinely external path never lands inside the WB
		// worktrees root it names.
		if pathWithin(record.WorktreesRoot, record.WorktreeDir) {
			return fmt.Errorf("lifecycle backlog marked external but its worktree is nested under the WB worktrees root")
		}
	} else {
		relativeWorktree, err := relative(filepath.Clean(record.WorktreesRoot), filepath.Clean(record.WorktreeDir))
		if err != nil {
			return fmt.Errorf("resolve lifecycle backlog worktree: %w", err)
		}
		parts := strings.Split(relativeWorktree, string(filepath.Separator))
		managedPath := len(parts) == 3 && parts[0] == record.Task && validRepositorySegment(parts[1]) && validRepositorySegment(parts[2])
		hostedPath := len(parts) == 4 && parts[0] == record.Task && repopath.IsForgeHost(parts[1]) &&
			validRepositorySegment(parts[2]) && validRepositorySegment(parts[3])
		legacyPath := len(parts) == 2 && parts[0] == record.Task && validRepositorySegment(parts[1])
		// The final on-disk repository segment may legitimately differ from the
		// canonical slug after a historical repository rename. Inventory already
		// corroborated the Git common directory; recovery only needs to prove this
		// private path remained inside the exact managed task hierarchy.
		if !managedPath && !hostedPath && !legacyPath {
			// This durable journal was created after inventory corroborated the
			// immutable claim and Git identity. It must remain readable after
			// sealing that claim and removing the checkout. Reuse the exact
			// operation geometry without requiring a live active claim.
			claim := workLogClaim{Task: record.Task, EffortID: record.Task, RunID: parts[0],
				Repository: record.Repository, Worktree: record.WorktreeDir}
			layout, layoutErr := claimedSharedWorktreeLayout(record.WorktreeDir, claim)
			if layoutErr != nil || filepath.Clean(layout.WorktreesRoot) != filepath.Clean(record.WorktreesRoot) {
				return fmt.Errorf("lifecycle backlog worktree path does not match managed layout")
			}
		}
	}
	if record.Detached {
		if record.Branch != "" || record.RemoteHeadSHA != "" {
			return fmt.Errorf("detached lifecycle backlog must name no branch")
		}
	} else if !validBranch(context.Background(), record.Branch) {
		return fmt.Errorf("invalid lifecycle backlog branch identity")
	}
	if !validBranch(context.Background(), record.Base) {
		return fmt.Errorf("invalid lifecycle backlog base identity")
	}
	if !isGitObjectID(record.HeadSHA) {
		return fmt.Errorf("invalid lifecycle backlog head identity")
	}
	result := ListResult{Task: record.Task, Repository: record.Repository, CanonicalDir: record.CanonicalDir,
		WorktreeDir: record.WorktreeDir, Branch: record.Branch, HeadSHA: record.HeadSHA}
	if lifecycleBacklogID(result, record.Disposition) != record.ID {
		return fmt.Errorf("lifecycle backlog ID does not match immutable evidence")
	}
	switch record.Disposition {
	case "removed", string(AbortDiscarded):
	default:
		return fmt.Errorf("invalid lifecycle backlog disposition %q", record.Disposition)
	}
	switch record.RecoveryKind {
	case "":
		if record.WorkLogEffort != "" || record.WorkLogRun != "" || record.WorkLogClaim != "" || record.PreserveLocalBranch || record.Failure != "" {
			return fmt.Errorf("ordinary lifecycle backlog contains create-recovery metadata")
		}
	case "create_work_log_failed":
		if record.Disposition != "removed" {
			return fmt.Errorf("create recovery backlog must retire a failed publication")
		}
		if len(record.Failure) > 2000 || strings.ContainsRune(record.Failure, '\x00') {
			return fmt.Errorf("invalid create recovery failure detail")
		}
		if record.WorkLogClaim != "" && (!validSafeSegment(record.WorkLogEffort) || !validSafeSegment(record.WorkLogRun) || !validClaimID(record.WorkLogClaim)) {
			return fmt.Errorf("invalid create recovery Work Log identity")
		}
		if record.WorkLogClaim == "" && (record.WorkLogEffort != "" || record.WorkLogRun != "") {
			return fmt.Errorf("incomplete create recovery Work Log identity")
		}
	default:
		return fmt.Errorf("invalid lifecycle backlog recovery kind %q", record.RecoveryKind)
	}
	switch record.Stage {
	case lifecycleStageSealed, lifecycleStageRetiringRemote, lifecycleStageRemoteRetired,
		lifecycleStageRemovingWorktree, lifecycleStageWorktreeRemoved,
		lifecycleStageRemovingLocalBranch, lifecycleStageComplete:
	default:
		return fmt.Errorf("invalid lifecycle backlog stage %q", record.Stage)
	}
	return nil
}

// LifecycleBacklogQuarantine is one durable cleanup record WB declined to act
// on, and why. It is reported rather than swallowed: a record WB cannot read is
// a record nobody will ever look at again unless something says it exists.
type LifecycleBacklogQuarantine struct {
	Path       string `json:"path"`
	Task       string `json:"task,omitempty"`
	Repository string `json:"repository,omitempty"`
	Reason     string `json:"reason"`
}

func loadResumableLifecycleBacklog(ctx context.Context, home, projectsRoot string, worktreesRoots []string, tasks map[string]bool, filter, disposition string) ([]lifecycleBacklogRecord, []LifecycleBacklogQuarantine, error) {
	return loadResumableLifecycleBacklogWithRead(ctx, home, projectsRoot, worktreesRoots, tasks, filter, disposition, readLifecycleBacklogEntries)
}

func loadResumableLifecycleBacklogWithRead(ctx context.Context, home, projectsRoot string, worktreesRoots []string, tasks map[string]bool, filter, disposition string, readEntries func(*os.File) ([]os.DirEntry, error)) ([]lifecycleBacklogRecord, []LifecycleBacklogQuarantine, error) {
	directory, err := openLifecycleBacklogDirectory(home, false)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOENT) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read lifecycle cleanup backlog: %w", err)
	}
	defer func() { _ = directory.Close() }()
	entries, err := readEntries(directory)
	if err != nil {
		return nil, nil, fmt.Errorf("read lifecycle cleanup backlog: %w", err)
	}
	// A checked-out task can disappear before a user changes the configured
	// shared root. The immutable WB_HOME backlog is then the only authority
	// left for its former physical root. Keep the argument for call-site
	// compatibility, but never make current placement policy a prerequisite
	// for validating that durable record.
	_ = worktreesRoots
	var records []lifecycleBacklogRecord
	var quarantined []LifecycleBacklogQuarantine
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		var record lifecycleBacklogRecord
		if err := readJSONAt(directory, entry.Name(), &record); err != nil {
			// A record this run will never act on must not be able to stop it.
			// This directory is shared by every task on the machine — 292
			// records on the workstation where this was found — and one
			// unreadable file belonging to somebody else is not a reason to
			// refuse a lane's own cleanup.
			quarantined = append(quarantined, LifecycleBacklogQuarantine{
				Path:   filepath.Join(lifecycleBacklogDirectory(home), entry.Name()),
				Reason: fmt.Sprintf("decode: %v", err),
			})
			continue
		}
		// Selection before validation, deliberately. Validating every record in
		// a shared directory made one invalid record — written for a different
		// task, already complete, owing nothing — refuse every lane's cleanup
		// on this machine. A record is this run's business only if it names
		// this run's projects root, worktrees root, disposition, task and
		// repository, and is not already finished.
		if entry.Name() != record.ID+".json" || record.Stage == lifecycleStageComplete || record.Disposition != disposition ||
			filepath.Clean(record.ProjectsRoot) != filepath.Clean(projectsRoot) {
			continue
		}
		if !taskSelectionMatches(tasks, record.Task) || !filterMatches(filter, record.Repository) {
			continue
		}
		if err := validateLifecycleBacklog(record); err != nil {
			// Selected and invalid: this one IS this run's business, so it is
			// named rather than silently skipped. It still does not abort the
			// run — a record WB cannot validate is a record WB must not act on,
			// and refusing everything else achieves nothing but a blocked fleet.
			quarantined = append(quarantined, LifecycleBacklogQuarantine{
				Path:       filepath.Join(lifecycleBacklogDirectory(home), entry.Name()),
				Task:       record.Task,
				Repository: record.Repository,
				Reason:     err.Error(),
			})
			continue
		}
		switch record.Stage {
		case lifecycleStageRetiringRemote, lifecycleStageRemoteRetired,
			lifecycleStageRemovingWorktree, lifecycleStageWorktreeRemoved, lifecycleStageRemovingLocalBranch:
			if _, statErr := os.Lstat(record.WorktreeDir); statErr == nil {
				// A path that still exists is not proof the destructive command
				// never ran. Git removes a worktree's registration even when it
				// fails partway through deleting the tree, so the registration
				// is what separates a refusal from residue. Only a worktree Git
				// still knows about is left to the live inventory, which
				// remains authoritative for it and will recheck it; residue is
				// invisible to that inventory and would otherwise strand here
				// forever.
				registered, registrationErr := worktreeStillRegistered(ctx, record.CanonicalDir, record.WorktreeDir)
				if registrationErr != nil || registered {
					// An unreadable canonical repository is legitimate history
					// (a rename, a relocation), never grounds to fail every
					// other task's cleanup. Leaving the record is exactly
					// today's behavior for it.
					continue
				}
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return nil, nil, fmt.Errorf("inspect lifecycle backlog worktree %s: %w", record.WorktreeDir, statErr)
			}
			records = append(records, record)
		}
	}
	sort.Slice(records, func(left, right int) bool { return records[left].ID < records[right].ID })
	return records, quarantined, nil
}

// resumeLifecycleBacklog finishes the exact residual checkout and local-ref
// deletion this record's own interrupted run left behind. It refuses a live
// remote branch except at retiring_remote with --remote and the recorded exact
// SHA lease; it also refuses a surviving registration or a moved local ref.
// The private record is therefore a recovery hint, never authority to delete
// a different checkout or branch.
func resumeLifecycleBacklog(ctx context.Context, home string, record *lifecycleBacklogRecord, deleteRemote bool) error {
	return resumeLifecycleBacklogWithPorts(ctx, home, record, deleteRemote, productionCleanupBacklogPorts())
}

func resumeLifecycleBacklogWithPorts(ctx context.Context, home string, record *lifecycleBacklogRecord, deleteRemote bool, ports cleanupBacklogPorts) error {
	if err := ports.ValidateRecord(*record); err != nil {
		return err
	}
	// This is the one caller allowed to reclaim a lock an interrupted run left
	// behind: the record states exactly which worktree, registration, remote
	// and branch head must already be gone or unchanged, and every one of them
	// is revalidated below before anything is deleted. A live operation in
	// another process is still refused.
	layout := wbhome.Layout{
		WorktreesRoot: record.WorktreesRoot,
		Local:         record.Local,
		Legacy:        filepath.Clean(record.WorktreesRoot) == filepath.Join(filepath.Clean(record.ProjectsRoot), ".wb", "worktrees"),
	}
	lockRoot := lifecycleTaskLockRoot(home, layout)
	task, err := ports.AcquireTask(lockRoot, record.Task, true)
	if err != nil {
		lockErr := fmt.Errorf("lock lifecycle backlog task %s: %w", record.Task, err)
		if !errors.Is(err, os.ErrNotExist) {
			return lockErr
		}
		// The task namespace itself is gone, so there is nothing left to lock —
		// and, if every subject this record names is also already absent,
		// nothing left to do but close the journal. Completing it then is a
		// private write, not a deletion, which is why it is allowed without the
		// lock that guards deletions. A record that still owes any of them
		// keeps the original error: work needs the lock WB can no longer take.
		return ports.CompleteVacant(ctx, home, record, lockErr)
	}
	defer func() {
		ports.ReleaseTask(task)
	}()
	canonical, err := ports.OpenCanonical(record.CanonicalDir)
	if err != nil {
		return err
	}
	defer ports.CloseCanonical(canonical)
	if err := ports.ValidateCanonical(canonical); err != nil {
		return err
	}
	if remoteHead, err := ports.RemoteHead(ctx, record); err != nil {
		return err
	} else if remoteHead != "" && !record.PreserveLocalBranch {
		// A record sealed at retiring_remote was interrupted *during* the remote
		// deletion its own run had already authorized, so the surviving branch
		// is the unfinished step rather than evidence something else owns it.
		// Finishing it is the only way that record ever reaches complete: every
		// other stage refuses a live remote, which is why such a record stayed
		// unresumable — and invisible, because the loader did not admit its
		// stage either.
		//
		// The lease is the whole safety argument. Deleting only when origin
		// still stands exactly where the record observed it proves nothing has
		// landed on the branch since, so a resume can never discard work that
		// arrived after the interruption.
		if record.Stage != lifecycleStageRetiringRemote || !deleteRemote {
			return fmt.Errorf("resume lifecycle backlog %s: origin/%s still exists at %s", record.ID, record.Branch, remoteHead)
		}
		if record.RemoteHeadSHA == "" || remoteHead != record.RemoteHeadSHA {
			return fmt.Errorf("resume lifecycle backlog %s: origin/%s advanced from %s to %s since the interrupted run observed it", record.ID, record.Branch, record.RemoteHeadSHA, remoteHead)
		}
		if err := ports.RecheckGCActivity(ctx, record); err != nil {
			return err
		}
		if err := ports.DeleteRemote(ctx, canonical, record); err != nil {
			return fmt.Errorf("resume exact remote branch retirement %s: %w", record.Branch, err)
		}
		if err := ports.Persist(home, record, lifecycleStageRemoteRetired); err != nil {
			return err
		}
	}
	registrations, err := ports.Registrations(ctx, canonical)
	if err != nil {
		return err
	}
	if registrations[filepath.Clean(record.WorktreeDir)] {
		return fmt.Errorf("resume lifecycle backlog %s: worktree remains registered", record.ID)
	}
	// A path that still exists here is residue: this record's own removal step
	// unregistered the worktree and could not finish deleting it. The record
	// named the exact path, and the registration check above proved Git has
	// already let go of it, so finishing that deletion is what resuming means.
	// Anything still registered was refused and returned above.
	if _, err := ports.Lstat(record.WorktreeDir); err == nil {
		if err := ports.RecheckGCActivity(ctx, record); err != nil {
			return err
		}
		worktree, openErr := ports.OpenWorktree(task, CleanupResult{ListResult: ListResult{WorktreeDir: record.WorktreeDir, External: record.External}})
		if openErr != nil {
			return fmt.Errorf("resume lifecycle backlog %s: %w", record.ID, openErr)
		}
		if _, removeErr := ports.RemoveResidue(worktree, record.WorktreeDir); removeErr != nil {
			ports.CloseWorktree(worktree)
			return fmt.Errorf("resume lifecycle backlog %s: %w", record.ID, removeErr)
		}
		parentErr := ports.RemoveParent(worktree)
		ports.CloseWorktree(worktree)
		if parentErr != nil {
			return fmt.Errorf("resume lifecycle backlog %s: %w", record.ID, parentErr)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	exists := false
	if !record.Detached {
		// A detached checkout owns no ref: removing the checkout is the whole
		// of its retirement.
		exists, err = ports.LocalExists(ctx, canonical, record.Branch)
		if err != nil {
			return err
		}
	}
	if exists && !record.PreserveLocalBranch {
		head, err := ports.LocalHead(ctx, canonical, record.Branch)
		if err != nil {
			return err
		}
		if head != record.HeadSHA {
			return fmt.Errorf("resume lifecycle backlog %s: branch moved from %s to %s", record.ID, record.HeadSHA, head)
		}
		if err := ports.Persist(home, record, lifecycleStageRemovingLocalBranch); err != nil {
			return err
		}
		if err := ports.DeleteLocal(ctx, canonical, record); err != nil {
			return fmt.Errorf("resume exact local branch deletion %s: %w", record.Branch, err)
		}
	}
	if record.RecoveryKind == "create_work_log_failed" && record.WorkLogClaim != "" {
		if err := ports.SealClaim(home, *record); err != nil {
			return err
		}
	}
	return ports.Persist(home, record, lifecycleStageComplete)
}

// completeVacantLifecycleBacklog closes a record whose task namespace no longer
// exists, and only when the record has nothing left to act on: no checkout at
// the recorded path, no registration, no remote source branch, and no local
// ref. Every check is read-only, and the single write is to WB's own private
// journal. Anything still present returns lockErr unchanged, so a record that
// still owes a deletion is never quietly marked done.
func completeVacantLifecycleBacklog(ctx context.Context, home string, record *lifecycleBacklogRecord, lockErr error) error {
	return completeVacantLifecycleBacklogObserved(ctx, home, record, lockErr, nil)
}

func completeVacantLifecycleBacklogObserved(ctx context.Context, home string, record *lifecycleBacklogRecord, lockErr error, observe func(*canonicalRepository)) error {
	if _, err := os.Lstat(record.WorktreeDir); !errors.Is(err, os.ErrNotExist) {
		return lockErr
	}
	canonical, err := openCanonicalRepository(record.CanonicalDir)
	if err != nil {
		return lockErr
	}
	defer canonical.close()
	if observe != nil {
		observe(canonical)
	}
	if err := canonical.validate(); err != nil {
		return lockErr
	}
	registrations, err := registeredWorktreePathsCanonical(ctx, canonical)
	if err != nil || registrations[filepath.Clean(record.WorktreeDir)] {
		return lockErr
	}
	if remoteHead, err := detachedAwareRemoteBranchHead(ctx, record); err != nil || (remoteHead != "" && !record.PreserveLocalBranch) {
		return lockErr
	}
	if !record.Detached {
		if exists, err := localBranchExistsCanonical(ctx, canonical, record.Branch); err != nil || (exists && !record.PreserveLocalBranch) {
			return lockErr
		}
	}
	if record.RecoveryKind == "create_work_log_failed" && record.WorkLogClaim != "" {
		if err := sealCreateFailureBacklogClaim(home, *record); err != nil {
			return err
		}
	}
	return persistLifecycleBacklog(home, record, lifecycleStageComplete)
}

func sealCreateFailureBacklogClaim(home string, record lifecycleBacklogRecord) error {
	runDir, _, err := openWorkLogRun(home, record.WorkLogEffort, record.WorkLogRun, false)
	if err != nil {
		return fmt.Errorf("open failed-create Work Log run: %w", err)
	}
	defer func() { _ = runDir.Close() }()
	claim, err := readWorkLogClaimAt(runDir, record.WorkLogClaim)
	if err != nil {
		return err
	}
	if claim.ClaimID != record.WorkLogClaim || claim.EffortID != record.WorkLogEffort || claim.RunID != record.WorkLogRun ||
		claim.Task != record.Task || claim.Repository != record.Repository || claim.Worktree != record.WorktreeDir ||
		claim.Branch != record.Branch || claim.Base != record.Base || claim.Lifecycle != "active" {
		return fmt.Errorf("failed-create Work Log claim does not match durable cleanup receipt")
	}
	if _, err := sealWorkLogTerminal(home, runDir, worktreeclaims.TerminalSealRequest{
		Claim: claim, FinalCommit: record.HeadSHA, Disposition: "create_failed",
	}); err != nil {
		return fmt.Errorf("seal failed-create Work Log claim: %w", err)
	}
	return nil
}

// detachedAwareRemoteBranchHead answers the remote-branch question a detached
// record cannot ask: it has no branch, so origin has nothing of its own to hold.
func detachedAwareRemoteBranchHead(ctx context.Context, record *lifecycleBacklogRecord) (string, error) {
	if record.Detached {
		return "", nil
	}
	return remoteBranchHead(ctx, record.CanonicalDir, record.Branch)
}
