package worktrees

import (
	"context"
	"fmt"
)

// A contained source can still be the base of another open pull request.
// This is the same authoritative paginated head/base evidence as bare refs.
func cleanupRemotePullRequestGuard(ctx context.Context, entry ListResult) error {
	if entry.boundRemote != nil {
		return verifyBoundCleanupRemote(ctx, *entry.boundRemote)
	}
	evidence := openBranchPullRequests(ctx, entry.CanonicalDir, entry.Repository, entry.Branch)
	if evidence.err != nil {
		return fmt.Errorf("recheck remote cleanup pull-request evidence: %w", evidence.err)
	}
	if evidence.openHead != nil {
		return fmt.Errorf("remote cleanup branch is the head of open pull request %s", evidence.openHead.URL)
	}
	if evidence.openBase != nil {
		return fmt.Errorf("remote cleanup branch is the base of open pull request %s", evidence.openBase.URL)
	}
	return nil
}
