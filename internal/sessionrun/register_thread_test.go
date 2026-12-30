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
	thread := "thread-one"
	deps.Getenv = func(k string) string {
		if k != "CODEX_THREAD_ID" {
			t.Fatal(k)
		}
		return thread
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
