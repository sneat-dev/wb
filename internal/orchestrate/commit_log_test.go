package orchestrate

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
)

// sneat-dev/wb#1135: every commit message, trailer and lane identity read goes
// through commitLog. These tests pin what it reads -- every byte -- and that
// no repository configuration changes it.

// The reader keeps every byte of a message, the last record's final bytes
// included: nothing trims stdout.
func TestCommitLogKeepsEveryByteOfTheMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	git := batchGit{run: runner.New(), dir: repo.work}
	for _, message := range []string{
		"cut\n\nWb-Lane-Cut: lane/t/2\u00a0\n",
		"cut\n\nWb-Lane-Cut: lane/t/2  \n\n\n",
		"  leading blanks\n\nbody\t",
		"\u00a0subject\n",
	} {
		sha := repo.commitMessage(message, repo.base)
		entries, err := commitLog(ctx, git, "-1", sha, "--")
		if err != nil || len(entries) != 1 || entries[0].message != message || entries[0].sha != sha || !slices.Equal(entries[0].parents, []string{repo.base}) {
			t.Errorf("%q: entries %+v err %v", message, entries, err)
		}
	}
}

// Astra M45: the single-commit identity query (laneNames) and the history
// reader (lanesReachable) read the same bytes. A trailing NBSP is part of the
// trailer's value to both, so lane/t/2<NBSP> names no lane to either, even
// when the commit is not the last record the history reader reads.
func TestLaneNamesAndTheHistoryReaderAgreeByteForByte(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	git := batchGit{run: runner.New(), dir: repo.work}
	older := repo.commitMessage("cut one\n\nWb-Lane-Cut: lane/t/1\n", repo.base)
	newer := repo.commitMessage("cut two\n\nWb-Lane-Cut: lane/t/2\u00a0\n", older)
	reached, err := lanesReachable(ctx, git, "t", newer)
	if err != nil || fmt.Sprint(reached) != fmt.Sprint([]reachedLane{{"lane/t/1", 1, older}}) {
		t.Fatalf("history reads %v (%v)", reached, err)
	}
	if names, err := laneNames(ctx, git, "alias", newer); err != nil || names != nil {
		t.Fatalf("laneNames reads %q (%v); the history reader reads no lane", names, err)
	}
	if names, err := laneNames(ctx, git, "lane/t/2", newer); err == nil {
		t.Fatalf("lane/t/2 whose trailer names lane/t/2<NBSP> was judged as %q", names)
	}
}

// identityFixture is a cut, a recorded merge of a lane, and a work HEAD at
// that merge (unpublished, so wb integration merge judges it), on a repository whose origin/main is the base: every reader of
// lane identity has something to read.
type identityFixture struct {
	*laneGateRepo
	cut, merged, merge string
}

func newIdentityFixture(t *testing.T) *identityFixture {
	t.Helper()
	repo := newLaneGateRepo(t)
	return newIdentityFixtureOf(t, repo, repo.commitMessage)
}

// newIdentityFixtureOf builds the fixture in repo with commit, which commits
// the base tree with a message and parents.
func newIdentityFixtureOf(t *testing.T, repo *laneGateRepo, commit func(message string, parents ...string) string) *identityFixture {
	t.Helper()
	fixture := &identityFixture{laneGateRepo: repo}
	// The cut's subject, copied from the work branch, holds bytes an earlier
	// log framing split records on.
	fixture.cut = commit("cut \x1e copied\x1f subject\n\nCut from work branch w.\n\nWb-Work-Head: abc\nWb-Lane-Cut: lane/t/2\n", repo.base)
	fixture.merged = commit("lane t 1", repo.base)
	trailers := laneTrailers(LaneMerge{Branch: "lane/t/1", SHA: fixture.merged, Review: fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-7", fixture.merged), ReviewDigest: "digest", Reviewer: "opus@codex@reviewer"},
		ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "s1"})
	// The merge, unpublished on HEAD's first-parent line, holds such a byte
	// above its trailers too.
	fixture.merge = commit("Merge lane/t/1 \x1e into main\n\n"+trailers+"\n\nW Conflicts:\nW\ta.txt\n", repo.base, fixture.merged)
	gateGit(t, repo.work, "switch", "--quiet", "--detach", fixture.merge)
	return fixture
}

