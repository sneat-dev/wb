package cmdmsg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/worktreecollab"
)

type PilotOperations interface {
	Send(context.Context, string, messageboard.SendRequest) (messageboard.Receipt, error)
	Reply(context.Context, string, string, string, string) (messageboard.Receipt, error)
	List(context.Context, string, messageboard.ListRequest) (messageboard.Page, error)
	Read(context.Context, string, string, string) error
	Ack(context.Context, string, string, string) error
	Wait(context.Context, string, messageboard.ListRequest, time.Duration) (messageboard.Page, error)
}

func Pilot(board PilotOperations, actor string) Execute {
	return func(ctx context.Context, request Request) (Result, error) {
		query := messageboard.ListRequest{Worktree: request.Worktree, Unread: request.Unread,
			UnreadSet: request.UnreadSet, Page: request.Page}
		switch request.Verb {
		case "send":
			send := messageboard.SendRequest{Session: request.Recipient, Key: request.Key, Body: request.Text}
			if request.Broadcast {
				send.Worktree = request.Worktree
			} else {
				send.AboutWorktree = request.Worktree
			}
			receipt, err := board.Send(ctx, actor, send)
			return pilotReceipt(receipt, err)
		case "reply":
			if request.Worktree != "" {
				// Qualify the exact checkout before replying to the selected
				// durable thread. The mutation checks the same immutable root.
				if _, err := board.List(ctx, actor, messageboard.ListRequest{Worktree: request.Worktree, Thread: request.ID}); err != nil {
					return pilotError(err)
				}
			}
			receipt, err := board.Reply(ctx, actor, request.ID, request.Key, request.Text)
			return pilotReceipt(receipt, err)
		case "read", "ack":
			if request.Entry != "" {
				return pilotError(messageboard.ErrUsage)
			}
			effect := board.Read
			if request.Verb == "ack" {
				effect = board.Ack
			}
			if err := effect(ctx, actor, request.ID, request.Worktree); err != nil {
				return pilotError(err)
			}
			return Result{Text: request.Verb + " " + request.ID + "\n",
				JSON: map[string]string{"status": "ok", "id": request.ID}}, nil
		case "wait":
			if request.ID != "" || request.Until != "" {
				return pilotError(messageboard.ErrUsage)
			}
			query.Cursor = request.Cursor
			page, err := board.Wait(ctx, actor, query, request.Timeout)
			if err != nil && page.Status == "" {
				return pilotError(err)
			}
			if page.Status == "timeout" {
				err = fmt.Errorf("messageboard wait timed out")
			}
			result := Result{JSON: page, Text: safeJSONText(page)}
			return result, err
		case "inbox", "thread", "search", "history":
			switch request.Verb {
			case "inbox":
				query.Inbox = true
			case "thread":
				query.Thread = request.ID
			case "search":
				query.Search = request.Text
			}
			page, err := board.List(ctx, actor, query)
			if err != nil {
				return pilotError(err)
			}
			result := Result{JSON: page}
			if request.Verb != "inbox" || len(page.Messages) != 0 || len(page.Notices) != 0 {
				result.Text = safeJSONText(page)
			}
			return result, nil
		default:
			return pilotError(messageboard.ErrUsage)
		}
	}
}

func pilotReceipt(receipt messageboard.Receipt, err error) (Result, error) {
	if err != nil {
		return pilotError(err)
	}
	return Result{JSON: receipt, Text: fmt.Sprintf("message %s digest %s replay=%t key=%s\n",
		receipt.ID, receipt.Digest, receipt.Replay, receipt.Key)}, nil
}

func pilotError(err error) (Result, error) {
	status := "unavailable"
	switch {
	case errors.Is(err, messageboard.ErrDenied):
		status = "denied"
	case errors.Is(err, messageboard.ErrConflict), errors.Is(err, worktreecollab.ErrConflict):
		status = "conflict"
	case errors.Is(err, messageboard.ErrResync):
		status = "resync"
	case errors.Is(err, messageboard.ErrCapacity):
		status = "capacity"
	case errors.Is(err, messageboard.ErrUsage):
		status = "usage"
	}
	return Result{JSON: map[string]string{"status": status}}, err
}

// The default human-readable view is JSON with additional terminal controls
// escaped. Standard JSON escapes ASCII controls but permits C1 and bidi marks.
func safeJSONText(value any) string {
	data, _ := json.MarshalIndent(value, "", "  ")
	var rendered strings.Builder
	for _, r := range string(data) {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) && r <= 0xffff {
			fmt.Fprintf(&rendered, "\\u%04x", r)
		} else {
			rendered.WriteRune(r)
		}
	}
	return rendered.String() + "\n"
}
