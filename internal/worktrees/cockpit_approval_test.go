package worktrees

import (
	"context"
	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"strings"
	"testing"
)

func setCockpitApproval(t *testing.T, action string) {
	t.Helper()
	for _, entry := range cockpitapproval.Environment(cockpitapproval.Snapshot{Action: action, Path: "/approved/checkout", Task: "issue", Repository: "org/repo", Branch: "feature", Head: "approved", Remote: "remote-approved"}) {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
}

//nolint:paralleltest // setCockpitApproval installs the approval environment with t.Setenv.
func TestCleanupCustodyRecheckRejectsExpandedRepositoryAndHeadBeforeMutation(t *testing.T) {
	for _, failure := range []string{"repository", "head", "remote", "moved-checkout", "different-task", "bare-branch-approval"} {
		//nolint:paralleltest // each case installs its approval environment with t.Setenv.
		t.Run(failure, func(t *testing.T) {
			action := "worktree.retire"
			if failure == "bare-branch-approval" {
				action = "branch.delete"
			}
			setCockpitApproval(t, action)
			entry := ListResult{WorktreeDir: "/approved/checkout", Task: "issue", Repository: "org/repo", Branch: "feature", HeadSHA: "approved", RemoteHeadSHA: "remote-approved"}
			switch failure {
			case "moved-checkout":
				entry.WorktreeDir = "/different/checkout"
			case "different-task":
				entry.Task = "other-task"
			case "repository":
				entry.Repository = "other/repo"
			case "head":
				entry.HeadSHA = "changed"
			case "remote":
				entry.RemoteHeadSHA = "changed"
			}
			_, e := recheckCleanupMember(context.Background(), cleanupMemberRecheck{}, cleanupMemberRecheckPorts{Validate: func() error { return nil }, Inspect: func(context.Context, cleanupMemberRecheck) (ListResult, error) { return entry, nil }})
			if e == nil {
				t.Fatalf("accepted expanded %s approval", failure)
			}
		})
	}
}

//nolint:paralleltest // setCockpitApproval installs the approval environment with t.Setenv.
func TestCleanupCASNeverDeletesARefOutsideOperatorApproval(t *testing.T) {
	setCockpitApproval(t, "worktree.retire")
	called := false
	if e := invokeCleanupExactRefDelete(cleanupLocalRef, "feature", "changed", func(...string) error { called = true; return nil }); e == nil || called {
		t.Fatal("changed ref reached mutation")
	}
	if e := invokeCleanupExactRefDelete(cleanupRemoteRef, "feature", "remote-approved", func(...string) error { called = true; return nil }); e != nil || !called {
		t.Fatal("exact approved lease rejected")
	}
	result := BranchCleanupResult{Repository: "org/repo"}
	applyBranchCleanupCandidateWithArchive(context.Background(), &result, map[string]string{"org/repo": "/approved/checkout"}, BranchCleanupOptions{}, nil)
	if result.Outcome != "failed" {
		t.Fatal("worktree approval incorrectly admitted bare branch deletion")
	}
}

//nolint:paralleltest // setCockpitApproval installs the approval environment with t.Setenv.
func TestApprovedBareBranchDoesNotResolveToANewCheckout(t *testing.T) {
	setCockpitApproval(t, "branch.delete")
	if !IsQualifiedRetirementBranch(context.Background(), "feature") {
		t.Fatal("approved bare ref would be resolved as a task first")
	}
	if IsQualifiedRetirementBranch(context.Background(), "other") {
		t.Fatal("unapproved bare ref was selected")
	}
	setCockpitApproval(t, "worktree.retire")
	if IsQualifiedRetirementBranch(context.Background(), "feature") {
		t.Fatal("worktree approval was routed to bare-ref cleanup")
	}
}
