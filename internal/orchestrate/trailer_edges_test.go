package orchestrate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// scissorsCut is git's scissors line after its comment character.
const scissorsCut = " ------------------------ >8 ------------------------"

// Astra and Opus R2 (the blocker): wb lane cut copies the first work
// commit's subject into the cut's title, so a work subject that is a
// scissors line -- under "#" or any other prefix -- sits above the
// Wb-Lane-Cut trailer wb writes. A scissors line ends nothing, so the cut is
// still its lane to every gate: laneNames, lanesReachable, unrecordedCut and
// laneOrderRefusal (which must still see it superseded).
func TestAScissorsSubjectNeverHidesTheCutTrailer(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"#", "x"} {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			repo := newLaneGateRepo(t)
			gateGit(t, repo.work, "push", "--quiet", "origin", repo.base+":refs/heads/integration/d")
			gateGit(t, repo.work, "switch", "--quiet", "-c", "wb-task", repo.base)
			fixture := &cutFixture{laneGateRepo: repo, base: repo.base}
			fixture.commit("b.txt", "b\n", prefix+scissorsCut)
			fixture.push()
			cut := mustCut(t)(CutLane(ctx, fixture.options()))
			if title := hermeticGit(t, repo.work, "log", "-1", "--format=%s", cut.LaneSHA); title != prefix+scissorsCut+"\n" {
				t.Fatalf("the cut's title %q is not the scissors subject", title)
			}
			git := batchGit{run: runner.New(), dir: repo.work}
			if names, err := laneNames(ctx, git, "alias", cut.LaneSHA); err != nil || !slices.Equal(names, []string{cut.Lane}) {
				t.Errorf("laneNames: %q (%v)", names, err)
			}
			if reached, err := lanesReachable(ctx, git, "wb-task", cut.LaneSHA); err != nil || fmt.Sprint(reached) != fmt.Sprint([]reachedLane{{cut.Lane, 1, cut.LaneSHA}}) {
				t.Errorf("lanesReachable: %v (%v)", reached, err)
			}
			options := IntegrationOptions{Worktree: repo.work, run: runner.New(), laneCut: func(string, string, string, string) (bool, error) { return false, nil }}
			if reason, err := options.unrecordedCut(ctx, git, laneRecord{Branch: "alias", SHA: cut.LaneSHA}); err != nil || !strings.Contains(reason, cut.Lane) {
				t.Errorf("unrecordedCut: %q (%v)", reason, err)
			}
			later := repo.commitMessage("feat: later\n\nWb-Lane-Cut: lane/wb-task/2\n", cut.LaneSHA)
			if code, reason, err := laneOrderRefusal(ctx, git, "alias", cut.LaneSHA, later); err != nil || code != IntegrationRefusalLaneSuperseded {
				t.Errorf("laneOrderRefusal: %q %q (%v)", code, reason, err)
			}
		})
	}
}

// Astra R2 (major): a hand-resolved lane merge whose message quotes a
// scissors line above its WB trailer block keeps its record, and still
// counts as its lane's merge in history.
func TestAScissorsLineAboveTheTrailersKeepsTheMergeRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	git := batchGit{run: runner.New(), dir: repo.work}
	merged := repo.commitMessage("lane t 1", repo.base)
	lane := LaneMerge{Branch: "lane/t/1", SHA: merged, Review: fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-7", merged), ReviewDigest: "digest", Reviewer: "opus@codex@reviewer"}
	operator := ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "s1"}
	for _, prefix := range []string{"#", "CUT"} {
		merge := repo.commitMessage("Merge lane/t/1\n\nResolved as in:\n"+prefix+scissorsCut+"\nexample\n\n"+laneTrailers(lane, operator)+"\n", repo.base, merged)
		entries, err := commitLog(ctx, git, "-1", merge, "--")
		if err != nil || len(entries) != 1 {
			t.Fatalf("entries %+v err %v", entries, err)
		}
		if record, ok := laneMergeOf(entries[0]); !ok || record.Branch != "lane/t/1" || record.SHA != merged {
			t.Errorf("%s: record %+v ok %v", prefix, record, ok)
		}
		if values := trailerValues(entries[0].message, trailerLane); !slices.Equal(values, []string{"lane/t/1@" + merged}) {
			t.Errorf("%s: Wb-Lane values %q", prefix, values)
		}
		if reached, err := lanesReachable(ctx, git, "t", merge); err != nil || fmt.Sprint(reached) != fmt.Sprint([]reachedLane{{"lane/t/1", 1, merged}}) {
			t.Errorf("%s: lanesReachable %v (%v)", prefix, reached, err)
		}
	}
}

// Astra R2: git's title, its %s, is the first line that is not blank, so
// leading blank lines never make the title paragraph a trailer block -- as
// git's own %(trailers) reads it.
func TestLeadingBlankLinesNeverMakeTheTitleATrailer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	git := batchGit{run: runner.New(), dir: repo.work}
	for message, want := range map[string]string{
		"\n\nWb-Lane-Cut: lane/t/1\n":                      "",
		" \n\t\r\nWb-Lane-Cut: lane/t/1\n":                 "",
		"\n\ntitle\n\nWb-Lane-Cut: lane/t/1\n":             "lane/t/1",
		"\n\n\n":                                           "",
		"\nWb-Lane-Cut: lane/t/1\n\nWb-Lane-Cut: lane/t/2": "lane/t/2",
	} {
		sha := repo.commitMessage(message)
		got := strings.TrimRight(hermeticGit(t, repo.work, "log", "-1", "--format=%(trailers:key=Wb-Lane-Cut,valueonly,separator=%x1f)", sha), "\n")
		if values := strings.Join(trailerValues(message, laneCutKey), "\x1f"); values != want || got != want {
			t.Errorf("%q: wb reads %q, git %q, want %q", message, values, got, want)
		}
		names, err := laneNames(ctx, git, "alias", sha)
		if want == "" && (err != nil || names != nil) {
			t.Errorf("%q: laneNames %q (%v)", message, names, err)
		}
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
