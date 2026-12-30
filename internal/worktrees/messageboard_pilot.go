package worktrees

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktreelayout"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

// PilotRootEnv names the explicit opt-in for a disposable board.
const PilotRootEnv = "WB_MESSAGEBOARD_PILOT_ROOT"

const pilotDirectory = "messageboard"

// PilotRoot returns the projects root for a deliberately configured disposable
// board, or the empty string for ordinary collaboration. A pilot directory
// persists across invocations so losing the environment cannot select legacy
// mail inside an activated pilot.
func PilotRoot(projectsRoot, configured string) (string, error) {
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return "", err
	}
	root := filepath.Dir(home)
	dir := filepath.Join(home, pilotDirectory)
	if configured == "" {
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			return "", nil
		} else if err != nil {
			return "", err
		}
		return "", fmt.Errorf("isolated MessageBoard requires %s matching the projects root", PilotRootEnv)
	}
	optIn, err := filepath.EvalSymlinks(configured)
	if err != nil || !filepath.IsAbs(configured) || optIn != root || !IsPilotTemporaryRoot(root) {
		return "", fmt.Errorf("%s must match a disposable projects root under the temporary directory", PilotRootEnv)
	}
	for _, path := range []string{root, home, dir} {
		if err := worktreesecure.RequirePrivatePilotDirectory(path); err != nil {
			return "", err
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, "cursor.key")); !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("isolated MessageBoard refuses an existing default workspace board")
	}
	if normal, err := messageboard.LocalBoardFormat(root); normal || (err != nil && !errors.Is(err, os.ErrNotExist)) {
		return "", fmt.Errorf("isolated MessageBoard refuses an incompatible workspace board: %v", err)
	}
	if err := VisitPilotSnapshots(home, nil); err != nil {
		return "", err
	}
	return root, nil
}

// IsPilotTemporaryRoot accepts only descendants of known temporary roots.
func IsPilotTemporaryRoot(root string) bool {
	for _, path := range []string{"/tmp", "/var/tmp", "/var/folders"} {
		tmp, err := filepath.EvalSymlinks(path)
		if err == nil && root != tmp && worktreesecure.PathWithin(tmp, root) {
			return true
		}
	}
	return false
}

// VisitPilotSnapshots reads pilot coordination snapshots through a held directory.
func VisitPilotSnapshots(home string, visit func(worktreecollab.State) error) error {
	return visitMessageBoardSnapshots(home, false, visit)
}

// VisitLocalBoardSnapshots enumerates MessageBoard snapshots in a workspace
// where older coordination records may still be in use.
func VisitLocalBoardSnapshots(home string, visit func(worktreecollab.State) error) error {
	return visitMessageBoardSnapshots(home, true, visit)
}

func visitMessageBoardSnapshots(home string, allowLegacy bool, visit func(worktreecollab.State) error) error {
	directory, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(filepath.Join(home, "worktree-collaboration"), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return visitPilotSnapshotDirectory(directory, visit, allowLegacy)
}

func visitPilotSnapshotDirectory(directory *os.File, visit func(worktreecollab.State) error, allowLegacy bool) error {
	names, err := directory.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		id, found := strings.CutSuffix(name, ".json")
		if !found {
			continue
		}
		var state worktreecollab.State
		if err := filewrite.ReadJSONAt(directory, name, &state); err != nil {
			return err
		}
		if allowLegacy && state.Pilot == nil && state.Checkout.ID == id {
			continue
		}
		if state.Pilot == nil || state.Checkout.ID != id {
			return fmt.Errorf("isolated MessageBoard found a non-pilot coordination snapshot")
		}
		if visit != nil {
			if err := visit(state); err != nil {
				return err
			}
		}
	}
	return nil
}

// PilotCheckoutFence confirms the checkout still carries its creation evidence.
func PilotCheckoutFence(root string, checkout worktreecollab.Checkout, creationRoot string) (string, error) {
	for _, path := range []string{checkout.Root, checkout.GitDir, checkout.CommonDir, creationRoot} {
		if path == root || !worktreesecure.PathWithin(root, path) {
			return "", fmt.Errorf("isolated MessageBoard requires a checkout and its Git metadata inside the pilot root")
		}
	}
	manifest, err := ReadManifest(checkout.Root)
	if err != nil {
		return "", fmt.Errorf("isolated MessageBoard requires a checkout freshly created by WB: %w", err)
	}
	return messageBoardCheckoutFence(checkout, creationRoot, manifest)
}

