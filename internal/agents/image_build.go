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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
	"github.com/sneat-dev/wb/internal/filewrite"
	"gopkg.in/yaml.v3"
)

// This file is `wb agent image build` (agent-container-image REQ: build-command
// and REQ: recipe-keyless-inputs): the recipe is materialized from the embedded
// files into a fresh private directory, built for the engine's native platform
// through the isolated client, verified, and only then reported.

const (
	imageBuildWorkPrefix  = "wb-agent-image-build-"
	imageRecipeDigestFile = "recipe-digest"
	maxBuildProgressLine  = 8 << 20
	imageSourceURL        = "https://github.com/sneat-dev/wb"
)

// ImageBuildResult is the outcome of one build. Every string in it is fixed by
// WB or computed by WB.
type ImageBuildResult struct {
	ImageID              string   `json:"image_id,omitempty"`
	Platform             string   `json:"platform,omitempty"`
	RecipeDigest         string   `json:"recipe_digest"`
	Contract             string   `json:"contract"`
	WBRevision           string   `json:"wb_revision"`
	ManifestSHA256       string   `json:"manifest_sha256,omitempty"`
	Findings             []string `json:"findings"`
	Applied              bool     `json:"applied,omitempty"`
	Backup               string   `json:"backup,omitempty"`
	RejectedImageRemoved *bool    `json:"rejected_image_removed,omitempty"`
	// ExistingImages are the images of this recipe already on the engine when
	// nothing was built because of them; Reused marks an --apply that verified
	// and applied the one that existed instead of building.
	ExistingImages []string `json:"existing_images,omitempty"`
	Reused         bool     `json:"reused,omitempty"`
}

// Build builds and verifies the image. progress receives only the recipe's own
// step names and their status. With apply, a verified image's ID is written to
// the user's wb.yaml.
func (service *ImageService) Build(ctx context.Context, apply bool, progress io.Writer) (ImageBuildResult, error) {
	result := ImageBuildResult{RecipeDigest: agentimage.RecipeDigest, Contract: agentimage.ContractRevision, WBRevision: service.deps.revision(), Findings: []string{}}
	if imageRecipeDigest() != agentimage.RecipeDigest {
		result.Findings = []string{"recipe.digest-mismatch"}
		return result, nil
	}
	engine, err := service.deps.openEngine(ctx)
	if err != nil {
		result.Findings = []string{"engine.unavailable"}
		return result, nil
	}
	defer engine.close()
	facts, err := readImageEngine(ctx, engine)
	if err != nil {
		result.Findings = []string{err.Error()}
		return result, nil
	}
	if _, err := engine.commands.command(ctx, []string{"buildx", "version"}); err != nil {
		result.Findings = []string{"engine.buildkit-missing"}
		return result, nil
	}
	// The credential snapshot is a precondition of verification; without it
	// the build could only be rejected, so nothing is built.
	if _, credentialErr := service.deps.loadCredentials(); credentialErr != nil {
		result.Findings = []string{credentialFinding(credentialErr)}
		return result, nil
	}
	// One build at a time per engine, from before the recipe's image list
	// until the rejected image is removed or --apply has written, so no other
	// WB build of this recipe starts between the list and the build.
	unlock, lockErr := service.lockBuild(ctx, facts.ID)
	if lockErr != nil {
		result.Findings = []string{"build.lock-unavailable"}
		return result, nil
	}
	defer unlock()
	result.Platform = "linux/" + facts.Architecture
	existing, listErr := listRecipeImages(ctx, engine)
	if listErr != nil {
		result.Findings = []string{"build.list-failed"}
		return result, nil
	}
	if len(existing) != 0 {
		return service.useExistingImage(ctx, engine, facts.ID, apply, result, existing)
	}
	// The label filter can silently skip an image whose configuration the
	// engine failed to read, so every image ID present before the build is
	// also recorded, unfiltered: only an ID absent from it is the build's own.
	before, listErr := listImageIDs(ctx, engine)
	if listErr != nil {
		result.Findings = []string{"build.list-failed"}
		return result, nil
	}
	imageID, err := service.buildRecipe(ctx, engine, result, progress)
	if err != nil {
		result.Findings = []string{err.Error()}
		return result, nil
	}
	// Verification runs only on the engine that built the image.
	verified := service.verifyOn(ctx, engine, imageID, facts.ID, ImageVerifyResult{RecipeDigest: result.RecipeDigest, Contract: result.Contract, Findings: []string{}})
	if verified.Status != ImageStatusCurrent {
		result.Findings = append([]string{"verify." + verified.Status}, verified.Findings...)
		// An image the engine already held (hidden from the label filter) is
		// not the build's own and is kept; any other is new.
		if before[imageID] {
			kept := false
			result.RejectedImageRemoved = &kept
			result.ExistingImages = []string{imageID}
			result.Findings = append(result.Findings, "build.kept-preexisting")
			return result, nil
		}
		removed := removeRejectedImage(engine, facts.ID, imageID)
		result.RejectedImageRemoved = &removed
		if !removed {
			result.Findings = append(result.Findings, "build.remove-failed")
		}
		return result, nil
	}
	result.ImageID = verified.ImageID
	result.ManifestSHA256 = verified.ManifestSHA256
	if apply {
		return service.applyImage(ctx, result)
	}
	return result, nil
}

