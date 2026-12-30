package worktreecollab

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/worktreelayout"
	"github.com/sneat-dev/wb/internal/worktreesecure"
)

const directoryName = "worktree-collaboration"

type lockFile interface {
	TryLockContext(context.Context, time.Duration) (bool, error)
	Unlock() error
}

// StorePorts are one store invocation's durable boundaries. Callers normally
// use NewStore; tests can fail a specific boundary without global hooks.
type StorePorts struct {
	OpenHome  func(string, bool) (*os.File, error)
	OpenChild func(*os.File, string, bool, worktreesecure.ValidSegment) (*os.File, error)
	Read      func(*os.File, string, any) error
	Write     func(*os.File, string, any, os.FileMode) error
	Lock      func(string) lockFile
	Remove    func(*os.File, string) error
}

// Store keeps one checkout's snapshot under WB's private state directory. A
// stable per-checkout lock serializes all changes; the lock file is retained so
// another process cannot acquire a different inode for the same identity.
type Store struct {
	Home  string
	Ports StorePorts
	// PilotFence is set only for a separately verified disposable pilot root.
	PilotFence func(Checkout, string) (string, error)
	// AllowLegacy permits existing legacy snapshots alongside MessageBoard
	// snapshots. A fence verifier can return an empty fence for a checkout
	// without a MessageBoard creation marker.
	AllowLegacy bool
	// CheckSelection revalidates the scoped CLI selection under the checkout lock.
	CheckSelection   func(Checkout, State, bool) error
	pilotMemberFence func(string) (string, error)
	pilotPeerGone    func(string, string) (bool, error)
}

func NewStore(home string) Store {
	return Store{Home: home, Ports: StorePorts{
		OpenHome:  worktreesecure.OpenAbsoluteDirectoryNoFollow,
		OpenChild: worktreesecure.OpenPrivateChild,
		Read:      filewrite.ReadJSONAt,
		Write:     filewrite.WriteJSONAtomicAt,
		Lock:      func(path string) lockFile { return flock.New(path) },
		Remove:    filewrite.RemoveAt,
	}}
}

// Load reads an atomically published snapshot through held private directories.
// It never creates the home, coordination directory, lock file, or snapshot.
// Mutations must still use WithLocked and recheck all authority under its lock.
func (store Store) Load(checkout Checkout) (State, bool, error) {
	state, err := New(checkout)
	if err != nil {
		return State{}, false, err
	}
	if store.Ports.OpenHome == nil || store.Ports.OpenChild == nil || store.Ports.Read == nil {
		return State{}, false, fmt.Errorf("coordination read boundaries are incomplete")
	}
	home, err := store.Ports.OpenHome(store.Home, false)
	if errors.Is(err, os.ErrNotExist) {
		return state, false, nil
	}
	if err != nil {
		return State{}, false, fmt.Errorf("open private coordination home: %w", err)
	}
	defer func() { _ = home.Close() }()
	directory, err := store.Ports.OpenChild(home, directoryName, false, worktreelayout.ValidSafeSegment)
	if errors.Is(err, os.ErrNotExist) {
		held, statErr := home.Stat()
		current, pathErr := os.Lstat(store.Home)
		if statErr != nil || pathErr != nil || !current.IsDir() || !os.SameFile(held, current) {
			return State{}, false, fmt.Errorf("coordination home changed during inspection")
		}
		if _, pathErr := os.Lstat(filepath.Join(store.Home, directoryName)); !errors.Is(pathErr, os.ErrNotExist) {
			return State{}, false, fmt.Errorf("coordination directory changed during inspection: %v", pathErr)
		}
		return state, false, nil
	}
	if err != nil {
		return State{}, false, fmt.Errorf("open private coordination directory: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := store.directoryMatches(home, directory); err != nil {
		return State{}, false, err
	}
	err = store.Ports.Read(directory, checkout.ID+".json", &state)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return State{}, false, fmt.Errorf("read coordination state: %w", err)
	}
	if err := store.directoryMatches(home, directory); err != nil {
		return State{}, false, err
	}
	if errors.Is(err, os.ErrNotExist) {
		return state, false, nil
	}
	if err := state.Validate(checkout); err != nil {
		return State{}, false, err
	}
	if err := store.qualifyPilot(&state, true, checkout); err != nil {
		return State{}, false, err
	}
	return state, true, nil
}

