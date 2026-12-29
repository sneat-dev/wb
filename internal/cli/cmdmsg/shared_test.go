package cmdmsg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/messageboardclient"
)

type sharedRecording struct {
	request messageboardclient.Request
	result  messageboardclient.Result
	err     error
}

func (r *sharedRecording) Do(_ context.Context, request messageboardclient.Request) (messageboardclient.Result, error) {
	r.request = request
	return r.result, r.err
}

func TestSharedDecisionCommandsSelectOnlyNamedFixture(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		wire messageboardclient.Request
	}{
		{[]string{"ask", "keep?", "--to", "@owner", "--blocking", "--option", "Keep", "--option", "Remove",
			"--recommend", "Keep", "--about-worktree", "checkout-id", "--about-repo", "repo-id", "--about-task", "task-id",
			"--about-effort", "effort-id", "--idempotency-key", "q1"},
			messageboardclient.Request{Operation: "ask", Mutation: messageboardclient.Mutation{
				Key: "q1", Body: "keep?", Assignee: "owner", Recommended: "Keep", Blocking: true, Choices: []string{"Keep", "Remove"},
				Worktree: "checkout-id", Repo: "repo-id", Task: "task-id", Effort: "effort-id",
			}}},
		{[]string{"answer", "qid", "--message-file", "-", "--idempotency-key", "answer-key"},
			messageboardclient.Request{Operation: "answer", ID: "qid", Mutation: messageboardclient.Mutation{Body: "Keep\n", Key: "answer-key"}}},
		{[]string{"pending", "--page", "p1"}, messageboardclient.Request{Operation: "pending", Page: "p1"}},
		{[]string{"inbox", "--page", "p1"}, messageboardclient.Request{Operation: "inbox", Page: "p1"}},
		{[]string{"history", "--page", "p1"}, messageboardclient.Request{Operation: "history", Page: "p1"}},
		{[]string{"thread", "qid", "--page", "p1"}, messageboardclient.Request{Operation: "thread", ID: "qid", Page: "p1"}},
		{[]string{"reply", "qid", "why?", "--idempotency-key", "reply-key"}, messageboardclient.Request{Operation: "reply", ID: "qid", Mutation: messageboardclient.Mutation{Body: "why?", Key: "reply-key"}}},
		{[]string{"cancel", "qid", "--idempotency-key", "cancel-key"}, messageboardclient.Request{Operation: "cancel", ID: "qid", Mutation: messageboardclient.Mutation{Key: "cancel-key"}}},
		{[]string{"read", "qid", "--entry", "eid"}, messageboardclient.Request{Operation: "read", ID: "qid", Mutation: messageboardclient.Mutation{Entry: "eid"}}},
		{[]string{"ack", "qid", "--entry", "eid"}, messageboardclient.Request{Operation: "ack", ID: "qid", Mutation: messageboardclient.Mutation{Entry: "eid"}}},
		{[]string{"wait", "--id", "qid", "--until", "answered", "--timeout", "4s"},
			messageboardclient.Request{Operation: "wait", ID: "qid", Timeout: 4 * time.Second}},
		{[]string{"wait", "--id", "qid", "--until", "answered"}, messageboardclient.Request{Operation: "wait", ID: "qid", Timeout: 25 * time.Second}},
	} {
		t.Run(tc.wire.Operation, func(t *testing.T) {
			t.Parallel()
			record := &sharedRecording{result: messageboardclient.Result{Status: "answered", HTTPStatus: 200, Body: json.RawMessage(`{"id":"qid"}`)}}
			root := NewWithShared(func(context.Context, Request) (Result, error) {
				t.Fatal("shared request fell through into local")
				return Result{}, nil
			}, func(board string) (Execute, error) {
				if board != "fixture" {
					t.Fatalf("board=%q", board)
				}
				return Shared(record), nil
			})
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetIn(strings.NewReader("Keep\n"))
			root.SetArgs(append(append([]string{}, tc.args...), "--board", "fixture", "--format", "json"))
			if err := root.Execute(); err != nil || !reflect.DeepEqual(record.request, tc.wire) || !strings.Contains(out.String(), `"result":{"id":"qid"}`) {
				t.Fatalf("wire=%+v want=%+v output=%q err=%v", record.request, tc.wire, out.String(), err)
			}
		})
	}
}

