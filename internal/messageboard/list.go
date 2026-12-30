package messageboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
)

func (b *Board) List(ctx context.Context, actor string, req ListRequest) (Page, error) {
	if !validID(actor) || req.Cursor != "" || req.Unread && !req.Inbox || len(req.Search) > MaxBody {
		return Page{}, ErrUsage
	}
	c := streamCursor{Actor: actor, Worktree: req.Worktree, Thread: req.Thread, Search: req.Search, Inbox: req.Inbox, Unread: req.Unread}
	resume := req.Page != ""
	if resume {
		previous, err := b.decodeCursor(actor, req.Page, true)
		if err != nil {
			return Page{}, err
		}
		if c.Thread != previous.Thread || c.Search != previous.Search || c.Inbox != previous.Inbox || c.Unread != previous.Unread || req.Worktree != "" && previous.Worktree == "" {
			return Page{}, ErrResync
		}
		c = previous
	}
	selector := req.Worktree
	if selector == "" {
		selector = c.Worktree
	}
	var result Page
	err := b.withMemberships(ctx, actor, selector, func(members []membership) error {
		if resume && !sameMemberships(c.Memberships, members) {
			return ErrResync
		}
		c.Memberships = members
		if selector != "" {
			c.Worktree = members[0].Checkout
		}
		return b.withReadonly(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			if !resume {
				seq, err := currentSeq(ctx, tx, actor)
				if err != nil {
					return err
				}
				c.High = seq
			}
			if c.Thread != "" {
				root, err := readMessage(ctx, tx, c.Thread)
				if err != nil {
					return err
				}
				if root.Thread != c.Thread || !containsAudience(root, actor, members) {
					return ErrDenied
				}
			}
			var err error
			result, err = b.page(ctx, tx, c, false)
			if err == nil && c.Inbox && !resume {
				result.Notices = noticesAfter(nil, members)
			}
			return err
		})
	})
	return result, err
}

func currentSeq(ctx context.Context, tx dal.ReadSession, actor string) (int64, error) {
	rows, err := query(ctx, tx, "SELECT lastSeq FROM workbenchActors WHERE actorID = ?", actor)
	if err != nil || len(rows) == 0 {
		return 0, err
	}
	return rows[0][0].(int64), nil
}

