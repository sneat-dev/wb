package agents

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
)

// This file reads the stream of `docker image save` and applies the layer part
// of the credential scan and the static part of the image contract
// (agent-container-image REQ: credential-scan, REQ: contract-paths,
// REQ: recipe-reproducible). Nothing an image controls is returned as text:
// findings carry only fixed identifiers, configured credential names, layer
// digests that WB computed and SHA-256 values that WB computed.

const (
	maxSaveDocumentBytes   = 16 << 20
	maxCapturedContent     = 1 << 20
	maxManifestBytes       = 64 << 10
	saveScanBufferBytes    = 64 << 10
	imageManifestPath      = "opt/wb-image/manifest.json"
	findingExactValue      = "credential.exact-value"
	fieldLayerName         = "layer.name"
	fieldLayerLinkTarget   = "layer.link-target"
	fieldLayerContent      = "layer.content"
	findingSaveStream      = "save.stream"
	findingSaveMissing     = "save.missing-layer"
	findingManifestMissing = "manifest.missing"
)

// findingSet is an ordered set of finding strings.
type findingSet map[string]struct{}

func (set findingSet) add(format string, args ...any) { set[fmt.Sprintf(format, args...)] = struct{}{} }

func (set findingSet) sorted() []string {
	out := make([]string, 0, len(set))
	for finding := range set {
		out = append(out, finding)
	}
	sort.Strings(out)
	return out
}

// needleWindow finds every configured credential value in a byte stream, across
// write boundaries.
type needleWindow struct {
	needles [][]byte
	hit     []bool
	tail    []byte
	buffer  []byte
	keep    int
}

func newNeedleWindow(snapshot credentialSnapshot) *needleWindow {
	window := &needleWindow{hit: make([]bool, len(snapshot))}
	for _, entry := range snapshot {
		window.needles = append(window.needles, []byte(entry.Value))
		window.keep = max(window.keep, len(entry.Value)-1)
	}
	return window
}

func (window *needleWindow) Write(data []byte) (int, error) {
	window.buffer = append(append(window.buffer[:0], window.tail...), data...)
	for index, needle := range window.needles {
		if !window.hit[index] && bytes.Contains(window.buffer, needle) {
			window.hit[index] = true
		}
	}
	start := max(len(window.buffer)-window.keep, 0)
	window.tail = append(window.tail[:0], window.buffer[start:]...)
	return len(data), nil
}

// reset starts a new stream without forgetting earlier hits.
func (window *needleWindow) reset() { window.tail = window.tail[:0] }

// inventoryEntry is one path of a layer, reduced to what the /opt inventory
// and the path checks need.
type inventoryEntry struct {
	Path    string
	Kind    byte // f file, d dir, l symlink, h hardlink, w whiteout, o opaque whiteout, x other
	Mode    int64
	UID     int
	GID     int
	Size    int64
	Link    string
	SHA     string
	Content []byte
}

// layerScan is one fully read layer.
type layerScan struct {
	DiffID  string
	Entries []inventoryEntry
}

// saveScan is everything one pass over a docker image save stream produced.
type saveScan struct {
	Layers      map[string]*layerScan
	Documents   map[string][]byte
	Findings    findingSet
	Credentials credentialSnapshot
}

// scanSaveStream reads the whole stream. A truncated or malformed stream is an
// error, never a partial pass.
func scanSaveStream(reader io.Reader, credentials credentialSnapshot) (*saveScan, error) {
	scan := &saveScan{Layers: map[string]*layerScan{}, Documents: map[string][]byte{}, Findings: findingSet{}, Credentials: credentials}
	window := newNeedleWindow(credentials)
	archive := tar.NewReader(reader)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the image save stream: %w", err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		if err := scan.readBlob(path.Clean(header.Name), archive, window); err != nil {
			return nil, err
		}
	}
	return scan, nil
}

// readBlob classifies one regular file of the save archive: a layer tar
// (possibly gzip), a JSON document, or something to skip.
func (scan *saveScan) readBlob(name string, source io.Reader, window *needleWindow) error {
	buffered := bufio.NewReaderSize(source, saveScanBufferBytes)
	head, _ := buffered.Peek(512)
	var body io.Reader = buffered
	if len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b {
		compressed, err := gzip.NewReader(buffered)
		if err != nil {
			return fmt.Errorf("read the image save stream: %w", err)
		}
		inner := bufio.NewReaderSize(compressed, saveScanBufferBytes)
		head, _ = inner.Peek(512)
		body = inner
	}
	switch {
	case looksLikeTar(head):
		layer, err := scan.scanLayer(body, window)
		if err != nil {
			return err
		}
		scan.Layers[name] = layer
	case len(head) > 0 && (head[0] == '{' || head[0] == '['):
		raw, err := io.ReadAll(io.LimitReader(body, maxSaveDocumentBytes+1))
		if err != nil || len(raw) > maxSaveDocumentBytes {
			return errors.New("read the image save stream: a document is unreadable or above its bound")
		}
		scan.Documents[name] = raw
	default:
		if _, err := io.Copy(io.Discard, body); err != nil {
			return fmt.Errorf("read the image save stream: %w", err)
		}
	}
	return nil
}

