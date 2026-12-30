package hooks

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// noPackagesToVet is what `go vet ./...` prints, exiting 1, in a module whose
// every Go file a build constraint excludes (go1.27.3, verbatim). The e2e
// push journey in cmd/wb pins that the real Go still says so.
const noPackagesToVet = "go: warning: \"./...\" matched no packages\nno packages to vet\n"

type vetAnswer struct {
	code   int
	output string
}

// runVet runs the pre-push hook, answering each go vet command line from
// answers and each go list from lists: the packages Go selects with the given
// tags, or an error for tags lists does not hold. Git ignores the files named
// ignored. Every other governed command passes silently.
func (h *lintHarness) runVet(stdin string, answers map[string]vetAnswer, lists map[string]string, ignored ...string) int {
	h.exit = func(args []string) (int, error) { return answers[strings.Join(args, " ")].code, nil }
	h.output = func(args []string) string { return answers[strings.Join(args, " ")].output }
	options := h.options("pre-push", "go")
	options.Stdin = strings.NewReader(stdin)
	capture := options.Tools.Capture
	options.Tools.Capture = func(dir string, env []string, name string, args ...string) (string, error) {
		if name != "go" || args[0] != "list" {
			return capture(dir, env, name, args...)
		}
		packages, ok := lists[strings.TrimPrefix(strings.Join(args, " "), "list -f={{.ImportPath}} ")]
		if !ok {
			return "", errors.New("go: errors parsing go.mod")
		}
		return packages, nil
	}
	options.Tools.Status = func(dir, name string, args ...string) error {
		if want := []string{"check-ignore", "-q", "--"}; dir != h.repo || name != "git" || len(args) != 4 || !reflect.DeepEqual(args[:3], want) {
			h.t.Errorf("unexpected status helper in %s: %s %q", dir, name, args)
		}
		if slices.Contains(ignored, args[3]) {
			return nil
		}
		return errors.New("exit status 1")
	}
	return Lint(options)
}

// vetCalls lists the go vet commands the hook ran. The golangci-lint calls
// are pinned by lint_test.go.
func (h *lintHarness) vetCalls() []string {
	var calls []string
	for _, call := range h.calls {
		if strings.Contains(call, "|go vet ") {
			calls = append(calls, call)
		}
	}
	return calls
}

// A push that touches a module whose Go files are all behind a build tag
// (sneat-co/qnastage emulatortest: a dependency bump changed only its go.mod)
// used to be refused with "go vet failed in module emulatortest (exit 1)".
func TestGoPrePushVetsATaggedOnlyModuleWithItsDeclaredTagsOrSkipsIt(t *testing.T) {
	t.Parallel()
	const plain, tagged = "go vet ./...", "go vet -tags=emulator,slow ./..."
	config := map[string]string{".golangci.yml": "version: \"2\"\nrun:\n  build-tags: [emulator, slow]\n"}
	for _, test := range []struct {
		name    string
		files   map[string]string
		ignored []string
		answers map[string]vetAnswer
		lists   map[string]string
		calls   []string
		code    int
		message string
	}{
		{name: "no tags declared is skipped with a note",
			answers: map[string]vetAnswer{plain: {1, noPackagesToVet}},
			calls:   []string{plain},
			message: "WB hook: go vet found no Go package in module emulatortest without build tags; skipped. To have it checked, list its tags under run.build-tags in its golangci-lint configuration."},
		{name: "declared tags are vetted", files: config,
			answers: map[string]vetAnswer{plain: {1, noPackagesToVet}},
			calls:   []string{plain, tagged},
			message: "WB hook: go vet found no Go package in module emulatortest without build tags; vetting it with -tags=emulator,slow (.golangci.yml)."},
		{name: "a vet error behind the declared tags blocks", files: config,
			answers: map[string]vetAnswer{plain: {1, noPackagesToVet}, tagged: {1, "a_test.go:7:24: fmt.Printf format %d has arg \"x\" of wrong type string\n"}},
			calls:   []string{plain, tagged}, code: 1,
			message: "go vet failed in module emulatortest (exit 1)"},
		{name: "declared tags that select nothing are skipped with a note", files: config,
			answers: map[string]vetAnswer{plain: {1, noPackagesToVet}, tagged: {1, noPackagesToVet}},
			lists:   map[string]string{"./...": "", "-tags=emulator,slow ./...": "\n"},
			calls:   []string{plain, tagged},
			message: "WB hook: go vet found no Go package in module emulatortest with -tags=emulator,slow (.golangci.yml) either; skipped."},
		{name: "a configuration git ignores does not hide the repository's own", ignored: []string{"emulatortest/.golangci.yml"},
			files:   map[string]string{".golangci.yml": config[".golangci.yml"], "emulatortest/.golangci.yml": "version: \"2\"\n"},
			answers: map[string]vetAnswer{plain: {1, noPackagesToVet}, tagged: {1, "a_test.go:7:24: a finding\n"}},
			calls:   []string{plain, tagged}, code: 1,
			message: "go vet failed in module emulatortest (exit 1)"},
		{name: "an unreadable configuration blocks", files: map[string]string{".golangci.yml": "run: [\n"},
			answers: map[string]vetAnswer{plain: {1, noPackagesToVet}},
			calls:   []string{plain}, code: 1,
			message: "WB hook: could not read the build tags of module emulatortest: .golangci.yml: "},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h := newLintHarness(t, t.TempDir())
			h.files(map[string]string{"emulatortest/go.mod": "module e\n"})
			h.files(test.files)
			lists := test.lists
			if lists == nil {
				lists = map[string]string{"./...": "", "-tags=emulator,slow ./...": "example.test/e\n"}
			}
			stdin := h.push(sha('a'), sha('0'), "emulatortest/go.mod")
			h.plantLinter("go1.27.4", DefaultGolangciLintVersion)
			if code := h.runVet(stdin, test.answers, lists, test.ignored...); code != test.code {
				t.Fatalf("exit %d, want %d: %s", code, test.code, h.stderr.String())
			}
			var want []string
			for _, call := range test.calls {
				want = append(want, "emulatortest|"+call)
			}
			if got := h.vetCalls(); !reflect.DeepEqual(got, want) {
				t.Fatalf("vet calls\n got %q\nwant %q", got, want)
			}
			if !strings.Contains(h.stderr.String(), test.message) {
				t.Fatalf("stderr lacks %q:\n%s", test.message, h.stderr.String())
			}
		})
	}
}

