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
			note, withdrawn := withdrawAutoMerge(fake.context(t), "acme/app", "7")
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
	ctx := autoMergeContractContext(t, githubobserver.Reader{})
	var view githubchecks.PullRequestView
	view.Head.SHA = "adopted-head"
	var checked string
	options := PullRequestLandOptions{
		Repository: "acme/app", NoUpdateBranch: true, Slice: time.Minute, CheckPollInterval: time.Millisecond,
		beforeArm: func(armView githubchecks.PullRequestView) *landRefusal {
			checked = armView.Head.SHA
			return &landRefusal{code: LandRefusalReviewStale, reason: "stale"}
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
	note, withdrawn := withdrawAutoMerge(cancelled, "acme/app", "7")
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
