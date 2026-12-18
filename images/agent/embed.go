// Package agentimage embeds the recipe of the keyless agent container image
// (spec/features/agent-container-image) into the wb binary, next to the pins
// that the binary expects to find in an image built from it.
//
// A host with only an installed wb binary can therefore build the image, and
// the image always matches the binary that will admit it. The build context is
// materialized from these files alone.
package agentimage

import (
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"io/fs"
	"sort"
	"strings"
)

// files holds every recipe file. Keep this the only embed directive for the
// recipe: Digest is computed over exactly this tree.
//
//go:embed Dockerfile manifest.sh go.sha256 profile
var files embed.FS

// ContractRevision is the image contract revision this recipe implements.
const ContractRevision = "1"

// RecipeDigest is the SHA-256 (hex) of every recipe file; Digest recomputes it
// and a test fails when a recipe file changes without this constant changing.
const RecipeDigest = "e082785c0fd8ab77732937da4cf0df400ebb74a68e0d9f960d74fea26a314bd9"

// The pins an image built from this recipe records in its manifest. The
// Dockerfile carries the same values; a test keeps the two together.
const (
	BaseImageDigest = "sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c"
	DebianSnapshot  = "20261027T000000Z"
	NodeVersion     = "24.22.1"
	PnpmVersion     = "12.29.0"
	// PnpmSHA256 is the checksum of the registry tarball of PnpmVersion; the
	// recipe refuses any other bytes.
	PnpmSHA256 = "4548a52aa9ffc6cfe0e6c4f9cb3cd21a551743f2e9462bab8eb53de67a89c8d6"
	DshVersion = "0.1.1-rc.2"
	GitVersion = "2.39.5"
	GoVersion  = "1.27.3"
)

// DeclaredEnvNames is the complete set of environment variable names an image
// built from this recipe declares in its configuration.
var DeclaredEnvNames = []string{"PATH", "NODE_VERSION", "YARN_VERSION", "SOURCE_DATE_EPOCH"}

// File is one recipe file.
type File struct {
	Path    string
	Content []byte
}

// Files returns every recipe file in byte order of its relative path.
func Files() []File {
	var out []File
	// The embedded tree is fixed at build time, so walking and reading it
	// cannot fail.
	_ = fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, _ error) error {
		if entry.IsDir() {
			return nil
		}
		content, _ := files.ReadFile(path)
		out = append(out, File{Path: path, Content: content})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// DigestOf is the canonical digest of a file set: for each file in byte order
// of its path, the path length and bytes, then the content length and bytes.
func DigestOf(list []File) string {
	ordered := append([]File(nil), list...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Path < ordered[j].Path })
	hash := sha256.New()
	var length [8]byte
	for _, file := range ordered {
		binary.BigEndian.PutUint64(length[:], uint64(len(file.Path)))
		hash.Write(length[:])
		hash.Write([]byte(file.Path))
		binary.BigEndian.PutUint64(length[:], uint64(len(file.Content)))
		hash.Write(length[:])
		hash.Write(file.Content)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// Digest recomputes the recipe digest from the embedded files.
func Digest() string { return DigestOf(Files()) }

// Dockerfile returns the embedded Dockerfile text.
func Dockerfile() string {
	content, _ := files.ReadFile("Dockerfile")
	return string(content)
}

// Steps returns the recipe's own step names, in instruction order: the text
// after each "# step:" comment in the Dockerfile. Build progress shows only
// these names.
func Steps() []string {
	var steps []string
	for _, line := range strings.Split(Dockerfile(), "\n") {
		if name, ok := strings.CutPrefix(line, "# step: "); ok {
			steps = append(steps, strings.TrimSpace(name))
		}
	}
	return steps
}
