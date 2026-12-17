package agents

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
	"github.com/sneat-dev/wb/internal/buildinfo"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// This file is `wb agent image verify` (agent-container-image
// REQ: verify-command): static checks from docker image inspect and from every
// layer of docker image save, one probe container, and the receipt.

// Verification statuses, decided in this order.
const (
	ImageStatusMissing = "missing"
	ImageStatusStale   = "stale"
	ImageStatusCurrent = "current"
	ImageStatusInvalid = "invalid"
)

const (
	imageProbeLifetime   = 2 * time.Minute
	imageProbeUser       = "61234:61234"
	imageProbeMemory     = "1073741824"
	imageProbeOutput     = 8 << 10
	imageProbeStartWait  = 15 * time.Second
	imageProbeExecMargin = 20 * time.Second
	imageInfoFormat      = "{{.ID}} {{.OSType}} {{.Architecture}}"
	imageProbeLabel      = "dev.wb.agents.image.probe"
	maxImageInspectBytes = 4 << 20
)

// ImageVerifyResult is the one result of a verification. Every string in it is
// fixed by WB or computed by WB (REQ: safe-diagnostics).
type ImageVerifyResult struct {
	Status          string   `json:"status"`
	ImageID         string   `json:"image_id,omitempty"`
	Platform        string   `json:"platform,omitempty"`
	RecipeDigest    string   `json:"recipe_digest"`
	Contract        string   `json:"contract"`
	InventoryDigest string   `json:"inventory_digest,omitempty"`
	ManifestSHA256  string   `json:"manifest_sha256,omitempty"`
	Findings        []string `json:"findings"`
}

// imageEngine is one open isolated Docker client.
type imageEngine struct {
	commands *containerCommands
	stream   containerStreamFunc
	close    func()
}

// imageDeps holds the host seams; production selects every default.
type imageDeps struct {
	openEngine      func(ctx context.Context) (*imageEngine, error)
	loadCredentials func() (credentialSnapshot, error)
	configuredImage func() (string, error)
	receiptRoot     func() (string, error)
	configPath      func() string
	revision        func() string
	probeLifetime   time.Duration
	probeMargin     time.Duration
	probeReap       time.Duration
}

// ImageService builds and verifies the agent container image.
type ImageService struct {
	deps imageDeps
}

// NewImageService is the production service.
func NewImageService() *ImageService {
	return &ImageService{deps: productionImageDeps()}
}

func productionImageDeps() imageDeps {
	return imageDeps{
		openEngine: openProductionImageEngine,
		loadCredentials: func() (credentialSnapshot, error) {
			return loadCredentialSnapshot(wbconfig.DefaultPath())
		},
		configuredImage: func() (string, error) {
			policy, err := LoadDefaultExecutionPolicy()
			if err != nil {
				return "", err
			}
			if policy == nil {
				return "", errors.New("agents.execution.image is not configured; pass an image ID")
			}
			return policy.Image, nil
		},
		receiptRoot: func() (string, error) {
			state, err := ContainerSlotStateDir()
			if err != nil {
				return "", err
			}
			return filepath.Join(state, imageReceiptDirName), nil
		},
		configPath:    wbconfig.DefaultPath,
		revision:      func() string { return cmp.Or(buildinfo.Revision(), "unknown") },
		probeLifetime: imageProbeLifetime,
		probeMargin:   imageProbeExecMargin,
		probeReap:     containerAttachReapTimeout,
	}
}

func openProductionImageEngine(ctx context.Context) (*imageEngine, error) {
	host := defaultContainerHost()
	dockerPath, err := host.dockerPath()
	if err != nil {
		return nil, fmt.Errorf("docker is unavailable: %w", err)
	}
	user := containerTransportEnvironment(host.lookupEnvironment)
	userCommands := defaultContainerCommands(dockerPath, user)
	environment, directory, err := isolatedDockerTransport(ctx, user, userCommands.command, host.lookupEnvironment, host.homeDirectory)
	if err != nil {
		return nil, err
	}
	commands := defaultContainerCommands(dockerPath, environment)
	stream := func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return streamBoundedDockerCommand(ctx, dockerPath, environment, args, stdin, stdout, stderr)
	}
	return &imageEngine{commands: commands, stream: stream, close: func() { removeDockerConfigDir(directory) }}, nil
}

