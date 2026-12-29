//go:build !windows

package worktreerun

import (
	"fmt"
	"io"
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

func readSharedPilotConfiguration(root, name string) ([]byte, error) {
	directory, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(root, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = directory.Close() }()
	fd, err := unix.Openat(int(directory.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open private shared MessageBoard configuration: %w", err)
	}
	file := os.NewFile(uintptr(fd), "shared MessageBoard configuration")
	defer func() { _ = file.Close() }()
	const maxConfiguration = 8 << 10
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, err
	}
	if int(stat.Uid) != os.Geteuid() || stat.Mode&0o177 != 0 || stat.Mode&unix.S_IFMT != unix.S_IFREG ||
		stat.Nlink != 1 || stat.Size > maxConfiguration {
		return nil, fmt.Errorf("shared MessageBoard configuration must be an owner-only regular file")
	}
	bytes, err := io.ReadAll(io.LimitReader(file, maxConfiguration+1))
	if err != nil {
		return nil, err
	}
	if len(bytes) > maxConfiguration {
		return nil, fmt.Errorf("shared MessageBoard configuration exceeds its size limit")
	}
	return bytes, nil
}
