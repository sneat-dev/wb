//go:build linux

package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentimage "github.com/sneat-dev/wb/images/agent"
)

// acRuntime is one contained-admission scenario on the fake Docker: the same
// state directory holds the container slot and the receipts, as in production.
type acRuntime struct {
	t        *testing.T
	stateDir string
	fake     *fakeContainerDocker
	options  ContainerRuntimeOptions
}

func newACRuntime(t *testing.T, image *fakeImg, loader func() (credentialSnapshot, error)) *acRuntime {
	t.Helper()
	policy := executionTestPolicy()
	policy.Image = image.id
	fake := newReadyFake(t, policy)
	fake.daemonID = testEngineID
	fake.imageInspect = image.inspectDocument()
	stateDir := filepath.Join(t.TempDir(), "state")
	options := testContainerRuntimeOptions(stateDir, fake)
	options.Policy = policy
	options.admission = nil
	options.host.configuredCredentials = loader
	return &acRuntime{t: t, stateDir: stateDir, fake: fake, options: options}
}

// refused opens the runtime and requires a refusal before any reservation,
// container or worker, returning the error text.
func (scenario *acRuntime) refused() string {
	scenario.t.Helper()
	runtime, err := OpenContainerRuntime(context.Background(), scenario.options)
	if err == nil {
		_ = runtime.Close()
		scenario.t.Fatal("the contained run was admitted")
	}
	if scenario.fake.createCount() != 0 || len(scenario.fake.attachedIDs()) != 0 || scenario.fake.callCount("exec") != 0 {
		scenario.t.Fatal("a container or worker was started")
	}
	if _, statErr := os.Stat(filepath.Join(scenario.stateDir, containerSlotReservationFileName)); !os.IsNotExist(statErr) {
		scenario.t.Fatal("a container reservation was written")
	}
	return err.Error()
}

func (scenario *acRuntime) service(engine *fakeEngine, loader func() (credentialSnapshot, error)) *ImageService {
	service, _ := newTestService(scenario.t, engine, nil)
	service.deps.loadCredentials = loader
	service.deps.receiptRoot = func() (string, error) { return filepath.Join(scenario.stateDir, imageReceiptDirName), nil }
	return service
}

func TestAC_unverified_image_is_refused_at_admission(t *testing.T) {
	t.Parallel()
	labeled := newGoodImage(goodID("a"), "arm64").derive(goodID("b"), fileEntry("home/u/n", acEnvCredential))
	labeled.labels = map[string]string{
		"dev.wb.agents.image.contract": agentimage.ContractRevision, "dev.wb.agents.image.recipe": agentimage.RecipeDigest,
		"org.opencontainers.image.source": imageSourceURL, "org.opencontainers.image.revision": "r",
	}
	handBuilt := &fakeImg{id: "sha256:84aa8f9b78bbebd9a16c9e9ec7ac59aeff2dbdd96e3f414c7867290a338fc3cf", os: "linux", arch: "arm64", labels: map[string]string{"io.wb.linux-execution.contract": "1"}}
	for name, image := range map[string]*fakeImg{"recipe labels but no receipt": labeled, "the hand-built image": handBuilt} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scenario := newACRuntime(t, image, func() (credentialSnapshot, error) { return testImageCredentials, nil })
			message := scenario.refused()
			if !strings.Contains(message, "wb agent image verify") {
				t.Fatalf("the refusal does not name verify: %s", message)
			}
		})
	}
}

