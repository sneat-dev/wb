package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
)

func TestLoadCredentialSnapshotReadsEveryConfiguredCredential(t *testing.T) {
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
	if _, err := loadCredentialSnapshot(unresolved); err == nil || !strings.Contains(err.Error(), "provider p") {
		t.Fatalf("an unresolved credential = %v; want a fail-closed error naming the provider", err)
	}
	t.Setenv("WB_TEST_SET_CREDENTIAL", "value-1")
	good := filepath.Join(directory, "good.yaml")
	_ = os.WriteFile(good, []byte("agents:\n  providers:\n    keyless:\n      base_url: https://x.invalid\n      wire_api: chat\n    p:\n      base_url: https://x.invalid\n      credential_env: WB_TEST_SET_CREDENTIAL\n      wire_api: chat\n"), 0o600)
	snapshot, err := loadCredentialSnapshot(good)
	if err != nil || len(snapshot) != 1 || snapshot[0].Name != "p/WB_TEST_SET_CREDENTIAL" || snapshot[0].Value != "value-1" {
		t.Fatalf("snapshot = %v, %v", snapshot, err)
	}
	if !snapshot.envNames()["WB_TEST_SET_CREDENTIAL"] {
		t.Fatal("envNames lacks the configured variable")
	}
}

func TestImageReceiptStoreFailsClosedOnUnusableState(t *testing.T) {
	directory := t.TempDir()
	blocked := imageReceiptStore{root: filepath.Join(directory, "file")}
	_ = os.WriteFile(blocked.root, []byte("x"), 0o600)
	if _, err := blocked.key(); err == nil {
		t.Fatal("a receipt root that is a file produced a key")
	}

	store := imageReceiptStore{root: filepath.Join(directory, "receipts")}
	key, err := store.key()
	if err != nil || len(key) != imageFingerprintKeyBytes {
		t.Fatalf("key = %d bytes, %v", len(key), err)
	}
	again, _ := store.key()
	if string(again) != string(key) {
		t.Fatal("the key changed between reads")
	}
	_ = os.WriteFile(filepath.Join(store.root, imageFingerprintKeyName), []byte("short"), 0o600)
	if _, err := store.key(); err == nil {
		t.Fatal("a truncated key was accepted")
	}
	_ = os.Remove(filepath.Join(store.root, imageFingerprintKeyName))
	_ = os.Mkdir(filepath.Join(store.root, imageFingerprintKeyName), 0o700)
	if _, err := store.key(); err == nil {
		t.Fatal("a key path that is a directory produced a key")
	}

	receipt := imageReceipt{ImageID: goodID("a"), EngineID: "ENGINE", Result: imageReceiptResultPass}
	engineDir := filepath.Join(store.root, "ENGINE")
	_ = os.WriteFile(engineDir, []byte("x"), 0o600)
	if err := store.write(receipt); err == nil {
		t.Fatal("a receipt was written below a file")
	}
	_ = os.Remove(engineDir)
	target := store.path("ENGINE", receipt.ImageID)
	_ = os.MkdirAll(target+".tmp", 0o700)
	if err := store.write(receipt); err == nil {
		t.Fatal("a receipt was written over a directory")
	}
	_ = os.RemoveAll(target + ".tmp")
	_ = os.MkdirAll(filepath.Join(target, "child"), 0o700)
	if err := store.write(receipt); err == nil {
		t.Fatal("a receipt replaced a non-empty directory")
	}
	if _, found, err := store.read("ENGINE", receipt.ImageID); err == nil || found {
		t.Fatalf("reading a directory = %v, %v", found, err)
	}
	if err := store.revoke("ENGINE", receipt.ImageID); err == nil {
		t.Fatal("revoking a non-empty directory succeeded")
	}
	_ = os.RemoveAll(target)

	if err := store.write(receipt); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(target)
	parent, _ := os.Stat(filepath.Dir(target))
	if info.Mode().Perm() != 0o600 || parent.Mode().Perm() != 0o700 {
		t.Fatalf("receipt mode %v in directory %v", info.Mode().Perm(), parent.Mode().Perm())
	}
	got, found, err := store.read("ENGINE", receipt.ImageID)
	if err != nil || !found || got.ImageID != receipt.ImageID {
		t.Fatalf("read = %+v, %v, %v", got, found, err)
	}
	_ = os.WriteFile(target, []byte("not json"), 0o600)
	if _, _, err := store.read("ENGINE", receipt.ImageID); err == nil {
		t.Fatal("invalid JSON was accepted")
	}
	_ = os.WriteFile(target, []byte(strings.Repeat("x", maxImageReceiptBytes+1)), 0o600)
	if _, _, err := store.read("ENGINE", receipt.ImageID); err == nil {
		t.Fatal("an oversized receipt was accepted")
	}
	if err := store.revoke("ENGINE", receipt.ImageID); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := store.read("ENGINE", receipt.ImageID); found {
		t.Fatal("the receipt survived revoke")
	}
	if err := store.revoke("ENGINE", receipt.ImageID); err != nil {
		t.Fatalf("revoking an absent receipt = %v", err)
	}
}

