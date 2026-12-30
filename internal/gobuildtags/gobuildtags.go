// Package gobuildtags lets WB's Go checks handle a module whose every Go
// file is behind a build tag (an emulator or e2e test module).
//
// `go vet ./...` fails there with "no packages to vet": nothing is wrong with
// the code, Go was only never told which tags to use. The callers — the
// managed pre-push hook and the local-check recipe — run the plain vet first,
// and only when it fails ask `go list ./...` whether the module holds any
// package. Vet's own output cannot answer that: a finding may print any text.
// A module with an ordinary Go file always lists a package, so it is only ever
// vetted the way Go does by default.
package gobuildtags

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

// Tags are the build tags a repository's own configuration declares.
type Tags struct {
	Names []string
	// Source is the declaring file, relative to the repository root.
	Source string
}

// VetCommand is the go vet command over the whole module with these tags;
// without any it is Go's default.
func (t Tags) VetCommand() []string { return t.overModule("go", "vet") }

// ListArgs are the go arguments that print the packages VetCommand selects,
// one per line, and nothing when there is none. The format is stated because
// GOFLAGS may carry another, which could print nothing for a package.
func (t Tags) ListArgs() []string { return t.overModule("list", "-f={{.ImportPath}}") }

func (t Tags) overModule(args ...string) []string {
	if len(t.Names) > 0 {
		args = append(args, t.flag())
	}
	return append(args, "./...")
}

func (t Tags) flag() string { return "-tags=" + strings.Join(t.Names, ",") }

// String names the tags and where they were declared, for a message.
func (t Tags) String() string { return t.flag() + " (" + t.Source + ")" }

// golangciFiles are golangci-lint's configuration names, in the order it
// tries them within one directory. Like golangci-lint, a directory with such
// a name is passed over.
var golangciFiles = []struct {
	name   string
	decode func([]byte, any) error
}{
	{".golangci.json", json.Unmarshal},
	{".golangci.toml", toml.Unmarshal},
	{".golangci.yaml", yaml.Unmarshal},
	{".golangci.yml", yaml.Unmarshal},
}

type golangciConfig struct {
	Run struct {
		BuildTags []string `json:"build-tags" toml:"build-tags" yaml:"build-tags"`
	} `json:"run" toml:"run" yaml:"run"`
}

func (c *golangciConfig) read(path string, info fs.FileInfo, decode func([]byte, any) error) error {
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file") // reading a pipe or a device could block for ever
	}
	data, err := os.ReadFile(path)
	if err == nil {
		err = decode(data, c)
	}
	return err
}

// Declared returns run.build-tags from the golangci-lint configuration that
// applies to the module: the nearest one walking up from its directory to
// the repository root. golangci-lint uses that file alone, so a nearer file
// without tags hides a farther one. A file ignored reports, by its path
// relative to the repository root, is passed over: one that Git ignores is
// somebody's own, not the repository's. Declared returns no tags when no file
// applies, and an error when the file that does cannot be read.
func Declared(repoRoot, moduleDir string, ignored func(source string) bool) (Tags, error) {
	// Either path may be relative to the working directory: a go.work makes
	// module directories absolute whatever the repository path is.
	repoRoot, _ = filepath.Abs(repoRoot)
	moduleDir, _ = filepath.Abs(moduleDir)
	dir, err := filepath.Rel(repoRoot, moduleDir)
	if err != nil || !filepath.IsLocal(dir) {
		return Tags{}, nil // a module outside the repository (go.work "use ../x")
	}
	for ; ; dir = filepath.Dir(dir) {
		for _, file := range golangciFiles {
			source := filepath.ToSlash(filepath.Join(dir, file.name))
			path := filepath.Join(repoRoot, dir, file.name)
			info, err := os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) || (err == nil && info.IsDir()) || ignored(source) {
				continue
			}
			var config golangciConfig
			if err == nil {
				err = config.read(path, info, file.decode)
			}
			if err != nil {
				return Tags{}, fmt.Errorf("%s: %w", source, err)
			}
			var names []string
			for _, entry := range config.Run.BuildTags {
				names = append(names, strings.FieldsFunc(entry, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })...)
			}
			if len(names) == 0 {
				return Tags{}, nil
			}
			return Tags{Names: names, Source: source}, nil
		}
		if dir == "." {
			return Tags{}, nil
		}
	}
}
