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
// child WB starts for the agent image runs with a fresh private directory:
//
//   - config/ is DOCKER_CONFIG; its only content is a link to docker-buildx;
//   - home/ is HOME, empty, so nothing in the user's home is read;
//   - bin/ is the whole PATH and holds only a link to the docker binary.
//
// With no docker-credential-* program on PATH and no credsStore or credHelpers
// in the configuration, the client cannot find or run a credential helper, so
// the base image is always pulled anonymously. The engine endpoint is the one
// the user's own Docker client selects, asked of that client once.

const (
	// dockerConfigDirPrefix names the private client directory.
	dockerConfigDirPrefix = "wb-docker-config-"
	// maxContainerStreamDiagnosticBytes bounds the stderr kept from a streamed
	// Docker command.
	maxContainerStreamDiagnosticBytes = 8 << 10
	// dockerDefaultContextName is the context the Docker client builds from
	// the environment (DOCKER_HOST, DOCKER_TLS_VERIFY, DOCKER_CERT_PATH).
	dockerDefaultContextName = "default"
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
	Name      string `json:"Name"`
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
// directory the caller must remove.
func isolatedDockerTransport(ctx context.Context, dockerPath string, user []string, inspect containerDockerCommand, lookup func(string) (string, bool), home func() (string, error)) ([]string, string, error) {
	endpoint, err := resolveDockerEndpoint(ctx, user, inspect, home)
	if err != nil {
		return nil, "", err
	}
	dir, err := os.MkdirTemp("", dockerConfigDirPrefix)
	if err != nil {
		return nil, "", fmt.Errorf("create the private Docker client configuration: %w", err)
	}
	configDir, homeDir, binDir := filepath.Join(dir, "config"), filepath.Join(dir, "home"), filepath.Join(dir, "bin")
	// The directory was just created private, so only the link can fail
	// (an empty docker path); errors.Join keeps the creation in one step.
	err = errors.Join(os.Mkdir(configDir, 0o700), os.Mkdir(homeDir, 0o700), os.Mkdir(binDir, 0o700))
	if err == nil && dockerPath == "" {
		err = errors.New("no docker client to run")
	}
	if err == nil {
		err = os.Symlink(dockerPath, filepath.Join(binDir, "docker"))
	}
	if err != nil {
		removeDockerConfigDir(dir)
		return nil, "", fmt.Errorf("create the private Docker client configuration: %w", err)
	}
	// A link that cannot be made only leaves buildx unavailable, which build
	// reports as engine.buildkit-missing; nothing runs without it.
	if plugin := resolveBuildxPlugin(user, lookup, home); plugin != "" {
		linkBuildxPlugin(configDir, plugin)
	}
	environment := make([]string, 0, len(user)+6)
	for _, entry := range user {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "HOME", "PATH", "DOCKER_CONFIG", "DOCKER_CONTEXT", "DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH":
			continue
		}
		environment = append(environment, entry)
	}
	environment = append(environment, "DOCKER_CONFIG="+configDir, "HOME="+homeDir, "PATH="+binDir)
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

// resolveDockerEndpoint asks the user's own Docker client which engine it
// would use: `docker context inspect` with the user's environment applies
// Docker's own precedence of DOCKER_HOST, DOCKER_CONTEXT and the configured
// current context, so WB never reimplements it. The answer is read once.
func resolveDockerEndpoint(ctx context.Context, user []string, inspect containerDockerCommand, home func() (string, error)) ([]string, error) {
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
	if document.Name == dockerDefaultContextName {
		return append(endpoint, defaultContextTLS(user, home)...), nil
	}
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

// defaultContextTLS carries the TLS settings of the default context, which the
// Docker client reads from the environment rather than from a context store.
// A verified TLS endpoint without DOCKER_CERT_PATH uses the client's own
// configuration directory for its certificates; that directory is pinned here,
// because the isolated client runs with a different DOCKER_CONFIG and HOME.
func defaultContextTLS(user []string, home func() (string, error)) []string {
	var tls []string
	verify, certs := environmentValue(user, "DOCKER_TLS_VERIFY"), environmentValue(user, "DOCKER_CERT_PATH")
	if verify != "" {
		tls = append(tls, "DOCKER_TLS_VERIFY="+verify)
	}
	if certs == "" && verify != "" {
		certs = environmentValue(user, "DOCKER_CONFIG")
		if dir, err := home(); certs == "" && err == nil && dir != "" {
			certs = filepath.Join(dir, ".docker")
		}
	}
	if certs != "" {
		tls = append(tls, "DOCKER_CERT_PATH="+certs)
	}
	return tls
}

// environmentValue returns one variable's value from a captured environment.
func environmentValue(environment []string, name string) string {
	for _, entry := range environment {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	return ""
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
