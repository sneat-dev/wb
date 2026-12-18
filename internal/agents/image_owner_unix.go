//go:build !windows

package agents

import (
	"os"
	"syscall"
)

// fileOwnedByCurrentUser reports whether this user owns the file.
func fileOwnedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}
