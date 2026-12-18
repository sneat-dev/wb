//go:build e2e

package agents

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
	"github.com/sneat-dev/wb/internal/testenv"
)

// e2eAgentImageJourneyEnv opts in to the journey below. It builds the full
// agent image from the recipe, which takes minutes and needs the network
// (base image, Debian packages, npm), so the default e2e tier skips it.
const e2eAgentImageJourneyEnv = "WB_E2E_AGENT_IMAGE_JOURNEY"

// e2eContainerMarker reports whether path exists inside a running container.
// The exec itself must succeed, so a failed exec is never read as "absent".
func e2eContainerMarker(t *testing.T, dockerPath, host, container, path string) bool {
	t.Helper()
	out, err := e2eDocker(t, dockerPath, host, "", "exec", container, "/bin/sh", "-c", "test -e '"+path+"'; echo marker=$?")
	switch {
	case err != nil:
		t.Fatalf("exec into %s failed, so the marker proves nothing: %v\n%s", container, err, out)
	case out == "marker=0":
		return true
	case out == "marker=1":
		return false
	}
	t.Fatalf("exec into %s printed %q, want marker=0 or marker=1", container, out)
	return false
}

// e2eImageIDs lists every image ID on the engine.
func e2eImageIDs(t *testing.T, dockerPath, host string) map[string]bool {
	t.Helper()
	out, err := e2eDocker(t, dockerPath, host, "", "image", "ls", "--all", "--quiet", "--no-trunc")
	if err != nil {
		t.Fatalf("list the engine's images: %v\n%s", err, out)
	}
	ids := map[string]bool{}
	for _, id := range strings.Fields(out) {
		ids[id] = true
	}
	return ids
}

