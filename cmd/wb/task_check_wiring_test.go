package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskCheckIsWiredWithAnArbiterThatJudgesWork(t *testing.T) {
	t.Parallel()
	command := newTaskCmd(testInvocation(t, t.TempDir()))
	var names []string
	for _, sub := range command.Commands() {
		names = append(names, sub.Name())
	}
	if strings.Join(names, ",") != "check,offload,park,pickup" {
		t.Fatalf("task verbs = %v", names)
	}
	if _, err := taskCheckDependencies().NewArbiter(briefTestProfile("codex"), []string{"JEV_API_KEY"}); err != nil {
		t.Fatal(err)
	}
	deps := workArbiterDeps([]string{"JEV_API_KEY"})
	if prompt := deps.Prompt("THE WORK", nil, nil); !strings.Contains(prompt, "<<<WORK\nTHE WORK\nWORK>>>") || strings.Contains(prompt, "<<<BRIEF") || len(deps.ExcludeEnv) != 1 {
		t.Fatalf("the task check arbiter would judge a brief:\n%s", prompt)
	}
}

// Not parallel: HOME points at an empty directory so no real Work Log is
// read, and the key variables named in the config do not exist.
func TestTaskCheckRefusesATaskWithoutAnActiveWorktreeAsUsage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	config := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(config, []byte("decisions:\n  profiles:\n    jev: {provider: typesafe, model: jev-latest, api_key_env: WB_TEST_NO_SUCH_KEY_A}\n    d2: {provider: gemini-decisions, model: gemini-decision-2, api_key_env: WB_TEST_NO_SUCH_KEY_B}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := newRootCmdFor(&invocation{})
	var out, stderr bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&stderr)
	root.SetArgs([]string{"task", "check", "--task", "no-such-task", "--projects-root", t.TempDir(), "--config", config})
	err := root.Execute()
	if exitCodeFor(err, true) != exitUsage || !strings.Contains(err.Error(), "task no-such-task has no active worktree") {
		t.Fatalf("err = %v (code %d)", err, exitCodeFor(err, true))
	}
}
