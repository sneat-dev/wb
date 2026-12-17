package orchestrate

import (
	"context"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

func TestPromoteBodyListsEachLaneSubjectNextToItsSHAAndReviewer(t *testing.T) {
	t.Parallel()
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	verdict := provenance{Lanes: []LaneMerge{
		{Branch: "lane/wb-brief-check/2", SHA: first, Subject: "feat: brief check", Review: "https://github.com/acme/app/commit/" + first + "#commitcomment-1", Reviewer: "opus@codex@r1"},
		{Branch: "lane/wb-lane-cut/1", SHA: second, Subject: "fix: a | b", Review: "https://github.com/acme/app/commit/" + second + "#commitcomment-2", Reviewer: "sonnet@claude-code@r2"},
	}}
	got := promoteBody(PromoteOptions{Repository: "acme/app", Integration: "integration/d", To: "main"}, verdict)
	want := promoteMarker + "\n" +
		"Promotes `integration/d` into `main`. Every lane below was reviewed at its exact commit and merged with its own merge commit.\n\n" +
		"| Lane | Commit | Subject | Review | Reviewer |\n|---|---|---|---|---|\n" +
		"| `lane/wb-brief-check/2` | `" + first + "` | feat: brief check | https://github.com/acme/app/commit/" + first + "#commitcomment-1 | opus@codex@r1 |\n" +
		"| `lane/wb-lane-cut/1` | `" + second + "` | fix: a \\| b | https://github.com/acme/app/commit/" + second + "#commitcomment-2 | sonnet@claude-code@r2 |\n" +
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