// credentialFinding is the finding verify reports for a credential snapshot
// that cannot be loaded.
func credentialFinding(err error) string {
	if unresolved := (*unresolvedCredentialError)(nil); errors.As(err, &unresolved) {
		return unresolved.finding()
	}
	return "credential.config"
}

// imageBuildLockSuffix names the per-engine build lock beside the engine's
// receipt directory. It is not the receipt directory's own lock, which verify
// takes inside a build.
const imageBuildLockSuffix = ".build.lock"

// lockBuild takes the exclusive build lock of one engine, waiting while another
// build holds it. The returned function releases it.
func (service *ImageService) lockBuild(ctx context.Context, engineID string) (func(), error) {
	store, err := service.store()
	if err == nil {
		err = store.privateDir(store.root)
	}
	path := filepath.Join(store.root, engineID+imageBuildLockSuffix)
	var file *os.File
	if err == nil {
		file, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	}
	if err == nil {
		err = store.checkPrivate(path, false)
	}
	if err == nil {
		err = waitForLock(ctx, file, store.lock)
	}
	if err != nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, err
	}
	return func() { _ = unlockFile(file); _ = file.Close() }, nil
}

// The labels every WB image carries with its recipe digest and contract.
const (
	imageRecipeLabel   = "dev.wb.agents.image.recipe"
	imageContractLabel = "dev.wb.agents.image.contract"
)

// listImageIDs lists the IDs of every image on the engine, unfiltered. The -a
// flag is required: Docker CLI 29 hides untagged images from the plain listing.
func listImageIDs(ctx context.Context, engine *imageEngine) (map[string]bool, error) {
	raw, err := engine.commands.command(ctx, []string{"image", "ls", "-a", "-q", "--no-trunc"})
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, id := range strings.Fields(string(raw)) {
		ids[id] = true
	}
	return ids, nil
}

