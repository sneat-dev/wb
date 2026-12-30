package messageboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dal-go/dalgo/dal"
)

const (
	localRetention         = 90 * 24 * time.Hour
	localSweepInterval     = time.Hour
	retentionBatchSize     = 64
	expiredOperationPrefix = "expired:"
)

func (b *Board) withReadonly(ctx context.Context, action func(context.Context, dal.ReadTransaction) error) error {
	if err := b.maintain(ctx); err != nil {
		return err
	}
	return b.db.RunReadonlyTransaction(ctx, action)
}

func (b *Board) withReadwrite(ctx context.Context, action func(context.Context, dal.ReadwriteTransaction) error) error {
	if err := b.maintain(ctx); err != nil {
		return err
	}
	return b.db.RunReadwriteTransaction(ctx, action)
}

type sweepState struct {
	started int64
	cursor  int64
	horizon int64
}

func (s sweepState) due(now time.Time) bool {
	return s.horizon != 0 || s.started >= 0 || s.started >= -now.Add(-localSweepInterval).Unix()
}

func (b *Board) maintain(ctx context.Context) error {
	if !b.local {
		return nil
	}
	now := b.now().UTC()
	state, err := readSweepState(ctx, b.db)
	if err != nil || !state.due(now) {
		return err
	}
	return b.runSweep(ctx, now)
}

func (b *Board) runSweep(ctx context.Context, now time.Time) error {
	return b.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, err := readSweepState(ctx, tx)
		if err != nil || !state.due(now) {
			return err
		}
		if state.horizon == 0 {
			if err := state.begin(ctx, tx, now); err != nil {
				return err
			}
		}
		if err := state.advance(ctx, tx, now); err != nil {
			return err
		}
		return applyRetention(ctx, tx, 2, `UPDATE workbenchAllowances
SET started = CASE sliceID WHEN 1 THEN ? ELSE ? END WHERE sliceID IN (1, 2)
RETURNING sliceID`, -state.cursor, -state.horizon)
	})
}

// For default local boards, slice 0 stores the negative Unix time the last
// pass started. Slices 1 and 2 hold its negative request rowid cursor and
// fixed rowid horizon (both zero when idle). The old value was a positive
// board start, so an older writer refuses to deliver after this transition.
func readSweepState(ctx context.Context, tx dal.ReadSession) (sweepState, error) {
	rows, err := query(ctx, tx, `SELECT started FROM workbenchAllowances WHERE sliceID IN (0, 1, 2) ORDER BY sliceID`)
	if err != nil {
		return sweepState{}, err
	}
	if len(rows) != 3 {
		return sweepState{}, ErrUnavailable
	}
	state := sweepState{started: rows[0][0].(int64)}
	if state.started < 0 {
		state.cursor, state.horizon = -rows[1][0].(int64), -rows[2][0].(int64)
		if state.cursor < 0 || state.horizon < state.cursor || state.horizon < 0 {
			return sweepState{}, ErrUnavailable
		}
	}
	return state, nil
}

func (s *sweepState) begin(ctx context.Context, tx dal.ReadwriteTransaction, now time.Time) error {
	if now.Unix() <= 0 {
		return ErrUnavailable
	}
	rows, err := query(ctx, tx, `SELECT max(coalesce(max(rowid), 0), 0) FROM workbenchRequests`)
	if err != nil {
		return err
	}
	s.horizon = rows[0][0].(int64)
	if s.started >= 0 {
		return applyRetention(ctx, tx, 16, `UPDATE workbenchAllowances SET started = ? RETURNING sliceID`, -now.Unix())
	}
	return applyRetention(ctx, tx, 1, `UPDATE workbenchAllowances SET started = ? WHERE sliceID = 0 RETURNING sliceID`, -now.Unix())
}

type retentionRequest struct {
	id, actor, kind, message, incarnation, at string
}

