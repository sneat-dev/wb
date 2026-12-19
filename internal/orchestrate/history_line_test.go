package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
	// Its branch lane/shout/experiment is no numbered cut, so its task is the
	// whole branch name, not "shout".
	gateGit(t, repo.work, "switch", "--quiet", "--detach", repo.merge+"^1")
	side := repo.commit("b.txt", "b\n", "feat: b")
	gateGit(t, repo.work, "switch", "--quiet", "--detach", repo.merge)
	review := fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-8", side)
	trailers := laneTrailers(LaneMerge{Branch: "lane/shout/experiment", SHA: side, Review: review, ReviewDigest: "d", Reviewer: "r"},
		ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "s1"})
	gateGit(t, repo.work, "merge", "--quiet", "--no-ff", "--no-commit", side)
	repo.write("a.txt", "one\nTWO\nresolved\n")
	gateGit(t, repo.work, "add", "-A")
	gateGit(t, repo.work, "commit", "--quiet", "-m", "Merge lane/shout/experiment", "-m", trailers)
	resolution := gateGit(t, repo.work, "rev-parse", "HEAD")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:integration/d")
	gateGit(t, repo.origin, "symbolic-ref", "HEAD", "refs/heads/integration/d")
	result := repo.trace("a.txt:3", "")
	if result.Ref != "integration/d" || result.Merge != resolution || result.Lane != "lane/shout/experiment" || result.Task != "lane/shout/experiment" {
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
		"a.txt:1":    HistoryLineNoLane,
		"a.txt:9":    HistoryLineInvalid,
		"a.txt":      HistoryLineInvalid,
		":2":         HistoryLineInvalid,
		"a.txt:0":    HistoryLineInvalid,
		"a.txt:x":    HistoryLineInvalid,
		"nope.txt":   HistoryLineInvalid,
		"nope.txt:1": HistoryLineInvalid,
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

// Astra M40: the location is a literal path and must be exactly what git
// lists. ":a.txt" is no file (pathspec magic would read it as a.txt), and a
// directory is no file even when its only child is one: each is
// history-line-invalid, never an operational error.
func TestHistoryLineCallsANonLiteralOrDirectoryLocationInvalid(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	if err := os.MkdirAll(filepath.Join(repo.work, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	repo.commit("dir/only.txt", "one\ntwo\nthree\n", "a directory with one file")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:main")
	for _, location := range []string{":a.txt:1", ":(top)a.txt:1", "a.t*:1", "dir/:1", "dir:1", "dir/only.txt/:1"} {
		result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: location, Ref: "main", Worktree: repo.work})
		if err != nil || result.Finding != HistoryLineInvalid {
			t.Errorf("%s: result = %+v err = %v", location, result, err)
		}
	}
	if result := repo.trace("dir/only.txt:2", "main"); result.Finding != HistoryLineNoLane {
		t.Fatalf("the file itself: %+v", result)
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

// RunOpts fails like Run: fetches, pushes and yes/no questions go through
// RunOpts, and each must be failable too. Both paths share one count.
func (git failingGit) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	if strings.Contains(strings.Join(args, " "), git.match) {
		*git.seen++
		if *git.seen == git.nth+1 {
			return runner.Result{ExitCode: 128}, errors.New("git failed")
		}
	}
	return git.Runner.RunOpts(ctx, dir, opts, name, args...)
}

// unansweredGit ends every git call whose arguments contain match with result
// and err, as a call whose output was cut short or whose process was stopped
// ends; every other call runs. Run and RunOpts answer alike.
type unansweredGit struct {
	runner.Runner
	match  string
	result runner.Result
	err    error
}

func (git unansweredGit) Run(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
	if strings.Contains(strings.Join(args, " "), git.match) {
		return git.result, git.err
	}
	return git.Runner.Run(ctx, dir, name, args...)
}

func (git unansweredGit) RunOpts(ctx context.Context, dir string, opts runner.RunOptions, name string, args ...string) (runner.Result, error) {
	if strings.Contains(strings.Join(args, " "), git.match) {
		return git.result, git.err
	}
	return git.Runner.RunOpts(ctx, dir, opts, name, args...)
}

// exitedUnanswered is exit status 1 joined with cause, as the runner reports
// a non-zero exit whose output was cut (runner.ErrOutputIncomplete) or that
// came after the call's context ended (context.Canceled).
func exitedUnanswered(cause error) error {
	return errors.Join(errors.New("exit status 1"), cause)
}

func TestHistoryLineReportsAnUnansweredBlameAsAnErrorNotAMissingLine(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	for _, cause := range []error{runner.ErrOutputIncomplete, context.Canceled} {
		run := unansweredGit{Runner: runner.New(), match: "blame", result: runner.Result{ExitCode: 1}, err: exitedUnanswered(cause)}
		result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Ref: "main", Worktree: repo.work, run: run})
		if err == nil || result.Finding != "" {
			t.Errorf("%v: result = %+v err = %v", cause, result, err)
		}
	}
}

