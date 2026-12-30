package worktreecollab

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func pilotService(t *testing.T) (Service, *string, *string) {
	t.Helper()
	service, caller, _ := testService(t)
	checkoutFence := "test-checkout-fence"
	service.Store.PilotFence = func(Checkout, string) (string, error) { return checkoutFence, nil }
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
	service.Store.PilotFence = func(Checkout, string) (string, error) { return "new-fence", nil }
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
	if _, err := pilot.Take(ctx, "worktree", "owner", true, "fixture"); err == nil || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("takeover exceeded pilot roster capacity: %v", err)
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

func TestPilotMalformedRosterAndLegacyRebindFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, caller, _ := pilotService(t)
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	*caller = "peer"
	state, err := service.Join(ctx, "worktree")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.ValidateRebind(state.Checkout, state.Checkout.Root+"-old"); err == nil {
		t.Fatal("pilot identity accepted path rebind")
	}
	member := state.Members["peer"]
	owner := state.Members["owner"]
	state.Members["peer"] = owner
	if err := state.Validate(state.Checkout); err == nil || !strings.Contains(err.Error(), "roster") {
		t.Fatalf("duplicate fresh join ID = %v", err)
	}
	state.Members["peer"] = member
	revision := state.Pilot.RosterRevision
	state.Pilot.RosterRevision = 0
	if err := state.Validate(state.Checkout); err == nil {
		t.Fatal("zero roster revision was accepted")
	}
	state.Pilot.RosterRevision = revision
	state.Inboxes["peer"] = []Message{{ID: "legacy"}}
	if err := state.Validate(state.Checkout); err == nil {
		t.Fatal("legacy mail was accepted in a pilot snapshot")
	}
	delete(state.Inboxes, "peer")
	state.Pilot.RosterRevision = maxCounter
	if err := state.Leave("peer"); err == nil {
		t.Fatal("roster revision wrapped during leave")
	}
	if _, found := state.Members["peer"]; !found {
		t.Fatal("failed leave changed the roster")
	}
}

func TestPilotRejectsUncorroboratedCallerCheckoutAndMembership(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, caller, _ := pilotService(t)
	sentinel := errors.New("generation unavailable")
	original := service.Ports.PilotMemberFence
	service.Ports.PilotMemberFence = nil
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err == nil {
		t.Fatal("take succeeded without a generation verifier")
	}
	service.Ports.PilotMemberFence = func(string) (string, error) { return "", sentinel }
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); !errors.Is(err, sentinel) {
		t.Fatalf("take ignored generation failure: %v", err)
	}
	service.Ports.PilotMemberFence = original
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	*caller = "peer"
	if _, err := service.Join(ctx, "worktree"); err != nil {
		t.Fatal(err)
	}
	*caller = "owner"
	service.Ports.PilotMemberFence = func(id string) (string, error) {
		if id == "peer" {
			return "", sentinel
		}
		return original(id)
	}
	if _, err := service.Transfer(ctx, "worktree", "peer"); !errors.Is(err, sentinel) {
		t.Fatalf("transfer ignored successor generation failure: %v", err)
	}
	service.Ports.PilotMemberFence = func(string) (string, error) { return "", sentinel }
	if _, err := service.Transfer(ctx, "worktree", "peer"); !errors.Is(err, sentinel) {
		t.Fatalf("transfer ignored owner generation failure: %v", err)
	}
	if err := service.WithPilotSnapshot(ctx, "worktree", "owner", func(State) error { return nil }); !errors.Is(err, sentinel) {
		t.Fatalf("board authorized an invalid process generation: %v", err)
	}
	service.Ports.PilotMemberFence = original
	if err := service.WithPilotSnapshot(ctx, "unknown", "owner", func(State) error { return nil }); err == nil {
		t.Fatal("board accepted an unavailable checkout")
	}
	resolve := service.Ports.Resolve
	service.Ports.Resolve = func(ctx context.Context, selector string) (Checkout, error) {
		if selector == testCheckout().Root {
			return Checkout{}, sentinel
		}
		return resolve(ctx, selector)
	}
	if err := service.WithPilotSnapshot(ctx, "worktree", "owner", func(State) error { return nil }); err == nil || !strings.Contains(err.Error(), "checkout changed") {
		t.Fatalf("board callback used stale checkout authority: %v", err)
	}
}

