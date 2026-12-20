package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

// discardJournal is the durable record of an applied discard. It is written
// before the first mutation and updated after each, so a rerun after an
// interruption finds repositories whose checkout is already gone.
type discardJournal struct {
	Task      string                 `json:"task"`
	Plan      string                 `json:"plan"`
	StartedAt time.Time              `json:"started_at"`
	Actor     DiscardActor           `json:"actor"`
	Members   []discardJournalMember `json:"members"`
}

type discardJournalMember struct {
	Repository      string       `json:"repository"`
	Canonical       string       `json:"canonical"`
	WorktreesRoot   string       `json:"worktrees_root"`
	LockRoot        string       `json:"lock_root"`
	Worktree        string       `json:"worktree"`
	Branch          string       `json:"branch,omitempty"`
	Base            string       `json:"base"`
	HeadSHA         string       `json:"head_sha"`
	RemoteURL       string       `json:"remote_url,omitempty"`
	RemoteSHA       string       `json:"remote_sha,omitempty"`
	Claim           discardClaim `json:"claim"`
	RemoteDeleted   bool         `json:"remote_deleted,omitempty"`
	CheckoutRemoved bool         `json:"checkout_removed,omitempty"`
	BranchDeleted   bool         `json:"branch_deleted,omitempty"`
	Sealed          bool         `json:"sealed,omitempty"`
}

func (journal *discardJournal) member(repository, worktree string) *discardJournalMember {
	for index := range journal.Members {
		if journal.Members[index].Repository == repository && filepath.Clean(journal.Members[index].Worktree) == filepath.Clean(worktree) {
			return &journal.Members[index]
		}
	}
	return nil
}

// discardAudit is the append-only founder-decision record of one
// repository, written after preflight and before its first deletion.
type discardAudit struct {
	Task       string          `json:"task"`
	Reason     string          `json:"reason"`
	Plan       string          `json:"plan"`
	Actor      DiscardActor    `json:"actor"`
	Evidence   DiscardEvidence `json:"evidence"`
	RecordedAt time.Time       `json:"recorded_at"`
}

// discardMutations are the deleting effects, each bound to the evidence.
type discardMutations struct {
	pushTag      func(context.Context, DiscardEvidence) error
	deleteRemote func(context.Context, DiscardEvidence) error
	removeCheck  func(context.Context, *discardLock, DiscardEvidence) error
	deleteBranch func(context.Context, DiscardEvidence) error
	seal         func(string, string, DiscardEvidence) error
}

func productionDiscardMutations() discardMutations {
	return discardMutations{
		pushTag: discardPushTag, deleteRemote: discardDeleteRemote, removeCheck: discardRemoveCheckout(productionDiscardCheckoutOps()),
		deleteBranch: discardDeleteBranch, seal: sealDiscardClaim,
	}
}

func discardDirectory(home, task string) string {
	return filepath.Join(home, "founder-discards", task)
}

func discardStamp(now time.Time) string {
	return now.UTC().Format("20060102T150405.000000000Z")
}

func readDiscardJournal(home, task string) (*discardJournal, error) {
	content, err := os.ReadFile(filepath.Join(discardDirectory(home, task), "journal.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read discard journal: %w", err)
	}
	var journal discardJournal
	if err := json.Unmarshal(content, &journal); err != nil {
		return nil, fmt.Errorf("decode discard journal: %w", err)
	}
	return &journal, nil
}

// discardCompleted reports whether an earlier run wrote a completion record,
// which it does only after every repository finished.
func discardCompleted(home, task string) bool {
	matches, _ := filepath.Glob(filepath.Join(discardDirectory(home, task), "completed-*.json"))
	return len(matches) != 0
}

// discardWriteFile writes one private file. Exclusive files are append-only
// records and must not exist yet; others are replaced atomically.
func discardWriteFile(directory, name string, content []byte, exclusive bool) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if !exclusive {
		return filewrite.WriteBytesAtomic(directory, name, content, 0o600)
	}
	parent, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	return filewrite.WriteBytesImmutableAt(parent, name, content, 0o600, false, nil)
}

