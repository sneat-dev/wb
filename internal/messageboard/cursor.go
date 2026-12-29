package messageboard

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"time"
)

type membership struct {
	Checkout, Incarnation, Join string
	Epoch                       uint64
	notice                      OwnerNotice
}

type streamCursor struct {
	Actor                    string
	Worktree, Thread, Search string
	Inbox, Unread            bool
	Page                     bool
	High, Last               int64
	Memberships              []membership
	Expires                  int64
}

func cursorCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrUsage
	}
	// AES accepts the exact 256-bit length validated above.
	block, _ := aes.NewCipher(key)
	return cipher.NewGCMWithRandomNonce(block)
}

func (b *Board) encodeCursor(c streamCursor) string {
	c.Expires = time.Now().Add(24 * time.Hour).Unix()
	// streamCursor contains only JSON primitives and lists of primitive fields.
	payload, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b.cursor.Seal(nil, nil, payload, []byte(b.path)))
}

func (b *Board) decodeCursor(actor, raw string, page bool) (streamCursor, error) {
	var c streamCursor
	if len(raw) > 32768 {
		return c, ErrResync
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return c, ErrResync
	}
	plain, err := b.cursor.Open(nil, nil, payload, []byte(b.path))
	if err != nil || json.Unmarshal(plain, &c) != nil || c.Actor != actor || c.Page != page || c.Expires <= time.Now().Unix() {
		return streamCursor{}, ErrResync
	}
	return c, nil
}