func (b *Board) withMemberships(ctx context.Context, actor, checkout string, f func([]membership) error) error {
	if checkout != "" {
		return b.authority.Lock(ctx, checkout, func(roster Roster) error {
			member, err := observedMembership(roster, actor)
			if err != nil {
				return err
			}
			return f([]membership{member})
		})
	}
	ids, err := b.authority.Joined(ctx, actor)
	if err != nil {
		return err
	}
	if len(ids) > maxParticipants {
		return ErrResync
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	members := make([]membership, 0, len(ids))
	var next func(int) error
	next = func(index int) error {
		if index == len(ids) {
			return f(members)
		}
		return b.authority.Lock(ctx, ids[index], func(roster Roster) error {
			member, err := observedMembership(roster, actor)
			if err != nil || member.Checkout != ids[index] {
				return ErrResync
			}
			members = append(members, member)
			return next(index + 1)
		})
	}
	return next(0)
}

func observedMembership(roster Roster, actor string) (membership, error) {
	join := roster.Members[actor]
	if !validID(roster.CheckoutID) || !validID(roster.Incarnation) || !validID(join) {
		return membership{}, ErrDenied
	}
	member := membership{Checkout: roster.CheckoutID, Incarnation: roster.Incarnation, Join: join, Epoch: roster.OwnerEpoch}
	if notice := roster.Notices[actor]; notice.Epoch != 0 && notice.Epoch <= roster.OwnerEpoch {
		notice.Checkout = roster.CheckoutID
		member.notice = notice
	}
	return member, nil
}

func noticesAfter(previous, current []membership) []OwnerNotice {
	var notices []OwnerNotice
	for i, m := range current {
		last := uint64(0)
		if i < len(previous) {
			last = previous[i].Epoch
		}
		if m.notice.Epoch > last {
			notices = append(notices, m.notice)
		}
	}
	return notices
}

func sameMemberships(first, second []membership) bool {
	return slices.EqualFunc(first, second, func(a, b membership) bool {
		return a.Checkout == b.Checkout && a.Incarnation == b.Incarnation && a.Join == b.Join
	})
}

func containsAudience(m Message, actor string, members []membership) bool {
	for _, membership := range members {
		if m.Checkout == membership.Checkout && m.Incarnation == membership.Incarnation &&
			slices.Contains(m.Audience, Member{Actor: actor, Join: membership.Join}) {
			return true
		}
	}
	return false
}

func (b *Board) page(ctx context.Context, tx dal.ReadSession, c streamCursor, activity bool) (Page, error) {
	out := Page{Status: "empty", Messages: make([]Message, 0, pageSize), covered: c.High}
	if len(c.Memberships) != 0 {
		sql, args := listRange(c)
		rows, err := query(ctx, tx, sql, args...)
		if err != nil {
			return Page{}, err
		}
		out.more = len(rows) > pageSize
		if out.more {
			rows = rows[:pageSize]
			out.covered = rows[len(rows)-1][6].(int64)
		}
		for _, row := range rows {
			checkout := row[3].(string)
			incarnation := row[4].(string)
			join := row[5].(string)
			if !slices.ContainsFunc(c.Memberships, func(m membership) bool {
				return m.Checkout == checkout && m.Incarnation == incarnation && m.Join == join
			}) {
				continue
			}
			message, err := readMessage(ctx, tx, row[0].(string))
			if err != nil {
				return Page{}, err
			}
			if !containsAudience(message, c.Actor, c.Memberships) {
				return Page{}, ErrUnavailable
			}
			if c.Search != "" && !strings.Contains(strings.ToLower(message.Body), strings.ToLower(c.Search)) {
				continue
			}
			message.Unread, message.PendingAck = row[1].(int64) != 0, row[2].(int64) != 0
			out.Messages = append(out.Messages, message)
		}
	}
	if len(out.Messages) != 0 {
		out.Status = "ok"
	}
	if activity || c.Inbox {
		resume := c
		resume.Page, resume.Last = false, 0
		if activity {
			resume.High = out.covered
		}
		out.Cursor = b.encodeCursor(resume)
	}
	if !activity && out.more {
		c.Last, c.Page = out.covered, true
		out.NextPage = b.encodeCursor(c)
	}
	return out, nil
}

func listRange(c streamCursor) (string, []any) {
	var sql strings.Builder
	sql.WriteString(`SELECT e.messageID, e.unread, e.pendingAck, e.checkoutID, e.checkoutIncarnation, e.joinID, e.seq
FROM workbenchEntries e
WHERE e.actorID = ? AND e.seq > ? AND e.seq <= ?`)
	args := []any{c.Actor, c.Last, c.High}
	if c.Worktree != "" {
		sql.WriteString(" AND e.checkoutID = ?")
		args = append(args, c.Worktree)
	}
	if c.Thread != "" {
		sql.WriteString(" AND e.thread = ?")
		args = append(args, c.Thread)
	}
	if c.Inbox {
		sql.WriteString(" AND e.pendingAck = 1")
	}
	if c.Unread {
		sql.WriteString(" AND e.unread = 1")
	}
	sql.WriteString(" ORDER BY e.seq LIMIT ?")
	return sql.String(), append(args, pageSize+1)
}

func (b *Board) Read(ctx context.Context, actor, id, worktree string) error {
	return b.consume(ctx, actor, id, worktree, false)
}

func (b *Board) Ack(ctx context.Context, actor, id, worktree string) error {
	return b.consume(ctx, actor, id, worktree, true)
}

func (b *Board) consume(ctx context.Context, actor, id, worktree string, ack bool) error {
	message, err := b.myMessage(ctx, actor, id)
	if err != nil {
		return err
	}
	if worktree == "" {
		worktree = message.Checkout
	}
	return b.authority.Lock(ctx, worktree, func(roster Roster) error {
		if !hasAccess(message, roster, actor) || actor == message.Author {
			return ErrDenied
		}
		return b.withReadwrite(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if b.local {
				if _, err := readMessage(ctx, tx, id); err != nil {
					return err
				}
			}
			return consumeEntry(ctx, tx, message, actor, ack)
		})
	})
}

func consumeEntry(ctx context.Context, tx dal.ReadwriteTransaction, msg Message, actor string, ack bool) error {
	operation := "read"
	columns := "unread = 0, readAt = ?"
	condition := "unread = 1"
	if ack {
		operation, columns, condition = "ack", "pendingAck = 0, ackAt = ?", "pendingAck = 1"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	text := "UPDATE workbenchEntries SET " + columns + " WHERE actorID = ? AND messageID = ? AND " + condition + " RETURNING seq"
	changed, err := query(ctx, tx, text, now, actor, msg.ID)
	if err != nil || len(changed) == 0 {
		return err
	}
	key := consumptionReceiptID(actor, operation, msg.ID)
	return put(ctx, tx, "workbenchRequests", key, fields{"actorID": actor, "operation": operation,
		"inputDigest": digest(msg.ID), "result": msg.ID, "checkoutIncarnation": msg.Incarnation, "at": now})
}

func consumptionReceiptID(actor, operation, id string) string {
	return digest(fmt.Sprintf("%q %q %q", actor, operation, id))
}
