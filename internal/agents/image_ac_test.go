package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentimage "github.com/sneat-dev/wb/images/agent"
)

const (
	acEnvCredential  = "sk-test-credential-value-123456"
	acFileCredential = "file-credential-value-abcdef"
)

// acCredentialHost writes a wb.yaml with one credential_env and one
// credential_file provider, and a dsh profile that makes the env provider the
// one a contained run needs, and returns a service that resolves them through
// the real loader.
func acCredentialHost(t *testing.T, engine *fakeEngine) (*ImageService, string, string) {
	t.Helper()
	directory := t.TempDir()
	t.Setenv("DEEPSEEK_API_KEY", acEnvCredential)
	t.Setenv("OPENROUTER_API_KEY", "")
	credentialFile := filepath.Join(directory, "credential")
	if err := os.WriteFile(credentialFile, []byte(acFileCredential+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(directory, "wb.yaml")
	document := fmt.Sprintf("agents:\n  providers:\n    deepseek-official:\n      base_url: https://api.deepseek.com\n      credential_env: DEEPSEEK_API_KEY\n      wire_api: chat\n    filecred:\n      base_url: https://api.deepseek.com\n      credential_file: %s\n      wire_api: chat\n  profiles:\n    lane:\n      harness: dsh\n      model: deepseek-chat\n", credentialFile)
	if err := os.WriteFile(configPath, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	service, _ := newTestService(t, engine, nil)
	service.deps.loadCredentials = func() (credentialSnapshot, error) { return loadCredentialSnapshot(configPath) }
	service.deps.configPath = func() string { return configPath }
	return service, credentialFile, configPath
}

func jsonEscape(text string) string {
	var out strings.Builder
	for _, character := range text {
		fmt.Fprintf(&out, `\u%04x`, character)
	}
	return out.String()
}

func receiptFiles(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, _ error) error {
		if entry != nil && !entry.IsDir() && strings.HasSuffix(path, ".json") {
			found = append(found, path)
		}
		return nil
	})
	return found
}

// assertNoLeak fails when the text contains a credential value, a 12-byte
// fragment of one, or any of the image-controlled strings.
func assertNoLeak(t *testing.T, what, text string, controlled ...string) {
	t.Helper()
	for _, value := range []string{acEnvCredential, acFileCredential} {
		for start := 0; start+12 <= len(value); start++ {
			if strings.Contains(text, value[start:start+12]) {
				t.Fatalf("%s contains a fragment of a credential: %q", what, value[start:start+12])
			}
		}
	}
	for _, item := range controlled {
		if item != "" && strings.Contains(text, item) {
			t.Fatalf("%s contains the image-controlled string %q", what, item)
		}
	}
}

//nolint:paralleltest // acCredentialHost sets the provider credential with t.Setenv
func TestAC_credential_in_image_is_refused(t *testing.T) {
	digestShaped := "sha256:" + strings.Repeat("c", 64)
	versionShaped := "v24.22.1"
	base := newGoodImage(goodID("a"), "arm64")

	withGzip := base.derive(goodID("1"), fileEntry("home/u/notes.txt", "token="+acEnvCredential))
	withGzip.gzipLayers = true
	escaped := newGoodImage(goodID("2"), "arm64")
	escaped.labels = map[string]string{"owner": "PLACEHOLDER"}
	escaped.rawInspect = []byte(strings.Replace(string(escaped.inspectDocument()), "PLACEHOLDER", jsonEscape(acEnvCredential), 1))
	escaped.rawConfig = []byte(strings.Replace(string(escaped.configDocument()), "PLACEHOLDER", jsonEscape(acEnvCredential), 1))
	if strings.Contains(string(escaped.rawInspect), acEnvCredential) || strings.Contains(string(escaped.rawConfig), acEnvCredential) {
		t.Fatal("the escaped fixture still contains the raw value")
	}
	deleted := base.derive(goodID("3"), fileEntry("root/.dsh/.credentials.yaml", "api: 1"))
	plain := deleted.derive(goodID("4"), fileEntry("root/.dsh/.wh..credentials.yaml", ""))
	opaque := deleted.derive(goodID("5"), fileEntry("root/.dsh/.wh..wh..opq", ""))
	envCredential := base.derive(goodID("6"))
	envCredential.env = append(envCredential.env, "DEEPSEEK_API_KEY="+acEnvCredential)
	shaped := base.derive(goodID("b"), fileEntry("root/.config/secrets/"+digestShaped, "x"))
	shaped.labels = map[string]string{digestShaped: "v"}
	shaped.env = append(shaped.env, versionShaped+"=1")
	cmd := base.derive(goodID("7"))
	cmd.cmd = []string{"sh", "-c", "echo " + acEnvCredential}
	label := base.derive(goodID("8"))
	label.labels = map[string]string{"owner": acFileCredential}

	cases := []struct {
		name       string
		image      *fakeImg
		layerIndex int // which layer's digest the finding must name; -1 for a field finding
		want       string
	}{
		{"value in a file", withGzip, 1, "credential=deepseek-official/DEEPSEEK_API_KEY"},
		{"file credential value in a file", base.derive(goodID("9"), fileEntry("home/u/n", acFileCredential)), 1, "credential=filecred/WB_AGENT_PROVIDER_CREDENTIAL"},
		{"value in Cmd", cmd, -1, "credential=deepseek-official/DEEPSEEK_API_KEY"},
		{"value in a label", label, -1, "credential=filecred/WB_AGENT_PROVIDER_CREDENTIAL"},
		{"value in a label with escapes", escaped, -1, "credential=deepseek-official/DEEPSEEK_API_KEY"},
		{"credentials deleted by a plain whiteout", plain, 1, "path.dsh-credentials"},
		{"credentials deleted by an opaque whiteout", opaque, 1, "path.dsh-credentials"},
		{"ENV with the credential name", envCredential, -1, "env.credential-name credential=DEEPSEEK_API_KEY"},
		{"npmrc with a token", base.derive(goodID("d"), fileEntry("root/.npmrc", "//r/:_authToken=abc")), 1, "path.npmrc"},
		{"file named like the value", base.derive(goodID("e"), fileEntry("tmp/"+acEnvCredential, "x")), 1, "field=layer.name"},
		{"symlink to the value", base.derive(goodID("f"), linkEntry("tmp/link", "/x/"+acEnvCredential)), 1, "field=layer.link-target"},
		{"digest and version shaped strings", shaped, 1, "path.config-secrets"},
	}
	for _, testCase := range cases {
		//nolint:paralleltest // acCredentialHost sets the provider credential with t.Setenv
		t.Run(testCase.name, func(t *testing.T) {
			engine := newFakeEngine()
			engine.add(testCase.image)
			service, _, _ := acCredentialHost(t, engine)
			root, _ := service.deps.receiptRoot()
			result, err := service.Verify(context.Background(), testCase.image.id)
			if err != nil || result.Status != ImageStatusInvalid {
				t.Fatalf("verify = %+v, %v; want invalid", result, err)
			}
			if len(receiptFiles(t, root)) != 0 {
				t.Fatal("a receipt was written for a rejected image")
			}
			text, _ := json.Marshal(result)
			joined := string(text) + strings.Join(flattenCalls(engine.calls), " ")
			assertNoLeak(t, "the result", joined, digestShaped, versionShaped, "notes.txt", "credentials.yaml")
			if !strings.Contains(strings.Join(result.Findings, "\n"), testCase.want) {
				t.Fatalf("findings %v do not contain %q", result.Findings, testCase.want)
			}
			named := false
			for _, finding := range result.Findings {
				if strings.Contains(finding, "layer="+testCase.image.diffIDs()[max(testCase.layerIndex, 0)]) || strings.Contains(finding, "field=") || strings.Contains(finding, "name-sha256=") {
					named = true
				}
			}
			if !named {
				t.Fatalf("no finding names a layer digest or field: %v", result.Findings)
			}
		})
	}

	//nolint:paralleltest // acCredentialHost sets the provider credential with t.Setenv
	t.Run("a digest-shaped architecture is never echoed", func(t *testing.T) {
		engine := newFakeEngine()
		image := engine.add(newGoodImage(goodID("a"), digestShaped))
		service, _, _ := acCredentialHost(t, engine)
		result, err := service.Verify(context.Background(), image.id)
		if err != nil || result.Status != ImageStatusInvalid || !strings.Contains(strings.Join(result.Findings, "\n"), "contract.platform") {
			t.Fatalf("verify = %+v, %v", result, err)
		}
		text, _ := json.Marshal(result)
		assertNoLeak(t, "the result", string(text), digestShaped, strings.TrimPrefix(digestShaped, "sha256:"))
		if result.Platform != "" {
			t.Fatalf("an unmatched platform was reported: %q", result.Platform)
		}
	})

	//nolint:paralleltest // acCredentialHost sets the provider credential with t.Setenv
	t.Run("an unset contained credential and a truncated save stream are invalid", func(t *testing.T) {
		engine := newFakeEngine()
		engine.add(base)
		service, _, _ := acCredentialHost(t, engine)
		t.Setenv("DEEPSEEK_API_KEY", "")
		result, _ := service.Verify(context.Background(), base.id)
		if result.Status != ImageStatusInvalid || result.Findings[0] != "credential.unresolved provider=deepseek-official" {
			t.Fatalf("verify with the contained provider's credential unset = %+v", result)
		}
		service, _, _ = acCredentialHost(t, engine)
		engine.saveCut = 3000
		result, _ = service.Verify(context.Background(), base.id)
		if result.Status != ImageStatusInvalid || result.Findings[0] != findingSaveStream {
			t.Fatalf("verify with a truncated stream = %+v", result)
		}
		// A stream cut cleanly before the manifest names a missing layer.
		engine.saveCut = 0
		engine.saveErr = fmt.Errorf("docker exited 1")
		result, _ = service.Verify(context.Background(), base.id)
		if result.Status != ImageStatusInvalid {
			t.Fatalf("verify with a failed save = %+v", result)
		}
	})

	//nolint:paralleltest // acCredentialHost sets the provider credential with t.Setenv
	t.Run("a build that fails verification prints no ID and removes the image", func(t *testing.T) {
		engine := newFakeEngine()
		engine.buildImage = base.derive(goodID("0"), fileEntry("home/u/n", acEnvCredential))
		engine.buildImage.id = goodID("0")
		service, _, _ := acCredentialHost(t, engine)
		result, err := service.Build(context.Background(), true, nil)
		if err != nil || result.ImageID != "" || result.RejectedImageRemoved == nil || !*result.RejectedImageRemoved {
			t.Fatalf("build = %+v, %v", result, err)
		}
		if _, still := engine.images[goodID("0")]; still {
			t.Fatal("the rejected image was not removed")
		}
		if len(result.Findings) == 0 || result.Findings[0] != "verify.invalid" {
			t.Fatalf("findings = %v", result.Findings)
		}
		// A failed removal is reported as a finding.
		delete(engine.images, goodID("0")) // so the next build creates it anew
		engine.rmImageErr = fmt.Errorf("busy")
		result, _ = service.Build(context.Background(), false, nil)
		if result.RejectedImageRemoved == nil || *result.RejectedImageRemoved || !strings.Contains(strings.Join(result.Findings, ","), "build.remove-failed") {
			t.Fatalf("build with a failed removal = %+v", result)
		}
	})
}

func flattenCalls(calls [][]string) []string {
	var out []string
	for _, call := range calls {
		out = append(out, call...)
	}
	return out
}

// The recipe is pinned and keyless, its digest follows every file, and its
// /opt inventory digest ignores what differs outside /opt between builds.
func TestAC_recipe_is_pinned_and_keyless_and_its_inventory_digest_ignores_paths_outside_opt(t *testing.T) {
	t.Parallel()
	dockerfile := agentimage.Dockerfile()
	// Pinned: the one FROM is the multi-platform index digest; the lockfile is
	// used frozen; every pin the binary expects is in the Dockerfile.
	if strings.Count(dockerfile, "\nFROM ")+strings.Count("\n"+dockerfile, "\nFROM ") < 1 || !strings.Contains(dockerfile, "FROM node:"+agentimage.NodeVersion+"-bookworm-slim@"+agentimage.BaseImageDigest+"\n") {
		t.Fatal("the base image is not pinned by its index digest")
	}
	for _, pin := range []string{"--frozen-lockfile", "pnpm-" + agentimage.PnpmVersion + ".tgz", agentimage.PnpmSHA256 + "  /tmp/pnpm.tgz\" | sha256sum -c", "go" + agentimage.GoVersion, agentimage.DebianSnapshot, "git=1:" + agentimage.GitVersion, "SOURCE_DATE_EPOCH="} {
		if !strings.Contains(dockerfile, pin) {
			t.Fatalf("the Dockerfile does not carry the pin %q", pin)
		}
	}
	for _, file := range agentimage.Files() {
		if file.Path == "profile/package.json" && !strings.Contains(string(file.Content), `"@deepseek-ai/dsh": "`+agentimage.DshVersion+`"`) {
			t.Fatal("the dsh version is not pinned in the profile manifest")
		}
	}
	// Keyless: no ARG, no secret or ssh mount, no build argument, every ENV name
	// declared, and no registry reference or push besides the base digest.
	declared := map[string]bool{}
	for _, name := range agentimage.DeclaredEnvNames {
		declared[name] = true
	}
	froms := 0
	for _, line := range strings.Split(dockerfile, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "ARG "), strings.Contains(trimmed, "--mount"), strings.Contains(trimmed, "--secret"),
			strings.Contains(trimmed, "--ssh"), strings.Contains(trimmed, "--build-arg"), strings.Contains(trimmed, "docker push"),
			strings.Contains(trimmed, "docker login"):
			t.Fatalf("the recipe uses a forbidden construct: %q", trimmed)
		case strings.HasPrefix(trimmed, "FROM "):
			froms++
			if !strings.Contains(trimmed, "@sha256:") {
				t.Fatal("a FROM line is not pinned by digest")
			}
		case strings.HasPrefix(trimmed, "ENV "):
			name, _, _ := strings.Cut(strings.TrimPrefix(trimmed, "ENV "), "=")
			if !declared[name] {
				t.Fatalf("ENV %s is not a declared recipe variable", name)
			}
		}
	}
	if froms != 1 {
		t.Fatalf("the recipe has %d FROM lines, want exactly the base image", froms)
	}
	instructions := 0
	for _, line := range strings.Split(dockerfile, "\n") {
		for _, keyword := range []string{"FROM ", "RUN ", "COPY "} {
			if strings.HasPrefix(line, keyword) {
				instructions++
			}
		}
	}
	if instructions != len(agentimage.Steps()) {
		t.Fatalf("%d instructions but %d named steps", instructions, len(agentimage.Steps()))
	}
	if agentimage.Digest() != agentimage.RecipeDigest {
		t.Fatalf("RecipeDigest must be %s", agentimage.Digest())
	}
	// The digest changes with any file's content, and with a rename.
	files := agentimage.Files()
	renamed := append([]agentimage.File(nil), files...)
	renamed[0].Path += "x"
	edited := append([]agentimage.File(nil), files...)
	edited[1].Content = append(append([]byte(nil), edited[1].Content...), '\n')
	for name, changed := range map[string][]agentimage.File{"rename": renamed, "edit": edited} {
		if agentimage.DigestOf(changed) == agentimage.RecipeDigest {
			t.Fatalf("a %s did not change the recipe digest", name)
		}
	}

	// Two fake builds that differ only outside /opt record the same recipe
	// digest and /opt inventory digest under different image IDs. This proves
	// the inventory calculation only, not that real builds reproduce: that
	// evidence is the two-build --no-cache comparison recorded on #1122. The
	// build context holds only embedded files.
	engine := newFakeEngine()
	first := newGoodImage(goodID("e"), "arm64")
	first.layers = append(first.layers, buildTar([]tarEntry{fileEntry("var/build-time", "one")}))
	engine.buildImage = first
	service, root := newTestService(t, engine, nil)
	built, err := service.Build(context.Background(), false, nil)
	if err != nil || built.ImageID != goodID("e") {
		t.Fatalf("first build = %+v, %v", built, err)
	}
	// One image per recipe per engine: the first is removed before a rebuild.
	delete(engine.images, goodID("e"))
	second := newGoodImage(goodID("f"), "arm64")
	second.layers = append(second.layers, buildTar([]tarEntry{fileEntry("var/build-time", "two")}))
	engine.buildImage = second
	again, err := service.Build(context.Background(), false, nil)
	if err != nil || again.ImageID != goodID("f") || again.ImageID == built.ImageID {
		t.Fatalf("second build = %+v, %v", again, err)
	}
	receipts := receiptFiles(t, root)
	if len(receipts) != 2 {
		t.Fatalf("receipts = %v", receipts)
	}
	var digests []string
	for _, path := range receipts {
		raw, _ := os.ReadFile(path)
		var receipt imageReceipt
		_ = json.Unmarshal(raw, &receipt)
		digests = append(digests, receipt.RecipeDigest+receipt.InventoryDigest)
	}
	if digests[0] != digests[1] || built.RecipeDigest != again.RecipeDigest {
		t.Fatalf("the two builds disagree: %v", digests)
	}
	for _, args := range engine.buildArgs {
		joined := strings.Join(args, " ")
		for _, forbidden := range []string{"--push", "--build-arg", "--secret", "--ssh", "--builder"} {
			if strings.Contains(joined, forbidden) {
				t.Fatalf("the build uses %s", forbidden)
			}
		}
	}
	listing := strings.Join(engine.contextListing, ",")
	for _, file := range agentimage.Files() {
		if !strings.Contains(listing, file.Path) {
			t.Fatalf("the build context lacks %s", file.Path)
		}
	}
	if len(engine.contextListing) != len(agentimage.Files())+1 {
		t.Fatalf("the build context holds %v, want only the embedded files and the recipe digest", engine.contextListing)
	}
}

