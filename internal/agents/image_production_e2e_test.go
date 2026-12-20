//go:build e2e

package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
)

// fakeDockerOnPath installs a docker executable that answers the two commands
// the production engine opens with, and nothing else.
func fakeDockerOnPath(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n  info) echo 'ENGINE linux aarch64';;\n  context) echo '[{\"Name\":\"default\",\"Endpoints\":{\"docker\":{\"Host\":\"unix:///var/run/fake.sock\"}},\"Storage\":{}}]';;\n  *) echo \"unexpected $*\" >&2; exit 9;;\nesac\n"
	if err := testenv.WriteExecutableFile(filepath.Join(directory, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return directory
}

//nolint:paralleltest // sets PATH, HOME and DOCKER_HOST with t.Setenv
func TestE2EOpenProductionImageEngineIsolatesTheClient(t *testing.T) {
	t.Setenv("PATH", fakeDockerOnPath(t)+":/usr/bin:/bin")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	_ = os.Unsetenv("DOCKER_HOST")
	engine, err := openProductionImageEngine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := engine.commands.command(context.Background(), []string{"info"})
	if err != nil || !strings.Contains(string(raw), "ENGINE") {
		t.Fatalf("info = %q, %v", raw, err)
	}
	var out strings.Builder
	if err := engine.stream(context.Background(), []string{"info"}, nil, &out, nil); err != nil || !strings.Contains(out.String(), "ENGINE") {
		t.Fatalf("stream = %q, %v", out.String(), err)
	}
	engine.close()

	t.Setenv("DOCKER_HOST", "unix:///var/run/explicit.sock")
	explicit, err := openProductionImageEngine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	explicit.close()

	t.Setenv("PATH", t.TempDir())
	if _, err := openProductionImageEngine(context.Background()); err == nil || !strings.Contains(err.Error(), "docker is unavailable") {
		t.Fatalf("no docker on PATH = %v", err)
	}
	t.Setenv("PATH", fakeDockerOnPath(t))
	_ = os.Unsetenv("DOCKER_HOST")
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
	if _, err := openProductionImageEngine(context.Background()); err == nil {
		t.Fatal("an unusable temporary directory was accepted")
	}
}
