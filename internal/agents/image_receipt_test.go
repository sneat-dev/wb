package agents

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
)

//nolint:paralleltest // sets credential variables with t.Setenv
func TestLoadCredentialSnapshotReadsEveryConfiguredCredential(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	directory := t.TempDir()
	missing, err := loadCredentialSnapshot(filepath.Join(directory, "absent.yaml"))
	if err != nil || len(missing) != 0 {
		t.Fatalf("a missing wb.yaml = %v, %v; want an empty snapshot", missing, err)
	}
	if _, err := loadCredentialSnapshot(directory); err == nil {
		t.Fatal("an unreadable wb.yaml was accepted")
	}
	bad := filepath.Join(directory, "bad.yaml")
	_ = os.WriteFile(bad, []byte("agents: [unclosed"), 0o600)
	if _, err := loadCredentialSnapshot(bad); err == nil {
		t.Fatal("an invalid wb.yaml was accepted")
	}
	t.Setenv("WB_TEST_UNSET_CREDENTIAL", "")
	unresolved := filepath.Join(directory, "unresolved.yaml")
	_ = os.WriteFile(unresolved, []byte("agents:\n  providers:\n    p:\n      base_url: https://x.invalid\n      credential_env: WB_TEST_UNSET_CREDENTIAL\n      wire_api: chat\n"), 0o600)
	if snapshot, err := loadCredentialSnapshot(unresolved); err != nil || len(snapshot) != 0 {
		t.Fatalf("an unresolved provider no contained run uses = %v, %v; want it skipped", snapshot, err)
	}
	t.Setenv("WB_TEST_SET_CREDENTIAL", "value-1")
	good := filepath.Join(directory, "good.yaml")
	_ = os.WriteFile(good, []byte("agents:\n  providers:\n    p:\n      base_url: https://x.invalid\n      credential_env: WB_TEST_SET_CREDENTIAL\n      wire_api: chat\n"), 0o600)
	snapshot, err := loadCredentialSnapshot(good)
	if err != nil || len(snapshot) != 1 || snapshot[0].Name != "p/WB_TEST_SET_CREDENTIAL" || snapshot[0].Value != "value-1" {
		t.Fatalf("snapshot = %v, %v", snapshot, err)
	}
	if !snapshot.envNames()["WB_TEST_SET_CREDENTIAL"] {
		t.Fatal("envNames lacks the configured variable")
	}
	if printed := fmt.Sprintf("%v %+v %#v %s", snapshot, snapshot, snapshot, snapshot[0]); strings.Contains(printed, "value-1") || !strings.Contains(printed, "p/WB_TEST_SET_CREDENTIAL=<redacted>") {
		t.Fatalf("a formatted snapshot shows its value: %s", printed)
	}
}

