package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

func TestLandableVerdictReadsTheLastVerdictLine(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		body string
		want bool
	}{
		"clean":                {"VERDICT: blockers=0 majors=0 minors=3 land=yes\n", true},
		"comma separated":      {"VERDICT: blockers=0, majors=0, minors=0, land=yes", true},
		"spaced tokens":        {"VERDICT: blockers = 0, majors = 0, land = yes", false},
		"lower-case line":      {"verdict: blockers=0 majors=0 land=yes", false},
		"upper-case keys":      {"VERDICT: Blockers=0 MAJORS=0 land=yes", false},
		"duplicate key":        {"VERDICT: blockers=1 blockers=0 majors=0 land=yes", false},
		"fractional count":     {"VERDICT: blockers=0.5 majors=0 land=yes", false},
		"land prefix":          {"VERDICT: blockers=0 majors=0 land=yes-no", false},
		"land yes or no":       {"VERDICT: blockers=0 majors=0 land=yes/no", false},
		"two lands":            {"VERDICT: blockers=0 majors=0 land=yes land=no", false},
		"unknown key":          {"VERDICT: blockers=0 majors=0 nits=4 land=yes", false},
		"stray word":           {"VERDICT: blockers=0 majors=0 land=yes ok", false},
		"crlf line end":        {"VERDICT: blockers=0 majors=0 land=yes\r\n", true},
		"prefixed key":         {"VERDICT: notblockers=1 blockers=0 majors=0 land=yes", false},
		"missing blockers":     {"VERDICT: xblockers=0 majors=0 land=yes", false},
		"later duplicate":      {"VERDICT: blockers=2 majors=0 land=yes blockers=0", false},
		"last line wins":       {"VERDICT: blockers=1 majors=0 land=no\nfixed\nVERDICT: blockers=0 majors=0 land=yes", true},
		"later rejection wins": {"VERDICT: blockers=0 majors=0 land=yes\nVERDICT: blockers=0 majors=0 land=no", false},
		"land no":              {"VERDICT: blockers=0 majors=0 minors=0 land=no", false},
		"a major":              {"VERDICT: blockers=0 majors=1 land=yes", false},
		"a blocker":            {"VERDICT: blockers=2 majors=0 land=yes", false},
		"missing land":         {"VERDICT: blockers=0 majors=0", false},
		"missing majors":       {"VERDICT: blockers=0 land=yes", false},
		"no verdict":           {"LGTM\nReviewed-Head: abc", false},
		"verdict mid-line":     {"the VERDICT: blockers=0 majors=0 land=yes", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := landableVerdict(test.body); got != test.want {
				t.Fatalf("landableVerdict(%q) = %v, want %v", test.body, got, test.want)
			}
		})
	}
}

// laneGateRepo is a bare origin with main and an integration branch, and a
// clone of it the pin validator runs in.
type laneGateRepo struct {
	t      *testing.T
	origin string
	work   string
	base   string
}

func gateGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	result, err := runner.New().RunOpts(context.Background(), dir, runner.RunOptions{CaptureCombined: true}, "git",
		append([]string{"-c", "user.name=WB Test", "-c", "user.email=wb@example.test", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, result.CombinedOutput)
	}
	return strings.TrimSpace(result.CombinedOutput)
}

func newLaneGateRepo(t *testing.T) *laneGateRepo {
	t.Helper()
	root := t.TempDir()
	repo := &laneGateRepo{t: t, origin: filepath.Join(root, "origin.git"), work: filepath.Join(root, "work")}
	gateGit(t, root, "init", "--quiet", "--bare", repo.origin)
	gateGit(t, root, "clone", "--quiet", repo.origin, repo.work)
	// The code under test commits too (wb lane cut), so the clone carries its own
	// identity, as main's fixtures do: CI has no global git identity.
	gateGit(t, repo.work, "config", "user.name", "WB Test")
	gateGit(t, repo.work, "config", "user.email", "wb@example.test")
	repo.commit("a.txt", "base\n", "base")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:main", "HEAD:public-demo")
	repo.base = gateGit(t, repo.work, "rev-parse", "HEAD")
	gateGit(t, repo.work, "fetch", "--quiet", "origin")
	return repo
}

