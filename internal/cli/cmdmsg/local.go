package cmdmsg

import (
	"context"
	"crypto/rand"
	"fmt"

	"github.com/sneat-dev/wb/internal/worktreecollab"
)

type LocalOperations interface {
	Send(context.Context, string, string, []string, string) (worktreecollab.SendReceipt, bool, error)
	Inbox(context.Context, string) (worktreecollab.InboxView, error)
	Ack(context.Context, string, string) (uint64, error)
}

// Local wraps the everyday coordination authority during the isolated pilot.
// It never consults or modifies pilot storage.
func Local(factory func() (LocalOperations, error)) Execute {
	return func(ctx context.Context, request Request) (Result, error) {
		switch request.Verb {
		case "send":
			if request.Broadcast {
				return Result{}, fmt.Errorf("worktree broadcasts are available only in the isolated pilot")
			}
			if request.Worktree == "" {
				return Result{}, fmt.Errorf("--about-worktree is required outside the isolated pilot")
			}
		case "inbox", "ack":
			if request.Entry != "" {
				return Result{}, fmt.Errorf("--entry requires an isolated shared board")
			}
			if request.Page != "" {
				return Result{}, fmt.Errorf("pagination is available only in the isolated pilot")
			}
			if request.Worktree == "" {
				return Result{}, fmt.Errorf("--worktree is required outside the isolated pilot")
			}
		default:
			return Result{}, fmt.Errorf("%s is available only in the isolated pilot", request.Verb)
		}
		service, err := factory()
		if err != nil {
			return Result{}, err
		}
		switch request.Verb {
		case "send":
			key := request.Key
			if key == "" {
				key = rand.Text()
			}
			receipt, replay, err := service.Send(ctx, request.Worktree, key, []string{request.Recipient}, request.Text)
			if err != nil {
				return Result{}, err
			}
			return Result{
				Text: fmt.Sprintf("message %s digest %s replay=%t key=%s\n", receipt.MessageID, receipt.Digest, replay, key),
				JSON: struct {
					ID     string `json:"id"`
					Digest string `json:"digest"`
					Replay bool   `json:"replay"`
					Key    string `json:"idempotency_key"`
				}{receipt.MessageID, receipt.Digest, replay, key},
			}, nil
		case "inbox":
			view, err := service.Inbox(ctx, request.Worktree)
			if err != nil {
				return Result{}, err
			}
			result := Result{JSON: view}
			if len(view.Messages) != 0 || view.Notice != nil {
				// JSON preserves arbitrary legacy content without interpreting
				// control characters as terminal instructions.
				result.Text = safeJSONText(view)
			}
			return result, nil
		default:
			cursor, err := service.Ack(ctx, request.Worktree, request.ID)
			if err != nil {
				return Result{}, err
			}
			return Result{Text: fmt.Sprintf("consumed through %d\n", cursor), JSON: struct {
				Cursor uint64 `json:"consumed_through"`
			}{cursor}}, nil
		}
	}
}
