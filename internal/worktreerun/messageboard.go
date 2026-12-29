package worktreerun

import (
	"context"

	"github.com/sneat-dev/wb/internal/messageboard"
	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/worktreecollab"
	"github.com/sneat-dev/wb/internal/worktrees"
)

const PilotRootEnv = worktrees.PilotRootEnv

// PilotRoot resolves the explicitly enabled local pilot without opening the board.
func PilotRoot(projectsRoot, configured string) (string, error) {
	return worktrees.PilotRoot(projectsRoot, configured)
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
	err := worktrees.VisitPilotSnapshots(authority.Service.Store.Home, func(state worktreecollab.State) error {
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
			worktrees.PilotSessionGeneration(id, view.Record) == expectedFence
	}
	return matches == 1 && proven, nil
}
