package cockpitapproval

import (
	"os"
	"strings"
	"testing"
)

func TestExactDeletionAndProviderGuardsAddNoAuthority(t *testing.T) {
	t.Parallel()
	s := Snapshot{Action: "worktree.retire", Repository: "org/repo", Branch: "feature", Head: "local", Remote: "remote"}
	for _, tc := range []struct {
		branch, head   string
		remote, refuse bool
	}{{"feature", "local", false, false}, {"feature", "remote", true, false}, {"other", "local", false, true}, {"feature", "changed", false, true}, {"feature", "changed", true, true}, {"feature", "", true, true}} {
		if e := checkRef(s, tc.branch, tc.head, tc.remote); (e != nil) != tc.refuse {
			t.Fatalf("ref %+v error=%v", tc, e)
		}
	}
	if e := checkRef(Snapshot{}, "any", "any", true); e != nil {
		t.Fatal(e)
	}
	pr := Snapshot{Action: "pr.land", Repository: "org/repo", Number: 7, Branch: "feature", Head: "approved", Base: "main@base"}
	for _, tc := range []struct {
		repo               string
		n                  int
		branch, head, base string
		merged, refuse     bool
	}{{"org/repo", 7, "feature", "approved", "main@base", false, false}, {"org/repo", 7, "feature", "approved", "main@new", false, true}, {"org/repo", 7, "feature", "approved", "main@new", true, false}, {"org/repo", 7, "feature", "changed", "main@base", false, true}, {"org/repo", 7, "other", "approved", "main@base", false, true}, {"other/repo", 7, "feature", "other", "other", false, false}, {"org/repo", 8, "feature", "other", "other", false, false}} {
		if e := checkPR(pr, tc.repo, tc.n, tc.branch, tc.head, tc.base, tc.merged); (e != nil) != tc.refuse {
			t.Fatalf("provider %+v error=%v", tc, e)
		}
	}
	if e := checkPR(Snapshot{}, "any", 0, "", "", "", false); e != nil {
		t.Fatal(e)
	}
}

//nolint:paralleltest // t.Setenv installs the signed WB_COCKPIT_APPROVED_* environment the fence reads.
func TestWorkerEnvironmentActivatesAdditionalCustodyFence(t *testing.T) {
	s := Snapshot{Action: "branch.delete", Repository: "org/repo", Path: "/local/repo", Branch: "feature", Head: "local", Remote: "remote", Base: "main@base", Number: 0}
	for _, entry := range Environment(s) {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
	if !SelectsBareBranch(s.Branch) || SelectsBareBranch("other") {
		t.Fatal("typed branch approval did not select its exact bare ref")
	}
	if current() != s {
		t.Fatalf("environment lost approved identity %+v", current())
	}
	if e := Ref("feature", "local", false); e != nil {
		t.Fatal(e)
	}
	if e := RetirementTarget("branch.delete", "org/repo", "/local/repo", ""); e != nil {
		t.Fatal(e)
	}
	if e := RetirementTarget("branch.delete", "other/repo", "/local/repo", ""); e == nil {
		t.Fatal("expanded approval to another repository")
	}
	if e := PullRequest("org/repo", 7, "feature", "moved", "main@base", false); e != nil {
		t.Fatal(e)
	}
	if os.Getenv(prefix+"ACTION") != "branch.delete" {
		t.Fatal("missing action")
	}
}

//nolint:paralleltest // t.Setenv installs the signed WB_COCKPIT_APPROVED_* environment the fence reads.
func TestRetirementTargetPreservesTheApprovedKindAndCheckout(t *testing.T) {
	s := Snapshot{Action: "worktree.retire", Repository: "org/repo", Path: "/local/checkout", Task: "issue"}
	for _, entry := range Environment(s) {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
	for _, tc := range []struct {
		action, path, task string
		wantError          bool
	}{
		{"worktree.retire", s.Path, s.Task, false},
		{"branch.delete", s.Path, "", true},
		{"worktree.retire", s.Path, "unrelated", true},
		{"worktree.retire", s.Path, "", true},
		{"worktree.retire", "/elsewhere", s.Task, true},
	} {
		if err := RetirementTarget(tc.action, s.Repository, tc.path, tc.task); (err != nil) != tc.wantError {
			t.Errorf("action=%q path=%q task=%q err=%v", tc.action, tc.path, tc.task, err)
		}
	}
	t.Setenv(prefix+"ACTION", "")
	if err := RetirementTarget("worktree.retire", "another/repo", "/another/path", "other-task"); err != nil {
		t.Fatal(err)
	}
}
