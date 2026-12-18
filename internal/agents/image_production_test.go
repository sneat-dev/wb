package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDockerOnPath installs a docker executable that answers the two commands
// the production engine opens with, and nothing else.
func fakeDockerOnPath(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n  info) echo 'ENGINE linux aarch64';;\n  context) echo '[{\"Endpoints\":{\"docker\":{\"Host\":\"unix:///var/run/fake.sock\"}},\"Storage\":{}}]';;\n  *) echo \"unexpected $*\" >&2; exit 9;;\nesac\n"
	if err := os.WriteFile(filepath.Join(directory, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return directory
}

//nolint:paralleltest // sets HOME and XDG_CONFIG_HOME with t.Setenv
func TestProductionImageDepsReadTheUsersConfiguration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("WB_TEST_PROD_CREDENTIAL", "prod-value")
	// The built-in providers' variables, unset: an exported one would count.
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	deps := productionImageDeps()
	service := NewImageService()
	if service.deps.openEngine == nil || service.deps.probeLifetime != deps.probeLifetime {
		t.Fatal("the production service is not wired")
	}
	if snapshot, err := deps.loadCredentials(); err != nil || len(snapshot) != 0 {
		t.Fatalf("no wb.yaml = %v, %v", snapshot, err)
	}
	if _, err := deps.configuredImage(); err == nil {
		t.Fatal("an unconfigured image was reported")
	}
	if got := deps.revision(); got == "" {
		t.Fatal("the revision is empty")
	}
	root, err := deps.receiptRoot()
	if err != nil || !strings.HasSuffix(root, filepath.Join("wb", "linux-execution", imageReceiptDirName)) {
		t.Fatalf("receipt root = %q, %v", root, err)
	}
	if deps.configPath() != filepath.Join(home, "xdg", "wb", "wb.yaml") {
		t.Fatalf("config path = %q", deps.configPath())
	}

	image := goodID("c")
	config := "agents:\n  providers:\n    p:\n      base_url: https://x.invalid\n      credential_env: WB_TEST_PROD_CREDENTIAL\n      wire_api: chat\n  execution:\n    mode: linux-container\n    image: " + image +
		"\n    memory_bytes: 8589934592\n    memory_swap_bytes: 8589934592\n    cpu_count: 2\n    pids_limit: 128\n    max_parallel: 1\n"
	_ = os.MkdirAll(filepath.Dir(deps.configPath()), 0o700)
	_ = os.WriteFile(deps.configPath(), []byte(config), 0o600)
	if snapshot, err := deps.loadCredentials(); err != nil || len(snapshot) != 1 {
		t.Fatalf("snapshot = %v, %v", snapshot, err)
	}
	if got, err := deps.configuredImage(); err != nil || got != image {
		t.Fatalf("configured image = %q, %v", got, err)
	}
	_ = os.WriteFile(deps.configPath(), []byte("agents:\n  execution:\n    mode: nonsense\n"), 0o600)
	if _, err := deps.configuredImage(); err == nil {
		t.Fatal("an invalid agents.execution block was accepted")
	}
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if _, err := deps.receiptRoot(); err == nil {
		t.Fatal("a missing home directory produced a receipt root")
	}
}

//nolint:paralleltest // sets PATH, HOME and DOCKER_HOST with t.Setenv
func TestOpenProductionImageEngineIsolatesTheClient(t *testing.T) {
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
