package agents

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func contextJSON(host string) []byte {
	return []byte(`[{"Name":"remote","Endpoints":{"docker":{"Host":"` + host + `"}},"Storage":{"TLSPath":"TLSDIR"}}]`)
}

// defaultContextJSON is what the Docker client prints for the context it
// builds from DOCKER_HOST: its TLS settings live in the environment.
func defaultContextJSON(host string) []byte {
	return []byte(`[{"Name":"default","Endpoints":{"docker":{"Host":"` + host + `"}},"Storage":{"TLSPath":"<IN MEMORY>"}}]`)
}

func TestIsolatedDockerTransportAsksTheUsersClientWhichEngineToUse(t *testing.T) {
	t.Parallel()
	noHome := func() (string, error) { return "", errors.New("no home") }
	noEnv := func(string) (string, bool) { return "", false }
	var asked [][]string
	answer := func(raw []byte) containerDockerCommand {
		return func(_ context.Context, args []string) ([]byte, error) {
			asked = append(asked, args)
			return raw, nil
		}
	}

	// Both DOCKER_HOST and DOCKER_CONTEXT are set. WB does not decide between
	// them: it asks the user's client, and uses exactly the endpoint the client
	// reports (Docker 29.8.2 reports the DOCKER_HOST one, as the default
	// context).
	user := []string{"HOME=/home/u", "PATH=/usr/local/bin:/bin", "DOCKER_HOST=tcp://h:2376", "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/c", "DOCKER_CONTEXT=x", "DOCKER_CONFIG=/nonexistent", "DOCKER_API_VERSION=1.44"}
	environment, directory, err := isolatedDockerTransport(context.Background(), "/usr/local/bin/docker", user, answer(defaultContextJSON("tcp://reported:2376")), noEnv, noHome)
	if err != nil || len(asked) != 1 || strings.Join(asked[0], " ") != "context inspect" {
		t.Fatalf("transport = %v, asked %v", err, asked)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory) })
	joined := strings.Join(environment, "\n")
	for _, want := range []string{"DOCKER_HOST=tcp://reported:2376", "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/c", "DOCKER_API_VERSION=1.44",
		"DOCKER_CONFIG=" + filepath.Join(directory, "config"), "HOME=" + filepath.Join(directory, "home"), "PATH=" + filepath.Join(directory, "bin")} {
		if !strings.Contains(joined, want) {
			t.Fatalf("environment %q lacks %q", joined, want)
		}
	}
	for _, leaked := range []string{"DOCKER_CONTEXT", "/nonexistent", "tcp://h:2376", "/home/u", "/usr/local/bin:"} {
		if strings.Contains(joined, leaked) {
			t.Fatalf("the user's client selection or search path leaked (%q): %q", leaked, joined)
		}
	}
	// The private PATH holds only docker, so no credential helper resolves.
	entries, _ := os.ReadDir(filepath.Join(directory, "bin"))
	if len(entries) != 1 || entries[0].Name() != "docker" {
		t.Fatalf("the private PATH holds %v", entries)
	}
	if target, _ := os.Readlink(filepath.Join(directory, "bin", "docker")); target != "/usr/local/bin/docker" {
		t.Fatalf("docker link = %q", target)
	}
	if entries, _ := os.ReadDir(filepath.Join(directory, "config")); len(entries) != 0 {
		t.Fatalf("no plugin exists, yet the private configuration holds %v", entries)
	}
	if entries, _ := os.ReadDir(filepath.Join(directory, "home")); len(entries) != 0 {
		t.Fatalf("the private HOME holds %v", entries)
	}

	// A verified default-context TLS endpoint without DOCKER_CERT_PATH keeps
	// the client's own certificate directory, pinned before HOME changes.
	certs := map[string][]string{
		"the user's DOCKER_CONFIG": {"DOCKER_TLS_VERIFY=1", "DOCKER_CONFIG=/u/docker"},
		"the home .docker":         {"DOCKER_TLS_VERIFY=1"},
	}
	wants := map[string]string{"the user's DOCKER_CONFIG": "DOCKER_CERT_PATH=/u/docker", "the home .docker": "DOCKER_CERT_PATH=/home/v/.docker"}
	for name, user := range certs {
		environment, directory, err := isolatedDockerTransport(context.Background(), "/d", user, answer(defaultContextJSON("tcp://h:2376")), noEnv, func() (string, error) { return "/home/v", nil })
		if err != nil || !strings.Contains(strings.Join(environment, "\n"), wants[name]) {
			t.Fatalf("%s: %v, %q", name, err, environment)
		}
		removeDockerConfigDir(directory)
	}
	environment, directory2, _ := isolatedDockerTransport(context.Background(), "/d", []string{"DOCKER_TLS_VERIFY=1"}, answer(defaultContextJSON("tcp://h:2376")), noEnv, noHome)
	t.Cleanup(func() { removeDockerConfigDir(directory2) })
	if strings.Contains(strings.Join(environment, "\n"), "DOCKER_CERT_PATH") {
		t.Fatal("a certificate path was invented without a home")
	}
	environment, directory3, _ := isolatedDockerTransport(context.Background(), "/d", nil, answer(defaultContextJSON("unix:///var/run/docker.sock")), noEnv, noHome)
	t.Cleanup(func() { removeDockerConfigDir(directory3) })
	if joined := strings.Join(environment, "\n"); strings.Contains(joined, "TLS") || strings.Contains(joined, "CERT") {
		t.Fatalf("a plain default context gained TLS settings: %q", joined)
	}
}

