// Package worktreecollab owns the opt-in current owner, participants, and
// private local inbox for one corroborated worktree. It never changes a Work
// Log claim or interprets historical owner events as simultaneous owners.
package worktreecollab

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	SchemaVersion       = 1
	pilotSchemaVersion  = 2
	MaxMessageBodyBytes = 64 << 10
	MaxPendingPerPeer   = 128
	MaxStoredMessages   = 4096
	NoOwner             = "none"
)

var ErrConflict = errors.New("worktree coordination conflict")

// Checkout binds coordination state to Git's registered worktree identity.
// Root is presentation/relocation evidence; GitDir and CommonDir identify the
// linked checkout and canonical repository independently of path aliases.
type Checkout struct {
	ID        string `json:"id"`
	Root      string `json:"root"`
	GitDir    string `json:"git_dir"`
	CommonDir string `json:"common_dir"`
}

// ObservedOwner is an exact observation of legacy custody before the first
// coordination state is published. ID is opaque when WB cannot bind a live
// registered session to the historical event.
type ObservedOwner struct {
	ID        string
	SessionID string
	Status    string // live, inactive, or unknown
}

type Member struct {
	JoinedAt     time.Time `json:"joined_at"`
	JoinID       string    `json:"join_id,omitempty"`
	SessionFence string    `json:"session_fence,omitempty"`
}

type OwnerChange struct {
	Epoch    uint64    `json:"epoch"`
	Previous string    `json:"previous"`
	Current  string    `json:"current"`
	Actor    string    `json:"actor"`
	Reason   string    `json:"reason,omitempty"`
	Forced   bool      `json:"forced,omitempty"`
	At       time.Time `json:"at"`
}

// CheckoutRebind records an explicit recovery when Git reuses a linked
// worktree's administrative directory after the former checkout root has
// been retired. It changes only the presentation root; the checkout ID,
// GitDir, and CommonDir remain identical.
type CheckoutRebind struct {
	PreviousRoot string    `json:"previous_root"`
	CurrentRoot  string    `json:"current_root"`
	Actor        string    `json:"actor"`
	At           time.Time `json:"at"`
}

type Message struct {
	ID         string    `json:"id"`
	Sequence   uint64    `json:"sequence"`
	Sender     string    `json:"sender"`
	Recipient  string    `json:"recipient"`
	Kind       string    `json:"kind"`
	Body       string    `json:"body"`
	Digest     string    `json:"digest"`
	OwnerEpoch uint64    `json:"owner_epoch"`
	RecordedAt time.Time `json:"recorded_at"`
	ConsumedAt time.Time `json:"consumed_at,omitempty"`
}

type SendReceipt struct {
	MessageID  string   `json:"message_id"`
	Sender     string   `json:"sender"`
	Recipients []string `json:"recipients"`
	Kind       string   `json:"kind"`
	Body       string   `json:"body"`
	Digest     string   `json:"digest"`
	OwnerEpoch uint64   `json:"owner_epoch"`
}

// State is one atomically published private snapshot. Owner notices and audit
// are separate from ordinary inbox capacity, so a full user inbox cannot
// prevent a transfer or recovery.
type State struct {
	Pilot           *PilotState            `json:"messageboard_pilot,omitempty"`
	Version         int                    `json:"version"`
	Checkout        Checkout               `json:"checkout"`
	Revision        uint64                 `json:"revision"`
	Owner           string                 `json:"owner"`
	OwnerEpoch      uint64                 `json:"owner_epoch"`
	Members         map[string]Member      `json:"members"`
	OwnerChanges    []OwnerChange          `json:"owner_changes"`
	CheckoutRebinds []CheckoutRebind       `json:"checkout_rebinds,omitempty"`
	Notices         map[string]OwnerChange `json:"notices"`
	Inboxes         map[string][]Message   `json:"inboxes"`
	Requests        map[string]SendReceipt `json:"requests"`
	Cursors         map[string]uint64      `json:"cursors"`
}

type TakeRequest struct {
	Caller                string
	ExpectedOwner         string
	Legacy                ObservedOwner
	OwnerStatus           string
	Force                 bool
	Reason                string
	At                    time.Time
	replaceDeadPilotOwner bool
}