func (repo *laneGateRepo) commit(file, contents, subject string) string {
	repo.t.Helper()
	if err := os.WriteFile(filepath.Join(repo.work, file), []byte(contents), 0o644); err != nil {
		repo.t.Fatal(err)
	}
	gateGit(repo.t, repo.work, "add", "-A")
	gateGit(repo.t, repo.work, "commit", "--quiet", "-m", subject)
	return gateGit(repo.t, repo.work, "rev-parse", "HEAD")
}

// lane pushes branch at sha and returns its pin, with a review whose verdict
// line is verdict.
func (repo *laneGateRepo) lane(gh *fakeLaneGateGitHub, branch, sha, verdict string) string {
	repo.t.Helper()
	gateGit(repo.t, repo.work, "push", "--quiet", "origin", sha+":refs/heads/"+branch)
	id := int64(len(gh.comments) + 1)
	body := fmt.Sprintf("**Review by opus@codex@reviewer**\n\nLGTM\n\n%s\nReviewed-Head: %s\n", verdict, sha)
	gh.comments[id] = CommitComment{CommitID: sha, Body: body}
	return fmt.Sprintf("%s@%s=https://github.com/acme/app/commit/%s#commitcomment-%d", branch, sha[:12], sha, id)
}

type fakeLaneGateGitHub struct{ comments map[int64]CommitComment }

func (gh *fakeLaneGateGitHub) DefaultBranch(context.Context, string) (string, error) {
	return "main", nil
}

func (gh *fakeLaneGateGitHub) CommitComment(_ context.Context, _ string, id int64) (CommitComment, error) {
	comment, ok := gh.comments[id]
	if !ok {
		return CommitComment{}, fmt.Errorf("comment %d: 404", id)
	}
	return comment, nil
}

func TestVerifyPinsAppliesTheLaneGates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	gh := &fakeLaneGateGitHub{comments: map[int64]CommitComment{}}
	landable := "VERDICT: blockers=0 majors=0 minors=1 land=yes"

	// A one-commit lane on the integration branch: accepted.
	gateGit(t, repo.work, "switch", "--quiet", "-c", "good", repo.base)
	good := repo.lane(gh, "good", repo.commit("b.txt", "b\n", "good lane"), landable)

	// Two commits: the pinned commit's parent is not integration history.
	gateGit(t, repo.work, "switch", "--quiet", "-c", "two", repo.base)
	repo.commit("c.txt", "c\n", "first")
	two := repo.lane(gh, "two", repo.commit("c.txt", "c2\n", "second"), landable)

	// A merge commit: more than one parent.
	gateGit(t, repo.work, "switch", "--quiet", "-c", "side", repo.base)
	side := repo.commit("d.txt", "d\n", "side")
	gateGit(t, repo.work, "switch", "--quiet", "-c", "merged", repo.base)
	repo.commit("e.txt", "e\n", "other side")
	gateGit(t, repo.work, "merge", "--quiet", "--no-ff", "--no-edit", side)
	merge := repo.lane(gh, "merged", gateGit(t, repo.work, "rev-parse", "HEAD"), landable)

	// One-commit lanes whose reviews do not say land=yes.
	gateGit(t, repo.work, "switch", "--quiet", "-c", "refused", repo.base)
	refused := repo.lane(gh, "refused", repo.commit("f.txt", "f\n", "refused lane"), "VERDICT: blockers=0 majors=0 minors=0 land=no")
	gateGit(t, repo.work, "switch", "--quiet", "-c", "major", repo.base)
	major := repo.lane(gh, "major", repo.commit("g.txt", "g\n", "major lane"), "VERDICT: blockers=0 majors=1 land=yes")
	gateGit(t, repo.work, "switch", "--quiet", "-c", "silent", repo.base)
	silent := repo.lane(gh, "silent", repo.commit("h.txt", "h\n", "silent lane"), "")

	gateGit(t, repo.work, "switch", "--quiet", "--detach", "origin/public-demo")
	options := IntegrationOptions{Repository: "acme/app", Integration: "public-demo", Worktree: repo.work, GitHub: gh, run: runner.New(),
		checkout:    func(string) (string, error) { return "acme/app", nil },
		laneSession: func(string, string, string) string { return "lane-session" },
		operator: func() ReviewerIdentity {
			return ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
		}}
	options.Pins = []string{good, two, merge, refused, major, silent}
	pins, issue := options.parsePins()
	if issue != nil {
		t.Fatalf("parse: %+v", issue)
	}
	git := options.checkoutGit()
	if issue := options.checkWorktree(ctx, git); issue != nil {
		t.Fatalf("worktree: %+v", issue)
	}
	lanes, issues, err := options.verifyPins(ctx, git, pins)
	if err != nil {
		t.Fatal(err)
	}
	if len(lanes) != 1 || lanes[0].Branch != "good" {
		t.Fatalf("accepted lanes = %+v", lanes)
	}
	want := map[string]string{"two": BatchRefusalLaneNotSingleCommit, "merged": BatchRefusalLaneNotSingleCommit,
		"refused": BatchRefusalSourceNotLandable, "major": BatchRefusalSourceNotLandable, "silent": BatchRefusalSourceNotLandable}
	if len(issues) != len(want) {
		t.Fatalf("issues = %+v", issues)
	}
	for _, issue := range issues {
		branch, _, _ := strings.Cut(issue.Source, "@")
		if want[branch] != issue.Code {
			t.Errorf("%s refused %s (%s), want %s", branch, issue.Code, issue.Reason, want[branch])
		}
	}
}

