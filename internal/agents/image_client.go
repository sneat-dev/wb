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
//   - config/ is DOCKER_CONFIG. It holds a link to docker-buildx and, for a
//     named context, copies of exactly that context's meta.json and docker
//     ca.pem, cert.pem and key.pem; for the default context with TLS on and no
//     DOCKER_CERT_PATH, copies of the user's default certificates;
//   - home/ is HOME, empty, so nothing in the user's home is read;
//   - bin/ is the whole PATH and holds only a link to the docker binary.
//
// With no docker-credential-* program on PATH and no credsStore or credHelpers
// in the configuration, the client cannot find or run a credential helper, so
// the base image is always pulled anonymously. The engine is the one the
// user's own Docker client selects, asked of that client once. WB never
// rebuilds Docker's TLS settings: a named context is selected by name from
// the copied store, and the default context keeps DOCKER_HOST and the user's
// DOCKER_TLS, DOCKER_TLS_VERIFY and DOCKER_CERT_PATH unchanged, so the Docker
// CLI itself applies TLS, SkipTLSVerify and the certificates.

const (
	// dockerConfigDirPrefix names the private client directory.
	dockerConfigDirPrefix = "wb-docker-config-"
	// maxContainerStreamDiagnosticBytes bounds the stderr kept from a streamed
	// Docker command.
	maxContainerStreamDiagnosticBytes = 8 << 10
	// dockerDefaultContextName is the context the Docker client builds from
	// the environment (DOCKER_HOST, DOCKER_TLS_VERIFY, DOCKER_CERT_PATH).
	dockerDefaultContextName = "default"
	// maxDockerContextFileBytes bounds one copied context store file.
	maxDockerContextFileBytes = 1 << 20
	// dockerContextMetaFile is the endpoint metadata file of a stored context.
	dockerContextMetaFile = "meta.json"
	// maxReportedContextFiles bounds the names a notice lists.
	maxReportedContextFiles = 20
)

// dockerTLSEnvironmentNames are the user's TLS settings for the default
// context. They pass through unchanged for it and are dropped for a named
// context, whose TLS settings live in its own store entry.
var dockerTLSEnvironmentNames = map[string]bool{"DOCKER_TLS": true, "DOCKER_TLS_VERIFY": true, "DOCKER_CERT_PATH": true}

// dockerDefaultTLSFiles are the files the Docker client reads from its
// configuration directory for a TLS default context without DOCKER_CERT_PATH.
var dockerDefaultTLSFiles = []string{"ca.pem", "cert.pem", "key.pem"}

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
			Host string `json:"Host"`
		} `json:"docker"`
	} `json:"Endpoints"`
	Storage struct {
		MetadataPath string `json:"MetadataPath"`
		TLSPath      string `json:"TLSPath"`
	} `json:"Storage"`
}

// isolatedDockerTransport turns the user's captured Docker client environment
// into the isolated one. inspect runs `docker context inspect` with the user's
// own environment. It returns the isolated environment and the private
// directory the caller must remove.
func isolatedDockerTransport(ctx context.Context, dockerPath string, user []string, inspect containerDockerCommand, lookup func(string) (string, bool), home func() (string, error)) ([]string, string, error) {
	return isolatedDockerTransportNoticing(ctx, dockerPath, user, inspect, lookup, home, os.Stderr)
}

