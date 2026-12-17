//go:build !unix

package briefcheck

import (
	"fmt"
	"os"
)

// openNoFollow refuses a store file that is a symlink. Without O_NOFOLLOW
// the check precedes the open; the store directory is already private.
func openNoFollow(path string, flag int) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a symlink; refusing it", path)
	}
	return os.OpenFile(path, flag, 0o600)
}

// ownerUID reports no owner: this platform has no numeric file owner.
func ownerUID(os.FileInfo) (int, bool) { return 0, false }
