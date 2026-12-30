package claudesettings

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/gofrs/flock"
)

// LockInstall serializes WB guard and inbox installers across the entire
// read/merge/replace cycle. Lock a stable sibling because the file is replaced.
func LockInstall(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(filepath.Dir(path), ".wb-hooks.lock"))
	if held, err := lock.TryLock(); err != nil || !held {
		return nil, fmt.Errorf("cannot lock hook settings in %s, retry installation", filepath.Dir(path))
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		_ = lock.Unlock()
		return nil, fmt.Errorf("refusing to replace non-regular settings file %s, use --settings with the real file", path)
	}
	return func() { _ = lock.Unlock() }, nil
}