// looksLikeTar accepts a ustar header or an all-zero (empty) archive.
func looksLikeTar(head []byte) bool {
	if len(head) >= 262 && string(head[257:262]) == "ustar" {
		return true
	}
	return len(head) > 0 && len(head)%512 == 0 && len(bytes.Trim(head, "\x00")) == 0
}

// scanLayer reads one layer tar to its end.
func (scan *saveScan) scanLayer(body io.Reader, window *needleWindow) (*layerScan, error) {
	hash := sha256.New()
	tee := io.TeeReader(body, hash)
	archive := tar.NewReader(tee)
	layer := &layerScan{}
	var contentFindings []struct{ rule, sha string }
	var credentialNames, credentialLinks, credentialContent []int
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the image save stream: %w", err)
		}
		clean := strings.TrimPrefix(path.Clean("/"+header.Name), "/")
		for index, entry := range scan.Credentials {
			if strings.Contains(header.Name, entry.Value) {
				credentialNames = append(credentialNames, index)
			}
			if header.Linkname != "" && strings.Contains(header.Linkname, entry.Value) {
				credentialLinks = append(credentialLinks, index)
			}
		}
		entry := inventoryEntry{Path: clean, Kind: entryKind(header), Mode: header.Mode & 0o7777, UID: header.Uid, GID: header.Gid, Size: header.Size, Link: header.Linkname}
		base := path.Base(clean)
		if strings.HasPrefix(base, ".wh.") {
			entry.Kind = 'w'
			entry.Path = path.Join(path.Dir(clean), strings.TrimPrefix(base, ".wh."))
			if base == ".wh..wh..opq" {
				entry.Kind = 'o'
				entry.Path = path.Dir(clean)
			}
		}
		rule := forbiddenPathRule(clean)
		inOpt := clean == "opt" || strings.HasPrefix(clean, "opt/")
		var captured *bytes.Buffer
		if header.Typeflag == tar.TypeReg && (rule == "path.npmrc" || rule == "path.docker-config" || clean == imageManifestPath) {
			captured = &bytes.Buffer{}
		}
		if header.Typeflag == tar.TypeReg {
			fileHash := sha256.New()
			sinks := []io.Writer{window}
			if inOpt {
				sinks = append(sinks, fileHash)
			}
			if captured != nil {
				sinks = append(sinks, &limitedBuffer{buffer: captured, limit: maxCapturedContent})
			}
			window.reset()
			if _, err := io.Copy(io.MultiWriter(sinks...), archive); err != nil {
				return nil, fmt.Errorf("read the image save stream: %w", err)
			}
			for index, hit := range window.hit {
				if hit {
					credentialContent = append(credentialContent, index)
					window.hit[index] = false
				}
			}
			entry.SHA = hex.EncodeToString(fileHash.Sum(nil))
			if clean == imageManifestPath && captured.Len() <= maxManifestBytes {
				entry.Content = captured.Bytes()
			}
		}
		switch rule {
		case "":
		case "path.npmrc":
			if captured != nil && (bytes.Contains(captured.Bytes(), []byte("_authToken")) || bytes.Contains(captured.Bytes(), []byte("_auth"))) {
				contentFindings = append(contentFindings, struct{ rule, sha string }{rule, sha256Hex(clean)})
			}
		case "path.docker-config":
			if captured != nil && dockerConfigHasAuths(captured.Bytes()) {
				contentFindings = append(contentFindings, struct{ rule, sha string }{rule, sha256Hex(clean)})
			}
		default:
			contentFindings = append(contentFindings, struct{ rule, sha string }{rule, sha256Hex(clean)})
		}
		if inOpt || clean == "tmp" || entry.Kind == 'w' || entry.Kind == 'o' {
			layer.Entries = append(layer.Entries, entry)
		}
	}
	if _, err := io.Copy(io.Discard, tee); err != nil {
		return nil, fmt.Errorf("read the image save stream: %w", err)
	}
	layer.DiffID = "sha256:" + hex.EncodeToString(hash.Sum(nil))
	for _, index := range credentialNames {
		scan.Findings.add("%s credential=%s layer=%s field=%s", findingExactValue, scan.Credentials[index].Name, layer.DiffID, fieldLayerName)
	}
	for _, index := range credentialLinks {
		scan.Findings.add("%s credential=%s layer=%s field=%s", findingExactValue, scan.Credentials[index].Name, layer.DiffID, fieldLayerLinkTarget)
	}
	for _, index := range credentialContent {
		scan.Findings.add("%s credential=%s layer=%s field=%s", findingExactValue, scan.Credentials[index].Name, layer.DiffID, fieldLayerContent)
	}
	for _, item := range contentFindings {
		scan.Findings.add("%s layer=%s path-sha256=%s", item.rule, layer.DiffID, item.sha)
	}
	return layer, nil
}

