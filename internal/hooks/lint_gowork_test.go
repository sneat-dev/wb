package hooks

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// workspaceAt answers `go env GOWORK` the way Go does when every module
// directory sits under one go.work at the repository root.
func (h *lintHarness) workspaceAt(goWork string) {
	h.goWork = func(string) (string, error) { return goWork + "\n", nil }
}

// A module a repository's go.work deliberately leaves out of its use list
// cannot be loaded by "go vet ./..." from its own directory ("directory
// prefix . does not contain modules listed in go.work"), so the push hook
// skips it with a note instead of blocking the push. (sneat-co/commitius:
// apps/commitius-app-e2e/ibetican-trackus-local, go.work "use ./backend".)
func TestGoPrePushSkipsAModuleTheRepositoryGoWorkLeavesOut(t *testing.T) {
	t.Parallel()
	h := newLintHarness(t, t.TempDir())
	h.files(map[string]string{
		"go.work":                   "go 1.24\n\nuse ./backend\n",
		"backend/go.mod":            "module b\n",
		"apps/e2e/isolated/go.mod":  "module i\n",
		"apps/e2e/isolated/main.go": "package main\n",
	})
	h.workspaceAt(filepath.Join(h.repo, "go.work"))
	stdin := h.push(sha('a'), sha('0'), "apps/e2e/isolated/go.mod", "backend/a.go")
	linter := h.plantLinter("go1.27.4", DefaultGolangciLintVersion)
	if code := h.runWithStdin("pre-push", "go", stdin); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	want := []string{"backend|go vet ./...", "backend|" + linter + " run ./..."}
	if !reflect.DeepEqual(h.calls, want) {
		t.Fatalf("calls\n got %q\nwant %q", h.calls, want)
	}
	note := "WB hook: module apps/e2e/isolated skipped: not in go.work (" + filepath.Join(h.repo, "go.work") + " does not use it"
	if !strings.Contains(h.stderr.String(), note) {
		t.Fatalf("stderr lacks %q:\n%s", note, h.stderr.String())
	}
}

// Every way a go.work can name a module counts as listing it: "./dir",
// "dir", "." for the root module, an absolute path, and a use block; an
// entry for a directory that no longer exists matches nothing.
func TestGoPrePushChecksEveryModuleTheGoWorkLists(t *testing.T) {
	t.Parallel()
	h := newLintHarness(t, t.TempDir())
	h.files(map[string]string{
		"go.mod": "module r\n", "a/go.mod": "module a\n", "b/go.mod": "module b\n", "c/go.mod": "module c\n",
	})
	h.files(map[string]string{
		"go.work": "go 1.24\n\nuse (\n\t./gone\n\t.\n\t./a\n\tb\n\t" + filepath.ToSlash(filepath.Join(h.repo, "c")) + "\n)\n",
	})
	h.workspaceAt(filepath.Join(h.repo, "go.work"))
	stdin := h.push(sha('a'), sha('0'), "r.go", "a/a.go", "b/b.go", "c/c.go")
	linter := h.plantLinter("go1.27.4", DefaultGolangciLintVersion)
	if code := h.runWithStdin("pre-push", "go", stdin); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr.String())
	}
	var want []string
	for _, module := range []string{".", "a", "b", "c"} {
		want = append(want, module+"|go vet ./...", module+"|"+linter+" run ./...")
	}
	if !reflect.DeepEqual(h.calls, want) {
		t.Fatalf("calls\n got %q\nwant %q", h.calls, want)
	}
	if strings.Contains(h.stderr.String(), "not in go.work") {
		t.Fatalf("a listed module was skipped: %s", h.stderr.String())
	}
}

// Without a go.work Go honours — none at all, GOWORK=off (the hook's own
// isolation for a repository that does not track its go.work), or a
// go.work Go itself would reject — the hook vets and lints as before and
// leaves any workspace error for Go to report.
func TestGoPrePushChecksTheModuleWhenNoUsableGoWorkApplies(t *testing.T) {
	t.Parallel()
	for name, configure := range map[string]func(h *lintHarness){
		"no go.work":         func(*lintHarness) {},
		"GOWORK=off":         func(h *lintHarness) { h.workspaceAt("off") },
		"go env fails":       func(h *lintHarness) { h.goWork = func(string) (string, error) { return "", errors.New("no go") } },
		"go.work unreadable": func(h *lintHarness) { h.workspaceAt(filepath.Join(h.repo, "missing", "go.work")) },
		"go.work malformed": func(h *lintHarness) {
			h.files(map[string]string{"go.work": "use (\n"})
			h.workspaceAt(filepath.Join(h.repo, "go.work"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newLintHarness(t, t.TempDir())
			h.files(map[string]string{"backend/go.mod": "module b\n", "isolated/go.mod": "module i\n"})
			configure(h)
			stdin := h.push(sha('a'), sha('0'), "isolated/go.mod")
			linter := h.plantLinter("go1.27.4", DefaultGolangciLintVersion)
			if code := h.runWithStdin("pre-push", "go", stdin); code != 0 {
				t.Fatalf("exit %d: %s", code, h.stderr.String())
			}
			want := []string{"isolated|go vet ./...", "isolated|" + linter + " run ./..."}
			if !reflect.DeepEqual(h.calls, want) {
				t.Fatalf("calls\n got %q\nwant %q", h.calls, want)
			}
		})
	}
}
