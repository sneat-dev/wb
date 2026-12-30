package messageboard

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dal-go/dalgo/dal"
)

const maxEntryChargeKiB = 4 // entry plus its two prepaid read and ack receipts

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func NewKey() string { return rand.Text() }

func validID(s string) bool {
	return s != "" && len(s) <= 128 && strings.IndexFunc(s, func(r rune) bool {
		return r < 33 || r > 126
	}) == -1
}

func validateMessage(actor, key, body string) error {
	if !validID(actor) || !validID(key) || len(body) > MaxBody || !utf8.ValidString(body) || strings.TrimSpace(body) == "" {
		return fmt.Errorf("%w: require a session, a bounded key and up to 64 KiB of UTF-8 message text", ErrUsage)
	}
	return nil
}

func (b *Board) Send(ctx context.Context, actor string, req SendRequest) (Receipt, error) {
	if req.Key == "" {
		req.Key = NewKey()
	}
	receipt := Receipt{Key: req.Key}
	if err := validateMessage(actor, req.Key, req.Body); err != nil {
		return receipt, err
	}
	direct := req.Session != ""
	if direct && (!validID(req.Session) || req.Session == actor || req.Worktree != "") ||
		!direct && (req.Worktree == "" || req.AboutWorktree != "") {
		return receipt, fmt.Errorf("%w: choose one joined session or one worktree audience", ErrUsage)
	}
	selector := req.Worktree
	kind := "broadcast"
	if direct {
		kind = "peer"
		selector = req.AboutWorktree
		if selector == "" {
			var err error
			selector, err = b.commonCheckout(ctx, actor, req.Session, req.Key)
			if err != nil {
				return receipt, err
			}
		}
	}
	err := b.authority.Lock(ctx, selector, func(roster Roster) error {
		if !validID(roster.Incarnation) || !validID(roster.CheckoutID) || !validID(roster.Members[actor]) {
			return ErrDenied
		}
		return b.withReadwrite(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			request := outgoing{key: req.Key, kind: kind, author: actor, body: req.Body, roster: roster, local: b.local}
			request.input = requestFingerprint(req.Session, kind, req.Body, roster.Incarnation, req.AboutWorktree != "")
			previous, found, err := request.replay(ctx, tx)
			if err != nil {
				return err
			}
			if found {
				receipt = previous
				return nil
			}
			request.members, err = audience(roster, actor, req.Session)
			if err != nil {
				return err
			}
			receipt, err = request.commit(ctx, tx, time.Now().UTC())
			return err
		})
	})
	if err != nil {
		return Receipt{Key: req.Key}, err
	}
	return receipt, nil
}

func requestFingerprint(target, kind, body, checkout string, explicit bool) string {
	return digest(fmt.Sprintf("%q %q %q %q %t", target, kind, body, checkout, explicit))
}

