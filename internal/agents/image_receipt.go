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
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/images/agent"
	"gopkg.in/yaml.v3"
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
)

// credentialEntry is one configured provider credential, held in memory only.
type credentialEntry struct {
	Name  string
	Value string
}

// credentialSnapshot is the whole configured credential set, resolved once.
type credentialSnapshot []credentialEntry

// loadCredentialSnapshot resolves every credential the user's wb.yaml
// configures under agents.providers. A configured credential that cannot be
// resolved is an error: the scan fails closed.
func loadCredentialSnapshot(configPath string) (credentialSnapshot, error) {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		if os.IsNotExist(err) {
			return credentialSnapshot{}, nil
		}
		return nil, fmt.Errorf("read the agent configuration: %w", err)
	}
	var document fileConfig
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, fmt.Errorf("parse the agent configuration: %w", err)
	}
	names := make([]string, 0, len(document.Agents.Providers))
	for name := range document.Agents.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	snapshot := credentialSnapshot{}
	for _, name := range names {
		provider := document.Agents.Providers[name]
		if strings.TrimSpace(provider.CredentialEnv) == "" && strings.TrimSpace(provider.CredentialFile) == "" {
			continue
		}
		credential, err := ResolveCredential(provider)
		if err != nil {
			return nil, fmt.Errorf("provider %s: %w", name, err)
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

// imageReceiptStore reads and writes receipts below one private directory.
type imageReceiptStore struct {
	root string
}

func (store imageReceiptStore) path(engineID, imageID string) string {
	return filepath.Join(store.root, engineID, strings.TrimPrefix(imageID, "sha256:")+".json")
}

// key returns the per-host fingerprint key, creating it on first use.
func (store imageReceiptStore) key() ([]byte, error) {
	if err := os.MkdirAll(store.root, 0o700); err != nil {
		return nil, fmt.Errorf("create the image receipt directory: %w", err)
	}
	path := filepath.Join(store.root, imageFingerprintKeyName)
	if raw, err := os.ReadFile(path); err == nil {
		if len(raw) != imageFingerprintKeyBytes {
			return nil, errors.New("the image fingerprint key has an unexpected size")
		}
		return raw, nil
	}
	fresh := make([]byte, imageFingerprintKeyBytes)
	// crypto/rand.Read never returns an error.
	_, _ = rand.Read(fresh)
	if err := os.WriteFile(path, fresh, 0o600); err != nil {
		return nil, fmt.Errorf("write the image fingerprint key: %w", err)
	}
	return fresh, nil
}

func (store imageReceiptStore) write(receipt imageReceipt) error {
	directory := filepath.Dir(store.path(receipt.EngineID, receipt.ImageID))
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create the image receipt directory: %w", err)
	}
	raw, _ := json.MarshalIndent(receipt, "", "  ")
	target := store.path(receipt.EngineID, receipt.ImageID)
	temporary := target + ".tmp"
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return fmt.Errorf("write the image receipt: %w", err)
	}
	if err := os.Rename(temporary, target); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("write the image receipt: %w", err)
	}
	return nil
}

// read returns the receipt, found=false when none exists.
func (store imageReceiptStore) read(engineID, imageID string) (imageReceipt, bool, error) {
	raw, err := os.ReadFile(store.path(engineID, imageID))
	if os.IsNotExist(err) {
		return imageReceipt{}, false, nil
	}
	if err != nil {
		return imageReceipt{}, false, fmt.Errorf("read the image receipt: %w", err)
	}
	if len(raw) > maxImageReceiptBytes {
		return imageReceipt{}, false, errors.New("the image receipt is above its size bound")
	}
	var receipt imageReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return imageReceipt{}, false, errors.New("the image receipt is not valid JSON")
	}
	return receipt, true, nil
}

// revoke deletes any receipt for the image on this engine.
func (store imageReceiptStore) revoke(engineID, imageID string) error {
	if err := os.Remove(store.path(engineID, imageID)); err != nil && !os.IsNotExist(err) {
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

// checkImageReceipt is the admission rule: a passing receipt for this engine
// and image, for this binary's recipe, with the current credential fingerprint.
// It reads no label and repeats no layer scan.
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
	if receipt.RecipeDigest != agentimage.RecipeDigest || receipt.Contract != agentimage.ContractRevision {
		return fmt.Errorf("image admission: stale: receipt recipe digest %s and contract %s do not match this binary's %s and %s; %s", receipt.RecipeDigest, receipt.Contract, agentimage.RecipeDigest, agentimage.ContractRevision, build)
	}
	if receipt.Architecture != facts.EngineArchitecture || facts.ImageArchitecture != facts.EngineArchitecture {
		return fmt.Errorf("image admission: image architecture does not match the engine architecture %s; %s", facts.EngineArchitecture, build)
	}
	snapshot, err := loadCredentials()
	if err != nil {
		return fmt.Errorf("image admission: stale: credentials changed, run verify (a configured credential cannot be resolved); %s", verify)
	}
	key, err := store.key()
	if err != nil {
		return fmt.Errorf("image admission: %w", err)
	}
	if receipt.CredentialFingerprint != snapshot.fingerprint(key) {
		return fmt.Errorf("image admission: stale: credentials changed, run verify; %s", verify)
	}
	return nil
}

// imageReceiptNow is the receipt clock, a package seam.
var imageReceiptNow = func() string { return time.Now().UTC().Format(time.RFC3339) }
