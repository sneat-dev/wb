package orchestrate

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/githubobserver"
)

const (
	withdrawTestDisableMutation = "query=mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){pullRequest{autoMergeRequest{enabledAt}}}}"
	withdrawTestOpenArmed       = `{"number":7,"node_id":"node-7","state":"open","merged":false,"auto_merge":{"enabled_by":{"login":"op"},"commit_message":"Pull request: acme/app#7\nReview: r\n"}}`
	withdrawTestOpenOff         = `{"number":7,"node_id":"node-7","state":"open","merged":false,"auto_merge":null}`
	withdrawTestMerged          = `{"number":7,"node_id":"node-7","state":"closed","merged":true,"auto_merge":null}`
)

// withdrawTestGitHub fakes the two GitHub surfaces a withdrawal touches: the
// pull request read (a scripted sequence, the last entry repeating) and the
// disable mutation. It records the mutations it was asked to perform.
type withdrawTestGitHub struct {
	reads      []string
	readErrs   []error
	disable    githubobserver.CommandResponse
	mutations  [][]string
	readsTaken int
}

func (fake *withdrawTestGitHub) context(t *testing.T) context.Context {
	t.Helper()
	return autoMergeContractContext(t, githubobserver.Reader{
		Get: func(_ context.Context, r githubobserver.GetRequest) (githubobserver.Response, error) {
			if r.Endpoint != "repos/acme/app/pulls/7" {
				t.Fatalf("unexpected read %q", r.Endpoint)
			}
			call := fake.readsTaken
			fake.readsTaken++
			index := min(call, len(fake.reads)-1)
			var err error
			if call < len(fake.readErrs) {
				err = fake.readErrs[call]
			}
			return githubobserver.Response{Body: []byte(fake.reads[index])}, err
		},
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			fake.mutations = append(fake.mutations, args)
			return fake.disable
		},
	})
}

func TestDisablePullRequestAutoMergeSendsTheMutationAndReportsFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		readErr  error
		response githubobserver.CommandResponse
		want     string
		wantCall bool
	}{
		{name: "disabled", wantCall: true},
		{name: "identity unreadable", readErr: errors.New("read denied"), want: "read pull request node id: read denied"},
		{name: "mutation refused", wantCall: true, response: githubobserver.CommandResponse{ExitCode: 1, Stderr: []byte("HTTP 403")}, want: "disable auto-merge: HTTP 403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &withdrawTestGitHub{reads: []string{`{"node_id":"node-7"}`}, readErrs: []error{tc.readErr}, disable: tc.response}
			got := disablePullRequestAutoMerge(fake.context(t), "acme/app", "7")
			if got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
			if !tc.wantCall {
				if len(fake.mutations) != 0 {
					t.Fatalf("mutated without a node id: %q", fake.mutations)
				}
				return
			}
			want := [][]string{{"api", "graphql", "-f", withdrawTestDisableMutation, "-f", "id=node-7"}}
			if !reflect.DeepEqual(fake.mutations, want) {
				t.Fatalf("mutations = %q, want %q", fake.mutations, want)
			}
		})
	}
}