// identity is what every reader of lane identity and commit messages reads
// from the fixture.
func (fixture *identityFixture) identity(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	git := batchGit{run: runner.New(), dir: fixture.work}
	options := fixture.options()
	var report []string
	add := func(name string, value any, err error) {
		if err != nil {
			value = "error: " + err.Error()
		}
		report = append(report, fmt.Sprintf("%s=%v", name, value))
	}
	reached, err := lanesReachable(ctx, git, "t", fixture.cut, fixture.merge)
	slices.SortFunc(reached, func(a, b reachedLane) int { return strings.Compare(a.name, b.name) })
	add("lanesReachable", reached, err)
	names, err := laneNames(ctx, git, "alias", fixture.cut)
	add("laneNames", names, err)
	merge, record, err := laneMergeFor(ctx, git, fixture.merged, fixture.merge)
	add("laneMergeFor", merge+" "+record.Branch+"@"+record.SHA, err)
	through, err := options.mergedThroughRecord(ctx, git, fixture.merged)
	add("mergedThroughRecord", through, err)
	walk, err := localWalk(ctx, git, "refs/remotes/origin/main", fixture.merge)
	var walked []string
	for _, commit := range walk {
		record, ok := parseLaneTrailers(commit.Message)
		walked = append(walked, fmt.Sprintf("%s %v %s %v %q", commit.SHA, commit.Parents, record.Branch, ok, commit.Message))
	}
	add("localWalk", walked, err)
	subject, err := firstCommitSubject(ctx, git, fixture.base, "refs/remotes/origin/main", fixture.cut)
	add("firstCommitSubject", fmt.Sprintf("%q", subject), err)
	lanes := []LaneMerge{{SHA: fixture.cut}}
	err = laneSubjects(ctx, git, lanes)
	add("laneSubjects", fmt.Sprintf("%q", lanes[0].Subject), err)
	unrecorded, issues, missing, err := options.localMerges(ctx, git, "refs/remotes/origin/main", nil)
	add("localMerges", fmt.Sprintf("%q %+v %q", unrecorded, issues, missing), err)
	// Commit dates differ between repositories, so SHAs do; the report
	// names each commit by its role.
	var roles []string
	for _, form := range []func(string) string{func(sha string) string { return sha }, shortMergeRevision} {
		roles = append(roles, form(fixture.cut), "<cut>", form(fixture.merged), "<merged>", form(fixture.merge), "<merge>", form(fixture.base), "<base>")
	}
	return strings.NewReplacer(roles...).Replace(strings.Join(report, "\n"))
}

// options judge the fixture's merge as wb integration merge does on main,
// where no Work Log records lane/t/1.
func (fixture *identityFixture) options() IntegrationOptions {
	operator := ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
	return IntegrationOptions{Integration: "main", Worktree: fixture.work, run: runner.New(), operator: func() ReviewerIdentity { return operator },
		laneCut: func(string, string, string, string) (bool, error) { return false, nil }}
}

// Astra R2: the unpublished merge's message holds 0x1e, the separator the
// old localMerges parser split records on, which cut the merge's header
// from its trailers and reported a recorded lane merge as an unrecorded
// merge. Read whole, under default configuration and under a hostile output
// encoding, it is the recorded merge of lane/t/1, and the gate's one finding
// is that no Work Log records that cut.
func TestLocalMergesJudgesAMergeHoldingTheOldSeparator(t *testing.T) {
	t.Parallel()
	for _, encoding := range []string{"", "UTF-16LE"} {
		fixture := newIdentityFixture(t)
		if encoding != "" {
			gateGit(t, fixture.work, "config", "i18n.logOutputEncoding", encoding)
		}
		unrecorded, issues, missing, err := fixture.options().localMerges(context.Background(), batchGit{run: runner.New(), dir: fixture.work}, "refs/remotes/origin/main", nil)
		lane := "lane/t/1@" + fixture.merged
		if err != nil || unrecorded != "" || len(issues) != 1 || issues[0].Code != BatchRefusalLaneUnrecorded || issues[0].Source != lane || len(missing) != 1 || !strings.HasPrefix(missing[0], lane+"=") {
			t.Fatalf("encoding %q: unrecorded %q issues %+v missing %q err %v", encoding, unrecorded, issues, missing, err)
		}
	}
	// An ordinary merge of a commit the target lacks is an unrecorded merge,
	// named by its SHA however its message reads.
	fixture := newIdentityFixture(t)
	side := fixture.commitMessage("side \x1e commit", fixture.base)
	ordinary := fixture.commitMessage("Merge side \x1e branch\n", fixture.base, side)
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", ordinary)
	if unrecorded, issues, _, err := fixture.options().localMerges(context.Background(), batchGit{run: runner.New(), dir: fixture.work}, "refs/remotes/origin/main", nil); err != nil || unrecorded != ordinary || len(issues) != 0 {
		t.Fatalf("an ordinary merge: unrecorded %q issues %+v err %v", unrecorded, issues, err)
	}
}

