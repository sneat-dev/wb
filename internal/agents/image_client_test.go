package agents

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func contextJSON(host string) []byte {
	return []byte(`[{"Name":"remote","Endpoints":{"docker":{"Host":"` + host + `"}},"Storage":{"TLSPath":"TLSDIR"}}]`)
}

// testContextStore writes one named context's store entry the way the Docker
// client lays it out (contexts/meta/<sha256(name)>/meta.json and
// contexts/tls/<sha256(name)>/docker/*.pem) and returns the inspect document
// the user's client would print for it.
func testContextStore(t *testing.T, root, name, host string, skipTLSVerify bool) []byte {
	t.Helper()
	digest := sha256Hex(name)
	meta, tls := filepath.Join(root, "contexts", "meta", digest), filepath.Join(root, "contexts", "tls", digest)
	if err := os.MkdirAll(meta, 0o700); err != nil {
		t.Fatal(err)
	}
	document := fmt.Sprintf(`{"Name":%q,"Metadata":{},"Endpoints":{"docker":{"Host":%q,"SkipTLSVerify":%t}}}`, name, host, skipTLSVerify)
	if err := os.WriteFile(filepath.Join(meta, "meta.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tls, "docker"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"ca.pem", "cert.pem", "key.pem"} {
		if err := os.WriteFile(filepath.Join(tls, "docker", file), []byte("test "+file), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []byte(fmt.Sprintf(`[{"Name":%q,"Endpoints":{"docker":{"Host":%q,"SkipTLSVerify":%t}},"Storage":{"MetadataPath":%q,"TLSPath":%q}}]`, name, host, skipTLSVerify, meta, tls))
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
	// The user's plugin locations are empty here, but the host may have a
	// system buildx (GitHub's Ubuntu runners do): then the private
	// configuration holds only the link to it, otherwise nothing.
	entries, _ = os.ReadDir(filepath.Join(directory, "config"))
	if system := resolveBuildxPlugin(nil, noEnv, noHome); system == "" {
		if len(entries) != 0 {
			t.Fatalf("no plugin exists, yet the private configuration holds %v", entries)
		}
	} else {
		plugins, _ := os.ReadDir(filepath.Join(directory, "config", "cli-plugins"))
		target, _ := os.Readlink(filepath.Join(directory, "config", "cli-plugins", "docker-buildx"))
		if len(entries) != 1 || entries[0].Name() != "cli-plugins" || len(plugins) != 1 || target != system {
			t.Fatalf("with only the system buildx %s, the private configuration holds %v (plugins %v, link %q)", system, entries, plugins, target)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(directory, "home")); len(entries) != 0 {
		t.Fatalf("the private HOME holds %v", entries)
	}

	// The default context's TLS settings pass through unchanged, and WB
	// invents none: the Docker CLI applies DOCKER_TLS, DOCKER_TLS_VERIFY and
	// DOCKER_CERT_PATH itself. Its default certificate files, which the client
	// reads from its configuration directory when DOCKER_CERT_PATH is unset,
	// are copied into the private configuration.
	userConfig := t.TempDir()
	for _, file := range []string{"ca.pem", "cert.pem", "key.pem"} {
		_ = os.WriteFile(filepath.Join(userConfig, file), []byte("default "+file), 0o600)
	}
	_ = os.WriteFile(filepath.Join(userConfig, "config.json"), []byte(`{"credsStore":"desktop"}`), 0o600)
	environment, directory2, err := isolatedDockerTransport(context.Background(), "/d", []string{"DOCKER_TLS=1", "DOCKER_CONFIG=" + userConfig}, answer(defaultContextJSON("tcp://h:2376")), noEnv, noHome)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory2) })
	if joined := strings.Join(environment, "\n"); !strings.Contains(joined, "DOCKER_TLS=1") || strings.Contains(joined, "DOCKER_CERT_PATH") || strings.Contains(joined, "DOCKER_TLS_VERIFY") {
		t.Fatalf("the default context's TLS settings were changed: %q", joined)
	}
	for _, file := range []string{"ca.pem", "cert.pem", "key.pem"} {
		raw, readErr := os.ReadFile(filepath.Join(directory2, "config", file))
		info, _ := os.Stat(filepath.Join(directory2, "config", file))
		if readErr != nil || string(raw) != "default "+file || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s was not copied private: %q, %v", file, raw, readErr)
		}
	}
	if _, err := os.Stat(filepath.Join(directory2, "config", "config.json")); !os.IsNotExist(err) {
		t.Fatal("the user's config.json reached the private configuration")
	}
	tlsOn := []string{"DOCKER_TLS_VERIFY=1", "DOCKER_CONFIG=" + userConfig}
	transportWith := func(user []string) ([]string, string, error) {
		return isolatedDockerTransport(context.Background(), "/d", user, answer(defaultContextJSON("tcp://h:2376")), noEnv, noHome)
	}
	// A linked certificate is followed while TLS is in effect, and a missing
	// one is left for Docker to report.
	_ = os.Remove(filepath.Join(userConfig, "key.pem"))
	linked := filepath.Join(t.TempDir(), "real-ca.pem")
	_ = os.WriteFile(linked, []byte("linked ca.pem"), 0o600)
	_ = os.Remove(filepath.Join(userConfig, "ca.pem"))
	_ = os.Symlink(linked, filepath.Join(userConfig, "ca.pem"))
	_, directoryLinked, err := transportWith(tlsOn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directoryLinked) })
	if raw, _ := os.ReadFile(filepath.Join(directoryLinked, "config", "ca.pem")); string(raw) != "linked ca.pem" {
		t.Fatalf("the linked certificate was not followed: %q", raw)
	}
	if _, err := os.Stat(filepath.Join(directoryLinked, "config", "key.pem")); !os.IsNotExist(err) {
		t.Fatal("a missing certificate appeared in the private configuration")
	}
	// While TLS is in effect, a certificate above its bound or a link to
	// something other than a file refuses the client.
	_ = os.WriteFile(filepath.Join(userConfig, "cert.pem"), make([]byte, maxDockerContextFileBytes+1), 0o600)
	if _, directory, err := transportWith(tlsOn); err == nil {
		removeDockerConfigDir(directory)
		t.Fatal("a default certificate file above its bound was copied")
	}
	_ = os.WriteFile(filepath.Join(userConfig, "cert.pem"), []byte("default cert.pem"), 0o600)
	_ = os.Remove(filepath.Join(userConfig, "ca.pem"))
	_ = os.Symlink("/dev/null", filepath.Join(userConfig, "ca.pem"))
	if _, directory, err := transportWith(tlsOn); err == nil {
		removeDockerConfigDir(directory)
		t.Fatal("a certificate linked to a device was copied")
	}
	// With TLS off, or with DOCKER_CERT_PATH naming the certificates, the
	// default directory is not read: a dangling link there blocks nothing and
	// nothing is copied.
	_ = os.Remove(filepath.Join(userConfig, "ca.pem"))
	_ = os.Symlink(filepath.Join(userConfig, "absent.pem"), filepath.Join(userConfig, "ca.pem"))
	for name, user := range map[string][]string{
		"TLS off":                 {"DOCKER_CONFIG=" + userConfig},
		"DOCKER_CERT_PATH is set": {"DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=/user/certs", "DOCKER_CONFIG=" + userConfig},
	} {
		environment, directory, err := transportWith(user)
		if err != nil {
			t.Fatalf("%s: an unused certificate blocked the client: %v", name, err)
		}
		entries, _ := os.ReadDir(filepath.Join(directory, "config"))
		removeDockerConfigDir(directory)
		// A system buildx (GitHub's Ubuntu runners have one) adds only the
		// cli-plugins link; anything else would be a copied certificate.
		entries = slices.DeleteFunc(entries, func(entry os.DirEntry) bool { return entry.Name() == "cli-plugins" })
		if len(entries) != 0 {
			t.Fatalf("%s: certificates were copied: %v", name, entries)
		}
		if name == "DOCKER_CERT_PATH is set" && !strings.Contains(strings.Join(environment, "\n"), "DOCKER_CERT_PATH=/user/certs") {
			t.Fatalf("DOCKER_CERT_PATH did not pass through: %q", environment)
		}
	}
	if _, directory, err := isolatedDockerTransport(context.Background(), "/d", []string{"DOCKER_TLS=1"}, answer(defaultContextJSON("tcp://h:2376")), noEnv, noHome); err != nil {
		t.Fatalf("TLS with no known configuration directory: %v", err)
	} else {
		removeDockerConfigDir(directory)
	}
	if dir := userDockerConfigDir(nil, func() (string, error) { return "/home/v", nil }); dir != filepath.Join("/home/v", ".docker") {
		t.Fatalf("the default user configuration directory = %q", dir)
	}
	environment, directory3, _ := isolatedDockerTransport(context.Background(), "/d", nil, answer(defaultContextJSON("unix:///var/run/docker.sock")), noEnv, noHome)
	t.Cleanup(func() { removeDockerConfigDir(directory3) })
	if joined := strings.Join(environment, "\n"); strings.Contains(joined, "TLS") || strings.Contains(joined, "CERT") {
		t.Fatalf("a plain default context gained TLS settings: %q", joined)
	}
}

