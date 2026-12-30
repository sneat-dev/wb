package daemonhost

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/filewrite"
)

func TestHubPepperFailureStagesKeepActualReadAndPrivateModes(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"mkdir", "write"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			directory := filepath.Join(t.TempDir(), "private-state")
			sentinel := errors.New(stage + " refused")
			mkdirCalls, writeCalls := 0, 0
			mkdir := func(path string, mode os.FileMode) error {
				mkdirCalls++
				if path != directory || mode != 0700 {
					t.Fatalf("mkdir=%q,%o", path, mode)
				}
				if stage == "mkdir" {
					return sentinel
				}
				return os.MkdirAll(path, mode)
			}
			write := func(path string, payload []byte, mode os.FileMode) error {
				writeCalls++
				if path != filepath.Join(directory, "pepper") || mode != 0600 || len(payload) != hubPepperBytes {
					t.Fatalf("write=%q,%o,bytes%d", path, mode, len(payload))
				}
				info, err := os.Stat(directory)
				if err != nil || info.Mode().Perm() != 0700 {
					t.Fatalf("real directory=%v,%v", info, err)
				}
				return sentinel
			}
			pepper, err := hubPepperWithEffects(directory, mkdir, write)
			if pepper != nil || !errors.Is(err, sentinel) {
				t.Fatalf("%s pepper=%v,error=%v", stage, pepper, err)
			}
			wantWrites := 1
			if stage == "mkdir" {
				wantWrites = 0
			}
			if mkdirCalls != 1 || writeCalls != wantWrites {
				t.Fatalf("stages mkdir%d/write%d", mkdirCalls, writeCalls)
			}
			if _, err := os.Stat(filepath.Join(directory, "pepper")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failure persisted pepper:%v", err)
			}
		})
	}
}

func TestHubPepperKeepsTheOneThatAnotherDaemonPublishedFirst(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		winner string
		want   string
	}{
		{"complete", strings.Repeat("w", hubPepperBytes), ""},
		{"damaged", "short", "restore it from a backup"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			path := filepath.Join(directory, "pepper")
			pepper, err := hubPepperWithEffects(directory, os.MkdirAll, func(path string, payload []byte, mode os.FileMode) error {
				if err := os.WriteFile(path, []byte(test.winner), 0o600); err != nil {
					t.Fatal(err)
				}
				return filewrite.PublishNewPath(path, payload, mode, nil)
			})
			if test.want == "" && (err != nil || string(pepper) != test.winner) {
				t.Fatalf("pepper = %q, %v; want the published one", pepper, err)
			}
			if test.want != "" && (pepper != nil || err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Fatalf("pepper = %q, %v; want %q", pepper, err, test.want)
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != test.winner {
				t.Fatalf("published pepper was replaced: %q, %v", raw, err)
			}
		})
	}
}

func TestHubPepperIsPublishedOnceAndPrivately(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "hub")
	first, err := hubPepper(directory)
	if err != nil || len(first) != hubPepperBytes {
		t.Fatalf("new pepper = %d bytes, %v", len(first), err)
	}
	again, err := hubPepper(directory)
	if err != nil || !bytes.Equal(again, first) {
		t.Fatalf("pepper changed across a restart: %v", err)
	}
	info, err := os.Stat(filepath.Join(directory, "pepper"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("pepper mode = %v, %v; want 0600", info, err)
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 1 {
		t.Fatalf("hub state = %v, %v; want only the pepper", entries, err)
	}
}

func TestMachineNameObservedHostnameFailuresPreserveRefusal(t *testing.T) {
	t.Parallel()
	// These explicitly simulate failed/empty observations, not native OS failure.
	for _, value := range []string{"error", "empty", "whitespace"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			calls := 0
			name, err := localMachineName(filepath.Join(t.TempDir(), "absent.yaml"), func() (string, error) {
				calls++
				switch value {
				case "error":
					return "", errors.New("hostname refused")
				case "whitespace":
					return "\t ", nil
				}
				return "", nil
			})
			if name != "" || err == nil || !strings.Contains(err.Error(), "hub machine name could not be resolved; set remote.machine in wb.yaml") || calls != 1 {
				t.Fatalf("observed name=%q,error=%v,calls%d", name, err, calls)
			}
		})
	}
}
