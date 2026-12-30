package quality

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the real go command, so they also pin the wording and exit
// status by which Go says a module holds no package to vet.

const (
	taggedClean   = "//go:build emulator\n\npackage tagged\n\nfunc Answer() int { return 42 }\n"
	taggedFinding = "//go:build emulator\n\npackage tagged\n\nimport \"fmt\"\n\nfunc Say() { fmt.Printf(\"%d\\n\", \"x\") }\n"
	plainFinding  = "package plain\n\nimport \"fmt\"\n\nfunc Say() { fmt.Printf(\"%d\\n\", \"x\") }\n"
	emulatorTags  = "version: \"2\"\nrun:\n  build-tags: [emulator]\n"
)

// verifyLint runs the lint check over a repository holding files, away from
// any GOFLAGS the developer set.
func verifyLint(t *testing.T, files map[string]string, options RunOptions) VerificationReport {
	t.Helper()
	repository := t.TempDir()
	for name, content := range files {
		writeQualityFile(t, filepath.Join(repository, filepath.FromSlash(name)), content)
	}
	options.Env = []string{"GOFLAGS=", "GOTOOLCHAIN=local", "GOWORK=off"}
	return VerifyWithOptions(context.Background(), "example/tagged", repository, []Check{CheckLint}, options)
}

// `wb integration merge --checks lint` used to fail on a module whose Go
// files are all behind a build tag, with "no packages to vet".
func TestVerifyLintVetsATaggedOnlyModuleWithItsDeclaredTagsOrSkipsIt(t *testing.T) {
	t.Parallel()
	const goMod = "module example.test/tagged\n\ngo 1.21\n"
	for _, test := range []struct {
		name    string
		files   map[string]string
		lint    [][]string
		status  Status
		command string
		detail  string
	}{
		{name: "no tags declared is skipped", files: map[string]string{"tagged/a.go": taggedClean},
			status: StatusSkipped, command: "go vet ./...",
			detail: "no Go package without build tags; to have the module checked, list its tags under run.build-tags in its golangci-lint configuration"},
		{name: "declared tags are vetted", files: map[string]string{"tagged/a.go": taggedClean, ".golangci.yml": emulatorTags},
			status: StatusPassed, command: "go vet -tags=emulator ./..."},
		{name: "a vet error behind the declared tags fails", files: map[string]string{"tagged/a.go": taggedFinding, ".golangci.yml": emulatorTags},
			status: StatusFailed, command: "go vet -tags=emulator ./...", detail: "fmt.Printf format %d has arg \"x\" of wrong type string"},
		{name: "declared tags that select nothing are skipped", files: map[string]string{"tagged/a.go": taggedClean, "tagged/.golangci.yml": "run:\n  build-tags: [other]\n"},
			status: StatusSkipped, command: "go vet -tags=other ./...", detail: "no Go package with -tags=other (tagged/.golangci.yml) either"},
		{name: "an unreadable configuration fails", files: map[string]string{"tagged/a.go": taggedClean, ".golangci.yml": "run: [\n"},
			status: StatusFailed, command: "go vet ./...", detail: "read the module's build tags: .golangci.yml: "},
		{name: "a policy that spells out the default vet is handled alike", files: map[string]string{"tagged/a.go": taggedClean},
			lint: [][]string{{"go", "vet", "./..."}}, status: StatusSkipped, command: "go vet ./...", detail: "no Go package without build tags"},
		{name: "a policy naming a pattern that matches nothing fails", files: map[string]string{"tagged/a.go": taggedClean, "tagged/docs/x.txt": "x", ".golangci.yml": emulatorTags},
			lint: [][]string{{"go", "vet", "./docs/..."}}, status: StatusFailed, command: "go vet ./docs/...", detail: "no packages to vet"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			test.files["tagged/go.mod"] = goMod
			var finished []Progress
			report := verifyLint(t, test.files, RunOptions{GoLintCommands: test.lint, Progress: func(event Progress) {
				if event.State == ProgressCompleted {
					finished = append(finished, event)
				}
			}})
			if len(report.Results) != 1 {
				t.Fatalf("results = %+v, want one entry", report.Results)
			}
			entry := report.Results[0]
			if entry.Status != test.status || entry.Command != test.command || entry.Module != "tagged" || !strings.Contains(entry.Detail, test.detail) {
				t.Fatalf("entry = %+v\nwant status %s, command %q, detail with %q", entry, test.status, test.command, test.detail)
			}
			if failed := report.Status == StatusFailed; failed != (test.status == StatusFailed) {
				t.Fatalf("report status %s for a %s entry", report.Status, test.status)
			}
			// A module with nothing to check is never shown as a failed check
			// while the run is still going.
			for _, event := range finished {
				if event.Status == StatusFailed && test.status != StatusFailed {
					t.Fatalf("progress reported a failure: %+v", event)
				}
			}
		})
	}
}

// A module with ordinary Go files is vetted exactly as before, whatever tags
// its configuration declares.
func TestVerifyLintNeverAddsBuildTagsToAModuleWithOrdinaryGoFiles(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"go.mod": "module example.test/mixed\n\ngo 1.21\n", ".golangci.yml": emulatorTags,
		"tagged/a.go": taggedFinding, "plain/p.go": "package plain\n",
	}
	report := verifyLint(t, files, RunOptions{})
	if len(report.Results) != 1 || report.Results[0].Status != StatusPassed || report.Results[0].Command != "go vet ./..." {
		t.Fatalf("clean ordinary package: %+v", report.Results)
	}
	files["plain/p.go"] = plainFinding
	report = verifyLint(t, files, RunOptions{})
	if len(report.Results) != 1 || report.Results[0].Status != StatusFailed || report.Results[0].Command != "go vet ./..." ||
		!strings.Contains(report.Results[0].Detail, "plain/p.go:5") {
		t.Fatalf("vet error in the ordinary package: %+v", report.Results)
	}
}
