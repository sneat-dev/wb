package worktrees

import (
	"context"
	"io"
	"os"

	unix "github.com/sneat-dev/wb/internal/unixcompat"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

// Private operation-local I/O boundaries let native fixtures prove refusal and
// recovery when a real filesystem operation fails. Defaults retain the same
// descriptor custody; there is no alternate production repair policy.
type missingRegistrationIO struct {
	resolve       func(string) (wbhome.Resolution, error)
	openParent    func(string, bool) (*os.File, error)
	openDirectory func(int, string, string, string) (*os.File, error)
	readNames     func(*os.File) ([]string, error)
	identity      func(int, string) (worktreesecure.DirectoryIdentity, error)
	readPointer   func(*os.File, string) ([]byte, error)
	snapshot      func(*os.File) (missingRegistrationSnapshot, error)
	privateChild  func(*os.File, string, bool) (*os.File, error)
	sync          func(*os.File) error
	move          func(*os.File, string, *os.File, string, *os.File, func() error) (*os.File, error)
	absentAt      func(int, string) (bool, error)
	indexGit      func(context.Context, string, ...string) (string, error)
}

func (ports missingRegistrationIO) defaults() missingRegistrationIO {
	if ports.resolve == nil {
		ports.resolve = wbhome.Resolve
	}
	if ports.openParent == nil {
		ports.openParent = openAbsoluteDirectoryNoFollow
	}
	if ports.openDirectory == nil {
		ports.openDirectory = worktreesecure.OpenDirectoryAtNoFollow
	}
	if ports.readNames == nil {
		ports.readNames = func(f *os.File) ([]string, error) { return f.Readdirnames(-1) }
	}
	if ports.identity == nil {
		ports.identity = worktreesecure.IdentityAt
	}
	if ports.readPointer == nil {
		ports.readPointer = readBytesAt
	}
	if ports.snapshot == nil {
		ports.snapshot = readMissingRegistrationSnapshot
	}
	if ports.privateChild == nil {
		ports.privateChild = openPrivateChild
	}
	if ports.sync == nil {
		ports.sync = func(f *os.File) error { return f.Sync() }
	}
	if ports.move == nil {
		ports.move = func(from *os.File, fromName string, to *os.File, toName string, expected *os.File, authorize func() error) (*os.File, error) {
			return worktreesecure.MoveExpectedDirectoryNoReplaceAuthorized(from, fromName, to, toName, expected, renameNoReplace, authorize)
		}
	}
	if ports.absentAt == nil {
		ports.absentAt = worktreesecure.NoFollowChildAbsent
	}
	if ports.indexGit == nil {
		ports.indexGit = retireGitRaw
	}
	return ports
}

// Metadata reads have their own operation-local failure boundary. The read-only
// implementation still opens through retained directory descriptors and never
// follows a link; fixtures can fail a read or replace a file between reads.
type missingRegistrationMetadataIO struct {
	openDirectory func(int, string, string, string) (*os.File, error)
	readNames     func(*os.File) ([]string, error)
	stat          func(*os.File) (os.FileInfo, error)
	openFile      func(*os.File, string) (*os.File, error)
	readContent   func(*os.File) ([]byte, error)
}

func (ports missingRegistrationMetadataIO) defaults() missingRegistrationMetadataIO {
	if ports.openDirectory == nil {
		ports.openDirectory = worktreesecure.OpenDirectoryAtNoFollow
	}
	if ports.readNames == nil {
		ports.readNames = func(f *os.File) ([]string, error) { return f.Readdirnames(-1) }
	}
	if ports.stat == nil {
		ports.stat = func(f *os.File) (os.FileInfo, error) { return f.Stat() }
	}
	if ports.openFile == nil {
		ports.openFile = func(directory *os.File, name string) (*os.File, error) {
			fd, err := unix.Openat(int(directory.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
			if err != nil {
				return nil, err
			}
			return os.NewFile(uintptr(fd), "wb-repair-metadata"), nil
		}
	}
	if ports.readContent == nil {
		ports.readContent = func(f *os.File) ([]byte, error) { return io.ReadAll(io.LimitReader(f, (16<<20)+1)) }
	}
	return ports
}
