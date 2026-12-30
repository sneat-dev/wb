// Package messageboard implements the isolated, offline WB peer-mail board.
package messageboard

import (
	"context"
	"errors"
	"time"
)

const (
	MaxBody         = 64 << 10
	pageSize        = 20
	maxParticipants = 32
)

var (
	ErrDenied      = errors.New("messageboard access denied")
	ErrConflict    = errors.New("messageboard request conflicts with a committed request")
	ErrUnavailable = errors.New("messageboard unavailable")
	ErrCapacity    = errors.New("messageboard capacity reached")
	ErrResync      = errors.New("messageboard cursor requires resync")
	ErrUsage       = errors.New("invalid messageboard request")
)

// Roster is a verified snapshot whose membership cannot change during Lock.
type Roster struct {
	CheckoutID, Incarnation string
	Revision, OwnerEpoch    uint64
	Members                 map[string]string // exact session ID to its current join ID
	Notices                 map[string]OwnerNotice
}

// Authority verifies checkout identity and serializes access with roster changes.
// Its Joined method returns stable checkout IDs, never inferred branch identities.
type Authority interface {
	Lock(context.Context, string, func(Roster) error) error
	Joined(context.Context, string) ([]string, error)
}

type SendRequest struct {
	Session, Worktree, AboutWorktree, Key, Body string
}

type Receipt struct {
	ID         string   `json:"id"`
	Digest     string   `json:"digest"`
	Key        string   `json:"key"`
	Recipients []string `json:"recipients"`
	Replay     bool     `json:"replay"`
}

type Member struct {
	Actor string `json:"actor"`
	Join  string `json:"join"`
}

type Message struct {
	ID          string    `json:"id"`
	Thread      string    `json:"thread"`
	Kind        string    `json:"kind"`
	Author      string    `json:"author"`
	Body        string    `json:"body"`
	At          time.Time `json:"at"`
	Audience    []Member  `json:"audience"`
	Checkout    string    `json:"checkout"`
	Incarnation string    `json:"-"`
	Revision    uint64    `json:"-"`
	Unread      bool      `json:"unread"`
	PendingAck  bool      `json:"pending_ack"`
}

type ListRequest struct {
	Worktree, Thread, Search, Page, Cursor string
	Inbox, Unread, UnreadSet               bool
}

// OwnerNotice is the latest applicable custody transition in the roster.
type OwnerNotice struct {
	Checkout string    `json:"checkout"`
	Previous string    `json:"previous"`
	Current  string    `json:"current"`
	Actor    string    `json:"actor"`
	Reason   string    `json:"reason,omitempty"`
	Epoch    uint64    `json:"epoch"`
	Forced   bool      `json:"forced,omitempty"`
	At       time.Time `json:"at"`
}

type Page struct {
	Messages []Message     `json:"messages"`
	Notices  []OwnerNotice `json:"notices,omitempty"`
	NextPage string        `json:"next_page,omitempty"`
	Cursor   string        `json:"cursor,omitempty"`
	Status   string        `json:"status"`
	covered  int64
	more     bool
}
