package agents

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
	"github.com/sneat-dev/wb/internal/filewrite"
)

// This file owns the host-local verification receipt and the credential
// snapshot behind its fingerprint (agent-container-image
// REQ: verification-receipt, REQ: admission-requires-receipt).

const (
	imageReceiptDirName      = "image-receipts"
	imageFingerprintKeyName  = "fingerprint.key"
	imageReceiptResultPass   = "pass"
	maxImageReceiptBytes     = 64 << 10
	imageFingerprintKeyBytes = 32
	// imageReceiptLockPoll is how often a verify waiting for another verify on
	// the same engine retries the lock.
	imageReceiptLockPoll = 50 * time.Millisecond
)

// credentialEntry is one configured provider credential, held in memory only.
type credentialEntry struct {
	Name  string
	Value string
}

// String and GoString keep the value out of every formatted message, log or
// test failure: only the name is ever printed.
func (entry credentialEntry) String() string { return entry.Name + "=<redacted>" }

// GoString is String for %#v.
func (entry credentialEntry) GoString() string { return entry.String() }

// credentialSnapshot is the whole configured credential set, resolved once.
type credentialSnapshot []credentialEntry

// unresolvedCredentialError names the provider whose credential a contained
// run needs and cannot resolve: either the provider is not declared under
// agents.providers at all (Undeclared), or its credential variable is unset.
// It carries no value and not the resolver's own message.
type unresolvedCredentialError struct {
	Provider   string
	Undeclared bool
}

func (err *unresolvedCredentialError) Error() string {
	if err.Undeclared {
		return "provider " + err.Provider + " is not declared under agents.providers"
	}
	return "the credential for provider " + err.Provider + " cannot be resolved"
}

// remedy is what the operator does next, before running verify again.
func (err *unresolvedCredentialError) remedy() string {
	if err.Undeclared {
		return "declare it (setup step 3 in docs/agent-container-image.md)"
	}
	return "export it"
}

// finding is the verify finding: it names the provider, never a value.
func (err *unresolvedCredentialError) finding() string {
	if err.Undeclared {
		return "credential.undeclared provider=" + err.Provider
	}
	return "credential.unresolved provider=" + err.Provider
}

// loadCredentialSnapshot resolves every credential the user's agent
// configuration names, from the providers LoadConfigFile merges: the built-in
// registry overlaid with wb.yaml. Every one that resolves is scanned for and
// fingerprinted. Only a provider a contained run can use must resolve: the one
// a dsh profile resolves to, found through the same profile resolution a run
// uses. Any other provider, such as a codex profile's, is skipped when its
// credential cannot be resolved, so it never blocks contained dsh runs.
func loadCredentialSnapshot(configPath string) (credentialSnapshot, error) {
	config, err := LoadConfigFile(configPath)
	if err != nil {
		return nil, err
	}
	required := map[string]bool{}
	for name, profile := range config.Profiles {
		// A profile that does not resolve cannot run, contained or not.
		if resolved, err := config.resolveProfile(name, profile); err == nil && resolved.Harness == HarnessDSH {
			required[resolved.Provider] = true
		}
	}
	for name := range required {
		if _, ok := config.Providers[name]; !ok {
			return nil, &unresolvedCredentialError{Provider: name, Undeclared: true}
		}
	}
	names := make([]string, 0, len(config.Providers))
	for name := range config.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	snapshot := credentialSnapshot{}
	for _, name := range names {
		// LoadConfigFile refuses a provider without a credential source, so
		// every merged provider names one.
		credential, err := ResolveCredential(config.Providers[name])
		if err != nil {
			if required[name] {
				return nil, &unresolvedCredentialError{Provider: name}
			}
			continue
		}
		snapshot = append(snapshot, credentialEntry{Name: name + "/" + credential.EnvName, Value: credential.Value})
	}
	return snapshot, nil
}

// envNames is the set of credential variable names, without values.
func (snapshot credentialSnapshot) envNames() map[string]bool {
	names := map[string]bool{}
	for _, entry := range snapshot {
		_, variable, _ := strings.Cut(entry.Name, "/")
		names[variable] = true
	}
	return names
}

