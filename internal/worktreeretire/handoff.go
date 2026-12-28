package worktreeretire

import (
	"errors"

	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

// HandoffReleased reads or records local receiver completion for the
// exact verified bytes. A new receipt never inherits an earlier release.
func HandoffReleased(home string, snapshot ReportSnapshot, release bool) (bool, error) {
	id := snapshot.SHA256
	dir, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(filepath.Join(home, "reports", "saved-handoffs"), release)
	if errors.Is(err, os.ErrNotExist) && !release {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	if release {
		return true, filewrite.WriteJSONImmutableAt(dir, id+".json", id, true, nil)
	}
	var stored string
	err = filewrite.ReadJSONAt(dir, id+".json", &stored)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || stored != id {
		return false, errors.New("invalid saved handoff acknowledgement")
	}
	return true, nil
}

// Handoffs is shared by the bare-branch inventory and the checkout sweep.
// Only per-run saved receipts support handoff. Older unscoped reports cannot
// create or release a hold.
func Handoffs(home string) (map[string]Transaction, error) {
	holds := map[string]Transaction{}
	root := filepath.Join(home, "reports", "worktree-retire")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if path == root && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.Contains(d.Name(), ".saved-") || !strings.HasSuffix(path, ".json") {
			return nil
		}
		snapshot, err := ReadReportSnapshot(path)
		t := snapshot.Transaction
		if err != nil {
			return err
		}
		if t.RemoteOutcome == "handed_off" {
			released, err := HandoffReleased(home, snapshot, false)
			if err != nil {
				return err
			}
			if !released {
				holds[t.Repository+" "+t.Branch] = t
			}
		}
		return nil
	})
	return holds, err
}
