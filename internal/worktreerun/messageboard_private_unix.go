//go:build !windows

package worktreerun

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/sneat-dev/wb/internal/worktreesecure"
	"golang.org/x/sys/unix"
)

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
	var stat unix.Stat_t
	statErr := unix.Fstat(fd, &stat)
	if statErr != nil || int(stat.Uid) != os.Geteuid() || stat.Mode&0o177 != 0 || stat.Mode&unix.S_IFMT != unix.S_IFREG ||
		stat.Nlink != 1 || stat.Size > maxPilotConfiguration {
		return nil, errors.Join(fmt.Errorf("shared MessageBoard configuration must be an owner-only regular file"), statErr)
	}
	return readBoundedPilotConfiguration(file)
}

const maxPilotConfiguration = 8 << 10

func readBoundedPilotConfiguration(input io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(input, maxPilotConfiguration+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxPilotConfiguration {
		return nil, fmt.Errorf("shared MessageBoard configuration exceeds its size limit")
	}
	return content, nil
}
