package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEveryLinuxTestJobRunsInTheHostileEnvironment(t *testing.T) {
	t.Parallel()
	for file, jobs := range map[string]map[string]string{
		"go-ci.yml":            {"coverage": "", "race": " --agent", "e2e": " --agent"},
		"nightly-coverage.yml": {"coverage": ""},
	} {
		raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", file))
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Jobs map[string]struct {
				Steps []struct {
					Run string `yaml:"run"`
				} `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatal(err)
		}
		for name, flag := range jobs {
			job, exists := workflow.Jobs[name]
			if !exists {
				t.Errorf("%s has no job %s; it has %v", file, name, slices.Sorted(maps.Keys(workflow.Jobs)))
				continue
			}
			prepared := false
			for _, step := range job.Steps {
				if step.Run == ".github/scripts/hostile-test-env.sh"+flag {
					prepared = true
				}
				if !prepared && (strings.Contains(step.Run, "go test") || strings.Contains(step.Run, "wb coverage")) {
					t.Errorf("%s job %s tests outside the hostile environment: %s", file, name, step.Run)
				}
			}
			if !prepared {
				t.Errorf("%s job %s does not prepare the hostile environment", file, name)
			}
		}
	}
}
