package agents

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

var saveTestCredentials = credentialSnapshot{{Name: "p/KEY", Value: "very-secret-value-0001"}}

func scanArchive(t *testing.T, blobs ...tarEntry) (*saveScan, error) {
	t.Helper()
	return scanSaveStream(bytes.NewReader(buildTar(blobs)), saveTestCredentials)
}

func TestScanSaveStreamRefusesUnreadableArchives(t *testing.T) {
	t.Parallel()
	garbage := bytes.Repeat([]byte("garbage!"), 100)
	if _, err := scanSaveStream(bytes.NewReader(garbage), saveTestCredentials); err == nil {
		t.Fatal("a corrupt outer archive was accepted")
	}
	layer := buildTar([]tarEntry{fileEntry("opt/a", strings.Repeat("a", 4000))})
	truncated := buildTar([]tarEntry{fileEntry("blobs/sha256/x", string(layer))})
	for _, cut := range []int{len(layer) / 3, 1500} {
		if _, err := scanSaveStream(bytes.NewReader(truncated[:512+cut]), saveTestCredentials); err == nil {
			t.Fatalf("an archive cut inside a layer blob (%d) was accepted", cut)
		}
	}
	other := buildTar([]tarEntry{fileEntry("blobs/sha256/y", strings.Repeat("plain bytes ", 400))})
	if _, err := scanSaveStream(bytes.NewReader(other[:512+700]), saveTestCredentials); err == nil {
		t.Fatal("an archive cut inside an opaque blob was accepted")
	}
	document := buildTar([]tarEntry{fileEntry("manifest.json", `{"a":"`+strings.Repeat("x", 3000)+`"}`)})
	if _, err := scanSaveStream(bytes.NewReader(document[:512+700]), saveTestCredentials); err == nil {
		t.Fatal("an archive cut inside a document was accepted")
	}
	bad := append([]byte{0x1f, 0x8b}, bytes.Repeat([]byte{0xff}, 100)...)
	if _, err := scanArchive(t, fileEntry("blobs/sha256/z", string(bad))); err == nil {
		t.Fatal("a corrupt gzip layer was accepted")
	}
	zipped := gzipBytes(layer)
	zipped[len(zipped)-6] ^= 0xff // break the CRC32 that follows the tar
	if _, err := scanArchive(t, fileEntry("blobs/sha256/z", string(zipped))); err == nil {
		t.Fatal("a gzip layer with a bad checksum was accepted")
	}
	// A layer whose own tar is cut inside an entry.
	cutLayer := buildTar([]tarEntry{fileEntry("opt/a", strings.Repeat("a", 4000))})[:900]
	if _, err := scanArchive(t, fileEntry("blobs/sha256/c", string(cutLayer))); err == nil {
		t.Fatal("a layer cut inside a file was accepted")
	}
	// Directories and other entries of the outer archive are skipped.
	scan, err := scanArchive(t, dirEntry("blobs/"), fileEntry("manifest.json", `[]`), fileEntry("blobs/sha256/e", "plain"), fileEntry("blobs/sha256/f", string(layer)))
	if err != nil || len(scan.Layers) != 1 || len(scan.Documents) != 1 {
		t.Fatalf("scan = %+v, %v", scan, err)
	}
}