// fingerprint is the HMAC-SHA-256, keyed with the per-host key, over the
// canonical sorted list of every credential name and value.
func (snapshot credentialSnapshot) fingerprint(key []byte) string {
	ordered := append(credentialSnapshot(nil), snapshot...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })
	mac := hmac.New(sha256.New, key)
	for _, entry := range ordered {
		_, _ = fmt.Fprintf(mac, "%d:%s\n%d:%s\n", len(entry.Name), entry.Name, len(entry.Value), entry.Value)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// imageReceipt is what a passing verification records. It holds no credential
// value and no image-controlled string.
type imageReceipt struct {
	ImageID               string `json:"image_id"`
	EngineID              string `json:"engine_id"`
	OS                    string `json:"os"`
	Architecture          string `json:"architecture"`
	RecipeDigest          string `json:"recipe_digest"`
	Contract              string `json:"contract"`
	InventoryDigest       string `json:"inventory_digest"`
	WBRevision            string `json:"wb_revision"`
	Result                string `json:"result"`
	Time                  string `json:"time"`
	CredentialFingerprint string `json:"credential_fingerprint"`
}

// bindsTo reports a complete passing receipt that records exactly this engine
// and image. A receipt restored under another image's path, or one missing a
// field, binds to nothing.
func (receipt imageReceipt) bindsTo(engineID, imageID string) bool {
	for _, field := range []string{receipt.ImageID, receipt.EngineID, receipt.OS, receipt.Architecture, receipt.RecipeDigest,
		receipt.Contract, receipt.InventoryDigest, receipt.WBRevision, receipt.Time, receipt.CredentialFingerprint} {
		if field == "" {
			return false
		}
	}
	return receipt.Result == imageReceiptResultPass && receipt.EngineID == engineID && receipt.ImageID == imageID && receipt.OS == "linux"
}

// imageReceiptStore reads and writes receipts below one private directory.
// Every existing directory and file it uses must be a private (no group or
// other access) directory or regular file owned by this user; anything else is
// refused, never followed or repaired.
type imageReceiptStore struct {
	root string
	// owned, lock and beforeKeyPublish are focused-test seams; nil selects
	// production behaviour.
	owned            func(os.FileInfo) bool
	lock             func(*os.File) error
	beforeKeyPublish func()
}

func (store imageReceiptStore) path(engineID, imageID string) string {
	return filepath.Join(store.root, engineID, strings.TrimPrefix(imageID, "sha256:")+".json")
}

// checkPrivate refuses an existing path that is a symlink, of the wrong type,
// accessible to group or others, or owned by another user. A missing path is
// reported as an error that wraps fs.ErrNotExist.
func (store imageReceiptStore) checkPrivate(path string, directory bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owned := store.owned
	if owned == nil {
		owned = fileOwnedByCurrentUser
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%s is a symlink; refusing it", path)
	case directory && !info.IsDir(), !directory && !info.Mode().IsRegular():
		return fmt.Errorf("%s is not a private %s", path, map[bool]string{true: "directory", false: "regular file"}[directory])
	case info.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("%s has mode %04o; it must not be accessible to group or others (run: chmod go= %s)", path, info.Mode().Perm(), path)
	case !owned(info):
		return fmt.Errorf("%s is not owned by this user", path)
	}
	return nil
}

// privateDir creates a missing directory (mode 0700) and checks it.
func (store imageReceiptStore) privateDir(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create the image receipt directory: %w", err)
	}
	return store.checkPrivate(path, true)
}

// existingDirs checks the receipt directories for engineID. found=false means
// one of them does not exist, so no receipt can either.
func (store imageReceiptStore) existingDirs(engineID string) (bool, error) {
	for _, dir := range []string{store.root, filepath.Join(store.root, engineID)} {
		if err := store.checkPrivate(dir, true); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}

// readPrivateFile reads one checked private regular file.
func (store imageReceiptStore) readPrivateFile(path string, limit int) ([]byte, error) {
	if err := store.checkPrivate(path, false); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err == nil && len(raw) > limit {
		err = errors.New("the file is above its size bound")
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return raw, nil
}

// key returns the per-host fingerprint key. With create, a missing key is
// made on first use: a complete key is written to a private temporary file and
// linked into place, which fails when another process won the race, and then
// the winner's key is read. Only a missing key is ever generated.
func (store imageReceiptStore) key(create bool) ([]byte, error) {
	if err := store.privateDir(store.root); err != nil {
		return nil, err
	}
	path := filepath.Join(store.root, imageFingerprintKeyName)
	raw, err := store.readKey(path)
	if !errors.Is(err, fs.ErrNotExist) || !create {
		return raw, err
	}
	fresh := make([]byte, imageFingerprintKeyBytes)
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(fresh)
	temporary, err := filewrite.CreateScratch(store.root, ".fingerprint-*", 0, fresh, nil)
	if temporary != "" {
		defer func() { _ = os.Remove(temporary) }()
	}
	if store.beforeKeyPublish != nil && err == nil {
		store.beforeKeyPublish()
	}
	if err == nil {
		err = filewrite.LinkPath(temporary, path, nil)
	}
	if err == nil {
		return fresh, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("write the image fingerprint key: %w", err)
	}
	return store.readKey(path)
}

func (store imageReceiptStore) readKey(path string) ([]byte, error) {
	raw, err := store.readPrivateFile(path, imageFingerprintKeyBytes)
	if err == nil && len(raw) != imageFingerprintKeyBytes {
		err = errors.New("the image fingerprint key has an unexpected size")
	}
	return raw, err
}

// lockEngine serializes verification and revocation on one engine: it takes
// an exclusive lock on the engine's receipt directory, waiting while another
// verify holds it. The returned function releases it.
func (store imageReceiptStore) lockEngine(ctx context.Context, engineID string) (func(), error) {
	dir := filepath.Join(store.root, engineID)
	err := store.privateDir(store.root)
	if err == nil {
		err = store.privateDir(dir)
	}
	if err != nil {
		return nil, err
	}
	file, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("lock the image receipt directory: %w", err)
	}
	if err := waitForLock(ctx, file, store.lock); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock the image receipt directory: %w", err)
	}
	return func() { _ = unlockFile(file); _ = file.Close() }, nil
}

