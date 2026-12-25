package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const hostileTestEnvScript = ".github/scripts/hostile-test-env.sh"

var runsGoTests = regexp.MustCompile(`\bgo (-C \S+ )?test\b|\bwb coverage\b`)

// Every job that runs Go tests on Linux or macOS prepares the hostile
// environment first. The script does not run on Windows.
func TestEveryGoTestJobRunsInTheHostileEnvironment(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Jobs map[string]struct {
				RunsOn any `yaml:"runs-on"`
				Steps  []struct {
					Run string `yaml:"run"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for name, job := range workflow.Jobs {
			if runner, _ := job.RunsOn.(string); strings.HasPrefix(runner, "windows-") {
				continue
			}
			// wb coverage removes the agent identity from its tests; go test does not.
			want := hostileTestEnvScript + " --agent"
			for _, step := range job.Steps {
				if strings.Contains(step.Run, "wb coverage") {
					want = hostileTestEnvScript
				}
			}
			prepared := false
			for _, step := range job.Steps {
				if step.Run == want {
					prepared = true
				}
				if !runsGoTests.MatchString(step.Run) {
					continue
				}
				checked++
				if !prepared {
					t.Errorf("%s job %s must run %s before: %s", filepath.Base(file), name, want, step.Run)
				}
			}
		}
	}
	if checked < 7 {
		t.Errorf("only %d test steps found; the search no longer recognises them", checked)
	}
}
