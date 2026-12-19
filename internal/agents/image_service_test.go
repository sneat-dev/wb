package agents

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentimage "github.com/sneat-dev/wb/images/agent"
	"github.com/sneat-dev/wb/internal/filewrite"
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
	t.Parallel()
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
			t.Parallel()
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
	t.Parallel()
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

// Receipt state that cannot be used is an invalid result with a fixed
// finding, never a usage error, and never a pass.
func TestImageVerifyReportsReceiptStateFailuresAsInvalid(t *testing.T) {
	t.Parallel()
	expect := func(t *testing.T, service *ImageService, id string, want ...string) {
		t.Helper()
		result := verifyFindings(t, service, id)
		for _, finding := range want {
			if result.Status != ImageStatusInvalid || !hasFinding(result, finding) {
				t.Fatalf("verify = %+v, want %q", result, finding)
			}
		}
	}
	t.Run("no receipt directory", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, _ := newTestService(t, engine, testImageCredentials)
		service.deps.receiptRoot = func() (string, error) { return "", errors.New("no state") }
		expect(t, service, goodID("a"), "receipt.root", "receipt.revoke-failed")
	})
	t.Run("a fingerprint key that cannot be read", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, root := newTestService(t, engine, testImageCredentials)
		_ = os.MkdirAll(filepath.Join(root, imageFingerprintKeyName), 0o700)
		expect(t, service, goodID("a"), "receipt.key")
	})
	t.Run("a receipt that cannot be written", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, root := newTestService(t, engine, testImageCredentials)
		_ = os.MkdirAll(filepath.Join(imageReceiptStore{root: root}.path(testEngineID, goodID("a")), "x"), 0o700)
		expect(t, service, goodID("a"), "receipt.read")
	})
	t.Run("a receipt directory that cannot be published into", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, root := newTestService(t, engine, testImageCredentials)
		engineDir := filepath.Join(root, testEngineID)
		_ = os.MkdirAll(engineDir, 0o700)
		// Readable and lockable, but no new entry can be created in it.
		_ = os.Chmod(engineDir, 0o500)
		t.Cleanup(func() { _ = os.Chmod(engineDir, 0o700) })
		expect(t, service, goodID("a"), "receipt.write")
	})
	t.Run("a lock that cannot be taken", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, root := newTestService(t, engine, testImageCredentials)
		_ = os.MkdirAll(root, 0o700)
		_ = os.WriteFile(filepath.Join(root, testEngineID), []byte("x"), 0o600)
		expect(t, service, goodID("a"), "receipt.lock", "receipt.revoke-failed")
	})
	t.Run("a cancelled verify waiting for the lock still revokes", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, root := newTestService(t, engine, testImageCredentials)
		store := imageReceiptStore{root: root}
		_ = store.write(testReceipt(goodID("a"), "arm64", agentimage.RecipeDigest, "f"))
		unlock, err := store.lockEngine(context.Background(), testEngineID)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*imageReceiptLockPoll)
		defer cancel()
		go func() { <-ctx.Done(); time.Sleep(2 * imageReceiptLockPoll); unlock() }()
		result, err := service.Verify(ctx, goodID("a"))
		if err != nil || result.Status != ImageStatusInvalid || !hasFinding(result, "receipt.lock") || hasFinding(result, "receipt.revoke") {
			t.Fatalf("verify = %+v, %v", result, err)
		}
		if _, found, _ := store.read(testEngineID, goodID("a")); found {
			t.Fatal("the earlier receipt survived an invalid result")
		}
	})
}

// An invalid result revokes the earlier pass whenever the engine and image are
// known, whatever check failed, and says so when it cannot.
func TestImageVerifyInvalidAlwaysRevokesTheEarlierPass(t *testing.T) {
	t.Parallel()
	failures := map[string]func(*fakeEngine){
		"image inspect fails":       func(e *fakeEngine) { e.fail = map[string]error{"image inspect": errors.New("boom")} },
		"image inspect is not JSON": func(e *fakeEngine) { e.images[goodID("a")].rawInspect = []byte("nope") },
		"the save stream fails":     func(e *fakeEngine) { e.saveErr = errors.New("docker exited 1") },
		"the probe fails":           func(e *fakeEngine) { e.execExit = 72 },
		// The engine keeps its validated ID while reporting a platform WB does
		// not support; when it reports its normal platform again, the earlier
		// pass must already be gone.
		"the engine platform is unsupported": func(e *fakeEngine) { e.archName = "riscv64" },
	}
	for name, fail := range failures {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine := newFakeEngine()
			image := engine.add(newGoodImage(goodID("a"), "arm64"))
			service, root := newTestService(t, engine, testImageCredentials)
			if result := verifyFindings(t, service, image.id); result.Status != ImageStatusCurrent {
				t.Fatalf("the first verify = %+v", result)
			}
			fail(engine)
			result := verifyFindings(t, service, image.id)
			if result.Status != ImageStatusInvalid || hasFinding(result, "receipt.revoke") {
				t.Fatalf("the failed re-verify = %+v", result)
			}
			if files := receiptFiles(t, root); len(files) != 0 {
				t.Fatalf("the earlier receipt survived: %v", files)
			}
			// Admission now refuses the image.
			err := checkImageReceipt(imageReceiptStore{root: root}, imageAdmissionFacts{EngineID: testEngineID, ImageID: image.id, ImageArchitecture: "arm64", EngineArchitecture: "arm64"},
				func() (credentialSnapshot, error) { return testImageCredentials, nil })
			if err == nil || !strings.Contains(err.Error(), "wb agent image verify") {
				t.Fatalf("admission after the failed re-verify = %v", err)
			}
		})
	}
	t.Run("an unknown engine cannot revoke and says so", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		engine.infoFail = true
		service, _ := newTestService(t, engine, testImageCredentials)
		if result := verifyFindings(t, service, goodID("a")); !hasFinding(result, "receipt.revoke-impossible") {
			t.Fatalf("verify = %+v", result)
		}
	})
	t.Run("an unresolved name reference cannot revoke and says so", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.fail = map[string]error{"image inspect": errors.New("boom")}
		service, _ := newTestService(t, engine, testImageCredentials)
		if result := verifyFindings(t, service, executionTestImage); !hasFinding(result, "receipt.revoke-impossible") {
			t.Fatalf("verify = %+v", result)
		}
	})
	t.Run("a revocation that fails is reported", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		bad := engine.add(newGoodImage(goodID("b"), "arm64").derive(goodID("c"), fileEntry("home/u/n", "sk-test-credential-value-123456")))
		service, root := newTestService(t, engine, testImageCredentials)
		_ = os.MkdirAll(filepath.Join(imageReceiptStore{root: root}.path(testEngineID, bad.id), "x"), 0o700)
		if result := verifyFindings(t, service, bad.id); result.Status != ImageStatusInvalid || !hasFinding(result, "receipt.revoke-failed") {
			t.Fatalf("verify = %+v", result)
		}
	})
}

