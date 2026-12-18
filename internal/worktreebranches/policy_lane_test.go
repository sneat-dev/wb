package worktreebranches

import (
	"strings"
	"testing"
)

func TestPlanBranchCleanupNeverSweepsALaneBranch(t *testing.T) {
	t.Parallel()
	results := PlanBranchCleanup([]BranchEntry{
		{Repository: "acme/app", Branch: "lane/task/1", Scope: BranchScopeRemote, Disposition: BranchContained},
		{Repository: "acme/app", Branch: "lane/task/2", Scope: BranchScopeLocal, Disposition: BranchContained},
		{Repository: "acme/app", Branch: "feature/done", Scope: BranchScopeRemote, Disposition: BranchContained},
	}, PolicyOptions{})
	for _, result := range results[:2] {
		if result.Eligible || !strings.Contains(result.SkipReason, "retired only with its task, when its promotion lands") {
			t.Fatalf("lane %s plan = %#v", result.Branch, result)
		}
	}
	if !results[2].Eligible {
		t.Fatalf("an ordinary contained branch was skipped: %#v", results[2])
	}
}