func writeDiscardJSON(ports discardPorts, directory, name string, value any, exclusive bool) error {
	// Every record holds only strings, integers, booleans and timestamps:
	// encoding it cannot fail.
	content, _ := json.MarshalIndent(value, "", "  ")
	return ports.write(directory, name, append(content, '\n'), exclusive)
}

// newDiscardJournal records the bound plan. A retry of an interrupted run
// keeps every step that run completed, and its members already sealed.
func newDiscardJournal(options DiscardOptions, outcome *DiscardOutcome, prior *discardJournal, now time.Time) *discardJournal {
	journal := &discardJournal{Task: options.Task, Plan: outcome.Plan, StartedAt: now, Actor: options.Actor}
	for _, evidence := range outcome.Repositories {
		member := discardJournalMember{
			Repository: evidence.Repository, Canonical: evidence.Canonical, WorktreesRoot: evidence.worktreesRoot,
			LockRoot: evidence.lockRoot, Worktree: evidence.Worktree, Branch: evidence.Branch, Base: evidence.Base,
			HeadSHA: evidence.HeadSHA, RemoteURL: evidence.RemoteURL, RemoteSHA: evidence.RemoteSHA, Claim: evidence.claim,
			RemoteDeleted: evidence.RemoteSHA == "", CheckoutRemoved: evidence.CheckoutGone,
			BranchDeleted: evidence.Branch == "" || (evidence.CheckoutGone && evidence.LocalBranchSHA == ""),
		}
		if recorded := evidence.recorded; recorded != nil {
			member.RemoteDeleted = member.RemoteDeleted || recorded.RemoteDeleted
			member.CheckoutRemoved = member.CheckoutRemoved || recorded.CheckoutRemoved
			member.BranchDeleted = member.BranchDeleted || recorded.BranchDeleted
		}
		journal.Members = append(journal.Members, member)
	}
	if prior == nil || prior.finished() {
		return journal
	}
	for _, recorded := range prior.Members {
		if recorded.Sealed && journal.member(recorded.Repository, recorded.Worktree) == nil {
			journal.Members = append(journal.Members, recorded)
		}
	}
	return journal
}

// finished says every member of the journal is sealed.
func (journal *discardJournal) finished() bool {
	for _, member := range journal.Members {
		if !member.Sealed {
			return false
		}
	}
	return true
}

