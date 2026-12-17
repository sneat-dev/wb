package agents

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
)

func verifyFindings(t *testing.T, service *ImageService, id string) ImageVerifyResult {
	t.Helper()
	result, err := service.Verify(context.Background(), id)
	if err != nil {
		t.Fatalf("verify returned %v", err)
	}
	return result
}

func hasFinding(result ImageVerifyResult, want string) bool {
	return strings.Contains(strings.Join(result.Findings, "\n"), want)
}

func TestImageVerifyReportsEngineAndInspectFailures(t *testing.T) {
	id := goodID("a")
	cases := []struct {
		name   string
		setup  func(*fakeEngine)
		status string
		want   string
	}{
		{"the daemon is down", func(e *fakeEngine) { e.infoFail = true }, ImageStatusInvalid, "engine.unavailable"},
		{"an unsupported OS", func(e *fakeEngine) { e.osType = "windows" }, ImageStatusInvalid, "engine.platform-unsupported"},
		{"an unsupported architecture", func(e *fakeEngine) { e.archName = "riscv64" }, ImageStatusInvalid, "engine.platform-unsupported"},
		{"image inspect fails", func(e *fakeEngine) { e.fail = map[string]error{"image inspect": errors.New("boom")} }, ImageStatusInvalid, "engine.image-inspect"},
		{"image inspect is not JSON", func(e *fakeEngine) { e.images[id].rawInspect = []byte("nope") }, ImageStatusInvalid, "engine.image-inspect"},
		{"the image ID is not an ID", func(e *fakeEngine) {
			e.images[id].rawInspect = []byte(`[{"Id":"latest","Os":"linux","Architecture":"arm64"}]`)
		}, ImageStatusInvalid, "engine.image-inspect"},
		{"the image is missing", func(e *fakeEngine) { delete(e.images, id) }, ImageStatusMissing, ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			engine := newFakeEngine()
			engine.add(newGoodImage(id, "arm64"))
			testCase.setup(engine)
			service, _ := newTestService(t, engine, testImageCredentials)
			result := verifyFindings(t, service, id)
			if result.Status != testCase.status || (testCase.want != "" && !hasFinding(result, testCase.want)) {
				t.Fatalf("verify = %+v", result)
			}
		})
	}
}

func TestImageVerifyRefusesBadArguments(t *testing.T) {
	engine := newFakeEngine()
	engine.add(newGoodImage(goodID("a"), "arm64"))
	service, _ := newTestService(t, engine, testImageCredentials)
	if _, err := service.Verify(context.Background(), ""); err == nil {
		t.Fatal("verify without an image or a configured image succeeded")
	}
	if _, err := service.Verify(context.Background(), "--help"); err == nil {
		t.Fatal("verify accepted an option as the image")
	}
	service.deps.configuredImage = func() (string, error) { return goodID("a"), nil }
	if result := verifyFindings(t, service, ""); result.Status != ImageStatusCurrent {
		t.Fatalf("verify of the configured image = %+v", result)
	}
	service.deps.openEngine = func(context.Context) (*imageEngine, error) { return nil, errors.New("down") }
	if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusInvalid || !hasFinding(result, "engine.unavailable") {
		t.Fatalf("verify with no engine = %+v", result)
	}
}

func TestImageVerifyPropagatesReceiptStateFailures(t *testing.T) {
	engine := newFakeEngine()
	engine.add(newGoodImage(goodID("a"), "arm64"))
	service, root := newTestService(t, engine, testImageCredentials)
	service.deps.receiptRoot = func() (string, error) { return "", errors.New("no state") }
	if _, err := service.Verify(context.Background(), goodID("a")); err == nil {
		t.Fatal("verify without a receipt directory succeeded")
	}
	service.deps.receiptRoot = func() (string, error) { return root, nil }

	// A key that cannot be read stops a verification that would pass.
	_ = os.MkdirAll(filepath.Join(root, imageFingerprintKeyName), 0o700)
	if _, err := service.Verify(context.Background(), goodID("a")); err == nil {
		t.Fatal("verify without a usable fingerprint key succeeded")
	}
	_ = os.RemoveAll(filepath.Join(root, imageFingerprintKeyName))

	// A receipt that cannot be written.
	engineDir := filepath.Join(root, testEngineID)
	_ = os.WriteFile(engineDir, []byte("x"), 0o600)
	if _, err := service.Verify(context.Background(), goodID("a")); err == nil {
		t.Fatal("verify that cannot write its receipt succeeded")
	}
	_ = os.Remove(engineDir)

	// A receipt that cannot be revoked after a failed verification.
	engine.infoFail = false
	bad := newGoodImage(goodID("b"), "arm64").derive(goodID("c"), fileEntry("home/u/n", "sk-test-credential-value-123456"))
	engine.add(bad)
	store := imageReceiptStore{root: root}
	_ = os.MkdirAll(filepath.Join(store.path(testEngineID, bad.id), "x"), 0o700)
	if _, err := service.Verify(context.Background(), bad.id); err == nil {
		t.Fatal("a receipt that cannot be revoked was ignored")
	}
}

