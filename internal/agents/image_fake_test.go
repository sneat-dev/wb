package agents

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
)

// This file is the fake Docker engine behind the agent container image tests.
// No test using it needs a real Docker daemon, a real docker binary or the
// network: it implements the command, attach and stream seams of an
// imageEngine, with images held in memory.

const testEngineID = "FAKE:ENGINE:0001"

type tarEntry struct {
	name string
	typ  byte
	mode int64
	uid  int
	gid  int
	body string
	link string
}

func dirEntry(name string) tarEntry { return tarEntry{name: name, typ: tar.TypeDir, mode: 0o755} }

func modeDirEntry(name string, mode int64) tarEntry {
	return tarEntry{name: name, typ: tar.TypeDir, mode: mode}
}
func fileEntry(name, body string) tarEntry {
	return tarEntry{name: name, typ: tar.TypeReg, mode: 0o644, body: body}
}
func linkEntry(name, target string) tarEntry {
	return tarEntry{name: name, typ: tar.TypeSymlink, mode: 0o777, link: target}
}

func buildTar(entries []tarEntry) []byte {
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Typeflag: entry.typ, Mode: entry.mode, Uid: entry.uid, Gid: entry.gid, Linkname: entry.link, Format: tar.FormatUSTAR}
		if entry.typ == tar.TypeReg {
			header.Size = int64(len(entry.body))
		}
		if err := writer.WriteHeader(header); err != nil {
			panic(err)
		}
		if entry.typ == tar.TypeReg {
			_, _ = writer.Write([]byte(entry.body))
		}
	}
	_ = writer.Close()
	return buffer.Bytes()
}

func gzipBytes(raw []byte) []byte {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, _ = writer.Write(raw)
	_ = writer.Close()
	return buffer.Bytes()
}

