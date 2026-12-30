package hooks

import (
	"reflect"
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

// vetAnswers makes the harness answer each go vet command line; every other
// governed command passes silently.
func (h *lintHarness) vetAnswers(answers map[string]vetAnswer) {
	h.exit = func(args []string) (int, error) { return answers[strings.Join(args, " ")].code, nil }
	h.output = func(args []string) string { return answers[strings.Join(args, " ")].output }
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
		answers map[string]vetAnswer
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
			calls:   []string{plain, tagged},
			message: "WB hook: go vet found no Go package in module emulatortest with -tags=emulator,slow (.golangci.yml) either; skipped."},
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
			h.vetAnswers(test.answers)
			stdin := h.push(sha('a'), sha('0'), "emulatortest/go.mod")
			h.plantLinter("go1.27.4", DefaultGolangciLintVersion)
			if code := h.runWithStdin("pre-push", "go", stdin); code != test.code {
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
// Adding the tags there could leave out files built only without them.
func TestGoPrePushNeverAddsBuildTagsToAModuleWithOrdinaryGoFiles(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		answer  vetAnswer
		blocked string
	}{
		{name: "clean"},
		{name: "a vet finding", answer: vetAnswer{1, "p/p.go:5:2: fmt.Printf format %d has arg \"x\" of wrong type string\n"},
			blocked: "go vet failed in the root module (exit 1)"},
		{name: "a finding that quotes Go's message", answer: vetAnswer{1, "p/p.go:5:2: fmt.Println arg list ends with redundant newline: no packages to vet\n"},
			blocked: "go vet failed in the root module (exit 1)"},
		{name: "a failure without output", answer: vetAnswer{1, ""}, blocked: "go vet failed in the root module (exit 1)"},
		{name: "Go's message with another exit code", answer: vetAnswer{2, noPackagesToVet}, blocked: "go vet failed in the root module (exit 2)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			h := newLintHarness(t, t.TempDir())
			h.files(map[string]string{"go.mod": "module m\n", ".golangci.yml": "run:\n  build-tags: [emulator]\n"})
			h.vetAnswers(map[string]vetAnswer{"go vet ./...": test.answer})
			stdin := h.push(sha('a'), sha('0'), "p/p.go")
			h.plantLinter("go1.27.4", DefaultGolangciLintVersion)
			wantCode := 0
			if test.blocked != "" {
				wantCode = 1
			}
			if code := h.runWithStdin("pre-push", "go", stdin); code != wantCode || !strings.Contains(h.stderr.String(), test.blocked) {
				t.Fatalf("exit %d, want %d with %q: %s", code, wantCode, test.blocked, h.stderr.String())
			}
			if got, want := h.vetCalls(), []string{".|go vet ./..."}; !reflect.DeepEqual(got, want) {
				t.Fatalf("vet calls %q, want %q", got, want)
			}
		})
	}
}
