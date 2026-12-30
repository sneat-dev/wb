package gobuildtags

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestVetAndListSelectTheSamePackages(t *testing.T) {
	t.Parallel()
	if got, want := (Tags{}).VetCommand(), []string{"go", "vet", "./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("plain vet: %q", got)
	}
	// The format is always stated: a GOFLAGS=-f=... could print nothing for a
	// package that is there.
	if got, want := (Tags{}).ListArgs(), []string{"list", "-f={{.ImportPath}}", "./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("plain list: %q", got)
	}
	tags := Tags{Names: []string{"emulator", "slow"}, Source: "svc/.golangci.yml"}
	if got, want := tags.VetCommand(), []string{"go", "vet", "-tags=emulator,slow", "./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tagged vet: %q", got)
	}
	if got, want := tags.ListArgs(), []string{"list", "-f={{.ImportPath}}", "-tags=emulator,slow", "./..."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tagged list: %q", got)
	}
	if got, want := tags.String(), "-tags=emulator,slow (svc/.golangci.yml)"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestDeclaredReadsTheConfigurationGolangciLintWouldUse(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		files   map[string]string
		ignored string
		module  string
		want    Tags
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
		"a file git ignores is not the repository's own": {module: "svc", ignored: "svc/.golangci.yml",
			files: map[string]string{"svc/.golangci.yml": "version: \"2\"\n", ".golangci.yml": "run:\n  build-tags: [emulator]\n"},
			want:  Tags{Names: []string{"emulator"}, Source: ".golangci.yml"}},
		"a directory with a configuration's name is not one": {module: "svc",
			files: map[string]string{"svc/.golangci.json/README": "x", "svc/.golangci.yml": "run:\n  build-tags: [emulator]\n"},
			want:  Tags{Names: []string{"emulator"}, Source: "svc/.golangci.yml"}},
		"a sibling module's file does not count": {module: "svc",
			files: map[string]string{"other/.golangci.yml": "run:\n  build-tags: [emulator]\n"}},
		"a module outside the repository": {module: "../elsewhere",
			files: map[string]string{".golangci.yml": "run:\n  build-tags: [emulator]\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "repo")
			write(t, root, test.files)
			got, err := Declared(root, filepath.Join(root, filepath.FromSlash(test.module)), func(source string) bool { return source == test.ignored })
			if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Declared = %+v, %v; want %+v", got, err, test.want)
			}
		})
	}
}

// `--worktree .` gives a relative repository path, while a go.work makes the
// module directories absolute. The module is still inside the repository.
func TestDeclaredAcceptsARelativeRepositoryPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write(t, root, map[string]string{".golangci.yml": "run:\n  build-tags: [emulator]\n"})
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, root)
	if err != nil {
		t.Skipf("the temporary directory is not reachable by a relative path: %v", err)
	}
	want := Tags{Names: []string{"emulator"}, Source: ".golangci.yml"}
	if got, err := Declared(relative, filepath.Join(root, "svc"), nothingIgnored); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Declared = %+v, %v; want %+v", got, err, want)
	}
}

func TestDeclaredFailsClosedOnAConfigurationItCannotRead(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		files map[string]string
		want  string
	}{
		"malformed":       {map[string]string{"svc/.golangci.yml": "run: [\n"}, "svc/.golangci.yml: "},
		"tags not a list": {map[string]string{".golangci.yml": "run:\n  build-tags: {a: b}\n"}, ".golangci.yml: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			write(t, root, test.files)
			got, err := Declared(root, filepath.Join(root, "svc"), nothingIgnored)
			if err == nil || !strings.HasPrefix(err.Error(), test.want) || len(got.Names) != 0 {
				t.Fatalf("Declared = %+v, %v; want an error starting %q", got, err, test.want)
			}
		})
	}
}

// A configuration that is not a plain file (a device, a pipe) could block the
// check for ever, so it is refused rather than read.
func TestDeclaredRefusesAConfigurationThatIsNotAPlainFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("creating a symlink needs a privilege on Windows")
	}
	root := t.TempDir()
	if err := os.Symlink(os.DevNull, filepath.Join(root, ".golangci.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := Declared(root, root, nothingIgnored); err == nil || err.Error() != ".golangci.yml: not a regular file" {
		t.Fatalf("err = %v", err)
	}
}

func nothingIgnored(string) bool { return false }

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