func TestAC_image_meets_the_runtime_contract(t *testing.T) {
	t.Parallel()
	good := func(id string) *fakeImg { return newGoodImage(id, "arm64") }
	mutate := func(id string, change func(entries []tarEntry) []tarEntry) *fakeImg {
		img := good(id)
		img.layers = [][]byte{buildTar(change(goodLayerEntries("arm64")))}
		return img
	}
	setMode := func(name string, mode int64) func([]tarEntry) []tarEntry {
		return func(entries []tarEntry) []tarEntry {
			for index := range entries {
				if entries[index].name == name {
					entries[index].mode = mode
				}
			}
			return entries
		}
	}
	volume := good(goodID("5"))
	volume.volumes = map[string]any{"/data": struct{}{}}
	cases := []struct {
		name  string
		image *fakeImg
		setup func(*fakeEngine)
		want  string
	}{
		{"no timeout -k", good(goodID("1")), func(e *fakeEngine) { e.execExit = 71 }, "probe.watchdog"},
		{"unreadable node_modules", mutate(goodID("2"), setMode("opt/agent/node_modules/", 0o700)), nil, "contract.paths-unreadable root=/opt/agent"},
		{"writable profile", mutate(goodID("3"), setMode("opt/wb-dsh-profile/", 0o777)), nil, "contract.paths-writable root=/opt/wb-dsh-profile"},
		{"dsh off PATH", good(goodID("4")), func(e *fakeEngine) { e.execExit = 72 }, "probe.prepare"},
		{"another dsh version", good(goodID("6")), func(e *fakeEngine) { e.execOutput = "dsh=9.9.9\nnode=v24.22.1\ngit=git version 2.39.5\n" }, "pin.dsh-version"},
		{"declared VOLUME", volume, nil, "contract.volume"},
		{"missing tools", good(goodID("7")), func(e *fakeEngine) { e.execExit = 73 }, "probe.tools"},
		{"a failing probe", good(goodID("8")), func(e *fakeEngine) { e.execExit = 5 }, "probe.exec"},
		{"hanging dsh", good(goodID("9")), func(e *fakeEngine) { e.execHang = true }, "probe.timeout"},
		{"wrong pins", mutate(goodID("d"), func(entries []tarEntry) []tarEntry {
			for index := range entries {
				if entries[index].name == "opt/wb-image/manifest.json" {
					entries[index].body = strings.Replace(entries[index].body, agentimage.NodeVersion, "1.0.0", 1)
				}
			}
			return entries
		}), nil, "pin.node-version"},
		{"no manifest", mutate(goodID("f"), func(entries []tarEntry) []tarEntry { return entries[:len(entries)-1] }), nil, findingManifestMissing},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			engine := newFakeEngine()
			engine.add(testCase.image)
			if testCase.setup != nil {
				testCase.setup(engine)
			}
			service, root := newTestService(t, engine, testImageCredentials)
			service.deps.probeLifetime = 30 * 1000 * 1000
			service.deps.probeMargin = 30 * 1000 * 1000
			result, err := service.Verify(context.Background(), testCase.image.id)
			if err != nil || result.Status != ImageStatusInvalid || !strings.Contains(strings.Join(result.Findings, "\n"), testCase.want) {
				t.Fatalf("verify = %+v, %v; want a finding %q", result, err, testCase.want)
			}
			if engine.liveContainers() != 0 || len(receiptFiles(t, root)) != 0 {
				t.Fatal("a probe container or receipt remains")
			}
		})
	}

	t.Run("the recipe-built image is current and the probe is unprivileged", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(good(goodID("a")))
		service, _ := newTestService(t, engine, testImageCredentials)
		result, err := service.Verify(context.Background(), goodID("a"))
		if err != nil || result.Status != ImageStatusCurrent {
			t.Fatalf("verify = %+v, %v", result, err)
		}
		create := strings.Join(engine.callsWith("create")[0], " ")
		for _, want := range []string{"--network none", "--read-only", "--tmpfs /tmp:rw,exec", "--cap-drop ALL", "--no-healthcheck", "--pull=never", "--memory 1073741824", "--pids-limit 64", "--user 0:0"} {
			if !strings.Contains(create, want) {
				t.Fatalf("the probe container lacks %q: %s", want, create)
			}
		}
		for _, call := range engine.calls {
			if call[0] == "create" && strings.Contains(strings.Join(call, " "), "-v ") {
				t.Fatal("the probe has a mount")
			}
		}
		execution := engine.callsWith("exec")[0]
		if execution[2] != imageProbeUser {
			t.Fatalf("the probe ran as %s", execution[2])
		}
		if engine.liveContainers() != 0 {
			t.Fatal("a probe container remains")
		}
	})

	t.Run("cancelling verify ends and removes the probe container", func(t *testing.T) {
		t.Parallel()
		engine := newFakeEngine()
		engine.add(good(goodID("a")))
		engine.execHang = true
		service, _ := newTestService(t, engine, testImageCredentials)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			for len(engine.callsWith("exec")) == 0 {
			}
			cancel()
		}()
		result, _ := service.Verify(ctx, goodID("a"))
		if result.Status != ImageStatusInvalid || engine.liveContainers() != 0 {
			t.Fatalf("verify = %+v with %d live containers", result, engine.liveContainers())
		}
	})
}
