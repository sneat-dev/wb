package worktrees

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
)

// ListOwnedCheckouts reports which linked checkouts have registered owners,
// and on which branch each checkout is. Only WorktreeDir, Branch and Owners are
// set: this is attribution, never proof that a checkout may be removed.
//
// It asks each canonical clone once for its own worktree registry and reads the
// owners from the journal inside each checkout. That registry read is the only
// Git process it starts for a clone, however many checkouts the clone has. It
// contacts no remote and changes nothing on disk. Like List without
// IncludeDetached, it leaves out a detached checkout.
//
// What cannot be read is left out too: a clone whose registry fails, or a
// checkout that this user may not read. The error then says so, next to the
// owners that were found, so that the caller can show both.
func ListOwnedCheckouts(ctx context.Context, projectsRoot string) ([]ListResult, error) {
	resolution, err := wbhome.Resolve(projectsRoot)
	if err != nil {
		return nil, err
	}
	clones, _ := discoverCanonicalClones(resolution.Root)
	owned := make([][]ListResult, len(clones))
	unreadable := make([][]error, len(clones))
	owners := readOnlyOwnerPorts()
	jobs := make(chan int)
	var readers sync.WaitGroup
	for range min(DefaultInspectWorkers, len(clones)) {
		readers.Go(func() {
			for index := range jobs {
				owned[index], unreadable[index] = ownedCheckoutsOf(ctx, owners, resolution.Write.Home, clones[index].path)
			}
		})
	}
	for index := range clones {
		jobs <- index
	}
	close(jobs)
	readers.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var results []ListResult
	for _, checkouts := range owned {
		results = append(results, checkouts...)
	}
	if failures := slices.Concat(unreadable...); len(failures) > 0 {
		return results, fmt.Errorf("%d clones or checkouts cannot be read and are left out, the first: %w", len(failures), failures[0])
	}
	return results, nil
}

func ownedCheckoutsOf(ctx context.Context, ports worktreeclaims.OwnerPorts, home, clone string) (results []ListResult, unreadable []error) {
	if ctx.Err() != nil || canonicalRegistryDefinitelyEmpty(clone) {
		return nil, nil
	}
	linked, err := linkedWorktreesOf(ctx, clone)
	if err != nil {
		return nil, []error{fmt.Errorf("worktree registry of %s: %w", clone, err)}
	}
	for _, checkout := range linked {
		if ctx.Err() != nil {
			return nil, nil
		}
		if checkout.missing || checkout.branch == "" {
			// Git calls a checkout prunable, or names no branch, also when it may
			// not look there.
			if err := deniedCheckout(checkout.path); err != nil {
				unreadable = append(unreadable, err)
			}
			continue
		}
		ports.ActiveHandoff = func(home, worktree string) (worktreeclaims.LegacyHandoff, bool) {
			return legacyHandoffFromClaim(recordedClaimOf(home, worktree, checkout.branch, checkout.head))
		}
		owners, err := ports.LifecycleOwnerViews(home, checkout.path)
		if errors.Is(err, fs.ErrPermission) {
			unreadable = append(unreadable, fmt.Errorf("owners of %s: %w", checkout.path, err))
		}
		if err != nil || len(owners) == 0 {
			continue
		}
		if !stillRegistered(clone, checkout) {
			if err := deniedCheckout(checkout.path); err != nil {
				unreadable = append(unreadable, err)
			}
			continue
		}
		results = append(results, ListResult{WorktreeDir: checkout.path, Branch: checkout.branch, Owners: fromClaimOwnerViews(owners)})
	}
	return results, unreadable
}

// deniedCheckout returns the error when this user may not read the Git pointer
// of the checkout at path, or the HEAD that it leads to. It opens regular files
// only, because opening a named pipe would wait for its other end.
func deniedCheckout(path string) error {
	for _, name := range []string{filepath.Join(path, ".git"), filepath.Join(gitAdminDirectoryFor(path), "HEAD")} {
		info, err := os.Stat(name)
		if err == nil && info.Mode().IsRegular() {
			var file *os.File
			if file, err = os.Open(name); err == nil { //nolint:gosec // a path from Git's own registry, opened and closed only
				_ = file.Close()
			}
		}
		if errors.Is(err, fs.ErrPermission) {
			return err
		}
	}
	return nil
}