// applyDiscard runs after the coordinated preflight. It records the
// decision, then per repository deletes the remote branch under its exact
// lease, the checkout and the local branch; only after every deletion
// succeeded does it seal the Work Log claims and write the completion record.
func applyDiscard(ctx context.Context, ports discardPorts, home string, lock *discardLock, options DiscardOptions, outcome *DiscardOutcome) error {
	now := options.Now().UTC()
	directory := discardDirectory(home, options.Task)
	prior, err := ports.journal(home, options.Task)
	if err != nil {
		return err
	}
	journal := newDiscardJournal(options, outcome, prior, now)
	saveJournal := func() error {
		if err := writeDiscardJSON(ports, directory, "journal.json", journal, false); err != nil {
			return fmt.Errorf("record discard progress: %w", err)
		}
		return nil
	}
	// A finishing run keeps the journal of the run whose repositories it
	// already discarded; it only writes the completion record.
	if !outcome.Finishing {
		if err := saveJournal(); err != nil {
			return err
		}
	}
	for index := range outcome.Repositories {
		evidence := &outcome.Repositories[index]
		owner, repository, _ := strings.Cut(evidence.Repository, "/")
		auditDirectory := filepath.Join(directory, "audit", owner, repository)
		name := discardStamp(now) + "-" + shortSHA(evidence.HeadSHA) + ".json"
		evidence.AuditPath = filepath.Join(auditDirectory, name)
		record := discardAudit{Task: options.Task, Reason: DiscardReason, Plan: outcome.Plan, Actor: options.Actor, Evidence: *evidence, RecordedAt: now}
		if err := writeDiscardJSON(ports, auditDirectory, name, record, true); err != nil {
			return fmt.Errorf("record founder discard for %s: %w", evidence.Repository, err)
		}
	}
	outcome.Applied = true
	for index := range outcome.Repositories {
		evidence := &outcome.Repositories[index]
		if evidence.TagRef != "" && !evidence.TagPushed {
			if err := ports.mutate.pushTag(ctx, *evidence); err != nil {
				return fmt.Errorf("push %s for %s: %w", evidence.TagRef, evidence.Repository, err)
			}
			evidence.TagPushed = true
		}
	}
	for index := range outcome.Repositories {
		if err := applyDiscardMember(ctx, ports, lock, options, &outcome.Repositories[index], &journal.Members[index], saveJournal); err != nil {
			return err
		}
	}
	for index := range outcome.Repositories {
		evidence := &outcome.Repositories[index]
		if err := ports.mutate.seal(home, options.Task, *evidence); err != nil {
			return fmt.Errorf("seal the Work Log claim of %s: %w", evidence.Repository, err)
		}
		evidence.Sealed, journal.Members[index].Sealed = true, true
		if err := saveJournal(); err != nil {
			return err
		}
	}
	// Every repository finished: only now does a completion record exist.
	outcome.Completed = true
	outcome.CompletionPath = filepath.Join(directory, "completed-"+discardStamp(now)+".json")
	if err := writeDiscardJSON(ports, directory, filepath.Base(outcome.CompletionPath), outcome, true); err != nil {
		outcome.Completed, outcome.CompletionPath = false, ""
		return fmt.Errorf("record the completed discard: %w", err)
	}
	reportDirectory := filepath.Join(home, "reports", "worktree-discard", options.Task)
	outcome.ReportPath = filepath.Join(reportDirectory, discardStamp(now)+".json")
	if err := writeDiscardJSON(ports, reportDirectory, filepath.Base(outcome.ReportPath), outcome, true); err != nil {
		return fmt.Errorf("write discard report: %w", err)
	}
	return nil
}

// applyDiscardMember deletes one repository's remote branch, checkout and
// local branch, in that order, each bound to the planned evidence.
func applyDiscardMember(ctx context.Context, ports discardPorts, lock *discardLock, options DiscardOptions, evidence *DiscardEvidence, recorded *discardJournalMember, save func() error) error {
	if evidence.RemoteSHA != "" {
		// The pull request check runs again immediately before the push.
		pulls, err := ports.openPRs(ctx, evidence.Canonical, evidence.Repository, evidence.Branch)
		if err != nil {
			return fmt.Errorf("recheck open pull requests for %s: %w", evidence.Repository, err)
		}
		if len(pulls) != 0 {
			return &DiscardRefusedError{Task: options.Task, Refusals: []string{evidence.Repository + ": " + discardPullRequestRefusal(evidence.Branch, pulls)}}
		}
		if options.beforeRemoteDelete != nil {
			options.beforeRemoteDelete(evidence.Repository)
		}
		if err := ports.mutate.deleteRemote(ctx, *evidence); err != nil {
			return fmt.Errorf("delete origin/%s of %s under its lease on %s (a moved remote refuses; dry-run again to see it): %w", evidence.Branch, evidence.Repository, evidence.RemoteSHA, err)
		}
		evidence.RemoteDeleted, recorded.RemoteDeleted = true, true
		if err := save(); err != nil {
			return err
		}
		if options.afterRemoteDelete != nil {
			if err := options.afterRemoteDelete(evidence.Repository); err != nil {
				return err
			}
		}
	}
	if !evidence.CheckoutGone {
		if options.beforeRemoval != nil {
			options.beforeRemoval(evidence.Repository)
		}
		if err := ports.mutate.removeCheck(ctx, lock, *evidence); err != nil {
			return fmt.Errorf("remove the checkout of %s: %w", evidence.Repository, err)
		}
		evidence.WorktreeGone, recorded.CheckoutRemoved = true, true
		if err := save(); err != nil {
			return err
		}
	}
	if !recorded.BranchDeleted {
		if err := ports.mutate.deleteBranch(ctx, *evidence); err != nil {
			return fmt.Errorf("delete local branch %s of %s: %w", evidence.Branch, evidence.Repository, err)
		}
		evidence.BranchDeleted, recorded.BranchDeleted = true, true
		if err := save(); err != nil {
			return err
		}
	}
	return nil
}