func (s *sweepState) advance(ctx context.Context, tx dal.ReadwriteTransaction, now time.Time) error {
	rows, err := query(ctx, tx, `SELECT rowid, requestID, actorID, operation, result, checkoutIncarnation, at
FROM workbenchRequests WHERE rowid > ? AND rowid <= ? ORDER BY rowid LIMIT ?`, s.cursor, s.horizon, retentionBatchSize)
	if err != nil {
		return err
	}
	postCount := make(map[string]int)
	for _, row := range rows {
		switch row[3] {
		case "peer", "broadcast", "reply":
			postCount[row[4].(string)]++
		}
	}
	var roots []retentionRequest
	for _, row := range rows {
		req := retentionRequest{id: row[1].(string), actor: row[2].(string), kind: row[3].(string),
			message: row[4].(string), incarnation: row[5].(string), at: row[6].(string)}
		if postCount[req.message] > 1 {
			continue
		}
		switch req.kind {
		case "peer", "broadcast":
			roots = append(roots, req)
		case "reply":
			if err := req.prune(ctx, tx, now); err != nil {
				return err
			}
		case "expired:peer", "expired:broadcast", "expired:reply":
			if err := req.retire(ctx, tx, now.Add(-localRetention)); err != nil {
				return err
			}
		}
	}
	for _, req := range roots {
		if err := req.prune(ctx, tx, now); err != nil {
			return err
		}
	}
	if len(rows) < retentionBatchSize || rows[len(rows)-1][0].(int64) == s.horizon {
		s.cursor, s.horizon = 0, 0
	} else {
		s.cursor = rows[len(rows)-1][0].(int64)
	}
	return nil
}

func (r retentionRequest) prune(ctx context.Context, tx dal.ReadwriteTransaction, now time.Time) error {
	rows, err := query(ctx, tx, `SELECT value, checkoutID, checkoutIncarnation,
length(CAST(value AS BLOB)) + length(CAST(body AS BLOB)) FROM workbenchMessages WHERE messageID = ?`, r.message)
	if err != nil {
		return err
	}
	if len(rows) != 1 || rows[0][2] != r.incarnation {
		// A receipt alone never proves that an item can be removed.
		return nil
	}
	row := rows[0]
	var data messageRecord
	if err := json.Unmarshal([]byte(row[0].(string)), &data); err != nil {
		return err
	}
	m := data.Message
	m.Incarnation = r.incarnation
	if data.Schema != 1 || m.ID != r.message || m.Kind != r.kind || m.Author != r.actor ||
		m.Checkout != row[1] || !validID(m.Thread) || (r.kind == "reply") == (m.ID == m.Thread) ||
		len(m.Audience) < 2 || len(m.Audience) > maxParticipants {
		return nil
	}
	actors, entries, receipts := retentionAudience(m)
	if len(actors) != len(m.Audience) || !slices.Contains(actors, m.Author) {
		return nil
	}
	parsedEntries, err := query(ctx, tx, `SELECT actorID, thread, checkoutID, checkoutIncarnation, joinID, pendingAck, unread, readAt, ackAt
FROM workbenchEntries WHERE (actorID, messageID) IN (SELECT value ->> 0, value ->> 1 FROM json_each(?))`, encodeRetentionKeys(entries))
	if err != nil || !retentionDeliveriesComplete(m, parsedEntries, now) {
		return err
	}
	if m.ID == m.Thread {
		// All valid replies are delivered to the original audience in the
		// posting transaction. Use its indexed thread ranges to pin the root.
		pins, err := query(ctx, tx, `SELECT 1 FROM workbenchEntries
WHERE actorID IN (SELECT value FROM json_each(?)) AND thread = ? AND messageID <> ? LIMIT 1`,
			encodeRetentionKeys(actors), m.ID, m.ID)
		if err != nil || len(pins) != 0 {
			return err
		}
	} else {
		root, err := readMessage(ctx, tx, m.Thread)
		if errors.Is(err, ErrDenied) {
			return nil
		}
		if err != nil {
			return err
		}
		if root.Thread != m.Thread || (root.Kind != "peer" && root.Kind != "broadcast") ||
			root.Incarnation != m.Incarnation || root.Checkout != m.Checkout || !slices.Equal(root.Audience, m.Audience) {
			return nil
		}
	}

	if err := applyRetention(ctx, tx, len(receipts), `DELETE FROM workbenchRequests
WHERE requestID IN (SELECT value FROM json_each(?)) AND operation IN ('read','ack') AND result = ?
RETURNING requestID`, encodeRetentionKeys(receipts), m.ID); err != nil {
		return err
	}
	if err := applyRetention(ctx, tx, 1, `UPDATE workbenchRequests SET operation = ? || operation, at = ?
WHERE requestID = ? RETURNING requestID`, expiredOperationPrefix, now.Format(time.RFC3339Nano), r.id); err != nil {
		return err
	}
	if err := applyRetention(ctx, tx, len(entries), `DELETE FROM workbenchEntries
WHERE (actorID, messageID) IN (SELECT value ->> 0, value ->> 1 FROM json_each(?))
RETURNING seq`, encodeRetentionKeys(entries)); err != nil {
		return err
	}
	if err := applyRetention(ctx, tx, 1, `DELETE FROM workbenchMessages WHERE messageID = ? RETURNING messageID`, m.ID); err != nil {
		return err
	}
	charge := messageCharge(int(row[3].(int64)), len(entries))
	return applyRetention(ctx, tx, 1, `UPDATE workbenchAllowances SET chargedKiB = chargedKiB - ?, posts = posts - 1
WHERE sliceID = ? AND posts > 0 AND chargedKiB >= 2 + ?
RETURNING sliceID`, charge, allowanceSlice(m.Author), charge)
}