// InactiveOwnerRecovery is one explicit, exactly-bound repair of a stale
// checkout root whose recorded owner is inactive, or unknown with explicit
// user handoff approval. Every field is an
// observation the caller must state exactly, so nothing is inferred from age,
// a worker label, or Git's reused registration name. OwnerStatus is the
// corroborated status of ExpectedOwner; it is never inferred from approval.
// The caller is a separately corroborated live session.
type InactiveOwnerRecovery struct {
	// HandoffApproval records explicit operator authority for unknown-owner
	// recovery. It never admits a live owner or an unreadable status.
	HandoffApproval       string
	ExpectedRoot          string
	ExpectedOwner         string
	ExpectedEpoch         uint64
	ExpectedRevision      uint64
	OwnerStatus           string
	Actor                 string
	Reason                string
	At                    time.Time
	replaceDeadPilotOwner bool
}

// coordinationBinding is the exact coordination tuple a transition compared or
// produced. It is encoded inside existing audit text so the binding stays
// reconstructible without adding a persisted schema.
type coordinationBinding struct {
	Root     string `json:"root"`
	Owner    string `json:"owner"`
	Epoch    uint64 `json:"epoch"`
	Revision uint64 `json:"revision"`
}

// inactiveOwnerRecoveryAudit is the canonical, unambiguous evidence stored in
// the existing OwnerChange.Reason field for one inactive-owner recovery. JSON
// keeps the operator's supplied reason byte-exact and separates every field, so
// no path, owner, epoch or revision can be confused with another by
// concatenation. Later revision-changing operations cannot rewrite it.
type inactiveOwnerRecoveryAudit struct {
	HandoffApproval string              `json:"handoff_approval,omitempty"`
	OwnerStatus     string              `json:"owner_status,omitempty"`
	Reason          string              `json:"reason"`
	Expected        coordinationBinding `json:"expected"`
	Resulting       coordinationBinding `json:"resulting"`
}

// auditReason encodes the comparison this recovery performed and the transition
// it published. The resulting tuple is the one the caller's revision and epoch
// advance to, so an audit reader can rebuild the exact CAS binding later.
//
// Every audited field is a string or an unsigned integer and the audit type has
// no marshal hook, so encoding this value cannot fail. The encoder's error is
// returned unchanged rather than replaced with a message of the recovery's own,
// so the canonical bytes remain the only thing the audit can hold.
func (recovery InactiveOwnerRecovery) auditReason(checkout Checkout) (string, error) {
	encoded, err := json.Marshal(inactiveOwnerRecoveryAudit{
		Reason:          strings.TrimSpace(recovery.Reason),
		HandoffApproval: recovery.HandoffApproval,
		OwnerStatus:     recovery.handoffOwnerStatus(),
		Expected: coordinationBinding{
			Root: recovery.ExpectedRoot, Owner: recovery.ExpectedOwner,
			Epoch: recovery.ExpectedEpoch, Revision: recovery.ExpectedRevision,
		},
		Resulting: coordinationBinding{
			Root: checkout.Root, Owner: recovery.Actor,
			Epoch: recovery.ExpectedEpoch + 1, Revision: recovery.ExpectedRevision + 1,
		},
	})
	return string(encoded), err
}

func validID(value string) bool {
	if value == "" || len(value) > 128 || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if character < '!' || character > '~' || character == '/' || character == '\\' {
			return false
		}
	}
	return true
}

func (checkout Checkout) Validate() error {
	if !validID(checkout.ID) || strings.IndexFunc(checkout.ID, func(character rune) bool {
		return character != '-' && character != '_' && (character < '0' || character > '9') &&
			(character < 'A' || character > 'Z') && (character < 'a' || character > 'z')
	}) >= 0 || checkout.Root == "" || checkout.GitDir == "" || checkout.CommonDir == "" {
		return fmt.Errorf("coordination checkout identity is incomplete")
	}
	return nil
}

func New(checkout Checkout) (State, error) {
	if err := checkout.Validate(); err != nil {
		return State{}, err
	}
	return State{Version: SchemaVersion, Checkout: checkout, Members: map[string]Member{},
		Notices: map[string]OwnerChange{}, Inboxes: map[string][]Message{},
		Requests: map[string]SendReceipt{}, Cursors: map[string]uint64{}}, nil
}

var errCheckoutMismatch = errors.New("coordination state does not match the exact checkout")

func (state State) Validate(checkout Checkout) error {
	if err := state.validateEnvelope(); err != nil {
		return err
	}
	if state.Checkout != checkout {
		return errCheckoutMismatch
	}
	return nil
}

