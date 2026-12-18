package cmdcatalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// FeatureSpec is one WB feature specification, spec/features/<id>, with the
// lifecycle status its README declares.
type FeatureSpec struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// LoadFeatureSpecs reads <id>/README.md from fsys (rooted at spec/features)
// and returns every feature sorted by id. The status comes from the README's
// front matter, falling back to its **Status:** line; it is "" when neither
// is present. A nil fsys has no features.
func LoadFeatureSpecs(fsys fs.FS) []FeatureSpec {
	specs := []FeatureSpec{}
	if fsys == nil {
		return specs
	}
	readmes, _ := fs.Glob(fsys, "*/README.md")
	for _, readme := range readmes {
		data, err := fs.ReadFile(fsys, readme)
		if err != nil {
			continue
		}
		specs = append(specs, FeatureSpec{ID: path.Dir(readme), Status: featureStatus(string(data))})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].ID < specs[j].ID })
	return specs
}

func featureStatus(readme string) string {
	lines := strings.Split(strings.ReplaceAll(readme, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[0] == "---" {
		for _, line := range lines[1:] {
			if line == "---" {
				break
			}
			if value, found := strings.CutPrefix(line, "status:"); found {
				return strings.TrimSpace(value)
			}
		}
	}
	for _, line := range lines {
		if value, found := strings.CutPrefix(line, "**Status:**"); found {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// FeatureManifestGenerator is the command that regenerates the feature
// manifest, spec/features/manifest.json.
const FeatureManifestGenerator = "go test ./cmd/wb -run '^TestFeatureSpecManifestIsFresh$' -update-feature-manifest"

type featureManifest struct {
	GeneratedBy string        `json:"generated_by"`
	Features    []FeatureSpec `json:"features"`
}

// FeatureManifest encodes specs as the manifest wb embeds in place of the
// feature READMEs: the export needs only each id and status, and a prose edit
// to a README then changes no input of the binary. Its bytes depend only on
// specs.
// specscore: feature/modern-cli-help-discovery#req:command-reference-export
func FeatureManifest(specs []FeatureSpec) []byte {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(featureManifest{GeneratedBy: FeatureManifestGenerator, Features: nonNilSpecs(specs)})
	return out.Bytes()
}

// ParseFeatureManifest decodes a manifest FeatureManifest wrote.
func ParseFeatureManifest(data []byte) ([]FeatureSpec, error) {
	var manifest featureManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("feature manifest: %w", err)
	}
	return nonNilSpecs(manifest.Features), nil
}