// A named context is selected by name from a private copy of its store entry,
// so the Docker CLI applies its TLS settings, SkipTLSVerify included. The
// user's TLS variables, which belong to the default context, are dropped, the
// copy outlives a change to the user's store, and what cannot be copied
// exactly is refused.
func TestIsolatedDockerTransportSelectsANamedContextFromAPrivateCopyOfItsStore(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	noHome := func() (string, error) { return "", errors.New("no home") }
	noEnv := func(string) (string, bool) { return "", false }
	store := t.TempDir()
	document := testContextStore(t, store, "remote", "tcp://h:2376", true)
	answer := func(raw []byte) containerDockerCommand {
		return func(context.Context, []string) ([]byte, error) { return raw, nil }
	}
	user := []string{"HOME=" + home, "DOCKER_TLS_VERIFY=1", "DOCKER_TLS=1", "DOCKER_CERT_PATH=/user/certs", "DOCKER_CONTEXT=remote"}
	environment, directory, err := isolatedDockerTransport(context.Background(), "/d", user, answer(document), noEnv, func() (string, error) { return home, nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory) })
	joined := strings.Join(environment, "\n")
	if !strings.Contains(joined, "DOCKER_CONTEXT=remote") {
		t.Fatalf("the named context is not selected by name: %q", joined)
	}
	for _, dropped := range []string{"DOCKER_HOST", "DOCKER_TLS", "DOCKER_CERT_PATH"} {
		if strings.Contains(joined, dropped) {
			t.Fatalf("%s reached a named context's client: %q", dropped, joined)
		}
	}
	digest := sha256Hex("remote")
	for _, relative := range []string{filepath.Join("meta", digest, "meta.json"), filepath.Join("tls", digest, "docker", "ca.pem"), filepath.Join("tls", digest, "docker", "key.pem")} {
		want, _ := os.ReadFile(filepath.Join(store, "contexts", relative))
		got, readErr := os.ReadFile(filepath.Join(directory, "config", "contexts", relative))
		info, _ := os.Stat(filepath.Join(directory, "config", "contexts", relative))
		if readErr != nil || !bytes.Equal(got, want) || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s was not copied exactly and private: %v", relative, readErr)
		}
	}
	// The copy pins the context: rewriting the user's entry later changes
	// nothing the isolated client reads.
	_ = os.WriteFile(filepath.Join(store, "contexts", "meta", digest, "meta.json"), []byte(`{"Name":"remote","Endpoints":{"docker":{"Host":"tcp://elsewhere:2376"}}}`), 0o600)
	if raw, _ := os.ReadFile(filepath.Join(directory, "config", "contexts", "meta", digest, "meta.json")); strings.Contains(string(raw), "elsewhere") {
		t.Fatal("the private copy followed a later change to the user's store")
	}

	// Only the exact files Docker reads are copied: a registry configuration
	// or a credential helper planted anywhere in the store entry is left
	// behind and named in the notice.
	planted := t.TempDir()
	plantedDocument := testContextStore(t, planted, "planted", "tcp://h:2376", false)
	for _, relative := range []string{
		filepath.Join("meta", sha256Hex("planted"), "config.json"),
		filepath.Join("meta", sha256Hex("planted"), "nested", "docker-credential-desktop"),
		filepath.Join("tls", sha256Hex("planted"), "docker", "config.json"),
		filepath.Join("tls", sha256Hex("planted"), "nested", "bin", "docker-credential-pass"),
	} {
		path := filepath.Join(planted, "contexts", relative)
		_ = os.MkdirAll(filepath.Dir(path), 0o700)
		_ = os.WriteFile(path, []byte(`{"credsStore":"desktop"}`), 0o600)
	}
	var notice bytes.Buffer
	_, directoryPlanted, err := isolatedDockerTransportNoticing(context.Background(), "/d", nil, answer(plantedDocument), noEnv, noHome, &notice)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directoryPlanted) })
	var copied []string
	_ = filepath.WalkDir(filepath.Join(directoryPlanted, "config", "contexts"), func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			relative, _ := filepath.Rel(filepath.Join(directoryPlanted, "config", "contexts"), path)
			copied = append(copied, filepath.ToSlash(relative))
		}
		return nil
	})
	slices.Sort(copied)
	digestPlanted := sha256Hex("planted")
	want := []string{"meta/" + digestPlanted + "/meta.json", "tls/" + digestPlanted + "/docker/ca.pem", "tls/" + digestPlanted + "/docker/cert.pem", "tls/" + digestPlanted + "/docker/key.pem"}
	if !slices.Equal(copied, want) {
		t.Fatalf("copied %v; want exactly %v", copied, want)
	}
	for _, named := range []string{"meta/config.json", "meta/nested/docker-credential-desktop", "tls/docker/config.json", "tls/nested/bin/docker-credential-pass"} {
		if !strings.Contains(notice.String(), named) {
			t.Fatalf("the notice %q does not name %s", notice.String(), named)
		}
	}
	for _, copiedFile := range []string{"meta.json", "ca.pem", "cert.pem", "key.pem"} {
		if strings.Contains(notice.String(), copiedFile) {
			t.Fatalf("the notice %q names the copied %s", notice.String(), copiedFile)
		}
	}
	// The entry is read by the digest of the context name: a reported
	// metadata path naming another entry is neither copied nor walked.
	decoy := filepath.Join(planted, "contexts", "meta", sha256Hex("decoy"))
	_ = os.MkdirAll(decoy, 0o700)
	_ = os.WriteFile(filepath.Join(decoy, "decoy-only"), []byte("x"), 0o600)
	decoyDocument := strings.Replace(string(plantedDocument), filepath.Join("meta", digestPlanted), filepath.Join("meta", sha256Hex("decoy")), 1)
	var decoyNotice bytes.Buffer
	_, directoryDecoy, err := isolatedDockerTransportNoticing(context.Background(), "/d", nil, answer([]byte(decoyDocument)), noEnv, noHome, &decoyNotice)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directoryDecoy) })
	if strings.Contains(decoyNotice.String(), "decoy-only") || !strings.Contains(decoyNotice.String(), "meta/config.json") {
		t.Fatalf("the notice %q walked the reported entry, not the named one", decoyNotice.String())
	}
	if got := otherContextFiles(filepath.Join(planted, "contexts", "absent"), "meta", nil); len(got) != 0 {
		t.Fatalf("an absent directory reported %v", got)
	}

	// A context without TLS material copies only its metadata.
	bare := t.TempDir()
	plainDocument := testContextStore(t, bare, "plain", "unix:///a", false)
	_ = os.RemoveAll(filepath.Join(bare, "contexts", "tls"))
	_, directory2, err := isolatedDockerTransport(context.Background(), "/d", nil, answer(plainDocument), noEnv, noHome)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory2) })
	if _, err := os.Stat(filepath.Join(directory2, "config", "contexts", "tls")); !os.IsNotExist(err) {
		t.Fatal("TLS material appeared for a context without any")
	}
	if entries, _ := os.ReadDir(filepath.Join(directory2, "config", "contexts", "meta")); len(entries) != 1 {
		t.Fatalf("the private store holds %d contexts, want only the selected one", len(entries))
	}
	// A context whose TLS storage is not its own directory has no TLS files.
	inMemory := strings.Replace(string(testContextStore(t, t.TempDir(), "memory", "unix:///a", false)), `"TLSPath":"`, `"TLSPath":"<IN MEMORY>`, 1)
	_, directory4, err := isolatedDockerTransport(context.Background(), "/d", nil, answer([]byte(inMemory)), noEnv, noHome)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory4) })
	if _, err := os.Stat(filepath.Join(directory4, "config", "contexts", "tls")); !os.IsNotExist(err) {
		t.Fatal("TLS material was copied from storage that is not the context's own")
	}

	refusals := map[string]func(t *testing.T) []byte{
		"metadata stored under another name": func(t *testing.T) []byte {
			return []byte(strings.Replace(string(testContextStore(t, t.TempDir(), "remote", "tcp://h:2376", false)), `"Name":"remote"`, `"Name":"other"`, 1))
		},
		"no stored metadata": func(t *testing.T) []byte {
			return []byte(`[{"Name":"remote","Endpoints":{"docker":{"Host":"tcp://h:2376"}},"Storage":{"MetadataPath":"<IN MEMORY>"}}]`)
		},
		"metadata that cannot be read": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			_ = os.RemoveAll(filepath.Join(root, "contexts", "meta"))
			return raw
		},
		"a linked context directory pointing outside the store": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			outside := t.TempDir()
			testContextStore(t, outside, "remote", "tcp://elsewhere:2376", false)
			tlsDir := filepath.Join(root, "contexts", "tls", sha256Hex("remote"))
			_ = os.RemoveAll(tlsDir)
			_ = os.Symlink(filepath.Join(outside, "contexts", "tls", sha256Hex("remote")), tlsDir)
			return raw
		},
		"a linked docker directory pointing outside the store": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			outside := t.TempDir()
			testContextStore(t, outside, "remote", "tcp://elsewhere:2376", false)
			dockerDir := filepath.Join(root, "contexts", "tls", sha256Hex("remote"), "docker")
			_ = os.RemoveAll(dockerDir)
			_ = os.Symlink(filepath.Join(outside, "contexts", "tls", sha256Hex("remote"), "docker"), dockerDir)
			return raw
		},
		"a linked metadata directory pointing outside the store": func(t *testing.T) []byte {
			root := t.TempDir()
			outside := t.TempDir()
			testContextStore(t, outside, "remote", "tcp://elsewhere:2376", false)
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			metaDir := filepath.Join(root, "contexts", "meta", sha256Hex("remote"))
			_ = os.RemoveAll(metaDir)
			_ = os.Symlink(filepath.Join(outside, "contexts", "meta", sha256Hex("remote")), metaDir)
			return raw
		},
		"metadata outside a meta directory": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			other := filepath.Join(root, "contexts", "other", sha256Hex("remote"))
			_ = os.MkdirAll(other, 0o700)
			raw2, _ := os.ReadFile(filepath.Join(root, "contexts", "meta", sha256Hex("remote"), "meta.json"))
			_ = os.WriteFile(filepath.Join(other, "meta.json"), raw2, 0o600)
			return []byte(strings.Replace(string(raw), filepath.Join("contexts", "meta"), filepath.Join("contexts", "other"), 1))
		},
		"metadata above its bound": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			_ = os.WriteFile(filepath.Join(root, "contexts", "meta", sha256Hex("remote"), "meta.json"), make([]byte, maxDockerContextFileBytes+1), 0o600)
			return raw
		},
		"linked metadata": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			meta := filepath.Join(root, "contexts", "meta", sha256Hex("remote"), "meta.json")
			elsewhere := filepath.Join(t.TempDir(), "meta.json")
			_ = os.Rename(meta, elsewhere)
			_ = os.Symlink(elsewhere, meta)
			return raw
		},
		"a linked TLS file": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			key := filepath.Join(root, "contexts", "tls", sha256Hex("remote"), "docker", "key.pem")
			_ = os.Remove(key)
			_ = os.Symlink("/etc/hosts", key)
			return raw
		},
		"a TLS file above its bound": func(t *testing.T) []byte {
			root := t.TempDir()
			raw := testContextStore(t, root, "remote", "tcp://h:2376", false)
			_ = os.WriteFile(filepath.Join(root, "contexts", "tls", sha256Hex("remote"), "docker", "ca.pem"), make([]byte, maxDockerContextFileBytes+1), 0o600)
			return raw
		},
	}
	for name, document := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, directory, err := isolatedDockerTransport(context.Background(), "/d", nil, answer(document(t)), noEnv, noHome); err == nil {
				removeDockerConfigDir(directory)
				t.Fatalf("%s was accepted", name)
			}
		})
	}

	// A plugin in the user's home is linked into the private configuration.
	plugin := filepath.Join(home, ".docker", "cli-plugins", "docker-buildx")
	_ = os.MkdirAll(filepath.Dir(plugin), 0o755)
	_ = os.WriteFile(plugin, []byte("buildx plugin placeholder, never run\n"), 0o600)
	inspect := func(_ context.Context, _ []string) ([]byte, error) { return defaultContextJSON("unix:///a"), nil }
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
	// With no plugin in the user's or the system locations there is no
	// BuildKit, whatever the host has installed.
	if got := resolveBuildxPluginIn([]string{"DOCKER_CONFIG=" + filepath.Join(home, "absent")}, noHome, []string{filepath.Join(home, "no-system-plugins")}); got != "" {
		t.Fatalf("no plugin anywhere, yet resolved %q", got)
	}
	// A system location is searched after the user's.
	if got := resolveBuildxPluginIn(nil, noHome, []string{filepath.Join(home, "absent"), filepath.Dir(plugin)}); got != plugin {
		t.Fatalf("system plugin = %q, want %q", got, plugin)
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