// isolatedDockerTransportNoticing is isolatedDockerTransport with the writer
// that receives the one-line notice naming context store files left behind.
func isolatedDockerTransportNoticing(ctx context.Context, dockerPath string, user []string, inspect containerDockerCommand, lookup func(string) (string, bool), home func() (string, error), notices io.Writer) ([]string, string, error) {
	selected, err := resolveDockerContext(ctx, inspect)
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
	named := selected.Name != dockerDefaultContextName
	var endpoint string
	if named {
		var ignored []string
		ignored, err = copyDockerContext(configDir, selected)
		endpoint = "DOCKER_CONTEXT=" + selected.Name
		if len(ignored) > 0 {
			_, _ = fmt.Fprintf(notices, "wb: the Docker context store holds files that are not endpoint metadata or TLS certificates; they were not copied: %s\n", strings.Join(ignored, ", "))
		}
	} else {
		endpoint, err = "DOCKER_HOST="+strings.TrimSpace(selected.Endpoints.Docker.Host), copyDefaultTLSFiles(configDir, user, home)
	}
	if err != nil {
		removeDockerConfigDir(dir)
		return nil, "", fmt.Errorf("copy the selected Docker context into the private client configuration: %w", err)
	}
	// A link that cannot be made only leaves buildx unavailable, which build
	// reports as engine.buildkit-missing; nothing runs without it.
	if plugin := resolveBuildxPlugin(user, lookup, home); plugin != "" {
		linkBuildxPlugin(configDir, plugin)
	}
	environment := make([]string, 0, len(user)+4)
	for _, entry := range user {
		name, _, _ := strings.Cut(entry, "=")
		switch {
		case name == "HOME" || name == "PATH" || name == "DOCKER_CONFIG" || name == "DOCKER_CONTEXT" || name == "DOCKER_HOST":
			continue
		case named && dockerTLSEnvironmentNames[name]:
			continue
		}
		environment = append(environment, entry)
	}
	environment = append(environment, "DOCKER_CONFIG="+configDir, "HOME="+homeDir, "PATH="+binDir, endpoint)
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

// resolveDockerContext asks the user's own Docker client which context it
// would use: `docker context inspect` with the user's environment applies
// Docker's own precedence of DOCKER_HOST, DOCKER_CONTEXT and the configured
// current context, so WB never reimplements it. The answer is read once.
func resolveDockerContext(ctx context.Context, inspect containerDockerCommand) (dockerContextInspect, error) {
	raw, err := inspect(ctx, []string{"context", "inspect"})
	if err != nil {
		return dockerContextInspect{}, fmt.Errorf("resolve the current Docker context: %w; refusing to touch the container slot without a pinned daemon", err)
	}
	var documents []dockerContextInspect
	if err := json.Unmarshal(raw, &documents); err != nil || len(documents) != 1 {
		return dockerContextInspect{}, errors.New("docker context inspect did not report exactly one context; refusing to touch the container slot without a pinned daemon")
	}
	document := documents[0]
	host := strings.TrimSpace(document.Endpoints.Docker.Host)
	if !strings.HasPrefix(host, "unix://") && !strings.HasPrefix(host, "tcp://") {
		return dockerContextInspect{}, errors.New("the selected Docker context does not use a unix:// or tcp:// endpoint; an isolated client cannot use it")
	}
	return document, nil
}

// copyDockerContext copies one named context's endpoint metadata and TLS
// certificates into the private configuration, under the directory names
// Docker derives from the context name, so the client selects it by name with
// its own TLS handling. Only the exact files Docker reads are copied
// (meta.json, and ca.pem, cert.pem and key.pem of the docker endpoint); every
// other file is left behind and returned by its store-relative name. The copy
// pins the context for the client's lifetime; the user's store is only read.
func copyDockerContext(configDir string, selected dockerContextInspect) ([]string, error) {
	digest := sha256Hex(selected.Name)
	metadata := strings.TrimSpace(selected.Storage.MetadataPath)
	// The entry itself is read by the digest of the name, below the store
	// root the client reported.
	if filepath.Base(filepath.Dir(metadata)) != "meta" || !filepath.IsAbs(metadata) {
		return nil, errors.New("the selected context reports no stored metadata")
	}
	// The store root is the contexts directory; below it no path component
	// may be a link, so nothing outside the selected entry is ever read.
	storeRoot := filepath.Dir(filepath.Dir(metadata))
	source, _, err := contextStoreFile(storeRoot, "meta", digest, dockerContextMetaFile)
	if err != nil {
		return nil, err
	}
	target := filepath.Join(configDir, "contexts", "meta", digest)
	// A directory that cannot be made also fails the copy into it.
	if err := errors.Join(os.MkdirAll(target, 0o700), copyPrivateFile(source, filepath.Join(target, dockerContextMetaFile))); err != nil {
		return nil, err
	}
	ignored := otherContextFiles(filepath.Join(storeRoot, "meta", digest), "meta", map[string]bool{dockerContextMetaFile: true})
	tls := strings.TrimSpace(selected.Storage.TLSPath)
	if filepath.Base(tls) != digest || filepath.Dir(tls) != filepath.Join(storeRoot, "tls") {
		return ignored, nil
	}
	wanted := map[string]bool{}
	for _, name := range dockerDefaultTLSFiles {
		source, missing, err := contextStoreFile(storeRoot, "tls", digest, "docker", name)
		if missing {
			continue
		}
		if err != nil {
			return nil, err
		}
		wanted[filepath.Join("docker", name)] = true
		target := filepath.Join(configDir, "contexts", "tls", digest, "docker")
		if err := errors.Join(os.MkdirAll(target, 0o700), copyPrivateFile(source, filepath.Join(target, name))); err != nil {
			return nil, err
		}
	}
	return append(ignored, otherContextFiles(tls, "tls", wanted)...), nil
}

// contextStoreFile resolves one file of the context store below storeRoot by
// checking every component with Lstat: each directory must be a directory
// and not a link, and the file itself a regular file and not a link. A
// component that does not exist reports missing.
func contextStoreFile(storeRoot string, parts ...string) (string, bool, error) {
	path := storeRoot
	for index, part := range parts {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			return "", errors.Is(err, os.ErrNotExist), err
		}
		relative := filepath.ToSlash(filepath.Join(parts[:index+1]...))
		final := index == len(parts)-1
		switch {
		case final && !info.Mode().IsRegular():
			return "", false, fmt.Errorf("context store entry %s is not a regular file", relative)
		case !final && !info.IsDir():
			return "", false, fmt.Errorf("context store entry %s is a link or not a directory", relative)
		}
	}
	return path, false, nil
}

