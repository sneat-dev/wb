package agents

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func contextJSON(host string) []byte {
	return []byte(`[{"Endpoints":{"docker":{"Host":"` + host + `"}},"Storage":{"TLSPath":"TLSDIR"}}]`)
}

func TestIsolatedDockerTransportResolvesTheEndpointOnce(t *testing.T) {
	home := t.TempDir()
	noHome := func() (string, error) { return "", errors.New("no home") }
	noEnv := func(string) (string, bool) { return "", false }
	calls := 0
	inspect := func(host string) containerDockerCommand {
		return func(_ context.Context, args []string) ([]byte, error) {
			calls++
			return contextJSON(host), nil
		}
	}

	// An explicit DOCKER_HOST is the authority and no context is resolved.
	environment, directory, err := isolatedDockerTransport(context.Background(),
		[]string{"PATH=/bin", "DOCKER_HOST=tcp://h:2376", "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/c", "DOCKER_CONTEXT=x", "DOCKER_CONFIG=/nonexistent"}, inspect("unix:///a"), noEnv, noHome)
	if err != nil || calls != 0 {
		t.Fatalf("explicit host = %v, %d context calls", err, calls)
	}
	defer removeDockerConfigDir(directory)
	joined := strings.Join(environment, "\n")
	for _, want := range []string{"PATH=/bin", "DOCKER_HOST=tcp://h:2376", "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/c", "DOCKER_CONFIG=" + directory} {
		if !strings.Contains(joined, want) {
			t.Fatalf("environment %q lacks %q", joined, want)
		}
	}
	if strings.Contains(joined, "DOCKER_CONTEXT") || strings.Contains(joined, "/nonexistent") {
		t.Fatalf("the user's client selection leaked: %q", joined)
	}
	if entries, _ := os.ReadDir(directory); len(entries) != 0 {
		t.Fatalf("no plugin exists, yet the private configuration holds %v", entries)
	}

	// A context endpoint, with TLS material only when the directory exists.
	tlsRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tlsRoot, "docker"), 0o700)
	withTLS := func(_ context.Context, _ []string) ([]byte, error) {
		return []byte(strings.ReplaceAll(string(contextJSON("tcp://h:2376")), "TLSDIR", tlsRoot)), nil
	}
	environment, directory2, err := isolatedDockerTransport(context.Background(), []string{"HOME=" + home}, withTLS, noEnv, func() (string, error) { return home, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer removeDockerConfigDir(directory2)
	joined = strings.Join(environment, "\n")
	if !strings.Contains(joined, "DOCKER_HOST=tcp://h:2376") || !strings.Contains(joined, "DOCKER_CERT_PATH="+filepath.Join(tlsRoot, "docker")) || !strings.Contains(joined, "DOCKER_TLS_VERIFY=1") {
		t.Fatalf("the context endpoint and TLS material were not pinned: %q", joined)
	}
	skip := func(_ context.Context, _ []string) ([]byte, error) {
		return []byte(strings.ReplaceAll(strings.Replace(string(contextJSON("tcp://h:2376")), `"Host"`, `"SkipTLSVerify":true,"Host"`, 1), "TLSDIR", tlsRoot)), nil
	}
	environment, directory3, _ := isolatedDockerTransport(context.Background(), nil, skip, noEnv, noHome)
	defer removeDockerConfigDir(directory3)
	if strings.Contains(strings.Join(environment, "\n"), "DOCKER_TLS_VERIFY") {
		t.Fatal("a context that skips TLS verification gained DOCKER_TLS_VERIFY")
	}

	// A plugin in the user's home is linked into the private directory.
	plugin := filepath.Join(home, ".docker", "cli-plugins", "docker-buildx")
	_ = os.MkdirAll(filepath.Dir(plugin), 0o755)
	_ = os.WriteFile(plugin, []byte("#!/bin/sh\n"), 0o755)
	_, directory4, err := isolatedDockerTransport(context.Background(), nil, inspect("unix:///a"), noEnv, func() (string, error) { return home, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer removeDockerConfigDir(directory4)
	if target, _ := os.Readlink(filepath.Join(directory4, "cli-plugins", "docker-buildx")); target != plugin {
		t.Fatalf("plugin link = %q, want %q", target, plugin)
	}
	if resolveBuildxPlugin(nil, noEnv, noHome) != "" && !strings.HasPrefix(resolveBuildxPlugin(nil, noEnv, noHome), "/usr") {
		t.Fatal("an unexpected plugin location")
	}
}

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
		if _, directory, err := isolatedDockerTransport(context.Background(), nil, inspect, noEnv, noHome); err == nil {
			removeDockerConfigDir(directory)
			t.Fatalf("%s was accepted", name)
		}
	}
	// The private directory and plugin link steps fail closed.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", filepath.Join(tmp, "absent"))
	if _, _, err := isolatedDockerTransport(context.Background(), []string{"DOCKER_HOST=unix:///a"}, nil, noEnv, noHome); err == nil {
		t.Fatal("an unusable temporary directory was accepted")
	}
	t.Setenv("TMPDIR", tmp)
	pluginDir := filepath.Join(tmp, "plugins", "cli-plugins")
	_ = os.MkdirAll(pluginDir, 0o755)
	_ = os.WriteFile(filepath.Join(pluginDir, "docker-buildx"), []byte("x"), 0o755)
	// A plugin whose link cannot be created: the private directory is made
	// read-only by pre-creating nothing, so emulate with a file at cli-plugins
	// by using a plugin directory that is the private directory itself.
	user := []string{"DOCKER_HOST=unix:///a", "DOCKER_CONFIG=" + filepath.Join(tmp, "plugins")}
	environment, directory, err := isolatedDockerTransport(context.Background(), user, nil, noEnv, noHome)
	if err != nil {
		t.Fatal(err)
	}
	defer removeDockerConfigDir(directory)
	if strings.Contains(strings.Join(environment, "\n"), filepath.Join(tmp, "plugins")) {
		t.Fatal("the user's DOCKER_CONFIG leaked into the isolated environment")
	}
}

func TestRemoveDockerConfigDirOnlyRemovesItsOwnDirectories(t *testing.T) {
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

	output, err := bytesStream(context.Background(), func(_ context.Context, _ []string, _ io.Reader, out io.Writer, _ io.Writer) error {
		_, _ = out.Write([]byte("hello"))
		return nil
	}, []string{"x"}, 10)
	if err != nil || string(output) != "hello" {
		t.Fatalf("bytesStream = %q, %v", output, err)
	}
	if _, err := bytesStream(context.Background(), func(_ context.Context, _ []string, _ io.Reader, out io.Writer, _ io.Writer) error {
		_, _ = out.Write([]byte("0123456789abc"))
		return nil
	}, []string{"x"}, 4); err == nil || !strings.Contains(err.Error(), "bound") {
		t.Fatalf("an oversized stream = %v", err)
	}
	if _, err := bytesStream(context.Background(), func(context.Context, []string, io.Reader, io.Writer, io.Writer) error {
		return errors.New("boom")
	}, []string{"x"}, 4); err == nil {
		t.Fatal("a failing stream was accepted")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := streamBoundedDockerCommand(ctx, "/bin/sh", nil, []string{"-c", "sleep 5"}, nil, &stdout, nil); err == nil {
		t.Fatal("a cancelled command succeeded")
	}
}