func (b *Board) commonCheckout(ctx context.Context, actor, recipient, key string) (string, error) {
	joined, err := b.authority.Joined(ctx, actor)
	if err != nil {
		return "", err
	}
	if len(joined) > maxParticipants {
		return "", ErrResync
	}
	var candidates, retries []string
	for _, checkout := range joined {
		err := b.authority.Lock(ctx, checkout, func(roster Roster) error {
			if !validID(roster.Members[actor]) {
				return nil
			}
			rows, err := query(ctx, b.db, `SELECT actorID FROM workbenchRequests
WHERE checkoutIncarnation = ? AND legacyKeyDigest = ?`, roster.Incarnation, digest(key))
			if err != nil {
				return err
			}
			if len(rows) != 0 && rows[0][0] == actor {
				retries = append(retries, checkout)
			}
			if validID(roster.Members[recipient]) {
				candidates = append(candidates, checkout)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	if len(retries) == 1 {
		return retries[0], nil
	}
	if len(retries) != 0 || len(candidates) != 1 {
		return "", fmt.Errorf("%w: select one shared checkout with --about-worktree", ErrDenied)
	}
	return candidates[0], nil
}

func audience(roster Roster, author, session string) ([]Member, error) {
	ids := []string{author}
	if session != "" {
		ids = append(ids, session)
	} else {
		for id := range roster.Members {
			if id != author {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) < 2 || len(ids) > maxParticipants {
		return nil, ErrCapacity
	}
	slices.Sort(ids)
	members := make([]Member, 0, len(ids))
	for _, id := range ids {
		join := roster.Members[id]
		if !validID(id) || !validID(join) {
			return nil, ErrDenied
		}
		members = append(members, Member{Actor: id, Join: join})
	}
	return members, nil
}

type outgoing struct {
	key, kind, author, body, thread, input string
	roster                                 Roster
	members                                []Member
	local                                  bool
}

func (req outgoing) legacy() bool { return req.kind == "peer" || req.kind == "broadcast" }

func (req outgoing) requestID() string {
	namespace := ""
	if req.legacy() {
		namespace = req.roster.Incarnation
	}
	return digest(fmt.Sprintf("%q %q %q %q", namespace, req.author, req.kind, req.key))
}

func (req outgoing) replay(ctx context.Context, tx dal.ReadSession) (Receipt, bool, error) {
	text := "SELECT actorID, operation, inputDigest, result FROM workbenchRequests WHERE requestID = ?"
	args := []any{req.requestID()}
	if req.legacy() {
		text = `SELECT actorID, operation, inputDigest, result FROM workbenchRequests
WHERE checkoutIncarnation = ? AND legacyKeyDigest = ?`
		args = []any{req.roster.Incarnation, digest(req.key)}
	}
	rows, err := query(ctx, tx, text, args...)
	if err != nil || len(rows) == 0 {
		return Receipt{}, false, err
	}
	row := rows[0]
	operation := row[1].(string)
	if row[0] != req.author || strings.TrimPrefix(operation, expiredOperationPrefix) != req.kind || row[2] != req.input {
		return Receipt{}, false, ErrConflict
	}
	if operation != req.kind {
		return Receipt{}, false, fmt.Errorf("%w: original message expired", ErrDenied)
	}
	data, err := readMessage(ctx, tx, row[3].(string))
	if err != nil {
		return Receipt{}, false, err
	}
	if !hasAccess(data, req.roster, req.author) {
		return Receipt{}, false, ErrDenied
	}
	result := req.receipt(data)
	result.Replay = true
	return result, true, nil
}

func (req outgoing) receipt(message Message) Receipt {
	receipt := Receipt{ID: message.ID, Digest: digest(message.Body), Key: req.key}
	for _, member := range message.Audience {
		if member.Actor != req.author {
			receipt.Recipients = append(receipt.Recipients, member.Actor)
		}
	}
	return receipt
}

func (req outgoing) commit(ctx context.Context, tx dal.ReadwriteTransaction, now time.Time) (Receipt, error) {
	msg := Message{ID: NewKey(), Thread: req.thread, Kind: req.kind, Author: req.author, Checkout: req.roster.CheckoutID,
		At: now, Audience: req.members, Incarnation: req.roster.Incarnation, Revision: req.roster.Revision}
	if msg.Thread == "" {
		msg.Thread = msg.ID
	}
	metadata, err := json.Marshal(messageRecord{Schema: 1, Message: msg, Revision: msg.Revision})
	if err != nil {
		return Receipt{}, err
	}
	if len(metadata)+len(req.body) > 96<<10 {
		return Receipt{}, ErrCapacity
	}
	charge := messageCharge(len(metadata)+len(req.body), len(req.members)) + 1
	if err := reserve(ctx, tx, req.author, now, charge, req.local); err != nil {
		return Receipt{}, err
	}
	if err := req.verifyLimits(ctx, tx); err != nil {
		return Receipt{}, err
	}
	if err := put(ctx, tx, "workbenchMessages", msg.ID, fields{
		"checkoutID": msg.Checkout, "checkoutIncarnation": msg.Incarnation, "body": req.body, "value": string(metadata),
	}); err != nil {
		return Receipt{}, err
	}
	for _, member := range req.members {
		if err := putEntry(ctx, tx, msg, member); err != nil {
			return Receipt{}, err
		}
	}
	data := fields{"actorID": req.author, "operation": req.kind, "inputDigest": req.input,
		"result": msg.ID, "checkoutIncarnation": msg.Incarnation, "at": now.Format(time.RFC3339Nano)}
	if req.legacy() {
		data["legacyKeyDigest"] = digest(req.key)
	}
	if err := put(ctx, tx, "workbenchRequests", req.requestID(), data); err != nil {
		return Receipt{}, err
	}
	msg.Body = req.body
	return req.receipt(msg), nil
}

func messageCharge(bytes, entries int) int {
	return (bytes+1023)/1024 + entries*maxEntryChargeKiB
}

func allowanceSlice(actor string) int {
	sum := sha256.Sum256([]byte(actor))
	return int(sum[0] & 15)
}

func reserve(ctx context.Context, tx dal.ReadwriteTransaction, actor string, now time.Time, charge int, local bool) error {
	rows, err := query(ctx, tx, `UPDATE workbenchAllowances SET chargedKiB = chargedKiB + ?, posts = posts + 1
WHERE sliceID = ? AND (? OR started > ?) AND chargedKiB + ? <= 131072 AND posts < 6250
RETURNING posts`, charge, allowanceSlice(actor), local, now.Add(-30*24*time.Hour).Unix(), charge)
	if err != nil {
		return err
	}
	if len(rows) != 1 {
		return ErrCapacity
	}
	return nil
}

func (req outgoing) verifyLimits(ctx context.Context, tx dal.ReadSession) error {
	if req.legacy() {
		count, err := query(ctx, tx, `SELECT count(*) FROM workbenchRequests
WHERE checkoutIncarnation = ? AND operation IN ('peer','broadcast')`, req.roster.Incarnation)
		if err != nil {
			return err
		}
		if count[0][0].(int64) >= 4096 {
			return ErrCapacity
		}
	}
	for _, member := range req.members {
		if member.Actor == req.author {
			continue
		}
		count, err := query(ctx, tx, `SELECT count(*) FROM workbenchEntries
WHERE actorID = ? AND checkoutIncarnation = ? AND joinID = ? AND pendingAck = 1`, member.Actor, req.roster.Incarnation, member.Join)
		if err != nil {
			return err
		}
		if count[0][0].(int64) >= 128 {
			return ErrCapacity
		}
	}
	return nil
}

func putEntry(ctx context.Context, tx dal.ReadwriteTransaction, msg Message, member Member) error {
	rows, err := query(ctx, tx, `INSERT INTO workbenchActors(actorID,lastSeq) VALUES(?,1)
ON CONFLICT(actorID) DO UPDATE SET lastSeq = lastSeq + 1 RETURNING lastSeq`, member.Actor)
	if err != nil {
		return err
	}
	if len(rows) != 1 {
		return ErrUnavailable
	}
	pending := 0
	if member.Actor != msg.Author {
		pending = 1
	}
	return put(ctx, tx, "workbenchEntries", []string{member.Actor, msg.ID}, fields{
		"seq": rows[0][0], "thread": msg.Thread, "checkoutID": msg.Checkout, "checkoutIncarnation": msg.Incarnation,
		"joinID": member.Join, "pendingAck": pending, "unread": pending,
	})
}

type messageRecord struct {
	Schema   int     `json:"schema"`
	Message  Message `json:"value"`
	Revision uint64  `json:"revision"`
}

func readMessage(ctx context.Context, tx dal.ReadSession, id string) (Message, error) {
	rows, err := query(ctx, tx, `SELECT value, body, checkoutIncarnation FROM workbenchMessages WHERE messageID = ?`, id)
	if err != nil {
		return Message{}, err
	}
	if len(rows) != 1 {
		return Message{}, ErrDenied
	}
	return decodeMessage(rows[0])
}

func decodeMessage(row []any) (Message, error) {
	var record messageRecord
	if err := json.Unmarshal([]byte(row[0].(string)), &record); err != nil {
		return Message{}, err
	}
	if record.Schema != 1 {
		return Message{}, ErrUnavailable
	}
	message := record.Message
	message.Body, message.Incarnation, message.Revision = row[1].(string), row[2].(string), record.Revision
	return message, nil
}

func hasAccess(m Message, roster Roster, actor string) bool {
	return m.Checkout == roster.CheckoutID && m.Incarnation == roster.Incarnation &&
		slices.ContainsFunc(m.Audience, func(member Member) bool {
			return member.Actor == actor && member.Join == roster.Members[actor]
		})
}

func (b *Board) Reply(ctx context.Context, actor, thread, key, body string) (Receipt, error) {
	if key == "" {
		key = NewKey()
	}
	receipt := Receipt{Key: key}
	if err := validateMessage(actor, key, body); err != nil {
		return receipt, err
	}
	root, err := b.myMessage(ctx, actor, thread)
	if err != nil {
		return receipt, err
	}
	if root.Thread != thread {
		return receipt, ErrDenied
	}
	err = b.authority.Lock(ctx, root.Checkout, func(roster Roster) error {
		if !hasAccess(root, roster, actor) {
			return ErrDenied
		}
		return b.withReadwrite(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			req := outgoing{key: key, kind: "reply", author: actor, body: body, thread: thread, roster: roster, members: root.Audience, local: b.local,
				input: requestFingerprint(thread, "reply", body, root.Incarnation, false)}
			previous, found, err := req.replay(ctx, tx)
			if err != nil {
				return err
			}
			if found {
				receipt = previous
				return nil
			}
			if b.local {
				if _, err := readMessage(ctx, tx, thread); err != nil {
					return err
				}
			}
			for _, m := range root.Audience {
				if roster.Members[m.Actor] != m.Join {
					return fmt.Errorf("%w: original audience changed", ErrConflict)
				}
			}
			receipt, err = req.commit(ctx, tx, time.Now().UTC())
			return err
		})
	})
	if err != nil {
		return Receipt{Key: key}, err
	}
	return receipt, nil
}

func (b *Board) myMessage(ctx context.Context, actor, id string) (Message, error) {
	if !validID(actor) || !validID(id) {
		return Message{}, ErrUsage
	}
	rows, err := query(ctx, b.db, `SELECT m.value, m.body, m.checkoutIncarnation
FROM workbenchEntries e JOIN workbenchMessages m USING(messageID)
WHERE e.actorID = ? AND e.messageID = ?`, actor, id)
	if err != nil {
		return Message{}, err
	}
	if len(rows) != 1 {
		return Message{}, ErrDenied
	}
	return decodeMessage(rows[0])
}
