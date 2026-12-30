package cmdmsg

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func TestCommandsBindLocalMessageRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want Request
	}{
		{[]string{"send", "  exact  ", "--to-session", "peer", "--about-worktree", ".", "--idempotency-key", "key"}, Request{Verb: "send", Worktree: ".", Recipient: "peer", Text: "  exact  ", Key: "key"}},
		{[]string{"send", "--to-worktree", ".", "--message-file", "-"}, Request{Verb: "send", Worktree: ".", Broadcast: true, Text: "via stdin\n"}},
		{[]string{"inbox", "--worktree", ".", "--unread", "--page", "next"}, Request{Verb: "inbox", Worktree: ".", Unread: true, UnreadSet: true, Page: "next"}},
		{[]string{"ack", "msg1", "--worktree", "."}, Request{Verb: "ack", Worktree: ".", ID: "msg1"}},
		{[]string{"read", "msg1", "--worktree", "."}, Request{Verb: "read", Worktree: ".", ID: "msg1"}},
		{[]string{"remove", "--worktree", ".", "--session", "peer"}, Request{Verb: "remove", Worktree: ".", Recipient: "peer"}},
		{[]string{"thread", "msg1", "--page", "next"}, Request{Verb: "thread", ID: "msg1", Page: "next"}},
		{[]string{"history", "--page", "next"}, Request{Verb: "history", Page: "next"}},
		{[]string{"search", "status", "--page", "next"}, Request{Verb: "search", Page: "next", Text: "status"}},
		{[]string{"reply", "msg1", "ready", "--idempotency-key", "key"}, Request{Verb: "reply", ID: "msg1", Text: "ready", Key: "key"}},
		{[]string{"wait", "--cursor", "resume", "--unread=false", "--timeout", "1m"}, Request{Verb: "wait", Cursor: "resume", UnreadSet: true, Timeout: time.Minute}},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			var got Request
			root := New(func(_ context.Context, req Request) (Result, error) {
				got = req
				return Result{Text: "rendered\n", JSON: map[string]string{"status": "ok"}}, nil
			})
			root.SetIn(strings.NewReader("via stdin\n"))
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetArgs(append(append([]string{}, tc.args...), "--board", "local", "--format", "json"))
			if err := root.Execute(); err != nil || got != tc.want || out.String() != "{\"status\":\"ok\"}\n" {
				t.Fatalf("request=%+v want=%+v output=%q err=%v", got, tc.want, out.String(), err)
			}
		})
	}
}

func TestMessageCommandsRejectUnsupportedInputsWithoutOpeningBoard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"inbox", "--format", "invalid"}, "format"},
		{[]string{"inbox", "--board", "team"}, "shared boards"},
		{[]string{"send", "hi"}, "choose"},
		{[]string{"send", "hi", "--to-worktree", ".", "--to-session", "peer"}, "choose"},
		{[]string{"send", "hi", "--to-worktree", ".", "--about-worktree", "."}, "choose"},
		{[]string{"send", "hi", "--to-session", "peer", "--message-file", "-"}, "one text"},
		{[]string{"send", "--to-session", "peer"}, "one text"},
		{[]string{"send", "--to-session", "peer", "\xff"}, "UTF-8"},
		{[]string{"send", "--to-session", "peer", "   "}, "UTF-8"},
		{[]string{"send", "--to-session", "peer", "--message-file", "-"}, "read sentinel"},
		{[]string{"reply", "msg1"}, "one text"},
		{[]string{"remove", "--worktree", "."}, "--session"},
		{[]string{"wait"}, "positive"},
		{[]string{"answer", "msg1", "yes"}, "unknown command"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			root := New(func(context.Context, Request) (Result, error) { t.Fatal("opened board"); return Result{}, nil })
			root.SetOut(io.Discard)
			root.SetErr(io.Discard)
			root.SetIn(failedIO{})
			root.SetArgs(tc.args)
			if err := root.Execute(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want=%q", err, tc.want)
			}
		})
	}
}

type failedIO struct{}

func (failedIO) Read([]byte) (int, error)  { return 0, errors.New("read sentinel") }
func (failedIO) Write([]byte) (int, error) { return 0, errors.New("write sentinel") }

func TestCommandPreservesOutcomeAndOutputErrors(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			for _, fail := range []bool{false, true} {
				root := New(func(context.Context, Request) (Result, error) {
					return Result{Text: "timeout\n", JSON: map[string]string{"status": "timeout"}}, errors.New("wait timed out")
				})
				var out bytes.Buffer
				root.SetOut(&out)
				root.SetErr(io.Discard)
				root.SetArgs([]string{"wait", "--timeout", "1s", "--format", format})
				want := "wait timed out"
				if fail {
					root.SetOut(failedIO{})
					want = "write sentinel"
				}
				if err := root.Execute(); err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("err=%v want=%s", err, want)
				}
				if !fail && !strings.Contains(out.String(), "timeout") {
					t.Fatalf("missing status before returning outcome: %q", out.String())
				}
			}
		})
	}
}

