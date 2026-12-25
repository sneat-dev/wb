//go:build !windows

package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// hostileTestEnv runs the CI script and returns what it exports to later steps.
func hostileTestEnv(t *testing.T, args ...string) (exported map[string]string, binDir string) {
	t.Helper()
	root := t.TempDir()
	envFile, pathFile := filepath.Join(root, "env"), filepath.Join(root, "path")
	command := exec.Command(filepath.Join("..", "..", ".github", "scripts", "hostile-test-env.sh"), args...)
	command.Env = append(os.Environ(), "RUNNER_TEMP="+root, "GITHUB_ENV="+envFile, "GITHUB_PATH="+pathFile, "HOME="+root)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("hostile-test-env.sh: %v\n%s", err, output)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	exported = map[string]string{}
	for line := range strings.Lines(string(raw)) {
		name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		exported[name] = value
	}
	path, err := os.ReadFile(pathFile)
	if err != nil {
		t.Fatal(err)
	}
	return exported, strings.TrimSpace(string(path))
}

func TestHostileTestEnvironmentBreaksTestsThatTrustTheMachine(t *testing.T) {
	t.Parallel()
	exported, bin := hostileTestEnv(t, "--agent")
	run := func(name string, args ...string) (string, error) {
		command := exec.Command(name, args...)
		command.Dir = t.TempDir()
		// Not the ambient environment: this test may itself run in the hostile one.
		command.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + command.Dir}
		for name, value := range exported {
			command.Env = append(command.Env, name+"="+value)
		}
		output, err := command.CombinedOutput()
		return strings.TrimSpace(string(output)), err
	}

	if zone, err := run("date", "+%z"); err != nil || zone != "+1400" {
		t.Errorf("time zone = %q, %v", zone, err)
	}
	if resolved, err := filepath.EvalSymlinks(exported["TMPDIR"]); err != nil || resolved == exported["TMPDIR"] {
		t.Errorf("TMPDIR %q must be a symlink, resolves to %q, %v", exported["TMPDIR"], resolved, err)
	}
	if _, err := os.Stat(filepath.Join(exported["TMPDIR"], "go.work")); err != nil {
		t.Errorf("no stray go.work above temporary modules: %v", err)
	}
	if output, err := run("sh", "-c", "git init -q . && git commit -q --allow-empty -m x"); err == nil || !strings.Contains(output, "auto-detection is disabled") {
		t.Errorf("a commit without its own identity must fail: %v\n%s", err, output)
	}
	if output, err := run("sh", "-c", "git init -q . && git symbolic-ref HEAD"); err != nil || output != "refs/heads/hostile-default" {
		t.Errorf("default branch = %q, %v", output, err)
	}
	if output, err := run("sh", "-c", "wb version"); err == nil || !strings.Contains(output, "not the binary under test") {
		t.Errorf("a wb from PATH must fail: %v\n%s", err, output)
	}
	if exported["WB_AGENT_ID"] == "" || exported["WB_AGENT_PID"] == "" {
		t.Errorf("no operating agent in %v", exported)
	}

	withoutAgent, _ := hostileTestEnv(t)
	for name := range withoutAgent {
		if strings.HasPrefix(name, "WB_AGENT_") {
			t.Errorf("%s is exported without --agent", name)
		}
	}
}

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