func (state State) validateEnvelope() error {
	if !state.validVersion() || !validID(state.Owner) {
		return fmt.Errorf("coordination state version or owner is invalid")
	}
	if _, ok := state.Members[state.Owner]; !ok {
		return fmt.Errorf("coordination owner is not joined")
	}
	if state.Members == nil || state.Inboxes == nil || state.Requests == nil || state.Cursors == nil || state.Notices == nil {
		return fmt.Errorf("coordination state collections are incomplete")
	}
	return state.validatePilot()
}

// ValidateRebind permits only an exact root-path correction for the same
// checkout identity, after the caller supplies the root observed before the
// worktree path changed. All other checkout fields remain strictly bound.
func (state State) ValidateRebind(checkout Checkout, expectedRoot string) error {
	if err := state.validateEnvelope(); err != nil {
		return err
	}
	if expectedRoot == "" || !filepath.IsAbs(expectedRoot) || filepath.Clean(expectedRoot) != expectedRoot ||
		expectedRoot == checkout.Root || state.Checkout.Root != expectedRoot ||
		state.Checkout.ID != checkout.ID || state.Checkout.GitDir != checkout.GitDir || state.Checkout.CommonDir != checkout.CommonDir {
		return fmt.Errorf("coordination rebind does not match the exact prior and current checkout identities")
	}
	return nil
}

// maxCounter is the last value a monotonic coordination counter may hold. A
// transition that cannot advance one of them refuses instead of wrapping.
const maxCounter = ^uint64(0)

func (recovery InactiveOwnerRecovery) validate() error {
	return recovery.validateWithOwner(recovery.allowsOwnerStatus(recovery.OwnerStatus))
}

func (recovery InactiveOwnerRecovery) validateWithOwner(ownerAuthorized bool) error {
	if !validID(recovery.Actor) || recovery.Actor == NoOwner || recovery.At.IsZero() {
		return fmt.Errorf("inactive owner recovery requires a corroborated caller and timestamp")
	}
	if !validID(recovery.ExpectedOwner) || recovery.ExpectedOwner == NoOwner {
		return fmt.Errorf("inactive owner recovery requires the exact recorded owner; unowned coordination takes ownership instead")
	}
	if recovery.ExpectedOwner == recovery.Actor {
		return fmt.Errorf("inactive owner recovery requires a caller distinct from the inactive owner")
	}
	if recovery.ExpectedEpoch == 0 || recovery.ExpectedRevision == 0 {
		return fmt.Errorf("inactive owner recovery requires the exact recorded owner epoch and coordination revision")
	}
	if !ownerAuthorized {
		return fmt.Errorf("inactive owner recovery requires a proven inactive owner; observed %q", recovery.OwnerStatus)
	}
	if strings.TrimSpace(recovery.Reason) == "" {
		return fmt.Errorf("inactive owner recovery requires an audited reason")
	}
	return nil
}

// RecoverInactiveOwner publishes one coherent recovery: the retired root
// becomes the current root, the recorded inactive owner is replaced by the
// caller, the owner epoch and coordination revision advance by exactly one, and
// one root-rebind plus one ownership-change audit record are appended. It never
// publishes a rebind bound to the old owner, and it refuses a repeated request
// for the transition it already completed instead of advancing the epoch twice.
func (state *State) RecoverInactiveOwner(checkout Checkout, recovery InactiveOwnerRecovery) error {
	return state.recoverInactiveOwner(checkout, recovery, "")
}