// sneat-dev/wb#1135: no single configuration key changes what any reader
// of lane identity or commit messages reads. Each key runs on its own
// repository, against the same fixture under default configuration.
// log.showSignature needs a signing program and is proved in the e2e tier
// (TestE2ELaneIdentityReadersIgnoreSignedHistory).
func TestLaneIdentityReadersIgnoreEachConfigurationKey(t *testing.T) {
	t.Parallel()
	want := newIdentityFixture(t).identity(t)
	for _, setting := range [][2]string{
		{"core.commentChar", "W"},
		{"core.commentChar", "auto"},
		{"trailer.cut.key", laneCutKey},
		{"trailer.separators", "="},
		{"trailer.where", "start"},
		{"grep.patternType", "fixed"},
		{"grep.patternType", "perl"},
		{"i18n.logOutputEncoding", "UTF-16LE"},
		{"merge.log", "true"},
		{"log.decorate", "full"},
		{"format.pretty", "oneline"},
	} {
		t.Run(setting[0]+"="+setting[1], func(t *testing.T) {
			t.Parallel()
			fixture := newIdentityFixture(t)
			gateGit(t, fixture.work, "config", setting[0], setting[1])
			if got := fixture.identity(t); got != want {
				t.Fatalf("%s=%s reads\n%s\nwant\n%s", setting[0], setting[1], got, want)
			}
		})
	}
}

// writtenLane is a lane merge WB wrote and what reading it back must give.
type writtenLane struct {
	merge  string
	record laneRecord
}

// sneat-dev/wb#1135 round trip: every trailer shape WB writes -- a cut, a
// clean lane merge, an operator-resolved conflicted lane merge, a refresh
// merge, and a lane merge whose trailer block wb git commit extended --
// reads back exactly, under default configuration and under every
// configuration key that could change writing or reading.
func TestTrailersWBWritesReadBackExactly(t *testing.T) {
	t.Parallel()
	for name, settings := range map[string][][2]string{
		"default": nil,
		"hostile": {
			{"merge.log", "true"}, {"core.commentChar", ";"}, {"trailer.separators", "="}, {"trailer.cut.key", laneCutKey},
			{"trailer.ifexists", "replace"}, {"grep.patternType", "perl"}, {"i18n.logOutputEncoding", "UTF-16LE"}, {"commit.cleanup", "verbatim"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			roundTripWBTrailers(t, settings)
		})
	}
}

