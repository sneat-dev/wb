//go:build e2e

package worktrees

import (
	"os/exec"
	"strings"
	"testing"
)

//nolint:paralleltest // The synthetic local gh fixture replaces PATH/environment.
func TestE2EPullRequestFixtureScopesOpenViewsWithoutChangingCommitReceipt(t *testing.T) {
	for _, open := range []bool{false, true} {
		state := "closed"
		if open {
			state = "open"
		}
		payload := `[{"number":325,"state":"` + state + `","head":{"ref":"stream/target","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}]`
		installPullRequestResponses(t, payload, "", pullRequestOpenViews{Repository: "acme/app", Head: "stream/target", Base: "main", Open: open})
		for _, endpoint := range []string{"repos/acme/app/commits/abc/pulls", "repos/acme/app/pulls?head=acme%3Astream%2Ftarget&per_page=100&state=open", "repos/acme/app/pulls?base=main&per_page=100&state=open", "repos/acme/app/pulls?head=acme%3Achild&per_page=100&state=open", "repos/acme/app/pulls?base=child&per_page=100&state=open"} {
			raw, err := exec.Command("gh", "api", "--paginate", endpoint).CombinedOutput()
			if err != nil {
				t.Fatalf("fixture query %s: %v %s", endpoint, err, raw)
			}
			want := "[]"
			if strings.Contains(endpoint, "/commits/") || open && (strings.Contains(endpoint, "head=acme%3Astream%2Ftarget&") || strings.Contains(endpoint, "base=main&")) {
				want = payload
			}
			if strings.TrimSpace(string(raw)) != want {
				t.Fatalf("open=%v query=%s: %s; want %s", open, endpoint, raw, want)
			}
		}
	}
}