// TestVerifyPinsRefusesALaneALaterLaneOfItsTaskSupersedes refuses a lane
// while origin holds a later lane of the same task, so a stale lane can never
// enter after a later one was cut (Astra B8): numbers compare numerically,
// other tasks' lanes and non-lane branches are not compared.
func TestVerifyPinsRefusesALaneALaterLaneOfItsTaskSupersedes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	gh := &fakeLaneGateGitHub{comments: map[int64]CommitComment{}}
	landable := "VERDICT: blockers=0 majors=0 minors=0 land=yes"
	pin := func(branch, file string) string {
		gateGit(t, repo.work, "switch", "--quiet", "--detach", repo.base)
		return repo.lane(gh, branch, repo.commit(file, branch+"\n", branch), landable)
	}
	first, ninth, tenth, other := pin("lane/t/1", "one.txt"), pin("lane/t/9", "nine.txt"), pin("lane/t/10", "ten.txt"), pin("lane/u/1", "u.txt")
	gateGit(t, repo.work, "switch", "--quiet", "--detach", "origin/public-demo")
	options := IntegrationOptions{Repository: "acme/app", Integration: "public-demo", Worktree: repo.work, GitHub: gh, run: runner.New(),
		checkout:    func(string) (string, error) { return "acme/app", nil },
		laneSession: func(string, string, string) string { return "lane-session" },
		operator: func() ReviewerIdentity {
			return ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
		}}
	options.Pins = []string{first, ninth, tenth, other}
	pins, issue := options.parsePins()
	if issue != nil {
		t.Fatalf("parse: %+v", issue)
	}
	lanes, issues, err := options.verifyPins(ctx, options.checkoutGit(), pins)
	if err != nil {
		t.Fatal(err)
	}
	if len(lanes) != 2 || lanes[0].Branch != "lane/t/10" || lanes[1].Branch != "lane/u/1" {
		t.Fatalf("accepted lanes = %+v", lanes)
	}
	if len(issues) != 2 {
		t.Fatalf("issues = %+v", issues)
	}
	for _, issue := range issues {
		if issue.Code != IntegrationRefusalLaneSuperseded || !strings.Contains(issue.Reason, "superseded by lane/t/10") || !strings.Contains(issue.Reason, "merge lane/t/10 instead") {
			t.Errorf("issue = %+v", issue)
		}
	}
	// A branch that is not lane/<task>/<positive integer>, on a commit with
	// no Wb-Lane-Cut trailer, is judged as no lane.
	failing := batchGit{run: failOn("ls-remote", 0), dir: repo.work}
	for _, branch := range []string{"feature", "stream/t/1", "lane/t", "lane/t/x", "lane/t/0", "lane/t/1/x"} {
		if names, err := laneNames(ctx, failing, branch, repo.base); len(names) != 0 || err != nil {
			t.Errorf("%s: names %v err %v", branch, names, err)
		}
	}
	if _, _, err := laneOrderRefusal(ctx, failing, "lane/t/1", repo.base, "HEAD"); err == nil {
		t.Error("a failing ls-remote was swallowed")
	}
	if _, _, err := options.verifyPins(ctx, batchGit{run: failOn("log -1 --encoding=UTF-8 --format=%B", 0), dir: repo.work}, pins); err == nil {
		t.Error("a failing read of a lane commit's identity was swallowed")
	}
	if _, _, err := options.verifyPins(ctx, batchGit{run: failOn("--grep=^Wb-Lane", 0), dir: repo.work}, pins); err == nil {
		t.Error("a failing read of the cuts the history reaches was swallowed")
	}
}