func TestScanLayerRecordsContentRulesWithoutEchoingPaths(t *testing.T) {
	t.Parallel()
	secret := saveTestCredentials[0].Value
	oversize := strings.Repeat("x", maxManifestBytes+10)
	layer := buildTar([]tarEntry{
		fileEntry("root/.npmrc", "registry=https://r/\n_auth=abc"),
		fileEntry("home/u/.npmrc", "registry=https://r/\n"),
		fileEntry("root/.docker/config.json", `{"auths":{"r":{}}}`),
		fileEntry("home/u/.docker/config.json", `{"auths":{}}`),
		fileEntry("root/.git-credentials", "x"),
		fileEntry("opt/wb-image/manifest.json", oversize),
		fileEntry("opt/data/"+secret+"/a", "x"),
		{name: "opt/hard", typ: tar.TypeLink, mode: 0o644, link: "opt/data/" + secret},
		{name: "opt/fifo", typ: tar.TypeFifo, mode: 0o644},
		fileEntry("opt/wb-image/split", strings.Repeat("a", 3000)+secret[:10]),
	})
	scan, err := scanArchive(t, fileEntry("blobs/sha256/l", string(layer)))
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(sortedKeys(scan.Findings), "\n")
	for _, want := range []string{"path.npmrc", "path.docker-config", "path.git-credentials", "layer.name", "layer.link-target"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("findings %q lack %q", joined, want)
		}
	}
	for _, leak := range []string{"root/", "home/u", "config.json", "/.git-credentials", secret} {
		if strings.Contains(joined, leak) {
			t.Fatalf("a finding echoes %q: %s", leak, joined)
		}
	}
	if strings.Count(joined, "path.npmrc") != 1 || strings.Count(joined, "path.docker-config") != 1 {
		t.Fatalf("a clean .npmrc or an auth-less docker config was reported: %s", joined)
	}
	for _, layer := range scan.Layers {
		for _, entry := range layer.Entries {
			if entry.Path == imageManifestPath && len(entry.Content) != 0 {
				t.Fatal("an oversized manifest was kept")
			}
		}
	}
}

func sortedKeys(set findingSet) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	return out
}

func TestForbiddenPathRules(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"root/.dsh/.credentials.yaml":  "path.dsh-credentials",
		"home/u/.git-credentials":      "path.git-credentials",
		"root/.netrc":                  "path.netrc",
		"home/u/.npmrc":                "path.npmrc",
		"root/.ssh/id_ed25519":         "path.ssh-private-key",
		"root/.ssh/id_ed25519.pub":     "",
		"root/.config/gh/hosts.yml":    "path.gh-hosts",
		"root/.docker/config.json":     "path.docker-config",
		"home/u/.config/secrets/x.txt": "path.config-secrets",
		"home/u/app/prod.env":          "path.env-file",
		"opt/agent/README.md":          "",
	} {
		if got := forbiddenPathRule(path); got != want {
			t.Fatalf("forbiddenPathRule(%q) = %q, want %q", path, got, want)
		}
	}
	if !dockerConfigHasAuths([]byte(`{"auths":{"r":{}}}`)) || dockerConfigHasAuths([]byte(`{"auths":{}}`)) || dockerConfigHasAuths([]byte(`x`)) {
		t.Fatal("dockerConfigHasAuths is wrong")
	}
	if got := entryKind(&tar.Header{Typeflag: tar.TypeFifo}); got != 'x' {
		t.Fatalf("entryKind = %c", got)
	}
}