// The scan and the fingerprint see the providers LoadConfigFile merges: an
// exported built-in credential counts even when wb.yaml only overrides its
// base URL, and an unused built-in whose variable is unset is skipped. Only
// the provider a contained dsh run uses fails closed: a codex profile on an
// unresolved provider never blocks, and a padded provider reference on a dsh
// profile is required exactly as profile resolution reads it.
//
//nolint:paralleltest // sets the built-in providers' variables with t.Setenv
func TestLoadCredentialSnapshotCoversTheEffectiveBuiltinProviders(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "wb.yaml")
	_ = os.WriteFile(path, []byte("agents:\n  providers:\n    deepseek:\n      base_url: https://api.deepseek.com\n"), 0o600)
	t.Setenv("DEEPSEEK_API_KEY", "builtin-secret-1")
	t.Setenv("OPENROUTER_API_KEY", "builtin-secret-2")
	config, err := LoadConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	effective := 0
	for _, provider := range config.Providers {
		if provider.CredentialEnv != "" || provider.CredentialFile != "" {
			effective++
		}
	}
	snapshot, err := loadCredentialSnapshot(path)
	if err != nil || len(snapshot) != effective || effective != 2 {
		t.Fatalf("effective providers with a credential = %d, scanned = %v, %v", effective, snapshot, err)
	}

	t.Setenv("OPENROUTER_API_KEY", "")
	snapshot, err = loadCredentialSnapshot(path)
	if err != nil || len(snapshot) != 1 || snapshot[0].Name != "deepseek/DEEPSEEK_API_KEY" {
		t.Fatalf("an unused built-in with its variable unset = %v, %v; want it skipped", snapshot, err)
	}

	official := "    deepseek-official:\n      base_url: https://api.deepseek.com\n      credential_env: WB_TEST_CONTAINED_CREDENTIAL\n      wire_api: chat\n"
	t.Setenv("WB_TEST_CONTAINED_CREDENTIAL", "contained-secret-3")
	codex := filepath.Join(directory, "codex.yaml")
	_ = os.WriteFile(codex, []byte("agents:\n  providers:\n"+official+"  profiles:\n    review:\n      harness: codex\n      provider: openrouter\n      model: m\n    lane:\n      harness: dsh\n      model: deepseek-chat\n"), 0o600)
	snapshot, err = loadCredentialSnapshot(codex)
	if err != nil || len(snapshot) != 2 {
		t.Fatalf("a codex profile on an unresolved provider = %v, %v; want it skipped and the contained provider read", snapshot, err)
	}

	t.Setenv("WB_TEST_CONTAINED_CREDENTIAL", "")
	padded := filepath.Join(directory, "padded.yaml")
	_ = os.WriteFile(padded, []byte("agents:\n  providers:\n"+official+"  profiles:\n    lane:\n      harness: \" dsh \"\n      provider: \"  deepseek-official  \"\n      model: deepseek-chat\n"), 0o600)
	var unresolved *unresolvedCredentialError
	if _, err := loadCredentialSnapshot(padded); !errors.As(err, &unresolved) || unresolved.Provider != "deepseek-official" || unresolved.Undeclared {
		t.Fatalf("a padded contained provider reference that cannot resolve = %v; want a fail-closed error naming it", err)
	}

	// A legacy dsh profile with no provider: and no agents.execution resolves
	// to deepseek-official, which is not declared at all.
	unconfigured := filepath.Join(directory, "unconfigured.yaml")
	_ = os.WriteFile(unconfigured, []byte("agents:\n  profiles:\n    lane:\n      harness: dsh\n      model: deepseek-chat\n"), 0o600)
	if _, err := loadCredentialSnapshot(unconfigured); !errors.As(err, &unresolved) || unresolved.Provider != "deepseek-official" || !unresolved.Undeclared {
		t.Fatalf("a contained provider with no entry = %v; want a fail-closed error saying it is not declared", err)
	}
}

func TestImageReceiptStoreReadsAndWritesPrivateReceipts(t *testing.T) {
	t.Parallel()
	store := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	receipt := testReceipt(goodID("a"), "arm64", agentimage.RecipeDigest, "f")
	if _, found, err := store.read(testEngineID, receipt.ImageID); err != nil || found {
		t.Fatalf("read before any receipt = %v, %v", found, err)
	}
	if err := store.revoke(testEngineID, receipt.ImageID); err != nil {
		t.Fatalf("revoking with no receipt directory = %v", err)
	}
	if err := store.write(receipt); err != nil {
		t.Fatal(err)
	}
	target := store.path(testEngineID, receipt.ImageID)
	info, _ := os.Stat(target)
	parent, _ := os.Stat(filepath.Dir(target))
	if info.Mode().Perm() != 0o600 || parent.Mode().Perm() != 0o700 {
		t.Fatalf("receipt mode %v in directory %v", info.Mode().Perm(), parent.Mode().Perm())
	}
	if leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".*")); len(leftovers) != 0 {
		t.Fatalf("temporary files remain: %v", leftovers)
	}
	got, found, err := store.read(testEngineID, receipt.ImageID)
	if err != nil || !found || got != receipt {
		t.Fatalf("read = %+v, %v, %v", got, found, err)
	}
	if !got.bindsTo(testEngineID, receipt.ImageID) {
		t.Fatal("a complete receipt does not bind to its own engine and image")
	}
	_ = os.WriteFile(target, []byte("not json"), 0o600)
	if _, _, err := store.read(testEngineID, receipt.ImageID); err == nil {
		t.Fatal("invalid JSON was accepted")
	}
	_ = os.WriteFile(target, []byte(strings.Repeat("x", maxImageReceiptBytes+1)), 0o600)
	if _, _, err := store.read(testEngineID, receipt.ImageID); err == nil {
		t.Fatal("an oversized receipt was accepted")
	}
	if err := store.revoke(testEngineID, receipt.ImageID); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.read(testEngineID, receipt.ImageID); found {
		t.Fatal("the receipt survived revoke")
	}
	if err := store.revoke(testEngineID, receipt.ImageID); err != nil {
		t.Fatalf("revoking an absent receipt = %v", err)
	}
}