// Remove deletes the checkout's snapshot, under the per-checkout lock, only
// when it records exactly this checkout. A missing snapshot is a no-op, and a
// snapshot that belongs to a different checkout (Git reuses linked-worktree
// names, so the ID can outlive its root) is left alone and reported as nil.
func (store Store) Remove(ctx context.Context, checkout Checkout) error {
	if store.Ports.Remove == nil {
		return fmt.Errorf("coordination remove boundary is incomplete")
	}
	_, err := store.withLockedAt(ctx, checkout, "", nil, func(directory *os.File, _ *State, found bool) error {
		if !found {
			return nil
		}
		// Unlink through the held directory, never its pathname, so a directory
		// swapped in after the lock cannot lose a snapshot.
		if err := store.Ports.Remove(directory, checkout.ID+".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove coordination state: %w", err)
		}
		return nil
	})
	if errors.Is(err, errCheckoutMismatch) {
		return nil
	}
	return err
}

// WithLocked loads, validates, and optionally publishes a snapshot while one
// cross-process lock is held. The callback must not mutate external authority
// before it returns: a failed callback never writes coordination state. A
// missing snapshot is distinct from an initialized but unowned state.
func (store Store) WithLocked(ctx context.Context, checkout Checkout, change func(*State, bool) error) (result State, returnErr error) {
	return store.withLocked(ctx, checkout, "", nil, change)
}

// Rebind changes a stale snapshot's root only after an explicit expected-root
// comparison. The caller must be the current owner, the previous root must
// already be absent, and every Git identity field must match. The snapshot
// write remains under the normal per-checkout lock.
func (store Store) Rebind(ctx context.Context, checkout Checkout, expectedRoot, actor string, at time.Time) (State, error) {
	if !validID(actor) || actor == NoOwner || at.IsZero() {
		return State{}, fmt.Errorf("checkout rebind requires an admitted actor and timestamp")
	}
	if err := checkout.Validate(); err != nil {
		return State{}, err
	}
	// The locked change callback validates expectedRoot against the prior checkout
	// before changing the revision, so this hook only checks that the path is retired.
	ensureOldRootAbsent := func() error {
		if _, err := os.Lstat(expectedRoot); err == nil {
			return fmt.Errorf("expected previous checkout root still exists; refusing rebind")
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect expected previous checkout root: %w", err)
		}
		return nil
	}
	return store.withLocked(ctx, checkout, expectedRoot, ensureOldRootAbsent, func(state *State, found bool) error {
		if !found {
			return fmt.Errorf("coordination is not initialized")
		}
		if err := state.ValidateRebind(checkout, expectedRoot); err != nil {
			return err
		}
		if state.Owner != actor {
			return fmt.Errorf("checkout rebind requires the corroborated current owner")
		}
		if _, err := verifyPilotActor(state, actor, store.pilotMemberFence); err != nil {
			return err
		}
		state.Checkout = checkout
		state.Revision++
		state.CheckoutRebinds = append(state.CheckoutRebinds, CheckoutRebind{
			PreviousRoot: expectedRoot, CurrentRoot: checkout.Root, Actor: actor, At: at.UTC(),
		})
		return nil
	})
}

// requireAbsentPreviousRoot rechecks, without following links, that a retired
// checkout root does not exist. Inactive-owner recovery calls it before the
// final observations and again at the publication boundary.
func requireAbsentPreviousRoot(root string) error {
	if _, err := os.Lstat(root); err == nil {
		return fmt.Errorf("expected previous checkout root still exists; refusing inactive owner recovery")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect expected previous checkout root: %w", err)
	}
	return nil
}

