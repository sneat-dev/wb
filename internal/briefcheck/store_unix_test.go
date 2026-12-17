//go:build unix

package briefcheck

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStoreRefusesADirectoryOrFileAnotherUserOwns(t *testing.T) {
	t.Parallel()
	other := &syscall.Stat_t{Uid: uint32(os.Getuid() + 1)}
	for name, store := range map[string]Store{
		"directory": {Dir: t.TempDir(), lstat: func(string) (os.FileInfo, error) { return fakeInfo{mode: os.ModeDir | 0o700, sys: other}, nil }},
		"file":      {Dir: t.TempDir(), open: storeOpening(&fakeFile{mode: 0o600, sys: other})},
	} {
		if err := store.Append(sampleCheck("x", time.Now())); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}
