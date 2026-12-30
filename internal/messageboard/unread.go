package messageboard

import (
	"context"

	"github.com/dal-go/dalgo/dal"
)

// UnreadSummary returns the pending unread count and newest delivery sequence
// across the actor's current joins. Hooks never need to materialize a body,
// advance a cursor, or run the maintenance sweep.
func (b *Board) UnreadSummary(ctx context.Context, actor string) (count, newest int64, err error) {
	if !validID(actor) {
		return 0, 0, ErrUsage
	}
	err = b.withMemberships(ctx, actor, "", func(members []membership) error {
		return b.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			count, newest = 0, 0
			for _, m := range members {
				rows, err := query(ctx, tx, `SELECT COUNT(*), COALESCE(MAX(seq),0) FROM workbenchEntries
WHERE actorID = ? AND checkoutID = ? AND checkoutIncarnation = ? AND joinID = ?
AND pendingAck = 1 AND unread = 1`, actor, m.Checkout, m.Incarnation, m.Join)
				if err != nil {
					return err
				}
				count += rows[0][0].(int64)
				newest = max(newest, rows[0][1].(int64))
			}
			return nil
		})
	})
	return count, newest, err
}