func TestIsolatedDockerTransportPinsANamedContextAndItsTLSMaterial(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	noHome := func() (string, error) { return "", errors.New("no home") }
	noEnv := func(string) (string, bool) { return "", false }
	tlsRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tlsRoot, "docker"), 0o700)
	withTLS := func(_ context.Context, _ []string) ([]byte, error) {
		return []byte(strings.ReplaceAll(string(contextJSON("tcp://h:2376")), "TLSDIR", tlsRoot)), nil
	}
	environment, directory, err := isolatedDockerTransport(context.Background(), "/d", []string{"HOME=" + home}, withTLS, noEnv, func() (string, error) { return home, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory) })
	joined := strings.Join(environment, "\n")
	if !strings.Contains(joined, "DOCKER_HOST=tcp://h:2376") || !strings.Contains(joined, "DOCKER_CERT_PATH="+filepath.Join(tlsRoot, "docker")) || !strings.Contains(joined, "DOCKER_TLS_VERIFY=1") {
		t.Fatalf("the context endpoint and TLS material were not pinned: %q", joined)
	}
	skip := func(_ context.Context, _ []string) ([]byte, error) {
		return []byte(strings.ReplaceAll(strings.Replace(string(contextJSON("tcp://h:2376")), `"Host"`, `"SkipTLSVerify":true,"Host"`, 1), "TLSDIR", tlsRoot)), nil
	}
	environment, directory2, _ := isolatedDockerTransport(context.Background(), "/d", nil, skip, noEnv, noHome)
	t.Cleanup(func() { removeDockerConfigDir(directory2) })
	if strings.Contains(strings.Join(environment, "\n"), "DOCKER_TLS_VERIFY") {
		t.Fatal("a context that skips TLS verification gained DOCKER_TLS_VERIFY")
	}

	// A plugin in the user's home is linked into the private configuration.
	plugin := filepath.Join(home, ".docker", "cli-plugins", "docker-buildx")
	_ = os.MkdirAll(filepath.Dir(plugin), 0o755)
	_ = os.WriteFile(plugin, []byte("buildx plugin placeholder, never run\n"), 0o600)
	inspect := func(_ context.Context, _ []string) ([]byte, error) { return contextJSON("unix:///a"), nil }
	_, directory3, err := isolatedDockerTransport(context.Background(), "/d", nil, inspect, noEnv, func() (string, error) { return home, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory3) })
	if target, _ := os.Readlink(filepath.Join(directory3, "config", "cli-plugins", "docker-buildx")); target != plugin {
		t.Fatalf("plugin link = %q, want %q", target, plugin)
	}
	if resolveBuildxPlugin(nil, noEnv, noHome) != "" && !strings.HasPrefix(resolveBuildxPlugin(nil, noEnv, noHome), "/usr") {
		t.Fatal("an unexpected plugin location")
	}
}