// listRecipeImages lists the IDs of the images on the engine built from this
// recipe. The -a flag is required: Docker CLI 29 hides untagged images, which
// every WB image is, from the plain listing.
func listRecipeImages(ctx context.Context, engine *imageEngine) ([]string, error) {
	raw, err := engine.commands.command(ctx, []string{
		"image", "ls", "-a", "-q", "--no-trunc",
		"--filter", "label=" + imageRecipeLabel + "=" + agentimage.RecipeDigest,
		"--filter", "label=" + imageContractLabel + "=" + agentimage.ContractRevision,
	})
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(raw))
	for _, id := range ids {
		if !validContainerImageID(id) {
			return nil, errors.New("unexpected image list")
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// useExistingImage is the build when an image of this recipe is already on the
// engine: one image per recipe per engine, so nothing is built and nothing is
// removed. Only --apply with exactly one such image goes on, to verify it as
// `wb agent image verify` would and apply it; anything else reports the IDs
// (the command prints the remove hint).
func (service *ImageService) useExistingImage(ctx context.Context, engine *imageEngine, engineID string, apply bool, result ImageBuildResult, existing []string) (ImageBuildResult, error) {
	result.ExistingImages = existing
	if !apply || len(existing) != 1 {
		result.Findings = []string{"build.exists"}
		return result, nil
	}
	verified := service.verifyOn(ctx, engine, existing[0], engineID, ImageVerifyResult{RecipeDigest: result.RecipeDigest, Contract: result.Contract, Findings: []string{}})
	if verified.Status != ImageStatusCurrent {
		result.Findings = append([]string{"verify." + verified.Status}, verified.Findings...)
		return result, nil
	}
	result.ImageID = verified.ImageID
	result.ManifestSHA256 = verified.ManifestSHA256
	result.ExistingImages = nil
	result.Reused = true
	return service.applyImage(ctx, result)
}

// applyImage writes the verified image's ID to wb.yaml.
func (service *ImageService) applyImage(ctx context.Context, result ImageBuildResult) (ImageBuildResult, error) {
	backup, err := rewriteExecutionImage(ctx, service.deps.configPath(), result.ImageID, time.Now)
	if err != nil {
		return result, err
	}
	result.Applied = true
	result.Backup = backup
	return result, nil
}

// removeRejectedImage removes an image that failed verification and proves it
// gone from the engine that built it. engineID is the ID the build read before
// it started. It is confirmed before the remove, so another engine never
// receives one (it may hold the same image ID), and again once absence is
// observed, so a missing image on another engine is never taken as removal.
// It runs on its own bounded context, so a cancelled build still removes what
// it built.
func removeRejectedImage(engine *imageEngine, engineID, imageID string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), containerCleanupTimeout)
	defer cancel()
	if !engineStillIs(ctx, engine, engineID) {
		return false
	}
	_, removeErr := engine.commands.command(ctx, []string{"image", "rm", "--no-prune", imageID})
	_, inspectErr := engine.commands.command(ctx, []string{"image", "inspect", imageID})
	return (removeErr == nil || containerNoSuchImage(removeErr, imageID)) && containerNoSuchImage(inspectErr, imageID) &&
		engineStillIs(ctx, engine, engineID)
}

// buildRecipe runs the one docker buildx build and returns the image ID.
func (service *ImageService) buildRecipe(ctx context.Context, engine *imageEngine, result ImageBuildResult, progress io.Writer) (string, error) {
	workDir, err := os.MkdirTemp("", imageBuildWorkPrefix)
	if err != nil {
		return "", errors.New("build.context")
	}
	defer func() { _ = os.RemoveAll(workDir) }()
	contextDir := filepath.Join(workDir, "context")
	if err := materializeRecipe(contextDir); err != nil {
		return "", errors.New("build.context")
	}
	iidFile := filepath.Join(workDir, "iid")
	args := []string{
		"buildx", "build", "--platform", result.Platform, "--progress", "rawjson", "--iidfile", iidFile,
		"--label", imageContractLabel + "=" + result.Contract,
		"--label", imageRecipeLabel + "=" + result.RecipeDigest,
		"--label", "org.opencontainers.image.source=" + imageSourceURL,
		"--label", "org.opencontainers.image.revision=" + result.WBRevision,
		contextDir,
	}
	reporter := newBuildProgress(progress, agentimage.Steps())
	if err := engine.stream(ctx, args, nil, io.Discard, reporter); err != nil {
		return "", errors.New("build.failed")
	}
	raw, err := os.ReadFile(iidFile)
	imageID := strings.TrimSpace(string(raw))
	if err != nil || !validContainerImageID(imageID) {
		return "", errors.New("build.no-image-id")
	}
	return imageID, nil
}

