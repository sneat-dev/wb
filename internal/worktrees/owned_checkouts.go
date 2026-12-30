package worktrees

import (
	"context"
	"sync"

	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreejournal"
)

// ListOwnedCheckouts reports which linked checkouts have registered owners,
// and on which branch each checkout is. Only WorktreeDir, Branch and Owners are
// set: this is attribution, never proof that a checkout may be removed.
//
// It asks each canonical clone once for its own worktree registry and reads the
// owners from the journal inside each checkout. It contacts no remote and
// changes nothing on disk, so its cost grows with the number of clones rather
// than with a Git inspection of every checkout. Like List without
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
		if checkout.missing || checkout.branch == "" {
			continue
		}
		if owners, err := ports.LifecycleOwnerViews(home, checkout.path); err == nil && len(owners) > 0 {
			results = append(results, ListResult{WorktreeDir: checkout.path, Branch: checkout.branch, Owners: fromClaimOwnerViews(owners)})
		}
	}
	return results
}

// readOnlyOwnerPorts reads the same owners as ownerPorts, without its repair of
// the checkout's Git exclude rule on every open. That repair starts one Git
// process for each checkout and can write to it; the writers of the journal
// keep doing it.
func readOnlyOwnerPorts() worktreeclaims.OwnerPorts {
	journal := localJournalPorts()
	journal.EnsureExclude = func(string) error { return nil }
	journal.ReadEvents = worktreejournal.Store{OpenDirectory: journal.OpenLocalWorkLogDir}.ReadLocalEvents
	ports := ownerPorts()
	ports.ReadEvents = journal.ReadEvents
	ports.ReadForInspection = journal.ReadLocalEventsForInspection
	ports.ActiveHandoff = func(home, worktree string) (worktreeclaims.LegacyHandoff, bool) {
		claim, _, _, err := activeWorkLogClaimReadOnly(home, worktree)
		return legacyHandoffFromClaim(claim, err)
	}
	return ports
}
