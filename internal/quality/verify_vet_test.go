package quality

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/gobuildtags"
)

// These tests run the real go command, so they also pin the wording and exit
// status by which Go says a module holds no package to vet.

const (
	taggedClean   = "//go:build emulator\n\npackage tagged\n\nfunc Answer() int { return 42 }\n"
	taggedFinding = "//go:build emulator\n\npackage tagged\n\nimport \"fmt\"\n\nfunc Say() { fmt.Printf(\"%d\\n\", \"x\") }\n"
	plainFinding  = "package plain\n\nimport \"fmt\"\n\nfunc Say() { fmt.Printf(\"%d\\n\", \"x\") }\n"
	// forgedFinding makes vet print Go's own "nothing to vet" line.
	forgedFinding = "package plain\n\nimport \"fmt\"\n\nfunc Say() { fmt.Printf(\"%d\", `\nno packages to vet\n`) }\n"
	emulatorTags  = "version: \"2\"\nrun:\n  build-tags: [emulator]\n"
)

// vetEnv keeps a check away from any GOFLAGS the developer set.
var vetEnv = []string{"GOFLAGS=", "GOTOOLCHAIN=local", "GOWORK=off"}

func vetRepository(t *testing.T, files map[string]string) string {
	t.Helper()
	repository := t.TempDir()
	for name, content := range files {
		writeQualityFile(t, filepath.Join(repository, filepath.FromSlash(name)), content)
	}
	return repository
}

// verifyLint runs the lint check over a repository holding files.
func verifyLint(t *testing.T, files map[string]string, options RunOptions) VerificationReport {
	t.Helper()
	if options.Env == nil {
		options.Env = vetEnv
	}
	return VerifyWithOptions(context.Background(), "example/tagged", vetRepository(t, files), []Check{CheckLint}, options)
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
			var events []Progress
			report := verifyLint(t, test.files, RunOptions{GoLintCommands: test.lint, Progress: func(event Progress) {
				events = append(events, event)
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
			// However many vets it takes, the module is one check: one start,
			// one end with the final verdict, and so one CheckTimeout.
			if len(events) != 2 || events[0].State != ProgressStarted || events[1].State != ProgressCompleted ||
				events[1].Status != test.status || events[0].Command != events[1].Command {
				t.Fatalf("progress = %+v, want one check that ends %s", events, test.status)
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
	for name, finding := range map[string]string{"a vet error": plainFinding, "a vet error that prints Go's message": forgedFinding} {
		files["plain/p.go"] = finding
		report = verifyLint(t, files, RunOptions{})
		if len(report.Results) != 1 || report.Results[0].Status != StatusFailed || report.Results[0].Command != "go vet ./..." ||
			!strings.Contains(report.Results[0].Detail, "plain/p.go:5") {
			t.Fatalf("%s in the ordinary package: %+v", name, report.Results)
		}
	}
}

// A vet that never gave its answer is a failed check, not an empty module.
func TestVerifyLintFailsWhenTheVetOfATaggedOnlyModuleTimesOut(t *testing.T) {
	t.Parallel()
	files := map[string]string{"go.mod": "module example.test/tagged\n\ngo 1.21\n", "a.go": taggedClean}
	report := verifyLint(t, files, RunOptions{Timeout: time.Nanosecond})
	if len(report.Results) != 1 || report.Results[0].Status != StatusFailed {
		t.Fatalf("results = %+v, want one failure", report.Results)
	}
}

// GOFLAGS can carry a go list format that prints nothing for a package. That
// must not make a module with ordinary Go files look empty.
func TestVerifyLintIsNotMisledByAListFormatInGOFLAGS(t *testing.T) {
	t.Parallel()
	files := map[string]string{"go.mod": "module example.test/plain\n\ngo 1.21\n", "p.go": plainFinding}
	report := verifyLint(t, files, RunOptions{Env: []string{"GOFLAGS=-f={{.Doc}}", "GOTOOLCHAIN=local", "GOWORK=off"}})
	if len(report.Results) != 1 || report.Results[0].Status != StatusFailed || !strings.Contains(report.Results[0].Detail, "wrong type string") {
		t.Fatalf("results = %+v, want the vet finding", report.Results)
	}
}

// Listing the packages is part of the check, so the per-command timeout bounds
// it too; a list that ran out of time does not show an empty module.
func TestListingAModulesPackagesObeysTheCommandTimeout(t *testing.T) {
	t.Parallel()
	dir := vetRepository(t, map[string]string{"go.mod": "module example.test/tagged\n\ngo 1.21\n", "a.go": taggedClean})
	if !selectsNoPackage(context.Background(), RunOptions{Env: vetEnv, Timeout: time.Minute}, dir, gobuildtags.Tags{}) {
		t.Fatal("a tagged-only module lists a package")
	}
	if selectsNoPackage(context.Background(), RunOptions{Env: vetEnv, Timeout: time.Nanosecond}, dir, gobuildtags.Tags{}) {
		t.Fatal("a list that timed out was taken for an empty module")
	}
}

// `wb integration merge --worktree .` in a repository with a go.work: the
// repository path is relative and the module directories are absolute.
func TestVerifyLintFindsTheDeclaredTagsFromARelativeRepositoryPath(t *testing.T) {
	t.Parallel()
	repository := vetRepository(t, map[string]string{
		"go.work": "go 1.21\n\nuse ./tagged\n", ".golangci.yml": emulatorTags,
		"tagged/go.mod": "module example.test/tagged\n\ngo 1.21\n", "tagged/a.go": taggedFinding,
	})
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(cwd, repository)
	if err != nil {
		t.Skipf("the temporary directory is not reachable by a relative path: %v", err)
	}
	report := VerifyWithOptions(context.Background(), "example/tagged", relative, []Check{CheckLint}, RunOptions{Env: vetEnv})
	if len(report.Results) != 1 || report.Results[0].Status != StatusFailed || report.Results[0].Command != "go vet -tags=emulator ./..." || report.Results[0].Module != "tagged" {
		t.Fatalf("results = %+v, want the finding behind the declared tag in module tagged", report.Results)
	}
}