// Restored or tampered state is refused, never followed or repaired: a
// symlink, the wrong type, group or other access, or another owner, for the
// receipt root, the engine directory, the receipt and the key.
func TestImageReceiptStoreRefusesStateThatIsNotPrivate(t *testing.T) {
	t.Parallel()
	receipt := testReceipt(goodID("a"), "arm64", agentimage.RecipeDigest, "f")
	fresh := func(t *testing.T) imageReceiptStore {
		store := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
		if err := store.write(receipt); err != nil {
			t.Fatal(err)
		}
		if _, err := store.key(true); err != nil {
			t.Fatal(err)
		}
		return store
	}
	engineDir := func(store imageReceiptStore) string { return filepath.Join(store.root, testEngineID) }
	keyPath := func(store imageReceiptStore) string { return filepath.Join(store.root, imageFingerprintKeyName) }
	receiptPath := func(store imageReceiptStore) string { return store.path(testEngineID, receipt.ImageID) }
	cases := map[string]func(t *testing.T, store imageReceiptStore){
		"a group-readable receipt":      func(_ *testing.T, store imageReceiptStore) { _ = os.Chmod(receiptPath(store), 0o640) },
		"a world-readable key":          func(_ *testing.T, store imageReceiptStore) { _ = os.Chmod(keyPath(store), 0o644) },
		"a group-open engine directory": func(_ *testing.T, store imageReceiptStore) { _ = os.Chmod(engineDir(store), 0o750) },
		"a world-open receipt root":     func(_ *testing.T, store imageReceiptStore) { _ = os.Chmod(store.root, 0o755) },
		"a receipt that is a directory": func(_ *testing.T, store imageReceiptStore) {
			_ = os.Remove(receiptPath(store))
			_ = os.Mkdir(receiptPath(store), 0o700)
		},
		"a receipt that is a symlink": func(t *testing.T, store imageReceiptStore) {
			elsewhere := filepath.Join(t.TempDir(), "r.json")
			raw, _ := os.ReadFile(receiptPath(store))
			_ = os.WriteFile(elsewhere, raw, 0o600)
			_ = os.Remove(receiptPath(store))
			_ = os.Symlink(elsewhere, receiptPath(store))
		},
		"an engine directory that is a file": func(_ *testing.T, store imageReceiptStore) {
			_ = os.RemoveAll(engineDir(store))
			_ = os.WriteFile(engineDir(store), []byte("x"), 0o600)
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store := fresh(t)
			damage(t, store)
			_, found, readErr := store.read(testEngineID, receipt.ImageID)
			_, keyErr := store.key(true)
			revokeErr := store.revoke(testEngineID, receipt.ImageID)
			writeErr := store.write(receipt)
			if name == "a world-readable key" {
				if keyErr == nil {
					t.Fatal("a world-readable key was used")
				}
				return
			}
			if readErr == nil || found {
				t.Fatalf("read accepted it: %v, %v", found, readErr)
			}
			// A damaged receipt file may be replaced or removed, never trusted;
			// a damaged directory refuses every change below it.
			if strings.Contains(name, "receipt root") || strings.Contains(name, "engine directory") {
				if revokeErr == nil || writeErr == nil {
					t.Fatalf("revoke = %v, write = %v; want both refused", revokeErr, writeErr)
				}
			}
		})
	}
	t.Run("another owner", func(t *testing.T) {
		t.Parallel()
		store := fresh(t)
		store.owned = func(os.FileInfo) bool { return false }
		if _, _, err := store.read(testEngineID, receipt.ImageID); err == nil || !strings.Contains(err.Error(), "not owned") {
			t.Fatalf("read = %v", err)
		}
		if _, err := store.key(false); err == nil {
			t.Fatal("a key owned by another user was used")
		}
	})
	t.Run("a receipt root that is a file", func(t *testing.T) {
		t.Parallel()
		store := imageReceiptStore{root: filepath.Join(t.TempDir(), "file")}
		_ = os.WriteFile(store.root, []byte("x"), 0o600)
		if _, err := store.key(true); err == nil {
			t.Fatal("a receipt root that is a file produced a key")
		}
		if err := store.write(receipt); err == nil {
			t.Fatal("a receipt was written below a file")
		}
	})
}