// RecoverInactiveOwner publishes the explicit recovery that repairs a stale
// root and replaces a recorded owner proven inactive, or unknown with explicit
// user handoff approval. It shares the one
// per-checkout lock with every other transition, and revalidate runs under that
// lock immediately before the single atomic write, so a caller must re-corroborate
// the invoking session, the current checkout's Git identity, the retired root's
// absence, and the old owner's permitted observed status after the CAS comparison.
func (store Store) RecoverInactiveOwner(ctx context.Context, checkout Checkout, recovery InactiveOwnerRecovery, revalidate func() error) (State, error) {
	var validate func(bool) error
	if revalidate != nil {
		validate = func(bool) error { return revalidate() }
	}
	return store.recoverInactiveOwner(ctx, checkout, recovery, validate)
}

func (store Store) recoverInactiveOwner(ctx context.Context, checkout Checkout, recovery InactiveOwnerRecovery, revalidate func(bool) error) (State, error) {
	if err := recovery.validateWithOwner(store.pilotPeerGone != nil || recovery.allowsOwnerStatus(recovery.OwnerStatus)); err != nil {
		return State{}, err
	}
	if err := checkout.Validate(); err != nil {
		return State{}, err
	}
	if revalidate == nil {
		return State{}, fmt.Errorf("inactive owner recovery requires final revalidation")
	}
	var recovered *State
	var ownerProof string
	beforeWrite := func() error {
		if err := requireAbsentPreviousRoot(recovery.ExpectedRoot); err != nil {
			return err
		}
		if err := revalidate(ownerProof != ""); err != nil {
			return err
		}
		if _, err := verifyPilotActor(recovered, recovery.Actor, store.pilotMemberFence); err != nil {
			return err
		}
		if ownerProof != "" {
			gone, err := store.pilotPeerGone(recovery.ExpectedOwner, ownerProof)
			if err != nil {
				return err
			}
			if !gone {
				return fmt.Errorf("recorded owner generation is no longer proven gone")
			}
		}
		// The observations above take time, so the retired path can be recreated
		// while they all succeed. Recheck its absence at the publication boundary:
		// a path that reappears during a successful revalidation must refuse rather
		// than let a recreated root inherit the repaired identity.
		return requireAbsentPreviousRoot(recovery.ExpectedRoot)
	}
	return store.withLocked(ctx, checkout, recovery.ExpectedRoot, beforeWrite, func(state *State, found bool) error {
		if !found {
			return fmt.Errorf("coordination is not initialized")
		}
		fence, err := verifyPilotActor(state, recovery.Actor, store.pilotMemberFence)
		if err != nil {
			return err
		}
		ownerProof, err = verifiedDeadPilotOwner(state, recovery.ExpectedOwner, store.pilotPeerGone)
		if err != nil {
			return err
		}
		if ownerProof != "" {
			recovery.OwnerStatus = "inactive"
			recovery.replaceDeadPilotOwner = true
		}
		if err := state.recoverInactiveOwner(checkout, recovery, fence); err != nil {
			return err
		}
		recovered = state
		return nil
	})
}

func (store Store) withLocked(ctx context.Context, checkout Checkout, allowedPreviousRoot string, beforeWrite func() error, change func(*State, bool) error) (State, error) {
	if _, err := New(checkout); err != nil {
		return State{}, err
	}
	if change == nil {
		return State{}, fmt.Errorf("coordination operation is required")
	}
	return store.withLockedAt(ctx, checkout, allowedPreviousRoot, beforeWrite, func(_ *os.File, state *State, found bool) error {
		return change(state, found)
	})
}

