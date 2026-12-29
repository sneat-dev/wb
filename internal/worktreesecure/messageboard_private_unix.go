//go:build !windows

package worktreesecure

import (
	"fmt"
	"golang.org/x/sys/unix"
	"os"
)

// RequirePrivatePilotDirectory checks the owner and permissions of a pilot directory.
func RequirePrivatePilotDirectory(path string) error {
	directory, err := OpenAbsoluteDirectoryNoFollow(path, false)
	if err != nil {
		return fmt.Errorf("open isolated MessageBoard directory: %w", err)
	}
	defer func() { _ = directory.Close() }()
	return requirePrivatePilotDirectoryMetadata(directory, path)
}

func requirePrivatePilotDirectoryMetadata(directory *os.File, path string) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(directory.Fd()), &stat); err != nil {
		return err
	}
	if int(stat.Uid) != os.Geteuid() || stat.Mode&0o077 != 0 {
		return fmt.Errorf("isolated MessageBoard directory must be owned by the current user and private: %s", path)
	}
	return nil
}