func TestImageFingerprintKeyIsCreatedOnceAndOnlyWhenMissing(t *testing.T) {
	t.Parallel()
	store := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	if _, err := store.key(false); err == nil {
		t.Fatal("admission's read-only key lookup created or invented a key")
	}
	key, err := store.key(true)
	if err != nil || len(key) != imageFingerprintKeyBytes {
		t.Fatalf("key = %d bytes, %v", len(key), err)
	}
	info, _ := os.Stat(filepath.Join(store.root, imageFingerprintKeyName))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("key mode = %v", info.Mode().Perm())
	}
	again, _ := store.key(false)
	if !bytes.Equal(again, key) {
		t.Fatal("the key changed between reads")
	}
	path := filepath.Join(store.root, imageFingerprintKeyName)
	_ = os.WriteFile(path, []byte("short"), 0o600)
	if _, err := store.key(true); err == nil {
		t.Fatal("a truncated key was accepted or regenerated")
	}
	if raw, _ := os.ReadFile(path); string(raw) != "short" {
		t.Fatal("an existing key was regenerated")
	}
	_ = os.Chmod(path, 0o200)
	if _, err := store.key(true); err == nil {
		t.Fatal("an unreadable key was regenerated")
	}

	// A lost first-use race reads the winner's complete key.
	racing := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	winner := bytes.Repeat([]byte{7}, imageFingerprintKeyBytes)
	racing.beforeKeyPublish = func() { _ = os.WriteFile(filepath.Join(racing.root, imageFingerprintKeyName), winner, 0o600) }
	if got, err := racing.key(true); err != nil || !bytes.Equal(got, winner) {
		t.Fatalf("after a lost race = %v, %v; want the winner's key", got, err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(racing.root, ".fingerprint-*")); len(leftovers) != 0 {
		t.Fatalf("temporary key files remain: %v", leftovers)
	}

	// A root this user cannot write into cannot take a first key.
	locked := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	_ = os.Mkdir(locked.root, 0o500)
	if _, err := locked.key(true); err == nil {
		t.Fatal("a key was created in an unwritable directory")
	}
	// A link refused by the directory is reported, not retried.
	sealed := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	sealed.beforeKeyPublish = func() { _ = os.Chmod(sealed.root, 0o500) }
	t.Cleanup(func() { _ = os.Chmod(sealed.root, 0o700) })
	if _, err := sealed.key(true); err == nil || !strings.Contains(err.Error(), "write the image fingerprint key") {
		t.Fatalf("a refused key link = %v", err)
	}
	// A link that fails because a non-key appeared is reported.
	linkless := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	linkless.beforeKeyPublish = func() { _ = os.Mkdir(filepath.Join(linkless.root, imageFingerprintKeyName), 0o700) }
	if _, err := linkless.key(true); err == nil {
		t.Fatal("a key path that became a directory produced a key")
	}
}