type limitedBuffer struct {
	buffer *bytes.Buffer
	limit  int
}

func (limited *limitedBuffer) Write(data []byte) (int, error) {
	if room := limited.limit - limited.buffer.Len(); room > 0 {
		limited.buffer.Write(data[:min(room, len(data))])
	}
	return len(data), nil
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func entryKind(header *tar.Header) byte {
	switch header.Typeflag {
	case tar.TypeReg:
		return 'f'
	case tar.TypeDir:
		return 'd'
	case tar.TypeSymlink:
		return 'l'
	case tar.TypeLink:
		return 'h'
	default:
		return 'x'
	}
}

var (
	pathDshCredentials = regexp.MustCompile(`(^|/)\.dsh/\.credentials[^/]*$`)
	pathSSHKey         = regexp.MustCompile(`(^|/)\.ssh/id_[^/]*$`)
	pathConfigSecrets  = regexp.MustCompile(`(^|/)\.config/secrets/`)
	pathHomeEnvFile    = regexp.MustCompile(`^(root/|home/|etc/|\.config/|.*/\.config/|.*/home/).*\.env$`)
)

// forbiddenPathRule names the forbidden-path rule a layer path matches, or "".
// path.npmrc and path.docker-config are content rules, decided by the caller.
func forbiddenPathRule(clean string) string {
	base := path.Base(clean)
	switch {
	case pathDshCredentials.MatchString(clean):
		return "path.dsh-credentials"
	case base == ".git-credentials":
		return "path.git-credentials"
	case base == ".netrc":
		return "path.netrc"
	case base == ".npmrc":
		return "path.npmrc"
	case pathSSHKey.MatchString(clean) && !strings.HasSuffix(base, ".pub"):
		return "path.ssh-private-key"
	case strings.HasSuffix(clean, ".config/gh/hosts.yml"):
		return "path.gh-hosts"
	case strings.HasSuffix(clean, ".docker/config.json"):
		return "path.docker-config"
	case pathConfigSecrets.MatchString(clean):
		return "path.config-secrets"
	case pathHomeEnvFile.MatchString(clean):
		return "path.env-file"
	}
	return ""
}

// dockerConfigHasAuths reports a non-empty auths object.
func dockerConfigHasAuths(raw []byte) bool {
	var document struct {
		Auths map[string]json.RawMessage `json:"auths"`
	}
	return json.Unmarshal(raw, &document) == nil && len(document.Auths) > 0
}

// scanJSONDocument finds configured credential values in a JSON document: in
// its raw bytes, and in every object key and string value after decoding.
func scanJSONDocument(raw []byte, credentials credentialSnapshot) []int {
	hits := map[int]bool{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		if text, ok := token.(string); ok {
			for index, entry := range credentials {
				if strings.Contains(text, entry.Value) {
					hits[index] = true
				}
			}
		}
	}
	for index, entry := range credentials {
		if bytes.Contains(raw, []byte(entry.Value)) {
			hits[index] = true
		}
	}
	out := make([]int, 0, len(hits))
	for index := range hits {
		out = append(out, index)
	}
	sort.Ints(out)
	return out
}

// mergeInventory applies the layers in order and returns the merged entries
// (everything under /opt, and /tmp itself) sorted by path. As on extraction, a
// whiteout removes a path and its subtree, an opaque whiteout removes a
// directory's earlier contents, and a later layer that puts a non-directory at
// a path hides every earlier entry below it.
func mergeInventory(layers []*layerScan) []inventoryEntry {
	merged := map[string]inventoryEntry{}
	for _, layer := range layers {
		for _, entry := range layer.Entries {
			switch entry.Kind {
			case 'w':
				deleteTree(merged, entry.Path, true)
			case 'd':
				// A directory over a directory keeps the earlier contents.
			default:
				deleteTree(merged, entry.Path, false)
			}
		}
		for _, entry := range layer.Entries {
			if entry.Kind != 'w' && entry.Kind != 'o' {
				merged[entry.Path] = entry
			}
		}
	}
	out := make([]inventoryEntry, 0, len(merged))
	for _, entry := range merged {
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func deleteTree(merged map[string]inventoryEntry, root string, includeRoot bool) {
	for key := range merged {
		if strings.HasPrefix(key, root+"/") || (includeRoot && key == root) {
			delete(merged, key)
		}
	}
}

// inventoryDigest is the digest of the /opt inventory: path, type, mode, owner,
// size, link target and content hash, but no timestamps.
func inventoryDigest(inventory []inventoryEntry) string {
	hash := sha256.New()
	for _, entry := range inventory {
		if entry.Path != "opt" && !strings.HasPrefix(entry.Path, "opt/") {
			continue
		}
		_, _ = fmt.Fprintf(hash, "%s\t%c\t%o\t%d:%d\t%d\t%s\t%s\n", entry.Path, entry.Kind, entry.Mode, entry.UID, entry.GID, entry.Size, entry.Link, entry.SHA)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

var (
	contractRoots    = []string{"opt/agent", "opt/wb-dsh-profile"}
	contractRequired = []struct {
		path string
		kind byte
	}{
		{"opt/wb-dsh-profile", 'd'}, {"opt/wb-dsh-profile/package.json", 'f'},
		{"opt/wb-dsh-profile/pnpm-workspace.yaml", 'f'}, {"opt/wb-dsh-profile/cordis.yml", 'f'},
		{"opt/wb-dsh-profile/node_modules", 'l'}, {"opt/agent/node_modules", 'd'},
	}
)

// checkContractPaths applies REQ: contract-paths to the merged inventory.
func checkContractPaths(inventory []inventoryEntry, findings findingSet) {
	byPath := map[string]inventoryEntry{}
	for _, entry := range inventory {
		byPath[entry.Path] = entry
	}
	for _, required := range contractRequired {
		entry, ok := byPath[required.path]
		if !ok || entry.Kind != required.kind {
			findings.add("contract.paths-missing root=/%s", required.path)
		}
	}
	if link, ok := byPath["opt/wb-dsh-profile/node_modules"]; ok && link.Link != "/opt/agent/node_modules" {
		findings.add("contract.paths-link root=/opt/wb-dsh-profile")
	}
	for _, root := range contractRoots {
		for _, entry := range inventory {
			if entry.Path != root && !strings.HasPrefix(entry.Path, root+"/") {
				continue
			}
			if entry.UID != 0 || entry.GID != 0 {
				findings.add("contract.paths-owner root=/%s", root)
			}
			// A hardlink shares an inode whose mode its own header need not
			// tell, so none is accepted below a contract root; the recipe's
			// copy import produces none.
			if entry.Kind == 'h' {
				findings.add("contract.paths-hardlink root=/%s", root)
				continue
			}
			if entry.Kind == 'l' {
				continue
			}
			if entry.Mode&0o022 != 0 {
				findings.add("contract.paths-writable root=/%s", root)
			}
			readable := int64(0o004)
			if entry.Kind == 'd' {
				readable = 0o005
			}
			if entry.Mode&readable != readable {
				findings.add("contract.paths-unreadable root=/%s", root)
			}
		}
	}
}

// checkTmpDirectory applies the /tmp half of REQ: contract-worker-identity to
// the merged layers: WB creates the worker's directories under /tmp, so it
// must be a directory with mode 1777. The verify probe mounts its own /tmp, so
// this static check is what covers the image's.
func checkTmpDirectory(inventory []inventoryEntry, findings findingSet) {
	for _, entry := range inventory {
		if entry.Path == "tmp" && entry.Kind == 'd' && entry.Mode == 0o1777 {
			return
		}
	}
	findings.add("contract.tmp")
}

// imageManifest is /opt/wb-image/manifest.json.
type imageManifest struct {
	RecipeDigest   string `json:"recipe_digest"`
	Platform       string `json:"platform"`
	BaseImage      string `json:"base_image"`
	DebianSnapshot string `json:"debian_snapshot"`
	Node           string `json:"node"`
	Pnpm           string `json:"pnpm"`
	Dsh            string `json:"dsh"`
	Git            string `json:"git"`
	Go             string `json:"go"`
}
