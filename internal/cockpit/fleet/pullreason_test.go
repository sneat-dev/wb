package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/prsnapshot"
	"github.com/sneat-dev/wb/internal/prwatch"
	"github.com/sneat-dev/wb/internal/remotestate"
)

// unreadable is an observation that failed for cause, as the watcher reports
// it: an outcome whose snapshot holds the wrapped error of the read.
func unreadable(cause error) observeStep {
	return observeStep{outcome: snapshotOutcome(prsnapshot.Snapshot{Err: fmt.Errorf("read pull request acme/widgets#1: %w", cause)}, prwatch.KindUnavailable)}
}

func mergedPull() observeStep {
	return observeStep{outcome: snapshotOutcome(prsnapshot.Snapshot{State: "closed", Merged: true}, prwatch.KindMerged)}
}

// TestTheDocumentSaysWhyPullRequestStateIsUnknown tells apart the four things
// an unknown state can mean: gh is missing, gh is not signed in, GitHub has not
// answered yet, and nothing is unknown.
func TestTheDocumentSaysWhyPullRequestStateIsUnknown(t *testing.T) {
	t.Parallel()
	open := openChecks(map[string]int{"pass": 1})
	for name, test := range map[string]struct {
		first, second observeStep
		want          string
	}{
		"gh is missing":                      {unreadable(githubobserver.ErrGHNotFound), unreadable(githubobserver.ErrGHNotFound), PullRequestsGHNotFound},
		"gh is not signed in":                {unreadable(githubobserver.ErrGHNotSignedIn), unreadable(githubobserver.ErrGHNotSignedIn), PullRequestsGHNotSignedIn},
		"GitHub has not answered":            {unreadable(errors.New("connection refused")), unreadable(errors.New("connection refused")), PullRequestsNotChecked},
		"one of two is not checked":          {open, unreadable(errors.New("HTTP 404")), PullRequestsNotChecked},
		"one answer shows that gh works":     {open, unreadable(githubobserver.ErrGHNotSignedIn), PullRequestsNotChecked},
		"all are checked":                    {open, mergedPull(), ""},
		"a watcher error with a known cause": {observeStep{err: githubobserver.ErrGHNotFound}, observeStep{panics: true}, PullRequestsGHNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			snapshotter, _, _ := pullObserved(&fakeObserver{script: map[int][]observeStep{1: {test.first}, 2: {test.second}}}, binding(1), binding(2))
			refreshAndSettle(t, snapshotter)
			if got := snapshotter.Document().PullRequestsReason; got != test.want {
				t.Fatalf("pull_requests_reason = %q, want %q", got, test.want)
			}
			body, err := json.Marshal(snapshotter.Document())
			if err != nil || strings.Contains(string(body), `"pull_requests_reason"`) != (test.want != "") {
				t.Fatalf("the reason must be in the JSON exactly when there is one: %v %s", err, body)
			}
			if strings.Contains(string(body), "open_pull_request_count") {
				t.Fatalf("a count that is not known was sent: %s", body)
			}
		})
	}
}

func TestNoRecordedPullRequestLeavesNothingUnknown(t *testing.T) {
	t.Parallel()
	unnamed := binding(1)
	unnamed.Repository = ""
	snapshotter, _, _ := pullObserved(&fakeObserver{}, unnamed)
	if got := pullRequestsReason(nil, false, nil, ""); got != PullRequestsNotChecked {
		t.Errorf("before the records are read = %q, want %q", got, PullRequestsNotChecked)
	}
	refreshAndSettle(t, snapshotter)
	if got := snapshotter.Document().PullRequestsReason; got != "" {
		t.Errorf("with no pull request to observe = %q, want none", got)
	}
}

// TestALostSignInShowsBesideTheLastValuesAndClears follows one pull request
// through a sign-in that is lost and restored, and then its merge, after which
// nothing is left to read and an old cause says nothing.
func TestALostSignInShowsBesideTheLastValuesAndClears(t *testing.T) {
	t.Parallel()
	open := openChecks(map[string]int{"pass": 1})
	observer := &fakeObserver{script: map[int][]observeStep{1: {open, unreadable(githubobserver.ErrGHNotSignedIn), open}}}
	snapshotter, clock, _ := pullObserved(observer, binding(1))
	for step, want := range []string{"", PullRequestsGHNotSignedIn, ""} {
		refreshAndSettle(t, snapshotter)
		if got := snapshotter.Document().PullRequestsReason; got != want {
			t.Fatalf("step %d: pull_requests_reason = %q, want %q", step, got, want)
		}
		if got := pullEntry(t, snapshotter, 1); got.State != "open" || got.CheckedAt.IsZero() {
			t.Fatalf("step %d: the last values are gone: %+v", step, got)
		}
		clock.advance(time.Hour)
	}
	merged := map[string]pullObservation{pullKey("acme/widgets", 1): {state: "merged", done: true}}
	if got := pullRequestsReason(snapshotter.bindings, true, merged, PullRequestsGHNotFound); got != "" {
		t.Errorf("with every pull request merged = %q, want none", got)
	}
}