func TestAC_credential_change_revokes_a_receipt(t *testing.T) {
	t.Parallel()
	const sharedValue = "shared-test-value-0123456789"
	image := newGoodImage(goodID("a"), "arm64").derive(goodID("b"), fileEntry("home/u/notes", sharedValue))
	engine := newFakeEngine()
	engine.add(image)
	current := testImageCredentials
	loader := func() (credentialSnapshot, error) { return current, nil }
	scenario := newACRuntime(t, image, loader)
	service := scenario.service(engine, loader)
	result, err := service.Verify(context.Background(), image.id)
	if err != nil || result.Status != ImageStatusCurrent {
		t.Fatalf("verify = %+v, %v", result, err)
	}
	receiptRoot := filepath.Join(scenario.stateDir, imageReceiptDirName)
	files := receiptFiles(t, receiptRoot)
	if len(files) != 1 {
		t.Fatalf("receipts = %v", files)
	}
	// While no configured credential has the value, the image is admitted.
	runtime, err := OpenContainerRuntime(context.Background(), scenario.options)
	if err != nil {
		t.Fatalf("admission of a verified image: %v", err)
	}
	_ = runtime.Close()
	scenario.fake = nil

	current = append(append(credentialSnapshot(nil), testImageCredentials...), credentialEntry{Name: "added/ADDED_KEY", Value: sharedValue})
	scenario = newACRuntime(t, image, loader)
	scenario.stateDir = filepath.Dir(receiptRoot)
	scenario.options.stateDir = scenario.stateDir
	if message := scenario.refused(); !strings.Contains(message, "stale: credentials changed, run verify") {
		t.Fatalf("the refusal = %s", message)
	}
	// Files that must hold no credential value: the receipt and the key.
	for _, path := range []string{files[0], filepath.Join(receiptRoot, imageFingerprintKeyName)} {
		raw, _ := os.ReadFile(path)
		if strings.Contains(string(raw), sharedValue) || strings.Contains(string(raw), acEnvCredential) {
			t.Fatalf("%s holds a credential value", path)
		}
	}
	info, err := os.Stat(filepath.Join(receiptRoot, imageFingerprintKeyName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the key file is %v, %v; want mode 0600", info, err)
	}
	result, _ = service.Verify(context.Background(), image.id)
	if result.Status != ImageStatusInvalid || len(receiptFiles(t, receiptRoot)) != 0 {
		t.Fatalf("verify after the change = %+v; the earlier receipt must be gone", result)
	}
}

func TestAC_stale_missing_and_mismatched_images_are_refused(t *testing.T) {
	t.Parallel()
	loader := func() (credentialSnapshot, error) { return testImageCredentials, nil }
	engine := newFakeEngine()

	stale := newGoodImage(goodID("a"), "arm64")
	engine.add(stale)
	mismatched := newGoodImage(goodID("b"), "amd64")
	mismatched.labels = map[string]string{"arch": "arm64"}
	engine.add(mismatched)
	oldPins := newGoodImage(goodID("c"), "arm64")
	oldPins.layers = [][]byte{buildTar(func() []tarEntry {
		entries := goodLayerEntries("arm64")
		entries[len(entries)-1].body = strings.Replace(entries[len(entries)-1].body, agentimage.NodeVersion, "20.0.0", 1)
		return entries
	}())}
	engine.add(oldPins)
	missing := goodID("d")

	scenario := newACRuntime(t, stale, loader)
	service := scenario.service(engine, loader)
	store := imageReceiptStore{root: filepath.Join(scenario.stateDir, imageReceiptDirName)}
	key, _ := store.key(true)
	if err := store.write(testReceipt(stale.id, "arm64", "previous", testImageCredentials.fingerprint(key))); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		image   *fakeImg
		id      string
		status  string
		command string
	}{
		{"a receipt for a previous recipe", stale, stale.id, ImageStatusStale, "wb agent image build"},
		{"an ID this engine does not have", nil, missing, ImageStatusMissing, "wb agent image build"},
		{"an amd64 image labelled arm64", mismatched, mismatched.id, ImageStatusInvalid, "wb agent image verify"},
		{"an image from a previous recipe's pins", oldPins, oldPins.id, ImageStatusInvalid, "wb agent image verify"},
	}
	for _, testCase := range cases {
		//nolint:paralleltest // the cases share one container slot state directory
		t.Run(testCase.name, func(t *testing.T) {
			result, err := service.Verify(context.Background(), testCase.id)
			if err != nil || result.Status != testCase.status {
				t.Fatalf("verify = %+v, %v; want %s", result, err, testCase.status)
			}
			image := testCase.image
			if image == nil {
				image = newGoodImage(testCase.id, "arm64")
			}
			run := newACRuntime(t, image, loader)
			run.stateDir, run.options.stateDir = scenario.stateDir, scenario.stateDir
			if testCase.image == nil {
				run.fake.imageErr = fakeNoSuchImage(testCase.id)
			}
			if message := run.refused(); !strings.Contains(message, testCase.command) {
				t.Fatalf("the refusal does not name %q: %s", testCase.command, message)
			}
		})
	}

	//nolint:paralleltest // shares the cases' container slot state directory
	t.Run("a receipt whose architecture is not the image's real one", func(t *testing.T) {
		real := newGoodImage(goodID("e"), "amd64")
		if err := store.write(testReceipt(real.id, "arm64", agentimage.RecipeDigest, testImageCredentials.fingerprint(key))); err != nil {
			t.Fatal(err)
		}
		run := newACRuntime(t, real, loader)
		run.stateDir, run.options.stateDir = scenario.stateDir, scenario.stateDir
		if message := run.refused(); !strings.Contains(message, "architecture") {
			t.Fatalf("the refusal = %s", message)
		}
	})
}