func TestSharedDecisionCommandsRejectLocalAudienceAndMissingExplicitOptIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--board", "wrong", "pending"}, "selection"},
		{[]string{"--board", "fixture", "send", "--to-worktree", ".", "update"}, "unavailable"},
		{[]string{"--board", "fixture", "ask", "why?"}, "assignee"},
		{[]string{"--board", "fixture", "ask", "--to", "@peer", "--about-worktree", "/private/checkout", "why?"}, "opaque shared ID"},
		{[]string{"--board", "fixture", "thread", "qid", "--worktree", "."}, "local messaging"},
		{[]string{"--board", "fixture", "inbox", "--worktree", "."}, "local messaging"},
		{[]string{"--board", "fixture", "inbox", "--unread"}, "local activity filters"},
		{[]string{"--board", "fixture", "wait", "--timeout", "1s", "--cursor", "opaque-local-cursor"}, "local activity filters"},
		{[]string{"--board", "fixture", "wait", "--timeout", "1s"}, "requires --id"},
		{[]string{"--board", "fixture", "wait", "--timeout", "10m", "--id", "qid", "--until", "answered"}, "whole number"},
		{[]string{"--board", "fixture", "answer", "qid", "yes"}, "idempotency-key"},
	} {
		record := &sharedRecording{}
		root := NewWithShared(func(context.Context, Request) (Result, error) {
			t.Fatal("refused selection reached local store")
			return Result{}, nil
		}, func(board string) (Execute, error) {
			if board != "fixture" {
				return nil, errors.New("selection mismatch")
			}
			return Shared(record), nil
		})
		root.SetArgs(tc.args)
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) || record.request.Operation != "" {
			t.Fatalf("args=%q err=%v wire=%+v", tc.args, err, record.request)
		}
	}
}

func TestSharedDecisionWaitAndRetryExposeBoundedOutcome(t *testing.T) {
	t.Parallel()
	record := &sharedRecording{result: messageboardclient.Result{Status: "timeout", Body: json.RawMessage(`{"question":"qid"}`)}}
	result, err := Shared(record)(context.Background(), Request{Verb: "wait", ID: "qid", Until: "answered", Timeout: time.Second})
	if err == nil || !strings.Contains(result.Text, `"status": "timeout"`) {
		t.Fatalf("wait result=%+v err=%v", result, err)
	}
	for status, want := range map[string]string{"cancelled": "cancelled", "pending": "no answer"} {
		record.result = messageboardclient.Result{Status: status}
		if _, err := Shared(record)(context.Background(), Request{Verb: "wait", ID: "qid", Until: "answered", Timeout: time.Second}); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("wait status=%s error=%v", status, err)
		}
	}
	sentinel := errors.New("transport uncertain")
	record.result = messageboardclient.Result{Status: "unavailable", Key: "stable-key"}
	record.err = sentinel
	result, err = Shared(record)(context.Background(), Request{Verb: "answer", ID: "qid", Text: "Keep", Key: "stable-key"})
	if !errors.Is(err, sentinel) || !strings.Contains(result.Text, `"idempotency_key": "stable-key"`) {
		t.Fatalf("uncertain mutation did not return retry key: %+v, %v", result, err)
	}
	record.result = messageboardclient.Result{Status: "ok", Body: json.RawMessage(`invalid`)}
	record.err = nil
	if _, err := Shared(record)(context.Background(), Request{Verb: "history"}); err == nil {
		t.Fatal("malformed fixture response accepted")
	}
}
