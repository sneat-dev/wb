package worktreecollab

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func pilotService(t *testing.T) (Service, *string, *string) {
	t.Helper()
	service, caller, _ := testService(t)
	checkoutFence := "test-checkout-fence"
	service.Store.PilotFence = func(Checkout) (string, error) { return checkoutFence, nil }
	service.Ports.PilotMemberFence = func(id string) (string, error) { return "fence-" + id, nil }
	resolve := service.Ports.Resolve
	service.Ports.Resolve = func(ctx context.Context, selector string) (Checkout, error) {
		if selector == testCheckout().Root {
			selector = "worktree"
		}
		return resolve(ctx, selector)
	}
	return service, caller, &checkoutFence
}

func TestPilotRegistersFreshJoinIncarnationsAndFencesLegacyWriters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, caller, checkoutFence := pilotService(t)
	legacy := service
	legacy.Store.PilotFence = nil
	if err := service.WithPilotSnapshot(ctx, "worktree", "owner", func(State) error {
		t.Fatal("uninitialized roster was returned")
		return nil
	}); err == nil {
		t.Fatal("missing snapshot was accepted as pilot")
	}
	state, err := service.Take(ctx, "worktree", NoOwner, false, "")
	if err != nil || state.Pilot == nil || state.Version == SchemaVersion || state.Pilot.RosterRevision != 1 || state.OwnerEpoch != 1 {
		t.Fatalf("pilot take = %+v, %v", state, err)
	}
	ownerJoin := state.Members["owner"].JoinID
	*caller = "peer"
	first, err := service.Join(ctx, "worktree")
	if err != nil {
		t.Fatal(err)
	}
	if second, err := service.Join(ctx, "worktree"); err != nil || second.Members["peer"] != first.Members["peer"] || second.Pilot.RosterRevision != first.Pilot.RosterRevision {
		t.Fatalf("idempotent join changed grant: %+v, %v", second, err)
	}
	if _, err := legacy.Join(ctx, "worktree"); err == nil {
		t.Fatal("legacy writer changed pilot snapshot")
	}
	if _, _, err := service.Send(ctx, "worktree", "request", []string{"owner"}, "hello"); err == nil {
		t.Fatal("pilot also wrote legacy peer mail")
	}
	if _, err := service.Ack(ctx, "worktree", "id"); err == nil {
		t.Fatal("pilot also accepted legacy ack")
	}
	if _, err := service.Leave(ctx, "worktree"); err != nil {
		t.Fatal(err)
	}
	rejoined, err := service.Join(ctx, "worktree")
	if err != nil || rejoined.Members["peer"].JoinID == first.Members["peer"].JoinID ||
		rejoined.Pilot.RosterRevision != first.Pilot.RosterRevision+2 {
		t.Fatalf("rejoin = %+v, %v", rejoined, err)
	}
	*caller = "owner"
	transferred, err := service.Transfer(ctx, "worktree", "peer")
	if err != nil || transferred.Owner != "peer" || transferred.OwnerEpoch != 2 || transferred.Members["owner"].JoinID != ownerJoin ||
		transferred.Members["peer"].JoinID != rejoined.Members["peer"].JoinID {
		t.Fatalf("pilot transfer corrupted membership: %+v, %v", transferred, err)
	}
	sentinel := errors.New("board effect failed")
	if err := service.WithPilotSnapshot(ctx, "worktree", "owner", func(roster State) error {
		if roster.Pilot.CheckoutID != state.Pilot.CheckoutID || roster.OwnerEpoch != transferred.OwnerEpoch {
			t.Fatalf("callback did not see locked roster: %+v", roster)
		}
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Fatalf("board callback error = %v", err)
	}
	if err := service.WithPilotSnapshot(ctx, "worktree", "peer", func(State) error { return nil }); err == nil {
		t.Fatal("calling owner accessed peer's board grant")
	}
	service.Ports.PilotMemberFence = func(string) (string, error) { return "reused-registration", nil }
	if _, err := service.Join(ctx, "worktree"); err == nil || !strings.Contains(err.Error(), "generation changed") {
		t.Fatalf("replacement process inherited old roster: %v", err)
	}
	if _, err := service.Leave(ctx, "worktree"); err == nil {
		t.Fatal("replacement process revoked another registration")
	}
	service.Ports.PilotMemberFence = func(id string) (string, error) { return "fence-" + id, nil }
	*checkoutFence = "different-checkout"
	if err := service.WithPilotSnapshot(ctx, "worktree", "owner", func(State) error { return nil }); err == nil || !strings.Contains(err.Error(), "checkout fence changed") {
		t.Fatalf("same-path replacement inherited snapshot: %v", err)
	}
}

func TestPilotRefusesLegacySnapshotAndAmbiguousRoster(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _, _ := testService(t)
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	service.Store.PilotFence = func(Checkout) (string, error) { return "new-fence", nil }
	if _, err := service.Take(ctx, "worktree", "owner", false, ""); err == nil {
		t.Fatal("converted existing checkout")
	}
	pilot, caller, _ := pilotService(t)
	*caller = "owner"
	if _, err := pilot.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < maxPilotMembers; i++ {
		*caller = fmt.Sprintf("peer-%d", i)
		if _, err := pilot.Join(ctx, "worktree"); err != nil {
			t.Fatal(err)
		}
	}
	*caller = "too-many"
	if _, err := pilot.Join(ctx, "worktree"); err == nil || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("oversized pilot roster = %v", err)
	}
	*caller = "owner"
	if err := pilot.WithPilotSnapshot(ctx, "worktree", "owner", func(state State) error {
		if len(state.Members) != maxPilotMembers {
			t.Fatalf("failed join affected membership: %+v", state)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