// withLockedAt also hands the change the held private directory, for changes
// that must act on the snapshot directory itself.
func (store Store) withLockedAt(ctx context.Context, checkout Checkout, allowedPreviousRoot string, beforeWrite func() error, change func(*os.File, *State, bool) error) (result State, returnErr error) {
	state, err := New(checkout)
	if err != nil {
		return State{}, err
	}
	if store.Ports.OpenHome == nil || store.Ports.OpenChild == nil || store.Ports.Read == nil || store.Ports.Write == nil || store.Ports.Lock == nil {
		return State{}, fmt.Errorf("coordination store boundaries are incomplete")
	}
	home, err := store.Ports.OpenHome(store.Home, true)
	if err != nil {
		return State{}, fmt.Errorf("open private coordination home: %w", err)
	}
	defer func() { _ = home.Close() }()
	directory, err := store.Ports.OpenChild(home, directoryName, true, worktreelayout.ValidSafeSegment)
	if err != nil {
		return State{}, fmt.Errorf("open private coordination directory: %w", err)
	}
	defer func() { _ = directory.Close() }()
	if err := store.directoryMatches(home, directory); err != nil {
		return State{}, err
	}
	lock := store.Ports.Lock(filepath.Join(store.Home, directoryName, checkout.ID+".lock"))
	owned, err := lock.TryLockContext(ctx, 10*time.Millisecond)
	if err != nil {
		return State{}, fmt.Errorf("acquire coordination lock: %w", err)
	}
	if !owned {
		return State{}, fmt.Errorf("coordination lock was not acquired")
	}
	defer func() {
		if err := lock.Unlock(); err != nil && returnErr == nil {
			returnErr = fmt.Errorf("release coordination lock: %w", err)
		}
	}()
	if err := store.directoryMatches(home, directory); err != nil {
		return State{}, err
	}
	filename := checkout.ID + ".json"
	found := true
	if err := store.Ports.Read(directory, filename, &state); errors.Is(err, os.ErrNotExist) {
		found = false
	} else if err != nil {
		return State{}, fmt.Errorf("read coordination state: %w", err)
	} else if err := state.Validate(checkout); err != nil {
		if allowedPreviousRoot == "" {
			return State{}, err
		}
		if rebindErr := state.ValidateRebind(checkout, allowedPreviousRoot); rebindErr != nil {
			return State{}, rebindErr
		}
	}
	if err := store.qualifyPilot(&state, found, checkout); err != nil {
		return State{}, err
	}
	if store.CheckSelection != nil {
		if err := store.CheckSelection(checkout, state, found); err != nil {
			return State{}, err
		}
	}
	revision := state.Revision
	if err := change(directory, &state, found); err != nil {
		return State{}, err
	}
	if state.Revision != revision {
		if beforeWrite != nil {
			if err := beforeWrite(); err != nil {
				return State{}, err
			}
		}
		if err := store.qualifyPilot(&state, true, checkout); err != nil {
			return State{}, err
		}
		if err := state.Validate(checkout); err != nil {
			return State{}, err
		}
		if err := store.directoryMatches(home, directory); err != nil {
			return State{}, err
		}
		if err := store.Ports.Write(directory, filename, state, 0o600); err != nil {
			return State{}, fmt.Errorf("publish coordination state: %w", err)
		}
	}
	if err := store.directoryMatches(home, directory); err != nil {
		return State{}, err
	}
	return state, nil
}

func (store Store) directoryMatches(home, directory *os.File) error {
	for _, check := range []struct {
		path string
		held *os.File
	}{
		{store.Home, home},
		{filepath.Join(store.Home, directoryName), directory},
	} {
		current, err := os.Lstat(check.path)
		if err != nil {
			return fmt.Errorf("recheck coordination directory: %w", err)
		}
		heldInfo, err := check.held.Stat()
		if err != nil {
			return fmt.Errorf("inspect held coordination directory: %w", err)
		}
		if !current.IsDir() || !os.SameFile(current, heldInfo) {
			return fmt.Errorf("coordination directory changed while locked")
		}
	}
	return nil
}
