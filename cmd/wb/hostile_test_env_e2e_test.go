//go:build e2e

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// hostileTestEnv runs the CI script and returns what it exports to later steps.
func hostileTestEnv(t *testing.T, args ...string) (exported map[string]string, binDir string) {
	t.Helper()
	root := t.TempDir()
	envFile, pathFile := filepath.Join(root, "env"), filepath.Join(root, "path")
	command := exec.Command(filepath.Join("..", "..", ".github", "scripts", "hostile-test-env.sh"), args...)
	command.Env = append(os.Environ(), "RUNNER_TEMP="+root, "GITHUB_ENV="+envFile, "GITHUB_PATH="+pathFile, "HOME="+root,
		// The script includes this file; an identity in it would survive.
		"GIT_CONFIG_GLOBAL="+os.DevNull)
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

func TestE2EHostileTestEnvironmentBreaksTestsThatTrustTheMachine(t *testing.T) {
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
		t.Errorf("TMPDIR %q must be below a symlink, resolves to %q, %v", exported["TMPDIR"], resolved, err)
	}
	if info, err := os.Lstat(exported["TMPDIR"]); err != nil || !info.IsDir() {
		t.Errorf("TMPDIR itself must be a directory, as on macOS: %v, %v", info, err)
	}
	if output, err := run("sh", "-c", `cd "$TMPDIR" && go env GOWORK`); err != nil || filepath.Base(output) != "go.work" {
		t.Errorf("go.work of a temporary module = %q, %v", output, err)
	}
	if output, err := run("git", "ls-remote", "--get-url", "git@github.com:acme/app.git"); err != nil || output != "https://hostile.invalid/acme/app.git" {
		t.Errorf("SSH address of a GitHub repository = %q, %v", output, err)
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