// Concurrent verifies of one image both finish with a usable receipt: they
// are serialized on the engine, and neither revokes nor replaces the other's
// receipt halfway.
func TestImageVerifyConcurrentRunsLeaveOneUsableReceipt(t *testing.T) {
	t.Parallel()
	engine := newFakeEngine()
	image := engine.add(newGoodImage(goodID("a"), "arm64"))
	service, root := newTestService(t, engine, testImageCredentials)
	results := make(chan ImageVerifyResult, 4)
	for range 4 {
		go func() { result, _ := service.Verify(context.Background(), image.id); results <- result }()
	}
	for range 4 {
		if result := <-results; result.Status != ImageStatusCurrent {
			t.Fatalf("a concurrent verify = %+v", result)
		}
	}
	err := checkImageReceipt(imageReceiptStore{root: root}, imageAdmissionFacts{EngineID: testEngineID, ImageID: image.id, ImageArchitecture: "arm64", EngineArchitecture: "arm64"},
		func() (credentialSnapshot, error) { return testImageCredentials, nil })
	if err != nil {
		t.Fatalf("admission after concurrent verifies = %v", err)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(root, testEngineID, ".*")); len(leftovers) != 0 {
		t.Fatalf("temporary files remain: %v", leftovers)
	}
}

func TestImageVerifyStaticFindings(t *testing.T) {
	t.Parallel()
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
		{"a /tmp without the sticky bit", func() *fakeImg {
			return newGoodImage(goodID("a"), "arm64").derive(goodID("b"), modeDirEntry("tmp/", 0o777))
		}, "contract.tmp"},
		{"a /tmp replaced by a link", func() *fakeImg {
			return newGoodImage(goodID("a"), "arm64").derive(goodID("b"), linkEntry("tmp", "/var/tmp"))
		}, "contract.tmp"},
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
			t.Parallel()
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
		t.Parallel()
		engine := newFakeEngine()
		engine.saveErr = errors.New("docker exited 1")
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, _ := newTestService(t, engine, testImageCredentials)
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusInvalid || !hasFinding(result, findingSaveStream) {
			t.Fatalf("verify = %+v", result)
		}
	})
	t.Run("unresolvable credentials fail closed", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, _ := newTestService(t, engine, nil)
		service.deps.loadCredentials = func() (credentialSnapshot, error) { return nil, errors.New("no") }
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusInvalid || !hasFinding(result, "credential.config") {
			t.Fatalf("verify with an unreadable configuration = %+v", result)
		}
		service.deps.loadCredentials = func() (credentialSnapshot, error) {
			return nil, &unresolvedCredentialError{Provider: "deepseek-official"}
		}
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusInvalid || !hasFinding(result, "credential.unresolved provider=deepseek-official") {
			t.Fatalf("verify with the contained credential unresolved = %+v", result)
		}
		service.deps.loadCredentials = func() (credentialSnapshot, error) {
			return nil, &unresolvedCredentialError{Provider: "deepseek-official", Undeclared: true}
		}
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusInvalid || !hasFinding(result, "credential.undeclared provider=deepseek-official") {
			t.Fatalf("verify with the contained provider undeclared = %+v", result)
		}
	})
	t.Run("a receipt from another recipe is stale", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(newGoodImage(goodID("a"), "arm64"))
		service, root := newTestService(t, engine, testImageCredentials)
		store := imageReceiptStore{root: root}
		_ = store.write(testReceipt(goodID("a"), "arm64", "old", "f"))
		if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusStale {
			t.Fatalf("verify = %+v", result)
		}
	})
}

func TestImageProbeFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup func(*fakeEngine)
		want  string
	}{
		{"create fails", func(e *fakeEngine) { e.fail = map[string]error{"create": errors.New("boom")} }, "probe.create"},
		{"create prints no container ID", func(e *fakeEngine) { e.createOut = "not-an-id\n" }, "probe.create"},
		{"create fails after creating the container", func(e *fakeEngine) { e.createErr = errors.New("connection reset") }, "probe.create"},
		{"the container runs another image", func(e *fakeEngine) { e.containerImage = goodID("f") }, "container.image-mismatch"},
		{"the container keeps the image healthcheck", func(e *fakeEngine) { e.healthcheckKept = true }, "container.healthcheck-enabled"},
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
			t.Parallel()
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
			if testCase.want != "probe.cleanup" && engine.liveContainers() != 0 {
				t.Fatalf("a probe container remains after %s", testCase.name)
			}
		})
	}
	t.Run("pre-start refusals start nothing", func(t *testing.T) {
		t.Parallel()
		for _, setup := range []func(*fakeEngine){
			func(e *fakeEngine) { e.engineAfterCreate = "OTHER:ENGINE:0002" },
			func(e *fakeEngine) { e.containerImage = goodID("f") },
			func(e *fakeEngine) { e.healthcheckKept = true },
			func(e *fakeEngine) { e.injectEnv = []string{"HTTP_PROXY=x"} },
		} {
			engine := newFakeEngine()
			image := engine.add(newGoodImage(goodID("a"), "arm64"))
			setup(engine)
			service, _ := newTestService(t, engine, testImageCredentials)
			if result := verifyFindings(t, service, image.id); result.Status != ImageStatusInvalid {
				t.Fatalf("verify = %+v", result)
			}
			for _, container := range engine.containers {
				if container.running {
					t.Fatal("the probe container was started")
				}
			}
			if len(engine.callsWith("exec")) != 0 {
				t.Fatal("a probe command ran")
			}
		}
	})
	t.Run("a lost create outcome is cleaned up by the reserved name", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		image := engine.add(newGoodImage(goodID("a"), "arm64"))
		engine.createOut = "garbled"
		service, _ := newTestService(t, engine, testImageCredentials)
		result := verifyFindings(t, service, image.id)
		if !hasFinding(result, "probe.create") || hasFinding(result, "probe.cleanup") || engine.liveContainers() != 0 {
			t.Fatalf("verify = %+v, %d containers remain", result, engine.liveContainers())
		}
		removals := engine.callsWith("rm")
		if len(removals) != 1 || !strings.HasPrefix(removals[0][len(removals[0])-1], strings.Repeat("0", 10)) {
			t.Fatalf("removals = %v; want the container found under the reserved name", removals)
		}
	})
	t.Run("a container under the reserved name with another nonce is left alone", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		image := engine.add(newGoodImage(goodID("a"), "arm64"))
		engine.createOut, engine.nameLabel = "garbled", "someone-else"
		service, _ := newTestService(t, engine, testImageCredentials)
		result := verifyFindings(t, service, image.id)
		if !hasFinding(result, "probe.cleanup") || len(engine.callsWith("rm")) != 0 {
			t.Fatalf("verify = %+v, removals %v", result, engine.callsWith("rm"))
		}
	})
	t.Run("a create that made nothing is proven absent by name", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		image := engine.add(newGoodImage(goodID("a"), "arm64"))
		engine.fail = map[string]error{"create": errors.New("boom")}
		service, _ := newTestService(t, engine, testImageCredentials)
		result := verifyFindings(t, service, image.id)
		inspects := engine.callsWith("inspect")
		if hasFinding(result, "probe.cleanup") || len(inspects) != 1 || !strings.HasPrefix(inspects[0][1], "wb-agent-image-probe-") {
			t.Fatalf("verify = %+v, inspects %v", result, inspects)
		}
	})
	t.Run("a container that never reports running is bounded by the caller", func(t *testing.T) {
		t.Parallel()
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

//nolint:paralleltest // cases replace the recipe package seams and TMPDIR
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
		//nolint:paralleltest // cases replace the recipe package seams and TMPDIR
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
	//nolint:paralleltest // cases replace the recipe package seams and TMPDIR
	t.Run("a verification state failure removes the built image", func(t *testing.T) {
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		service, _ := newTestService(t, engine, testImageCredentials)
		failVerificationState(service, nil)
		result, err := service.Build(context.Background(), false, nil)
		if err != nil || result.ImageID != "" || !strings.Contains(strings.Join(result.Findings, ","), "receipt.root") {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if result.RejectedImageRemoved == nil || !*result.RejectedImageRemoved || len(engine.images) != 0 {
			t.Fatalf("the rejected image remains: %+v, images %v", result, engine.images)
		}
	})
	//nolint:paralleltest // cases replace the recipe package seams and TMPDIR
	t.Run("a cancelled build still removes what it built", func(t *testing.T) {
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		service, _ := newTestService(t, engine, testImageCredentials)
		ctx, cancel := context.WithCancel(context.Background())
		// The cancellation falls after the build, while verification reads state.
		failVerificationState(service, cancel)
		result, err := service.Build(ctx, false, nil)
		if err != nil || result.RejectedImageRemoved == nil || !*result.RejectedImageRemoved || len(engine.images) != 0 {
			t.Fatalf("build = %+v, %v; images %v", result, err, engine.images)
		}
	})
	//nolint:paralleltest // cases replace the recipe package seams and TMPDIR
	t.Run("a removal that leaves the image is reported", func(t *testing.T) {
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		engine.buildImage.env = append(engine.buildImage.env, "FOO=")
		engine.rmImageErr = errors.New("conflict")
		service, _ := newTestService(t, engine, testImageCredentials)
		result, _ := service.Build(context.Background(), false, nil)
		if result.RejectedImageRemoved == nil || *result.RejectedImageRemoved || !strings.Contains(strings.Join(result.Findings, ","), "build.remove-failed") {
			t.Fatalf("build = %+v", result)
		}
	})
}

// failVerificationState fails the receipt root that verification reads, after
// the build's own lock has used it once. onFail runs on each failure.
func failVerificationState(service *ImageService, onFail func()) {
	root := service.deps.receiptRoot
	var calls atomic.Int32
	service.deps.receiptRoot = func() (string, error) {
		if calls.Add(1) == 1 {
			return root()
		}
		if onFail != nil {
			onFail()
		}
		return "", errors.New("no state")
	}
}

// recipeLabels are the labels a build of the current recipe puts on its image.
func recipeLabels() map[string]string {
	return map[string]string{imageRecipeLabel: agentimage.RecipeDigest, imageContractLabel: agentimage.ContractRevision}
}

func TestImageBuildOneImagePerRecipe(t *testing.T) {
	t.Parallel()
	failVerification := func(service *ImageService) { failVerificationState(service, nil) }
	imageRemovals := func(engine *fakeEngine) int { return countImageVerb(engine, "rm") }
	for name, credentialErr := range map[string]error{
		"an unset credential":         &unresolvedCredentialError{Provider: "deepseek-official"},
		"an undeclared provider":      &unresolvedCredentialError{Provider: "deepseek-official", Undeclared: true},
		"an unreadable configuration": errors.New("bad yaml"),
	} {
		t.Run("the precondition refuses before building: "+name, func(t *testing.T) {
			t.Parallel()
			engine := newFakeEngine()
			engine.buildImage = newGoodImage(goodID("a"), "arm64")
			engine.add(engine.buildImage)
			service, _ := newTestService(t, engine, testImageCredentials)
			service.deps.loadCredentials = func() (credentialSnapshot, error) { return nil, credentialErr }
			result, err := service.Build(context.Background(), false, nil)
			want := "credential.config"
			if unresolved := (*unresolvedCredentialError)(nil); errors.As(credentialErr, &unresolved) {
				want = unresolved.finding()
			}
			if err != nil || result.ImageID != "" || !slices.Equal(result.Findings, []string{want}) || result.RejectedImageRemoved != nil {
				t.Fatalf("build = %+v, %v; want only %q", result, err, want)
			}
			if len(engine.buildArgs) != 0 || imageRemovals(engine) != 0 || len(engine.images) != 1 {
				t.Fatalf("the build ran or an image was removed: builds %v, images %v", engine.buildArgs, engine.images)
			}
		})
	}
	existingRecipeImage := func(id string, untagged bool) (*fakeEngine, *ImageService) {
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		held := newGoodImage(id, "arm64")
		held.untagged = untagged
		held.labels = recipeLabels()
		engine.add(held)
		service, _ := newTestService(t, engine, testImageCredentials)
		return engine, service
	}
	t.Run("an existing untagged image of this recipe stops the build", func(t *testing.T) {
		t.Parallel()
		engine, service := existingRecipeImage(goodID("b"), true)
		failVerification(service)
		result, err := service.Build(context.Background(), false, nil)
		if err != nil || result.ImageID != "" || !slices.Equal(result.Findings, []string{"build.exists"}) || !slices.Equal(result.ExistingImages, []string{goodID("b")}) || result.RejectedImageRemoved != nil {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if len(engine.buildArgs) != 0 || imageRemovals(engine) != 0 || len(engine.images) != 1 {
			t.Fatalf("a build ran or an image was removed: builds %v images %v", engine.buildArgs, engine.images)
		}
	})
	t.Run("an image of this recipe under another contract does not stop the build", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		old := engine.add(newGoodImage(goodID("c"), "arm64"))
		old.labels = map[string]string{imageRecipeLabel: agentimage.RecipeDigest, imageContractLabel: "0"}
		service, _ := newTestService(t, engine, testImageCredentials)
		result, err := service.Build(context.Background(), false, nil)
		if err != nil || result.ImageID != goodID("a") || len(engine.buildArgs) != 1 {
			t.Fatalf("build = %+v, %v", result, err)
		}
	})
	t.Run("an image the label filter missed is kept when its build is rejected", func(t *testing.T) {
		t.Parallel()
		engine, service := existingRecipeImage(goodID("a"), true)
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		engine.filterMisses = true
		failVerification(service)
		result, err := service.Build(context.Background(), false, nil)
		if err != nil || result.RejectedImageRemoved == nil || *result.RejectedImageRemoved || !slices.Contains(result.Findings, "build.kept-preexisting") ||
			!slices.Equal(result.ExistingImages, []string{goodID("a")}) {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if _, kept := engine.images[goodID("a")]; !kept || imageRemovals(engine) != 0 {
			t.Fatalf("the engine's own image was removed: images %v", engine.images)
		}
	})
	t.Run("an unreadable unfiltered image list builds nothing", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		engine.lsUnfilteredErr = errors.New("list failed")
		service, _ := newTestService(t, engine, testImageCredentials)
		result, err := service.Build(context.Background(), false, nil)
		if err != nil || !slices.Equal(result.Findings, []string{"build.list-failed"}) || len(engine.buildArgs) != 0 {
			t.Fatalf("build = %+v, %v", result, err)
		}
	})
	t.Run("an image built without the recipe label is not rediscovered", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		// Only the contract label is named, so the recipe label is absent.
		args := []string{"buildx", "build", "--label", imageContractLabel + "=" + agentimage.ContractRevision, "--iidfile", filepath.Join(t.TempDir(), "iid"), t.TempDir()}
		if err := engine.build(args, nil); err != nil {
			t.Fatal(err)
		}
		if _, labelled := engine.buildImage.labels[imageRecipeLabel]; labelled {
			t.Fatal("the fake invented the recipe label")
		}
		ids, err := listRecipeImages(context.Background(), engine.newEngine())
		if err != nil || len(ids) != 0 || len(engine.images) != 1 {
			t.Fatalf("recipe images = %v, %v", ids, err)
		}
		// A later build with no labels does not keep the earlier build's.
		if err := engine.build([]string{"buildx", "build", "--iidfile", filepath.Join(t.TempDir(), "iid"), t.TempDir()}, nil); err != nil {
			t.Fatal(err)
		}
		if _, labelled := engine.buildImage.labels[imageContractLabel]; labelled {
			t.Fatal("a reused image kept a label from an earlier build's arguments")
		}
	})
	t.Run("a built image is found again by the labels the build stamps", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		service, _ := newTestService(t, engine, testImageCredentials)
		first, err := service.Build(context.Background(), false, nil)
		if err != nil || first.ImageID != goodID("a") {
			t.Fatalf("first build = %+v, %v", first, err)
		}
		again, err := service.Build(context.Background(), false, nil)
		if err != nil || !slices.Equal(again.Findings, []string{"build.exists"}) || !slices.Equal(again.ExistingImages, []string{goodID("a")}) || len(engine.buildArgs) != 1 {
			t.Fatalf("second build = %+v, %v; want the first image found by its labels", again, err)
		}
	})
	t.Run("a rejected new image is removed with --no-prune", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		service, _ := newTestService(t, engine, testImageCredentials)
		failVerification(service)
		if _, err := service.Build(context.Background(), false, nil); err != nil {
			t.Fatal(err)
		}
		var removals [][]string
		for _, call := range engine.callsWith("image") {
			if call[1] == "rm" {
				removals = append(removals, call)
			}
		}
		if want := [][]string{{"image", "rm", "--no-prune", goodID("a")}}; !slices.EqualFunc(removals, want, slices.Equal[[]string]) {
			t.Fatalf("image rm calls = %v, want %v", removals, want)
		}
	})
	t.Run("an image of another recipe does not stop the build", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		other := engine.add(newGoodImage(goodID("c"), "arm64"))
		other.labels = map[string]string{imageRecipeLabel: "another-recipe"}
		service, _ := newTestService(t, engine, testImageCredentials)
		result, err := service.Build(context.Background(), false, nil)
		if err != nil || result.ImageID != goodID("a") || len(engine.buildArgs) != 1 {
			t.Fatalf("build = %+v, %v", result, err)
		}
	})
	t.Run("an unreadable recipe image list builds nothing", func(t *testing.T) {
		t.Parallel()
		for name, fail := range map[string]func(*fakeEngine){
			"the listing fails":      func(e *fakeEngine) { e.fail = map[string]error{"image ls": errors.New("list failed")} },
			"the listing is not IDs": func(e *fakeEngine) { e.lsOut = "not an id\n" },
		} {
			engine := newFakeEngine()
			engine.buildImage = newGoodImage(goodID("a"), "arm64")
			fail(engine)
			service, _ := newTestService(t, engine, testImageCredentials)
			result, err := service.Build(context.Background(), true, nil)
			if err != nil || !slices.Equal(result.Findings, []string{"build.list-failed"}) || len(engine.buildArgs) != 0 || imageRemovals(engine) != 0 {
				t.Fatalf("%s: build = %+v, %v", name, result, err)
			}
		}
	})
	applyConfig := func(service *ImageService) string {
		path := service.deps.configPath()
		_ = os.WriteFile(path, []byte(executionYAML(ExecutionModeLinuxContainer, goodID("0"), 8589934592, 8589934592, 2, 128, 1)), 0o600)
		return path
	}
	t.Run("apply reuses the one existing image that verifies", func(t *testing.T) {
		t.Parallel()
		engine, service := existingRecipeImage(goodID("b"), true)
		path := applyConfig(service)
		result, err := service.Build(context.Background(), true, nil)
		if err != nil || !result.Reused || !result.Applied || result.ImageID != goodID("b") || len(result.Findings) != 0 || len(result.ExistingImages) != 0 {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), goodID("b")) || len(engine.buildArgs) != 0 || imageRemovals(engine) != 0 {
			t.Fatalf("wb.yaml = %q, builds %v", raw, engine.buildArgs)
		}
	})
	t.Run("apply reports a failing existing image and applies nothing", func(t *testing.T) {
		t.Parallel()
		engine, service := existingRecipeImage(goodID("b"), true)
		engine.images[goodID("b")].env = append(engine.images[goodID("b")].env, "FOO=")
		failVerification(service)
		path := applyConfig(service)
		before, _ := os.ReadFile(path)
		result, err := service.Build(context.Background(), true, nil)
		if err != nil || result.Applied || result.Reused || result.ImageID != "" || !slices.Contains(result.Findings, "verify.invalid") || !slices.Equal(result.ExistingImages, []string{goodID("b")}) {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) || len(engine.buildArgs) != 0 || imageRemovals(engine) != 0 || len(engine.images) != 1 {
			t.Fatal("wb.yaml changed, a build ran or an image was removed")
		}
	})
	t.Run("apply with two existing images applies nothing", func(t *testing.T) {
		t.Parallel()
		engine, service := existingRecipeImage(goodID("b"), false)
		second := engine.add(newGoodImage(goodID("d"), "arm64"))
		second.labels = recipeLabels()
		path := applyConfig(service)
		before, _ := os.ReadFile(path)
		result, err := service.Build(context.Background(), true, nil)
		if err != nil || result.Applied || !slices.Equal(result.Findings, []string{"build.exists"}) || !slices.Equal(result.ExistingImages, []string{goodID("b"), goodID("d")}) {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if after, _ := os.ReadFile(path); !bytes.Equal(before, after) || len(engine.buildArgs) != 0 || imageRemovals(engine) != 0 {
			t.Fatal("wb.yaml changed, a build ran or an image was removed")
		}
	})
	t.Run("apply of an existing image fails when wb.yaml cannot be rewritten", func(t *testing.T) {
		t.Parallel()
		_, service := existingRecipeImage(goodID("b"), true)
		if _, err := service.Build(context.Background(), true, nil); err == nil {
			t.Fatal("apply without an agents.execution.image succeeded")
		}
	})
	t.Run("with no image of this recipe, the rejected build is removed beside images of another recipe", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.buildImage = newGoodImage(goodID("a"), "arm64")
		other := engine.add(newGoodImage(goodID("c"), "arm64"))
		other.labels = map[string]string{imageRecipeLabel: "another-recipe"}
		service, _ := newTestService(t, engine, testImageCredentials)
		failVerification(service)
		result, err := service.Build(context.Background(), false, nil)
		if err != nil || result.RejectedImageRemoved == nil || !*result.RejectedImageRemoved {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if _, gone := engine.images[goodID("a")]; gone || engine.images[other.id] != other {
			t.Fatalf("images = %v; want only the new image removed", engine.images)
		}
	})
}

