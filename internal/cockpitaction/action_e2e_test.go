//go:build e2e

package cockpitaction

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

//nolint:paralleltest // t.Setenv scopes WB_OPERATION_ID, the governed-helper marker ApplySigned reads from the process environment.
func TestE2EWorkerHelperUsesPublicAssignmentKeyWithoutCredentialFiles(t *testing.T) {
	ports := DefaultPorts()
	ports.Remote = func(context.Context, string, string) (string, error) { return "remote-head", nil }
	root := t.TempDir()
	dir := filepath.Join(root, "repo")
	remote := filepath.Join(root, "origin")
	for _, args := range [][]string{{"init", "--initial-branch", "feature", dir}, {"init", "--bare", remote}, {"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "fixture"}, {"-C", dir, "remote", "add", "origin", remote}} {
		if b, e := exec.Command("git", args...).CombinedOutput(); e != nil {
			t.Fatalf("fixture: %v %s", e, b)
		}
	}
	snapshot := testSnapshot()
	snapshot.Path = dir
	snapshot, e := Observe(context.Background(), snapshot, ports)
	if e != nil {
		t.Fatal(e)
	}
	payload := Payload{Action: "worktree.retire", Target: snapshot, Root: root, Worker: "local", Key: "test-operation", Expires: time.Now().Add(time.Minute)}
	public, private, _ := ed25519.GenerateKey(rand.Reader)
	signed, e := Sign(payload, private)
	if e != nil {
		t.Fatal(e)
	}
	key := base64.RawURLEncoding.EncodeToString(public)
	t.Setenv("WB_OPERATION_ID", "")
	if e = ApplySigned(context.Background(), key, signed, "/unused", io.Discard, io.Discard); e == nil {
		t.Fatal("accepted ungoverned helper")
	}
	t.Setenv("WB_OPERATION_ID", "test-operation")
	if e = ApplySigned(context.Background(), "invalid!", signed, "/unused", io.Discard, io.Discard); e == nil {
		t.Fatal("accepted invalid assignment key")
	}
	if e = ApplySigned(context.Background(), key, signed+"x", "/unused", io.Discard, io.Discard); e == nil {
		t.Fatal("accepted forged assignment")
	}
	// The test executable consumes no lifecycle action: true is only a harmless
	// subprocess stand-in used to verify inherited output/error plumbing.
	executable, e := exec.LookPath("true")
	if e != nil {
		t.Fatal(e)
	}
	if e = applySigned(context.Background(), key, signed, executable, ports, io.Discard, io.Discard); e != nil {
		t.Fatal(e)
	}
	var output bytes.Buffer
	if e = ports.Run(context.Background(), root, "/bin/sh", []string{"-c", "printf worker-output"}, &output, io.Discard); e != nil || output.String() != "worker-output" {
		t.Fatalf("output=%s %v", output.String(), e)
	}
	ports.Run = func(_ context.Context, _, _ string, _ []string, out, _ io.Writer) error {
		_, _ = io.WriteString(out, `{"refusal_code":"head-changed","body":"PRIVATE PROVIDER BODY"}`)
		return errors.New("exit status 1")
	}
	output.Reset()
	e = applySigned(context.Background(), key, signed, executable, ports, &output, io.Discard)
	if e == nil || !strings.Contains(output.String(), "head-changed") || strings.Contains(output.String(), "PRIVATE PROVIDER BODY") {
		t.Fatalf("refusal receipt = %s, error = %v", output.String(), e)
	}
}
