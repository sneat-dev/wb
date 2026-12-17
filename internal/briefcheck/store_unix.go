//go:build unix

package briefcheck

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// openNoFollow opens the store file without following a final symlink.
func openNoFollow(path string, flag int) (*os.File, error) {
	file, err := os.OpenFile(path, flag|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s is a symlink; refusing it", path)
	}
	return file, err
}

// ownerUID is the user owning a file, when the platform reports one.
func ownerUID(info os.FileInfo) (int, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(stat.Uid), true
}
