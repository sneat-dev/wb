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
		"a watcher error with a known cause": {observeStep{err: githubobserver.ErrGHNotFound}, observeStep{err: githubobserver.ErrGHNotFound}, PullRequestsGHNotFound},
		"one 401 and one 503":                {unreadable(githubobserver.ErrGHNotSignedIn), unreadable(errors.New("HTTP 503")), PullRequestsNotChecked},
		"one 503 and one 401":                {unreadable(errors.New("HTTP 503")), unreadable(githubobserver.ErrGHNotSignedIn), PullRequestsNotChecked},
		"two causes of the machine":          {unreadable(githubobserver.ErrGHNotFound), unreadable(githubobserver.ErrGHNotSignedIn), PullRequestsNotChecked},
		"a known cause and a panic":          {unreadable(githubobserver.ErrGHNotFound), observeStep{panics: true}, PullRequestsNotChecked},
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
	if got := pullRequestsReason(nil, false, nil, nil, ""); got != PullRequestsNotChecked {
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
	if got := pullRequestsReason(snapshotter.bindings, true, merged, nil, PullRequestsGHNotFound); got != "" {
		t.Errorf("with every pull request merged = %q, want none", got)
	}
}

// TestAFailedReadOfTheRecordsLeavesTheCountIncomplete loses the local records
// after a good pass, by an error and by a panic: a pull request recorded since is
// not known, so the last entries stay and the document says that they may not be
// all.
func TestAFailedReadOfTheRecordsLeavesTheCountIncomplete(t *testing.T) {
	t.Parallel()
	snapshotter, clock, sources := pullObserved(&fakeObserver{script: map[int][]observeStep{1: {mergedPull()}}}, binding(1))
	set := func(err error, panicIn string) func() {
		return func() {
			sources.mu.Lock()
			defer sources.mu.Unlock()
			sources.bindingErr, sources.panicIn = err, panicIn
		}
	}
	for step, test := range []struct {
		change func()
		want   string
	}{
		{set(nil, ""), ""}, {set(errors.New("denied"), ""), PullRequestsNotChecked},
		{set(nil, "pull-requests"), PullRequestsNotChecked}, {set(nil, ""), ""},
	} {
		test.change()
		err := snapshotter.Refresh(t.Context())
		snapshotter.side.Wait()
		if (err != nil) != (test.want != "") {
			t.Fatalf("step %d: refresh = %v", step, err)
		}
		if got := snapshotter.Document().PullRequestsReason; got != test.want {
			t.Fatalf("step %d: pull_requests_reason = %q, want %q", step, got, test.want)
		}
		if got := pullEntry(t, snapshotter, 1); got.State != "merged" {
			t.Fatalf("step %d: the last entry is gone: %+v", step, got)
		}
		clock.advance(time.Minute)
	}
}

// TestAFailedRefreshLeavesTheCountIncompleteUntilAReadSucceeds follows a closed
// pull request that is reopened while GitHub answers 503: its last state and
// check time stay, and the document says that they are not current. A merged
// pull request beside it is final and never makes the document incomplete.
func TestAFailedRefreshLeavesTheCountIncompleteUntilAReadSucceeds(t *testing.T) {
	t.Parallel()
	closed := observeStep{outcome: snapshotOutcome(prsnapshot.Snapshot{State: "closed"}, prwatch.KindClosed)}
	down := unreadable(errors.New("GitHub returned HTTP 503"))
	observer := &fakeObserver{script: map[int][]observeStep{1: {closed, down, down, openChecks(map[string]int{"pass": 1})}, 2: {mergedPull()}}}
	snapshotter, clock, _ := pullObserved(observer, binding(1), binding(2))
	var checked time.Time
	for step, want := range []struct{ state, reason string }{
		{"closed", ""}, {"closed", PullRequestsNotChecked}, {"closed", PullRequestsNotChecked}, {"open", ""},
	} {
		refreshAndSettle(t, snapshotter)
		if step == 0 {
			checked = pullEntry(t, snapshotter, 1).CheckedAt
		}
		got := pullEntry(t, snapshotter, 1)
		if reason := snapshotter.Document().PullRequestsReason; got.State != want.state || reason != want.reason {
			t.Fatalf("step %d: state %q with reason %q, want %q with %q", step, got.State, reason, want.state, want.reason)
		}
		if refreshed := !got.CheckedAt.Equal(checked); refreshed != (want.state == "open") {
			t.Fatalf("step %d: checked_at = %v, first checked at %v", step, got.CheckedAt, checked)
		}
		clock.advance(time.Hour + time.Minute)
	}
}

// TestAFailureThatNoMachineWideMessageCoversIsLoggedForItsPullRequest runs
// passes in which one read succeeds and another is refused for a cause that
// would be the machine's, had nothing succeeded.
func TestAFailureThatNoMachineWideMessageCoversIsLoggedForItsPullRequest(t *testing.T) {
	t.Parallel()
	open, refused := openChecks(map[string]int{"pass": 1}), unreadable(githubobserver.ErrGHNotSignedIn)
	missing := unreadable(githubobserver.ErrGHNotFound)
	for name, test := range map[string]struct {
		first, second observeStep
		want          []string
	}{
		"beside a success":       {open, refused, []string{"acme/widgets#2 cannot be read: read pull request acme/widgets#1: the GitHub CLI (gh) is not signed in"}},
		"beside another cause":   {missing, refused, []string{"acme/widgets#1 cannot be read", "acme/widgets#2 cannot be read"}},
		"covered by one message": {refused, refused, []string{"no pull request state: the GitHub CLI (gh) is not signed in"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := &passLog{}
			sources := oneRepoSources("/repo/widgets")
			sources.remote = nil
			sources.bindings = append(sources.bindings[:0], binding(1), binding(2))
			observer := &fakeObserver{script: map[int][]observeStep{1: {test.first}, 2: {test.second}}}
			snapshotter, clock := newSnapshotter(sources.collectors(), func(options *Options) {
				options.PullRequests, options.PullRequestHourlyBudget, options.Logf = observer, 400, log.logf
			})
			for range 3 {
				refreshAndSettle(t, snapshotter)
				clock.advance(time.Hour)
			}
			got := log.take()
			if len(got) != len(test.want) {
				t.Fatalf("three passes logged %q, want one line for each of %q", got, test.want)
			}
			for index, want := range test.want {
				if !strings.Contains(got[index], want) {
					t.Errorf("line %d = %q, want %q", index, got[index], want)
				}
			}
		})
	}
}

// passLog is the snapshotter's log, taken pass by pass.
type passLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *passLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *passLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	taken := l.lines
	l.lines = nil
	return taken
}

// TestTheCauseOfFailedReadsIsLoggedOnce runs several passes that fail the same
// way: one line for a cause that is this machine's, one for each pull request
// for a cause of its own, and again only after a recovery.
func TestTheCauseOfFailedReadsIsLoggedOnce(t *testing.T) {
	t.Parallel()
	log := &passLog{}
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
		options.PullRequests, options.PullRequestHourlyBudget, options.Logf = observer, 400, log.logf
	})
	pass := func(times int) []string {
		for range times {
			refreshAndSettle(t, snapshotter)
			clock.advance(time.Hour)
		}
		return log.take()
	}
	if got := pass(3); len(got) != 1 || !strings.Contains(got[0], "gh) was not found") || !strings.Contains(got[0], "install it") || strings.Contains(got[0], "restart") {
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