// A module with ordinary Go files is vetted exactly as before, whatever build
// tags its configuration declares: one plain run, whose every failure blocks.
// Adding the tags there could leave out files built only without them. Go's
// package list decides which module that is, never the wording of vet's
// output, which a finding can imitate: vet prints a multi-line string argument
// as it is.
func TestGoPrePushNeverAddsBuildTagsToAModuleWithOrdinaryGoFiles(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		answer  vetAnswer
		lists   map[string]string
		blocked string
	}{
		{name: "clean"},
		{name: "a vet finding", answer: vetAnswer{1, "p/p.go:5:2: fmt.Printf format %d has arg \"x\" of wrong type string\n"},
			blocked: "go vet failed in the root module (exit 1)"},
		{name: "a finding that prints Go's message on its own line", answer: vetAnswer{1, "p/p.go:6:14: fmt.Printf format %d has arg `\nno packages to vet\n` of wrong type string\n"},
			blocked: "go vet failed in the root module (exit 1)"},
		{name: "a failure without output", answer: vetAnswer{1, ""}, blocked: "go vet failed in the root module (exit 1)"},
		{name: "a go command that breaks in another way", answer: vetAnswer{2, noPackagesToVet}, lists: map[string]string{"./...": ""},
			blocked: "go vet failed in the root module (exit 2)"},
		{name: "a module Go cannot list", answer: vetAnswer{1, noPackagesToVet}, lists: map[string]string{},
			blocked: "go vet failed in the root module (exit 1)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h := newLintHarness(t, t.TempDir())
			h.files(map[string]string{"go.mod": "module m\n", ".golangci.yml": "run:\n  build-tags: [emulator]\n"})
			lists := test.lists
			if lists == nil {
				lists = map[string]string{"./...": "example.test/m/p\n"}
			}
			stdin := h.push(sha('a'), sha('0'), "p/p.go")
			h.plantLinter("go1.27.4", DefaultGolangciLintVersion)
			wantCode := 0
			if test.blocked != "" {
				wantCode = 1
			}
			if code := h.runVet(stdin, map[string]vetAnswer{"go vet ./...": test.answer}, lists); code != wantCode || !strings.Contains(h.stderr.String(), test.blocked) {
				t.Fatalf("exit %d, want %d with %q: %s", code, wantCode, test.blocked, h.stderr.String())
			}
			if got, want := h.vetCalls(), []string{".|go vet ./..."}; !reflect.DeepEqual(got, want) {
				t.Fatalf("vet calls %q, want %q", got, want)
			}
		})
	}
}
