//go:build e2e && !windows

package worktreerun

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func TestE2EPilotPeerGoneProvesTheExactExitedProcessGeneration(t *testing.T) {
	t.Parallel()
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	directory := filepath.Join(t.TempDir(), "sessions")
	record, err := session.Register(directory, session.Record{PID: child.Process.Pid, WBSessionID: "pilot-target"})
	if err != nil || record.ProcessStartedAt.IsZero() {
		t.Fatalf("native generation not available for live child: %v", err)
	}
	fence := worktrees.PilotSessionGeneration(record.WBSessionID, record)
	if worktrees.PilotPeerGone(record.WBSessionID, fence) {
		t.Fatal("live child qualified for removal")
	}
	reused := record
	reused.ProcessStartedAt = reused.ProcessStartedAt.Add(-time.Millisecond)
	if !worktrees.PilotPeerGone(reused.WBSessionID, worktrees.PilotSessionGeneration(reused.WBSessionID, reused)) {
		t.Fatal("the current live generation did not prove the older generation gone")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	if removed, err := session.Prune(directory); err != nil || removed != 1 {
		t.Fatalf("prune removed %d registrations, err=%v", removed, err)
	}
	if _, found := session.LookupByWBSessionID(directory, record.WBSessionID); found {
		t.Fatal("dead registration remained after pruning")
	}
	if !worktrees.PilotPeerGone(record.WBSessionID, fence) {
		t.Fatal("private member fence did not prove exact exited child after pruning")
	}
	for _, fixture := range []struct{ id, proof string }{
		{record.WBSessionID, "unrelated"},
		{record.WBSessionID, "proc:0:1:invalid"},
		{record.WBSessionID, "proc:1:0:invalid"},
		{"unrelated-session", fence},
	} {
		if worktrees.PilotPeerGone(fixture.id, fixture.proof) {
			t.Fatalf("unrelated fence matched exited child: %+v", fixture)
		}
	}
}