// imageEngineFacts is what `docker info` says about the engine.
type imageEngineFacts struct {
	ID           string
	Architecture string
}

// readImageEngine reads the engine identity and its native platform. A platform
// other than linux/arm64 or linux/amd64 is an error naming the fixed rule.
func readImageEngine(ctx context.Context, engine *imageEngine) (imageEngineFacts, error) {
	raw, err := engine.commands.command(ctx, []string{"info", "--format", imageInfoFormat})
	if err != nil {
		return imageEngineFacts{}, errors.New("engine.unavailable")
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 3 || !containerDaemonIDPattern.MatchString(fields[0]) {
		return imageEngineFacts{}, errors.New("engine.unavailable")
	}
	architecture := map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[fields[2]]
	if fields[1] != "linux" || architecture == "" {
		return imageEngineFacts{}, errors.New("engine.platform-unsupported")
	}
	return imageEngineFacts{ID: fields[0], Architecture: architecture}, nil
}

// imageInspectDocument is the bounded subset of docker image inspect.
type imageInspectDocument struct {
	ID           string `json:"Id"`
	OS           string `json:"Os"`
	Architecture string `json:"Architecture"`
	Config       struct {
		Env     []string       `json:"Env"`
		Volumes map[string]any `json:"Volumes"`
	} `json:"Config"`
}

// Verify verifies one image, or the configured one when ref is empty.
func (service *ImageService) Verify(ctx context.Context, ref string) (ImageVerifyResult, error) {
	result := ImageVerifyResult{RecipeDigest: agentimage.RecipeDigest, Contract: agentimage.ContractRevision, Findings: []string{}}
	if ref == "" {
		configured, err := service.deps.configuredImage()
		if err != nil {
			return result, err
		}
		ref = configured
	}
	if err := validateExecutionImage(ref); err != nil {
		return result, err
	}
	engine, err := service.deps.openEngine(ctx)
	if err != nil {
		result.Status = ImageStatusInvalid
		result.Findings = []string{"engine.unavailable"}
		return result, nil
	}
	defer engine.close()
	return service.verifyOn(ctx, engine, ref, result)
}

func (service *ImageService) verifyOn(ctx context.Context, engine *imageEngine, ref string, result ImageVerifyResult) (ImageVerifyResult, error) {
	facts, err := readImageEngine(ctx, engine)
	if err != nil {
		result.Status = ImageStatusInvalid
		result.Findings = []string{err.Error()}
		return result, nil
	}
	raw, err := engine.commands.command(ctx, []string{"image", "inspect", ref})
	if err != nil {
		if containerNoSuchImage(err, ref) {
			result.Status = ImageStatusMissing
			return result, nil
		}
		result.Status = ImageStatusInvalid
		result.Findings = []string{"engine.image-inspect"}
		return result, nil
	}
	var inspected []imageInspectDocument
	if len(raw) > maxImageInspectBytes || json.Unmarshal(raw, &inspected) != nil || len(inspected) != 1 || !validContainerImageID(inspected[0].ID) {
		result.Status = ImageStatusInvalid
		result.Findings = []string{"engine.image-inspect"}
		return result, nil
	}
	image := inspected[0]
	result.ImageID = image.ID
	root, err := service.deps.receiptRoot()
	if err != nil {
		return result, err
	}
	store := imageReceiptStore{root: root}
	if receipt, found, readErr := store.read(facts.ID, image.ID); readErr == nil && found && receipt.Result == imageReceiptResultPass &&
		(receipt.RecipeDigest != agentimage.RecipeDigest || receipt.Contract != agentimage.ContractRevision) {
		result.Status = ImageStatusStale
		return result, nil
	}
	findings := findingSet{}
	result.Platform = image.OS + "/" + image.Architecture
	snapshot, credentialErr := service.deps.loadCredentials()
	if credentialErr != nil {
		findings.add("credential.unresolved")
	} else {
		service.verifyStatic(ctx, engine, facts, image, raw, snapshot, findings, &result)
	}
	if len(findings) == 0 {
		service.probeImage(ctx, engine, image.ID, findings)
	}
	result.Findings = findings.sorted()
	if len(findings) != 0 {
		result.Status = ImageStatusInvalid
		if err := store.revoke(facts.ID, image.ID); err != nil {
			return result, err
		}
		return result, nil
	}
	key, err := store.key()
	if err != nil {
		return result, err
	}
	if err := store.write(imageReceipt{
		ImageID: image.ID, EngineID: facts.ID, OS: image.OS, Architecture: image.Architecture,
		RecipeDigest: agentimage.RecipeDigest, Contract: agentimage.ContractRevision,
		InventoryDigest: result.InventoryDigest, WBRevision: service.deps.revision(), Result: imageReceiptResultPass,
		Time: imageReceiptNow(), CredentialFingerprint: snapshot.fingerprint(key),
	}); err != nil {
		return result, err
	}
	result.Status = ImageStatusCurrent
	return result, nil
}

// verifyStatic runs the inspect checks and the layer scan.
func (service *ImageService) verifyStatic(ctx context.Context, engine *imageEngine, facts imageEngineFacts, image imageInspectDocument, raw []byte, snapshot credentialSnapshot, findings findingSet, result *ImageVerifyResult) {
	if image.OS != "linux" || image.Architecture != facts.Architecture {
		findings.add("contract.platform")
	}
	if len(image.Config.Volumes) != 0 {
		findings.add("contract.volume")
	}
	declared := map[string]bool{}
	for _, name := range agentimage.DeclaredEnvNames {
		declared[name] = true
	}
	credentialNames := snapshot.envNames()
	for _, entry := range image.Config.Env {
		name, value, _ := strings.Cut(entry, "=")
		if !declared[name] {
			findings.add("env.undeclared name-sha256=%s", sha256Hex(name))
		}
		if value == "" {
			continue
		}
		if credentialNames[name] {
			findings.add("env.credential-name credential=%s", name)
		} else if hasCredentialSuffix(name) {
			findings.add("env.credential-name name-sha256=%s", sha256Hex(name))
		}
	}
	for _, index := range scanJSONDocument(raw, snapshot) {
		findings.add("%s credential=%s field=config.json", findingExactValue, snapshot[index].Name)
	}
	scan, err := service.saveAndScan(ctx, engine, image.ID, snapshot)
	if err != nil {
		findings.add(findingSaveStream)
		return
	}
	for finding := range scan.Findings {
		findings.add("%s", finding)
	}
	layers, ok := orderedLayers(scan, snapshot, findings)
	if !ok {
		return
	}
	inventory := mergeInventory(layers)
	checkContractPaths(inventory, findings)
	result.InventoryDigest = inventoryDigest(inventory)
	checkManifestPins(inventory, facts.Architecture, findings, result)
}

func hasCredentialSuffix(name string) bool {
	for _, suffix := range []string{"_KEY", "_TOKEN", "_SECRET", "_PASSWORD"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// saveAndScan streams docker image save through the layer scan.
func (service *ImageService) saveAndScan(ctx context.Context, engine *imageEngine, imageID string, snapshot credentialSnapshot) (*saveScan, error) {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := engine.stream(ctx, []string{"image", "save", imageID}, nil, writer, nil)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	scan, scanErr := scanSaveStream(reader, snapshot)
	// Drain the archive trailer so docker can exit, then collect its status.
	_, _ = io.Copy(io.Discard, reader)
	_ = reader.Close()
	streamErr := <-done
	if scanErr != nil {
		return nil, scanErr
	}
	if streamErr != nil {
		return nil, streamErr
	}
	return scan, nil
}

// orderedLayers cross-checks the manifest and configuration documents against
// the layers actually read, and returns the layers in order.
func orderedLayers(scan *saveScan, snapshot credentialSnapshot, findings findingSet) ([]*layerScan, bool) {
	var manifests []struct {
		Config string
		Layers []string
	}
	if json.Unmarshal(scan.Documents["manifest.json"], &manifests) != nil || len(manifests) != 1 {
		findings.add(findingSaveStream)
		return nil, false
	}
	configRaw, ok := scan.Documents[path.Clean(manifests[0].Config)]
	var config struct {
		RootFS struct {
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if !ok || json.Unmarshal(configRaw, &config) != nil || len(config.RootFS.DiffIDs) != len(manifests[0].Layers) {
		findings.add(findingSaveStream)
		return nil, false
	}
	for _, index := range scanJSONDocument(configRaw, snapshot) {
		findings.add("%s credential=%s field=config.json", findingExactValue, snapshot[index].Name)
	}
	for _, index := range scanJSONDocument(scan.Documents["manifest.json"], snapshot) {
		findings.add("%s credential=%s field=config.json", findingExactValue, snapshot[index].Name)
	}
	layers := make([]*layerScan, 0, len(manifests[0].Layers))
	for index, name := range manifests[0].Layers {
		layer, found := scan.Layers[path.Clean(name)]
		if !found {
			findings.add(findingSaveMissing)
			return nil, false
		}
		if layer.DiffID != config.RootFS.DiffIDs[index] {
			findings.add("save.layer-digest")
			return nil, false
		}
		layers = append(layers, layer)
	}
	return layers, true
}

// checkManifestPins compares /opt/wb-image/manifest.json with this binary's
// recipe pins. It never copies an image-controlled string into a finding.
func checkManifestPins(inventory []inventoryEntry, architecture string, findings findingSet, result *ImageVerifyResult) {
	var content []byte
	for _, entry := range inventory {
		if entry.Path == imageManifestPath && entry.Kind == 'f' {
			content = entry.Content
		}
	}
	var manifest imageManifest
	if len(content) == 0 || json.Unmarshal(content, &manifest) != nil {
		findings.add(findingManifestMissing)
		return
	}
	result.ManifestSHA256 = sha256Hex(string(content))
	for _, pin := range []struct{ name, got, want string }{
		{"recipe-digest", manifest.RecipeDigest, agentimage.RecipeDigest},
		{"base-image", manifest.BaseImage, agentimage.BaseImageDigest},
		{"debian-snapshot", manifest.DebianSnapshot, agentimage.DebianSnapshot},
		{"node-version", manifest.Node, agentimage.NodeVersion},
		{"pnpm-version", manifest.Pnpm, agentimage.PnpmVersion},
		{"dsh-version", manifest.Dsh, agentimage.DshVersion},
		{"git-version", manifest.Git, agentimage.GitVersion},
		{"go-version", manifest.Go, agentimage.GoVersion},
		{"platform", manifest.Platform, "linux/" + architecture},
	} {
		if pin.got != pin.want {
			findings.add("pin.%s", pin.name)
		}
	}
}

// probeScript is the one exec of the probe: the watchdog tool, WB's own
// prepare script, then the three version commands. Distinct exit codes name the
// failing step; output is never printed.
func probeScript() string {
	return "timeout -k 1s 5s true || exit 71\n" +
		"( " + containerPrepareScript() + "\n) >/dev/null 2>&1 || exit 72\n" +
		"command -v node >/dev/null 2>&1 || exit 73\ncommand -v git >/dev/null 2>&1 || exit 73\n" +
		"printf 'dsh=%s\\n' \"$(dsh --version 2>/dev/null | head -n 1)\"\n" +
		"printf 'node=%s\\n' \"$(node --version 2>/dev/null | head -n 1)\"\n" +
		"printf 'git=%s\\n' \"$(git --version 2>/dev/null | head -n 1)\"\n"
}

func probeCreateArgs(name, nonce, imageID string, lifetime time.Duration) []string {
	seconds := max(int64((lifetime+time.Second-1)/time.Second), 1)
	return []string{
		"create", "--name", name, "--label", imageProbeLabel + "=" + nonce,
		"--init", "--user", containerPID1User, "--interactive",
		"--attach", "stdin", "--attach", "stdout", "--attach", "stderr",
		"--network", "none", "--read-only", "--tmpfs", "/tmp:rw,exec,nosuid,nodev,mode=1777",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pull=never", "--no-healthcheck",
		"--memory", imageProbeMemory, "--memory-swap", imageProbeMemory, "--cpus", "1", "--pids-limit", "64",
		"--restart", "no", "--entrypoint", "/bin/sh", imageID,
		"-c", containerPID1Script, "wb-pid1", fmt.Sprintf("%ds", seconds),
	}
}

// probeImage runs the one probe container and records findings.
func (service *ImageService) probeImage(ctx context.Context, engine *imageEngine, imageID string, findings findingSet) {
	random := make([]byte, 16)
	_, _ = rand.Read(random)
	nonce := hex.EncodeToString(random)
	lifetime := service.deps.probeLifetime
	raw, err := engine.commands.command(ctx, probeCreateArgs("wb-agent-image-probe-"+nonce[:16], nonce, imageID, lifetime))
	if err != nil {
		findings.add("probe.create")
		return
	}
	containerID := strings.TrimSpace(string(raw))
	if !imageDigestHashPattern.MatchString(containerID) {
		findings.add("probe.create")
		return
	}
	probe := &imageProbe{engine: engine, containerID: containerID, reap: service.deps.probeReap}
	defer func() {
		if !probe.cleanup() {
			findings.add("probe.cleanup")
		}
	}()
	document, err := probe.inspect(ctx)
	if err != nil {
		findings.add("probe.inspect")
		return
	}
	if !probeEnvironmentAllowed(document, findings) {
		return
	}
	if err := probe.start(ctx); err != nil {
		findings.add("probe.start")
		return
	}
	execCtx, cancel := context.WithTimeout(ctx, lifetime+service.deps.probeMargin)
	defer cancel()
	probe.exec(execCtx, findings)
}

// probeEnvironmentAllowed refuses a container whose real Config.Env holds a
// name the recipe does not declare, reporting only the SHA-256 of each name.
func probeEnvironmentAllowed(document containerInspectDocument, findings findingSet) bool {
	if unexpected := unexpectedContainerEnvironment(document); len(unexpected) != 0 {
		for _, name := range unexpected {
			findings.add("container.env-unexpected name-sha256=%s", sha256Hex(name))
		}
		return false
	}
	return true
}

// unexpectedContainerEnvironment lists the Config.Env names outside the
// recipe-declared set.
func unexpectedContainerEnvironment(document containerInspectDocument) []string {
	declared := map[string]bool{}
	for _, name := range agentimage.DeclaredEnvNames {
		declared[name] = true
	}
	var unexpected []string
	for _, entry := range document.Config.Env {
		name, _, _ := strings.Cut(entry, "=")
		if !declared[name] {
			unexpected = append(unexpected, name)
		}
	}
	return unexpected
}

// imageProbe is one probe container.
type imageProbe struct {
	engine      *imageEngine
	containerID string
	writer      *os.File
	attach      containerAttachProcess
	cancel      context.CancelFunc
	reap        time.Duration
}

func (probe *imageProbe) inspect(ctx context.Context) (containerInspectDocument, error) {
	raw, err := probe.engine.commands.command(ctx, []string{"inspect", probe.containerID})
	if err != nil {
		return containerInspectDocument{}, err
	}
	var documents []containerInspectDocument
	if json.Unmarshal(raw, &documents) != nil || len(documents) != 1 {
		return containerInspectDocument{}, errors.New("unreadable container inspect")
	}
	return documents[0], nil
}

// imagePipe makes the probe's held stdin pipe, a seam for the failure test.
var imagePipe = os.Pipe

// start attaches the held stdin pipe, which starts the container, and waits for
// it to report running.
func (probe *imageProbe) start(ctx context.Context) error {
	readEnd, writeEnd, err := imagePipe()
	if err != nil {
		return err
	}
	probe.writer = writeEnd
	attachCtx, cancel := context.WithCancel(context.Background())
	probe.cancel = cancel
	attach, err := probe.engine.commands.attach(attachCtx, probe.containerID, readEnd)
	_ = readEnd.Close()
	if err != nil {
		return err
	}
	probe.attach = attach
	waitCtx, stop := context.WithTimeout(ctx, imageProbeStartWait)
	defer stop()
	for {
		document, err := probe.inspect(waitCtx)
		if err != nil {
			return err
		}
		if document.State.Running {
			return nil
		}
		if document.State.Status == "exited" || document.State.Status == "dead" {
			return errors.New("the probe container exited")
		}
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-time.After(containerStartPollInterval):
		}
	}
}

// exec runs the probe script as a UID:GID with no passwd entry.
func (probe *imageProbe) exec(ctx context.Context, findings findingSet) {
	args := []string{"exec", "--user", imageProbeUser, "--workdir", "/tmp"}
	for _, entry := range containerWorkerEnvironment() {
		args = append(args, "--env", entry)
	}
	args = append(args, probe.containerID, "/bin/sh", "-c", probeScript())
	output := &boundedContainerOutput{limit: imageProbeOutput}
	err := probe.engine.stream(ctx, args, nil, output, nil)
	if err != nil {
		var coded interface{ ExitCode() int }
		switch {
		case errors.As(err, &coded) && coded.ExitCode() == 71:
			findings.add("probe.watchdog")
		case errors.As(err, &coded) && coded.ExitCode() == 72:
			findings.add("probe.prepare")
		case errors.As(err, &coded) && coded.ExitCode() == 73:
			findings.add("probe.tools")
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			findings.add("probe.timeout")
		default:
			findings.add("probe.exec")
		}
		return
	}
	versions := map[string]string{}
	for _, line := range strings.Split(output.buffer.String(), "\n") {
		if name, value, ok := strings.Cut(line, "="); ok {
			versions[name] = strings.TrimSpace(value)
		}
	}
	if strings.TrimPrefix(versions["dsh"], "v") != agentimage.DshVersion {
		findings.add("pin.dsh-version")
	}
	if strings.TrimPrefix(versions["node"], "v") != agentimage.NodeVersion {
		findings.add("pin.node-version")
	}
	if strings.TrimPrefix(versions["git"], "git version ") != agentimage.GitVersion {
		findings.add("pin.git-version")
	}
}

// cleanup closes the stdin pipe (which ends the watchdog), reaps the attach
// client, removes the container and proves it absent. It reports success only
// when absence is proven.
func (probe *imageProbe) cleanup() bool {
	ctx, cancel := context.WithTimeout(context.Background(), containerCleanupTimeout)
	defer cancel()
	if probe.writer != nil {
		_ = probe.writer.Close()
	}
	if probe.attach != nil {
		done := make(chan struct{})
		go func() { _ = probe.attach.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(probe.reap):
			_ = probe.attach.Kill()
		}
	}
	if probe.cancel != nil {
		probe.cancel()
	}
	_, removeErr := probe.engine.commands.command(ctx, []string{"rm", "--force", probe.containerID})
	_, inspectErr := probe.engine.commands.command(ctx, []string{"inspect", probe.containerID})
	return (removeErr == nil || containerRemoveMissing(removeErr, probe.containerID)) && containerNoSuchObject(inspectErr, probe.containerID)
}
