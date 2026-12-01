package worktrees

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Inspect the existing singleton format without migrating it or manufacturing a
// modern immutable claim. Missing optional claim containers do not hide legacy
// authority; unreadable/malformed records and any exact-path legacy ownership
// remain a refusal until an explicit supported recovery resolves that evidence.
func inspectLegacyClaimForMissingPath(runDirectory *os.File, effort, run, worktree string, afterProof ...func()) error {

	snapshot := missingRegistrationSnapshot{files: map[string][]byte{}, identities: map[string]os.FileInfo{}}
	capture := func(target *missingRegistrationSnapshot) error {
		return readMissingRegistrationFile(runDirectory, "claim.json", "claim.json", target, missingRegistrationMetadataIO{}.defaults())
	}
	if err := capture(&snapshot); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var claim legacyWorkLogClaim
	if err := json.Unmarshal(snapshot.files["claim.json"], &claim); err != nil {
		return err
	}
	if claim.Version != 1 || claim.EffortID != effort || claim.RunID != run || claim.Repository == "" || claim.Worktree == "" || claim.Branch == "" || claim.Base == "" {
		return fmt.Errorf("legacy claim identity is incomplete or mismatched")
	}

	var callback func()
	if len(afterProof) > 0 {
		callback = afterProof[0]
	}
	return proveDisjointClaimSlots(claim.Worktree, worktree, missingClaimScopeIO{afterProof: callback}, func() error {
		current := missingRegistrationSnapshot{files: map[string][]byte{}, identities: map[string]os.FileInfo{}}
		if err := capture(&current); err != nil {
			return err
		}
		if !sameMissingRegistrationSnapshot(snapshot, current) {
			return fmt.Errorf("legacy claim authority changed during proof")
		}
		return nil
	})
}

// Only established pre-publication metadata can accompany an absent claims
// container. A run index, terminals, unfamiliar files, or unreadable directory
// cannot silently stand in for unavailable immutable ownership authority.
func inspectUnclaimedRunMetadata(runDirectory *os.File, readNames func(*os.File) ([]string, error)) error {
	names, err := readNames(runDirectory)
	if err != nil {
		return err
	}
	for _, name := range names {
		switch name {
		case "original-prompt.json", "original-prompt.txt", preApplyRenameReservationName, preApplyRenameTerminalName, "locks", "claim.json":
		default:
			return fmt.Errorf("claims container absent beside non-preclaim metadata %q", name)
		}
	}
	return nil
}

type legacyClaimPathSlot struct {
	directory *os.File
	remainder string
}

// A missing leaf is identified by its deepest existing no-follow parent and
// the still-missing components, rather than a lexical path or repository label.
func resolveLegacyClaimPathSlot(path string) (legacyClaimPathSlot, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return legacyClaimPathSlot{}, fmt.Errorf("legacy claim path is not a clean absolute path")
	}
	remainder := ""
	for {
		directory, err := openAbsoluteDirectoryNoFollow(path, false)
		if err == nil {
			return legacyClaimPathSlot{directory: directory, remainder: remainder}, nil
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, os.ErrNotExist) || parent == path {
			return legacyClaimPathSlot{}, err
		}
		component := filepath.Base(path)
		for _, value := range []byte(component) {
			if value >= 128 {
				return legacyClaimPathSlot{}, fmt.Errorf("non-ASCII missing claim component has unknown filesystem normalization")
			}
		}
		remainder = filepath.Join(component, remainder)
		path = parent
	}
}

func sameLegacyClaimPathSlot(a, b legacyClaimPathSlot, fold bool) (bool, error) {
	left, leftErr := a.directory.Stat()
	right, rightErr := b.directory.Stat()
	sameRemainder := a.remainder == b.remainder
	if fold {
		sameRemainder = strings.EqualFold(a.remainder, b.remainder)
	}
	if leftErr != nil || rightErr != nil {
		return false, errors.Join(leftErr, rightErr)
	}
	return os.SameFile(left, right) && sameRemainder, nil
}