func TestAutoMergeArmedByWBRecognisesOnlyWBsOwnMessageForThisPullRequest(t *testing.T) {
	t.Parallel()
	request := func(message string) *githubchecks.PullRequestAutoMerge {
		return &githubchecks.PullRequestAutoMerge{CommitMessage: message}
	}
	for _, tc := range []struct {
		name    string
		request *githubchecks.PullRequestAutoMerge
		want    bool
	}{
		{name: "off", request: nil},
		{name: "wb message", request: request("Summary.\n\nPull request: acme/app#7\nReview: https://example.test/r\n"), want: true},
		{name: "wb message with CRLF and other case", request: request("Pull request: Acme/App#7\r\nReview: r"), want: true},
		{name: "wb message for another pull request", request: request("Pull request: acme/app#70\nReview: r\n")},
		{name: "default GitHub message", request: request("* change main.go\n* fix")},
		{name: "pull request line without review line", request: request("Pull request: acme/app#7\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := autoMergeArmedByWB(tc.request, "acme/app", 7); got != tc.want {
				t.Fatalf("autoMergeArmedByWB = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAutoMergeEnablerNamesTheAccountOrSaysItIsUnknown(t *testing.T) {
	t.Parallel()
	request := &githubchecks.PullRequestAutoMerge{}
	if got := autoMergeEnabler(request); got != "an unknown account" {
		t.Fatalf("enabler = %q", got)
	}
	request.EnabledBy.Login = "octo"
	if got := autoMergeEnabler(request); got != "octo" {
		t.Fatalf("enabler = %q", got)
	}
}

func TestWithdrawAutoMergeTurnsItOffOrSaysLoudlyThatItIsStillOn(t *testing.T) {
	t.Parallel()
	failed := githubobserver.CommandResponse{ExitCode: 1, Stderr: []byte("HTTP 403")}
	for _, tc := range []struct {
		name          string
		reads         []string
		readErrs      []error
		disable       githubobserver.CommandResponse
		wantNote      string
		wantWithdrawn bool
		wantMutation  bool
	}{
		{name: "already merged: nothing to withdraw", reads: []string{withdrawTestMerged}},
		{name: "turned off", reads: []string{withdrawTestOpenArmed}, wantMutation: true, wantWithdrawn: true,
			wantNote: "auto-merge, which this landing armed, has been turned off"},
		{name: "read fails first, still turned off", reads: []string{withdrawTestOpenArmed}, readErrs: []error{errors.New("HTTP 500")}, wantMutation: true, wantWithdrawn: true,
			wantNote: "has been turned off"},
		{name: "disable fails but GitHub merged meanwhile", reads: []string{withdrawTestOpenArmed, withdrawTestOpenArmed, withdrawTestMerged}, disable: failed, wantMutation: true},
		{name: "disable fails but auto-merge is off", reads: []string{withdrawTestOpenArmed, withdrawTestOpenArmed, withdrawTestOpenOff}, disable: failed, wantMutation: true, wantWithdrawn: true,
			wantNote: "auto-merge is off"},
		{name: "disable fails and auto-merge is still on", reads: []string{withdrawTestOpenArmed}, disable: failed, wantMutation: true,
			wantNote: "WARNING: AUTO-MERGE IS STILL ON for acme/app#7 and WB could not turn it off (disable auto-merge: HTTP 403); GitHub will merge the next head that passes the required checks, reviewed or not. Turn it off now: gh pr merge 7 --repo acme/app --disable-auto"},
		{name: "disable fails and the state cannot be read", reads: []string{withdrawTestOpenArmed, withdrawTestOpenArmed, withdrawTestOpenArmed}, readErrs: []error{nil, nil, errors.New("HTTP 502")}, disable: failed, wantMutation: true,
			wantNote: "WARNING: AUTO-MERGE IS STILL ON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &withdrawTestGitHub{reads: tc.reads, readErrs: tc.readErrs, disable: tc.disable}
			note, withdrawn := withdrawAutoMerge(fake.context(t), "acme/app", "7", nil)
			if withdrawn != tc.wantWithdrawn {
				t.Fatalf("withdrawn = %v, want %v (note %q)", withdrawn, tc.wantWithdrawn, note)
			}
			if tc.wantNote == "" && note != "" || !strings.Contains(note, tc.wantNote) {
				t.Fatalf("note = %q, want it to contain %q", note, tc.wantNote)
			}
			if got := len(fake.mutations) > 0; got != tc.wantMutation {
				t.Fatalf("mutated = %v, want %v", got, tc.wantMutation)
			}
		})
	}
}

func TestWithdrawUnlandedAutoMergeKeepsItOnlyForALandingOrPendingChecks(t *testing.T) {
	t.Parallel()
	refused := PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Outcome: LandRefused, RefusalCode: LandRefusalUpdateConflict, Reason: "conflict.", Evidence: map[string]string{}}
	for _, tc := range []struct {
		name        string
		result      PullRequestLandResult
		err         error
		number      string
		reads       []string
		wantArmed   bool
		wantReason  string
		wantErr     string
		wantMutated bool
	}{
		{name: "not armed by this landing", result: PullRequestLandResult{PullRequest: 7, Outcome: LandRefused, Evidence: map[string]string{}}},
		{name: "landed", wantArmed: true, result: PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Outcome: LandSuccess, Evidence: map[string]string{}}},
		{name: "landed with an incomplete tail", wantArmed: true, result: PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Outcome: LandLandedIncomplete, Evidence: map[string]string{}}},
		{name: "merged by GitHub", wantArmed: true, err: errors.New("finalize failed"), wantErr: "finalize failed",
			result: PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Evidence: map[string]string{"merged_by": "github auto-merge"}}},
		{name: "merge written", wantArmed: true, err: errors.New("verify failed"), wantErr: "verify failed",
			result: PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, MergeSHA: "abc", Evidence: map[string]string{}}},
		{name: "checks still pending", wantArmed: true,
			result: PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Outcome: LandFindings, RefusalCode: LandRefusalChecksPending, Evidence: map[string]string{}}},
		{name: "refused", result: refused, reads: []string{withdrawTestOpenArmed}, wantMutated: true,
			wantReason: "conflict; auto-merge, which this landing armed, has been turned off"},
		{name: "checks failed", reads: []string{withdrawTestOpenArmed}, wantMutated: true, wantReason: "red; auto-merge",
			result: PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Outcome: LandFindings, RefusalCode: LandRefusalChecksFailed, Reason: "red", Evidence: map[string]string{}}},
		{name: "error before the pull request was identified", number: "7", reads: []string{withdrawTestOpenArmed}, wantMutated: true,
			err: errors.New("HTTP 403"), wantErr: "HTTP 403; auto-merge, which this landing armed, has been turned off",
			result: PullRequestLandResult{AutoMergeArmed: true, Evidence: map[string]string{}}},
		{name: "unparseable pull request", number: "not-a-number", wantArmed: true, err: errors.New("boom"), wantErr: "boom",
			result: PullRequestLandResult{AutoMergeArmed: true, Evidence: map[string]string{}}},
		{name: "merged by the time it is withdrawn", reads: []string{withdrawTestMerged}, wantArmed: true, wantReason: "conflict.",
			result: PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Outcome: LandRefused, Reason: "conflict.", Evidence: map[string]string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := tc.reads
			if len(reads) == 0 {
				reads = []string{withdrawTestOpenArmed}
			}
			fake := &withdrawTestGitHub{reads: reads}
			result := tc.result
			result.Evidence = map[string]string{}
			for key, value := range tc.result.Evidence {
				result.Evidence[key] = value
			}
			got, err := withdrawUnlandedAutoMerge(fake.context(t), PullRequestLandOptions{Repository: "acme/app", PullRequest: tc.number}, result, tc.err)
			if got.AutoMergeArmed != tc.wantArmed {
				t.Fatalf("AutoMergeArmed = %v, want %v", got.AutoMergeArmed, tc.wantArmed)
			}
			if !strings.HasPrefix(got.Reason, tc.wantReason) {
				t.Fatalf("reason = %q, want prefix %q", got.Reason, tc.wantReason)
			}
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.HasPrefix(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want prefix %q", err, tc.wantErr)
			}
			if tc.err != nil && err != nil && !errors.Is(err, tc.err) {
				t.Fatalf("err %v does not wrap %v", err, tc.err)
			}
			if got := len(fake.mutations) > 0; got != tc.wantMutated {
				t.Fatalf("mutated = %v, want %v", got, tc.wantMutated)
			}
			if tc.wantMutated && !strings.HasPrefix(got.Evidence["auto_merge"], "withdrawn: ") {
				t.Fatalf("evidence = %q", got.Evidence["auto_merge"])
			}
		})
	}
}

