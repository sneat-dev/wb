package worktreeclaims

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// Opus m10: a different brief for a run that already archived one is
// refused while preparing options, before any worktree or claim mutation.
func TestPrepareOptionsRefusesADifferentBriefForAnExistingRunBeforeMutation(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	archived := map[string][]byte{BriefArchiveName: []byte("first brief\n")}
	ports := OptionsPorts{
		Root:             func(string) (string, error) { return t.TempDir(), nil },
		ValidateIdentity: func(ExecutionIdentity) error { return nil },
		OpenRun: func(string, string, string, bool) (*os.File, string, error) {
			dir, err := os.Open(runDir)
			return dir, runDir, err
		},
		ReadBytesAt: func(_ *os.File, name string) ([]byte, error) {
			if contents, ok := archived[name]; ok {
				return contents, nil
			}
			return nil, os.ErrNotExist
		},
		ReadJSONAt:       func(*os.File, string, any) error { return os.ErrNotExist },
		OpenPrivateChild: func(*os.File, string, bool) (*os.File, error) { return nil, os.ErrNotExist },
	}
	options := Options{Model: "m", EffortID: "e", RunID: "r"}
	options.Brief = []byte("second brief\n")
	if _, err := ports.PrepareOptions("", "task", options); err == nil || !strings.Contains(err.Error(), "already bound to a different brief") {
		t.Fatalf("different brief: err = %v", err)
	}
	options.Brief = []byte("first brief\n")
	if _, err := ports.PrepareOptions("", "task", options); err != nil {
		t.Fatalf("same brief: %v", err)
	}
	options.Brief = nil
	if _, err := ports.PrepareOptions("", "task", options); err != nil {
		t.Fatalf("no brief: %v", err)
	}
}

func TestCorroborateExistingRunBriefAcceptsANewRunAndReportsUnreadableState(t *testing.T) {
	t.Parallel()
	brief := Options{Brief: []byte("brief")}
	absent := OptionsPorts{OpenRun: func(string, string, string, bool) (*os.File, string, error) { return nil, "", os.ErrNotExist }}
	if err := absent.CorroborateExistingRunBrief("h", "e", "r", brief); err != nil {
		t.Fatalf("new run: %v", err)
	}
	broken := OptionsPorts{OpenRun: func(string, string, string, bool) (*os.File, string, error) { return nil, "", errors.New("denied") }}
	if err := broken.CorroborateExistingRunBrief("h", "e", "r", brief); err == nil || !strings.Contains(err.Error(), "inspect existing work-log run before mutation: denied") {
		t.Fatalf("open: %v", err)
	}
	runDir := t.TempDir()
	open := func(string, string, string, bool) (*os.File, string, error) {
		dir, err := os.Open(runDir)
		return dir, runDir, err
	}
	unbriefed := OptionsPorts{OpenRun: open, ReadBytesAt: func(*os.File, string) ([]byte, error) { return nil, os.ErrNotExist }}
	if err := unbriefed.CorroborateExistingRunBrief("h", "e", "r", brief); err != nil {
		t.Fatalf("run without a brief: %v", err)
	}
	unreadable := OptionsPorts{OpenRun: open, ReadBytesAt: func(*os.File, string) ([]byte, error) { return nil, errors.New("io") }}
	if err := unreadable.CorroborateExistingRunBrief("h", "e", "r", brief); err == nil || !strings.Contains(err.Error(), "inspect existing brief: io") {
		t.Fatalf("unreadable: %v", err)
	}
}
