package claudesettings

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestMergeInboxPreservesHandlersAndSettings(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	const command = "wb hooks agent inbox 2>/dev/null; exit 0"
	if raw, changed, err := MergeInbox(path, command); err != nil || !changed || !json.Valid(raw) {
		t.Fatal(string(raw), err)
	}
	if _, _, err := MergeInbox(dir, command); err == nil {
		t.Fatal("read failure ignored")
	}
	for _, bad := range []string{"{", "null", `{"hooks":null}`, `{"hooks":{"UserPromptSubmit":{}}}`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := MergeInbox(path, command); err == nil {
			t.Fatalf("invalid settings accepted: %s", bad)
		}
	}
	before := []byte(`{"other":9999999999999999999,"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"guard"}]}],"SessionStart":[{"hooks":[{"command":"existing"}]}]}}`)
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	raw, changed, err := MergeInbox(path, command)
	encoded, errEncode := json.Marshal(command)
	if errEncode != nil {
		t.Fatal(errEncode)
	}
	if err != nil || !changed || bytes.Count(raw, encoded) != 3 || !bytes.Contains(raw, []byte("9999999999999999999")) || !bytes.Contains(raw, []byte("existing")) || !bytes.Contains(raw, []byte("guard")) {
		t.Fatal(string(raw), err)
	}
	if err := WriteAtomically(path, raw); err != nil {
		t.Fatal(err)
	}
	again, changed, err := MergeInbox(path, command)
	if err != nil || changed || !bytes.Equal(again, raw) {
		t.Fatal(string(again), err)
	}
}

func TestGuardAndInboxInstallersShareLockAndPreserveSettingsLinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	release, err := LockInstall(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockInstall(path); err == nil {
		t.Fatal("overlapping update admitted")
	}
	release()
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LockInstall(filepath.Join(path, "hooks.json")); err == nil {
		t.Fatal("invalid folder admitted")
	}
	link := filepath.Join(dir, "hooks.json")
	if err := os.Symlink(path, link); err != nil {
		t.Skip(err)
	}
	if _, err := LockInstall(link); err == nil {
		t.Fatal("settings symlink replacement admitted")
	}
	if original, err := os.Readlink(link); err != nil || original != path {
		t.Fatal(original, err)
	}
}
