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
	autoMergeTestDisableMutation = "query=mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){pullRequest{autoMergeRequest{enabledAt}}}}"
	autoMergeTestOpenArmed       = `{"number":7,"node_id":"node-7","state":"open","merged":false,"auto_merge":{"enabled_by":{"login":"op"},"commit_message":"Pull request: acme/app#7\nReview: r\n"}}`
)

// autoMergeTestGitHub fakes the two GitHub surfaces turning auto-merge off touches: the
// pull request read (a scripted sequence, the last entry repeating) and the
// disable mutation. It records the mutations it was asked to perform.
type autoMergeTestGitHub struct {
	reads      []string
	readErrs   []error
	disable    githubobserver.CommandResponse
	mutations  [][]string
	readsTaken int
}

func (fake *autoMergeTestGitHub) context(t *testing.T) context.Context {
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
			fake := &autoMergeTestGitHub{reads: []string{`{"node_id":"node-7"}`}, readErrs: []error{tc.readErr}, disable: tc.response}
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
			want := [][]string{{"api", "graphql", "-f", autoMergeTestDisableMutation, "-f", "id=node-7"}}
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

func TestRetireEarlierAutoMergeTurnsOffOnlyWBsOwnAndRefusesWhenItCannot(t *testing.T) {
	t.Parallel()
	wbRequest := func() *githubchecks.PullRequestAutoMerge {
		request := &githubchecks.PullRequestAutoMerge{CommitMessage: "Pull request: acme/app#7\nReview: r\n"}
		request.EnabledBy.Login = "operator"
		return request
	}
	theirs := &githubchecks.PullRequestAutoMerge{CommitMessage: "their own"}
	theirs.EnabledBy.Login = "maintainer"
	for _, tc := range []struct {
		name        string
		request     *githubchecks.PullRequestAutoMerge
		disable     githubobserver.CommandResponse
		viewer      *githubobserver.CommandResponse
		wantNote    string
		wantStillOn bool
		wantRefusal bool
		wantDisable bool
	}{
		{name: "off", wantNote: ""},
		{name: "someone else's", request: theirs, wantNote: "on, enabled by maintainer; wb pr land does not rely on it and leaves it as it is", wantStillOn: true},
		{name: "WB's, turned off", request: wbRequest(), wantNote: "turned off: wb armed it earlier, and wb pr land now waits and merges the reviewed head itself", wantDisable: true},
		{name: "WB's message, another account", request: wbRequest(), viewer: &githubobserver.CommandResponse{Stdout: []byte(`{"login":"someone-else"}`)}, wantNote: "on, enabled by operator; wb pr land does not rely on it and leaves it as it is", wantStillOn: true},
		{name: "WB's message, account unknown", request: wbRequest(), viewer: &githubobserver.CommandResponse{ExitCode: 1, Stderr: []byte("HTTP 502")}, wantNote: "possibly armed by wb earlier: it carries WB's commit message, but the account WB acts as could not be read to tell whether WB enabled it", wantStillOn: true, wantRefusal: true},
		{name: "WB's message, account unreadable", request: wbRequest(), viewer: &githubobserver.CommandResponse{Stdout: []byte(`not json`)}, wantNote: "possibly armed by wb earlier: it carries WB's commit message, but the account WB acts as could not be read to tell whether WB enabled it", wantStillOn: true, wantRefusal: true},
		{name: "WB's message, account blank", request: wbRequest(), viewer: &githubobserver.CommandResponse{Stdout: []byte(`{"login":" "}`)}, wantNote: "possibly armed by wb earlier: it carries WB's commit message, but the account WB acts as could not be read to tell whether WB enabled it", wantStillOn: true, wantRefusal: true},
		{name: "WB's, cannot be turned off", request: wbRequest(), disable: githubobserver.CommandResponse{ExitCode: 1, Stderr: []byte("HTTP 403")}, wantNote: "wb armed it earlier and it could not be turned off: disable auto-merge: HTTP 403", wantStillOn: true, wantRefusal: true, wantDisable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var disabled bool
			ctx := autoMergeContractContext(t, githubobserver.Reader{
				Get: func(context.Context, githubobserver.GetRequest) (githubobserver.Response, error) {
					return githubobserver.Response{Body: []byte(autoMergeTestOpenArmed)}, nil
				},
				Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
					if reflect.DeepEqual(args, []string{"api", "user"}) {
						if tc.viewer != nil {
							return *tc.viewer
						}
						return githubobserver.CommandResponse{Stdout: []byte(`{"login":"operator"}`)}
					}
					disabled = true
					return tc.disable
				},
			})
			view := githubchecks.PullRequestView{Number: 7, AutoMerge: tc.request}
			note, stillOn, refusal := retireEarlierAutoMerge(ctx, "acme/app", "7", view)
			if note != tc.wantNote || stillOn != tc.wantStillOn || (refusal != nil) != tc.wantRefusal || disabled != tc.wantDisable {
				t.Fatalf("note = %q stillOn = %v refusal = %+v disabled = %v", note, stillOn, refusal, disabled)
			}
			if refusal != nil && (refusal.code != LandRefusalAutoMergeStillOn || refusal.command != "gh api graphql -f query='mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){clientMutationId}}' -f id=\"$(gh api repos/acme/app/pulls/7 --jq .node_id)\"") {
				t.Fatalf("refusal = %+v", refusal)
			}
		})
	}
}

// The worktree-merge route still arms auto-merge through the shared engine;
// when arming fails the engine records why and carries on without it.
func TestAwaitLandablePullRequestRecordsAnAutoMergeItCouldNotArm(t *testing.T) {
	t.Parallel()
	ctx := githubobserver.WithReader(context.Background(), githubobserver.Reader{
		Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
			t.Fatalf("arming without a node id sent %q", args)
			return githubobserver.CommandResponse{}
		},
		Get: func(_ context.Context, request githubobserver.GetRequest) (githubobserver.Response, error) {
			if request.Endpoint != "repos/acme/app/pulls/7" {
				t.Fatalf("unexpected read %q", request.Endpoint)
			}
			return githubobserver.Response{}, errors.New("HTTP 502")
		},
	})
	now := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	// --allow-unfenced arms without reading target policy; a slice no longer
	// than one poll observes nothing, so the only provider call is arming's.
	options := PullRequestLandOptions{Repository: "acme/app", AllowUnfenced: true, NoUpdateBranch: true, Slice: githubchecks.DefaultCheckPollInterval, Now: func() time.Time { return now }}
	var view githubchecks.PullRequestView
	view.Base.Ref = "main"
	view.Head.SHA = "pinned-head"
	evidence := map[string]string{}
	_, _, armed, merged, refusal, err := awaitLandablePullRequest(ctx, options, view, "7", "subject", "body", evidence)
	if err != nil || refusal != nil || armed || merged {
		t.Fatalf("armed=%v merged=%v refusal=%+v err=%v", armed, merged, refusal, err)
	}
	if !strings.HasPrefix(evidence["auto_merge"], "not armed: read pull request node id:") {
		t.Fatalf("evidence.auto_merge = %q", evidence["auto_merge"])
	}
}