func (state *State) recoverInactiveOwner(checkout Checkout, recovery InactiveOwnerRecovery, pilotFence string) error {
	if state == nil {
		return fmt.Errorf("inactive owner recovery requires coordination state")
	}
	if err := recovery.validate(); err != nil {
		return err
	}
	if state.completedInactiveOwnerRecovery(checkout, recovery) {
		return fmt.Errorf("%w: this inactive owner recovery already completed; inspect the current coordination state instead of recovering twice", ErrConflict)
	}
	if err := state.ValidateRebind(checkout, recovery.ExpectedRoot); err != nil {
		return err
	}
	if state.Owner != recovery.ExpectedOwner {
		return fmt.Errorf("%w: expected owner %s, observed %s", ErrConflict, recovery.ExpectedOwner, state.Owner)
	}
	if state.OwnerEpoch != recovery.ExpectedEpoch {
		return fmt.Errorf("%w: expected owner epoch %d, observed %d", ErrConflict, recovery.ExpectedEpoch, state.OwnerEpoch)
	}
	if state.Revision != recovery.ExpectedRevision {
		return fmt.Errorf("%w: expected coordination revision %d, observed %d", ErrConflict, recovery.ExpectedRevision, state.Revision)
	}
	if state.OwnerEpoch == maxCounter || state.Revision == maxCounter {
		return fmt.Errorf("coordination counters are exhausted; refusing to wrap an inactive owner recovery")
	}
	if state.Pilot != nil && !validID(pilotFence) {
		return fmt.Errorf("inactive owner recovery requires the pilot session generation")
	}
	// Publish only once the canonical audit exists: when the audit cannot be
	// encoded, nothing is applied and that error is the whole result, so a
	// snapshot can never hold a transition without its exact CAS binding.
	reason, err := recovery.auditReason(checkout)
	if err == nil {
		if _, joined := state.Members[recovery.Actor]; !joined {
			state.reclaimPilotOwnerSlot(recovery.Actor, recovery.replaceDeadPilotOwner)
			if err := state.takeMember(recovery.Actor, recovery.At); err != nil {
				return err
			}
		}
		state.bindPilotActor(recovery.Actor, pilotFence)
		state.Checkout = checkout
		state.Owner = recovery.Actor
		state.OwnerEpoch++
		state.Revision++
		state.CheckoutRebinds = append(state.CheckoutRebinds, CheckoutRebind{
			PreviousRoot: recovery.ExpectedRoot, CurrentRoot: checkout.Root, Actor: recovery.Actor, At: recovery.At.UTC(),
		})
		state.recordChange(OwnerChange{Epoch: state.OwnerEpoch, Previous: recovery.ExpectedOwner, Current: recovery.Actor,
			Actor: recovery.Actor, Reason: reason, Forced: recovery.HandoffApproval != "", At: recovery.At.UTC()})
	}
	return err
}

// completedInactiveOwnerRecovery recognizes exactly the durable transition this
// request would publish. Only an identical current owner, root, epoch, revision,
// rebind record and ownership event qualifies, so a changed request, a later
// transition, or another owner can never turn a retry into a permissive shortcut.
func (state State) completedInactiveOwnerRecovery(checkout Checkout, recovery InactiveOwnerRecovery) bool {
	if recovery.ExpectedEpoch == maxCounter || recovery.ExpectedRevision == maxCounter {
		return false
	}
	if state.Owner != recovery.Actor || state.OwnerEpoch != recovery.ExpectedEpoch+1 ||
		state.Revision != recovery.ExpectedRevision+1 || state.Checkout != checkout {
		return false
	}
	if len(state.CheckoutRebinds) == 0 || len(state.OwnerChanges) == 0 {
		return false
	}
	rebind := state.CheckoutRebinds[len(state.CheckoutRebinds)-1]
	if rebind.PreviousRoot != recovery.ExpectedRoot || rebind.CurrentRoot != checkout.Root || rebind.Actor != recovery.Actor {
		return false
	}
	change := state.OwnerChanges[len(state.OwnerChanges)-1]
	return change.Epoch == state.OwnerEpoch && change.Previous == recovery.ExpectedOwner &&
		change.Current == recovery.Actor && change.Actor == recovery.Actor
}

