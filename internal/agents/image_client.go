package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sneat-dev/wb/internal/process"
)

// This file owns the isolated Docker client (agent-container-image
// REQ: isolated-docker-client). The user's Docker client configuration can add
// proxies and registry credentials to builds and containers, so every Docker
// child WB starts for the agent image runs with a fresh private DOCKER_CONFIG
// whose only content is a link to the docker-buildx plugin, and with the engine
// endpoint resolved once from the user's own context.

const (
	// dockerConfigDirPrefix names the private client configuration directory.
	dockerConfigDirPrefix = "wb-docker-config-"
	// maxContainerStreamDiagnosticBytes bounds the stderr kept from a streamed
	// Docker command.
	maxContainerStreamDiagnosticBytes = 8 << 10
)

// dockerPluginDirectories are the system locations of Docker CLI plugins.
var dockerPluginDirectories = []string{
	"/usr/local/lib/docker/cli-plugins",
	"/usr/local/libexec/docker/cli-plugins",
	"/usr/lib/docker/cli-plugins",
	"/usr/libexec/docker/cli-plugins",
}

// dockerContextInspect is the bounded subset of `docker context inspect`.
type dockerContextInspect struct {
	Endpoints struct {
		Docker struct {
			Host          string `json:"Host"`
			SkipTLSVerify bool   `json:"SkipTLSVerify"`
		} `json:"docker"`
	} `json:"Endpoints"`
	Storage struct {
		TLSPath string `json:"TLSPath"`
	} `json:"Storage"`
}

// isolatedDockerTransport turns the user's captured Docker client environment
// into the isolated one. inspect runs `docker context inspect` with the user's
// own environment. It returns the isolated environment and the private
// configuration directory the caller must remove.
func isolatedDockerTransport(ctx context.Context, user []string, inspect containerDockerCommand, lookup func(string) (string, bool), home func() (string, error)) ([]string, string, error) {
	endpoint, err := resolveDockerEndpoint(ctx, user, inspect)
	if err != nil {
		return nil, "", err
	}
	dir, err := os.MkdirTemp("", dockerConfigDirPrefix)
	if err != nil {
		return nil, "", fmt.Errorf("create the private Docker client configuration: %w", err)
	}
	// A link that cannot be made only leaves buildx unavailable, which build
	// reports as engine.buildkit-missing; nothing runs without it.
	if plugin := resolveBuildxPlugin(user, lookup, home); plugin != "" {
		linkBuildxPlugin(dir, plugin)
	}
	environment := make([]string, 0, len(user)+4)
	for _, entry := range user {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "DOCKER_CONFIG", "DOCKER_CONTEXT", "DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH":
			continue
		}
		environment = append(environment, entry)
	}
	environment = append(environment, "DOCKER_CONFIG="+dir)
	environment = append(environment, endpoint...)
	return environment, dir, nil
}

// linkBuildxPlugin makes the private configuration's only content: a link to
// the docker-buildx plugin.
func linkBuildxPlugin(dir, plugin string) {
	pluginDir := filepath.Join(dir, "cli-plugins")
	if err := os.Mkdir(pluginDir, 0o700); err == nil {
		_ = os.Symlink(plugin, filepath.Join(pluginDir, "docker-buildx"))
	}
}