func TestCheckImageReceiptRefusesEveryMismatch(t *testing.T) {
	credentials := credentialSnapshot{{Name: "p/KEY", Value: "v1"}}
	load := func() (credentialSnapshot, error) { return credentials, nil }
	store := imageReceiptStore{root: t.TempDir()}
	key, _ := store.key()
	facts := imageAdmissionFacts{EngineID: "E", ImageID: goodID("a"), ImageArchitecture: "arm64", EngineArchitecture: "arm64"}
	pass := imageReceipt{ImageID: facts.ImageID, EngineID: "E", Architecture: "arm64", RecipeDigest: agentimage.RecipeDigest, Contract: agentimage.ContractRevision,
		Result: imageReceiptResultPass, CredentialFingerprint: credentials.fingerprint(key)}

	check := func(name string, receipt *imageReceipt, facts imageAdmissionFacts, loader func() (credentialSnapshot, error), want string) {
		t.Helper()
		_ = os.RemoveAll(store.root + "/E")
		if receipt != nil {
			if err := store.write(*receipt); err != nil {
				t.Fatal(err)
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
	check("unresolvable credentials", &pass, facts, func() (credentialSnapshot, error) { return nil, os.ErrNotExist }, "stale: credentials changed, run verify")
	changed := credentialSnapshot{{Name: "p/KEY", Value: "v2"}}
	check("changed credentials", &pass, facts, func() (credentialSnapshot, error) { return changed, nil }, "stale: credentials changed, run verify")

	_ = os.RemoveAll(store.root + "/E")
	_ = store.write(pass)
	_ = os.Remove(filepath.Join(store.root, imageFingerprintKeyName))
	_ = os.Mkdir(filepath.Join(store.root, imageFingerprintKeyName), 0o700)
	if err := checkImageReceipt(store, facts, load); err == nil {
		t.Fatal("admission passed without a readable fingerprint key")
	}
	_ = os.RemoveAll(filepath.Join(store.root, "E", strings.TrimPrefix(facts.ImageID, "sha256:")+".json"))
	_ = os.MkdirAll(filepath.Join(store.root, "E", strings.TrimPrefix(facts.ImageID, "sha256:")+".json", "x"), 0o700)
	if err := checkImageReceipt(store, facts, load); err == nil || !strings.Contains(err.Error(), "wb agent image verify") {
		t.Fatalf("an unreadable receipt = %v", err)
	}
	if imageReceiptNow() == "" {
		t.Fatal("the receipt clock is empty")
	}
	if _, err := time.Parse(time.RFC3339, imageReceiptNow()); err != nil {
		t.Fatal(err)
	}
	_ = context.Background()
}
