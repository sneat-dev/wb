//go:build !windows

package messageboard

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func preparePrivateFile(dir *os.File, path string) error {
	return checkBoardFiles(dir, filepath.Base(path), unix.O_CREAT)
}

func checkBoardFiles(dir *os.File, name string, createFlag int) error {
	var directory unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &directory); err != nil {
		return err
	}
	if int(directory.Uid) != os.Geteuid() || directory.Mode&0o077 != 0 {
		return ErrDenied
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW|createFlag, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	if err := checkPrivateFile(fd); err != nil {
		return err
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if err := checkPrivateSidecar(dir, name+suffix, nil); err != nil {
			return err
		}
	}
	return nil
}

func checkPrivateSidecar(dir *os.File, name string, afterOpen func()) error {
	parent := int(dir.Fd())
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err == unix.ENOENT {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	if afterOpen != nil {
		afterOpen()
	}
	info, err := privateFileInfo(fd)
	if err != nil || info.Nlink == 1 {
		return err
	}
	if info.Nlink == 0 {
		// SQLite can finish a DELETE-mode transaction and unlink its
		// journal while our descriptor is open. Do not ignore a name
		// that has already been reused for a different file.
		var current unix.Stat_t
		if err := unix.Fstatat(parent, name, &current, unix.AT_SYMLINK_NOFOLLOW); err == unix.ENOENT {
			return nil
		}
	}
	return fmt.Errorf("%w: SQLite sidecar must be a private regular file", ErrDenied)
}

func checkPrivateFile(fd int) error {
	info, err := privateFileInfo(fd)
	if err != nil {
		return err
	}
	if info.Nlink != 1 {
		return fmt.Errorf("%w: SQLite file must be a private regular file", ErrDenied)
	}
	return nil
}

func privateFileInfo(fd int) (unix.Stat_t, error) {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return info, err
	}
	if int(info.Uid) != os.Geteuid() || info.Mode&0o177 != 0 || info.Mode&unix.S_IFMT != unix.S_IFREG {
		return info, fmt.Errorf("%w: SQLite file must be a private regular file", ErrDenied)
	}
	return info, nil
}
