package worktreerun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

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
	if err != nil || !filepath.IsAbs(configured) || optIn != root || !inTemporaryRoot(root) {
		return "", fmt.Errorf("%s must match a disposable projects root under the temporary directory", PilotRootEnv)
	}
	for _, path := range []string{root, home, dir} {
		if err := requirePrivatePilotDirectory(path); err != nil {
			return "", err
		}
	}
	if err := visitPilotSnapshots(home, nil); err != nil {
		return "", err
	}
	return root, nil
}

func inTemporaryRoot(root string) bool {
	for _, path := range []string{"/tmp", "/var/tmp", "/var/folders"} {
		tmp, err := filepath.EvalSymlinks(path)
		if err == nil && root != tmp && worktreesecure.PathWithin(tmp, root) {
			return true
		}
	}
	return false
}

// PilotAuthority reuses WB's registered process and exact-checkout authority.
// Lock keeps the existing per-checkout coordination lock held across the
// board callback. No callback changes the coordination snapshot.
type PilotAuthority struct {
	Service worktreecollab.Service
	Actor   string
}

func (authority PilotAuthority) Lock(ctx context.Context, selector string, operation func(messageboard.Roster) error) error {
	return authority.Service.WithPilotSnapshot(ctx, selector, authority.Actor, func(state worktreecollab.State) error {
		members := make(map[string]string, len(state.Members))
		for id, member := range state.Members {
			members[id] = member.JoinID
		}
		roster := messageboard.Roster{CheckoutID: state.Checkout.ID, Incarnation: state.Pilot.CheckoutID,
			Revision: state.Pilot.RosterRevision, OwnerEpoch: state.OwnerEpoch, Members: members}
		if notice, found := state.Notices[authority.Actor]; found {
			roster.Notices = map[string]messageboard.OwnerNotice{
				authority.Actor: {Current: notice.Current, Previous: notice.Previous, Actor: notice.Actor, Reason: notice.Reason,
					Epoch: notice.Epoch, Forced: notice.Forced, At: notice.At},
			}
		}
		return operation(roster)
	})
}

func (authority PilotAuthority) Joined(ctx context.Context, actor string) ([]string, error) {
	var joined []string
	err := visitPilotSnapshots(authority.Service.Store.Home, func(state worktreecollab.State) error {
		if _, member := state.Members[actor]; !member {
			return nil
		}
		checkout, err := authority.Service.Ports.Resolve(ctx, state.Checkout.ID)
		if err != nil {
			return err
		}
		if _, ok, err := authority.Service.Store.Load(checkout); err != nil || !ok {
			return messageboard.ErrResync
		}
		joined = append(joined, state.Checkout.ID)
		return nil
	})
	return joined, err
}

func visitPilotSnapshots(home string, visit func(worktreecollab.State) error) error {
	directory, err := worktreesecure.OpenAbsoluteDirectoryNoFollow(filepath.Join(home, "worktree-collaboration"), false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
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

func pilotCheckoutFence(root string, checkout worktreecollab.Checkout) (string, error) {
	for _, path := range []string{checkout.Root, checkout.GitDir, checkout.CommonDir} {
		if path == root || !worktreesecure.PathWithin(root, path) {
			return "", fmt.Errorf("isolated MessageBoard requires a checkout and its Git metadata inside the pilot root")
		}
	}
	manifest, err := worktrees.ReadManifest(checkout.Root)
	if err != nil || manifest.Provenance != worktrees.ProvenanceCreated || manifest.Worktree != checkout.Root ||
		manifest.CreatedAt.IsZero() || manifest.RunID == "" || manifest.ClaimID == "" {
		return "", fmt.Errorf("isolated MessageBoard requires a checkout freshly created by WB: %v", err)
	}
	fence := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q", checkout.ID, manifest.RunID, manifest.ClaimID, manifest.CreatedAt.UTC()))
	return hex.EncodeToString(fence[:]), nil
}

func pilotMemberFence(directory, id string) (string, error) {
	record, found := session.LookupByWBSessionID(directory, id)
	if !found {
		return "", fmt.Errorf("isolated MessageBoard requires a verified registered session")
	}
	exact, live, err := session.LookupExact(directory, record.PID)
	if err != nil || !live || exact.WBSessionID != id || exact.Lifecycle != "" || exact.ProcessStartedAt.IsZero() {
		return "", fmt.Errorf("isolated MessageBoard session generation is unavailable")
	}
	return pilotSessionGeneration(exact), nil
}

func pilotSessionGeneration(record session.Record) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %d %q", record.WBSessionID, record.PID, record.ProcessStartedAt.UTC()))
	return hex.EncodeToString(sum[:])
}

func pilotPeerGone(directory, id, expectedFence string) (bool, error) {
	views, err := session.List(directory)
	if err != nil {
		return false, err
	}
	matches := 0
	proven := false
	for _, view := range views {
		if view.WBSessionID != id {
			continue
		}
		matches++
		proven = view.State == session.StateGone && view.Lifecycle == "" && !view.ProcessStartedAt.IsZero() &&
			pilotSessionGeneration(view.Record) == expectedFence
	}
	return matches == 1 && proven, nil
}