func discardSecureGit(ctx context.Context, canonicalDir string, args ...string) error {
	canonical, err := openCanonicalRepository(canonicalDir)
	if err != nil {
		return err
	}
	defer canonical.close()
	return runSecureCleanupGitHelper(ctx, canonical, nil, nil, "", "", args...)
}

// discardSecurePush pushes to the validated origin URL only after the push's
// own Git configuration shows no rule rewriting it.
func discardSecurePush(ctx context.Context, evidence DiscardEvidence, args ...string) error {
	canonical, err := openCanonicalRepository(evidence.Canonical)
	if err != nil {
		return err
	}
	defer canonical.close()
	config, err := gitCanonical(ctx, canonical, "config", "--null", "--list")
	if err != nil {
		return fmt.Errorf("read the Git configuration: %w", err)
	}
	if refusal := discardRewriteRefusal(config, evidence.RemoteURL); refusal != "" {
		return errors.New(refusal)
	}
	return runSecureCleanupGitHelper(ctx, canonical, nil, nil, "", "", append([]string{"push"}, args...)...)
}

// discardPushTag pins the head under a tag that must not exist yet, at the
// validated origin URL.
func discardPushTag(ctx context.Context, evidence DiscardEvidence) error {
	return discardSecurePush(ctx, evidence, "--force-with-lease="+evidence.TagRef+":", evidence.RemoteURL, evidence.HeadSHA+":"+evidence.TagRef)
}

// discardDeleteRemote deletes the remote branch at the validated origin URL
// under an exact lease on the bound SHA: a moved remote refuses.
func discardDeleteRemote(ctx context.Context, evidence DiscardEvidence) error {
	if err := cockpitapproval.Ref(evidence.Branch, evidence.RemoteSHA, true); err != nil {
		return err
	}
	return discardSecurePush(ctx, evidence, "--force-with-lease=refs/heads/"+evidence.Branch+":"+evidence.RemoteSHA,
		evidence.RemoteURL, ":refs/heads/"+evidence.Branch)
}

// discardCheckoutOps are the steps of a checkout removal after its held
// descriptors are open. They are parameters so each failure can be proved.
type discardCheckoutOps struct {
	validate      func(*cleanupWorktreeHandle) error
	read          func(ctx context.Context, dir string, args ...string) (string, error)
	openCanonical func(string) (*canonicalRepository, error)
	remove        func(ctx context.Context, canonical *canonicalRepository, worktree *cleanupWorktreeHandle, path string) error
}

func productionDiscardCheckoutOps() discardCheckoutOps {
	return discardCheckoutOps{
		validate:      func(worktree *cleanupWorktreeHandle) error { return worktree.validate() },
		read:          git,
		openCanonical: openCanonicalRepository,
		remove: func(ctx context.Context, canonical *canonicalRepository, worktree *cleanupWorktreeHandle, path string) error {
			return runSecureCleanupGitHelper(ctx, canonical, worktree.parent, worktree.worktree, worktree.parentPath, path,
				"worktree", "remove", "--force", path)
		},
	}
}