// stillRegistered reports whether the directory at the path of checkout still is
// the one that clone registered on that branch. Another checkout can take the
// path after Git listed it, so this is asked after the journal was read there.
// A reftable repository keeps only a stub in HEAD, which names no branch. With
// core.preferSymlinkRefs, HEAD is a link whose target is the branch.
func stillRegistered(clone string, checkout linkedWorktree) bool {
	admin := gitAdminDirectoryFor(checkout.path)
	registry, registryErr := os.Stat(filepath.Join(clone, ".git", "worktrees"))
	parent, parentErr := os.Stat(filepath.Dir(admin))
	head, headErr := os.Readlink(filepath.Join(admin, "HEAD"))
	if headErr != nil {
		var content []byte
		content, headErr = os.ReadFile(filepath.Join(admin, "HEAD"))
		head = strings.TrimPrefix(strings.TrimSpace(string(content)), "ref: ")
	}
	branch := strings.TrimPrefix(head, "refs/heads/")
	return registryErr == nil && parentErr == nil && headErr == nil && os.SameFile(registry, parent) &&
		(branch == checkout.branch || branch == ".invalid")
}

// readOnlyOwnerPorts reads the same owners as ownerPorts from files alone. The
// ordinary reader repairs the checkout's Git exclude rule on every open, and it
// proves the claim behind an old parked journal with Git, which can end in a
// question to the remote. An attribution needs neither: ownedCheckoutsOf sets a
// reader of that claim for each checkout.
func readOnlyOwnerPorts() worktreeclaims.OwnerPorts {
	journal := localJournalPorts()
	journal.EnsureExclude = func(string) error { return nil }
	journal.ReadEvents = readOnlyLocalEvents
	ports := ownerPorts()
	ports.ReadEvents = readOnlyLocalEvents
	ports.ReadForInspection = journal.ReadLocalEventsForInspection
	return ports
}

// recordedClaimOf reads the active private claim that the checkout's projection
// names, and checks it against the recorded placement and the branch that Git
// listed for the checkout. Like the full claim proof, it accepts the durable
// intent of a relocation that was interrupted before its receipt, when that
// intent names this place and its commit head. It does not compare the origin,
// so it is good for display and no authority to change the checkout.
func recordedClaimOf(home, worktree, branch, head string) (workLogClaim, error) {
	claims := activeClaimPorts()
	claims.Corroborate = func(string, string, workLogProjection) error { return nil }
	claim, projection, _, err := claims.ActiveWorkLogClaimReadOnly(home, worktree)
	if err != nil {
		return workLogClaim{}, err
	}
	if err := validateStaticWorkLogClaim(claim, projection.EffortID, projection.RunID); err != nil {
		return workLogClaim{}, err
	}
	if claim.ClaimID != projection.ClaimID {
		return workLogClaim{}, fmt.Errorf("claim %s does not match the projected claim %s", claim.ClaimID, projection.ClaimID)
	}
	if branch != claim.Branch {
		return workLogClaim{}, fmt.Errorf("live branch %q does not match private claim %q", branch, claim.Branch)
	}
	placement, err := resolveRelocationChain(home, claim)
	if err != nil {
		return workLogClaim{}, err
	}
	if placement.worktree != filepath.Clean(worktree) {
		intent, _, err := pendingRelocationIntent(home, claim, worktree, branch, head)
		if err != nil || intent == nil || intent.To == workLogRelocationLegacyCheckout {
			return workLogClaim{}, fmt.Errorf("the claim records the checkout at %s, not at %s", placement.worktree, worktree)
		}
	}
	return claim, nil
}