func TestWithdrawUnlandedAutoMergeRecordsAFailedWithdrawalInEvidence(t *testing.T) {
	t.Parallel()
	fake := &withdrawTestGitHub{reads: []string{withdrawTestOpenArmed}, disable: githubobserver.CommandResponse{ExitCode: 1, Stderr: []byte("HTTP 403")}}
	result := PullRequestLandResult{PullRequest: 7, AutoMergeArmed: true, Outcome: LandRefused, Reason: "conflict", Evidence: map[string]string{}}
	got, err := withdrawUnlandedAutoMerge(fake.context(t), PullRequestLandOptions{Repository: "acme/app"}, result, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AutoMergeArmed {
		t.Fatal("AutoMergeArmed = false although auto-merge is still on")
	}
	for _, text := range []string{got.Reason, got.Evidence["auto_merge"]} {
		if !strings.Contains(text, "WARNING: AUTO-MERGE IS STILL ON for acme/app#7") || !strings.Contains(text, "gh pr merge 7 --repo acme/app --disable-auto") {
			t.Fatalf("the failure is not said loudly with the command to run: %q", text)
		}
	}
}

func TestArmAutoMergeBeforeWaitLeavesAnAutoMergeThatIsAlreadyOnAlone(t *testing.T) {
	t.Parallel()
	view := githubchecks.PullRequestView{AutoMerge: &githubchecks.PullRequestAutoMerge{}}
	for _, tc := range []struct {
		name     string
		evidence map[string]string
		want     string
	}{
		{name: "nothing recorded yet", evidence: map[string]string{}, want: "already on before this invocation; left as it is"},
		{name: "caller already said whose it is", evidence: map[string]string{"auto_merge": "already armed by an earlier wb pr land of this pull request"}, want: "already armed by an earlier wb pr land of this pull request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// No reader is installed: arming, or reading anything, would panic
			// out of the contract context below.
			ctx := autoMergeContractContext(t, githubobserver.Reader{})
			armed, refusal := armAutoMergeBeforeWait(ctx, PullRequestLandOptions{Repository: "acme/app"}, view, "7", "s", "b", tc.evidence)
			if armed || refusal != nil {
				t.Fatalf("armed = %v refusal = %+v", armed, refusal)
			}
			if tc.evidence["auto_merge"] != tc.want {
				t.Fatalf("evidence = %q, want %q", tc.evidence["auto_merge"], tc.want)
			}
		})
	}
}