// Concurrent first uses all return the one key that ends up stored.
func TestImageFingerprintKeyFirstUseRaceReturnsOneKey(t *testing.T) {
	t.Parallel()
	diverged := 0
	for round := 0; round < 200; round++ {
		store := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
		var group sync.WaitGroup
		keys := make([][]byte, 8)
		errs := make([]error, 8)
		for index := range keys {
			group.Add(1)
			go func(index int) { defer group.Done(); keys[index], errs[index] = store.key(true) }(index)
		}
		group.Wait()
		final, _ := store.key(false)
		for index := range keys {
			if errs[index] != nil || !bytes.Equal(keys[index], final) {
				diverged++
				break
			}
		}
	}
	if diverged != 0 {
		t.Fatalf("in %d of 200 rounds a concurrent first use returned a key (or error) that differs from the stored key", diverged)
	}
}

func TestImageReceiptLockSerializesOneEngine(t *testing.T) {
	t.Parallel()
	store := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	unlock, err := store.lockEngine(context.Background(), testEngineID)
	if err != nil {
		t.Fatal(err)
	}
	waited, cancel := context.WithTimeout(context.Background(), 3*imageReceiptLockPoll)
	t.Cleanup(cancel)
	if _, err := store.lockEngine(waited, testEngineID); err == nil {
		t.Fatal("a second holder took the held lock")
	}
	acquired := make(chan error, 1)
	go func() {
		second, err := store.lockEngine(context.Background(), testEngineID)
		if err == nil {
			second()
		}
		acquired <- err
	}()
	time.Sleep(2 * imageReceiptLockPoll)
	unlock()
	if err := <-acquired; err != nil {
		t.Fatalf("the waiting holder = %v", err)
	}

	failing := store
	failing.lock = func(*os.File) error { return errors.New("no locks here") }
	if _, err := failing.lockEngine(context.Background(), testEngineID); err == nil {
		t.Fatal("a lock failure was ignored")
	}
	blocked := imageReceiptStore{root: filepath.Join(t.TempDir(), "file")}
	_ = os.WriteFile(blocked.root, []byte("x"), 0o600)
	if _, err := blocked.lockEngine(context.Background(), testEngineID); err == nil {
		t.Fatal("a lock was taken below a file")
	}
	unopenable := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	_ = os.MkdirAll(filepath.Join(unopenable.root, testEngineID), 0o700)
	_ = os.Chmod(filepath.Join(unopenable.root, testEngineID), 0o000)
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(unopenable.root, testEngineID), 0o700) })
	if _, err := unopenable.lockEngine(context.Background(), testEngineID); err == nil {
		t.Fatal("a lock was taken on a directory that cannot be opened")
	}
}

