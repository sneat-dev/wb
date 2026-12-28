package worktrees

import (
	"context"
	"errors"
	"fmt"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeretire"
	"os"
	"time"
)

// Re-read the same activity signals after slow proof/journal/network phases,
// while the caller still owns the task and checkout descriptors. A nil policy
// keeps explicit named retire/land behavior unchanged.
func recheckGCCleanupActivity(ctx context.Context, options CleanupOptions, entry ListResult, now time.Time) error {
	if p := options.gcPlan; p != nil && (p.Repository != entry.Repository || p.Task != entry.Task || p.Branch != entry.Branch || p.HeadSHA != entry.HeadSHA || p.RemoteHeadSHA != entry.RemoteHeadSHA || p.ClaimID != entry.ClaimID || p.RunID != entry.RunID || p.TargetSHA != entry.RemoteTargetSHA || (options.DeleteRemote && !p.canDeleteOrigin())) {
		return fmt.Errorf("cleanup plan changed for %s, recheck local and origin heads and claim %s/%s", entry.Repository, entry.RunID, entry.ClaimID)
	}
	if options.DeleteRemote && options.ProjectsRoot != "" {
		home, err := wbhome.Root(options.ProjectsRoot)
		if err != nil {
			return err
		}
		holds, err := worktreeretire.Handoffs(home)
		if err != nil {
			return fmt.Errorf("check saved handoffs: %w", err)
		}
		if hold, held := holds[entry.Repository+" "+entry.Branch]; held {
			return fmt.Errorf("saved handoff for %s to %q, check wb branch saved --repo %s before --release-handoff", entry.Branch, hold.RemoteOwner, entry.Repository)
		}
	}
	policy := cleanupGCFreshness(options, entry)
	if policy == nil {
		return nil
	}
	entry.LastActivityAt = LastActivity(ctx, entry)
	if checkoutIsInUse(entry, GCOptions{SessionFreshness: *policy}, now) {
		return fmt.Errorf("cleanup activity changed for %s: %s", entry.Repository, inUseReason(entry, now))
	}
	return nil
}

func cleanupGCFreshness(options CleanupOptions, entry ListResult) *time.Duration {
	if entry.gcFreshness != nil {
		return entry.gcFreshness
	}
	return options.gcFreshness
}

// Registered checkouts are intentionally not resumed as removal residue. Their
// live inventory must still inherit an incomplete GC transaction's exact fence.
func retainedGCCleanupFreshness(home string, entry ListResult) (*time.Duration, error) {
	directory, err := openLifecycleBacklogDirectory(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = directory.Close() }()
	id := lifecycleBacklogID(entry, "removed")
	var record lifecycleBacklogRecord
	if err := readJSONAt(directory, id+".json", &record); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if err := validateLifecycleBacklog(record); err != nil {
		return nil, err
	}
	if record.ID != id {
		return nil, fmt.Errorf("GC recovery record identity changed")
	}
	if record.Stage == lifecycleStageComplete {
		return nil, nil
	}
	return record.GCFreshness, nil
}

func recheckGCBacklogActivity(ctx context.Context, record *lifecycleBacklogRecord) error {
	if record.GCFreshness != nil {
		info, err := os.Lstat(record.WorktreeDir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		} // No physical checkout can be in use; the exact ref lease still applies.
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("GC recovery checkout identity is not a directory")
		}
	}
	return recheckGCCleanupActivity(ctx, CleanupOptions{gcFreshness: record.GCFreshness}, ListResult{Repository: record.Repository, WorktreeDir: record.WorktreeDir}, time.Now())
}
