package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// historyRepo is main with a.txt, an integration branch that took a lane
// changing line 2 through a recorded lane merge, and that integration branch
// promoted into main with a merge commit.
type historyRepo struct {
	*laneGateRepo
	lane, merge string
}

func newHistoryRepo(t *testing.T) *historyRepo {
	t.Helper()
	repo := &historyRepo{laneGateRepo: newLaneGateRepo(t)}
	repo.commit("a.txt", "one\ntwo\nthree\n", "lines")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:main", "HEAD:integration/d")
	repo.lane = repo.commit("a.txt", "one\nTWO\nthree\n", "feat: shout two")
	gateGit(t, repo.work, "switch", "--quiet", "-c", "integration", "HEAD~1")
	review := fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-7", repo.lane)
	trailers := laneTrailers(LaneMerge{Branch: "lane/shout/1", SHA: repo.lane, Review: review, ReviewDigest: "digest", Reviewer: "opus@codex@reviewer"},
		ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "s1"})
	gateGit(t, repo.work, "merge", "--quiet", "--no-ff", "-m", "Merge lane/shout/1 into integration/d", "-m", trailers, repo.lane)
	repo.merge = gateGit(t, repo.work, "rev-parse", "HEAD")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:integration/d")
	gateGit(t, repo.work, "switch", "--quiet", "--detach", "origin/main")
	gateGit(t, repo.work, "merge", "--quiet", "--no-ff", "-m", "Promote integration/d", "integration")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:main")
	return repo
}

func (repo *historyRepo) trace(location, ref string) HistoryLineResult {
	repo.t.Helper()
	result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: location, Ref: ref, Worktree: repo.work})
	if err != nil {
		repo.t.Fatalf("history line %s: %v", location, err)
	}
	return result
}

func TestHistoryLineNamesTheLaneThatLastChangedTheLine(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	result := repo.trace("a.txt:2", "")
	if result.ExitCode() != 0 || result.Ref != "main" || result.Commit != repo.lane || result.Lane != "lane/shout/1" || result.Task != "shout" ||
		result.LaneSHA != repo.lane || result.Merge != repo.merge || !strings.HasSuffix(result.Review, "#commitcomment-7") || result.Reviewer != "opus@codex@reviewer" {
		t.Fatalf("result = %+v", result)
	}
	text := HistoryLineText(result)
	for _, want := range []string{"lane: lane/shout/1\n", "task: shout\n", "review: https://github.com/acme/app/commit/"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text %q lacks %q", text, want)
		}
	}
	if raw, err := MarshalHistoryLineResult(result); err != nil || !strings.Contains(string(raw), `"lane": "lane/shout/1"`) {
		t.Fatalf("json = %s (%v)", raw, err)
	}
}

func TestHistoryLineFollowsOriginHeadAndConflictResolutions(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	// origin/HEAD names the integration branch, where a lane merge resolved
	// line 3 itself: the merge is the blamed commit.
	// The resolving lane was cut before the first lane merged, so it does
	// not contain that lane.
	gateGit(t, repo.work, "switch", "--quiet", "--detach", repo.merge+"^1")
	side := repo.commit("b.txt", "b\n", "feat: b")
	gateGit(t, repo.work, "switch", "--quiet", "--detach", repo.merge)
	review := fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-8", side)
	trailers := laneTrailers(LaneMerge{Branch: "plain-branch", SHA: side, Review: review, ReviewDigest: "d", Reviewer: "r"},
		ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "s1"})
	gateGit(t, repo.work, "merge", "--quiet", "--no-ff", "--no-commit", side)
	repo.write("a.txt", "one\nTWO\nresolved\n")
	gateGit(t, repo.work, "add", "-A")
	gateGit(t, repo.work, "commit", "--quiet", "-m", "Merge plain-branch", "-m", trailers)
	resolution := gateGit(t, repo.work, "rev-parse", "HEAD")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:integration/d")
	gateGit(t, repo.origin, "symbolic-ref", "HEAD", "refs/heads/integration/d")
	result := repo.trace("a.txt:3", "")
	if result.Ref != "integration/d" || result.Merge != resolution || result.Lane != "plain-branch" || result.Task != "plain-branch" {
		t.Fatalf("result = %+v", result)
	}
	// Line 2 still names the first lane, past the later merge whose lane
	// does not contain it.
	if result := repo.trace("a.txt:2", ""); result.Merge != repo.merge || result.Lane != "lane/shout/1" {
		t.Fatalf("result = %+v", result)
	}
}

func TestHistoryLineFindings(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	for location, want := range map[string]string{
		"a.txt:1":  HistoryLineNoLane,
		"a.txt:9":  HistoryLineInvalid,
		"a.txt":    HistoryLineInvalid,
		":2":       HistoryLineInvalid,
		"a.txt:0":  HistoryLineInvalid,
		"a.txt:x":  HistoryLineInvalid,
		"nope.txt": HistoryLineInvalid,
	} {
		result := repo.trace(location, "main")
		if result.ExitCode() != 1 || result.Finding != want {
			t.Errorf("%s: result = %+v, want %s", location, result, want)
		}
		if text := HistoryLineText(result); !strings.Contains(text, "finding: "+want) {
			t.Errorf("%s: text = %q", location, text)
		}
	}
	if result := repo.trace("a.txt:1", "-bad"); result.Finding != HistoryLineInvalid {
		t.Fatalf("a bad ref was accepted: %+v", result)
	}
	if _, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:1", Ref: "absent", Worktree: repo.work}); err == nil {
		t.Fatal("a ref origin does not have was accepted")
	}
}

func (repo *laneGateRepo) write(file, contents string) {
	repo.t.Helper()
	if err := os.WriteFile(filepath.Join(repo.work, file), []byte(contents), 0o644); err != nil {
		repo.t.Fatal(err)
	}
}

// failingGit fails the nth (from 0) git call whose arguments contain match.
type failingGit struct {
	runner.Runner
	match string
	nth   int
	seen  *int
}

func failOn(match string, nth int) failingGit {
	return failingGit{Runner: runner.New(), match: match, nth: nth, seen: new(int)}
}

func (git failingGit) Run(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
	if strings.Contains(strings.Join(args, " "), git.match) {
		*git.seen++
		if *git.seen == git.nth+1 {
			return runner.Result{ExitCode: 128}, errors.New("git failed")
		}
	}
	return git.Runner.Run(ctx, dir, name, args...)
}

func TestHistoryLineSurfacesGitFailures(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	before := gateGit(t, repo.work, "rev-parse", repo.merge+"^1")
	for _, prefix := range []string{"log -1", "log --merges", "merge-base --is-ancestor " + repo.lane + " " + repo.lane, "merge-base --is-ancestor " + repo.lane + " " + before} {
		_, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Ref: "main", Worktree: repo.work, run: failOn(prefix, 0)})
		if err == nil {
			t.Errorf("a failing %q was swallowed", prefix)
		}
	}
	if _, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Worktree: repo.work, run: failOn("ls-remote --symref", 0)}); err == nil {
		t.Error("a failing default-branch lookup was swallowed")
	}
	// An origin whose HEAD is detached names no default branch.
	gateGit(t, repo.origin, "update-ref", "--no-deref", "HEAD", before)
	if result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Worktree: repo.work}); err != nil || result.Finding != HistoryLineInvalid || !strings.Contains(result.Reason, "--ref") {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}
