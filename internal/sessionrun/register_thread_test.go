package sessionrun

import (
	"github.com/sneat-dev/wb/internal/session"
	"os"
	"testing"
)

func TestFreshCodexRegistrationBindsOneNativeThread(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	deps := DefaultRegisterDependencies()
	deps.CurrentPID = func() int { return -1 }
	deps.Directory = func(string) (string, error) { return dir, nil }
	// Exercise the real CLI binding before simulating distinct chat IDs.
	if _, err := deps.Register(t.TempDir(), session.Record{PID: os.Getpid(), Runtime: "codex"}); err != nil {
		t.Fatal(err)
	}
	thread := "thread-one"
	deps.Register = func(dir string, r session.Record) (session.Record, error) {
		return session.RegisterWithThread(dir, r, thread)
	}
	register := NewRegister(deps)
	request := RegisterRequest{Record: session.Record{PID: os.Getpid(), Runtime: "codex"}}
	first, err := register.Register(t.Context(), request)
	if err != nil || first.NativeHarnessID != thread {
		t.Fatal(first, err)
	}
	if first.ProcessStartedAt.IsZero() {
		t.Skip("no native process generation")
	}
	thread = "thread-two"
	second, err := register.Register(t.Context(), request)
	if err != nil || second.WBSessionID != first.WBSessionID || second.NativeHarnessID != first.NativeHarnessID {
		t.Fatal(second, err)
	}
}
