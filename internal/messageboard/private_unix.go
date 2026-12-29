//go:build !windows

package messageboard

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func preparePrivateFile(dir *os.File, path string) error {
	var directory unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &directory); err != nil {
		return err
	}
	if int(directory.Uid) != os.Geteuid() || directory.Mode&0o077 != 0 {
		return ErrDenied
	}
	name := filepath.Base(path)
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_CREAT, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	if err := checkPrivateFile(fd); err != nil {
		return err
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		sidecar, err := unix.Openat(int(dir.Fd()), name+suffix, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		if err == unix.ENOENT {
			continue
		}
		if err != nil {
			return err
		}
		err = checkPrivateFile(sidecar)
		_ = unix.Close(sidecar)
		if err != nil {
			return err
		}
	}
	return nil
}

func checkPrivateFile(fd int) error {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return err
	}
	if int(info.Uid) != os.Geteuid() || info.Mode&0o177 != 0 || info.Mode&unix.S_IFMT != unix.S_IFREG || info.Nlink != 1 {
		return fmt.Errorf("%w: SQLite file must be a private regular file", ErrDenied)
	}
	return nil
}