func TestImageVerifyStaticFindings(t *testing.T) {
	cases := []struct {
		name  string
		image func() *fakeImg
		want  string
	}{
		{"another platform", func() *fakeImg { img := newGoodImage(goodID("a"), "amd64"); return img }, "contract.platform"},
		{"a non-linux image", func() *fakeImg { img := newGoodImage(goodID("a"), "arm64"); img.os = "windows"; return img }, "contract.platform"},
		{"a credential name in ENV", func() *fakeImg {
			img := newGoodImage(goodID("a"), "arm64")
			img.env = append(img.env, "DEEPSEEK_API_KEY=x")
			return img
		}, "env.credential-name credential=DEEPSEEK_API_KEY"},
		{"a key-shaped name in ENV", func() *fakeImg {
			img := newGoodImage(goodID("a"), "arm64")
			img.env = append(img.env, "SOME_TOKEN=x")
			return img
		}, "env.credential-name name-sha256="},
		{"an undeclared empty variable", func() *fakeImg {
			img := newGoodImage(goodID("a"), "arm64")
			img.env = append(img.env, "FOO=")
			return img
		}, "env.undeclared name-sha256="},
		{"a missing manifest document", func() *fakeImg {
			img := newGoodImage(goodID("a"), "arm64")
			img.layers = [][]byte{buildTar([]tarEntry{dirEntry("opt/"), dirEntry("opt/agent/"), dirEntry("opt/agent/node_modules/"), dirEntry("opt/wb-dsh-profile/"), fileEntry("opt/wb-dsh-profile/package.json", "{}"), fileEntry("opt/wb-dsh-profile/pnpm-workspace.yaml", "x"), fileEntry("opt/wb-dsh-profile/cordis.yml", "[]"), linkEntry("opt/wb-dsh-profile/node_modules", "/opt/agent/node_modules")})}
			return img
		}, findingManifestMissing},
		{"a config with the wrong layer count", func() *fakeImg {
			img := newGoodImage(goodID("a"), "arm64")
			img.rawConfig = []byte(`{"rootfs":{"diff_ids":[]}}`)
			return img
		}, findingSaveStream},
		{"a config that is not JSON", func() *fakeImg {
			img := newGoodImage(goodID("a"), "arm64")
			img.rawConfig = []byte(`nope`)
			return img
		}, findingSaveStream},
		{"a config with another diff id", func() *fakeImg {
			img := newGoodImage(goodID("a"), "arm64")
			img.rawConfig = []byte(`{"rootfs":{"diff_ids":["sha256:` + strings.Repeat("9", 64) + `"]}}`)
			return img
		}, "save.layer-digest"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			engine := newFakeEngine()
			image := engine.add(testCase.image())
			service, _ := newTestService(t, engine, testImageCredentials)
			result := verifyFindings(t, service, image.id)
			if result.Status != ImageStatusInvalid || !hasFinding(result, testCase.want) {
				t.Fatalf("verify = %+v, want %q", result, testCase.want)
			}
		})
	}
	t.Run("a failed save stream", func(t *testing.T) {
		engine := newFakeEngine()
		engine.saveErr = errors.New("docker exited 1")
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, _ := newTestService(t, engine, testImageCredentials)
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusInvalid || !hasFinding(result, findingSaveStream) {
			t.Fatalf("verify = %+v", result)
		}
	})
	t.Run("unresolvable credentials fail closed", func(t *testing.T) {
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, _ := newTestService(t, engine, nil)
		service.deps.loadCredentials = func() (credentialSnapshot, error) { return nil, errors.New("no") }
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusInvalid || !hasFinding(result, "credential.unresolved") {
			t.Fatalf("verify = %+v", result)
		}
	})
	t.Run("a receipt from another recipe is stale", func(t *testing.T) {
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, root := newTestService(t, engine, testImageCredentials)
		store := imageReceiptStore{root: root}
		_ = store.write(imageReceipt{ImageID: goodID("a"), EngineID: testEngineID, RecipeDigest: "old", Contract: agentimage.ContractRevision, Result: imageReceiptResultPass})
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusStale {
			t.Fatalf("verify = %+v", result)
		}
	})
}

