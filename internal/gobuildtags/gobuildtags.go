// Package gobuildtags lets WB's Go checks handle a module whose every Go
// file is behind a build tag (an emulator or e2e test module).
//
// `go vet ./...` exits 1 there with "no packages to vet": nothing is wrong
// with the code, Go was only never told which tags to use. The callers — the
// managed pre-push hook and the local-check recipe — run the plain vet first
// and act only on that answer. A module with any ordinary Go file never gives
// it, so such a module is always vetted exactly as Go does by default.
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

// NoPackages reports whether the output of a failed go vet says that Go
// selected no package at all. Go prints the message on a line of its own; a
// finding that merely quotes it starts with a source position.
func NoPackages(vetOutput string) bool {
	for _, line := range strings.Split(vetOutput, "\n") {
		if strings.TrimRight(line, "\r") == "no packages to vet" {
			return true
		}
	}
	return false
}

// Tags are the build tags a repository's own configuration declares.
type Tags struct {
	Names []string
	// Source is the declaring file, relative to the repository root.
	Source string
}

// VetCommand is the go vet command over the whole module with these tags;
// without any it is Go's default.
func (t Tags) VetCommand() []string {
	if len(t.Names) == 0 {
		return []string{"go", "vet", "./..."}
	}
	return []string{"go", "vet", t.flag(), "./..."}
}

func (t Tags) flag() string { return "-tags=" + strings.Join(t.Names, ",") }

// String names the tags and where they were declared, for a message.
func (t Tags) String() string { return t.flag() + " (" + t.Source + ")" }

// golangciFiles are golangci-lint's configuration names, in the order it
// tries them within one directory.
var golangciFiles = []struct {
	name   string
	decode func([]byte, any) error
}{
	{".golangci.json", json.Unmarshal},
	{".golangci.toml", toml.Unmarshal},
	{".golangci.yaml", yaml.Unmarshal},
	{".golangci.yml", yaml.Unmarshal},
}

// Declared returns run.build-tags from the golangci-lint configuration that
// applies to the module: the nearest one walking up from its directory to
// the repository root. golangci-lint uses that file alone, so a nearer file
// without tags hides a farther one. It returns no tags when no file applies,
// and an error when the file that does cannot be read.
func Declared(repoRoot, moduleDir string) (Tags, error) {
	dir, err := filepath.Rel(repoRoot, moduleDir)
	if err != nil || !filepath.IsLocal(dir) {
		return Tags{}, nil // a module outside the repository (go.work "use ../x")
	}
	for ; ; dir = filepath.Dir(dir) {
		for _, file := range golangciFiles {
			source := filepath.ToSlash(filepath.Join(dir, file.name))
			data, err := os.ReadFile(filepath.Join(repoRoot, dir, file.name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			var config struct {
				Run struct {
					BuildTags []string `json:"build-tags" toml:"build-tags" yaml:"build-tags"`
				} `json:"run" toml:"run" yaml:"run"`
			}
			if err == nil {
				err = file.decode(data, &config)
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