// A successful journey (a real build of the recipe, verify, contained
// admission that starts the container, and the contained run's dsh version
// and configuration probes) never runs a dsh found on the host PATH, and the container the runtime really creates runs no image
// healthcheck: an image whose HEALTHCHECK writes a marker leaves none in the
// contained runtime, while the same image run plainly does.
//
//nolint:paralleltest // sets PATH, HOME, DOCKER_CONFIG and XDG_CONFIG_HOME with t.Setenv
func TestE2EVerifiedImageJourneyNeverRunsTheHostsDshNorTheImageHealthcheck(t *testing.T) {
	if os.Getenv(e2eAgentImageJourneyEnv) != "1" {
		t.Skip("builds the full agent image (minutes, network); set " + e2eAgentImageJourneyEnv + "=1 to run it")
	}
	dockerPath, host := realDockerEngine(t)
	plugin := resolveBuildxPlugin(os.Environ(), os.LookupEnv, os.UserHomeDir)
	directory := t.TempDir()
	marker := filepath.Join(directory, "dsh-ran")
	bin := filepath.Join(directory, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutableFile(filepath.Join(bin, "dsh"), []byte("#!/bin/sh\necho \"$*\" >> '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	userConfig := filepath.Join(directory, "docker-config")
	if err := os.MkdirAll(filepath.Join(userConfig, "cli-plugins"), 0o700); err != nil {
		t.Fatal(err)
	}
	if plugin != "" {
		if err := os.Symlink(plugin, filepath.Join(userConfig, "cli-plugins", "docker-buildx")); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(directory, "home")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+filepath.Dir(dockerPath)+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("DOCKER_CONFIG", userConfig)
	t.Setenv("DOCKER_HOST", host)
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	_ = os.Unsetenv("DOCKER_CONTEXT")
	if found, err := exec.LookPath("dsh"); err != nil || found != filepath.Join(bin, "dsh") {
		t.Fatalf("the sentinel is not the dsh on PATH: %q, %v", found, err)
	}
	ctx := context.Background()
	service := NewImageService()

	// The build is untagged, and a cached build can return an image the user
	// already has (the same recipe built earlier on this engine). Only an ID
	// that did not exist before is removed, by ID and without --force, so
	// nothing the user had is lost; a pre-existing image is left as it was.
	existing := e2eImageIDs(t, dockerPath, host)
	built, err := service.Build(ctx, false, nil)
	if err != nil || built.ImageID == "" {
		t.Fatalf("build = %+v, %v", built, err)
	}
	if !existing[built.ImageID] {
		t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "image", "rm", built.ImageID) })
	}

	// The admitted image differs from the built one only by a HEALTHCHECK that
	// writes a marker, which the probe and the runtime must both disable.
	// BuildKit resolves FROM by reference, never by a bare image ID.
	base := e2eName("wb-e2e-journey-base-")
	if out, err := e2eDocker(t, dockerPath, host, "", "tag", built.ImageID, base); err != nil {
		t.Fatalf("tag the built image: %v\n%s", err, out)
	}
	t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "image", "rm", base) })
	recipe := "FROM " + base + "\nHEALTHCHECK --interval=1s --timeout=1s --start-period=0s --retries=1 CMD touch /tmp/healthcheck-ran\n"
	tag := e2eName("wb-e2e-journey-")
	if out, err := e2eDocker(t, dockerPath, host, recipe, "buildx", "build", "--load", "--tag", tag, "-"); err != nil {
		t.Fatalf("build the healthcheck child: %v\n%s", err, out)
	}
	t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "image", "rm", tag) })
	imageID, err := e2eDocker(t, dockerPath, host, "", "image", "inspect", "--format", "{{.Id}}", tag)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := service.Verify(ctx, imageID)
	if err != nil || verified.Status != ImageStatusCurrent {
		t.Fatalf("verify of the healthcheck child = %+v, %v", verified, err)
	}

	control := e2eName("wb-e2e-journey-control-")
	t.Cleanup(func() { _, _ = e2eDocker(t, dockerPath, host, "", "rm", "--force", control) })
	if out, err := e2eDocker(t, dockerPath, host, "", "run", "--detach", "--name", control, "--read-only", "--tmpfs", "/tmp", "--entrypoint", "sleep", imageID, "60"); err != nil {
		t.Fatalf("run the control container: %v\n%s", err, out)
	}

	// The production slot state directory, under the private HOME, holds the
	// receipt verify just wrote; admission reads it there.
	// The contained launch is prepared as a real run prepares it, so the
	// runtime mounts the scoped input that holds the dsh model patch.
	policy := executionTestPolicy()
	policy.Image = imageID
	workspaceRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worktree, gitCommon := filepath.Join(workspaceRoot, "worktree"), filepath.Join(workspaceRoot, "git-common")
	if err := errors.Join(os.Mkdir(worktree, 0o755), os.Mkdir(gitCommon, 0o755)); err != nil {
		t.Fatal(err)
	}
	fields := containedDshTestFields(worktree, gitCommon, t.TempDir())
	launch, err := PrepareContainedDshLaunch(fields)
	if err != nil {
		t.Fatalf("prepare the contained launch: %v", err)
	}
	runtime, err := OpenContainerRuntime(ctx, ContainerRuntimeOptions{Policy: policy, RunID: testContainerRunID, Lifetime: 2 * time.Minute, Workspace: launch.Workspace})
	if err != nil {
		t.Fatalf("contained admission of the verified image: %v", err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	contained := runtime.ContainerID()
	if healthcheck, _ := e2eDocker(t, dockerPath, host, "", "inspect", "--format", "{{json .Config.Healthcheck.Test}}", contained); healthcheck != `["NONE"]` {
		t.Fatalf("the contained runtime's healthcheck test = %s", healthcheck)
	}
	time.Sleep(5 * time.Second)
	if !e2eContainerMarker(t, dockerPath, host, control, "/tmp/healthcheck-ran") {
		t.Fatal("the control container never ran its healthcheck: the fixture proves nothing")
	}
	if e2eContainerMarker(t, dockerPath, host, contained, "/tmp/healthcheck-ran") {
		t.Fatal("the image healthcheck ran inside the contained runtime")
	}
	// The contained run's own setup probes: the worker home, the image's dsh
	// version, and the composed configuration with the run's patch, verified
	// exactly as a run verifies it. They need no credential; only the model
	// call that follows does.
	if err := runtime.PrepareWorkerHome(ctx); err != nil {
		t.Fatalf("prepare the contained worker home: %v", err)
	}
	version, err := runContainedDshVersion(ctx, runtime)
	if err != nil || !strings.Contains(version, agentimage.DshVersion) {
		t.Fatalf("contained dsh version = %q, %v; want %s", version, err, agentimage.DshVersion)
	}
	dump, err := runContainedDshDump(ctx, runtime)
	if err != nil {
		t.Fatalf("dump the contained dsh configuration: %v", err)
	}
	if err := verifyContainedDshDump(dump, fields.Model, fields.CredentialEnvName, containedDshEffectiveBaseURL(fields.BaseURL)); err != nil {
		t.Fatalf("verify the contained dsh configuration: %v", err)
	}
	if err := runtime.Close(); err != nil {
		t.Fatalf("close the contained runtime: %v", err)
	}

	if ran, err := os.ReadFile(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the host's dsh ran: %q", ran)
	}
	// The positive control: the sentinel records a run when one happens.
	if out, err := exec.Command("dsh", "control").CombinedOutput(); err != nil {
		t.Fatalf("run the sentinel: %v\n%s", err, out)
	}
	if ran, err := os.ReadFile(marker); err != nil || string(ran) != "control\n" {
		t.Fatalf("the sentinel did not record its own run: %q, %v", ran, err)
	}
}