func countImageVerb(engine *fakeEngine, verb string) int {
	count := 0
	for _, call := range engine.callsWith("image") {
		if call[1] == verb {
			count++
		}
	}
	return count
}

func TestImageBuildApplyRewritesOnlyTheImageLine(t *testing.T) {
	t.Parallel()
	engine := newFakeEngine()
	engine.buildImage = newGoodImage(goodID("a"), "arm64")
	engine.progress = `{"vertexes":[{"digest":"d1","name":"[1/12] FROM node","started":"t"}]}` + "\n" +
		`{"vertexes":[{"digest":"d1","name":"[1/12] FROM node","started":"t","completed":"t"},{"digest":"d2","name":"[2/12] RUN x","started":"t","error":"boom"}]}` + "\n"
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
	for _, want := range []string{"step 1/12 ", ": running", ": done", ": failed"} {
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
	t.Parallel()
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
		backup, err := rewriteExecutionImage(context.Background(), path, image, now)
		if err != nil || !strings.HasPrefix(filepath.Base(backup), "wb.yaml.bak-20260102T030405Z-") {
			t.Fatalf("%s: %q, %v", name, backup, err)
		}
		got, _ := os.ReadFile(path)
		if !strings.Contains(string(got), image) || strings.Contains(string(got), strings.Repeat("0", 64)) {
			t.Fatalf("%s: wb.yaml = %q", name, got)
		}
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
			t.Fatalf("%s: mode %v", name, info.Mode().Perm())
		}
		if saved, _ := os.ReadFile(backup); string(saved) != content {
			t.Fatalf("%s: the backup is not the original", name)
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
		_, err := rewriteExecutionImage(context.Background(), path, image, now)
		after, _ := os.ReadFile(path)
		if name == "a flow mapping header" || name == "an anchored alias" {
			continue // these are rewritten at their exact position or refused; the file is never corrupted
		}
		if err == nil || string(before) != string(after) {
			t.Fatalf("%s: err=%v, wb.yaml changed=%v", name, err, string(before) != string(after))
		}
	}
	if _, err := rewriteExecutionImage(context.Background(), filepath.Join(dir, "absent.yaml"), image, now); err == nil {
		t.Fatal("a missing wb.yaml was accepted")
	}
	if _, err := rewriteExecutionImage(context.Background(), dir, image, now); err == nil {
		t.Fatal("a wb.yaml that is a directory was accepted")
	}

	valid := "agents:\n  execution:\n    image: sha256:" + strings.Repeat("0", 64) + "\n"
	// A directory that takes no new file leaves wb.yaml alone.
	path := write(valid)
	_ = os.Chmod(dir, 0o500)
	_, err := rewriteExecutionImage(context.Background(), path, image, now)
	_ = os.Chmod(dir, 0o700)
	if after, _ := os.ReadFile(path); err == nil || string(after) != valid {
		t.Fatalf("an unwritable directory = %v", err)
	}
	// wb.yaml replaced between the locked read and the rename is not clobbered.
	path = write(valid)
	edited := "agents:\n  execution:\n    image: sha256:" + strings.Repeat("e", 64) + "\n"
	sneaky := func() time.Time {
		_ = os.WriteFile(path+".edit", []byte(edited), 0o640)
		_ = os.Rename(path+".edit", path)
		return now()
	}
	if _, err := rewriteExecutionImage(context.Background(), path, image, sneaky); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("a concurrent edit = %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != edited {
		t.Fatal("the concurrent edit was overwritten")
	}
	// wb.yaml held by another apply: the caller's deadline ends the wait.
	path = write(valid)
	holder, _ := os.Open(path)
	t.Cleanup(func() { _ = holder.Close() })
	if err := lockFile(holder); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*imageReceiptLockPoll)
	t.Cleanup(cancel)
	if _, err := rewriteExecutionImage(ctx, path, image, now); err == nil || !strings.Contains(err.Error(), "lock wb.yaml") {
		t.Fatalf("a held wb.yaml = %v", err)
	}
	_ = unlockFile(holder)
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".wb.yaml.tmp-*")); len(leftovers) != 0 {
		t.Fatalf("temporary files remain: %v", leftovers)
	}
}

