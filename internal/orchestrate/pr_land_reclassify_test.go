package orchestrate

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/mechanicalchange"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

const (
	reclassifiedFrom = "cccccccccccccccccccccccccccccccccccccccc"
	reclassifiedTo   = "dddddddddddddddddddddddddddddddddddddddd"
)

// #1107: the decision table for a head adopted after the first one was
// classified. Refuse instead of prove: an incomplete listing is unverified,
// a fresh application-code verdict needs a review even on WB's own update
// merge, and only a bot pull request that fails the authorship check alone
// keeps its verdict across a proven update merge.
//
//nolint:paralleltest // swaps the package's GitHub-read and proof seams
func TestReclassifyAdoptedHeadRefusesWhatItCannotShow(t *testing.T) {
	previousFiles, previousVerdict := adoptedHeadChangedFiles, adoptedHeadVerdict
	previousCheckout, previousParents, previousProof := resolveReviewCheckout, reviewCommitParents, reviewHeadAdvanceProof
	t.Cleanup(func() {
		adoptedHeadChangedFiles, adoptedHeadVerdict = previousFiles, previousVerdict
		resolveReviewCheckout, reviewCommitParents, reviewHeadAdvanceProof = previousCheckout, previousParents, previousProof
	})
	resolveReviewCheckout = func(context.Context, PullRequestLandOptions, githubchecks.PullRequestView) (string, string, bool) {
		return "/checkout", "feature", true
	}
	reviewCommitParents = func(context.Context, string, string) ([]string, error) {
		return []string{reclassifiedFrom, "target"}, nil
	}

	workflowBump := []mechanicalchange.ChangedFile{{
		Filename: ".github/workflows/ci.yml", Status: "modified",
		ContentsURL: "https://api.github.com/repos/acme/app/contents/.github/workflows/ci.yml?ref=" + reclassifiedTo,
		Patch:       "@@ -1,2 +1,2 @@\n-      - uses: actions/checkout@v4\n+      - uses: actions/checkout@v5\n",
	}}
	appCode := []mechanicalchange.ChangedFile{{Filename: "main.go", Status: "modified", Patch: "@@ -1 +1,2 @@\n package app\n+// changed\n"}}
	authorshipOnly := mechanicalchange.MechanicalVerdict{Reasons: []string{"not every commit is a verified dependency bot's"}}
	appVerdict := mechanicalchange.MechanicalVerdict{Reasons: []string{"main.go is not a dependency manifest"}, NonManifest: []string{"main.go"}}

	for _, row := range []struct {
		name         string
		login        string
		files        []mechanicalchange.ChangedFile
		filesErr     error
		reported     int
		verdict      mechanicalchange.MechanicalVerdict
		mechanical   bool
		proven       bool
		wantErr      bool
		wantCode     string
		wantMech     bool
		wantEvidence string
	}{
		{name: "the listing cannot be read", files: nil, filesErr: errors.New("502"), mechanical: true, wantErr: true},
		{name: "GitHub reports more files than it listed", files: appCode, reported: 2, mechanical: true, wantCode: LandRefusalReviewUnverified},
		{name: "no file count was reported", files: appCode, reported: 0, mechanical: true, wantCode: LandRefusalReviewUnverified},
		{name: "a listing at GitHub's cap", files: appCode, reported: maxListedPullRequestFiles, mechanical: true, wantCode: LandRefusalReviewUnverified},
		{name: "still mechanical", files: workflowBump, reported: 1, verdict: mechanicalchange.MechanicalVerdict{Mechanical: true}, mechanical: true, wantMech: true},
		{name: "a reviewed landing keeps needing its review", files: appCode, reported: 1, verdict: appVerdict,
			wantEvidence: "main.go is not a dependency manifest"},
		{name: "fresh application code on a proven update merge", login: "renovate[bot]", files: appCode, reported: 1, verdict: appVerdict,
			mechanical: true, proven: true, wantCode: LandRefusalUnapprovedPatch},
		{name: "a person's pull request failing authorship", login: "alex", files: workflowBump, reported: 1, verdict: authorshipOnly,
			mechanical: true, proven: true, wantCode: LandRefusalUnapprovedPatch},
		{name: "a bot's bump failing only authorship on WB's proven update merge", login: "renovate[bot]", files: workflowBump, reported: 1,
			verdict: authorshipOnly, mechanical: true, proven: true, wantMech: true, wantEvidence: "bot authorship carried"},
		{name: "a bot's bump failing only authorship on an unproven head", login: "renovate[bot]", files: workflowBump, reported: 1,
			verdict: authorshipOnly, mechanical: true, wantCode: LandRefusalUnapprovedPatch},
	} {
		//nolint:paralleltest // Rows swap the same package-level seams the parent installed.
		t.Run(row.name, func(t *testing.T) {
			adoptedHeadChangedFiles = func(context.Context, string, string) ([]mechanicalchange.ChangedFile, error) {
				return row.files, row.filesErr
			}
			adoptedHeadVerdict = func(context.Context, string, string, githubchecks.PullRequestView, []mechanicalchange.ChangedFile) mechanicalchange.MechanicalVerdict {
				return row.verdict
			}
			reviewHeadAdvanceProof = func(context.Context, Git, runner.Runner, string, string, string, string, string, string, string) (bool, error) {
				return row.proven, nil
			}
			view := githubchecks.PullRequestView{Title: "chore(deps): update actions/checkout to v5", ChangedFiles: row.reported}
			view.User.Login, view.Head.SHA = row.login, reclassifiedTo
			result := PullRequestLandResult{Mechanical: row.mechanical, ChangedFiles: []string{"stale.txt"}, Evidence: map[string]string{}}
			options := PullRequestLandOptions{Repository: "acme/app", run: runnertest.New(t).Expect(func(runnertest.Call) bool { return true }, runner.Result{}, nil)}

			refusal, err := reclassifyAdoptedHead(context.Background(), options, view, reclassifiedFrom, "7", &result)
			if row.wantErr {
				if err == nil {
					t.Fatal("an unreadable listing did not stop the landing")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			gotCode := ""
			if refusal != nil {
				gotCode = refusal.code
			}
			if gotCode != row.wantCode || (row.wantCode == "" && result.Mechanical != row.wantMech) {
				t.Fatalf("refusal = %+v, mechanical = %v", refusal, result.Mechanical)
			}
			if len(result.ChangedFiles) != len(row.files) || (len(row.files) > 0 && result.ChangedFiles[0] != row.files[0].Filename) {
				t.Fatalf("changed files not refreshed: %v", result.ChangedFiles)
			}
			if row.wantEvidence != "" && !strings.Contains(result.Evidence["not_mechanical_because"]+result.Evidence["classification"], row.wantEvidence) {
				t.Fatalf("evidence = %+v", result.Evidence)
			}
			if refusal != nil && (refusal.command == "" || !strings.Contains(refusal.command, "wb pr land acme/app#7")) {
				t.Fatalf("command = %q", refusal.command)
			}
		})
	}
}
