//go:build !windows

package inboxhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktreecollab"
)

func temp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInboxEventsSupplyOnlyFixedContextForTheVerifiedSession(t *testing.T) {
	t.Parallel()
	base := temp(t)
	svc := worktreecollab.Service{Store: worktreecollab.NewStore(filepath.Join(base, ".wb"))}
	record := session.Record{Runtime: "codex", WBSessionID: "caller", NativeHarnessID: "thread"}
	var n int64
	p := ports{
		service:  func(string) (worktreecollab.Service, error) { return svc, nil },
		ancestor: func(string, int) (session.Record, bool) { return record, true },
		cacheDir: func() (string, error) { return base, nil },
		summary: func(_ context.Context, _ worktreecollab.Service, actor string) (int64, int64, error) {
			if actor != "caller" {
				t.Fatal(actor)
			}
			return n, n, nil
		},
	}
	check := func(event string, want int64) {
		t.Helper()
		var b bytes.Buffer
		run(t.Context(), base, strings.NewReader(fmt.Sprintf(`{"hook_event_name":%q,"session_id":"thread","prompt":"sensitive","tool_response":"secret"}`, event)), &b, p)
		if want == 0 {
			if b.Len() != 0 {
				t.Fatal(b.String())
			}
			return
		}
		var out map[string]map[string]string
		if err := json.Unmarshal(b.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		body := out["hookSpecificOutput"]
		if len(out) != 1 || len(body) != 2 || body["hookEventName"] != event || body["additionalContext"] != fmt.Sprintf("WB MessageBoard has %d unread. Run wb msg inbox --unread to review.", want) {
			t.Fatal(out)
		}
	}
	Run(t.Context(), base, strings.NewReader("{"), io.Discard)
	check("Stop", 0)
	check("SessionStart", 0)
	svc.Store.AllowLegacy = true
	check("SessionStart", 0)
	path := filepath.Join(svc.Store.Home, "messageboard", "board.sqlite")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for i, event := range []string{"SessionStart", "UserPromptSubmit", "PostToolUse"} {
		n = int64(i + 1)
		if err := os.WriteFile(path, []byte(event), 0600); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if err := os.WriteFile(path+"-wal", nil, 0600); err != nil {
				t.Fatal(err)
			}
			// Force a distinct modification time even on coarse filesystems.
			if err := os.Chtimes(path+"-wal", time.Time{}, time.Now().Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
		check(event, n)
		check(event, 0)
	}
	n++
	record.NativeHarnessID = "different"
	check("UserPromptSubmit", 0)
	record.NativeHarnessID = ""
	check("PostToolUse", 0)
	record.NativeHarnessID = "thread"
	check("PostToolUse", n)
	record.Runtime = "claude-code"
	record.NativeHarnessID = ""
	n++
	check("PostToolUse", n)
	p.cacheDir = func() (string, error) { return "", os.ErrPermission }
	check("UserPromptSubmit", 0)
	p.cacheDir = func() (string, error) { panic("unavailable") }
	check("UserPromptSubmit", 0)
}

func TestLocalSummaryRefusesMissingOrMismatchedAuthority(t *testing.T) {
	t.Parallel()
	base := temp(t)
	home := filepath.Join(base, ".wb")
	svc := worktreecollab.Service{Store: worktreecollab.NewStore(home)}
	svc.Store.AllowLegacy = true
	svc.Ports.Caller = func() (string, error) { return "bob", nil }
	ctx := t.Context()
	if _, _, err := unread(ctx, svc, "alice"); !errors.Is(err, messageboard.ErrDenied) {
		t.Fatal(err)
	}
	if _, _, err := unread(ctx, svc, "bob"); err == nil {
		t.Fatal("missing board")
	}
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := messageboard.LocalKey(base, true); err != nil {
		t.Fatal(err)
	}
	if count, seq, err := unread(ctx, svc, "bob"); err != nil || count != 0 || seq != 0 {
		t.Fatal(count, seq, err)
	}
	if err := os.Remove(filepath.Join(home, "messageboard", "board.sqlite")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := unread(ctx, svc, "bob"); err == nil {
		t.Fatal("missing database")
	}
}

func TestCacheDeduplicatesConcurrentEventsAndRetriesErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := temp(t)
	var loads, signals atomic.Int32
	read := func() (int64, int64, error) { loads.Add(1); return 1, 3, nil }
	emit := func(int64) error { signals.Add(1); return nil }
	notify(ctx, "relative", "key", 1, true, read, emit)
	notify(ctx, base, "key", 1, true, func() (int64, int64, error) { return 1, 3, os.ErrPermission }, emit)
	notify(ctx, base, "key", 1, true, read, func(int64) error { return io.ErrShortWrite })
	var group sync.WaitGroup
	for range 12 {
		group.Go(func() { notify(ctx, base, "key", 1, true, read, emit) })
	}
	group.Wait()
	notify(ctx, base, "key", 1, true, read, emit)
	if loads.Load() != 2 || signals.Load() != 1 {
		t.Fatal(loads.Load(), signals.Load())
	}
	notify(ctx, base, "key", 2, true, func() (int64, int64, error) { return 1, 2, nil }, emit)
	notify(ctx, base, "key", 2, false, read, emit)
	if signals.Load() != 1 {
		t.Fatal("partial reads must not repeat reminders")
	}
	notify(ctx, base, "peer", 2, true, read, emit)
	if signals.Load() != 2 {
		t.Fatal("sessions should be independent")
	}
}

func TestCacheBoundsAndReplacesDamagedEntries(t *testing.T) {
	t.Parallel()
	base := temp(t)
	dir := filepath.Join(base, "wb", "inbox-hooks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, cacheName)
	for _, raw := range [][]byte{[]byte("broken"), bytes.Repeat([]byte(" "), 70000), []byte("[" + strings.Repeat("{},", maxEntries-1) + "{}]")} {
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		notify(t.Context(), base, "current", 2, true, func() (int64, int64, error) { return 0, 0, nil }, nil)
		data, err := os.ReadFile(path)
		var got []marker
		if err != nil || json.Unmarshal(data, &got) != nil || len(got) > maxEntries || got[len(got)-1].Key != "current" {
			t.Fatal(string(data), err)
		}
	}
}
