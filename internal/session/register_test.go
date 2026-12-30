package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Register with no Machine set must resolve and fill it from the real
// hostname (os.Hostname always succeeds under the unit tier; no process is
// started).
func TestRegisterFillsMachineFromHostname(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	record, err := Register(dir, Record{PID: 4242})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	wantHostname, err := os.Hostname()
	if err != nil {
		t.Skipf("os.Hostname unavailable in this environment: %v", err)
	}
	if record.Machine != wantHostname {
		t.Fatalf("record.Machine = %q, want hostname %q", record.Machine, wantHostname)
	}
}

func TestCodexThreadsCannotRaceToRebindAnInbox(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	req := Record{PID: os.Getpid(), Runtime: "codex"}
	if _, err := RegisterWithThread(filepath.Join(dir, "missing\x00"), req, "one"); err == nil {
		t.Fatal("invalid folder")
	}
	bad := filepath.Join(t.TempDir(), "sessions")
	// A directory can itself be flocked on macOS. A circular link
	// reliably causes the open to fail on hosts supporting symlinks.
	lockPath := bad + ".codex-register.lock"
	if err := os.Symlink(lockPath, lockPath); err == nil {
		if _, err := RegisterWithThread(bad, req, "one"); err == nil {
			t.Fatal("lock failure ignored")
		}
	}
	if _, known := processStartTime(req.PID); !known {
		t.Skip("no native process generation")
	}
	start := make(chan struct{})
	type result struct {
		record Record
		err    error
	}
	results := make(chan result, 8)
	for i := range cap(results) {
		go func() {
			<-start
			r, err := RegisterWithThread(dir, req, fmt.Sprintf("thread-%d", i))
			results <- result{r, err}
		}()
	}
	close(start)
	var first Record
	for range cap(results) {
		got := <-results
		if got.err != nil || got.record.NativeHarnessID == "" {
			t.Fatal(got)
		}
		if first.WBSessionID == "" {
			first = got.record
		}
		if first.WBSessionID != got.record.WBSessionID || first.NativeHarnessID != got.record.NativeHarnessID {
			t.Fatal("concurrent rebind", first, got)
		}
	}
}

func TestCodexExplicitBindingCannotTakeOverAnotherThreadsInbox(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	req := Record{PID: os.Getpid(), Runtime: "codex"}
	first, err := Register(dir, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.ProcessStartedAt.IsZero() {
		t.Skip("no native process generation")
	}
	req.NativeHarnessID = "thread-a"
	bound, err := Register(dir, req)
	if err != nil || bound.WBSessionID != first.WBSessionID || bound.NativeHarnessID != "thread-a" {
		t.Fatal(bound, err)
	}
	for _, id := range []string{"", bound.WBSessionID} {
		req.NativeHarnessID = "thread-b"
		req.WBSessionID = id
		if _, err := Register(dir, req); err == nil {
			t.Fatal("cross-thread rebind")
		}
	}
	live, ok := Lookup(dir, req.PID)
	if !ok || live.NativeHarnessID != "thread-a" || live.WBSessionID != first.WBSessionID {
		t.Fatal(live)
	}
	req.WBSessionID = "separate"
	if newSession, err := Register(dir, req); err != nil || newSession.NativeHarnessID != "thread-b" || newSession.WBSessionID != "separate" {
		t.Fatal(newSession, err)
	}
}