// Astra M38: the path is relative to the repository root, so tracing from a
// subdirectory holding a file of the same name still blames the root file.
func TestHistoryLineResolvesThePathFromTheRepositoryRoot(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	if err := os.Mkdir(filepath.Join(repo.work, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	repo.commit("sub/a.txt", "sub one\nsub two\n", "sub: a same-named file")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:main")
	result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Ref: "main", Worktree: filepath.Join(repo.work, "sub")})
	if err != nil || result.Commit != repo.lane || result.Lane != "lane/shout/1" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	// A directory is no file to blame.
	if result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "sub:1", Ref: "main", Worktree: repo.work}); err != nil || result.Finding != HistoryLineInvalid {
		t.Fatalf("a directory: result = %+v err = %v", result, err)
	}
}

func TestHistoryLineSurfacesGitFailures(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	before := gateGit(t, repo.work, "rev-parse", repo.merge+"^1")
	for _, prefix := range []string{"rev-parse --show-toplevel", "%B -1", "%B --merges", "merge-base --is-ancestor " + repo.lane + " " + repo.lane, "merge-base --is-ancestor " + repo.lane + " " + before} {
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

// Astra M40: a blame that fails on a line that exists -- here because
// blame.ignoreRevsFile names a missing file -- is an error, not an invalid
// location.
func TestHistoryLineReportsAFailingBlameOfAnExistingLineAsAnError(t *testing.T) {
	t.Parallel()
	repo := newHistoryRepo(t)
	repo.commit("c.txt", "one line, no newline", "c: a file without a final newline")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:main")
	gateGit(t, repo.work, "config", "blame.ignoreRevsFile", filepath.Join(t.TempDir(), "missing"))
	result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Ref: "main", Worktree: repo.work})
	if err == nil || result.Finding != "" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	for _, location := range []string{"a.txt:9", "c.txt:2"} {
		if result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: location, Ref: "main", Worktree: repo.work}); err != nil || result.Finding != HistoryLineInvalid {
			t.Fatalf("%s, an absent line: result = %+v err = %v", location, result, err)
		}
	}
	if result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "c.txt:1", Ref: "main", Worktree: repo.work}); err == nil || result.Finding != "" {
		t.Fatalf("c.txt:1, a line that is there: result = %+v err = %v", result, err)
	}
	// Git names "./a.txt" a.txt: a line there is still an error, and one
	// past its end is a missing line, not a missing file.
	if result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "./a.txt:1", Ref: "main", Worktree: repo.work}); err == nil || result.Finding != "" {
		t.Errorf("./a.txt:1, a line that is there: result = %+v err = %v", result, err)
	}
	if result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "./a.txt:9", Ref: "main", Worktree: repo.work}); err != nil || result.Finding != HistoryLineInvalid || !strings.Contains(result.Reason, " lines, not 9,") {
		t.Errorf("./a.txt:9, past its end: result = %+v err = %v", result, err)
	}
	// Proving absence reads the tree and the blob; either read failing is an
	// error too.
	for _, step := range []string{"ls-tree", "cat-file blob"} {
		run := failingGit{Runner: runner.New(), match: step, seen: new(int)}
		if result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Ref: "main", Worktree: repo.work, run: run}); err == nil || result.Finding != "" {
			t.Errorf("a failing %s: result = %+v err = %v", step, result, err)
		}
	}
}

// Astra M43: a checkout whose path ends in a space is that checkout, not its
// trimmed sibling.
func TestHistoryLineTracesFromACheckoutWhosePathEndsInASpace(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows paths cannot end in a space")
	}
	repo := newHistoryRepo(t)
	spaced := filepath.Join(t.TempDir(), "checkout ")
	gateGit(t, filepath.Dir(spaced), "clone", "--quiet", repo.origin, spaced)
	result, err := HistoryLine(context.Background(), HistoryLineOptions{Location: "a.txt:2", Ref: "main", Worktree: spaced})
	if err != nil || result.Lane != "lane/shout/1" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}