func TestPilotOwnerRevokesOnlyIndependentlyProvenDeadPeer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, caller, _ := pilotService(t)
	if err := service.RemovePilotPeer(ctx, "worktree", "peer"); err == nil {
		t.Fatal("removal operated without a liveness verifier")
	}
	service.Ports.PilotPeerGone = func(string, string) (bool, error) { return false, nil }
	for _, checkout := range []string{"worktree", "unrecognized-worktree"} {
		if err := service.RemovePilotPeer(ctx, checkout, "peer"); err == nil {
			t.Fatalf("uninitialized checkout %s accepted removal", checkout)
		}
	}
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	*caller = "peer"
	first, err := service.Join(ctx, "worktree")
	if err != nil {
		t.Fatal(err)
	}
	proven := false
	var proofError error
	service.Ports.PilotPeerGone = func(id, fence string) (bool, error) {
		if id != "peer" || fence != first.Members["peer"].SessionFence {
			t.Fatalf("bound liveness check to another process generation")
		}
		return proven, proofError
	}
	if err := service.RemovePilotPeer(ctx, "worktree", "owner"); err == nil {
		t.Fatal("joined non-owner removed current owner")
	}
	*caller = ""
	if err := service.RemovePilotPeer(ctx, "worktree", "peer"); err == nil {
		t.Fatal("removed peer without a registered owner")
	}
	*caller = "owner"
	bind := service.Ports.PilotMemberFence
	scopeErr := errors.New("owner generation unavailable")
	service.Ports.PilotMemberFence = func(string) (string, error) { return "", scopeErr }
	if err := service.RemovePilotPeer(ctx, "worktree", "peer"); !errors.Is(err, scopeErr) {
		t.Fatalf("unchecked owner generation accepted removal: %v", err)
	}
	service.Ports.PilotMemberFence = bind
	for _, denied := range []string{"owner", "outsider", "peer"} {
		if err := service.RemovePilotPeer(ctx, "worktree", denied); err == nil {
			t.Fatalf("removed live or ineligible session %s", denied)
		}
	}
	proofError = errors.New("registry unavailable")
	if err := service.RemovePilotPeer(ctx, "worktree", "peer"); !errors.Is(err, proofError) {
		t.Fatalf("removed a peer without proof: %v", err)
	}
	proofError, proven = nil, true
	if err := service.RemovePilotPeer(ctx, "worktree", "peer"); err != nil {
		t.Fatal(err)
	}
	snapshot, found, err := service.Store.Load(testCheckout())
	if err != nil || !found || len(snapshot.Members) != 1 || snapshot.Pilot.RosterRevision != first.Pilot.RosterRevision+1 ||
		len(snapshot.OwnerChanges) != len(first.OwnerChanges) || snapshot.OwnerEpoch != first.OwnerEpoch {
		t.Fatalf("removal changed custody or failed to revoke the old grant: %+v, %v", snapshot, err)
	}
	*caller = "peer"
	rejoined, err := service.Join(ctx, "worktree")
	if err != nil || rejoined.Members["peer"].JoinID == first.Members["peer"].JoinID {
		t.Fatalf("rejoin inherited revoked grant: %+v, %v", rejoined, err)
	}
}

func TestPilotFenceFailureBeforePublicationLeavesSnapshotAbsent(t *testing.T) {
	t.Parallel()
	for _, failAt := range []int{1, 2} {
		service, _, _ := pilotService(t)
		calls := 0
		failure := errors.New("checkout lost during pilot activation")
		service.Store.PilotFence = func(Checkout, string) (string, error) {
			calls++
			if calls == failAt {
				return "", failure
			}
			return "known", nil
		}
		if _, err := service.Take(context.Background(), "worktree", NoOwner, false, ""); !errors.Is(err, failure) {
			t.Fatalf("verification call %d: error=%v", failAt, err)
		}
		if _, found, err := service.Store.Load(testCheckout()); err != nil || found {
			t.Fatalf("published a snapshot after pilot proof failure: found=%t err=%v", found, err)
		}
	}
}

func TestPilotTakeoverByJoinedPeerKeepsItsOriginalGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, caller, _ := pilotService(t)
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	*caller = "peer"
	before, err := service.Join(ctx, "worktree")
	if err != nil {
		t.Fatal(err)
	}
	after, err := service.Take(ctx, "worktree", "owner", true, "fixture takeover")
	if err != nil || after.Owner != "peer" || after.OwnerEpoch != before.OwnerEpoch+1 ||
		after.Pilot.RosterRevision != before.Pilot.RosterRevision || after.Members["peer"] != before.Members["peer"] {
		t.Fatalf("takeover by joined peer changed the participant grant: %+v err=%v", after, err)
	}
}

