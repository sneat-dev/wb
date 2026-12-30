package cmdmsg

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/messageboardclient"
)

const sharedMaxWait = 25 * time.Second

type SharedOperations interface {
	Do(context.Context, messageboardclient.Request) (messageboardclient.Result, error)
}

// Shared turns an explicit named fixture selection into a bounded agent
// operation. There is no shared routing for everyday session or worktree mail.
func Shared(client SharedOperations) Execute {
	return func(ctx context.Context, request Request) (Result, error) {
		wire := messageboardclient.Request{Operation: request.Verb, ID: request.ID, Page: request.Page, Timeout: request.Timeout}
		wire.Mutation = messageboardclient.Mutation{Key: request.Key, Body: request.Text, Entry: request.Entry}
		if request.Cursor != "" || request.Unread || request.UnreadSet {
			return Result{}, fmt.Errorf("local activity filters do not apply to the shared MessageBoard")
		}
		switch request.Verb {
		case "ask":
			question := request.Decision
			if question == nil || strings.TrimPrefix(question.Assignee, "@") == "" {
				return Result{}, fmt.Errorf("--to must specify the shared question assignee")
			}
			for _, contextID := range []string{request.Worktree, question.Repo, question.Task, question.Effort} {
				if !validSharedContextID(contextID) {
					return Result{}, fmt.Errorf("shared question context requires an opaque shared ID")
				}
			}
			wire.Mutation.Assignee, wire.Mutation.Recommended = strings.TrimPrefix(question.Assignee, "@"), question.Recommended
			wire.Mutation.Choices, wire.Mutation.Blocking = question.Choices, question.Blocking
			wire.Mutation.Worktree, wire.Mutation.Repo, wire.Mutation.Task, wire.Mutation.Effort =
				request.Worktree, question.Repo, question.Task, question.Effort
		case "wait":
			if request.ID == "" || request.Until != "answered" {
				return Result{}, fmt.Errorf("shared wait requires --id and --until answered")
			}
			if request.Timeout < time.Second || request.Timeout > sharedMaxWait || request.Timeout%time.Second != 0 {
				return Result{}, fmt.Errorf("shared wait timeout must be a whole number of seconds from 1s through 25s")
			}
		case "inbox", "pending", "thread", "history", "reply", "answer", "cancel", "read", "ack":
		default:
			return Result{}, fmt.Errorf("%s is unavailable on the isolated shared MessageBoard", request.Verb)
		}
		if request.Worktree != "" && request.Verb != "ask" {
			return Result{}, fmt.Errorf("--worktree applies to local messaging")
		}
		switch request.Verb {
		case "ask", "reply", "answer", "cancel":
			if request.Key == "" {
				return Result{}, fmt.Errorf("--idempotency-key is required before dispatching a shared decision change")
			}
		}
		outcome, err := client.Do(ctx, wire)
		if len(outcome.Body) != 0 && !json.Valid(outcome.Body) {
			return Result{}, fmt.Errorf("shared MessageBoard response is not valid JSON")
		}
		payload := struct {
			Status     string          `json:"status"`
			HTTPStatus int             `json:"http_status,omitempty"`
			Key        string          `json:"idempotency_key,omitempty"`
			Body       json.RawMessage `json:"result,omitempty"`
		}{outcome.Status, outcome.HTTPStatus, outcome.Key, outcome.Body}
		if request.Verb == "wait" && err == nil {
			switch outcome.Status {
			case "answered":
			case "timeout":
				err = fmt.Errorf("shared decision wait timed out")
			case "cancelled":
				err = fmt.Errorf("shared decision wait cancelled")
			default:
				err = fmt.Errorf("shared decision wait returned no answer")
			}
		}
		return Result{Text: safeJSONText(payload), JSON: payload}, err
	}
}

func validSharedContextID(id string) bool {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"
	return len(id) <= 128 && strings.Trim(id, alphabet) == ""
}
