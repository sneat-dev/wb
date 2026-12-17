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
// classified. Refuse instead of prove: a listing that is unreadable,
// incomplete or served for another commit is unverified, and any fresh
// non-mechanical verdict needs a review, even a bot's bump on WB's own proven
// update merge (founder decision 2026-12-16).
//
//nolint:paralleltest // swaps the package's GitHub-read seams
func TestReclassifyAdoptedHeadRefusesWhatItCannotShow(t *testing.T) {
	previousFiles, previousVerdict := adoptedHeadChangedFiles, adoptedHeadVerdict
	t.Cleanup(func() { adoptedHeadChangedFiles, adoptedHeadVerdict = previousFiles, previousVerdict })

	workflowBump := []mechanicalchange.ChangedFile{{
		Filename: ".github/workflows/ci.yml", Status: "modified",
		ContentsURL: "https://api.github.com/repos/acme/app/contents/.github/workflows/ci.yml?ref=" + reclassifiedTo,
		Patch:       "@@ -1,2 +1,2 @@\n-      - uses: actions/checkout@v4\n+      - uses: actions/checkout@v5\n",
	}}
	appCode := []mechanicalchange.ChangedFile{{Filename: "main.go", Status: "modified", Patch: "@@ -1 +1,2 @@\n package app\n+// changed\n",
		ContentsURL: "https://api.github.com/repos/acme/app/contents/main.go?ref=" + reclassifiedTo}}
	otherCommit := []mechanicalchange.ChangedFile{{Filename: "main.go", Status: "modified",
		ContentsURL: "https://api.github.com/repos/acme/app/contents/main.go?ref=" + reclassifiedFrom}}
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
		wantCode     string
		wantMech     bool
		wantEvidence string
		wantReason   string
	}{
		{name: "the listing cannot be read", files: nil, filesErr: errors.New("502"), mechanical: true, wantCode: LandRefusalReviewUnverified},
		{name: "a file listed for another commit", files: otherCommit, reported: 1, mechanical: true, wantCode: LandRefusalReviewUnverified},
		{name: "GitHub reports more files than it listed", files: appCode, reported: 2, mechanical: true, wantCode: LandRefusalReviewUnverified},
		{name: "no file count was reported", files: appCode, reported: 0, mechanical: true, wantCode: LandRefusalReviewUnverified},
		{name: "a listing at GitHub's cap", files: nil, filesErr: errors.New("not read: the cap is known first"), reported: maxListedPullRequestFiles, mechanical: true, wantCode: LandRefusalReviewUnverified,
			wantReason: "Narrow the pull request below the cap"},
		{name: "still mechanical", files: workflowBump, reported: 1, verdict: mechanicalchange.MechanicalVerdict{Mechanical: true}, mechanical: true, wantMech: true},
		{name: "a reviewed landing keeps needing its review", files: appCode, reported: 1, verdict: appVerdict,
			wantEvidence: "main.go is not a dependency manifest"},
		{name: "fresh application code after WB's own update merge", login: "renovate[bot]", files: appCode, reported: 1, verdict: appVerdict,
			mechanical: true, wantCode: LandRefusalUnapprovedPatch},
		{name: "a person's pull request failing authorship", login: "alex", files: workflowBump, reported: 1, verdict: authorshipOnly,
			mechanical: true, wantCode: LandRefusalUnapprovedPatch},
		{name: "a bot's bump failing only authorship after WB's own update merge", login: "renovate[bot]", files: workflowBump, reported: 1,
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
			view := githubchecks.PullRequestView{Title: "chore(deps): update actions/checkout to v5", ChangedFiles: row.reported}
			view.User.Login, view.Head.SHA = row.login, reclassifiedTo
			result := PullRequestLandResult{Mechanical: row.mechanical, ChangedFiles: []string{"stale.txt"}, Evidence: map[string]string{}}
			options := PullRequestLandOptions{Repository: "acme/app", NoUpdateBranch: true, run: runnertest.New(t).Expect(func(runnertest.Call) bool { return true }, runner.Result{}, nil)}

			refusal := reclassifyAdoptedHead(context.Background(), options, view, reclassifiedFrom, "7", &result)
			gotCode := ""
			if refusal != nil {
				gotCode = refusal.code
			}
			if gotCode != row.wantCode || (row.wantCode == "" && result.Mechanical != row.wantMech) {
				t.Fatalf("refusal = %+v, mechanical = %v", refusal, result.Mechanical)
			}
			listed := row.filesErr == nil && row.reported < maxListedPullRequestFiles
			if listed && (len(result.ChangedFiles) != len(row.files) || (len(row.files) > 0 && result.ChangedFiles[0] != row.files[0].Filename)) {
				t.Fatalf("changed files not refreshed: %v", result.ChangedFiles)
			}
			if row.wantEvidence != "" && !strings.Contains(result.Evidence["not_mechanical_because"]+result.Evidence["classification"], row.wantEvidence) {
				t.Fatalf("evidence = %+v", result.Evidence)
			}
			if row.wantReason != "" && (refusal == nil || !strings.Contains(refusal.reason, row.wantReason)) {
				t.Fatalf("refusal = %+v, want a reason naming %q", refusal, row.wantReason)
			}
			if row.reported >= maxListedPullRequestFiles {
				if refusal == nil || refusal.command != "" {
					t.Fatalf("a capped listing printed a rerun command: %+v", refusal)
				}
				return
			}
			if refusal != nil && (!strings.HasPrefix(refusal.command, "wb pr land acme/app#7 ") || !strings.Contains(refusal.command, "--no-update-branch")) {
				t.Fatalf("command = %q, want the full invocation with its flags", refusal.command)
			}
			if gotCode == LandRefusalUnapprovedPatch && !strings.Contains(refusal.command, "--approved-by '<a review naming Reviewed-Head: "+reclassifiedTo+">'") {
				t.Fatalf("command = %q, want a quoted approval placeholder naming the head", refusal.command)
			}
		})
	}
}