func roundTripWBTrailers(t *testing.T, settings [][2]string) {
	t.Helper()
	ctx := context.Background()
	fixture := newCutFixture(t)
	for _, setting := range settings {
		gateGit(t, fixture.work, "config", setting[0], setting[1])
	}
	git := batchGit{run: runner.New(), dir: fixture.work}
	cut := mustCut(t)(CutLane(ctx, fixture.options()))
	if names, err := laneNames(ctx, git, "alias", cut.LaneSHA); err != nil || !slices.Equal(names, []string{cut.Lane}) {
		t.Fatalf("cut %s reads as %q (%v)", cut.Lane, names, err)
	}
	if reached, err := lanesReachable(ctx, git, "wb-task", cut.LaneSHA); err != nil || fmt.Sprint(reached) != fmt.Sprint([]reachedLane{{cut.Lane, 1, cut.LaneSHA}}) {
		t.Fatalf("history reads %v (%v)", reached, err)
	}
	if subject := gateGit(t, fixture.work, "show", "-s", "--encoding=UTF-8", "--format=%s", cut.LaneSHA); subject != "feat: the first work commit" {
		t.Fatalf("cut subject %q", subject)
	}
	operator := ReviewerIdentity{Model: "opus", Harness: "claude-code", Session: "operator"}
	options := IntegrationOptions{Integration: "integration/d", To: "main", Worktree: fixture.work, run: runner.New(), operator: func() ReviewerIdentity { return operator }}
	review := func(sha string, id int) LaneMerge {
		return LaneMerge{SHA: sha, Review: fmt.Sprintf("https://github.com/acme/app/commit/%s#commitcomment-%d", sha, id), ReviewDigest: fmt.Sprintf("digest-%d", id), Reviewer: "opus@codex@reviewer"}
	}
	record := func(lane LaneMerge, id int64) laneRecord {
		return laneRecord{Branch: lane.Branch, SHA: lane.SHA, Review: lane.Review, CommentID: id, Digest: lane.ReviewDigest, Reviewer: lane.Reviewer, MergedBy: operator}
	}
	var written []writtenLane
	// A clean lane merge.
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", "origin/integration/d")
	clean := review(cut.LaneSHA, 1)
	clean.Branch = cut.Lane
	if conflicts, err := options.mergeLane(ctx, git, &clean, operator); err != nil || conflicts != nil {
		t.Fatalf("clean merge: %v %v", conflicts, err)
	}
	written = append(written, writtenLane{clean.MergeCommit, record(clean, 1)})
	// A conflicted lane merge the operator resolved with git commit --no-edit:
	// the conflicts hint stays in the message, under the configured comment
	// character.
	integrationTip := gateGit(t, fixture.work, "rev-parse", "HEAD")
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", fixture.base)
	conflicting := review(fixture.commit("a.txt", "lane side\n", "feat: lane side"), 2)
	conflicting.Branch = "lane/other/1"
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", integrationTip)
	fixture.commit("a.txt", "integration side\n", "feat: integration side")
	if conflicts, err := options.mergeLane(ctx, git, &conflicting, operator); err != nil || !slices.Equal(conflicts, []string{"a.txt"}) {
		t.Fatalf("conflicted merge: %v %v", conflicts, err)
	}
	fixture.write("a.txt", "resolved\n")
	gateGit(t, fixture.work, "add", "a.txt")
	gateGit(t, fixture.work, "commit", "--quiet", "--no-edit")
	resolved := gateGit(t, fixture.work, "rev-parse", "HEAD")
	if message := gateGit(t, fixture.work, "cat-file", "commit", resolved); !strings.Contains(message, "Conflicts:") {
		t.Fatalf("the resolution carries no conflicts hint:\n%s", message)
	}
	written = append(written, writtenLane{resolved, record(conflicting, 2)})
	// A lane merge whose trailer block wb git commit extended with its own
	// trailers.
	extended := review(fixture.commitMessage("lane ext 1", fixture.base), 3)
	extended.Branch = "lane/ext/1"
	message := "Merge lane/ext/1 into integration/d\n\n" + laneTrailers(extended, operator) + "\nWb-Effort: e1\nWb-Session: s1\nWb-Umbrella: github:acme/app#1\n"
	written = append(written, writtenLane{fixture.commitMessage(message, resolved, extended.SHA), record(extended, 3)})
	for _, lane := range written {
		entries, err := commitLog(ctx, git, "-1", lane.merge, "--")
		if err != nil || len(entries) != 1 {
			t.Fatalf("read %s: %+v %v", lane.merge, entries, err)
		}
		if got, ok := laneMergeOf(entries[0]); !ok || got != lane.record {
			t.Errorf("merge %s reads %+v (ok %v), want %+v", lane.merge, got, ok, lane.record)
		}
		if values := trailerValues(entries[0].message, trailerLane); !slices.Equal(values, []string{lane.record.Branch + "@" + lane.record.SHA}) {
			t.Errorf("merge %s Wb-Lane values %q", lane.merge, values)
		}
	}
	// A refresh merge: no lane merge, its Wb-Refresh trailer naming the target.
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", fixture.base)
	target := fixture.commit("m.txt", "main moved\n", "feat: main moved")
	gateGit(t, fixture.work, "push", "--quiet", "origin", "HEAD:refs/heads/main")
	gateGit(t, fixture.work, "switch", "--quiet", "--detach", resolved)
	if _, tip, finding, err := options.refreshFromTarget(ctx, git); err != nil || finding != nil || tip != target {
		t.Fatalf("refresh: tip %s finding %v err %v", tip, finding != nil, err)
	}
	refresh := gateGit(t, fixture.work, "rev-parse", "HEAD")
	entries, err := commitLog(ctx, git, "-1", refresh, "--")
	if err != nil || len(entries) != 1 {
		t.Fatalf("read refresh: %+v %v", entries, err)
	}
	if _, ok := laneMergeOf(entries[0]); ok {
		t.Errorf("refresh %s reads as a lane merge", refresh)
	}
	if values := trailerValues(entries[0].message, trailerRefresh); !slices.Equal(values, []string{"main@" + target}) {
		t.Errorf("refresh Wb-Refresh values %q", values)
	}
	if values := trailerValues(entries[0].message, trailerMergedBy); !slices.Equal(values, []string{operator.String()}) {
		t.Errorf("refresh Wb-Merged-By values %q", values)
	}
}

// Astra R2: the subjects shown to people -- a promotion body's lane lines,
// a cut's title -- are trimmed as main's `git log --format=%s` output was,
// so neither changes; the subject itself is read untrimmed.
func TestDisplaySubjectsAreTrimmedAsBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := newLaneGateRepo(t)
	git := batchGit{run: runner.New(), dir: repo.work}
	sha := repo.commitMessage("  \tpadded subject \t\n\nbody\n", repo.base)
	if entry, err := commitMessage(ctx, git, sha); err != nil || entry.subject != "  \tpadded subject" {
		t.Fatalf("subject %q (%v)", entry.subject, err)
	}
	lanes := []LaneMerge{{SHA: sha}}
	if err := laneSubjects(ctx, git, lanes); err != nil || lanes[0].Subject != "padded subject" {
		t.Fatalf("laneSubjects %q (%v)", lanes[0].Subject, err)
	}
	if subject, err := firstCommitSubject(ctx, git, repo.base, "refs/remotes/origin/main", sha); err != nil || subject != "padded subject" {
		t.Fatalf("firstCommitSubject %q (%v)", subject, err)
	}
}