func TestCheckImageReceiptRefusesEveryMismatch(t *testing.T) {
	t.Parallel()
	credentials := credentialSnapshot{{Name: "p/KEY", Value: "v1"}}
	load := func() (credentialSnapshot, error) { return credentials, nil }
	store := imageReceiptStore{root: filepath.Join(t.TempDir(), "receipts")}
	key, _ := store.key(true)
	facts := imageAdmissionFacts{EngineID: testEngineID, ImageID: goodID("a"), ImageArchitecture: "arm64", EngineArchitecture: "arm64"}
	pass := testReceipt(facts.ImageID, "arm64", agentimage.RecipeDigest, credentials.fingerprint(key))

	check := func(name string, receipt *imageReceipt, facts imageAdmissionFacts, loader func() (credentialSnapshot, error), want string) {
		t.Helper()
		_ = os.RemoveAll(filepath.Join(store.root, testEngineID))
		if receipt != nil {
			// Write at the admitted image's path whatever the receipt says, as a
			// restored or copied file would be.
			raw := *receipt
			if err := store.write(raw); err != nil {
				t.Fatal(err)
			}
			if raw.ImageID != facts.ImageID || raw.EngineID != facts.EngineID {
				content, _ := os.ReadFile(store.path(raw.EngineID, raw.ImageID))
				_ = os.MkdirAll(filepath.Join(store.root, facts.EngineID), 0o700)
				_ = os.WriteFile(store.path(facts.EngineID, facts.ImageID), content, 0o600)
			}
		}
		err := checkImageReceipt(store, facts, loader)
		if want == "" {
			if err != nil {
				t.Fatalf("%s: refused: %v", name, err)
			}
			return
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: error = %v, want %q", name, err, want)
		}
	}
	check("a passing receipt", &pass, facts, load, "")
	check("no receipt", nil, facts, load, "wb agent image verify")
	failed := pass
	failed.Result = "fail"
	check("a failing receipt", &failed, facts, load, "wb agent image verify")
	for field, mutate := range map[string]func(*imageReceipt){
		"image ID":                  func(receipt *imageReceipt) { receipt.ImageID = goodID("b") },
		"engine ID":                 func(receipt *imageReceipt) { receipt.EngineID = "OTHER:ENGINE" },
		"OS":                        func(receipt *imageReceipt) { receipt.OS = "windows" },
		"an empty inventory digest": func(receipt *imageReceipt) { receipt.InventoryDigest = "" },
		"an empty fingerprint":      func(receipt *imageReceipt) { receipt.CredentialFingerprint = "" },
		"an empty time":             func(receipt *imageReceipt) { receipt.Time = "" },
	} {
		mutated := pass
		mutate(&mutated)
		check("a receipt with another "+field, &mutated, facts, load, "incomplete or records another")
	}
	stale := pass
	stale.RecipeDigest = "old"
	check("another recipe", &stale, facts, load, "wb agent image build")
	other := pass
	other.Contract = "0"
	check("another contract", &other, facts, load, "stale")
	mismatch := facts
	mismatch.ImageArchitecture = "amd64"
	check("another image architecture", &pass, mismatch, load, "architecture")
	receiptArch := pass
	receiptArch.Architecture = "amd64"
	check("another receipt architecture", &receiptArch, facts, load, "architecture")
	check("an unreadable configuration", &pass, facts, func() (credentialSnapshot, error) { return nil, os.ErrNotExist }, "configuration cannot be read")
	check("an unresolved contained credential", &pass, facts, func() (credentialSnapshot, error) {
		return nil, &unresolvedCredentialError{Provider: "deepseek-official"}
	}, "the credential for provider deepseek-official cannot be resolved; export it, then run: wb agent image verify")
	check("an undeclared contained provider", &pass, facts, func() (credentialSnapshot, error) {
		return nil, &unresolvedCredentialError{Provider: "deepseek-official", Undeclared: true}
	}, "provider deepseek-official is not declared under agents.providers; declare it (setup step 3 in docs/agent-container-image.md), then run: wb agent image verify")
	changed := credentialSnapshot{{Name: "p/KEY", Value: "v2"}}
	check("changed credentials", &pass, facts, func() (credentialSnapshot, error) { return changed, nil }, "stale: credentials changed, run verify")

	_ = os.RemoveAll(filepath.Join(store.root, testEngineID))
	_ = store.write(pass)
	_ = os.Remove(filepath.Join(store.root, imageFingerprintKeyName))
	if err := checkImageReceipt(store, facts, load); err == nil || !strings.Contains(err.Error(), "fingerprint key") {
		t.Fatalf("admission without a fingerprint key = %v", err)
	}
	_ = os.Mkdir(filepath.Join(store.root, imageFingerprintKeyName), 0o700)
	if err := checkImageReceipt(store, facts, load); err == nil {
		t.Fatal("admission passed without a readable fingerprint key")
	}
	_ = os.RemoveAll(store.path(testEngineID, facts.ImageID))
	_ = os.MkdirAll(filepath.Join(store.path(testEngineID, facts.ImageID), "x"), 0o700)
	if err := checkImageReceipt(store, facts, load); err == nil || !strings.Contains(err.Error(), "wb agent image verify") {
		t.Fatalf("an unreadable receipt = %v", err)
	}
	if _, err := time.Parse(time.RFC3339, imageReceiptNow()); err != nil {
		t.Fatal(err)
	}
}