// TestAwaitLandablePullRequestRefusesUnarmedWhenTheArmCheckRefuses proves the
// engine asks the caller's beforeArm check about the exact head it is about
// to arm on, and that a refusal there ends the landing with nothing armed.
func TestAwaitLandablePullRequestRefusesUnarmedWhenTheArmCheckRefuses(t *testing.T) {
	t.Parallel()
	ctx := autoMergeContractContext(t, githubobserver.Reader{
		// The candidate is up to date with its target.
		Get: func(_ context.Context, r githubobserver.GetRequest) (githubobserver.Response, error) {
			switch r.Endpoint {
			case "repos/acme/app/git/ref/heads/main":
				return githubobserver.Response{Body: []byte(`{"object":{"sha":"target-sha"}}`)}, nil
			case "repos/acme/app/compare/target-sha...adopted-head":
				return githubobserver.Response{Body: []byte(`{"status":"ahead","base_commit":{"sha":"target-sha"},"merge_base_commit":{"sha":"target-sha"}}`)}, nil
			}
			t.Fatalf("unexpected read %q", r.Endpoint)
			return githubobserver.Response{}, nil
		},
	})
	var view githubchecks.PullRequestView
	view.Head.SHA = "adopted-head"
	view.Base.Ref = "main"
	var checked string
	options := PullRequestLandOptions{
		Repository: "acme/app", NoUpdateBranch: true, Slice: time.Minute, CheckPollInterval: time.Millisecond,
		beforeArm: func(armView githubchecks.PullRequestView) (*landRefusal, string) {
			checked = armView.Head.SHA
			return &landRefusal{code: LandRefusalReviewStale, reason: "stale"}, ""
		},
	}
	_, _, armed, merged, refusal, err := awaitLandablePullRequest(ctx, options, view, "7", "s", "b", map[string]string{})
	if err != nil || armed || merged {
		t.Fatalf("err = %v armed = %v merged = %v", err, armed, merged)
	}
	if refusal == nil || refusal.code != LandRefusalReviewStale {
		t.Fatalf("refusal = %+v, want review-stale", refusal)
	}
	if checked != "adopted-head" {
		t.Fatalf("beforeArm saw head %q, want the head being armed", checked)
	}
}