func TestFreshLegacyEmptyTextCannotCreateDelivery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _, _ := testService(t)
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	if _, replay, err := service.Send(ctx, "worktree", "empty", []string{"owner"}, "   "); err == nil || replay {
		t.Fatalf("fresh empty text survived admission: replay=%t err=%v", replay, err)
	}
	view, err := service.Inbox(ctx, "worktree")
	if err != nil || len(view.Messages) != 0 {
		t.Fatalf("declined fresh input produced delivery: %+v err=%v", view, err)
	}
}

func TestPilotRebindAndRecoveryRefuseAReusedSessionGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, caller, _ := pilotService(t)
	original := testCheckout()
	original.Root = filepath.Join(t.TempDir(), "original")
	current := original
	service.Ports.Resolve = func(context.Context, string) (Checkout, error) { return current, nil }
	service.Ports.OwnerStatus = func(string) (string, error) { return "inactive", nil }
	owner, err := service.Take(ctx, "worktree", NoOwner, false, "")
	if err != nil {
		t.Fatal(err)
	}
	*caller = "peer"
	joined, err := service.Join(ctx, "worktree")
	if err != nil {
		t.Fatal(err)
	}
	input := InactiveOwnerRecovery{
		ExpectedRoot: original.Root, ExpectedOwner: owner.Owner, ExpectedEpoch: owner.OwnerEpoch,
		ExpectedRevision: joined.Revision, Reason: "recorded owner exited",
	}
	before := recoverySnapshotBytes(t, service, original)
	current.Root = filepath.Join(filepath.Dir(original.Root), "current")
	service.Ports.PilotMemberFence = func(string) (string, error) { return "reused-registration", nil }
	*caller = owner.Owner
	if _, err := service.Rebind(ctx, "worktree", original.Root); err == nil || !strings.Contains(err.Error(), "generation changed") {
		t.Fatalf("reused session could rebind: %v", err)
	}
	*caller = "peer"
	if _, err := service.RecoverInactiveOwner(ctx, "worktree", input); err == nil || !strings.Contains(err.Error(), "generation changed") {
		t.Fatalf("reused session could recover: %v", err)
	}
	*caller = "new-successor"
	calls := 0
	service.Ports.PilotMemberFence = func(id string) (string, error) {
		calls++
		if calls > 1 {
			return "changed-after-comparison", nil
		}
		return "fence-" + id, nil
	}
	if _, err := service.RecoverInactiveOwner(ctx, "worktree", input); err == nil || !strings.Contains(err.Error(), "generation changed") {
		t.Fatalf("successor changed between comparison and publication: %v", err)
	}
	if after := recoverySnapshotBytes(t, service, original); !bytes.Equal(before, after) {
		t.Fatal("refusal changed the exact snapshot")
	}
	state := joined
	input.Actor, input.At, input.OwnerStatus = *caller, testNow, "inactive"
	if err := state.RecoverInactiveOwner(current, input); err == nil || !strings.Contains(err.Error(), "pilot session generation") {
		t.Fatalf("snapshot mutation bypassed pilot verification: %v", err)
	}
}

func TestPilotRecoveryRefusesWhenNoFreshJoinCanBeAllocated(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, caller, _ := pilotService(t)
	original := testCheckout()
	original.Root = filepath.Join(t.TempDir(), "original")
	current := original
	service.Ports.Resolve = func(context.Context, string) (Checkout, error) { return current, nil }
	service.Ports.OwnerStatus = func(string) (string, error) { return "inactive", nil }
	owner, err := service.Take(ctx, "worktree", NoOwner, false, "")
	if err != nil {
		t.Fatal(err)
	}
	roster := owner
	for index := 1; index < maxPilotMembers; index++ {
		*caller = fmt.Sprintf("member-%d", index)
		roster, err = service.Join(ctx, "worktree")
		if err != nil {
			t.Fatal(err)
		}
	}
	before := recoverySnapshotBytes(t, service, original)
	current.Root = filepath.Join(filepath.Dir(original.Root), "current")
	*caller = "extra"
	_, err = service.RecoverInactiveOwner(ctx, "worktree", InactiveOwnerRecovery{
		ExpectedRoot: original.Root, ExpectedOwner: owner.Owner, ExpectedEpoch: owner.OwnerEpoch,
		ExpectedRevision: roster.Revision, Reason: "recorded owner exited",
	})
	if err == nil || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("full roster accepted a new successor: %v", err)
	}
	if after := recoverySnapshotBytes(t, service, original); !bytes.Equal(before, after) {
		t.Fatal("full roster refusal changed the exact snapshot")
	}
}