func testSHA(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// fakeImg is an image held by the fake engine.
type fakeImg struct {
	id          string
	os, arch    string
	env         []string
	volumes     map[string]any
	cmd         []string
	labels      map[string]string
	layers      [][]byte
	gzipLayers  bool
	rawConfig   []byte // overrides the generated configuration document
	rawInspect  []byte // overrides the generated inspect document
	rawManifest []byte // overrides the save archive's manifest.json
	untagged    bool   // listed only by `image ls -a`, as on Docker CLI 29
}

func goodManifestJSON(arch string) string {
	return fmt.Sprintf(`{"recipe_digest":%q,"platform":"linux/%s","base_image":%q,"debian_snapshot":%q,"node":%q,"pnpm":%q,"dsh":%q,"git":%q,"go":%q}`,
		agentimage.RecipeDigest, arch, agentimage.BaseImageDigest, agentimage.DebianSnapshot, agentimage.NodeVersion,
		agentimage.PnpmVersion, agentimage.DshVersion, agentimage.GitVersion, agentimage.GoVersion)
}

func goodLayerEntries(arch string) []tarEntry {
	return []tarEntry{
		dirEntry("etc/"), fileEntry("etc/os-release", "debian"), {name: "tmp/", typ: tar.TypeDir, mode: 0o1777},
		dirEntry("opt/"), dirEntry("opt/agent/"), dirEntry("opt/agent/node_modules/"),
		fileEntry("opt/agent/node_modules/dsh.js", "console.log(1)"),
		dirEntry("opt/wb-dsh-profile/"),
		fileEntry("opt/wb-dsh-profile/package.json", "{}"), fileEntry("opt/wb-dsh-profile/pnpm-workspace.yaml", "packages: [.]"),
		fileEntry("opt/wb-dsh-profile/cordis.yml", "[]"),
		linkEntry("opt/wb-dsh-profile/node_modules", "/opt/agent/node_modules"),
		dirEntry("opt/wb-image/"), fileEntry("opt/wb-image/manifest.json", goodManifestJSON(arch)),
	}
}

func newGoodImage(id, arch string) *fakeImg {
	return &fakeImg{
		id: id, os: "linux", arch: arch,
		env:    []string{"PATH=/usr/bin", "NODE_VERSION=" + agentimage.NodeVersion, "SOURCE_DATE_EPOCH=1793059200"},
		layers: [][]byte{buildTar(goodLayerEntries(arch))},
	}
}

// derive returns a copy with one more layer (the shape of a test image
// "derived from a recipe-built image").
func (img *fakeImg) derive(id string, entries ...tarEntry) *fakeImg {
	clone := *img
	clone.id = id
	clone.layers = append(append([][]byte(nil), img.layers...), buildTar(entries))
	clone.env = append([]string(nil), img.env...)
	return &clone
}

func (img *fakeImg) diffIDs() []string {
	ids := make([]string, 0, len(img.layers))
	for _, layer := range img.layers {
		ids = append(ids, "sha256:"+testSHA(layer))
	}
	return ids
}

func (img *fakeImg) configDocument() []byte {
	if img.rawConfig != nil {
		return img.rawConfig
	}
	document := map[string]any{
		"architecture": img.arch, "os": img.os,
		"config":  map[string]any{"Env": img.env, "Cmd": img.cmd, "Labels": img.labels},
		"rootfs":  map[string]any{"type": "layers", "diff_ids": img.diffIDs()},
		"history": []any{map[string]any{"created_by": "recipe"}},
	}
	raw, _ := json.Marshal(document)
	return raw
}

func (img *fakeImg) inspectDocument() []byte {
	if img.rawInspect != nil {
		return img.rawInspect
	}
	config := map[string]any{"Env": img.env, "Cmd": img.cmd, "Labels": img.labels}
	if img.volumes != nil {
		config["Volumes"] = img.volumes
	}
	raw, _ := json.Marshal([]any{map[string]any{"Id": img.id, "Os": img.os, "Architecture": img.arch, "Config": config}})
	return raw
}

// saveArchive is `docker image save`: manifest.json, the configuration and
// every layer as a blob (gzip when gzipLayers).
func (img *fakeImg) saveArchive() []byte {
	config := img.configDocument()
	configName := "blobs/sha256/" + testSHA(config)
	var layerNames []string
	entries := []tarEntry{fileEntry("oci-layout", `{"imageLayoutVersion":"1.0.0"}`)}
	for _, layer := range img.layers {
		blob := layer
		if img.gzipLayers {
			blob = gzipBytes(layer)
		}
		name := "blobs/sha256/" + testSHA(blob)
		layerNames = append(layerNames, name)
		entries = append(entries, fileEntry(name, string(blob)))
	}
	manifest, _ := json.Marshal([]any{map[string]any{"Config": configName, "Layers": layerNames}})
	if img.rawManifest != nil {
		manifest = img.rawManifest
	}
	entries = append(entries, fileEntry(configName, string(config)), fileEntry("manifest.json", string(manifest)))
	return buildTar(entries)
}

type fakeCtr struct {
	id      string
	name    string
	image   string
	labels  map[string]string
	args    []string
	env     []string
	running bool
	removed bool
}

// fakeEngine is the in-memory engine.
type fakeEngine struct {
	mutex      sync.Mutex
	engineID   string
	archName   string // as `docker info` reports it: aarch64 or x86_64
	osType     string
	images     map[string]*fakeImg
	containers map[string]*fakeCtr
	calls      [][]string
	injectEnv  []string // added to every created container (engine proxy)
	nonePlugin bool     // `docker buildx version` fails
	buildImage *fakeImg // the image `buildx build` produces
	buildFail  bool
	rmImageErr error
	saveCut    int // truncate the save stream to this many bytes when > 0
	saveErr    error
	execExit   int
	execOutput string
	execHang   bool
	counter    int
	buildArgs  [][]string
	progress   string
	infoFail   bool
	lsOut      string   // replaces the image ls output
	argLabels  []string // label keys the last build arguments put on buildImage
	// filterMisses makes a label-filtered listing skip every image, as the
	// containerd store does for an image whose configuration it failed to read.
	filterMisses    bool
	lsUnfilteredErr error // fails the unfiltered image listing only
	// contextListing is the build context's file list, read during the build.
	contextListing []string
	// Failure injection, all zero by default.
	fail        map[string]error // keyed by the first one or two docker arguments
	createOut   string           // replaces the create output
	inspectOut  []byte           // replaces the container inspect output
	status      string           // the container status once attached
	neverStart  bool             // attach does not start the container
	infoOut     string           // replaces the docker info output
	attachHang  bool             // the attach client ignores its closed stdin
	attachErr   error
	keepAfterRm bool // rm succeeds, but the container stays
	rmMissing   bool // rm reports no such container
	// containerImage replaces the image ID a created container reports.
	containerImage string
	// engineAfterCreate replaces the engine ID docker info reports once a
	// container exists: the daemon behind the endpoint changed.
	engineAfterCreate string
	// healthcheckKept makes a created container keep the image healthcheck.
	healthcheckKept bool
	// createErr is returned by create after the container was made: the
	// create outcome was lost.
	createErr error
	// nameLabel replaces the probe label of every created container.
	nameLabel string
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		engineID: testEngineID, archName: "aarch64", osType: "linux",
		images: map[string]*fakeImg{}, containers: map[string]*fakeCtr{},
		execOutput: fmt.Sprintf("dsh=%s\nnode=v%s\ngit=git version %s\n", agentimage.DshVersion, agentimage.NodeVersion, agentimage.GitVersion),
	}
}