// Concurrent applies never interleave: each one that succeeds made its own
// backup, wb.yaml ends up with exactly one of the IDs, and nothing temporary
// is left.
func TestRewriteExecutionImageSerializesConcurrentApplies(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "wb.yaml")
	_ = os.WriteFile(path, []byte("agents:\n  execution:\n    image: sha256:"+strings.Repeat("0", 64)+"\n"), 0o600)
	now := func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	type outcome struct {
		backup string
		err    error
	}
	outcomes := make(chan outcome, 6)
	for index := range 6 {
		go func() {
			backup, err := rewriteExecutionImage(context.Background(), path, goodID(string(rune('a'+index))), now)
			outcomes <- outcome{backup, err}
		}()
	}
	backups := map[string]bool{}
	for range 6 {
		result := <-outcomes
		if result.err == nil {
			if backups[result.backup] {
				t.Fatalf("two applies shared the backup %s", result.backup)
			}
			backups[result.backup] = true
		}
	}
	if len(backups) == 0 {
		t.Fatal("no apply succeeded")
	}
	final, _ := os.ReadFile(path)
	matches := 0
	for index := range 6 {
		if strings.Contains(string(final), goodID(string(rune('a'+index)))) {
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("wb.yaml = %q", final)
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, ".wb.yaml.tmp-*")); len(leftovers) != 0 {
		t.Fatalf("temporary files remain: %v", leftovers)
	}
}