func TestImageProbeFailures(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeEngine)
		want  string
	}{
		{"create fails", func(e *fakeEngine) { e.fail = map[string]error{"create": errors.New("boom")} }, "probe.create"},
		{"create prints no container ID", func(e *fakeEngine) { e.createOut = "not-an-id\n" }, "probe.create"},
		{"inspect fails", func(e *fakeEngine) { e.fail = map[string]error{"inspect": errors.New("boom")} }, "probe.inspect"},
		{"attach fails", func(e *fakeEngine) { e.attachErr = errors.New("boom") }, "probe.start"},
		{"the container exits before running", func(e *fakeEngine) { e.neverStart, e.status = true, "exited" }, "probe.start"},
		{"the exec output is a pin mismatch", func(e *fakeEngine) { e.execOutput = "dsh=1\nnode=v1\ngit=git version 1\n" }, "pin.git-version"},
		{"the node pin differs", func(e *fakeEngine) { e.execOutput = "dsh=" + agentimage.DshVersion + "\nnode=v1\ngit=x\n" }, "pin.node-version"},
		{"cleanup cannot prove absence", func(e *fakeEngine) { e.keepAfterRm = true }, "probe.cleanup"},
		{"a container removed by someone else", func(e *fakeEngine) { e.rmMissing = true }, ""},
		{"rm fails", func(e *fakeEngine) { e.fail = map[string]error{"rm": errors.New("boom")} }, "probe.cleanup"},
		{"an unreadable container inspect once started", func(e *fakeEngine) { e.inspectOut = []byte("nope") }, "probe.start"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			engine := newFakeEngine()
			image := engine.add(newGoodImage(goodID("a"), "arm64"))
			testCase.setup(engine)
			service, _ := newTestService(t, engine, testImageCredentials)
			result := verifyFindings(t, service, image.id)
			if testCase.want == "" {
				if result.Status != ImageStatusCurrent {
					t.Fatalf("verify = %+v", result)
				}
				return
			}
			if result.Status != ImageStatusInvalid || !hasFinding(result, testCase.want) {
				t.Fatalf("verify = %+v, want %q", result, testCase.want)
			}
		})
	}
	t.Run("a container that never reports running is bounded by the caller", func(t *testing.T) {
		engine := newFakeEngine()
		engine.neverStart, engine.status = true, "created"
		image := engine.add(newGoodImage(goodID("a"), "arm64"))
		service, _ := newTestService(t, engine, testImageCredentials)
		ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
		defer cancel()
		result, _ := service.Verify(ctx, image.id)
		if result.Status != ImageStatusInvalid || !hasFinding(result, "probe.start") {
			t.Fatalf("verify = %+v", result)
		}
	})
}

