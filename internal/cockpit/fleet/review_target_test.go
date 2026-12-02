package fleet

import (
	"github.com/sneat-dev/wb/internal/discover"
	"github.com/sneat-dev/wb/internal/prsnapshot"
	"github.com/sneat-dev/wb/internal/prwatch"
	"github.com/sneat-dev/wb/internal/worktrees"
	"strings"
	"testing"
)

func TestReviewTargetsAreLocalKnownAndNotActivelyOwned(t *testing.T) {
	t.Parallel()
	s := &Snapshotter{repos: map[string]*repoState{"repo": {repo: discover.Repo{Org: "acme", Name: "app"}, scanned: true, entries: repoEntries{branches: []Branch{{Entry: Entry{ID: "branch", Route: RouteLocal}, Name: "fix", Scope: BranchLocal}}}}}}
	s.doc = Document{Worktrees: []Worktree{{Entry: Entry{ID: "tree", Route: RouteLocal}, Repository: "repo", Branch: "fix", Name: "task"}}, PullRequests: []PullRequest{{Entry: Entry{ID: "pr", Route: RouteLocal}, Repository: "repo", Branch: "fix", URL: "https://github.com/acme/app/pull/1"}}}
	for _, kindID := range [][2]string{{"worktree", "tree"}, {"branch", "branch"}, {"pull_request", "pr"}} {
		target, ok := s.ResolveReviewTarget(kindID[0], kindID[1], "repo")
		if !ok || target.Repository != "acme/app" || target.Branch != "fix" {
			t.Fatalf("known target refused: %+v %v", target, ok)
		}
	}
	for _, kindID := range [][2]string{{"command", "tree"}, {"worktree", "unknown"}, {"branch", "unknown"}, {"pull_request", "unknown"}} {
		if _, ok := s.ResolveReviewTarget(kindID[0], kindID[1], "repo"); ok {
			t.Fatal("unknown target accepted")
		}
	}
	s.repos["repo"].entries.worktrees = []Worktree{{Branch: "fix", OwnerState: OwnerActive}}
	for _, kindID := range [][2]string{{"worktree", "tree"}, {"branch", "branch"}, {"pull_request", "pr"}} {
		if _, ok := s.ResolveReviewTarget(kindID[0], kindID[1], "repo"); ok {
			t.Fatal("active owner admitted")
		}
	}
	s.repos["repo"].entries.worktrees = nil
	s.doc.Worktrees[0].Route = RouteCached
	if _, ok := s.ResolveReviewTarget("worktree", "tree", ""); ok {
		t.Fatal("remote identity admitted")
	}
	s.repos["repo"].repo.Archived = true
	if _, ok := s.ResolveReviewTarget("branch", "branch", "repo"); ok {
		t.Fatal("archived repository admitted")
	}
}

type reviewRecordCollector struct {
	record WorktreeRecord
	found  bool
}

func (c reviewRecordCollector) Record(string) (WorktreeRecord, bool) { return c.record, c.found }
func TestReviewAssessmentPinsExactProviderObjectAndCurrentOwner(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	git := newFakeGit(t).when(func(call gitCall) bool { return len(call.Args) > 0 && call.Args[0] == "rev-parse" }, gitReply{Out: head + "\n"}).when(func(call gitCall) bool { return strings.Contains(call.String(), "status --porcelain") }, gitReply{Out: " M tracked\x00?? untracked\x00"}).when(func(call gitCall) bool { return call.String() == "version" }, gitReply{Out: "git version 2.47.0"}).when(func(call gitCall) bool { return strings.HasPrefix(call.String(), "config ") }, gitReply{})
	observer := &fakeObserver{script: map[int][]observeStep{1: {{outcome: snapshotOutcome(prsnapshot.Snapshot{State: "open", Head: head}, prwatch.KindChecksPending)}}}}
	s := &Snapshotter{reviewGit: git, repos: map[string]*repoState{"repo": {repo: discover.Repo{Org: "acme", Name: "app", Path: "/canonical"}, scanned: true, linked: []LinkedWorktree{{Path: "/worktree", Branch: "fix"}}}}, pullObserver: observer, collectors: Collectors{Records: reviewRecordCollector{found: true, record: WorktreeRecord{Task: "task", Branch: "fix", Owner: worktrees.OwnerGone}}}}
	s.doc = Document{Worktrees: []Worktree{{Entry: Entry{ID: "tree", Route: RouteLocal}, Repository: "repo", Branch: "fix", Task: "task"}}, PullRequests: []PullRequest{{Entry: Entry{ID: "pr", Route: RouteLocal}, Repository: "repo", Branch: "fix", Number: 1}}}
	assessed, err := s.AssessReviewTarget(t.Context(), "pull_request", "pr", "")
	if err != nil || assessed.Head != head || assessed.Digest == "" || assessed.Number != 1 {
		t.Fatalf("assessment lost identity: %+v %v", assessed, err)
	}
	calls := git.running()
	if len(calls) != 5 || !strings.Contains(calls[1].String(), head+"^{commit}") {
		t.Fatalf("used branch name instead of provider object: %+v", calls)
	}
	s.collectors.Records = reviewRecordCollector{found: true, record: WorktreeRecord{Owner: worktrees.OwnerLive}}
	if _, err = s.AssessReviewTarget(t.Context(), "worktree", "tree", ""); err == nil {
		t.Fatal("live owner admitted")
	}
	s.collectors.Records = reviewRecordCollector{found: false}
	if _, err = s.AssessReviewTarget(t.Context(), "worktree", "tree", ""); err == nil {
		t.Fatal("unknown ownership admitted")
	}
	s.collectors.Records = reviewRecordCollector{found: true, record: WorktreeRecord{Task: "task", Branch: "fix", Owner: worktrees.OwnerGone}}
	s.gitOld = true
	if _, err = s.AssessReviewTarget(t.Context(), "worktree", "tree", ""); err == nil {
		t.Fatal("unsupported Git admitted")
	}
	s.gitOld = false
	s.pullObserver = nil
	if _, err = s.AssessReviewTarget(t.Context(), "pull_request", "pr", ""); err == nil {
		t.Fatal("missing provider admitted")
	}
}