// TestWithdrawAutoMergeStillReachesGitHubWhenTheLandingWasCancelled covers a
// landing that ends because its context was cancelled or timed out: that is
// exactly when auto-merge must not be left on.
func TestWithdrawAutoMergeStillReachesGitHubWhenTheLandingWasCancelled(t *testing.T) {
	t.Parallel()
	fake := &withdrawTestGitHub{reads: []string{withdrawTestOpenArmed}}
	cancelled, cancel := context.WithCancel(fake.context(t))
	cancel()
	var observedErr error
	reader := githubobserver.Reader{
		Get: func(ctx context.Context, r githubobserver.GetRequest) (githubobserver.Response, error) {
			observedErr = errors.Join(observedErr, ctx.Err())
			return githubobserver.Response{Body: []byte(withdrawTestOpenArmed)}, nil
		},
		Execute: func(ctx context.Context, _ string, args ...string) githubobserver.CommandResponse {
			observedErr = errors.Join(observedErr, ctx.Err())
			fake.mutations = append(fake.mutations, args)
			return githubobserver.CommandResponse{}
		},
	}
	cancelled = githubobserver.WithReader(cancelled, reader)
	note, withdrawn := withdrawAutoMerge(cancelled, "acme/app", "7", nil)
	if !withdrawn || !strings.Contains(note, "has been turned off") {
		t.Fatalf("withdrawn = %v note = %q", withdrawn, note)
	}
	if observedErr != nil {
		t.Fatalf("the withdrawal ran on the cancelled context: %v", observedErr)
	}
	if len(fake.mutations) != 1 {
		t.Fatalf("mutations = %q, want one disable", fake.mutations)
	}
}

func TestWithdrawAutoMergeLeavesARequestSomeoneElseReplacedItWith(t *testing.T) {
	t.Parallel()
	replaced := `{"number":7,"node_id":"node-7","state":"open","merged":false,"auto_merge":{"enabled_by":{"login":"maintainer"},"commit_message":"their own"}}`
	fake := &withdrawTestGitHub{reads: []string{replaced}}
	note, withdrawn := withdrawAutoMerge(fake.context(t), "acme/app", "7", func(request *githubchecks.PullRequestAutoMerge) bool {
		return autoMergeArmedByWB(request, "acme/app", 7)
	})
	if withdrawn || len(fake.mutations) != 0 {
		t.Fatalf("withdrawn = %v mutations = %q: a replacement request was turned off", withdrawn, fake.mutations)
	}
	if note != "auto-merge was re-enabled by maintainer after this landing armed it, and is left as it is" {
		t.Fatalf("note = %q", note)
	}
}