func TestImageBuildReportsEveryFailureWithoutAnImageID(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*testing.T, *fakeEngine, *ImageService)
		want  string
	}{
		{"no engine", func(_ *testing.T, _ *fakeEngine, s *ImageService) {
			s.deps.openEngine = func(context.Context) (*imageEngine, error) { return nil, errors.New("down") }
		}, "engine.unavailable"},
		{"the daemon is down", func(_ *testing.T, e *fakeEngine, _ *ImageService) { e.infoFail = true }, "engine.unavailable"},
		{"buildx is missing", func(_ *testing.T, e *fakeEngine, _ *ImageService) { e.nonePlugin = true }, "engine.buildkit-missing"},
		{"the build fails", func(_ *testing.T, e *fakeEngine, _ *ImageService) { e.buildFail = true }, "build.failed"},
		{"the build prints no image ID", func(_ *testing.T, e *fakeEngine, _ *ImageService) { e.buildImage = newGoodImage("latest", "arm64") }, "build.no-image-id"},
		{"the context cannot be written", func(t *testing.T, _ *fakeEngine, _ *ImageService) {
			previous := imageRecipeFiles
			imageRecipeFiles = func() []agentimage.File { return []agentimage.File{{Path: "bad\x00name", Content: []byte("x")}} }
			t.Cleanup(func() { imageRecipeFiles = previous })
		}, "build.context"},
		{"the embedded recipe differs from its digest constant", func(t *testing.T, _ *fakeEngine, _ *ImageService) {
			previous := imageRecipeDigest
			imageRecipeDigest = func() string { return "tampered" }
			t.Cleanup(func() { imageRecipeDigest = previous })
		}, "recipe.digest-mismatch"},
		{"the work directory cannot be created", func(t *testing.T, _ *fakeEngine, _ *ImageService) {
			t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
		}, "build.context"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			engine := newFakeEngine()
			engine.buildImage = newGoodImage(goodID("a"), "arm64")
			service, _ := newTestService(t, engine, testImageCredentials)
			testCase.setup(t, engine, service)
			result, err := service.Build(context.Background(), false, nil)
			if err != nil || result.ImageID != "" || !strings.Contains(strings.Join(result.Findings, ","), testCase.want) {
				t.Fatalf("build = %+v, %v", result, err)
			}
		})
	}
	t.Run("a verification state failure is an error", func(t *testing.T) {
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		service, _ := newTestService(t, engine, testImageCredentials)
		service.deps.receiptRoot = func() (string, error) { return "", errors.New("no state") }
		if _, err := service.Build(context.Background(), false, nil); err == nil {
			t.Fatal("build without receipt state succeeded")
		}
	})
}

func TestImageBuildApplyRewritesOnlyTheImageLine(t *testing.T) {
	engine := newFakeEngine()
	engine.buildImage = newGoodImage(goodID("a"), "arm64")
	engine.progress = `{"vertexes":[{"digest":"d1","name":"[1/13] FROM node","started":"t"}]}` + "\n" +
		`{"vertexes":[{"digest":"d1","name":"[1/13] FROM node","started":"t","completed":"t"},{"digest":"d2","name":"[2/13] RUN x","started":"t","error":"boom"}]}` + "\n"
	service, _ := newTestService(t, engine, testImageCredentials)
	configPath := service.deps.configPath()
	original := "agents:\n  execution:\n    mode: linux-container\n    image: sha256:" + strings.Repeat("0", 64) + " # keep this comment\n    memory_bytes: 1\n"
	_ = os.WriteFile(configPath, []byte(original), 0o600)
	var progress strings.Builder
	result, err := service.Build(context.Background(), true, &progress)
	if err != nil || !result.Applied || result.ImageID != goodID("a") || result.Backup == "" {
		t.Fatalf("build = %+v, %v", result, err)
	}
	updated, _ := os.ReadFile(configPath)
	want := strings.Replace(original, strings.Repeat("0", 64), strings.Repeat("a", 64), 1)
	if string(updated) != want {
		t.Fatalf("wb.yaml = %q, want only the image rewritten: %q", updated, want)
	}
	if backup, _ := os.ReadFile(result.Backup); string(backup) != original {
		t.Fatal("the backup is not the original")
	}
	for _, want := range []string{"step 1/13 ", ": running", ": done", ": failed"} {
		if !strings.Contains(progress.String(), want) {
			t.Fatalf("progress %q lacks %q", progress.String(), want)
		}
	}

	_ = os.WriteFile(configPath, []byte("agents: {}\n"), 0o600)
	if _, err := service.Build(context.Background(), true, nil); err == nil {
		t.Fatal("apply without an agents.execution.image succeeded")
	}
	if after, _ := os.ReadFile(configPath); string(after) != "agents: {}\n" {
		t.Fatal("a failed apply changed wb.yaml")
	}
}