type legacyOperations struct{ failure error }

func (a legacyOperations) Send(context.Context, string, string, []string, string) (worktreecollab.SendReceipt, bool, error) {
	return worktreecollab.SendReceipt{MessageID: "id1", Digest: "digest1"}, true, a.failure
}
func (a legacyOperations) Inbox(context.Context, string) (worktreecollab.InboxView, error) {
	return worktreecollab.InboxView{Messages: []worktreecollab.Message{{Body: "\x1b[31mhello"}}}, a.failure
}
func (a legacyOperations) Ack(context.Context, string, string) (uint64, error) { return 3, a.failure }

func TestLegacyMessagingLeavesPilotCommandsUnavailable(t *testing.T) {
	t.Parallel()
	for _, request := range []Request{
		{Verb: "send", Broadcast: true, Worktree: "."},
		{Verb: "send", Recipient: "peer"},
		{Verb: "inbox"},
		{Verb: "inbox", Worktree: ".", Page: "page"},
		{Verb: "ack", Worktree: ".", Entry: "shared-only"},
		{Verb: "ack"},
		{Verb: "read", Worktree: ".", ID: "a"},
	} {
		execute := Local(func() (LocalOperations, error) { t.Fatal("selected legacy authority"); return nil, nil })
		if _, err := execute(context.Background(), request); err == nil || (!strings.Contains(err.Error(), "MessageBoard worktree") && !strings.Contains(err.Error(), "legacy worktree") && !strings.Contains(err.Error(), "shared board")) {
			t.Fatalf("request=%+v err=%v", request, err)
		}
	}
}

func TestLegacyMessagingKeepsExactReceiptsAndSafelyRendersStoredText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		req  Request
		want string
	}{
		{Request{Verb: "send", Recipient: "peer", Worktree: ".", Text: "check passed"}, "message id1 digest digest1 replay=true key="},
		{Request{Verb: "send", Recipient: "peer", Worktree: ".", Text: "check passed", Key: "exact-retry-key"}, "message id1 digest digest1 replay=true key=exact-retry-key"},
		{Request{Verb: "inbox", Worktree: "."}, `\u001b[31mhello`},
		{Request{Verb: "ack", Worktree: ".", ID: "id1"}, "consumed through 3"},
	} {
		for _, fail := range []bool{false, true} {
			var sentinel error
			if fail {
				sentinel = errors.New("backend sentinel")
			}
			execute := Local(func() (LocalOperations, error) { return legacyOperations{failure: sentinel}, nil })
			got, err := execute(context.Background(), tc.req)
			if !errors.Is(err, sentinel) || (!fail && (!strings.Contains(got.Text, tc.want) || strings.Contains(got.Text, "\x1b") || got.JSON == nil)) {
				t.Fatalf("request=%+v output=%+v err=%v", tc.req, got, err)
			}
		}
	}
}

func TestMessageFilesPreserveBytesAndRefuseUnsupportedInputsBeforeDispatch(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	body := "literal text\ntrailing spaces  "
	file := filepath.Join(directory, "body")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(directory, "oversize")
	if err := os.WriteFile(large, make([]byte, worktreecollab.MaxMessageBodyBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ file, problem string }{
		{file, ""},
		{filepath.Join(directory, "missing"), "no such file"},
		{directory, "directory"},
		{large, "exceeds"},
	} {
		calls := 0
		root := New(func(_ context.Context, req Request) (Result, error) {
			calls++
			if req.Text != body {
				t.Fatalf("changed file bytes from %q to %q", body, req.Text)
			}
			return Result{}, nil
		})
		root.SetArgs([]string{"send", "--to-session", "peer", "--message-file", tc.file})
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		err := root.Execute()
		if tc.problem == "" && (err != nil || calls != 1) || tc.problem != "" && (err == nil || !strings.Contains(err.Error(), tc.problem) || calls != 0) {
			t.Fatalf("file=%s calls=%d err=%v expected=%q", tc.file, calls, err, tc.problem)
		}
	}
}

func TestLegacyMessagingRefusesAnUnavailableAuthority(t *testing.T) {
	t.Parallel()
	failure := errors.New("coordination authority unavailable")
	result, err := Local(func() (LocalOperations, error) { return nil, failure })(context.Background(), Request{Verb: "inbox", Worktree: "checkout"})
	if !errors.Is(err, failure) || result.JSON != nil || result.Text != "" {
		t.Fatalf("unavailable authority produced result=%+v err=%v", result, err)
	}
}