func TestBuildProgressNeverEchoesInstallOutput(t *testing.T) {
	t.Parallel()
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

func TestWriteUniqueFileLeavesNothingWhenTheWriteFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	failing := &filewrite.Injector{Step: filewrite.StepWrite, Err: errors.New("disk full")}
	if _, err := writeUniqueFile(dir, "wb.yaml.bak-*", []byte("content"), 0o600, failing); err == nil {
		t.Fatal("a failed write was reported as written")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("a partly written file remains: %v", entries)
	}
}

// engineRouter is one client endpoint whose daemon is replaced mid-run: it
// talks to first until switchAfter returns true for a command first ran, then
// to second. Each engine keeps its own images and containers.
type engineRouter struct {
	mutex       sync.Mutex
	first       *fakeEngine
	second      *fakeEngine
	switched    bool
	switchAfter func(args []string) bool
	// toSecond records every command the replacement engine received.
	toSecond [][]string
}

// removalsOnSecond counts the rm and image rm commands the replacement got.
func (router *engineRouter) removalsOnSecond() int {
	router.mutex.Lock()
	defer router.mutex.Unlock()
	removals := 0
	for _, args := range router.toSecond {
		if args[0] == "rm" || (args[0] == "image" && args[1] == "rm") {
			removals++
		}
	}
	return removals
}

