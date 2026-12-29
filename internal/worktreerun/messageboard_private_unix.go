//go:build !windows

package worktreerun

import (
	"fmt"
	"os"

	"github.com/sneat-dev/wb/internal/worktreesecure"
	"golang.org/x/sys/unix"
)

func requirePrivatePilotDirectory(path string) error {
	directory, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(path, false)
	if err != nil {
		return fmt.Errorf("open isolated MessageBoard directory: %w", err)
	}
	defer func() { _ = directory.Close() }()
	var stat unix.Stat_t
	if err := unix.Fstat(int(directory.Fd()), &stat); err != nil {
		return err
	}
	if int(stat.Uid) != os.Geteuid() || stat.Mode&0o077 != 0 {
		return fmt.Errorf("isolated MessageBoard directory must be owned by the current user and private: %s", path)
	}
	return nil
}