// otherContextFiles names, relative to the store, every file under root that
// is not in wanted, up to a bound; reading names never follows a link.
func otherContextFiles(root, label string, wanted map[string]bool) []string {
	var others []string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		relative, _ := filepath.Rel(root, path)
		if !wanted[relative] && len(others) < maxReportedContextFiles {
			others = append(others, filepath.ToSlash(filepath.Join(label, relative)))
		}
		return nil
	})
	return others
}

// copyLinkedFile copies one bounded file to a new mode 0600 file, following a
// link; the target must be a regular file.
func copyLinkedFile(source, destination string) error {
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", filepath.Base(source))
	}
	return copyPrivateFile(source, destination)
}

// copyDefaultTLSFiles copies the default context's certificates only when the
// user's client would read them from its configuration directory: TLS is in
// effect (DOCKER_TLS or DOCKER_TLS_VERIFY is set) and DOCKER_CERT_PATH is
// unset. When DOCKER_CERT_PATH is set it passes through unchanged and Docker
// reads the certificates there itself. A missing file is skipped (Docker
// reports it); with TLS off nothing is read, so no certificate file, present,
// missing or a dangling link, can block the client.
func copyDefaultTLSFiles(configDir string, user []string, home func() (string, error)) error {
	if environmentValue(user, "DOCKER_TLS") == "" && environmentValue(user, "DOCKER_TLS_VERIFY") == "" {
		return nil
	}
	if environmentValue(user, "DOCKER_CERT_PATH") != "" {
		return nil
	}
	userConfigDir := userDockerConfigDir(user, home)
	if userConfigDir == "" {
		return nil
	}
	for _, name := range dockerDefaultTLSFiles {
		source := filepath.Join(userConfigDir, name)
		if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := copyLinkedFile(source, filepath.Join(configDir, name)); err != nil {
			return err
		}
	}
	return nil
}

// copyPrivateFile copies one bounded regular file to a new mode 0600 file.
func copyPrivateFile(source, destination string) error {
	raw, err := os.ReadFile(source)
	if err != nil || len(raw) > maxDockerContextFileBytes {
		return fmt.Errorf("%s cannot be read within its size bound", filepath.Base(source))
	}
	return os.WriteFile(destination, raw, 0o600)
}

// userDockerConfigDir is the user's Docker configuration directory: their
// DOCKER_CONFIG, else ~/.docker. Empty when neither can be known.
func userDockerConfigDir(user []string, home func() (string, error)) string {
	if value := environmentValue(user, "DOCKER_CONFIG"); value != "" {
		return value
	}
	if dir, err := home(); err == nil && dir != "" {
		return filepath.Join(dir, ".docker")
	}
	return ""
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
	return resolveBuildxPluginIn(user, home, dockerPluginDirectories)
}

// resolveBuildxPluginIn is resolveBuildxPlugin with the system plugin
// directories as a parameter, so a test proves the no-plugin answer on a host
// that has a system buildx (GitHub's Ubuntu runners do).
func resolveBuildxPluginIn(user []string, home func() (string, error), system []string) string {
	var directories []string
	for _, entry := range user {
		if value, ok := strings.CutPrefix(entry, "DOCKER_CONFIG="); ok && value != "" {
			directories = append(directories, filepath.Join(value, "cli-plugins"))
		}
	}
	if dir, err := home(); err == nil && dir != "" {
		directories = append(directories, filepath.Join(dir, ".docker", "cli-plugins"))
	}
	directories = append(directories, system...)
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