func TestInventoryMergeAndContractChecks(t *testing.T) {
	t.Parallel()
	file := func(path string, mode int64) inventoryEntry { return inventoryEntry{Path: path, Kind: 'f', Mode: mode} }
	first := &layerScan{Entries: []inventoryEntry{file("opt/agent/a", 0o644), file("opt/agent/sub/b", 0o644), file("opt/wb-dsh-profile/c", 0o644)}}
	second := &layerScan{Entries: []inventoryEntry{{Path: "opt/agent/a", Kind: 'w'}, {Path: "opt/agent/sub", Kind: 'o'}, file("opt/agent/sub/new", 0o644)}}
	merged := mergeInventory([]*layerScan{first, second})
	var paths []string
	for _, entry := range merged {
		paths = append(paths, entry.Path)
	}
	if strings.Join(paths, ",") != "opt/agent/sub/new,opt/wb-dsh-profile/c" {
		t.Fatalf("merged = %v", paths)
	}

	good := func() []inventoryEntry {
		return []inventoryEntry{
			{Path: "opt/wb-dsh-profile", Kind: 'd', Mode: 0o755}, file("opt/wb-dsh-profile/package.json", 0o644),
			file("opt/wb-dsh-profile/pnpm-workspace.yaml", 0o644), file("opt/wb-dsh-profile/cordis.yml", 0o644),
			{Path: "opt/wb-dsh-profile/node_modules", Kind: 'l', Link: "/opt/agent/node_modules", Mode: 0o777},
			{Path: "opt/agent/node_modules", Kind: 'd', Mode: 0o755},
		}
	}
	check := func(entries []inventoryEntry) string {
		findings := findingSet{}
		checkContractPaths(entries, findings)
		return strings.Join(sortedKeys(findings), ",")
	}
	if got := check(good()); got != "" {
		t.Fatalf("a good inventory has findings %q", got)
	}
	cases := map[string]func([]inventoryEntry) []inventoryEntry{
		"contract.paths-link root=/opt/wb-dsh-profile": func(e []inventoryEntry) []inventoryEntry { e[4].Link = "/elsewhere"; return e },
		"contract.paths-owner root=/opt/agent":         func(e []inventoryEntry) []inventoryEntry { e[5].UID = 1000; return e },
		"contract.paths-writable root=/opt/agent":      func(e []inventoryEntry) []inventoryEntry { e[5].Mode = 0o775 | 0o2; return e },
		"contract.paths-unreadable root=/opt/agent":    func(e []inventoryEntry) []inventoryEntry { e[5].Mode = 0o750; return e },
		"contract.paths-missing":                       func(e []inventoryEntry) []inventoryEntry { return e[:3] },
	}
	for want, change := range cases {
		if got := check(change(good())); !strings.Contains(got, want) {
			t.Fatalf("findings %q lack %q", got, want)
		}
	}
	// A hard link's own header carries no trustworthy mode: one under a
	// contract root is refused outright.
	hard := append(good(), inventoryEntry{Path: "opt/agent/h", Kind: 'h', Mode: 0o600})
	if got := check(hard); !strings.Contains(got, "contract.paths-hardlink root=/opt/agent") {
		t.Fatalf("a hard link under a contract root = %q", got)
	}
	if inventoryDigest(good()) == inventoryDigest(hard) {
		t.Fatal("the inventory digest ignores entries")
	}
}

func TestVerifyRefusesInconsistentSaveDocuments(t *testing.T) {
	t.Parallel()
	id := goodID("a")
	secret := saveTestCredentials[0].Value
	cases := []struct {
		name  string
		setup func(*fakeImg)
		want  string
	}{
		{"a manifest that is not JSON", func(i *fakeImg) { i.rawManifest = []byte(`{"x":`) }, findingSaveStream},
		{"two manifests", func(i *fakeImg) { i.rawManifest = []byte(`[{},{}]`) }, findingSaveStream},
		{"a missing layer blob", func(i *fakeImg) {
			config := i.configDocument()
			i.rawManifest = []byte(`[{"Config":"blobs/sha256/` + testSHA(config) + `","Layers":["blobs/sha256/absent"]}]`)
		}, findingSaveMissing},
		{"a credential in manifest.json", func(i *fakeImg) {
			config := i.configDocument()
			i.rawManifest = []byte(`[{"Config":"blobs/sha256/` + testSHA(config) + `","Layers":["blobs/sha256/` + testSHA(i.layers[0]) + `"],"RepoTags":["` + secret + `"]}]`)
		}, "layer.content"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			engine := newFakeEngine()
			image := engine.add(newGoodImage(id, "arm64"))
			testCase.setup(image)
			service, _ := newTestService(t, engine, saveTestCredentials)
			result := verifyFindings(t, service, id)
			want := testCase.want
			if want == "layer.content" {
				want = "credential=p/KEY field=config.json"
			}
			if result.Status != ImageStatusInvalid || !hasFinding(result, want) {
				t.Fatalf("verify = %+v, want %q", result, want)
			}
		})
	}
}

func TestVerifyReadsTheEngineAndPlatformStrictly(t *testing.T) {
	t.Parallel()
	engine := newFakeEngine()
	engine.add(newGoodImage(goodID("a"), "arm64"))
	engine.infoOut = "one two\n"
	service, _ := newTestService(t, engine, saveTestCredentials)
	if result := verifyFindings(t, service, goodID("a")); !hasFinding(result, "engine.unavailable") {
		t.Fatalf("verify = %+v", result)
	}
}

func TestProbeReapsAnAttachClientThatIgnoresItsClosedStdin(t *testing.T) {
	t.Parallel()
	engine := newFakeEngine()
	engine.attachHang = true
	engine.add(newGoodImage(goodID("a"), "arm64"))
	service, _ := newTestService(t, engine, saveTestCredentials)
	service.deps.probeReap = 20 * time.Millisecond
	if result := verifyFindings(t, service, goodID("a")); result.Status != ImageStatusCurrent {
		t.Fatalf("verify = %+v", result)
	}
}

