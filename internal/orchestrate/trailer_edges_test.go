package orchestrate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// Trailers honour git's scissors line: it and everything after it are not
// message, under any comment character -- and agree with git's own
// %(trailers) under that comment character. A line that is itself a
// trailer is never a scissors line.
func TestTrailerValuesEndTheMessageAtTheScissorsLine(t *testing.T) {
	t.Parallel()
	repo := newLaneGateRepo(t)
	cutLine := " ------------------------ >8 ------------------------"
	for _, test := range []struct {
		comment, message, want string
	}{
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n#" + cutLine + "\nWb-Lane-Cut: lane/t/9\n", "lane/t/1"},
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n\n#" + cutLine + "\nfree\n", "lane/t/1"},
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n\n#" + cutLine + "\nWb-Lane-Cut: lane/t/8\n#" + cutLine + "\nfree\n", "lane/t/1"},
		{"#", "#" + cutLine + "\ncut\n\nWb-Lane-Cut: lane/t/1\n", ""},
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n#" + cutLine, "lane/t/1"},
		{";", "cut\n\nWb-Lane-Cut: lane/t/1\n;" + cutLine + "\nWb-Lane-Cut: lane/t/9\n", "lane/t/1"},
		{";", "cut\n\nWb-Lane-Cut: lane/t/1\n\n;" + cutLine + "\nfree\n", "lane/t/1"},
		{"%", "cut\n\nWb-Lane-Cut: lane/t/1\n%" + cutLine + "\nfree\n", "lane/t/1"},
		// Not a scissors line: CR, trailing text, no blank, or a trailer.
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n#" + cutLine + "\r\nfree\n", ""},
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n#" + cutLine + " trailing\nfree\n", ""},
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n#" + strings.TrimPrefix(cutLine, " ") + "\nfree\n", ""},
		{"#", "cut\n\nWb-Lane-Cut: lane/t/1\n\nWb-Lane-Cut:" + cutLine + "\nfree\n", ""},
		{"#", "cut\n\nWb-Lane-Cut: lane/t/2\nWb-Lane-Cut:" + cutLine + "\n", "lane/t/2\x1f" + strings.TrimPrefix(cutLine, " ")},
	} {
		sha := repo.commitMessage(test.message)
		git := strings.TrimRight(hermeticGit(t, repo.work, "-c", "core.commentChar="+test.comment, "log", "-1", "--format=%(trailers:key=Wb-Lane-Cut,valueonly,separator=%x1f)", sha), "\n")
		got := strings.Join(trailerValues(test.message, laneCutKey), "\x1f")
		if got != test.want || git != test.want {
			t.Errorf("%q (comment %s): wb reads %q, git %q, want %q", test.message, test.comment, got, git, test.want)
		}
	}
}

// A lane merge's trailers end at the scissors line too: a Wb-Lane line after
// it cannot replace the one the merge carries.
func TestLaneMergeTrailersEndAtTheScissorsLine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	git := batchGit{run: runner.New(), dir: repo.work}
	merged := repo.commitMessage("lane t 1", repo.base)
	lane := LaneMerge{Branch: "lane/t/1", SHA: merged, Review: fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-7", merged), ReviewDigest: "digest", Reviewer: "opus@codex@reviewer"}
	operator := ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "s1"}
	merge := repo.commitMessage("Merge lane/t/1\n\n"+laneTrailers(lane, operator)+"\n# ------------------------ >8 ------------------------\nWb-Lane: lane/t/9@"+repo.base+"\n", repo.base, merged)
	entries, err := commitLog(ctx, git, "-1", merge, "--")
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries %+v err %v", entries, err)
	}
	if record, ok := laneMergeOf(entries[0]); !ok || record.Branch != "lane/t/1" || record.SHA != merged {
		t.Fatalf("record %+v ok %v", record, ok)
	}
	if values := trailerValues(entries[0].message, trailerLane); !slices.Equal(values, []string{"lane/t/1@" + merged}) {
		t.Fatalf("Wb-Lane values %q", values)
	}
}

// Opus: a crafted "Wb-Lane-Cut: Conflicts:" paragraph is git's trailer block,
// not a conflicts hint, so it cannot hide the trailers it holds; Astra M42:
// a comment-character heading with only an empty "<c>\t" line under it is no
// conflicts hint either. Both agree with git under default configuration.
func TestConflictsHintNeverHidesATrailerGitReads(t *testing.T) {
	t.Parallel()
	repo := newLaneGateRepo(t)
	for message, want := range map[string]string{
		"cut\n\nWb-Lane-Cut: Conflicts:\nWb-Lane-Cut:\tlane/t/1\n":                        "Conflicts:\x1flane/t/1",
		"cut\n\nWb-Lane-Cut: lane/t/1\nWb-Lane-Cut: Conflicts:\n":                         "lane/t/1\x1fConflicts:",
		"title\n\nWb-Lane-Cut: lane/t/2\n\nKnown Conflicts:\nKnown\t\n":                   "",
		"title\n\nWb-Lane-Cut: lane/t/2\n\nKnown Conflicts:\nKnown\t \r\n":                "",
		"title\n\nWb-Lane-Cut: lane/t/2\n\nConflicts:\n\t\n":                              "lane/t/2",
		"title\n\nWb-Lane-Cut: lane/t/2\n\n# Conflicts:\n#\t\n":                           "lane/t/2",
		"title\n\nWb-Lane-Cut: lane/t/2\n\n# Conflicts:\n#\ta.go\n#\t\n":                  "lane/t/2",
		"title\n\nWb-Lane-Cut: lane/t/2\n\nWb-Lane-Cut: Conflicts:\nWb-Lane-Cut:\ta.go\n": "Conflicts:\x1fa.go",
	} {
		sha := repo.commitMessage(message)
		git := strings.TrimRight(hermeticGit(t, repo.work, "log", "-1", "--format=%(trailers:key=Wb-Lane-Cut,valueonly,separator=%x1f)", sha), "\n")
		if got := strings.Join(trailerValues(message, laneCutKey), "\x1f"); got != want || git != want {
			t.Errorf("%q: wb reads %q, git %q, want %q", message, got, git, want)
		}
	}
	// Under the committer's own comment character ':' (an auto choice), the
	// hint is dropped as git drops it there.
	message := "title\n\nWb-Lane-Cut: lane/t/2\n\n: Conflicts:\n:\ta.go\n"
	sha := repo.commitMessage(message)
	git := strings.TrimRight(hermeticGit(t, repo.work, "-c", "core.commentChar=:", "log", "-1", "--format=%(trailers:key=Wb-Lane-Cut,valueonly,separator=%x1f)", sha), "\n")
	if got := strings.Join(trailerValues(message, laneCutKey), "\x1f"); got != "lane/t/2" || git != "lane/t/2" {
		t.Errorf("%q under ':': wb reads %q, git %q", message, got, git)
	}
}