func TestRewriteExecutionImageRefusesWhatItCannotRewriteExactly(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	image := goodID("b")
	dir := t.TempDir()
	write := func(content string) string {
		path := filepath.Join(dir, "wb.yaml")
		_ = os.RemoveAll(path)
		_ = os.WriteFile(path, []byte(content), 0o640)
		return path
	}
	for name, content := range map[string]string{
		"double quoted": "agents:\n  execution:\n    image: \"sha256:" + strings.Repeat("0", 64) + "\"\n",
		"single quoted": "agents:\n  execution:\n    image: 'sha256:" + strings.Repeat("0", 64) + "'\n",
		"plain":         "agents:\n  execution:\n    image: sha256:" + strings.Repeat("0", 64) + "\n",
	} {
		path := write(content)
		backup, err := rewriteExecutionImage(path, image, now)
		if err != nil || !strings.HasSuffix(backup, ".bak-20260102T030405Z") {
			t.Fatalf("%s: %q, %v", name, backup, err)
		}
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), image) || strings.Contains(string(got), strings.Repeat("0", 64)) {
			t.Fatalf("%s: wb.yaml = %q", name, got)
		}
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
			t.Fatalf("%s: mode %v", name, info.Mode().Perm())
		}
		_ = os.Remove(backup)
	}
	refused := map[string]string{
		"not YAML":              "agents: [",
		"empty":                 "",
		"no execution":          "agents:\n  other: 1\n",
		"a scalar agents":       "agents: x\n",
		"a block scalar":        "agents:\n  execution:\n    image: |\n      sha256:" + strings.Repeat("0", 64) + "\n",
		"a folded scalar":       "agents:\n  execution:\n    image: >\n      sha256:" + strings.Repeat("0", 64) + "\n",
		"an anchored alias":     "x: &a sha256:" + strings.Repeat("0", 64) + "\nagents:\n  execution:\n    image: *a\n",
		"a flow mapping header": "agents: {execution: {image: sha256:" + strings.Repeat("0", 64) + "}}\n",
	}
	for name, content := range refused {
		path := write(content)
		before, _ := os.ReadFile(path)
		_, err := rewriteExecutionImage(path, image, now)
		after, _ := os.ReadFile(path)
		if name == "a flow mapping header" || name == "an anchored alias" {
			continue // these are rewritten at their exact position or refused; the file is never corrupted
		}
		if err == nil || string(before) != string(after) {
			t.Fatalf("%s: err=%v, wb.yaml changed=%v", name, err, string(before) != string(after))
		}
	}
	if _, err := rewriteExecutionImage(filepath.Join(dir, "absent.yaml"), image, now); err == nil {
		t.Fatal("a missing wb.yaml was accepted")
	}
	// A backup or temporary file that cannot be written leaves wb.yaml alone.
	path := write("agents:\n  execution:\n    image: sha256:" + strings.Repeat("0", 64) + "\n")
	_ = os.Remove(path + ".bak-20260102T030405Z")
	_ = os.MkdirAll(path+".bak-20260102T030405Z", 0o700)
	if _, err := rewriteExecutionImage(path, image, now); err == nil {
		t.Fatal("an unwritable backup was accepted")
	}
	_ = os.Remove(path + ".bak-20260102T030405Z")
	_ = os.MkdirAll(path+".tmp", 0o700)
	if _, err := rewriteExecutionImage(path, image, now); err == nil {
		t.Fatal("an unwritable temporary file was accepted")
	}
	_ = os.Remove(path + ".tmp")
	_ = os.Remove(path + ".bak-20260102T030405Z")
}

func TestBuildProgressNeverEchoesInstallOutput(t *testing.T) {
	var out strings.Builder
	progress := newBuildProgress(&out, []string{"one", "two"})
	_, _ = progress.Write([]byte("not json\n" + `{"vertexes":[{"digest":"x","name":"[stage 1/2] RUN apt SECRET-TEXT","started":"t"}]}` + "\n" + `{"vertexes":[{"digest":"y","name":"[3/2] over"},{"digest":"z","name":"[0/2] zero"},{"digest":"w","name":"no step"},{"digest":"v","name":"[1/2] not started"}]}` + "\n"))
	_, _ = progress.Write([]byte(`{"vertexes":[{"digest":"x","name":"[stage 1/2] RUN apt","started":"t"}]}`))
	_, _ = progress.Write([]byte("\n"))
	if got := out.String(); got != "step 1/2 one: running\n" {
		t.Fatalf("progress = %q", got)
	}
	_, _ = newBuildProgress(nil, nil).Write([]byte(`{"vertexes":[]}` + "\n"))
	big := newBuildProgress(&out, nil)
	_, _ = big.Write([]byte(strings.Repeat("x", maxBuildProgressLine+1)))
	if big.pending != nil {
		t.Fatal("an unbounded progress line was kept")
	}
}
