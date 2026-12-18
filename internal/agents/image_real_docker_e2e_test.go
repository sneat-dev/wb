//go:build e2e

package agents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/testenv"
)

// e2eBaseImage is a small public image pinned by its index digest; the real
// Docker tests below build their fixtures from it.
const e2eBaseImage = "alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc"

// realDockerEngine finds the user's Docker client and the endpoint it uses,
// or skips: these tests need a reachable engine with BuildKit.
func realDockerEngine(t *testing.T) (string, string) {
	t.Helper()
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("no docker client on PATH")
	}
	raw, err := exec.Command(dockerPath, "context", "inspect").Output()
	var contexts []dockerContextInspect
	if err != nil || json.Unmarshal(raw, &contexts) != nil || len(contexts) != 1 {
		t.Skip("the docker client reports no usable context")
	}
	host := contexts[0].Endpoints.Docker.Host
	if err := exec.Command(dockerPath, "--host", host, "buildx", "version").Run(); err != nil {
		t.Skip("no reachable engine with BuildKit")
	}
	return dockerPath, host
}

func e2eDocker(t *testing.T, dockerPath, host string, stdin string, args ...string) (string, error) {
	t.Helper()
	command := exec.Command(dockerPath, append([]string{"--host", host}, args...)...)
	if stdin != "" {
		command.Stdin = strings.NewReader(stdin)
	}
	out, err := command.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func e2eName(prefix string) string {
	random := make([]byte, 6)
	_, _ = rand.Read(random)
	return prefix + hex.EncodeToString(random)
}

// The probe container runs with the image healthcheck disabled: an image
// whose HEALTHCHECK writes a marker leaves none in the probe, while the same
// image run plainly does (the positive control).
func TestE2EImageProbeDisablesTheImageHealthcheck(t *testing.T) {
	t.Parallel()
	dockerPath, host := realDockerEngine(t)
	tag := e2eName("wb-e2e-healthcheck-")
	recipe := "FROM " + e2eBaseImage + "\nHEALTHCHECK --interval=1s --timeout=1s --start-period=0s --retries=1 CMD touch /tmp/healthcheck-ran\n"
	if out, err := e2eDocker(t, dockerPath, host, recipe, "buildx", "build", "--load", "--tag", tag, "-"); err != nil {
		t.Fatalf("build the healthcheck fixture: %v\n%s", err, out)
	}
	t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "image", "rm", "--force", tag) })
	imageID, err := e2eDocker(t, dockerPath, host, "", "image", "inspect", "--format", "{{.Id}}", tag)
	if err != nil {
		t.Fatal(err)
	}

	control := e2eName("wb-e2e-healthcheck-control-")
	t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "rm", "--force", control) })
	if out, err := e2eDocker(t, dockerPath, host, "", "run", "--detach", "--name", control, "--read-only", "--tmpfs", "/tmp", imageID, "sleep", "30"); err != nil {
		t.Fatalf("run the control container: %v\n%s", err, out)
	}

	probe := e2eName("wb-e2e-healthcheck-probe-")
	t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "rm", "--force", probe) })
	if out, err := e2eDocker(t, dockerPath, host, "", probeCreateArgs(probe, "e2e", imageID, 30*time.Second)...); err != nil {
		t.Fatalf("create the probe container: %v\n%s", err, out)
	}
	healthcheck, _ := e2eDocker(t, dockerPath, host, "", "inspect", "--format", "{{json .Config.Healthcheck.Test}}", probe)
	if healthcheck != `["NONE"]` {
		t.Fatalf("the probe container's healthcheck test = %s", healthcheck)
	}
	if out, err := e2eDocker(t, dockerPath, host, "", "start", probe); err != nil {
		t.Fatalf("start the probe container: %v\n%s", err, out)
	}
	time.Sleep(5 * time.Second)
	if _, err := e2eDocker(t, dockerPath, host, "", "exec", control, "test", "-e", "/tmp/healthcheck-ran"); err != nil {
		t.Fatal("the control container never ran its healthcheck: the fixture proves nothing")
	}
	if _, err := e2eDocker(t, dockerPath, host, "", "exec", probe, "test", "-e", "/tmp/healthcheck-ran"); err == nil {
		t.Fatal("the image healthcheck ran inside the probe container")
	}
}

// The isolated client never runs a credential helper from the user's PATH or
// configuration, for a build that pulls and for verify; the same helpers fire
// for the user's own client (the positive control).
//
//nolint:paralleltest // sets PATH and DOCKER_CONFIG for the production client with t.Setenv
func TestE2EImageClientNeverRunsTheUsersCredentialHelpers(t *testing.T) {
	dockerPath, host := realDockerEngine(t)
	directory := t.TempDir()
	markers := filepath.Join(directory, "helper-runs")
	helpers := filepath.Join(directory, "helpers")
	if err := os.Mkdir(helpers, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"osxkeychain", "desktop", "pass", "secretservice"} {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + markers + "'\necho 'credentials not found in native keychain'\nexit 1\n"
		if err := testenv.WriteExecutableFile(filepath.Join(helpers, "docker-credential-"+name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	userConfig := filepath.Join(directory, "docker-config")
	if err := os.MkdirAll(filepath.Join(userConfig, "cli-plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"credsStore":"desktop","credHelpers":{"docker.io":"osxkeychain","index.docker.io":"pass","registry-1.docker.io":"secretservice"}}`
	if err := os.WriteFile(filepath.Join(userConfig, "config.json"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if plugin := resolveBuildxPlugin(os.Environ(), os.LookupEnv, os.UserHomeDir); plugin != "" {
		if err := os.Symlink(plugin, filepath.Join(userConfig, "cli-plugins", "docker-buildx")); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", helpers+string(os.PathListSeparator)+filepath.Dir(dockerPath)+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_CONFIG", userConfig)
	t.Setenv("DOCKER_HOST", host)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(directory, "xdg"))
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	tag := e2eName("wb-e2e-helpers-")
	t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "image", "rm", "--force", tag) })
	build := []string{"buildx", "build", "--pull", "--tag", tag, "-"}
	recipe := "FROM " + e2eBaseImage + "\n"

	// docker pull consults the credential store before it calls the engine,
	// every time, so it is a deterministic control (a build's registry lookup
	// may be answered from BuildKit's resolver cache).
	control := exec.Command(dockerPath, "pull", "--quiet", e2eBaseImage)
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("the user's client pull: %v\n%s", err, out)
	}
	if ran, _ := os.ReadFile(markers); len(ran) == 0 {
		t.Fatal("the user's client ran no credential helper: the fixture proves nothing")
	}
	if err := os.Remove(markers); err != nil {
		t.Fatal(err)
	}

	engine, err := openProductionImageEngine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer engine.close()
	if out, err := engine.commands.command(context.Background(), []string{"pull", "--quiet", e2eBaseImage}); err != nil {
		t.Fatalf("the isolated client pull: %v\n%s", err, out)
	}
	var out strings.Builder
	if err := engine.stream(context.Background(), build, strings.NewReader(recipe), &out, &out); err != nil {
		t.Fatalf("the isolated client build: %v\n%s", err, out.String())
	}
	if result, err := NewImageService().Verify(context.Background(), e2eBaseImage); err != nil || result.Status == ImageStatusCurrent {
		t.Fatalf("verify of a non-recipe image = %+v, %v", result, err)
	}
	if ran, err := os.ReadFile(markers); err == nil {
		t.Fatalf("the isolated client ran a credential helper: %s", ran)
	}
}