func TestProbeRefusesAnEngineInjectedVariableBeforeAnyCommand(t *testing.T) {
	t.Parallel()
	engine := newFakeEngine()
	engine.injectEnv = []string{"HTTP_PROXY=http://user:pw@proxy.invalid:3128"}
	engine.add(newGoodImage(goodID("a"), "arm64"))
	service, _ := newTestService(t, engine, saveTestCredentials)
	result := verifyFindings(t, service, goodID("a"))
	if result.Status != ImageStatusInvalid || !hasFinding(result, "container.env-unexpected name-sha256="+sha256Hex("HTTP_PROXY")) || len(engine.callsWith("exec")) != 0 {
		t.Fatalf("verify = %+v", result)
	}
	if hasFinding(result, "HTTP_PROXY") || hasFinding(result, "pw") {
		t.Fatalf("a finding names the injected variable: %+v", result.Findings)
	}
}

//nolint:paralleltest // replaces the imagePipe package seam
func TestProbeStartFailsWhenThePipeCannotBeMade(t *testing.T) {
	previous := imagePipe
	imagePipe = func() (r, w *os.File, err error) { return nil, nil, errors.New("no descriptors") }
	t.Cleanup(func() { imagePipe = previous })
	engine := newFakeEngine()
	engine.add(newGoodImage(goodID("a"), "arm64"))
	service, _ := newTestService(t, engine, saveTestCredentials)
	if result := verifyFindings(t, service, goodID("a")); !hasFinding(result, "probe.start") {
		t.Fatalf("verify = %+v", result)
	}
	_ = context.Background()
}

// A later layer that replaces a directory with a link or a file hides the
// directory's children on extraction, so the merged inventory drops them and
// the contract checks see the replacement.
func TestMergeInventoryDropsTheChildrenOfAReplacedDirectory(t *testing.T) {
	t.Parallel()
	lower := func() *layerScan {
		return &layerScan{Entries: []inventoryEntry{
			{Path: "opt/agent", Kind: 'd', Mode: 0o755},
			{Path: "opt/agent/node_modules", Kind: 'd', Mode: 0o755},
			{Path: "opt/wb-dsh-profile", Kind: 'd', Mode: 0o755},
			{Path: "opt/wb-dsh-profile/package.json", Kind: 'f', Mode: 0o644},
			{Path: "opt/wb-dsh-profile/pnpm-workspace.yaml", Kind: 'f', Mode: 0o644},
			{Path: "opt/wb-dsh-profile/cordis.yml", Kind: 'f', Mode: 0o644},
			{Path: "opt/wb-dsh-profile/node_modules", Kind: 'l', Mode: 0o777, Link: "/opt/agent/node_modules"},
		}}
	}
	for name, replacement := range map[string]inventoryEntry{
		"a symlink to a writable tree": {Path: "opt/agent", Kind: 'l', Mode: 0o777, Link: "/var/tmp/agent"},
		"a regular file":               {Path: "opt/agent", Kind: 'f', Mode: 0o644},
	} {
		merged := mergeInventory([]*layerScan{lower(), {Entries: []inventoryEntry{replacement}}})
		for _, entry := range merged {
			if entry.Path == "opt/agent/node_modules" {
				t.Fatalf("%s: the replaced directory's child survived the merge", name)
			}
		}
		findings := findingSet{}
		checkContractPaths(merged, findings)
		if len(findings.sorted()) == 0 {
			t.Fatalf("%s: the contract accepted /opt/agent replaced by %c", name, replacement.Kind)
		}
	}
	// A directory re-declared by a later layer keeps its children.
	merged := mergeInventory([]*layerScan{lower(), {Entries: []inventoryEntry{{Path: "opt/agent", Kind: 'd', Mode: 0o755}}}})
	kept := false
	for _, entry := range merged {
		kept = kept || entry.Path == "opt/agent/node_modules"
	}
	if !kept {
		t.Fatal("a re-declared directory lost its children")
	}
}
