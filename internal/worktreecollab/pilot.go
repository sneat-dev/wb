package worktreecollab

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"
)

// PilotState exists only on newly initialized isolated coordination snapshots.
// Its distinct envelope version fences binaries that predate MessageBoard.
type PilotState struct {
	CheckoutID     string `json:"checkout_id"`
	RosterRevision uint64 `json:"roster_revision"`
	Fence          string `json:"fence"`
}

func (state State) validVersion() bool {
	if state.Pilot == nil {
		return state.Version == SchemaVersion
	}
	return state.Version == pilotSchemaVersion
}

const maxPilotMembers = 32

func (state State) validatePilot() error {
	if state.Pilot == nil {
		return nil
	}
	if !validID(state.Pilot.CheckoutID) || !validID(state.Pilot.Fence) || state.Pilot.RosterRevision == 0 ||
		state.OwnerEpoch == 0 || state.Pilot.RosterRevision > state.Revision || len(state.Members) > maxPilotMembers ||
		len(state.Inboxes) != 0 || len(state.Requests) != 0 || len(state.Cursors) != 0 {
		return fmt.Errorf("invalid isolated MessageBoard coordination snapshot")
	}
	joins := make(map[string]bool, len(state.Members))
	for id, member := range state.Members {
		if !validID(id) || !validID(member.JoinID) || !validID(member.SessionFence) || joins[member.JoinID] {
			return fmt.Errorf("invalid isolated MessageBoard roster")
		}
		joins[member.JoinID] = true
	}
	return nil
}

func (state State) needsPilotOwnerSlot(caller string) bool {
	_, alreadyJoined := state.Members[caller]
	return state.Pilot != nil && !alreadyJoined && len(state.Members) >= maxPilotMembers
}

func (state *State) reclaimPilotOwnerSlot(caller string, provenGone bool) {
	if provenGone && state.needsPilotOwnerSlot(caller) {
		delete(state.Members, state.Owner)
		delete(state.Notices, state.Owner)
	}
}

// verifiedDeadPilotOwner returns the generation proof bound to the exact
// recorded owner. Call it only while holding that checkout's coordination lock.
func verifiedDeadPilotOwner(state *State, expected string, verify func(string, string) (bool, error)) (string, error) {
	if state.Pilot == nil || state.Owner != expected || verify == nil {
		return "", nil
	}
	fence := state.Members[expected].SessionFence
	gone, err := verify(expected, fence)
	if err != nil || !gone {
		return "", err
	}
	return fence, nil
}

func (state *State) takeMember(id string, at time.Time) error {
	member := Member{JoinedAt: at.UTC()}
	if state.Pilot != nil {
		if _, joined := state.Members[id]; joined {
			return nil
		}
		if len(state.Members) >= maxPilotMembers || state.Pilot.RosterRevision == maxCounter {
			return fmt.Errorf("isolated MessageBoard roster capacity is exhausted")
		}
		member.JoinID = "mj-" + rand.Text()
		state.Pilot.RosterRevision++
	}
	state.Members[id] = member
	return nil
}

func (store Store) qualifyPilot(state *State, found bool, checkout Checkout) error {
	if store.PilotFence == nil {
		if found && state.Pilot != nil {
			return fmt.Errorf("coordination snapshot belongs to a different message authority")
		}
		return nil
	}
	creationRoot := state.Checkout.Root
	if len(state.CheckoutRebinds) > 0 {
		creationRoot = state.CheckoutRebinds[0].PreviousRoot
	}
	fence, err := store.PilotFence(checkout, creationRoot)
	if err != nil {
		return err
	}
	boardEnabled := !store.AllowLegacy || fence != ""
	if found && (state.Pilot != nil) != boardEnabled {
		return fmt.Errorf("coordination snapshot belongs to a different message authority")
	}
	if !boardEnabled {
		return nil
	}
	if !found {
		state.Version = pilotSchemaVersion
		state.Pilot = &PilotState{CheckoutID: "mc-" + rand.Text(), Fence: fence}
		return nil
	}
	if fence != state.Pilot.Fence {
		return fmt.Errorf("isolated MessageBoard checkout fence changed")
	}
	return nil
}