func messageBoardCheckoutFence(checkout worktreecollab.Checkout, creationRoot string, manifest Manifest) (string, error) {
	if manifest.Provenance != ProvenanceCreated || manifest.Worktree != creationRoot ||
		manifest.CreatedAt.IsZero() || manifest.RunID == "" || manifest.ClaimID == "" {
		return "", fmt.Errorf("MessageBoard requires a checkout freshly created by WB")
	}
	fence := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q", checkout.ID, manifest.RunID, manifest.ClaimID, manifest.CreatedAt.UTC()))
	return hex.EncodeToString(fence[:]), nil
}

// verifyBoardCreationClaim proves that the selected WB home recorded the
// creation. This excludes a parent or sibling workspace with its own board.
func verifyBoardCreationClaim(home string, manifest Manifest) error {
	directory, _, err := worktreeclaims.OpenWorkLogRun(home, manifest.EffortID, manifest.RunID, false, validSafeSegment)
	if err != nil {
		return fmt.Errorf("open MessageBoard creation claim run: %w", err)
	}
	defer func() { _ = directory.Close() }()
	claim, err := readWorkLogClaimAt(directory, manifest.ClaimID)
	if err != nil {
		return fmt.Errorf("read MessageBoard creation claim: %w", err)
	}
	if claim.EffortID != manifest.EffortID || claim.RunID != manifest.RunID || claim.ClaimID != manifest.ClaimID ||
		claim.Worktree != manifest.Worktree || claim.Repository != manifest.Repository || claim.Branch != manifest.Branch ||
		claim.BaseSHA != manifest.BaseSHA || claim.AcquiredVia != "" {
		return fmt.Errorf("MessageBoard creation claim does not match the checkout manifest")
	}
	return nil
}

// PilotMemberFence verifies a live registered pilot process.
func PilotMemberFence(directory, id string) (string, error) {
	record, found := session.LookupByWBSessionID(directory, id)
	if !found {
		return "", fmt.Errorf("isolated MessageBoard requires a verified registered session")
	}
	exact, live, err := session.LookupExact(directory, record.PID)
	if err != nil || !live || exact.WBSessionID != id || exact.Lifecycle != "" || exact.ProcessStartedAt.IsZero() {
		return "", fmt.Errorf("isolated MessageBoard session generation is unavailable")
	}
	return PilotSessionGeneration(id, exact), nil
}

// PilotSessionGeneration binds a pilot join to its native process generation.
// Keep the PID and native start evidence in the existing member fence so
// independent liveness checks continue to work after session registry pruning.
func PilotSessionGeneration(id string, record session.Record) string {
	start := record.ProcessStartedAt.UnixNano()
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %d %d", id, record.PID, start))
	return fmt.Sprintf("proc:%d:%d:%s", record.PID, start, hex.EncodeToString(sum[:]))
}

// PilotPeerGone verifies the stored proof binds the exact joined session,
// then asks the kernel whether that process has exited or its PID was reused.
func PilotPeerGone(id, fence string) bool {
	parts := strings.Split(fence, ":")
	if len(parts) != 4 || parts[0] != "proc" {
		return false
	}
	pid, pidErr := strconv.ParseUint(parts[1], 10, 31)
	start, startErr := strconv.ParseInt(parts[2], 10, 64)
	if pidErr != nil || startErr != nil || pid == 0 || start <= 0 {
		return false
	}
	record := session.Record{PID: int(pid), ProcessStartedAt: time.Unix(0, start).UTC()}
	return fence == PilotSessionGeneration(id, record) && session.NativeProcessGenerationGone(record.PID, record.ProcessStartedAt)
}

// PilotCollaborationStore binds a store to verified disposable pilot metadata.
func PilotCollaborationStore(home, root string) worktreecollab.Store {
	store := worktreecollab.NewStore(home)
	store.PilotFence = func(checkout worktreecollab.Checkout, creationRoot string) (string, error) {
		return PilotCheckoutFence(root, checkout, creationRoot)
	}
	return store
}