// imageRecipeDigest recomputes the digest of the embedded recipe; a build
// refuses to run when it differs from the constant, a seam for the test.
var imageRecipeDigest = agentimage.Digest

// imageRecipeFiles is the recipe source, a seam for the failure tests.
var imageRecipeFiles = agentimage.Files

// materializeRecipe writes the embedded recipe files, and the recipe digest the
// manifest records, into a fresh directory. It reads nothing else.
func materializeRecipe(directory string) error {
	for _, file := range imageRecipeFiles() {
		target := filepath.Join(directory, filepath.FromSlash(file.Path))
		err := os.MkdirAll(filepath.Dir(target), 0o700)
		if err == nil {
			err = os.WriteFile(target, file.Content, 0o600)
		}
		if err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(directory, imageRecipeDigestFile), []byte(agentimage.RecipeDigest+"\n"), 0o600)
}

var buildStepName = regexp.MustCompile(`^\[(?:[^\]]*\s)?(\d+)/(\d+)\]`)

// buildProgress turns BuildKit's raw JSON progress into one line per recipe
// step. The raw stream, which includes text from package install scripts, is
// parsed and dropped.
type buildProgress struct {
	out     io.Writer
	steps   []string
	pending []byte
	state   map[string]string
}

func newBuildProgress(out io.Writer, steps []string) *buildProgress {
	return &buildProgress{out: out, steps: steps, state: map[string]string{}}
}

func (progress *buildProgress) Write(data []byte) (int, error) {
	progress.pending = append(progress.pending, data...)
	for {
		index := bytes.IndexByte(progress.pending, '\n')
		if index < 0 {
			break
		}
		progress.line(progress.pending[:index])
		progress.pending = progress.pending[index+1:]
	}
	if len(progress.pending) > maxBuildProgressLine {
		progress.pending = nil
	}
	return len(data), nil
}

func (progress *buildProgress) line(raw []byte) {
	var status struct {
		Vertexes []struct {
			Digest    string  `json:"digest"`
			Name      string  `json:"name"`
			Started   *string `json:"started"`
			Completed *string `json:"completed"`
			Error     string  `json:"error"`
		} `json:"vertexes"`
	}
	if progress.out == nil || json.Unmarshal(raw, &status) != nil {
		return
	}
	for _, vertex := range status.Vertexes {
		match := buildStepName.FindStringSubmatch(vertex.Name)
		if match == nil {
			continue
		}
		number, _ := strconv.Atoi(match[1])
		if number < 1 || number > len(progress.steps) {
			continue
		}
		next := "running"
		switch {
		case vertex.Error != "":
			next = "failed"
		case vertex.Completed != nil:
			next = "done"
		case vertex.Started == nil:
			continue
		}
		if progress.state[vertex.Digest] == next {
			continue
		}
		progress.state[vertex.Digest] = next
		_, _ = fmt.Fprintf(progress.out, "step %d/%d %s: %s\n", number, len(progress.steps), progress.steps[number-1], next)
	}
}

