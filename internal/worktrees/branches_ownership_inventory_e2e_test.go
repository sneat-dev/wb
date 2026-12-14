//go:build e2e

package worktrees

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

//nolint:paralleltest // newGitFixture isolates HOME, XDG_CONFIG_HOME and the WB home with t.Setenv.
func TestE2EBranchOwnershipInventoryOmitsDispositionEvidence(t *testing.T) {
	fixture := newGitFixture(t)
	created, err := Create(context.Background(), []string{"acme/app"}, CreateOptions{
		ProjectsRoot: fixture.projectsRoot, Operation: "ownership-inventory", WorkLog: WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(created[0].WorktreeDir, "dirty.txt"), []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseline := &ownershipInventoryObservation{Runner: runner.New()}
	listed, err := ListWithDiagnostics(withGitRunner(context.Background(), baseline), ListOptions{ProjectsRoot: fixture.projectsRoot, Filter: "acme/app"})
	if err != nil || len(listed.Results) != 1 {
		t.Fatalf("baseline inventory: %+v %v", listed, err)
	}
	// A deleted target must not hide a currently owned branch.
	gitTest(t, fixture.canonical, "update-ref", "-d", "refs/remotes/origin/main")
	observation := &ownershipInventoryObservation{Runner: runner.New()}
	index, diagnostic := branchInUseIndex(withGitRunner(context.Background(), observation), fixture.projectsRoot, "acme/app")
	if diagnostic != "" || index[branchInUseKey("acme/app", created[0].Branch)] != "ownership-inventory" {
		t.Fatalf("owned branch missing: %v %q", index, diagnostic)
	}
	for _, call := range observation.calls {
		for _, forbidden := range []string{" status ", " merge-base ", " show ", " fetch ", " ls-remote "} {
			if strings.Contains(" "+call+" ", forbidden) {
				t.Fatalf("ownership queried disposition: %s", call)
			}
		}
	}
	if len(observation.calls) >= len(baseline.calls) {
		t.Fatalf("queries did not decrease: ownership=%d baseline=%d", len(observation.calls), len(baseline.calls))
	}
	t.Logf("ownership inventory executed %d Git queries versus full inventory %d", len(observation.calls), len(baseline.calls))
	alias := filepath.Join(t.TempDir(), "projects-alias")
	if err := os.Symlink(fixture.projectsRoot, alias); err != nil {
		t.Fatal(err)
	}
	aliasIndex, diagnostic := branchInUseIndex(context.Background(), alias, "acme/app")
	if diagnostic != "" || aliasIndex[branchInUseKey("acme/app", created[0].Branch)] != "ownership-inventory" {
		t.Fatalf("alias hid owner: %v %q", aliasIndex, diagnostic)
	}
}
