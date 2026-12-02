package worktrees

import (
	"context"
	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"strings"
	"testing"
)

func setCockpitApproval(t *testing.T) {
	t.Helper()
	for _, entry := range cockpitapproval.Environment(cockpitapproval.Snapshot{Action: "worktree.retire", Repository: "org/repo", Branch: "feature", Head: "approved", Remote: "remote-approved"}) {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
}
func TestCleanupCustodyRecheckRejectsExpandedRepositoryAndHeadBeforeMutation(t *testing.T) {
	for _, failure := range []string{"repository", "head", "remote"} {
		t.Run(failure, func(t *testing.T) {
			setCockpitApproval(t)
			entry := ListResult{Repository: "org/repo", Branch: "feature", HeadSHA: "approved", RemoteHeadSHA: "remote-approved"}
			switch failure {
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
func TestCleanupCASNeverDeletesARefOutsideOperatorApproval(t *testing.T) {
	setCockpitApproval(t)
	called := false
	if e := invokeCleanupExactRefDelete(cleanupLocalRef, "feature", "changed", func(...string) error { called = true; return nil }); e == nil || called {
		t.Fatal("changed ref reached mutation")
	}
	if e := invokeCleanupExactRefDelete(cleanupRemoteRef, "feature", "remote-approved", func(...string) error { called = true; return nil }); e != nil || !called {
		t.Fatal("exact approved lease rejected")
	}
	result := BranchCleanupResult{Repository: "other/repo"}
	applyBranchCleanupCandidateWithArchive(context.Background(), &result, nil, BranchCleanupOptions{}, nil)
	if result.Outcome != "failed" {
		t.Fatal("bare branch action expanded repository")
	}
}