// TestTheCauseOfFailedReadsIsLoggedOnce runs several passes that fail the same
// way: one line for a cause that is this machine's, one for each pull request
// for a cause of its own, and again only after a recovery.
func TestTheCauseOfFailedReadsIsLoggedOnce(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var lines []string
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		taken := lines
		lines = nil
		return taken
	}
	open, missing := openChecks(map[string]int{"pass": 1}), unreadable(githubobserver.ErrGHNotFound)
	broken := unreadable(errors.New("GitHub returned HTTP 502:\nbad gateway"))
	observer := &fakeObserver{script: map[int][]observeStep{
		1: {missing, missing, missing, broken, broken, broken, open, broken},
		2: {missing, missing, missing, open},
	}}
	sources := oneRepoSources("/repo/widgets")
	sources.remote = nil
	sources.bindings = append(sources.bindings[:0], binding(1), binding(2))
	snapshotter, clock := newSnapshotter(sources.collectors(), func(options *Options) {
		options.PullRequests, options.PullRequestHourlyBudget = observer, 400
		options.Logf = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			lines = append(lines, fmt.Sprintf(format, args...))
		}
	})
	pass := func(times int) []string {
		for range times {
			refreshAndSettle(t, snapshotter)
			clock.advance(time.Hour)
		}
		return take()
	}
	if got := pass(3); len(got) != 1 || !strings.Contains(got[0], "gh) was not found") || !strings.Contains(got[0], "restart the daemon") {
		t.Fatalf("three passes without gh logged %q, want the cause once", got)
	}
	if got := pass(3); len(got) != 1 || !strings.Contains(got[0], "acme/widgets#1") || !strings.Contains(got[0], "HTTP 502") || strings.Contains(got[0], "\n") {
		t.Fatalf("three passes with one unreadable pull request logged %q, want its cause once, on one line", got)
	}
	if got := pass(2); len(got) != 1 || !strings.Contains(got[0], "acme/widgets#1") {
		t.Fatalf("a failure after a recovery logged %q, want it once", got)
	}
}

func TestThePullRequestReasonIsNeverExportedAndAnExportCarryingItIsRefused(t *testing.T) {
	t.Parallel()
	snapshotter, _, _ := pullObserved(&fakeObserver{script: map[int][]observeStep{1: {unreadable(githubobserver.ErrGHNotFound)}}}, binding(1))
	refreshAndSettle(t, snapshotter)
	if snapshotter.Document().PullRequestsReason == "" {
		t.Fatal("the document has no reason: the check below would be vacuous")
	}
	body, err := json.Marshal(snapshotter.Export(false))
	if err != nil || strings.Contains(string(body), "pull_requests_reason") {
		t.Fatalf("an older wb refuses an export with a field it does not know: %v %s", err, body)
	}
	if rule := stringRules["Document.pull_requests_reason"]; rule(PullRequestsGHNotFound) || !rule("") {
		t.Fatal("the decoder accepts pull_requests_reason in an export")
	}
}

// TestACachedRepositoryWithNoPullRequestInItsSnapshotHasNoCount shows that a
// snapshot, which does not say whether GitHub was read, is not taken as a 0.
func TestACachedRepositoryWithNoPullRequestInItsSnapshotHasNoCount(t *testing.T) {
	t.Parallel()
	now := newClock().Now()
	view := mapRemote(testMachine, "me", "/projects", []remotestate.Entry{{Snapshot: remotestate.Snapshot{
		Login: "a", Machine: "desk", PublishedAt: now,
		Worktrees: []remotestate.WorktreeState{
			{Task: "t", Repository: "o/none", Branch: "b"},
			{Task: "t", Repository: "o/one", Branch: "b", PullRequest: &remotestate.PullRequestState{Number: 2, State: "open"}},
		},
	}}}, now)
	if len(view.repositories) != 2 {
		t.Fatalf("repositories = %+v", view.repositories)
	}
	for _, repository := range view.repositories {
		count := repository.OpenPullRequestCount
		if repository.Name == "o/one" && (count == nil || *count != 1) {
			t.Errorf("%s: open pull request count = %v, want 1", repository.Name, count)
		}
		if repository.Name == "o/none" && count != nil {
			t.Errorf("%s: open pull request count = %d, want none", repository.Name, *count)
		}
	}
}