// rewriteExecutionImage rewrites only agents.execution.image in wb.yaml, after
// copying the file to a timestamped backup beside it. Concurrent applies are
// serialized by an exclusive lock on wb.yaml itself; the file is read through
// the locked descriptor, and the rewrite is refused when wb.yaml changed after
// that read (another apply or an editor replaced it). Temporary and backup
// files get unique names. Any failure leaves wb.yaml untouched.
func rewriteExecutionImage(ctx context.Context, configPath, imageID string, now func() time.Time) (string, error) {
	file, err := os.Open(configPath)
	if err != nil {
		return "", fmt.Errorf("read wb.yaml: %w", err)
	}
	defer func() { _ = file.Close() }()
	lockCtx, cancel := context.WithTimeout(ctx, containerCleanupTimeout)
	defer cancel()
	if err := waitForLock(lockCtx, file, nil); err != nil {
		return "", fmt.Errorf("lock wb.yaml: %w; nothing was changed", err)
	}
	defer func() { _ = unlockFile(file) }()
	info, err := file.Stat()
	var raw []byte
	if err == nil {
		raw, err = io.ReadAll(file)
	}
	if err != nil {
		return "", fmt.Errorf("read wb.yaml: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil || len(document.Content) == 0 {
		return "", errors.New("wb.yaml is not valid YAML; nothing was changed")
	}
	node := document.Content[0]
	for _, key := range []string{"agents", "execution", "image"} {
		node = yamlChild(node, key)
		if node == nil {
			return "", errors.New("wb.yaml has no agents.execution.image to rewrite; add the agents.execution block first, nothing was changed")
		}
	}
	lines := strings.SplitAfter(string(raw), "\n")
	line := []rune(lines[node.Line-1])
	start := node.Column - 1
	token := node.Value
	switch node.Style {
	case 0:
	case yaml.DoubleQuotedStyle:
		token = `"` + node.Value + `"`
	case yaml.SingleQuotedStyle:
		token = "'" + node.Value + "'"
	default:
		return "", errors.New("wb.yaml image uses a multi-line scalar; nothing was changed")
	}
	if start < 0 || start+len([]rune(token)) > len(line) || string(line[start:start+len([]rune(token))]) != token {
		return "", errors.New("wb.yaml image value cannot be located exactly; nothing was changed")
	}
	lines[node.Line-1] = string(line[:start]) + imageID + string(line[start+len([]rune(token)):])
	directory, base := filepath.Dir(configPath), filepath.Base(configPath)
	var written []string
	for _, file := range []struct {
		pattern string
		content []byte
	}{
		{base + ".bak-" + now().UTC().Format("20060102T150405Z") + "-*", raw},
		{"." + base + ".tmp-*", []byte(strings.Join(lines, ""))},
	} {
		path, err := writeUniqueFile(directory, file.pattern, file.content, info.Mode().Perm(), nil)
		if err != nil {
			return "", fmt.Errorf("write the wb.yaml backup and its replacement: %w; nothing was changed", err)
		}
		written = append(written, path)
	}
	backup, temporary := written[0], written[1]
	defer func() { _ = os.Remove(temporary) }()
	current, err := os.ReadFile(configPath)
	if err == nil && !bytes.Equal(current, raw) {
		err = errors.New("wb.yaml changed while the image was being applied; rerun with --apply")
	}
	if err == nil {
		err = filewrite.Rename(temporary, configPath, nil)
	}
	if err != nil {
		return "", fmt.Errorf("write wb.yaml: %w; nothing was changed", err)
	}
	return backup, nil
}

// writeUniqueFile writes content to a new file with a unique name made from
// pattern (as os.CreateTemp does) and the given mode, and returns its path. A
// partly written file is removed.
func writeUniqueFile(directory, pattern string, content []byte, mode os.FileMode, inject *filewrite.Injector) (string, error) {
	path, err := filewrite.CreateScratch(directory, pattern, mode, content, inject)
	if err != nil && path != "" {
		_ = os.Remove(path)
	}
	if err != nil {
		return "", err
	}
	return path, nil
}

// waitForLock takes an exclusive lock on file, waiting while another process
// holds it, until ctx ends. A nil lock selects the platform lock.
func waitForLock(ctx context.Context, file *os.File, lock func(*os.File) error) error {
	if lock == nil {
		lock = lockFile
	}
	for {
		err := lock(file)
		if err == nil || !isLockBusy(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(imageReceiptLockPoll):
		}
	}
}

// yamlChild returns the value of key in a mapping node, or nil.
func yamlChild(node *yaml.Node, key string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Value == key {
			return node.Content[index+1]
		}
	}
	return nil
}