func (engine *fakeEngine) add(img *fakeImg) *fakeImg {
	engine.mutex.Lock()
	defer engine.mutex.Unlock()
	engine.images[img.id] = img
	return img
}

func (engine *fakeEngine) record(args []string) {
	engine.mutex.Lock()
	defer engine.mutex.Unlock()
	engine.calls = append(engine.calls, append([]string(nil), args...))
}

func (engine *fakeEngine) callsWith(verb string) [][]string {
	engine.mutex.Lock()
	defer engine.mutex.Unlock()
	var out [][]string
	for _, call := range engine.calls {
		if call[0] == verb {
			out = append(out, call)
		}
	}
	return out
}

func (engine *fakeEngine) liveContainers() int {
	engine.mutex.Lock()
	defer engine.mutex.Unlock()
	count := 0
	for _, container := range engine.containers {
		if !container.removed {
			count++
		}
	}
	return count
}

func fakeNoSuch(identity string) error {
	return &containerDockerError{Args: []string{"inspect", identity}, Stderr: "Error: No such object: " + identity, Err: errors.New("exit status 1")}
}

func fakeNoSuchImage(identity string) error {
	return &containerDockerError{Args: []string{"image", "inspect", identity}, Stderr: "Error response from daemon: No such image: " + identity, Err: errors.New("exit status 1")}
}

func (engine *fakeEngine) newEngine() *imageEngine {
	return &imageEngine{
		commands: &containerCommands{command: engine.run, attach: engine.attach},
		stream:   engine.streamCommand,
		close:    func() {},
	}
}

