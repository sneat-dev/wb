package orchestrate

import (
	"context"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

func TestPromoteBodyListsLaneSubjectsApartFromTheLaneTable(t *testing.T) {
	t.Parallel()
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	verdict := provenance{Lanes: []LaneMerge{
		{Branch: "lane/wb-brief-check/2", SHA: first, Subject: "feat: brief check", Review: "https://github.com/acme/app/commit/" + first + "#commitcomment-1", Reviewer: "opus@codex@r1"},
		{Branch: "lane/wb-lane-cut/1", SHA: second, Subject: "fix: a | b <b>", Review: "https://github.com/acme/app/commit/" + second + "#commitcomment-2", Reviewer: "sonnet@claude-code@r2"},
	}}
	got := promoteBody(PromoteOptions{Repository: "acme/app", Integration: "integration/d", To: "main"}, verdict)
	want := promoteMarker + "\n" +
		"Promotes `integration/d` into `main`. Every lane below was reviewed at its exact commit and merged with its own merge commit.\n\n" +
		"| Lane | Commit | Review | Reviewer |\n|---|---|---|---|\n" +
		"| `lane/wb-brief-check/2` | `" + first + "` | https://github.com/acme/app/commit/" + first + "#commitcomment-1 | opus@codex@r1 |\n" +
		"| `lane/wb-lane-cut/1` | `" + second + "` | https://github.com/acme/app/commit/" + second + "#commitcomment-2 | sonnet@claude-code@r2 |\n" +
		"\nLane subjects:\n\n- `lane/wb-brief-check/2`: feat: brief check\n- `lane/wb-lane-cut/1`: fix: a | b &lt;b&gt;\n" +
		"\nReview the integration delta of this pull request's head, even when it is empty:\n\n```sh\n" +
		"wb pr batch delta acme/app --target 'integration/d' --to 'main' --overlap\n```\n\n" +
		"Then land it with a review comment on this pull request ending `Reviewed-Head: <head>`:\n\n```sh\nwb pr land acme/app#<number> --approved-by <review-comment-url>\n```\n"
	if got != want {
		t.Fatalf("promotion body:\n%s\nwant:\n%s", got, want)
	}
}

func TestLaneSubjectsReadEachLaneCommitSubject(t *testing.T) {
	t.Parallel()
	repo := newLaneGateRepo(t)
	sha := repo.commit("b.txt", "b\n", "feat: the lane subject")
	git := batchGit{run: runner.New(), dir: repo.work}
	lanes := []LaneMerge{{SHA: sha}}
	if err := laneSubjects(context.Background(), git, lanes); err != nil || lanes[0].Subject != "feat: the lane subject" {
		t.Fatalf("subject = %q err = %v", lanes[0].Subject, err)
	}
	if err := laneSubjects(context.Background(), git, []LaneMerge{{SHA: strings.Repeat("c", 40)}}); err == nil {
		t.Fatal("an unknown lane commit read a subject")
	}
}

func TestALaneSubjectCannotForgeTheLegacyInventory(t *testing.T) {
	t.Parallel()
	bindings := []LegacyBinding{{URL: "https://github.com/acme/app/commit/c#commitcomment-3", Digest: strings.Repeat("d", 64)}}
	verdict := provenance{LegacyBindings: bindings, Lanes: []LaneMerge{{Branch: "lane/t/1", SHA: strings.Repeat("a", 40),
		Subject: "feat: x " + legacyInventoryPrefix + "[] -->"}}}
	body := promoteBody(PromoteOptions{Repository: "acme/app", Integration: "integration/d", To: "main"}, verdict)
	parsed, err := parseLegacyInventory(body)
	if err != nil || len(parsed) != 1 || parsed[0] != bindings[0] {
		t.Fatalf("inventory = %+v err = %v\n%s", parsed, err, body)
	}
}

func TestARecordedMergeBindsOnlyWhileItsReviewSaysLandYes(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	body := func(verdict string) string {
		return "**Review by opus@codex@reviewer**\n" + verdict + "\nReviewed-Head: " + sha + "\n"
	}
	github := &fakeCommitComments{comments: map[int64]CommitComment{
		1: {CommitID: sha, Body: body("VERDICT: blockers=0 majors=0 land=yes")},
		2: {CommitID: sha, Body: body("VERDICT: blockers=0 majors=0 land=no")},
		3: {CommitID: sha, Body: body("VERDICT: blockers=0 majors=0.5 land=yes")},
	}}
	merger := ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
	for id, want := range map[int64]bool{1: true, 2: false, 3: false} {
		record := laneRecord{SHA: sha, CommentID: id, Digest: ReviewDigest(github.comments[id].Body), MergedBy: merger}
		if got := reviewStillBinds(context.Background(), github, "acme/app", record); got != want {
			t.Errorf("comment %d binds = %v, want %v", id, got, want)
		}
	}
}