//nolint:paralleltest // a case sets TMPDIR with t.Setenv
func TestIsolatedDockerTransportRefusesWhatItCannotPin(t *testing.T) {
	noHome := func() (string, error) { return "", errors.New("no home") }
	noEnv := func(string) (string, bool) { return "", false }
	cases := map[string]containerDockerCommand{
		"the context command fails": func(context.Context, []string) ([]byte, error) { return nil, errors.New("down") },
		"not exactly one context":   func(context.Context, []string) ([]byte, error) { return []byte(`[]`), nil },
		"not JSON":                  func(context.Context, []string) ([]byte, error) { return []byte(`nope`), nil },
		"an ssh endpoint":           func(context.Context, []string) ([]byte, error) { return contextJSON("ssh://u@h"), nil },
	}
	for name, inspect := range cases {
		if _, directory, err := isolatedDockerTransport(context.Background(), "/d", nil, inspect, noEnv, noHome); err == nil {
			removeDockerConfigDir(directory)
			t.Fatalf("%s was accepted", name)
		}
	}
	plain := func(context.Context, []string) ([]byte, error) { return defaultContextJSON("unix:///a"), nil }
	// A docker binary that cannot be linked fails closed and leaves nothing.
	if _, directory, err := isolatedDockerTransport(context.Background(), "", nil, plain, noEnv, noHome); err == nil || directory != "" {
		t.Fatalf("an empty docker path = %v, %q", err, directory)
	}
	// The private directory step fails closed.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(tmp, "absent"))
	if _, _, err := isolatedDockerTransport(context.Background(), "/d", nil, plain, noEnv, noHome); err == nil {
		t.Fatal("an unusable temporary directory was accepted")
	}
	t.Setenv("TMPDIR", tmp)
	pluginDir := filepath.Join(tmp, "plugins", "cli-plugins")
	_ = os.MkdirAll(pluginDir, 0o755)
	_ = os.WriteFile(filepath.Join(pluginDir, "docker-buildx"), []byte("x"), 0o600)
	user := []string{"DOCKER_CONFIG=" + filepath.Join(tmp, "plugins")}
	environment, directory, err := isolatedDockerTransport(context.Background(), "/d", user, plain, noEnv, noHome)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory) })
	if strings.Contains(strings.Join(environment, "\n"), "DOCKER_CONFIG="+filepath.Join(tmp, "plugins")) {
		t.Fatal("the user's DOCKER_CONFIG leaked into the isolated environment")
	}
}

func TestRemoveDockerConfigDirOnlyRemovesItsOwnDirectories(t *testing.T) {
	t.Parallel()
	foreign := t.TempDir()
	removeDockerConfigDir(foreign)
	removeDockerConfigDir("")
	if _, err := os.Stat(foreign); err != nil {
		t.Fatal("a directory WB did not create was removed")
	}
	own, _ := os.MkdirTemp("", dockerConfigDirPrefix)
	removeDockerConfigDir(own)
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatal("the private directory was not removed")
	}
}

func TestStreamBoundedDockerCommandAndBytesStream(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	err := streamBoundedDockerCommand(context.Background(), "/bin/sh", []string{"PATH=/usr/bin:/bin"}, []string{"-c", "cat; echo to-stderr >&2"}, strings.NewReader("in"), &stdout, &stderr)
	if err != nil || stdout.String() != "in" || !strings.Contains(stderr.String(), "to-stderr") {
		t.Fatalf("stream = %v, %q, %q", err, stdout.String(), stderr.String())
	}
	err = streamBoundedDockerCommand(context.Background(), "/bin/sh", nil, []string{"-c", "echo diagnostic >&2; exit 3"}, nil, &stdout, nil)
	var failure *containerDockerError
	if !errors.As(err, &failure) || !strings.Contains(failure.Stderr, "diagnostic") {
		t.Fatalf("a failing command = %v", err)
	}
	long := &headBuffer{limit: 4}
	_, _ = long.Write([]byte("abcdef"))
	_, _ = long.Write([]byte("gh"))
	if long.buffer.String() != "abcd" {
		t.Fatalf("head buffer = %q", long.buffer.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	t.Cleanup(cancel)
	if err := streamBoundedDockerCommand(ctx, "/bin/sh", nil, []string{"-c", "sleep 5"}, nil, &stdout, nil); err == nil {
		t.Fatal("a cancelled command succeeded")
	}
}