// MessageBoardSelection selects a single checkout's authority without creating
// state. The operation must still verify that authority under the checkout lock.
func (store Store) MessageBoardSelection(checkout Checkout) (bool, string, error) {
	state, found, err := store.Load(checkout)
	if err != nil {
		return false, "", err
	}
	if !found {
		if err := store.qualifyPilot(&state, false, checkout); err != nil {
			return false, "", err
		}
	}
	if state.Pilot == nil {
		return false, "", nil
	}
	if !found {
		return true, "", nil
	}
	return true, state.Pilot.CheckoutID, nil
}

// pilotActor verifies the registered process generation before any pilot
// roster change. An explicit session ID cannot inherit a different process's
// join or act as its owner.
func (service Service) pilotActor(state *State, id string) (string, error) {
	return verifyPilotActor(state, id, service.Ports.PilotMemberFence)
}

func verifyPilotActor(state *State, id string, verify func(string) (string, error)) (string, error) {
	if state.Pilot == nil {
		return "", nil
	}
	if verify == nil {
		return "", fmt.Errorf("isolated MessageBoard session proof is unavailable")
	}
	fence, err := verify(id)
	if err != nil {
		return "", err
	}
	if member, joined := state.Members[id]; joined && member.SessionFence != fence {
		return "", fmt.Errorf("isolated MessageBoard session generation changed")
	}
	return fence, nil
}

func (state *State) bindPilotActor(id, fence string) {
	if state.Pilot != nil {
		member := state.Members[id]
		member.SessionFence = fence
		state.Members[id] = member
	}
}

// WithPilotSnapshot authorizes a board operation under the coordination lock.
// The callback only reads the roster; board writes use the board transaction.
func (service Service) WithPilotSnapshot(ctx context.Context, idOrPath, actor string, operation func(State) error) error {
	checkout, err := service.checkout(ctx, idOrPath)
	if err != nil {
		return err
	}
	_, err = service.Store.WithLocked(ctx, checkout, func(state *State, found bool) error {
		if !found || state.Pilot == nil {
			return fmt.Errorf("isolated MessageBoard coordination is not initialized")
		}
		current, err := service.caller()
		if err != nil || current != actor {
			return fmt.Errorf("isolated MessageBoard caller is no longer authorized")
		}
		if _, err := service.pilotActor(state, actor); err != nil {
			return err
		}
		actual, err := service.Ports.Resolve(ctx, checkout.Root)
		if err != nil || actual != checkout {
			return fmt.Errorf("isolated MessageBoard checkout changed while obtaining its roster")
		}
		return operation(*state)
	})
	return err
}

// RemovePilotPeer revokes a dead peer's membership under the same lock used
// by joins, ownership transfers and board commits. Older deliveries retain
// their frozen join ID and can never authorize a later registration.
func (service Service) RemovePilotPeer(ctx context.Context, idOrPath, target string) error {
	if service.Store.PilotFence == nil || service.Ports.PilotPeerGone == nil {
		return fmt.Errorf("peer removal requires an isolated MessageBoard pilot")
	}
	checkout, err := service.checkout(ctx, idOrPath)
	if err != nil {
		return err
	}
	_, err = service.Store.WithLocked(ctx, checkout, func(state *State, found bool) error {
		if !found || state.Pilot == nil {
			return fmt.Errorf("isolated MessageBoard coordination is not initialized")
		}
		actor, err := service.caller()
		if err != nil {
			return err
		}
		if actor != state.Owner || target == actor {
			return fmt.Errorf("only the current worktree owner can remove another joined peer")
		}
		if _, err := service.pilotActor(state, actor); err != nil {
			return err
		}
		member, joined := state.Members[target]
		if !joined {
			return fmt.Errorf("session is not a joined peer")
		}
		gone, err := service.Ports.PilotPeerGone(target, member.SessionFence)
		if err != nil {
			return err
		}
		if !gone {
			return fmt.Errorf("joined peer is live or its death cannot be verified")
		}
		return state.Leave(target)
	})
	return err
}
