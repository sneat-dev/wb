package inboxhook

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/gofrs/flock"
	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

const maxEntries = 256
const cacheName = "recent.json"

type marker struct {
	Key      string
	Stamp    int64
	Notified int64
}

func fingerprint(home, actor string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(home+"\x00"+actor)))
}

// A busy hook never holds up a tool waiting for another process. A failed
// lookup or output leaves the reminder eligible at the next event.
func notify(ctx context.Context, base, key string, stamp int64, fast bool, load func() (int64, int64, error), emit func(int64) error) {
	dir := filepath.Join(base, "wb", "inbox-hooks")
	if !filepath.IsAbs(base) || os.MkdirAll(dir, 0700) != nil || worktreesecure.RequirePrivatePilotDirectory(dir) != nil {
		return
	}
	lock := flock.New(filepath.Join(dir, "lock"))
	if held, err := lock.TryLock(); err != nil || !held {
		return
	}
	defer func() { _ = lock.Unlock() }()
	path := filepath.Join(dir, cacheName)
	var entries []marker
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() <= 64<<10 {
		raw, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(raw, &entries) != nil || len(entries) > maxEntries {
			entries = nil
		}
	}
	next := marker{Key: key, Stamp: stamp}
	i := slices.IndexFunc(entries, func(m marker) bool { return m.Key == key })
	if i >= 0 {
		if fast && entries[i].Stamp == stamp {
			return
		}
		next.Notified = entries[i].Notified
	}
	count, seq, err := load()
	if err != nil || ctx.Err() != nil {
		return
	}
	if count > 0 && seq > next.Notified {
		if emit(count) != nil {
			return
		}
		next.Notified = seq
	}
	if i >= 0 {
		if entries[i] == next {
			return
		}
		entries = slices.Delete(entries, i, i+1)
	}
	entries = append(entries, next)
	raw, _ := json.Marshal(entries[max(0, len(entries)-maxEntries):])
	// The cache is disposable. A failed publication can repeat a reminder.
	_ = filewrite.WriteBytesAtomic(dir, cacheName, raw, 0600)
}
