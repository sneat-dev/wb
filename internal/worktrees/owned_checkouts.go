package worktrees

import (
	"context"
	"fmt"
	"path/filepath"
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
// IncludeDetached, it leaves out a detached checkout, and one that cannot be
// read is left out instead of failing the listing.
func ListOwnedCheckouts(ctx context.Context, projectsRoot string) ([]ListResult, error) {
	resolution, err := wbhome.Resolve(projectsRoot)
	if err != nil {
		return nil, err
	}
	clones, _ := discoverCanonicalClones(resolution.Root)
	owned := make([][]ListResult, len(clones))
	owners := readOnlyOwnerPorts()
	jobs := make(chan int)
	var readers sync.WaitGroup
	for range min(DefaultInspectWorkers, len(clones)) {
		readers.Go(func() {
			for index := range jobs {
				owned[index] = ownedCheckoutsOf(ctx, owners, resolution.Write.Home, clones[index].path)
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
	return results, nil
}

func ownedCheckoutsOf(ctx context.Context, ports worktreeclaims.OwnerPorts, home, clone string) []ListResult {
	if ctx.Err() != nil || canonicalRegistryDefinitelyEmpty(clone) {
		return nil
	}
	linked, err := linkedWorktreesOf(ctx, clone)
	if err != nil {
		return nil
	}
	var results []ListResult
	for _, checkout := range linked {
		if ctx.Err() != nil {
			return nil
		}
		if checkout.missing || checkout.branch == "" {
			continue
		}
		if owners, err := ports.LifecycleOwnerViews(home, checkout.path); err == nil && len(owners) > 0 {
			results = append(results, ListResult{WorktreeDir: checkout.path, Branch: checkout.branch, Owners: fromClaimOwnerViews(owners)})
		}
	}
	return results
}

// readOnlyOwnerPorts reads the same owners as ownerPorts from files alone. The
// ordinary reader repairs the checkout's Git exclude rule on every open, and it
// proves the claim behind an old parked journal with Git, which can end in a
// question to the remote. An attribution needs neither.
func readOnlyOwnerPorts() worktreeclaims.OwnerPorts {
	journal := localJournalPorts()
	journal.EnsureExclude = func(string) error { return nil }
	journal.ReadEvents = readOnlyLocalEvents
	ports := ownerPorts()
	ports.ReadEvents = readOnlyLocalEvents
	ports.ReadForInspection = journal.ReadLocalEventsForInspection
	ports.ActiveHandoff = func(home, worktree string) (worktreeclaims.LegacyHandoff, bool) {
		return legacyHandoffFromClaim(recordedClaimOf(home, worktree))
	}
	return ports
}

// recordedClaimOf reads the active private claim that the checkout's projection
// names, and checks it against the recorded placement only. It does not look at
// the live branch or commit, so it is no authority to change the checkout.
func recordedClaimOf(home, worktree string) (workLogClaim, error) {
	claims := activeClaimPorts()
	claims.Corroborate = func(string, string, workLogProjection) error { return nil }
	claim, projection, _, err := claims.ActiveWorkLogClaimReadOnly(home, worktree)
	if err != nil {
		return workLogClaim{}, err
	}
	if err := validateStaticWorkLogClaim(claim, projection.EffortID, projection.RunID); err != nil {
		return workLogClaim{}, err
	}
	placement, err := resolveRelocationChain(home, claim)
	if err != nil {
		return workLogClaim{}, err
	}
	if placement.worktree != filepath.Clean(worktree) {
		return workLogClaim{}, fmt.Errorf("the claim records the checkout at %s, not at %s", placement.worktree, worktree)
	}
	return claim, nil
}
