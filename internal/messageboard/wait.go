package messageboard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/fsnotify/fsnotify"
)

const maxWait = 24 * time.Hour

// Wait subscribes before establishing the baseline and always rechecks
// persisted state after a notification or before returning a timeout.
func (b *Board) Wait(ctx context.Context, actor string, req ListRequest, timeout time.Duration) (Page, error) {
	if !validID(actor) || timeout <= 0 || timeout > maxWait || req.Thread != "" || req.Page != "" || req.Search != "" {
		return Page{}, ErrUsage
	}
	c := streamCursor{Actor: actor, Worktree: req.Worktree, Inbox: true, Unread: req.Unread}
	resume := req.Cursor != ""
	if resume {
		previous, err := b.decodeCursor(actor, req.Cursor, false)
		if err != nil {
			return Page{}, err
		}
		if !previous.Inbox || previous.Thread != "" || previous.Search != "" ||
			(req.Unread || req.UnreadSet) && req.Unread != previous.Unread ||
			req.Worktree != "" && previous.Worktree == "" {
			return Page{}, ErrResync
		}
		c = previous
	}
	selector := req.Worktree
	if selector == "" {
		selector = c.Worktree
	}

	watch, err := b.watch(fsnotify.NewWatcher)
	if err != nil {
		return Page{}, err
	}
	defer func() { _ = watch.Close() }()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	first := true
	for {
		result, next, err := b.catchUp(ctx, c, selector, resume, first)
		if err != nil {
			if ctx.Err() != nil {
				return Page{Messages: []Message{}, Status: "cancelled"}, ctx.Err()
			}
			return Page{}, err
		}
		if result.Status != "empty" {
			return result, nil
		}
		c, resume, first = next, true, false
		expired, err := b.awaitActivity(ctx, watch, timer.C, result.more)
		if err != nil {
			if ctx.Err() != nil {
				result.Status = "cancelled"
				return result, ctx.Err()
			}
			return Page{}, err
		}
		if expired {
			result, _, err := b.catchUp(ctx, c, selector, true, false)
			if err == nil && result.Status == "empty" {
				result.Status = "timeout"
			}
			return result, err
		}
	}
}

func (b *Board) awaitActivity(ctx context.Context, watch *fsnotify.Watcher, deadline <-chan time.Time, backlog bool) (bool, error) {
	var immediately <-chan struct{}
	if backlog {
		ready := make(chan struct{})
		close(ready)
		immediately = ready
	}
	for {
		select {
		case <-immediately:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		case <-deadline:
			return true, nil
		case err := <-watch.Errors:
			return false, fmt.Errorf("%w: activity watcher: %v", ErrResync, err)
		case event, ok := <-watch.Events:
			if !ok {
				return false, ErrResync
			}
			coord := filepath.Join(filepath.Dir(filepath.Dir(b.path)), "worktree-collaboration")
			if event.Name == coord && event.Has(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) {
				return false, ErrResync
			}
			if b.relevantEvent(event, coord) {
				return false, nil
			}
		}
	}
}

func (b *Board) relevantEvent(event fsnotify.Event, coordination string) bool {
	if !event.Has(fsnotify.Create | fsnotify.Remove | fsnotify.Rename | fsnotify.Write) {
		return false
	}
	switch event.Name {
	case b.path, b.path + "-journal", b.path + "-wal":
		return true
	}
	return filepath.Dir(event.Name) == coordination && filepath.Ext(event.Name) == ".json"
}

// A watcher on directories observes atomic replacement as well as native
// SQLite database and rollback-journal changes across processes.
func (b *Board) watch(allocate func() (*fsnotify.Watcher, error)) (*fsnotify.Watcher, error) {
	watch, err := allocate()
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(b.path)
	state := filepath.Dir(dir)
	for _, path := range []string{dir, state, filepath.Join(state, "worktree-collaboration")} {
		if err := watch.Add(path); err != nil {
			if path != dir && path != state && errors.Is(err, os.ErrNotExist) {
				continue
			}
			_ = watch.Close()
			return nil, err
		}
	}
	return watch, nil
}

func (b *Board) catchUp(ctx context.Context, c streamCursor, selector string, resume, maintain bool) (Page, streamCursor, error) {
	var result Page
	err := b.withMemberships(ctx, c.Actor, selector, func(members []membership) error {
		if resume && !sameMemberships(c.Memberships, members) {
			return ErrResync
		}
		previous := c.Memberships
		ownerChanged := resume && !slices.EqualFunc(previous, members, func(a, b membership) bool { return a.Epoch == b.Epoch })
		c.Memberships = members
		if selector != "" {
			c.Worktree = members[0].Checkout
		}
		if maintain {
			if err := b.maintain(ctx); err != nil {
				return err
			}
		}
		return b.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			high, err := currentSeq(ctx, tx, c.Actor)
			if err != nil {
				return err
			}
			c.Last, c.High = c.High, high
			if !resume {
				c.Last = high
			}
			result, err = b.page(ctx, tx, c, true)
			c.High = result.covered
			if err == nil && ownerChanged {
				result.Notices = noticesAfter(previous, members)
				if result.Status == "empty" {
					result.Status = "owner_changed"
				}
			}
			return err
		})
	})
	c.Last = 0
	return result, c, err
}
