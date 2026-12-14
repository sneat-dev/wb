package githubchecks

import (
	"context"
	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"github.com/sneat-dev/wb/internal/githubobserver/testfixture"
	"strings"
	"testing"
)

//nolint:paralleltest // InstallGH and the Cockpit approval environment use t.Setenv.
func TestLandingProviderReadRefusesAHeadOutsideCockpitApproval(t *testing.T) {
	state := testfixture.InstallGH(t, orchCovVendoredGHScript)
	t.Setenv("ORCHCOV_GH_STATE", state.Dir)
	state.Answer(t, "pull", `{"number":7,"state":"open","head":{"ref":"feature","sha":"changed"},"base":{"ref":"main","sha":"base"}}`)
	for _, entry := range cockpitapproval.Environment(cockpitapproval.Snapshot{Action: "pr.land", Repository: "org/repo", Number: 7, Branch: "feature", Head: "approved", Base: "main@base"}) {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}
	if _, e := ReadPullRequest(context.Background(), "org/repo", "7"); e == nil || !strings.Contains(e.Error(), "Cockpit approval changed") {
		t.Fatalf("changed candidate accepted %v", e)
	}
}