func (state *State) Take(request TakeRequest) error {
	if state == nil || !validID(request.Caller) || request.Caller == NoOwner || request.At.IsZero() ||
		!validID(request.ExpectedOwner) {
		return fmt.Errorf("take ownership requires caller, expected owner, and time")
	}
	if !state.validVersion() || state.Members == nil || state.Notices == nil || state.Inboxes == nil || state.Requests == nil || state.Cursors == nil {
		return fmt.Errorf("take ownership requires initialized coordination state")
	}
	observed, status := state.Owner, request.OwnerStatus
	if observed == "" {
		if request.Legacy.ID == "" && (request.Legacy.Status != "" || request.Legacy.SessionID != "") {
			return fmt.Errorf("legacy ownership evidence is unresolved without an exact observation ID")
		}
		observed, status = request.Legacy.ID, request.Legacy.Status
		if observed == "" {
			observed = NoOwner
		}
	}
	if observed != request.ExpectedOwner {
		return fmt.Errorf("%w: expected owner %s, observed %s", ErrConflict, request.ExpectedOwner, observed)
	}
	if observed == request.Caller && state.Owner == request.Caller {
		return nil
	}
	selfLegacy := state.Owner == "" && request.Legacy.SessionID == request.Caller && observed != NoOwner
	if observed != NoOwner && !selfLegacy && status != "inactive" {
		if !request.Force || strings.TrimSpace(request.Reason) == "" {
			return fmt.Errorf("live or uncertain owner takeover requires --force and --reason")
		}
	}
	if request.replaceDeadPilotOwner && state.needsPilotOwnerSlot(request.Caller) &&
		(state.Pilot.RosterRevision == maxCounter || state.OwnerEpoch == maxCounter || state.Revision == maxCounter) {
		return fmt.Errorf("isolated MessageBoard custody counters are exhausted")
	}
	state.reclaimPilotOwnerSlot(request.Caller, request.replaceDeadPilotOwner)
	if err := state.takeMember(request.Caller, request.At); err != nil {
		return err
	}
	state.Owner = request.Caller
	state.OwnerEpoch++
	state.Revision++
	state.recordChange(OwnerChange{Epoch: state.OwnerEpoch, Previous: observed, Current: request.Caller,
		Actor: request.Caller, Reason: strings.TrimSpace(request.Reason), Forced: request.Force, At: request.At.UTC()})
	return nil
}

func (state *State) Join(caller string, at time.Time) error {
	if state == nil || !validID(caller) || caller == NoOwner || at.IsZero() || state.Owner == "" {
		return fmt.Errorf("join requires an initialized owner and registered session")
	}
	if _, found := state.Members[caller]; found {
		return nil
	}
	if err := state.takeMember(caller, at); err != nil {
		return err
	}
	state.Revision++
	return nil
}

func (state *State) Leave(caller string) error {
	if state == nil || !validID(caller) || state.Owner == "" {
		return fmt.Errorf("leave requires an initialized owner and registered session")
	}
	if state.Owner == caller {
		return fmt.Errorf("current owner must transfer ownership before leaving")
	}
	if _, found := state.Members[caller]; !found {
		return nil
	}
	if state.Pilot != nil {
		if state.Pilot.RosterRevision == maxCounter {
			return fmt.Errorf("isolated MessageBoard roster revision is exhausted")
		}
		state.Pilot.RosterRevision++
		delete(state.Notices, caller)
	}
	delete(state.Members, caller)
	state.Revision++
	return nil
}

func (state *State) Transfer(caller, successor string, successorLive bool, at time.Time) error {
	if state == nil || !validID(caller) || !validID(successor) || at.IsZero() || state.Owner != caller {
		return fmt.Errorf("transfer requires the authenticated current owner and successor")
	}
	if !successorLive {
		return fmt.Errorf("transfer successor is not live")
	}
	if _, found := state.Members[successor]; !found {
		return fmt.Errorf("transfer successor is not joined")
	}
	if successor == caller {
		return nil
	}
	state.Owner = successor
	state.OwnerEpoch++
	state.Revision++
	state.recordChange(OwnerChange{Epoch: state.OwnerEpoch, Previous: caller, Current: successor,
		Actor: caller, At: at.UTC()})
	return nil
}

func (state *State) recordChange(change OwnerChange) {
	state.OwnerChanges = append(state.OwnerChanges, change)
	for member := range state.Members {
		state.Notices[member] = change
	}
}

type SendRequest struct {
	Sender         string
	Recipients     []string
	IdempotencyKey string
	MessageID      string
	Kind           string
	Body           string
	At             time.Time
}

