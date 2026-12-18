//go:build e2e && linux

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

	"github.com/sneat-dev/wb/internal/testenv"
)

// sentinelHost puts a logging fake docker and a dsh that records any run
// first on PATH, with a private home and configuration, and returns the dsh
// marker and the docker call log.
func sentinelHost(t *testing.T) (string, string) {
	t.Helper()
	directory := t.TempDir()
	marker, calls := filepath.Join(directory, "dsh-ran"), filepath.Join(directory, "docker-calls")
	docker := "#!/bin/sh\necho \"$*\" >> '" + calls + "'\ncase \"$1\" in\n" +
		"  info) echo 'ENGINE linux aarch64';;\n" +
		"  context) echo '[{\"Name\":\"default\",\"Endpoints\":{\"docker\":{\"Host\":\"unix:///var/run/fake.sock\"}},\"Storage\":{}}]';;\n" +
		"  *) echo \"refused: $1\" >&2; exit 9;;\nesac\n"
	dsh := "#!/bin/sh\necho \"$*\" >> '" + marker + "'\n"
	bin := filepath.Join(directory, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{"docker": docker, "dsh": dsh} {
		if err := testenv.WriteExecutableFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(directory, "home")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("DOCKER_CONFIG", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	t.Setenv("OPENROUTER_API_KEY", "")
	_ = os.Unsetenv("DOCKER_HOST")
	_ = os.Unsetenv("DOCKER_CONTEXT")
	return marker, calls
}

// A dsh on the host PATH is never run by build, verify or contained
// admission: dsh runs only inside the admitted image.
//
//nolint:paralleltest // sentinelHost sets PATH and HOME with t.Setenv
func TestE2EImageCommandsNeverRunTheHostsDsh(t *testing.T) {
	marker, calls := sentinelHost(t)
	service := NewImageService()
	if result, err := service.Build(context.Background(), false, nil); err != nil || result.ImageID != "" {
		t.Fatalf("build against the fake engine = %+v, %v", result, err)
	}
	if result, err := service.Verify(context.Background(), goodID("a")); err != nil || result.Status == ImageStatusCurrent {
		t.Fatalf("verify against the fake engine = %+v, %v", result, err)
	}
	options := ContainerRuntimeOptions{Policy: executionTestPolicy(), RunID: testContainerRunID, Lifetime: time.Hour, stateDir: testContainerSlotStateDir(t)}
	if runtime, err := OpenContainerRuntime(context.Background(), options); err == nil {
		_ = runtime.Close()
		t.Fatal("contained admission passed against the fake engine")
	}
	logged, err := os.ReadFile(calls)
	if err != nil || !strings.Contains(string(logged), "info") {
		t.Fatalf("the fake engine was never asked (positive control): %q, %v", logged, err)
	}
	if ran, err := os.ReadFile(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the host's dsh ran: %q", ran)
	}
}

// runPID1 runs the container PID1 script with the host shell, as Docker runs
// it as the container's entrypoint, and returns its exit code and duration.
func runPID1(t *testing.T, lifetime string, closeStdin bool) (int, time.Duration) {
	t.Helper()
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Fatalf("the PID1 fixture needs coreutils timeout: %v", err)
	}
	command := exec.Command("/bin/sh", "-c", containerPID1Script, "wb-pid1", lifetime)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	if closeStdin {
		time.Sleep(200 * time.Millisecond)
		_ = stdin.Close()
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		_ = stdin.Close()
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("PID1 ended with %v, want an exit status", err)
		}
		return exit.ExitCode(), time.Since(started)
	case <-time.After(20 * time.Second):
		_ = command.Process.Kill()
		t.Fatal("PID1 outlived its watchdog")
		return 0, 0
	}
}

// The PID1 watchdog ends the container when its lifetime expires with stdin
// still open, and ends it at once when the controller closes stdin.
func TestE2EContainerPID1EndsOnWatchdogExpiryAndOnStdinClosure(t *testing.T) {
	t.Parallel()
	t.Run("the watchdog expires", func(t *testing.T) {
		t.Parallel()
		code, took := runPID1(t, "1s", false)
		if code != 143 || took < time.Second || took > 8*time.Second {
			t.Fatalf("exit %d after %v, want 143 after the 1s lifetime", code, took)
		}
	})
	t.Run("stdin closes", func(t *testing.T) {
		t.Parallel()
		code, took := runPID1(t, "60s", true)
		if code != 143 || took > 5*time.Second {
			t.Fatalf("exit %d after %v, want 143 soon after stdin closed", code, took)
		}
	})
}