func TestLocalLaneMergesNotYetOnOriginPassTheLaneGates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	gh := &fakeLaneGateGitHub{comments: map[int64]CommitComment{}}
	operator := ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
	options := IntegrationOptions{Repository: "acme/app", Integration: "public-demo", Worktree: repo.work, GitHub: gh, run: runner.New(),
		laneSession: func(_, _, branch string) string {
			if branch == "lane/self/1" {
				return "reviewer"
			}
			return "author"
		},
		laneCut:  func(_, _, lane, _ string) (bool, error) { return lane != "lane/unrecorded/1", nil },
		operator: func() ReviewerIdentity { return operator }}
	merge := func(branch, file, verdict string, strategy ...string) string {
		gateGit(t, repo.work, "switch", "--quiet", "--detach", repo.base)
		pin := repo.lane(gh, branch, repo.commit(file, file+"\n", branch), verdict)
		sha := gateGit(t, repo.work, "rev-parse", "HEAD")
		_, review, _ := strings.Cut(pin, "=")
		digest := ""
		for _, comment := range gh.comments {
			if comment.CommitID == sha {
				digest = ReviewDigest(comment.Body)
			}
		}
		lane := LaneMerge{Branch: branch, SHA: sha, Review: review, ReviewDigest: digest, Reviewer: "opus@codex@reviewer"}
		gateGit(t, repo.work, "switch", "--quiet", "integration")
		gateGit(t, repo.work, append(append([]string{"merge", "--quiet", "--no-ff"}, strategy...), "-m", "Merge "+branch, "-m", laneTrailers(lane, operator), sha)...)
		return sha
	}
	gateGit(t, repo.work, "switch", "--quiet", "-c", "integration", repo.base)
	// A merge already on origin is history and is not judged again.
	merge("lane/published/1", "p.txt", "")
	gateGit(t, repo.work, "push", "--quiet", "origin", "HEAD:refs/heads/public-demo")
	gateGit(t, repo.work, "fetch", "--quiet", "origin")
	merge("lane/good/1", "b.txt", "VERDICT: blockers=0 majors=0 land=yes")
	if unrecorded, issues, _, err := options.localMerges(ctx, options.checkoutGit(), "refs/remotes/origin/main", nil); err != nil || unrecorded != "" || len(issues) != 0 {
		t.Fatalf("a landable local merge was refused: %+v %v", issues, err)
	}
	// Ports and git failures of the gate surface.
	for _, failing := range []IntegrationOptions{
		func() IntegrationOptions {
			o := options
			o.laneCut = func(string, string, string, string) (bool, error) { return false, errors.New("journal unreadable") }
			return o
		}(),
		func() IntegrationOptions { o := options; o.run = failOn("merge-tree --write-tree", 0); return o }(),
		func() IntegrationOptions { o := options; o.run = failOn("^{tree}", 0); return o }(),
	} {
		if _, _, _, err := failing.localMerges(ctx, failing.checkoutGit(), "refs/remotes/origin/main", nil); err == nil {
			t.Fatal("a failing lane-merge gate step was swallowed")
		}
	}
	// A lane no Work Log records is refused unless WB merged it this run
	// from a verified pin.
	unrecordedSHA := merge("lane/unrecorded/1", "u.txt", "VERDICT: blockers=0 majors=0 land=yes")
	if _, issues, _, err := options.localMerges(ctx, options.checkoutGit(), "refs/remotes/origin/main", nil); err != nil || len(issues) != 1 || issues[0].Code != BatchRefusalLaneUnrecorded {
		t.Fatalf("an unrecorded lane passed: %+v %v", issues, err)
	}
	if _, issues, _, err := options.localMerges(ctx, options.checkoutGit(), "refs/remotes/origin/main", map[string]bool{"lane/unrecorded/1@" + unrecordedSHA: true}); err != nil || len(issues) != 0 {
		t.Fatalf("a lane merged this run from a verified pin was refused: %+v %v", issues, err)
	}
	gateGit(t, repo.work, "reset", "--quiet", "--hard", "HEAD^")
	// Astra B5: a conflict-free lane merged with -s ours carries none of it.
	merge("lane/ours/1", "o.txt", "VERDICT: blockers=0 majors=0 land=yes", "-s", "ours")
	if _, issues, _, err := options.localMerges(ctx, options.checkoutGit(), "refs/remotes/origin/main", nil); err != nil || len(issues) != 1 || issues[0].Code != BatchRefusalMergeTreeMismatch {
		t.Fatalf("a merge dropping the lane passed: %+v %v", issues, err)
	}
	gateGit(t, repo.work, "reset", "--quiet", "--hard", "HEAD^")
	merge("lane/refused/1", "c.txt", "VERDICT: blockers=0 majors=0 land=no")
	merge("lane/self/1", "d.txt", "VERDICT: blockers=0 majors=0 land=yes")
	unrecorded, issues, _, err := options.localMerges(ctx, options.checkoutGit(), "refs/remotes/origin/main", nil)
	if err != nil || unrecorded != "" || len(issues) != 2 || issues[0].Code != BatchRefusalSourceSelfReview || issues[1].Code != BatchRefusalSourceNotLandable {
		t.Fatalf("issues = %+v err = %v", issues, err)
	}
	if !strings.HasPrefix(issues[0].Source, "lane/self/1@") || !strings.Contains(issues[0].Reason, "local merge ") {
		t.Fatalf("issue = %+v", issues[0])
	}
	failing := options
	failing.run = failOn("log --first-parent --merges", 0)
	if _, _, _, err := failing.localMerges(ctx, failing.checkoutGit(), "refs/remotes/origin/main", nil); err == nil {
		t.Fatal("a failed log was swallowed")
	}
	failing.run = failOn("rev-list --parents", 0)
	if _, _, _, err := failing.localMerges(ctx, failing.checkoutGit(), "refs/remotes/origin/main", nil); err == nil {
		t.Fatal("a failed shape read was swallowed")
	}
}