// resolveDockerEndpoint reads the engine endpoint (and TLS material) exactly
// once. An explicit DOCKER_HOST is already the authority.
func resolveDockerEndpoint(ctx context.Context, user []string, inspect containerDockerCommand) ([]string, error) {
	if environmentHas(user, "DOCKER_HOST") {
		var kept []string
		for _, entry := range user {
			name, _, _ := strings.Cut(entry, "=")
			switch name {
			case "DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH":
				kept = append(kept, entry)
			}
		}
		return kept, nil
	}
	raw, err := inspect(ctx, []string{"context", "inspect"})
	if err != nil {
		return nil, fmt.Errorf("resolve the current Docker context: %w; refusing to touch the container slot without a pinned daemon", err)
	}
	var documents []dockerContextInspect
	if err := json.Unmarshal(raw, &documents); err != nil || len(documents) != 1 {
		return nil, errors.New("docker context inspect did not report exactly one context; refusing to touch the container slot without a pinned daemon")
	}
	document := documents[0]
	host := strings.TrimSpace(document.Endpoints.Docker.Host)
	if !strings.HasPrefix(host, "unix://") && !strings.HasPrefix(host, "tcp://") {
		return nil, errors.New("the selected Docker context does not use a unix:// or tcp:// endpoint; an isolated client cannot use it")
	}
	endpoint := []string{"DOCKER_HOST=" + host}
	if tlsPath := strings.TrimSpace(document.Storage.TLSPath); tlsPath != "" {
		certs := filepath.Join(tlsPath, "docker")
		if info, statErr := os.Stat(certs); statErr == nil && info.IsDir() {
			endpoint = append(endpoint, "DOCKER_CERT_PATH="+certs)
			if !document.Endpoints.Docker.SkipTLSVerify {
				endpoint = append(endpoint, "DOCKER_TLS_VERIFY=1")
			}
		}
	}
	return endpoint, nil
}

// resolveBuildxPlugin finds the docker-buildx binary in the user's and the
// system plugin directories. An empty result means BuildKit is unavailable.
func resolveBuildxPlugin(user []string, lookup func(string) (string, bool), home func() (string, error)) string {
	var directories []string
	for _, entry := range user {
		if value, ok := strings.CutPrefix(entry, "DOCKER_CONFIG="); ok && value != "" {
			directories = append(directories, filepath.Join(value, "cli-plugins"))
		}
	}
	if dir, err := home(); err == nil && dir != "" {
		directories = append(directories, filepath.Join(dir, ".docker", "cli-plugins"))
	}
	directories = append(directories, dockerPluginDirectories...)
	for _, directory := range directories {
		candidate := filepath.Join(directory, "docker-buildx")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}

// streamBoundedDockerCommand runs one Docker command whose stdout can be large
// (docker image save) or whose stderr is parsed (build progress). Unlike
// runBoundedDockerCommand it has no fixed timeout: the context bounds it.
func streamBoundedDockerCommand(ctx context.Context, dockerPath string, environment []string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	command := process.CommandContext(ctx, dockerPath, args...)
	command.Env = make([]string, len(environment))
	copy(command.Env, environment)
	command.Stdin = stdin
	command.Stdout = stdout
	diagnostic := &headBuffer{limit: maxContainerStreamDiagnosticBytes}
	if stderr == nil {
		command.Stderr = diagnostic
	} else {
		command.Stderr = io.MultiWriter(stderr, diagnostic)
	}
	if err := command.Run(); err != nil {
		return &containerDockerError{Args: append([]string(nil), args...), Stderr: strings.TrimSpace(diagnostic.buffer.String()), Err: err}
	}
	return nil
}

// removeDockerConfigDir removes the private client configuration.
func removeDockerConfigDir(dir string) {
	if dir != "" && strings.HasPrefix(filepath.Base(dir), dockerConfigDirPrefix) {
		_ = os.RemoveAll(dir)
	}
}

// containerStreamFunc runs a streamed Docker command.
type containerStreamFunc func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error

// bytesStream collects the stdout of a streamed command up to limit bytes.
func bytesStream(ctx context.Context, stream containerStreamFunc, args []string, limit int) ([]byte, error) {
	output := &boundedContainerOutput{limit: limit}
	err := stream(ctx, args, nil, output, nil)
	if output.exceeded {
		return nil, fmt.Errorf("docker %s output is above the %d-byte bound", args[0], limit)
	}
	if err != nil {
		return nil, err
	}
	return bytes.Clone(output.buffer.Bytes()), nil
}

// headBuffer keeps the first limit bytes written and silently drops the rest,
// so a long progress stream can never fail the command that produced it.
type headBuffer struct {
	limit  int
	buffer bytes.Buffer
}

func (head *headBuffer) Write(data []byte) (int, error) {
	if room := head.limit - head.buffer.Len(); room > 0 {
		head.buffer.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}
