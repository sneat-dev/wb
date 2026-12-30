package gobuildtags

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestNoPackagesAcceptsOnlyGosOwnLine(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		output string
		want   bool
	}{
		"tagged-only module": {"go: warning: \"./...\" matched no packages\nno packages to vet\n", true},
		"CRLF":               {"no packages to vet\r\n", true},
		"nothing printed":    {"", false},
		"warning alone":      {"go: warning: \"./...\" matched no packages\n", false},
		"a finding quoting it": {
			"p/p.go:5:2: fmt.Println arg list ends with redundant newline: no packages to vet\n", false},
	} {
		if got := NoPackages(test.output); got != test.want {
			t.Errorf("%s: NoPackages(%q) = %v", name, test.output, got)
		}
	}
}

func TestVetCommandCarriesTheTagsAsOneArgument(t *testing.T) {
	t.Parallel()
	if got, want := (Tags{}).VetCommand(), []string{"go", "vet", "./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("plain: %q", got)
	}
	tags := Tags{Names: []string{"emulator", "slow"}, Source: "svc/.golangci.yml"}
	if got, want := tags.VetCommand(), []string{"go", "vet", "-tags=emulator,slow", "./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tagged: %q", got)
	}
	if got, want := tags.String(), "-tags=emulator,slow (svc/.golangci.yml)"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestDeclaredReadsTheConfigurationGolangciLintWouldUse(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		files  map[string]string
		module string
		want   Tags
	}{
		"none": {module: "svc"},
		"YAML at the repository root": {module: "a/svc",
			files: map[string]string{".golangci.yml": "run:\n  build-tags:\n    - emulator\n"},
			want:  Tags{Names: []string{"emulator"}, Source: ".golangci.yml"}},
		"the root module": {module: ".",
			files: map[string]string{".golangci.yaml": "run:\n  build-tags: [emulator, slow]\n"},
			want:  Tags{Names: []string{"emulator", "slow"}, Source: ".golangci.yaml"}},
		"TOML beside the module": {module: "svc",
			files: map[string]string{"svc/.golangci.toml": "[run]\nbuild-tags = [\"emulator\"]\n"},
			want:  Tags{Names: []string{"emulator"}, Source: "svc/.golangci.toml"}},
		"JSON indented with tabs": {module: "svc",
			files: map[string]string{"svc/.golangci.json": "{\n\t\"run\": {\"build-tags\": [\"emulator\"]}\n}\n"},
			want:  Tags{Names: []string{"emulator"}, Source: "svc/.golangci.json"}},
		"several tags in one entry": {module: "svc",
			files: map[string]string{".golangci.yml": "run:\n  build-tags: [\"emulator,slow\", \" \", \"a b\"]\n"},
			want:  Tags{Names: []string{"emulator", "slow", "a", "b"}, Source: ".golangci.yml"}},
		"the nearest file wins, tags or not": {module: "svc",
			files: map[string]string{"svc/.golangci.yml": "version: \"2\"\n", ".golangci.yml": "run:\n  build-tags: [emulator]\n"}},
		"a sibling module's file does not count": {module: "svc",
			files: map[string]string{"other/.golangci.yml": "run:\n  build-tags: [emulator]\n"}},
		"a module outside the repository": {module: "../elsewhere",
			files: map[string]string{".golangci.yml": "run:\n  build-tags: [emulator]\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "repo")
			write(t, root, test.files)
			got, err := Declared(root, filepath.Join(root, filepath.FromSlash(test.module)))
			if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Declared = %+v, %v; want %+v", got, err, test.want)
			}
		})
	}
}

func TestDeclaredFailsClosedOnAConfigurationItCannotRead(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		files map[string]string
		want  string
	}{
		"malformed":       {map[string]string{"svc/.golangci.yml": "run: [\n"}, "svc/.golangci.yml: "},
		"not a file":      {map[string]string{".golangci.toml/README": "x"}, ".golangci.toml: "},
		"tags not a list": {map[string]string{".golangci.yml": "run:\n  build-tags: {a: b}\n"}, ".golangci.yml: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			write(t, root, test.files)
			got, err := Declared(root, filepath.Join(root, "svc"))
			if err == nil || !strings.HasPrefix(err.Error(), test.want) || len(got.Names) != 0 {
				t.Fatalf("Declared = %+v, %v; want an error starting %q", got, err, test.want)
			}
		})
	}
}

func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