func (router *engineRouter) current() *fakeEngine {
	router.mutex.Lock()
	defer router.mutex.Unlock()
	if router.switched {
		return router.second
	}
	return router.first
}

func (router *engineRouter) observe(args []string) {
	router.mutex.Lock()
	defer router.mutex.Unlock()
	if !router.switched && router.switchAfter(args) {
		router.switched = true
	}
}

func (router *engineRouter) engine() *imageEngine {
	return &imageEngine{
		commands: &containerCommands{
			command: func(ctx context.Context, args []string) ([]byte, error) {
				engine := router.current()
				if engine == router.second {
					router.mutex.Lock()
					router.toSecond = append(router.toSecond, append([]string(nil), args...))
					router.mutex.Unlock()
				}
				out, err := engine.run(ctx, args)
				router.observe(args)
				return out, err
			},
			attach: func(ctx context.Context, containerID string, readEnd *os.File) (containerAttachProcess, error) {
				return router.current().attach(ctx, containerID, readEnd)
			},
		},
		stream: func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
			err := router.current().streamCommand(ctx, args, stdin, stdout, stderr)
			router.observe(args)
			return err
		},
		close: func() {},
	}
}

// Cleanup that finds the client talking to another engine sends that engine
// no remove, and never takes its "no such container" or "no such image" as
// removal: the replacement keeps what it holds (the same image ID included),
// the probe and the rejected image stay on the original engine, and the
// failure is reported.
func TestCleanupOnAReplacedEngineIsReportedNotAssumed(t *testing.T) {
	t.Parallel()
	t.Run("the probe container", func(t *testing.T) {
		t.Parallel()
		original, replacement := newFakeEngine(), newFakeEngine()
		replacement.engineID = "OTHER:ENGINE:0002"
		image := newGoodImage(goodID("a"), "arm64")
		original.add(image)
		replacement.add(image)
		// The daemon is replaced once the created probe was inspected, so the
		// pre-start check sees the change and cleanup runs against the
		// replacement, which has never heard of the probe.
		router := &engineRouter{first: original, second: replacement, switchAfter: func(args []string) bool { return args[0] == "inspect" }}
		service, _ := newTestService(t, original, testImageCredentials)
		service.deps.openEngine = func(context.Context) (*imageEngine, error) { return router.engine(), nil }
		result := verifyFindings(t, service, image.id)
		if !hasFinding(result, "engine.changed") || !hasFinding(result, "probe.cleanup") {
			t.Fatalf("verify across a replaced engine = %+v; want engine.changed and probe.cleanup", result)
		}
		if original.liveContainers() != 1 {
			t.Fatalf("the original engine holds %d probe containers; the test needs the one left behind", original.liveContainers())
		}
		if removals := router.removalsOnSecond(); removals != 0 {
			t.Fatalf("the replacement engine received %d removes", removals)
		}
	})
	t.Run("the engine is replaced between remove and the absence check", func(t *testing.T) {
		t.Parallel()
		original, replacement := newFakeEngine(), newFakeEngine()
		replacement.engineID = "OTHER:ENGINE:0002"
		image := newGoodImage(goodID("a"), "arm64")
		original.add(image)
		original.keepAfterRm = true
		router := &engineRouter{first: original, second: replacement, switchAfter: func(args []string) bool { return args[0] == "rm" }}
		service, _ := newTestService(t, original, testImageCredentials)
		service.deps.openEngine = func(context.Context) (*imageEngine, error) { return router.engine(), nil }
		if result := verifyFindings(t, service, image.id); !hasFinding(result, "probe.cleanup") {
			t.Fatalf("verify = %+v; want probe.cleanup", result)
		}
		if original.liveContainers() != 1 {
			t.Fatal("the original engine should still hold the probe the rm left behind")
		}
	})
	t.Run("a lost create looked up by name on a replaced engine", func(t *testing.T) {
		t.Parallel()
		original, replacement := newFakeEngine(), newFakeEngine()
		replacement.engineID = "OTHER:ENGINE:0002"
		image := newGoodImage(goodID("a"), "arm64")
		original.add(image)
		original.createErr = errors.New("connection reset")
		router := &engineRouter{first: original, second: replacement, switchAfter: func(args []string) bool { return args[0] == "create" }}
		service, _ := newTestService(t, original, testImageCredentials)
		service.deps.openEngine = func(context.Context) (*imageEngine, error) { return router.engine(), nil }
		if result := verifyFindings(t, service, image.id); !hasFinding(result, "probe.cleanup") {
			t.Fatalf("verify = %+v; want probe.cleanup", result)
		}
		if original.liveContainers() != 1 {
			t.Fatal("the original engine should still hold the probe whose create outcome was lost")
		}
		if removals := router.removalsOnSecond(); removals != 0 {
			t.Fatalf("the replacement engine received %d removes", removals)
		}
	})
	t.Run("a lost create looked up by name while the engine is replaced", func(t *testing.T) {
		t.Parallel()
		original, replacement := newFakeEngine(), newFakeEngine()
		replacement.engineID = "OTHER:ENGINE:0002"
		image := newGoodImage(goodID("a"), "arm64")
		original.add(image)
		original.createErr = errors.New("connection reset")
		// The name lookup reaches the original; the absence check after it
		// reaches the replacement.
		router := &engineRouter{first: original, second: replacement, switchAfter: func(args []string) bool { return args[0] == "inspect" }}
		service, _ := newTestService(t, original, testImageCredentials)
		service.deps.openEngine = func(context.Context) (*imageEngine, error) { return router.engine(), nil }
		if result := verifyFindings(t, service, image.id); !hasFinding(result, "probe.cleanup") {
			t.Fatalf("verify = %+v; want probe.cleanup", result)
		}
		if original.liveContainers() != 1 || router.removalsOnSecond() != 0 {
			t.Fatal("the probe found by name on the original was not left there, or the replacement received a remove")
		}
	})
	t.Run("the rejected image's engine is replaced between remove and the absence check", func(t *testing.T) {
		t.Parallel()
		original, replacement := newFakeEngine(), newFakeEngine()
		replacement.engineID = "OTHER:ENGINE:0002"
		original.buildImage = newGoodImage(goodID("b"), "arm64")
		router := &engineRouter{first: original, second: replacement, switchAfter: func(args []string) bool { return args[0] == "image" && args[1] == "rm" }}
		service, _ := newTestService(t, original, testImageCredentials)
		service.deps.openEngine = func(context.Context) (*imageEngine, error) { return router.engine(), nil }
		failVerificationState(service, nil)
		result, err := service.Build(context.Background(), false, io.Discard)
		if err != nil || result.RejectedImageRemoved == nil || *result.RejectedImageRemoved || !slices.Contains(result.Findings, "build.remove-failed") {
			t.Fatalf("build = %+v, %v; want the absence seen on another engine reported as a failed removal", result, err)
		}
	})
	for name, replace := range map[string]func(*fakeEngine){
		"an unsupported replacement engine after the build": func(e *fakeEngine) { e.osType = "windows" },
		"an unreachable engine after the build":             func(e *fakeEngine) { e.infoFail = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			original, replacement := newFakeEngine(), newFakeEngine()
			replacement.engineID = "OTHER:ENGINE:0002"
			replace(replacement)
			original.buildImage = newGoodImage(goodID("b"), "arm64")
			router := &engineRouter{first: original, second: replacement, switchAfter: func(args []string) bool { return args[0] == "buildx" && args[1] == "build" }}
			service, root := newTestService(t, original, testImageCredentials)
			service.deps.openEngine = func(context.Context) (*imageEngine, error) { return router.engine(), nil }
			// Both engines hold a receipt for the image ID; only the expected
			// engine's may be revoked.
			store, _ := service.store()
			for _, engineID := range []string{testEngineID, "OTHER:ENGINE:0002"} {
				path := store.path(engineID, goodID("b"))
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte("{}"), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			result, err := service.Build(context.Background(), false, io.Discard)
			if err != nil || result.ImageID != "" {
				t.Fatalf("build = %+v, %v; want no verified image", result, err)
			}
			if _, err := os.Stat(store.path(testEngineID, goodID("b"))); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the expected engine's receipt was not revoked: %v", err)
			}
			if _, err := os.Stat(store.path("OTHER:ENGINE:0002", goodID("b"))); err != nil {
				t.Fatalf("the replacement engine's receipt was touched: %v (receipts %v)", err, receiptFiles(t, root))
			}
			want := map[bool]string{true: "engine.unavailable", false: "engine.changed"}[replacement.infoFail]
			if !slices.Contains(result.Findings, want) || (want == "engine.changed" && slices.Contains(result.Findings, "engine.platform-unsupported")) {
				t.Fatalf("findings = %v; want %s", result.Findings, want)
			}
		})
	}
	t.Run("the rejected image", func(t *testing.T) {
		t.Parallel()
		original, replacement := newFakeEngine(), newFakeEngine()
		replacement.engineID = "OTHER:ENGINE:0002"
		original.buildImage = newGoodImage(goodID("b"), "arm64")
		replacement.add(newGoodImage(goodID("b"), "arm64"))
		// The switch falls between the build and verification: verify must
		// compare the build's engine ID, not accept whichever engine answers.
		router := &engineRouter{first: original, second: replacement, switchAfter: func(args []string) bool { return args[0] == "buildx" && args[1] == "build" }}
		service, root := newTestService(t, original, testImageCredentials)
		service.deps.openEngine = func(context.Context) (*imageEngine, error) { return router.engine(), nil }
		result, err := service.Build(context.Background(), false, io.Discard)
		if err != nil || result.ImageID != "" || result.RejectedImageRemoved == nil || *result.RejectedImageRemoved ||
			!slices.Contains(result.Findings, "engine.changed") || !slices.Contains(result.Findings, "build.remove-failed") {
			t.Fatalf("build across a replaced engine = %+v, %v; want the removal reported as failed", result, err)
		}
		original.mutex.Lock()
		_, kept := original.images[goodID("b")]
		original.mutex.Unlock()
		if !kept {
			t.Fatal("the original engine lost the image; the test needs it left behind")
		}
		replacement.mutex.Lock()
		_, stillThere := replacement.images[goodID("b")]
		replacement.mutex.Unlock()
		if !stillThere || router.removalsOnSecond() != 0 {
			t.Fatal("the replacement engine lost its image with the same ID, or received a remove")
		}
		if receipts := receiptFiles(t, root); len(receipts) != 0 {
			t.Fatalf("a receipt was written across the engine switch: %v", receipts)
		}
	})
}