// write publishes one receipt through a private temporary file and a rename.
func (store imageReceiptStore) write(receipt imageReceipt) error {
	directory := filepath.Join(store.root, receipt.EngineID)
	err := store.privateDir(store.root)
	if err == nil {
		err = store.privateDir(directory)
	}
	if err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(receipt, "", "  ")
	if err := filewrite.WriteBytesAtomic(directory, filepath.Base(store.path(receipt.EngineID, receipt.ImageID)), raw, 0o600); err != nil {
		return fmt.Errorf("write the image receipt: %w", err)
	}
	return nil
}

// read returns the receipt, found=false when none exists.
func (store imageReceiptStore) read(engineID, imageID string) (imageReceipt, bool, error) {
	if found, err := store.existingDirs(engineID); !found || err != nil {
		return imageReceipt{}, false, err
	}
	raw, err := store.readPrivateFile(store.path(engineID, imageID), maxImageReceiptBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return imageReceipt{}, false, nil
	}
	if err != nil {
		return imageReceipt{}, false, fmt.Errorf("read the image receipt: %w", err)
	}
	var receipt imageReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return imageReceipt{}, false, errors.New("the image receipt is not valid JSON")
	}
	return receipt, true, nil
}

// revoke deletes any receipt for the image on this engine.
func (store imageReceiptStore) revoke(engineID, imageID string) error {
	if found, err := store.existingDirs(engineID); !found || err != nil {
		return err
	}
	if err := os.Remove(store.path(engineID, imageID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("revoke the image receipt: %w", err)
	}
	return nil
}

// imageAdmissionFacts is what contained admission knows about the image.
type imageAdmissionFacts struct {
	EngineID           string
	ImageID            string
	ImageArchitecture  string
	EngineArchitecture string
}

// imageAdmission decides whether contained admission may use an image.
type imageAdmission func(ctx context.Context, facts imageAdmissionFacts) error

// checkImageReceipt is the admission rule: a complete passing receipt that
// records this engine and image, for this binary's recipe, with the current
// credential fingerprint. It reads no label and repeats no layer scan.
func checkImageReceipt(store imageReceiptStore, facts imageAdmissionFacts, loadCredentials func() (credentialSnapshot, error)) error {
	verify := "run: wb agent image verify"
	build := "run: wb agent image build"
	receipt, found, err := store.read(facts.EngineID, facts.ImageID)
	if err != nil {
		return fmt.Errorf("image admission: %w; %s", err, verify)
	}
	if !found || receipt.Result != imageReceiptResultPass {
		return fmt.Errorf("image admission: image %s has no passing verification receipt on this engine; %s", facts.ImageID, verify)
	}
	if !receipt.bindsTo(facts.EngineID, facts.ImageID) {
		return fmt.Errorf("image admission: the receipt for image %s is incomplete or records another engine, image or operating system; %s", facts.ImageID, verify)
	}
	if receipt.RecipeDigest != agentimage.RecipeDigest || receipt.Contract != agentimage.ContractRevision {
		return fmt.Errorf("image admission: stale: receipt recipe digest %s and contract %s do not match this binary's %s and %s; %s", receipt.RecipeDigest, receipt.Contract, agentimage.RecipeDigest, agentimage.ContractRevision, build)
	}
	if receipt.Architecture != facts.EngineArchitecture || facts.ImageArchitecture != facts.EngineArchitecture {
		return fmt.Errorf("image admission: image architecture does not match the engine architecture %s; %s", facts.EngineArchitecture, build)
	}
	snapshot, err := loadCredentials()
	if unresolved := (*unresolvedCredentialError)(nil); errors.As(err, &unresolved) {
		return fmt.Errorf("image admission: %s; %s, then %s", unresolved.Error(), unresolved.remedy(), verify)
	}
	if err != nil {
		return fmt.Errorf("image admission: the agent configuration cannot be read; %s", verify)
	}
	key, err := store.key(false)
	if err != nil {
		return fmt.Errorf("image admission: the image fingerprint key is unusable: %w; %s", err, verify)
	}
	if receipt.CredentialFingerprint != snapshot.fingerprint(key) {
		return fmt.Errorf("image admission: stale: credentials changed, run verify; %s", verify)
	}
	return nil
}

// imageReceiptNow is the receipt clock, a package seam.
var imageReceiptNow = func() string { return time.Now().UTC().Format(time.RFC3339) }