// MessageCollaborationStore selects the original isolated pilot or a verified
// mixed workspace without creating files.
func MessageCollaborationStore(home, configured string) (worktreecollab.Store, error) {
	return messageCollaborationStore(home, configured, localMessageBoardSupported(), rejectCheckoutCreationInProgress)
}

func messageCollaborationStore(home, configured string, supported bool, checkPending func(string, string) error) (worktreecollab.Store, error) {
	root := filepath.Dir(home)
	if configured == "" && supported {
		if _, err := os.Lstat(filepath.Join(home, pilotDirectory)); err == nil {
			if _, err := os.Lstat(filepath.Join(home, pilotDirectory, "cursor.key")); err == nil {
				return localMessageCollaborationStore(home, checkPending), nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return worktreecollab.Store{}, err
			}
			if normal, _ := messageboard.LocalBoardFormat(root); normal {
				return localMessageCollaborationStore(home, checkPending), nil
			}
		} else if errors.Is(err, os.ErrNotExist) {
			return localMessageCollaborationStore(home, checkPending), nil
		} else {
			return worktreecollab.Store{}, err
		}
	}
	isolated, err := PilotRoot(root, configured)
	if err != nil {
		return worktreecollab.Store{}, err
	}
	if isolated != "" {
		return PilotCollaborationStore(home, isolated), nil
	}
	return worktreecollab.NewStore(home), nil
}

func localMessageBoardSupported() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "linux"
}

func localMessageCollaborationStore(home string, checkPending func(string, string) error) worktreecollab.Store {
	root := filepath.Dir(home)
	store := worktreecollab.NewStore(home)
	store.AllowLegacy = true
	store.PilotFence = func(checkout worktreecollab.Checkout, creationRoot string) (string, error) {
		manifest, err := ReadManifest(checkout.Root)
		if errors.Is(err, worktreeclaims.ErrManifestNotFound) && checkPending != nil {
			if err := checkPending(home, checkout.Root); err != nil {
				return "", err
			}
			// Creation can finish between the first manifest read and the
			// lock probe. Re-read before selecting a legacy authority.
			manifest, err = ReadManifest(checkout.Root)
		}
		if errors.Is(err, worktreeclaims.ErrManifestNotFound) {
			return "", nil
		}
		if err == nil && !manifest.MessageBoard {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if err := verifyBoardCreationClaim(home, manifest); err != nil {
			return "", err
		}
		for _, path := range []string{checkout.GitDir, checkout.CommonDir} {
			if path == root || !worktreesecure.PathWithin(root, path) {
				return "", fmt.Errorf("MessageBoard requires Git metadata inside the workspace")
			}
		}
		return messageBoardCheckoutFence(checkout, creationRoot, manifest)
	}
	return store
}

// A live task lock precedes physical publication and stays held until the
// creation manifest is durable. Reject an unmarked checkout in that interval.
func rejectCheckoutCreationInProgress(home, checkout string) error {
	task := ""
	if filepath.Base(filepath.Dir(checkout)) == ".worktrees" {
		task = filepath.Base(checkout)
	} else {
		layouts, err := appendConfiguredSharedWorktreesLayout([]wbhome.Layout{
			{WorktreesRoot: filepath.Join(filepath.Dir(home), ".worktrees")},
			{WorktreesRoot: filepath.Join(home, "worktrees")},
		})
		if err != nil {
			return err
		}
		for _, layout := range layouts {
			relative, err := filepath.Rel(layout.WorktreesRoot, checkout)
			if err == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
				task, _, _ = strings.Cut(relative, string(filepath.Separator))
				break
			}
		}
	}
	if !worktreelayout.ValidSafeSegment(task) {
		return nil
	}
	directory, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(filepath.Join(home, "worktrees", task), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	fd, err := filewrite.OpenReadOnly(int(directory.Fd()), ".lock", nil)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lock := os.NewFile(uintptr(fd), ".lock")
	defer func() { _ = lock.Close() }()
	if err := worktreeclaims.HoldOperationLock(lock); err != nil {
		return fmt.Errorf("worktree creation is still publishing coordination authority: %w", err)
	}
	return nil
}