func TestAC_isolated_client_blocks_docker_injection(t *testing.T) {
	t.Parallel()
	const proxySecret = "test-proxy-secret-9f8e7d"
	userConfig := t.TempDir()
	proxy := fmt.Sprintf(`{"proxies":{"default":{"httpProxy":"http://user:%s@proxy.invalid:3128"}},"credHelpers":{"registry.invalid":"wbtest"}}`, proxySecret)
	if err := os.WriteFile(filepath.Join(userConfig, "config.json"), []byte(proxy), 0o600); err != nil {
		t.Fatal(err)
	}
	plugin := filepath.Join(userConfig, "cli-plugins", "docker-buildx")
	if err := os.MkdirAll(filepath.Dir(plugin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plugin, []byte("buildx plugin placeholder, never run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	user := []string{"HOME=" + t.TempDir(), "PATH=/usr/bin", "DOCKER_CONFIG=" + userConfig, "DOCKER_HOST=unix:///var/run/test.sock"}
	plain := func(context.Context, []string) ([]byte, error) {
		return defaultContextJSON("unix:///var/run/test.sock"), nil
	}
	environment, directory, err := isolatedDockerTransport(context.Background(), "/usr/bin/docker", user, plain, os.LookupEnv, os.UserHomeDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeDockerConfigDir(directory) })
	joined := strings.Join(environment, "\n")
	if strings.Contains(joined, proxySecret) || strings.Contains(joined, userConfig) || strings.Contains(strings.ToLower(joined), "proxy") {
		t.Fatalf("the isolated environment carries the user's client configuration: %s", joined)
	}
	configDir := filepath.Join(directory, "config")
	if !strings.Contains(joined, "DOCKER_CONFIG="+configDir) {
		t.Fatalf("the isolated environment does not use its private DOCKER_CONFIG: %s", joined)
	}
	entries, _ := os.ReadDir(configDir)
	if len(entries) != 1 || entries[0].Name() != "cli-plugins" {
		t.Fatalf("the private DOCKER_CONFIG holds %v, want only the plugin link", entries)
	}
	if _, err := os.Stat(filepath.Join(configDir, "config.json")); !os.IsNotExist(err) {
		t.Fatal("the private DOCKER_CONFIG has a config.json, so proxies and credential helpers could apply")
	}
	if target, err := os.Readlink(filepath.Join(configDir, "cli-plugins", "docker-buildx")); err != nil || target != plugin {
		t.Fatalf("the buildx link = %q, %v", target, err)
	}

	// Build: no build argument, secret, ssh mount, push or alternative builder.
	engine := newFakeEngine()
	engine.buildImage = newGoodImage(goodID("a"), "arm64")
	service, _ := newTestService(t, engine, testImageCredentials)
	built, err := service.Build(context.Background(), false, nil)
	if err != nil || built.ImageID != goodID("a") {
		t.Fatalf("build = %+v, %v", built, err)
	}
	for _, arg := range engine.buildArgs[0] {
		if strings.HasPrefix(arg, "--build-arg") || arg == "--secret" || arg == "--ssh" || arg == "--push" || arg == "--builder" {
			t.Fatalf("the build passes %s", arg)
		}
	}

	// The engine wrapper adds HTTP_PROXY to every created container: verify
	// detects it after create, reports only its hash, and runs no probe command.
	engine.injectEnv = []string{"HTTP_PROXY=http://user:" + proxySecret + "@proxy.invalid:3128"}
	engine.add(newGoodImage(goodID("b"), "arm64"))
	execsBefore := len(engine.callsWith("exec"))
	result, _ := service.Verify(context.Background(), goodID("b"))
	want := "container.env-unexpected name-sha256=" + sha256Hex("HTTP_PROXY")
	if result.Status != ImageStatusInvalid || !strings.Contains(strings.Join(result.Findings, ","), want) {
		t.Fatalf("verify with an engine-injected variable = %+v", result)
	}
	if len(engine.callsWith("exec")) != execsBefore || engine.liveContainers() != 0 {
		t.Fatal("a probe command ran, or the probe container remains")
	}
	text, _ := json.Marshal(result)
	if strings.Contains(string(text), proxySecret) || strings.Contains(string(text), "HTTP_PROXY") {
		t.Fatalf("the result leaks the variable: %s", text)
	}

	// A contained run is refused before any worker starts.
	image := newGoodImage(goodID("c"), "arm64")
	scenario := newACRuntime(t, image, func() (credentialSnapshot, error) { return testImageCredentials, nil })
	scenario.options.admission = func(context.Context, imageAdmissionFacts) error { return nil }
	scenario.fake.onCreate = func(args []string, containerID string) {
		name, runID, nonce, owner := testContainerCreateIdentity(t, args)
		var documents []map[string]any
		_ = json.Unmarshal(testContainerRuntimeDocument(t, containerID, name, runID, nonce, owner, scenario.options.Policy, false), &documents)
		documents[0]["Config"].(map[string]any)["Env"] = []string{"PATH=/usr/bin", "HTTP_PROXY=http://user:" + proxySecret + "@proxy.invalid:3128"}
		raw, _ := json.Marshal(documents)
		scenario.fake.setDocument(containerID, raw)
	}
	_, err = OpenContainerRuntime(context.Background(), scenario.options)
	if err == nil || !strings.Contains(err.Error(), sha256Hex("HTTP_PROXY")) || strings.Contains(err.Error(), "HTTP_PROXY") || strings.Contains(err.Error(), proxySecret) {
		t.Fatalf("the contained run error = %v", err)
	}
	if scenario.fake.callCount("exec") != 0 {
		t.Fatal("a worker command ran in a container with an engine-injected variable")
	}

	// Healthchecks are disabled at create and required disabled at inspect.
	healthy := newACRuntime(t, image, nil)
	healthy.options.admission = func(context.Context, imageAdmissionFacts) error { return nil }
	opened, err := OpenContainerRuntime(context.Background(), healthy.options)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_ = opened.Close()
	if !strings.Contains(strings.Join(healthy.fake.createCall(t), " "), "--no-healthcheck") {
		t.Fatal("the container is created without --no-healthcheck")
	}
	if err := verifyContainerImageConfig(containerInspectDocument{Image: image.id}, image.id); err == nil {
		t.Fatal("a container with an image healthcheck still running was accepted")
	}
}

//nolint:paralleltest // a case sets the process environment with t.Setenv
func TestContainerAdmissionRefusesWhatItCannotCheck(t *testing.T) {
	image := newGoodImage(goodID("a"), "arm64")
	loader := func() (credentialSnapshot, error) { return testImageCredentials, nil }

	//nolint:paralleltest // a case sets the process environment with t.Setenv
	t.Run("an image inspect failure other than no such image", func(t *testing.T) {
		scenario := newACRuntime(t, image, loader)
		scenario.fake.imageErr = errors.New("docker transport failed")
		if message := scenario.refused(); !strings.Contains(message, "inspect the configured container image") {
			t.Fatalf("refusal = %s", message)
		}
	})
	//nolint:paralleltest // a case sets the process environment with t.Setenv
	t.Run("an image inspect document that is not one valid image", func(t *testing.T) {
		scenario := newACRuntime(t, image, loader)
		scenario.fake.imageInspect = []byte(`[{"Id":"latest"}]`)
		scenario.refused()
	})
	//nolint:paralleltest // a case sets the process environment with t.Setenv
	t.Run("an engine architecture that cannot be read", func(t *testing.T) {
		scenario := newACRuntime(t, image, loader)
		infos := 0
		scenario.fake.onInfo = func() {
			infos++
			if infos == 2 {
				scenario.fake.mutex.Lock()
				scenario.fake.daemonErr = errors.New("daemon went away")
				scenario.fake.mutex.Unlock()
			}
		}
		if message := scenario.refused(); !strings.Contains(message, "read the Docker Engine architecture") {
			t.Fatalf("refusal = %s", message)
		}
	})
	//nolint:paralleltest // a case sets the process environment with t.Setenv
	t.Run("the user's own wb.yaml supplies the credentials when none are injected", func(t *testing.T) {
		config := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", config)
		// The built-in providers' variables, unset, so no built-in resolves.
		t.Setenv("DEEPSEEK_API_KEY", "")
		t.Setenv("OPENROUTER_API_KEY", "")
		scenario := newACRuntime(t, image, nil)
		scenario.options.host.configuredCredentials = nil
		store := imageReceiptStore{root: filepath.Join(scenario.stateDir, imageReceiptDirName)}
		key, _ := store.key(true)
		if err := store.write(testReceipt(image.id, "arm64", agentimage.RecipeDigest, credentialSnapshot{}.fingerprint(key))); err != nil {
			t.Fatal(err)
		}
		runtime, err := OpenContainerRuntime(context.Background(), scenario.options)
		if err != nil {
			t.Fatalf("admission with the default credential loader: %v", err)
		}
		_ = runtime.Close()
	})
}