func (engine *fakeEngine) run(_ context.Context, args []string) ([]byte, error) {
	engine.record(args)
	engine.mutex.Lock()
	defer engine.mutex.Unlock()
	if err := engine.fail[args[0]]; err != nil {
		return nil, err
	}
	if len(args) > 1 {
		if err := engine.fail[args[0]+" "+args[1]]; err != nil {
			return nil, err
		}
	}
	switch {
	case args[0] == "info":
		if engine.infoFail {
			return nil, errors.New("daemon down")
		}
		engineID := engine.engineID
		if engine.engineAfterCreate != "" && len(engine.containers) != 0 {
			engineID = engine.engineAfterCreate
		}
		switch args[2] {
		case imageInfoFormat:
			if engine.infoOut != "" {
				return []byte(engine.infoOut), nil
			}
			return []byte(engineID + " " + engine.osType + " " + engine.archName + "\n"), nil
		case "{{.Architecture}}":
			return []byte(engine.archName + "\n"), nil
		}
		return []byte(engine.engineID + "\n"), nil
	case args[0] == "buildx" && args[1] == "version":
		if engine.nonePlugin {
			return nil, errors.New("buildx missing")
		}
		return []byte("buildx"), nil
	case args[0] == "image" && args[1] == "inspect":
		img, found := engine.images[args[2]]
		if !found {
			return nil, fakeNoSuchImage(args[2])
		}
		return img.inspectDocument(), nil
	case args[0] == "image" && args[1] == "ls" && engine.lsOut != "":
		return []byte(engine.lsOut), nil
	case args[0] == "image" && args[1] == "ls":
		all := slices.Contains(args[2:], "-a")
		var filters []string
		for index, arg := range args {
			if arg == "--filter" {
				filters = append(filters, strings.TrimPrefix(args[index+1], "label="))
			}
		}
		if len(filters) == 0 && engine.lsUnfilteredErr != nil {
			return nil, engine.lsUnfilteredErr
		}
		ids := make([]string, 0, len(engine.images))
		for id, img := range engine.images {
			matches := all || !img.untagged
			for _, filter := range filters {
				key, value, _ := strings.Cut(filter, "=")
				matches = matches && img.labels[key] == value && !engine.filterMisses
			}
			if matches {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		return []byte(strings.Join(ids, "\n") + "\n"), nil
	case args[0] == "image" && args[1] == "rm":
		if engine.rmImageErr != nil {
			return nil, engine.rmImageErr
		}
		delete(engine.images, args[len(args)-1])
		return nil, nil
	case args[0] == "create":
		return engine.create(args)
	case args[0] == "inspect":
		container, found := engine.lookup(args[1])
		if !found || container.removed {
			return nil, fakeNoSuch(args[1])
		}
		if engine.inspectOut != nil && container.running {
			return engine.inspectOut, nil
		}
		return engine.containerDocument(container), nil
	case args[0] == "rm":
		container, found := engine.lookup(args[len(args)-1])
		if !found {
			return nil, fakeNoSuch(args[len(args)-1])
		}
		if engine.rmMissing {
			container.removed = true
			return nil, &containerDockerError{Args: args, Stderr: "Error response from daemon: No such container: " + container.id, Err: errors.New("exit status 1")}
		}
		container.removed = !engine.keepAfterRm
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected docker command %v", args)
}

// lookup finds a container by ID or by name, as docker does.
func (engine *fakeEngine) lookup(identity string) (*fakeCtr, bool) {
	if container, found := engine.containers[identity]; found {
		return container, true
	}
	for _, container := range engine.containers {
		if container.name == identity && !container.removed {
			return container, true
		}
	}
	return nil, false
}

func (engine *fakeEngine) create(args []string) ([]byte, error) {
	imageID := args[len(args)-5]
	image := engine.images[imageID]
	engine.counter++
	identity := fmt.Sprintf("%064x", engine.counter)
	container := &fakeCtr{id: identity, image: imageID, labels: map[string]string{}, args: append([]string(nil), args...)}
	for index := 0; index+1 < len(args); index++ {
		switch args[index] {
		case "--name":
			container.name = args[index+1]
		case "--label":
			key, value, _ := strings.Cut(args[index+1], "=")
			container.labels[key] = value
		}
	}
	if engine.nameLabel != "" {
		container.labels[imageProbeLabel] = engine.nameLabel
	}
	if engine.containerImage != "" {
		container.image = engine.containerImage
	}
	if image != nil {
		container.env = append(append([]string(nil), image.env...), engine.injectEnv...)
	}
	engine.containers[identity] = container
	if engine.createErr != nil {
		return nil, engine.createErr
	}
	if engine.createOut != "" {
		return []byte(engine.createOut), nil
	}
	return []byte(identity + "\n"), nil
}

func (engine *fakeEngine) containerDocument(container *fakeCtr) []byte {
	healthcheck := any(map[string]any{"Test": []string{"CMD-SHELL", "touch /tmp/marker"}})
	for _, arg := range container.args {
		if arg == "--no-healthcheck" && !engine.healthcheckKept {
			healthcheck = map[string]any{"Test": []string{"NONE"}}
		}
	}
	document := []any{map[string]any{
		"Id": container.id, "Name": "/" + container.name, "Image": container.image,
		"Config": map[string]any{"User": "0:0", "Env": container.env, "Healthcheck": healthcheck, "Labels": container.labels},
		"State":  map[string]any{"Running": container.running, "Status": engine.containerStatus(container)},
	}}
	raw, _ := json.Marshal(document)
	return raw
}

func (engine *fakeEngine) containerStatus(container *fakeCtr) string {
	if engine.status != "" && engine.neverStart {
		return engine.status
	}
	return map[bool]string{true: "running", false: "created"}[container.running]
}

func (engine *fakeEngine) attach(ctx context.Context, containerID string, readEnd *os.File) (containerAttachProcess, error) {
	engine.mutex.Lock()
	if engine.attachErr != nil {
		engine.mutex.Unlock()
		return nil, engine.attachErr
	}
	if container, found := engine.containers[containerID]; found && !engine.neverStart {
		container.running = true
	}
	engine.mutex.Unlock()
	process := &fakeAttachProcess{done: make(chan struct{}), hang: engine.attachHang}
	go func() {
		_, _ = io.Copy(io.Discard, readEnd)
		if !process.hang {
			process.close()
		}
	}()
	_ = ctx
	return process, nil
}

// fakeAttachProcess ends when its stdin pipe closes, like the attach client.
type fakeAttachProcess struct {
	done chan struct{}
	hang bool
	once sync.Once
}

func (process *fakeAttachProcess) close()      { process.once.Do(func() { close(process.done) }) }
func (process *fakeAttachProcess) Wait() error { <-process.done; return nil }
func (process *fakeAttachProcess) Kill() error { process.close(); return nil }

func (engine *fakeEngine) streamCommand(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) error {
	engine.record(args)
	switch {
	case args[0] == "image" && args[1] == "save":
		engine.mutex.Lock()
		img, saveCut, saveErr := engine.images[args[2]], engine.saveCut, engine.saveErr
		engine.mutex.Unlock()
		raw := img.saveArchive()
		if saveCut > 0 {
			raw = raw[:min(saveCut, len(raw))]
		}
		if _, err := stdout.Write(raw); err != nil {
			return err
		}
		return saveErr
	case args[0] == "exec":
		engine.mutex.Lock()
		hang, exit, output := engine.execHang, engine.execExit, engine.execOutput
		engine.mutex.Unlock()
		if hang {
			<-ctx.Done()
			return ctx.Err()
		}
		if exit != 0 {
			return &fakeExit{code: exit}
		}
		_, err := io.WriteString(stdout, output)
		return err
	case args[0] == "buildx" && args[1] == "build":
		return engine.build(args, stderr)
	}
	return fmt.Errorf("unexpected streamed docker command %v", args)
}

type fakeExit struct{ code int }

func (exit *fakeExit) Error() string { return fmt.Sprintf("exit status %d", exit.code) }
func (exit *fakeExit) ExitCode() int { return exit.code }

func (engine *fakeEngine) build(args []string, stderr io.Writer) error {
	engine.mutex.Lock()
	defer engine.mutex.Unlock()
	engine.buildArgs = append(engine.buildArgs, append([]string(nil), args...))
	engine.contextListing = nil
	_ = filepath.WalkDir(args[len(args)-1], func(path string, entry os.DirEntry, _ error) error {
		if entry != nil && !entry.IsDir() {
			relative, _ := filepath.Rel(args[len(args)-1], path)
			engine.contextListing = append(engine.contextListing, filepath.ToSlash(relative))
		}
		return nil
	})
	if stderr != nil && engine.progress != "" {
		_, _ = io.WriteString(stderr, engine.progress)
	}
	if engine.buildFail {
		return errors.New("build failed")
	}
	iid := ""
	for index, arg := range args {
		if arg == "--iidfile" {
			iid = args[index+1]
		}
	}
	// The image carries exactly the labels the build arguments name.
	if engine.buildImage.labels == nil {
		engine.buildImage.labels = map[string]string{}
	}
	// A reused buildImage keeps only labels a test set, not an earlier
	// build's: those are rebuilt from this build's arguments.
	for _, key := range engine.argLabels {
		delete(engine.buildImage.labels, key)
	}
	engine.argLabels = nil
	for index, arg := range args {
		if arg == "--label" {
			key, value, _ := strings.Cut(args[index+1], "=")
			engine.buildImage.labels[key] = value
			engine.argLabels = append(engine.argLabels, key)
		}
	}
	engine.images[engine.buildImage.id] = engine.buildImage
	return os.WriteFile(iid, []byte(engine.buildImage.id), 0o600)
}

// newTestService is an ImageService on this engine, with receipts below the
// test's own directory.
func newTestService(t *testing.T, engine *fakeEngine, credentials credentialSnapshot) (*ImageService, string) {
	t.Helper()
	// The receipt root is created private, as the production root is.
	root := filepath.Join(t.TempDir(), "image-receipts")
	config := t.TempDir() + "/wb.yaml"
	return &ImageService{deps: imageDeps{
		openEngine:      func(context.Context) (*imageEngine, error) { return engine.newEngine(), nil },
		loadCredentials: func() (credentialSnapshot, error) { return credentials, nil },
		configuredImage: func() (string, error) { return "", errors.New("agents.execution.image is not configured") },
		receiptRoot:     func() (string, error) { return root, nil },
		configPath:      func() string { return config },
		revision:        func() string { return "test-revision" },
		probeLifetime:   2 * time.Second,
		probeMargin:     5 * time.Second,
		probeReap:       time.Second,
	}}, root
}

func goodID(char string) string { return "sha256:" + strings.Repeat(char, 64) }

// testReceipt is a complete passing receipt for testEngineID.
func testReceipt(imageID, architecture, recipe, fingerprint string) imageReceipt {
	return imageReceipt{
		ImageID: imageID, EngineID: testEngineID, OS: "linux", Architecture: architecture,
		RecipeDigest: recipe, Contract: agentimage.ContractRevision, InventoryDigest: strings.Repeat("0", 64),
		WBRevision: "test-revision", Result: imageReceiptResultPass, Time: "2026-12-18T00:00:00Z", CredentialFingerprint: fingerprint,
	}
}