func TestFullPilotCanReplaceOnlyAProvenDeadOwnerWithoutUnusedSlots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, caller, _ := pilotService(t)
	origin, err := service.Take(ctx, "worktree", NoOwner, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n < maxPilotMembers; n++ {
		*caller = fmt.Sprintf("left-behind-%d", n)
		if _, err := service.Join(ctx, "worktree"); err != nil {
			t.Fatal(err)
		}
	}
	*caller = "replacement"
	service.Ports.OwnerStatus = func(string) (string, error) { return "unknown", nil }
	proven := false
	var proofError error
	service.Ports.PilotPeerGone = func(id, fence string) (bool, error) {
		if id != origin.Owner || fence != origin.Members[origin.Owner].SessionFence {
			t.Fatalf("takeover did not revalidate the exact old owner")
		}
		return proven, proofError
	}
	if _, err := service.Take(ctx, "worktree", "owner", true, "unknown owner"); err == nil {
		t.Fatal("forced takeover evicted a still uncertain owner at capacity")
	}
	proofError = errors.New("generation probe unavailable")
	if _, err := service.Take(ctx, "worktree", "owner", true, "probe failed"); !errors.Is(err, proofError) {
		t.Fatalf("takeover ignored unavailable owner proof: %v", err)
	}
	before, found, err := service.Store.Load(testCheckout())
	if err != nil || !found || len(before.Members) != maxPilotMembers || before.Owner != "owner" {
		t.Fatalf("failed takeover changed a full roster: %+v err=%v", before, err)
	}
	exhausted := before
	exhaustedPilot := *before.Pilot
	exhaustedPilot.RosterRevision = maxCounter
	exhausted.Pilot = &exhaustedPilot
	if err := exhausted.Take(TakeRequest{Caller: "replacement", ExpectedOwner: "owner", OwnerStatus: "inactive",
		At: testNow, replaceDeadPilotOwner: true}); err == nil || !strings.Contains(err.Error(), "counters") ||
		exhausted.Owner != "owner" || len(exhausted.Members) != maxPilotMembers {
		t.Fatalf("exhausted roster counter allowed slot mutation: %+v err=%v", exhausted, err)
	}
	proven, proofError = true, nil
	after, err := service.Take(ctx, "worktree", "owner", false, "")
	if err != nil {
		t.Fatal(err)
	}
	if after.Owner != "replacement" || len(after.Members) != maxPilotMembers ||
		after.OwnerEpoch != before.OwnerEpoch+1 || after.Pilot.RosterRevision != before.Pilot.RosterRevision+1 ||
		len(after.OwnerChanges) != len(before.OwnerChanges)+1 || after.OwnerChanges[len(before.OwnerChanges)].Previous != "owner" {
		t.Fatalf("atomic full-roster takeover did not preserve ownership history: %+v", after)
	}
	if _, present := after.Members["owner"]; present {
		t.Fatal("proven dead owner still has its original membership grant")
	}
	if after.Notices["replacement"].Previous != "owner" {
		t.Fatal("new owner did not receive the audited notice")
	}
}

