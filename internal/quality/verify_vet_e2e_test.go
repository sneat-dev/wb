//go:build e2e

package quality

import (
	"context"
	"testing"
)

// A configuration git ignores is somebody's own, not the repository's: it must
// not hide the tags the repository declares, nor the finding behind them.
func TestE2EVerifyLintPassesOverAConfigurationGitIgnores(t *testing.T) {
	t.Parallel()
	repository := vetRepository(t, map[string]string{
		"tagged/go.mod": "module example.test/tagged\n\ngo 1.21\n", "tagged/a.go": taggedFinding,
		".golangci.yml": emulatorTags, "tagged/.golangci.yml": "version: \"2\"\n", ".gitignore": "/tagged/.golangci.yml\n",
	})
	runQualityGit(t, repository, "init")
	report := VerifyWithOptions(context.Background(), "example/tagged", repository, []Check{CheckLint}, RunOptions{Env: vetEnv})
	if len(report.Results) != 1 || report.Results[0].Status != StatusFailed || report.Results[0].Command != "go vet -tags=emulator ./..." {
		t.Fatalf("results = %+v, want the finding behind the declared tag", report.Results)
	}
}
