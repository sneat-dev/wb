package orchestrate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
		"spaced with commas":   {"VERDICT: blockers = 0, majors = 0, minors = 0, land = yes", true},
		"case-insensitive":     {"verdict: Blockers=0 MAJORS=0 Land=YES", true},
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
	command := exec.Command("git", append([]string{"-c", "user.name=WB Test", "-c", "user.email=wb@example.test", "-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return strings.TrimSpace(string(output))
}

func newLaneGateRepo(t *testing.T) *laneGateRepo {
	t.Helper()
	root := t.TempDir()
	repo := &laneGateRepo{t: t, origin: filepath.Join(root, "origin.git"), work: filepath.Join(root, "work")}
	gateGit(t, root, "init", "--quiet", "--bare", repo.origin)
	gateGit(t, root, "clone", "--quiet", repo.origin, repo.work)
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
