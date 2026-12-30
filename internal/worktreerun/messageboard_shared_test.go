package worktreerun

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/session"
)

func TestSharedPilotUsesOnlyTheOwnerPrivateConfigurationOfTheRegisteredActor(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("pilot requires private POSIX state")
	}
	root := newPilotTestRoot(t)
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "fixture.json")
	if _, err := SharedPilot(root, "", "team"); err == nil || !strings.Contains(err.Error(), SharedPilotEnv) {
		t.Fatalf("shared route did not require explicit configuration: %v", err)
	}
	if _, err := SharedPilot(root+"\x00", path, "team"); err == nil {
		t.Fatal("invalid projects root reached credential lookup")
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedPilot(root, path, "team"); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("shared configuration in a public root was accepted: %v", err)
	}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedPilot(root, filepath.Join(filepath.Dir(root), "outside.json"), "team"); err == nil {
		t.Fatal("foreign credential source was accepted")
	}
	if err := os.Symlink(filepath.Join(root, "missing"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedPilot(root, path, "team"); err == nil {
		t.Fatal("symlinked credential source was accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"token":"private-value"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedPilot(root, path, "team"); err == nil || !strings.Contains(err.Error(), "owner-only") {
		t.Fatalf("read a public configuration: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedPilot(root, path, "team"); err == nil || strings.Contains(err.Error(), "private-value") {
		t.Fatalf("incomplete configuration leaked token: %v", err)
	}
	address := "http://127.0.0.1:41283"
	data := fmt.Sprintf(`{"board":"team","base_url":%q,"space_id":"fixture-space","session_id":"fixture-session","token":"private-value"}`, address)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedPilot(root, path, "unrelated"); err == nil || !strings.Contains(err.Error(), "selection") {
		t.Fatalf("unrelated board reached an isolated credential: %v", err)
	}
	if _, err := SharedPilot(root, path, "team"); err == nil || !strings.Contains(err.Error(), "registered fixture session") {
		t.Fatalf("unregistered process qualified a shared board: %v", err)
	}
	dir := filepath.Join(root, ".wb", session.DirName)
	if _, err := session.Register(dir, session.Record{PID: os.Getpid(), WBSessionID: "unrelated-session"}); err != nil {
		t.Fatal(err)
	}
	if _, err := SharedPilot(root, path, "team"); err == nil {
		t.Fatal("foreign process session used a configured credential")
	}
	if _, err := session.Register(dir, session.Record{PID: os.Getpid(), WBSessionID: "fixture-session"}); err != nil {
		t.Fatal(err)
	}
	config, err := SharedPilot(root, path, "team")
	if err != nil || config.BaseURL != address || config.Token != "private-value" || config.SpaceID != "fixture-space" || config.SessionID != "fixture-session" {
		t.Fatalf("expected verified fixture configuration; err=%v", err)
	}
}