func TestMovedFullPilotRecoversOnlyWithExactDeadOwnerProof(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	service, caller, _ := pilotService(t)
	original := testCheckout()
	original.Root = filepath.Join(t.TempDir(), "former-root")
	current := original
	service.Ports.Resolve = func(context.Context, string) (Checkout, error) { return current, nil }
	service.Ports.OwnerStatus = func(string) (string, error) { return "unknown", nil }

	before, err := service.Take(ctx, "worktree", NoOwner, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < maxPilotMembers; i++ {
		*caller = fmt.Sprintf("peer-%d", i)
		before, err = service.Join(ctx, "worktree")
		if err != nil {
			t.Fatal(err)
		}
	}
	snapshot := recoverySnapshotBytes(t, service, original)
	input := InactiveOwnerRecovery{
		ExpectedRoot: original.Root, ExpectedOwner: before.Owner, ExpectedEpoch: before.OwnerEpoch,
		ExpectedRevision: before.Revision, Reason: "verified exited pilot owner",
	}
	current.Root = filepath.Join(filepath.Dir(original.Root), "current-root")
	*caller = "replacement"
	var proofs []bool
	var proofErr error
	check, failAt := 0, 0
	service.Ports.PilotPeerGone = func(id, fence string) (bool, error) {
		if id != before.Owner || fence != before.Members[before.Owner].SessionFence {
			t.Fatalf("recovery probed a different owner or generation")
		}
		check++
		if proofErr != nil && check == failAt {
			return false, proofErr
		}
		if len(proofs) == 0 {
			t.Fatal("unexpected supplemental proof request")
		}
		answer := proofs[0]
		proofs = proofs[1:]
		return answer, nil
	}
	for _, probe := range [][]bool{{false}, {true, false}} {
		proofs = probe
		if _, err := service.RecoverInactiveOwner(ctx, "worktree", input); err == nil {
			t.Fatalf("recovered moved checkout without durable proof: %v", probe)
		}
		if after := recoverySnapshotBytes(t, service, original); !bytes.Equal(snapshot, after) {
			t.Fatalf("failed recovery changed original coordination state")
		}
	}
	proofErr = errors.New("native liveness unavailable")
	for _, fail := range []int{1, 2} {
		check, failAt = 0, fail
		proofs = []bool{true}
		if _, err := service.RecoverInactiveOwner(ctx, "worktree", input); !errors.Is(err, proofErr) {
			t.Fatalf("recovery ignored native liveness failure at check %d: %v", fail, err)
		}
		if after := recoverySnapshotBytes(t, service, original); !bytes.Equal(snapshot, after) {
			t.Fatalf("unavailable proof changed original coordination state")
		}
	}
	proofErr = nil
	proofs = []bool{true, true}
	after, err := service.RecoverInactiveOwner(ctx, "worktree", input)
	if err != nil {
		t.Fatal(err)
	}
	if len(proofs) != 0 || after.Checkout != current || after.Owner != "replacement" || len(after.Members) != maxPilotMembers ||
		after.Pilot.CheckoutID != before.Pilot.CheckoutID || after.Pilot.RosterRevision != before.Pilot.RosterRevision+1 ||
		len(after.CheckoutRebinds) != 1 || len(after.OwnerChanges) != len(before.OwnerChanges)+1 ||
		after.OwnerChanges[len(after.OwnerChanges)-1].Previous != before.Owner {
		t.Fatalf("audited recovery did not preserve checkout and owner history: %+v", after)
	}
	if _, stillJoined := after.Members[before.Owner]; stillJoined {
		t.Fatal("dead former owner retained its previous join")
	}
	persisted, found, err := service.Store.Load(current)
	if err != nil || !found || persisted.Owner != after.Owner || persisted.Pilot.CheckoutID != before.Pilot.CheckoutID {
		t.Fatalf("reopened fenced checkout differs from recovery: %+v, %v, %v", persisted, found, err)
	}
}

func TestMixedWorkspacePreservesLegacyAuthorityAndFencesNewCheckouts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _, marker := pilotService(t)
	checkout := testCheckout()
	service.Store.AllowLegacy = true
	*marker = ""
	assertAuthority := func(want bool) {
		t.Helper()
		if got, _, err := service.Store.MessageBoardSelection(checkout); err != nil || got != want {
			t.Fatalf("board authority = %v, %v, want %v", got, err, want)
		}
	}
	originalFence := service.Store.PilotFence
	refusal := errors.New("unavailable creation proof")
	service.Store.PilotFence = func(Checkout, string) (string, error) { return "", refusal }
	if _, _, err := service.Store.MessageBoardSelection(checkout); !errors.Is(err, refusal) {
		t.Fatalf("missing checkout fence error = %v", err)
	}
	service.Store.PilotFence = originalFence
	assertAuthority(false)
	*marker = "creation-fence"
	assertAuthority(true)
	*marker = ""
	legacy, err := service.Take(ctx, "worktree", NoOwner, false, "")
	if err != nil || legacy.Pilot != nil {
		t.Fatalf("legacy take = %+v, %v", legacy, err)
	}
	assertAuthority(false)
	*marker = "creation-fence"
	if _, _, err := service.Store.MessageBoardSelection(checkout); err == nil {
		t.Fatal("marked checkout accepted a legacy snapshot")
	}
	service, _, marker = pilotService(t)
	service.Store.AllowLegacy = true
	if _, err := service.Take(ctx, "worktree", NoOwner, false, ""); err != nil {
		t.Fatal(err)
	}
	assertAuthority(true)
	*marker = ""
	if _, _, err := service.Store.MessageBoardSelection(checkout); err == nil {
		t.Fatal("board checkout without its creation marker selected legacy authority")
	}
}
