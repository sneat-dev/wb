package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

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
			prepared := false
			for _, step := range job.Steps {
				if strings.HasPrefix(step.Run, ".github/scripts/hostile-test-env.sh") {
					prepared = true
				}
				coverage := strings.Contains(step.Run, "cmd/wb coverage") || strings.Contains(step.Run, "wb coverage ")
				if !coverage && !strings.Contains(step.Run, "go test ") {
					continue
				}
				checked++
				if !prepared {
					t.Errorf("%s job %s runs tests outside the hostile environment: %s", filepath.Base(file), name, step.Run)
				}
			}
		}
	}
	if checked < 7 {
		t.Errorf("only %d test steps found; the search no longer recognises them", checked)
	}
}