// hermeticGit runs git in dir under default configuration: no global or
// system configuration file is read, so the developer's own settings cannot
// change what git answers.
func hermeticGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	result, err := runner.New().RunOpts(context.Background(), dir, runner.RunOptions{Env: append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")}, "git",
		append([]string{"-c", "user.name=WB Test", "-c", "user.email=wb@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, result.Stderr)
	}
	return result.Stdout
}

// commitMessage commits the base tree with message exactly, parented on
// parents, and returns its SHA.
func (repo *laneGateRepo) commitMessage(message string, parents ...string) string {
	repo.t.Helper()
	file := filepath.Join(repo.t.TempDir(), "message")
	if err := os.WriteFile(file, []byte(message), 0o644); err != nil {
		repo.t.Fatal(err)
	}
	args := []string{"commit-tree", repo.base + "^{tree}", "-F", file}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return strings.TrimSpace(hermeticGit(repo.t, repo.work, args...))
}

// Astra M34: lane identity is parsed from the raw message, and agrees with
// git's own %(trailers) under default configuration on what the trailer
// block is: the last paragraph after the title, trailers only or a quarter
// trailers with a line git generates, past trailing comments and a merge's
// conflicts hint.
func TestTrailerValuesAgreeWithGitsTrailerBlockUnderDefaultConfig(t *testing.T) {
	t.Parallel()
	repo := newLaneGateRepo(t)
	lane := "Wb-Lane: lane/t/1@" + strings.Repeat("a", 40)
	for _, message := range []string{
		"cut\n\nWb-Lane-Cut: lane/t/1\n",
		"cut\n\nCut from work branch w.\n\nWb-Work-Head: abc\nWb-Lane-Cut: lane/t/1\n",
		"Wb-Lane-Cut: lane/other/99\n",
		"Wb-Lane-Cut: lane/other/99\n\nCut.\n\nWb-Lane-Cut: lane/t/1\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n\na closing paragraph\n",
		"cut\n\nWb-Lane-Cut: lane/t/3\nWb-Lane-Cut: lane/t/4\n",
		"cut\n\nWb-Lane-Cut: lane/t/3\nWb-Lane-Cut:\n",
		"cut\n\nnot a trailer\nWb-Lane-Cut: lane/t/1\n",
		"cut\n\nfree text\nWb-Lane-Cut: lane/t/1\nSigned-off-by: A <a@example.test>\n",
		"cut\n\n(cherry picked from commit abc)\nfree one\nfree two\nfree three\nWb-Lane-Cut: lane/t/1\n",
		"cut\n\nWb-Lane-Cut : lane/t/1\n",
		"cut\n\nWb-Lane-Cut:lane/t/1\n",
		"cut\n\nWb-Lane-Cut lane/t/1\n",
		"cut\n\nWb Lane-Cut: lane/t/1\n",
		"cut\n\n\tWb-Lane-Cut: lane/t/1\n",
		"cut\n\n  indented\nWb-Lane-Cut: lane/t/1\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n  continued\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n# a comment\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n# a comment inside\nWb-Work-Head: abc\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\nWb-Lane-Cut\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n\n# a closing comment\n#\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n\n\n\n",
		"cut\n   \nWb-Lane-Cut: lane/t/1\n",
		"cut\n\nWb-Lane-Cut-Extra: lane/t/8\nWb-Lanes: lane/t/9\n",
		// The quarter rule at its boundary: two trailers, one git's own,
		// carry six free lines but not seven.
		"cut\n\nf1\nf2\nf3\nf4\nf5\nf6\nWb-Lane-Cut: lane/t/1\nSigned-off-by: A <a@example.test>\n",
		"cut\n\nf1\nf2\nf3\nf4\nf5\nf6\nf7\nWb-Lane-Cut: lane/t/1\nSigned-off-by: A <a@example.test>\n",
		// A line starting with a blank is a continuation even when a ':'
		// follows the blank.
		"cut\n\n :x\nWb-Lane-Cut: lane/t/1\n",
		// Only space, tab, CR and LF are blanks to git: not \v, \f or NBSP.
		"cut\n\nWb-Lane-Cut: lane/t/1\n\v\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n\fcontinued\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\n\u00a0\n",
		"cut\n\f\nWb-Lane-Cut: lane/t/1\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\v\n",
		"cut\n\nWb-Lane-Cut: lane/t/1\r\n",
		// A conflicts heading with a comment character needs a path under
		// it; git's old "Conflicts:" block needs none.
		"title\n\nWb-Lane-Cut: lane/t/2\n\nKnown Conflicts:\n",
		"Merge\n\n" + lane + "\nWb-Review: url\nCo-Authored-By: A <a@example.test>\n",
		"Merge\n\n" + lane + "\nWb-Review: url\n\n# Conflicts:\n#\ta.go\n#\tb.go\n",
		"Merge\n\n" + lane + "\nWb-Review: url\n\nConflicts:\n\ta.go\n",
		"Merge\n\n" + lane + "\n\na closing paragraph\n",
		"Merge\n\n" + lane + "\n\nW Conflicts:\nnot a path\n",
		"Merge\n\n" + lane + "\n\nW Conflicts:\n",
		"Merge\n\n" + lane + "\n\nConflicts:\n",
	} {
		sha := repo.commitMessage(message)
		raw := strings.TrimRight(hermeticGit(t, repo.work, "log", "-1", "--format=%(trailers:key=Wb-Lane-Cut,valueonly,separator=%x1f)%x00%(trailers:key=Wb-Lane,valueonly,separator=%x1f)", sha), "\n")
		body := hermeticGit(t, repo.work, "log", "-1", "--format=%B", sha)
		for index, key := range []string{laneCutKey, trailerLane} {
			want := strings.Split(raw, "\x00")[index]
			if got := strings.Join(trailerValues(body, key), "\x1f"); got != want {
				t.Errorf("%q, key %s: wb reads %q, git %q", message, key, got, want)
			}
		}
	}
}

// Astra M34 and M41: no repository configuration changes lane identity --
// not a comment character that starts "Wb-", not a trailer key alias, not
// another separator, not a fixed-string grep, not a UTF-16 log encoding --
// nor does a record separator in a cut's copied subject; and a conflicts
// hint written under another comment character still leaves the merge's
// trailer block last.
func TestLaneIdentityIgnoresTrailerCommentAndGrepConfiguration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	git := batchGit{run: runner.New(), dir: repo.work}
	// The cut's subject, copied from the work branch, holds the byte the
	// earlier log framing split records on.
	cut := repo.commitMessage("cut \x1e copied\x1f subject\n\nWb-Work-Head: abc\nWb-Lane-Cut: lane/t/2\n", repo.base)
	decoy := repo.commitMessage("decoy\n\ncut: lane/t/9\n", repo.base)
	merged := repo.commitMessage("lane t 1", repo.base)
	trailers := laneTrailers(LaneMerge{Branch: "lane/t/1", SHA: merged, Review: fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-7", merged), ReviewDigest: "digest", Reviewer: "opus@codex@reviewer"},
		ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "s1"})
	merge := repo.commitMessage("Merge lane/t/1\n\n"+trailers+"\n\nW Conflicts:\nW\ta.txt\n", repo.base, merged)
	identity := func() string {
		t.Helper()
		reached, err := lanesReachable(ctx, git, "t", cut, decoy, merge)
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(reached, func(a, b reachedLane) int { return strings.Compare(a.name, b.name) })
		aliased, err := laneNames(ctx, git, "alias", cut)
		if err != nil {
			t.Fatal(err)
		}
		ordinary, err := laneNames(ctx, git, "ordinary", decoy)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(reached, aliased, ordinary)
	}
	want := fmt.Sprint([]reachedLane{{"lane/t/1", 1, merged}, {"lane/t/2", 2, cut}}, []string{"lane/t/2"}, []string(nil))
	if got := identity(); got != want {
		t.Fatalf("default configuration: %s, want %s", got, want)
	}
	for _, setting := range [][2]string{{"core.commentChar", "W"}, {"trailer.cut.key", laneCutKey}, {"trailer.separators", "="}, {"grep.patternType", "fixed"}, {"i18n.logOutputEncoding", "UTF-16LE"}} {
		gateGit(t, repo.work, "config", setting[0], setting[1])
	}
	if got := identity(); got != want {
		t.Fatalf("configured: %s, want %s", got, want)
	}
}

// Astra M41: the log framing fails closed. A record whose first line is not
// commit IDs is an error, never a skipped commit.
func TestCommitLogRefusesARecordWithoutCommitIDs(t *testing.T) {
	t.Parallel()
	for _, output := range []string{"not-a-sha\nmessage\x00", strings.Repeat("a", 40) + " parent\nmessage\x00", "\nmessage\x00"} {
		git := batchGit{run: unansweredGit{Runner: runner.New(), match: "log -z", result: runner.Result{Stdout: output}}, dir: t.TempDir()}
		if entries, err := commitLog(context.Background(), git, "HEAD"); err == nil {
			t.Errorf("%q: entries %+v, want an error", output, entries)
		}
	}
}