func digest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func (state *State) Send(request SendRequest) (SendReceipt, bool, error) {
	if state == nil || state.Pilot != nil || !validID(request.Sender) || !validID(request.IdempotencyKey) ||
		!validID(request.MessageID) || request.At.IsZero() || request.Kind != "text" ||
		len(request.Body) > MaxMessageBodyBytes || len(request.Recipients) == 0 {
		return SendReceipt{}, false, fmt.Errorf("message request is invalid or exceeds its size limit")
	}
	if _, joined := state.Members[request.Sender]; !joined {
		return SendReceipt{}, false, fmt.Errorf("message sender is not joined")
	}
	recipients := slices.Clone(request.Recipients)
	slices.Sort(recipients)
	for index, recipient := range recipients {
		if !validID(recipient) || (index > 0 && recipient == recipients[index-1]) {
			return SendReceipt{}, false, fmt.Errorf("message recipients must be unique session IDs")
		}
	}
	key := request.IdempotencyKey
	if prior, found := state.Requests[key]; found {
		if prior.Sender != request.Sender || prior.Kind != request.Kind || prior.Body != request.Body ||
			!slices.Equal(prior.Recipients, recipients) {
			return SendReceipt{}, false, fmt.Errorf("%w: idempotency key denotes different message bytes or recipients", ErrConflict)
		}
		return prior, true, nil
	}
	if strings.TrimSpace(request.Body) == "" {
		return SendReceipt{}, false, fmt.Errorf("new messages require non-empty text")
	}
	if len(state.Requests) >= MaxStoredMessages {
		return SendReceipt{}, false, fmt.Errorf("message storage is full")
	}
	for _, prior := range state.Requests {
		if prior.MessageID == request.MessageID {
			return SendReceipt{}, false, fmt.Errorf("%w: message ID already recorded", ErrConflict)
		}
	}
	for _, recipient := range recipients {
		if _, joined := state.Members[recipient]; !joined {
			return SendReceipt{}, false, fmt.Errorf("message recipient %s is not joined", recipient)
		}
		pending := 0
		for _, message := range state.Inboxes[recipient] {
			if message.ConsumedAt.IsZero() {
				pending++
			}
		}
		if pending >= MaxPendingPerPeer {
			return SendReceipt{}, false, fmt.Errorf("recipient %s inbox is full", recipient)
		}
	}
	receipt := SendReceipt{MessageID: request.MessageID, Sender: request.Sender,
		Recipients: recipients, Kind: request.Kind, Body: request.Body,
		Digest: digest(request.Body), OwnerEpoch: state.OwnerEpoch}
	for _, recipient := range recipients {
		state.Inboxes[recipient] = append(state.Inboxes[recipient], Message{
			ID: request.MessageID, Sequence: uint64(len(state.Inboxes[recipient]) + 1), Sender: request.Sender,
			Recipient: recipient, Kind: request.Kind, Body: request.Body, Digest: receipt.Digest,
			OwnerEpoch: state.OwnerEpoch, RecordedAt: request.At.UTC(),
		})
	}
	state.Requests[key] = receipt
	state.Revision++
	return receipt, false, nil
}

func (state *State) Inbox(recipient string) ([]Message, error) {
	if state == nil || !validID(recipient) {
		return nil, fmt.Errorf("recipient session ID is required")
	}
	if _, joined := state.Members[recipient]; !joined {
		return nil, fmt.Errorf("recipient is not joined")
	}
	var unread []Message
	for _, message := range state.Inboxes[recipient] {
		if message.ConsumedAt.IsZero() {
			unread = append(unread, message)
		}
	}
	return unread, nil
}

func (state *State) Ack(recipient, messageID, messageDigest string, at time.Time) (uint64, error) {
	if state == nil || state.Pilot != nil || !validID(recipient) || !validID(messageID) || at.IsZero() {
		return 0, fmt.Errorf("ack requires recipient, message ID and time")
	}
	if _, joined := state.Members[recipient]; !joined {
		return 0, fmt.Errorf("ack recipient is not joined")
	}
	for index := range state.Inboxes[recipient] {
		message := &state.Inboxes[recipient][index]
		if message.ID != messageID {
			continue
		}
		if message.Digest != messageDigest {
			return 0, fmt.Errorf("%w: message digest differs", ErrConflict)
		}
		if !message.ConsumedAt.IsZero() {
			return state.Cursors[recipient], nil
		}
		message.ConsumedAt = at.UTC()
		for _, item := range state.Inboxes[recipient] {
			if item.Sequence <= state.Cursors[recipient] {
				continue
			}
			if item.Sequence != state.Cursors[recipient]+1 || item.ConsumedAt.IsZero() {
				break
			}
			state.Cursors[recipient]++
		}
		state.Revision++
		return state.Cursors[recipient], nil
	}
	return 0, fmt.Errorf("message %s is not in recipient inbox", messageID)
}

// Explicit handoff authority is a distinct route, never evidence of inactivity.
func (recovery InactiveOwnerRecovery) allowsOwnerStatus(status string) bool {
	if recovery.HandoffApproval != "" {
		return strings.TrimSpace(recovery.HandoffApproval) != "" && status == "unknown"
	}
	return status == "inactive"
}
func (recovery InactiveOwnerRecovery) handoffOwnerStatus() string {
	if recovery.HandoffApproval != "" {
		return recovery.OwnerStatus
	}
	return ""
}