func retentionAudience(m Message) (actors []string, entries [][2]string, receipts []string) {
	for _, member := range m.Audience {
		if !validID(member.Actor) || !validID(member.Join) || slices.Contains(actors, member.Actor) {
			return nil, nil, nil
		}
		actors = append(actors, member.Actor)
		entries = append(entries, [2]string{member.Actor, m.ID})
		if member.Actor != m.Author {
			receipts = append(receipts, consumptionReceiptID(member.Actor, "read", m.ID),
				consumptionReceiptID(member.Actor, "ack", m.ID))
		}
	}
	return actors, entries, receipts
}

func retentionDeliveriesComplete(m Message, entries [][]any, now time.Time) bool {
	if len(entries) != len(m.Audience) {
		return false
	}
	for _, row := range entries {
		actor := row[0].(string)
		if row[1] != m.Thread || row[2] != m.Checkout || row[3] != m.Incarnation ||
			!slices.Contains(m.Audience, Member{Actor: actor, Join: row[4].(string)}) ||
			row[5] != int64(0) || row[6] != int64(0) ||
			actor != m.Author && (!atOrBefore(row[7], now) || !atOrBefore(row[8], now.Add(-localRetention))) {
			return false
		}
	}
	return true
}

func (r retentionRequest) retire(ctx context.Context, tx dal.ReadwriteTransaction, cutoff time.Time) error {
	if !validID(r.actor) || !atOrBefore(r.at, cutoff) {
		return nil
	}
	// A live post must never lose its key even if a damaged receipt has an
	// expired operation label.
	rows, err := query(ctx, tx, `SELECT 1 FROM workbenchMessages WHERE messageID = ?`, r.message)
	if err != nil || len(rows) != 0 {
		return err
	}
	if err := applyRetention(ctx, tx, 1, `DELETE FROM workbenchRequests WHERE requestID = ? RETURNING requestID`, r.id); err != nil {
		return err
	}
	return applyRetention(ctx, tx, 1, `UPDATE workbenchAllowances SET chargedKiB = chargedKiB - 1
WHERE sliceID = ? AND chargedKiB >= 2 + posts
RETURNING sliceID`, allowanceSlice(r.actor))
}

func atOrBefore(value any, cutoff time.Time) bool {
	stamp, _ := value.(string)
	at, err := time.Parse(time.RFC3339Nano, stamp)
	return err == nil && !at.IsZero() && !at.After(cutoff)
}

func encodeRetentionKeys[T ~string | ~[2]string](keys []T) string {
	data, _ := json.Marshal(keys)
	return string(data)
}

func applyRetention(ctx context.Context, tx dal.ReadwriteTransaction, expected int, statement string, args ...any) error {
	rows, err := query(ctx, tx, statement, args...)
	if err != nil {
		return err
	}
	if len(rows) != expected {
		return fmt.Errorf("%w: incomplete local retention update", ErrUnavailable)
	}
	return nil
}