// discardRemoveCheckout rechecks the checkout's branch and head against the
// plan under held descriptors, and that no other checkout or repository sits
// inside it, then force-removes it, dirty files included.
func discardRemoveCheckout(ops discardCheckoutOps) func(context.Context, *discardLock, DiscardEvidence) error {
	return func(ctx context.Context, lock *discardLock, evidence DiscardEvidence) error {
		worktree, err := openCleanupWorktree(lock.handle, CleanupResult{ListResult: evidence.entry})
		if err != nil {
			return err
		}
		defer worktree.close()
		if err := ops.validate(worktree); err != nil {
			return err
		}
		branch, err := ops.read(ctx, evidence.Worktree, "branch", "--show-current")
		if err != nil {
			return err
		}
		head, err := ops.read(ctx, evidence.Worktree, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		if branch != evidence.Branch || head != evidence.HeadSHA {
			return fmt.Errorf("the checkout moved to %s at %s after the plan bound %s at %s; dry-run again", branch, head, evidence.Branch, evidence.HeadSHA)
		}
		registry, err := ops.read(ctx, evidence.Canonical, "worktree", "list", "--porcelain")
		if err != nil {
			return err
		}
		if refusal, err := discardNestedRefusal(evidence.Worktree, parseDiscardCheckouts(registry)); err != nil || refusal != "" {
			if err == nil {
				err = errors.New(refusal)
			}
			return err
		}
		canonical, err := ops.openCanonical(evidence.Canonical)
		if err != nil {
			return err
		}
		defer canonical.close()
		if err := ops.remove(ctx, canonical, worktree, evidence.Worktree); err != nil {
			return err
		}
		// Directories WB created only to hold this checkout are left empty;
		// os.Remove takes nothing that is not.
		_ = os.Remove(filepath.Dir(evidence.Worktree))
		return nil
	}
}

// discardDeleteBranch deletes the local branch only at the bound head, only
// when no checkout holds it and only as a plain ref: a symbolic ref refuses,
// and --no-deref keeps the deletion from following one.
func discardDeleteBranch(ctx context.Context, evidence DiscardEvidence) error {
	return discardDeleteBranchWith(git)(ctx, evidence)
}

// discardDeleteBranchWith takes the Git read its checks use, so each failed
// read can be proved.
func discardDeleteBranchWith(read func(context.Context, string, ...string) (string, error)) func(context.Context, DiscardEvidence) error {
	return func(ctx context.Context, evidence DiscardEvidence) error {
		return discardDeleteCheckedBranch(ctx, read, evidence)
	}
}

func discardDeleteCheckedBranch(ctx context.Context, read func(context.Context, string, ...string) (string, error), evidence DiscardEvidence) error {
	ref := "refs/heads/" + evidence.Branch
	listing, err := read(ctx, evidence.Canonical, discardLocalBranchArgs(ref)...)
	if err != nil {
		return err
	}
	if _, symref := parseDiscardLocalBranch(listing, ref); symref != "" {
		return fmt.Errorf("%s became a symbolic ref to %s; refusing to delete it", ref, symref)
	}
	registry, err := read(ctx, evidence.Canonical, "worktree", "list", "--porcelain")
	if err != nil {
		return err
	}
	for _, checkout := range parseDiscardCheckouts(registry) {
		if checkout.branch == evidence.Branch {
			return fmt.Errorf("branch %s is checked out at %s; refusing to delete it", evidence.Branch, checkout.path)
		}
	}
	if err := cockpitapproval.Ref(evidence.Branch, evidence.HeadSHA, false); err != nil {
		return err
	}
	return discardSecureGit(ctx, evidence.Canonical, "update-ref", "--no-deref", "-d", ref, evidence.HeadSHA)
}

// sealDiscardClaim seals the bound Work Log claim "discarded" at the bound
// head after its checkout is gone. Its event logs stay.
func sealDiscardClaim(home, task string, evidence DiscardEvidence) error {
	claim := evidence.claim
	if claim.ClaimID == "" {
		return nil
	}
	runDir, _, err := openWorkLogRun(home, claim.EffortID, claim.RunID, false)
	if err != nil {
		return fmt.Errorf("open Work Log run: %w", err)
	}
	defer func() { _ = runDir.Close() }()
	recorded, err := readWorkLogClaimAt(runDir, claim.ClaimID)
	if err != nil {
		return err
	}
	if recorded.ClaimID != claim.ClaimID || recorded.Task != task || filepath.Clean(recorded.Worktree) != filepath.Clean(evidence.Worktree) {
		return fmt.Errorf("claim %s does not match the discarded checkout", claim.ClaimID)
	}
	_, err = sealWorkLogTerminal(home, runDir, worktreeclaims.TerminalSealRequest{
		Claim: recorded, FinalCommit: evidence.HeadSHA, Disposition: string(AbortDiscarded),
	})
	return err
}
