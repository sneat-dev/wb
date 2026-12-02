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
func TestWorkerEnvironmentActivatesAdditionalCustodyFence(t *testing.T) {
	s := Snapshot{Action: "branch.delete", Repository: "org/repo", Branch: "feature", Head: "local", Remote: "remote", Base: "main@base", Number: 0}
	for _, entry := range Environment(s) {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
	if current() != s {
		t.Fatalf("environment lost approved identity %+v", current())
	}
	if e := Ref("feature", "local", false); e != nil {
		t.Fatal(e)
	}
	if e := Repository("org/repo"); e != nil {
		t.Fatal(e)
	}
	if e := Repository("other/repo"); e == nil {
		t.Fatal("expanded approval to another repository")
	}
	if e := PullRequest("org/repo", 7, "feature", "moved", "main@base", false); e != nil {
		t.Fatal(e)
	}
	if os.Getenv(prefix+"ACTION") != "branch.delete" {
		t.Fatal("missing action")
	}
}