func TestAutoMergeEnabledByViewerNeedsTheSameAccount(t *testing.T) {
	t.Parallel()
	request := &githubchecks.PullRequestAutoMerge{}
	request.EnabledBy.Login = "Operator"
	for _, tc := range []struct {
		name     string
		response githubobserver.CommandResponse
		want     bool
	}{
		{name: "same account", response: githubobserver.CommandResponse{Stdout: []byte(`{"login":"operator"}`)}, want: true},
		{name: "another account", response: githubobserver.CommandResponse{Stdout: []byte(`{"login":"maintainer"}`)}},
		{name: "viewer unreadable", response: githubobserver.CommandResponse{ExitCode: 1, Stderr: []byte("HTTP 401")}},
		{name: "viewer undecodable", response: githubobserver.CommandResponse{Stdout: []byte(`{`)}},
		{name: "viewer without login", response: githubobserver.CommandResponse{Stdout: []byte(`{"login":" "}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := autoMergeContractContext(t, githubobserver.Reader{
				Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
					if !reflect.DeepEqual(args, []string{"api", "user"}) {
						t.Fatalf("args = %q", args)
					}
					return tc.response
				},
			})
			if got := autoMergeEnabledByViewer(ctx, request); got != tc.want {
				t.Fatalf("autoMergeEnabledByViewer = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestArmAutoMergeBeforeWaitLeavesItOffWhenTheReviewIsNotProven: a review
// that cannot be proven to cover the head never hands GitHub the merge.
func TestArmAutoMergeBeforeWaitLeavesItOffWhenTheReviewIsNotProven(t *testing.T) {
	t.Parallel()
	var executed [][]string
	ctx := autoMergeContractContext(t, githubobserver.Reader{
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			executed = append(executed, args)
			return githubobserver.CommandResponse{}
		},
	})
	var view githubchecks.PullRequestView
	view.Head.SHA = "0123456789abcdef"
	evidence := map[string]string{}
	options := PullRequestLandOptions{
		Repository: "acme/app",
		beforeArm: func(githubchecks.PullRequestView) (*landRefusal, string) {
			return nil, "the review is not proven to cover head 0123456789ab"
		},
	}
	armed, refusal := armAutoMergeBeforeWait(ctx, options, view, "7", "s", "b", evidence)
	if armed || refusal != nil || len(executed) != 0 {
		t.Fatalf("armed = %v refusal = %+v executed = %q", armed, refusal, executed)
	}
	if evidence["auto_merge"] != "not armed: the review is not proven to cover head 0123456789ab" {
		t.Fatalf("evidence = %q", evidence["auto_merge"])
	}
}

func TestAutoMergeReplacedByAnotherNeedsPositiveEvidence(t *testing.T) {
	t.Parallel()
	ours := func(request *githubchecks.PullRequestAutoMerge) bool { return request.CommitTitle == "ours" }
	viewer := func(login string, exit int) githubobserver.CommandResponse {
		return githubobserver.CommandResponse{ExitCode: exit, Stdout: []byte(`{"login":"` + login + `"}`)}
	}
	for _, tc := range []struct {
		name    string
		title   string
		message string
		enabler string
		viewer  githubobserver.CommandResponse
		want    bool
	}{
		{name: "another commit title", title: "theirs", want: true},
		{name: "our title, same account", title: "ours", enabler: "operator", viewer: viewer("operator", 0)},
		{name: "our title, another account", title: "ours", enabler: "maintainer", viewer: viewer("operator", 0), want: true},
		{name: "no message, no enabler", message: " "},
		{name: "no message, account unreadable", enabler: "maintainer", viewer: viewer("", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := autoMergeContractContext(t, githubobserver.Reader{
				Execute: func(context.Context, string, ...string) githubobserver.CommandResponse { return tc.viewer },
			})
			request := &githubchecks.PullRequestAutoMerge{CommitTitle: tc.title, CommitMessage: tc.message}
			request.EnabledBy.Login = tc.enabler
			if got := autoMergeReplacedByAnother(ctx, request, ours); got != tc.want {
				t.Fatalf("autoMergeReplacedByAnother = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestArmAutoMergeBeforeWaitOwnsOnlyAnAppliedRequestThatIsItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		afterRead string
		wantArmed bool
	}{
		{name: "applied with our title", afterRead: `{"number":7,"node_id":"node-7","state":"open","auto_merge":{"commit_title":"s"}}`, wantArmed: true},
		{name: "someone else's request", afterRead: `{"number":7,"node_id":"node-7","state":"open","auto_merge":{"commit_title":"theirs"}}`},
		{name: "nothing applied", afterRead: `{"number":7,"node_id":"node-7","state":"open","auto_merge":null}`},
		{name: "re-read fails too", wantArmed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := autoMergeContractContext(t, githubobserver.Reader{
				Get: func(_ context.Context, r githubobserver.GetRequest) (githubobserver.Response, error) {
					if tc.afterRead == "" {
						return githubobserver.Response{}, errors.New("HTTP 502")
					}
					return githubobserver.Response{Body: []byte(tc.afterRead)}, nil
				},
				Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
					if strings.Contains(strings.Join(args, " "), "enablePullRequestAutoMerge") {
						return githubobserver.CommandResponse{ExitCode: 1, Stderr: []byte("gh: Bad Gateway (HTTP 502)")}
					}
					return githubobserver.CommandResponse{}
				},
			})
			var view githubchecks.PullRequestView
			view.Head.SHA = "0123456789abcdef"
			evidence := map[string]string{}
			options := PullRequestLandOptions{Repository: "acme/app", AllowUnfenced: true}
			armed, refusal := armAutoMergeBeforeWait(ctx, options, view, "7", "s", "b", evidence)
			if refusal != nil || armed != tc.wantArmed {
				t.Fatalf("armed = %v refusal = %+v evidence = %v", armed, refusal, evidence)
			}
		})
	}
}

func TestBindReviewToTheHeadGitHubMergedNeverClaimsAnUnreadMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		body string
		err  error
		want string
	}{
		{name: "read fails", body: `{}`, err: errors.New("HTTP 500"), want: "could not be re-read: "},
		{name: "not merged", body: `{"number":7,"state":"open","merged":false}`, want: "could not be re-read, so"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := autoMergeContractContext(t, githubobserver.Reader{
				Get: func(context.Context, githubobserver.GetRequest) (githubobserver.Response, error) {
					return githubobserver.Response{Body: []byte(tc.body)}, tc.err
				},
			})
			result := PullRequestLandResult{Evidence: map[string]string{}}
			bindReviewToTheHeadGitHubMerged(ctx, PullRequestLandOptions{Repository: "acme/app"}, "0123456789abcdef", "7", &result)
			if result.ReviewBound == nil || *result.ReviewBound || !strings.Contains(result.Evidence["review"], tc.want) {
				t.Fatalf("review_bound = %v evidence = %q", result.ReviewBound, result.Evidence["review"])
			}
		})
	}
}

// TestAwaitLandablePullRequestDoesNotArmWhileFreshnessIsUnknown: a transient
// failure to read whether the candidate is behind its target is not a passed
// precondition, so nothing is armed on that round.
func TestAwaitLandablePullRequestDoesNotArmWhileFreshnessIsUnknown(t *testing.T) {
	t.Parallel()
	ctx := autoMergeContractContext(t, githubobserver.Reader{
		Get: func(context.Context, githubobserver.GetRequest) (githubobserver.Response, error) {
			return githubobserver.Response{}, githubobserver.ErrTransientRetriesExhausted
		},
	})
	var view githubchecks.PullRequestView
	view.Head.SHA = "0123456789abcdef"
	view.Base.Ref = "main"
	asked := 0
	options := PullRequestLandOptions{
		Repository: "acme/app", Slice: 30 * time.Millisecond, CheckPollInterval: time.Millisecond,
		beforeArm: func(githubchecks.PullRequestView) (*landRefusal, string) {
			asked++
			return nil, ""
		},
	}
	_, waited, armed, merged, refusal, err := awaitLandablePullRequest(ctx, options, view, "7", "s", "b", map[string]string{})
	if armed || merged || refusal != nil || asked != 0 {
		t.Fatalf("armed = %v merged = %v refusal = %+v beforeArm asked %d times; err = %v waited = %+v", armed, merged, refusal, asked, err, waited)
	}
}

func TestAutoMergeTitledRecognisesOnlyTheTitleThisLandingSent(t *testing.T) {
	t.Parallel()
	ours := autoMergeTitled("feat: the change (#7)")
	if !ours(&githubchecks.PullRequestAutoMerge{CommitTitle: "feat: the change (#7)"}) {
		t.Fatal("the title this landing sent was not recognised")
	}
	if ours(&githubchecks.PullRequestAutoMerge{CommitTitle: "someone else's"}) {
		t.Fatal("another title was taken for this landing's")
	}
}

func TestMechanicalArmCheckArmsOnlyTheClassifiedHead(t *testing.T) {
	t.Parallel()
	check := mechanicalArmCheck("0123456789abcdef")
	var view githubchecks.PullRequestView
	view.Head.SHA = "0123456789abcdef"
	if refusal, skip := check(view); refusal != nil || skip != "" {
		t.Fatalf("the classified head: refusal = %+v skip = %q", refusal, skip)
	}
	view.Head.SHA = "fedcba9876543210"
	if refusal, skip := check(view); refusal != nil || skip != "head fedcba987654 is not the head classified as mechanical (0123456789ab)" {
		t.Fatalf("another head: refusal = %+v skip = %q", refusal, skip)
	}
}

// TestAwaitLandablePullRequestWithoutUpdatesDoesNotArmABehindCandidate:
// --no-update-branch skips the update, not the freshness precondition.
func TestAwaitLandablePullRequestWithoutUpdatesDoesNotArmABehindCandidate(t *testing.T) {
	t.Parallel()
	ctx := autoMergeContractContext(t, githubobserver.Reader{
		Get: func(context.Context, githubobserver.GetRequest) (githubobserver.Response, error) {
			return githubobserver.Response{}, githubobserver.ErrTransientRetriesExhausted
		},
	})
	var view githubchecks.PullRequestView
	view.Head.SHA = "0123456789abcdef"
	view.Base.Ref = "main"
	asked := 0
	options := PullRequestLandOptions{
		Repository: "acme/app", NoUpdateBranch: true, Slice: 30 * time.Millisecond, CheckPollInterval: time.Millisecond,
		beforeArm: func(githubchecks.PullRequestView) (*landRefusal, string) {
			asked++
			return nil, ""
		},
	}
	_, _, armed, merged, refusal, err := awaitLandablePullRequest(ctx, options, view, "7", "s", "b", map[string]string{})
	if armed || merged || refusal != nil || asked != 0 {
		t.Fatalf("armed = %v merged = %v refusal = %+v beforeArm asked %d times; err = %v", armed, merged, refusal, asked, err)
	}
}
