package cmdmsg

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/worktreecollab"
)

type pilotRecording struct {
	op     string
	actor  string
	send   messageboard.SendRequest
	query  messageboard.ListRequest
	values []string
	err    error
	page   messageboard.Page
}

func (p *pilotRecording) Send(_ context.Context, actor string, request messageboard.SendRequest) (messageboard.Receipt, error) {
	p.op, p.actor, p.send = "send", actor, request
	return messageboard.Receipt{ID: "m1"}, p.err
}

func (p *pilotRecording) Reply(_ context.Context, actor, thread, key, body string) (messageboard.Receipt, error) {
	p.op, p.actor, p.values = "reply", actor, []string{thread, key, body}
	return messageboard.Receipt{ID: "r1"}, p.err
}

func (p *pilotRecording) List(_ context.Context, actor string, request messageboard.ListRequest) (messageboard.Page, error) {
	p.op, p.actor, p.query = "list", actor, request
	return p.page, p.err
}

func (p *pilotRecording) Read(_ context.Context, actor, id, worktree string) error {
	p.op, p.actor, p.values = "read", actor, []string{id, worktree}
	return p.err
}

func (p *pilotRecording) Ack(_ context.Context, actor, id, worktree string) error {
	p.op, p.actor, p.values = "ack", actor, []string{id, worktree}
	return p.err
}

func (p *pilotRecording) Wait(_ context.Context, actor string, request messageboard.ListRequest, timeout time.Duration) (messageboard.Page, error) {
	p.op, p.actor, p.query, p.values = "wait", actor, request, []string{timeout.String()}
	return p.page, p.err
}

func TestPilotMessageCommandsPreserveBoundCheckoutAndActor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		request           Request
		wantOp, wantParts string
		send              messageboard.SendRequest
		query             messageboard.ListRequest
	}{
		{Request{Verb: "send", Recipient: "peer", Worktree: "checkout", Key: "key", Text: "hello"}, "send", "", messageboard.SendRequest{Session: "peer", AboutWorktree: "checkout", Key: "key", Body: "hello"}, messageboard.ListRequest{}},
		{Request{Verb: "send", Broadcast: true, Worktree: "checkout", Key: "key", Text: "hello"}, "send", "", messageboard.SendRequest{Worktree: "checkout", Key: "key", Body: "hello"}, messageboard.ListRequest{}},
		{Request{Verb: "reply", Worktree: "checkout", ID: "m1", Key: "key", Text: "hello"}, "reply", "m1/key/hello", messageboard.SendRequest{}, messageboard.ListRequest{Worktree: "checkout", Thread: "m1"}},
		{Request{Verb: "read", ID: "m1", Worktree: "checkout"}, "read", "m1/checkout", messageboard.SendRequest{}, messageboard.ListRequest{}},
		{Request{Verb: "ack", ID: "m1", Worktree: "checkout"}, "ack", "m1/checkout", messageboard.SendRequest{}, messageboard.ListRequest{}},
		{Request{Verb: "inbox", Worktree: "checkout", Unread: true, UnreadSet: true, Page: "some"}, "list", "", messageboard.SendRequest{}, messageboard.ListRequest{Worktree: "checkout", Inbox: true, Unread: true, UnreadSet: true, Page: "some"}},
		{Request{Verb: "thread", Worktree: "checkout", ID: "m1"}, "list", "", messageboard.SendRequest{}, messageboard.ListRequest{Worktree: "checkout", Thread: "m1"}},
		{Request{Verb: "history", Worktree: "checkout", Page: "some"}, "list", "", messageboard.SendRequest{}, messageboard.ListRequest{Worktree: "checkout", Page: "some"}},
		{Request{Verb: "search", Worktree: "checkout", Text: "term"}, "list", "", messageboard.SendRequest{}, messageboard.ListRequest{Worktree: "checkout", Search: "term"}},
		{Request{Verb: "wait", Cursor: "cursor", Timeout: time.Minute}, "wait", "1m0s", messageboard.SendRequest{}, messageboard.ListRequest{Cursor: "cursor"}},
	} {
		p := &pilotRecording{}
		result, err := Pilot(p, "actor")(context.Background(), tc.request)
		if err != nil || result.JSON == nil || p.actor != "actor" || p.op != tc.wantOp ||
			strings.Join(p.values, "/") != tc.wantParts || p.send != tc.send || p.query != tc.query {
			t.Fatalf("verb=%s got=%+v result=%+v err=%v", tc.request.Verb, p, result, err)
		}
	}
}

func TestPilotInboxRendersOwnerNoticeWithoutInterpretingControlCharacters(t *testing.T) {
	t.Parallel()
	p := &pilotRecording{page: messageboard.Page{Notices: []messageboard.OwnerNotice{{Reason: "\x1b[31m\u009bnew \u202eowner"}}}}
	result, err := Pilot(p, "actor")(context.Background(), Request{Verb: "inbox", Worktree: "checkout"})
	if err != nil || !strings.Contains(result.Text, `\u001b[31m\u009bnew \u202eowner`) || strings.Contains(result.Text, "\x1b") {
		t.Fatalf("unsafe or missing notice = %q, err=%v", result.Text, err)
	}
}

func TestPilotCommandsReportUnsuccessfulOutcomesWithoutSwitchingStores(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verb, status string
		err          error
	}{
		{"send", "denied", messageboard.ErrDenied},
		{"reply", "conflict", worktreecollab.ErrConflict},
		{"ack", "resync", messageboard.ErrResync},
		{"read", "capacity", messageboard.ErrCapacity},
		{"wait", "usage", messageboard.ErrUsage},
		{"inbox", "unavailable", errors.New("store missing")},
	} {
		p := &pilotRecording{err: tc.err}
		result, err := Pilot(p, "actor")(context.Background(), Request{Verb: tc.verb, Worktree: "checkout"})
		payload, ok := result.JSON.(map[string]string)
		if !errors.Is(err, tc.err) || !ok || payload["status"] != tc.status {
			t.Fatalf("%s result=%v err=%v", tc.verb, result, err)
		}
		if tc.verb == "reply" && p.op != "list" {
			t.Fatalf("wrong checkout was allowed to reach reply: %+v", p)
		}
	}
	for _, status := range []string{"timeout", "cancelled"} {
		p := &pilotRecording{page: messageboard.Page{Status: status}, err: context.Canceled}
		result, err := Pilot(p, "actor")(context.Background(), Request{Verb: "wait", Timeout: time.Second})
		if err == nil || !strings.Contains(result.Text, status) || result.JSON.(messageboard.Page).Status != status {
			t.Fatalf("%s result=%v err=%v", status, result, err)
		}
	}
}

func TestLocalPilotDoesNotTreatSharedDecisionOptionsAsLocalRequests(t *testing.T) {
	t.Parallel()
	for _, request := range []Request{
		{Verb: "ask", Text: "outside shared route"},
		{Verb: "wait", ID: "question", Until: "answered"},
		{Verb: "ack", ID: "question", Entry: "shared-entry"},
	} {
		p := &pilotRecording{}
		result, err := Pilot(p, "actor")(context.Background(), request)
		if !errors.Is(err, messageboard.ErrUsage) || p.op != "" || result.JSON.(map[string]string)["status"] != "usage" {
			t.Fatalf("local decision request reached pilot store: req=%+v result=%+v err=%v", request, result, err)
		}
	}
}
