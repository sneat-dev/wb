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
}

func TestTaskCheckRefusesATaskWithoutAnActiveWorktreeAsUsage(t *testing.T) {
	t.Parallel()
	config := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(config, []byte("decisions:\n  profiles:\n    jev: {provider: typesafe, model: jev-latest, api_key_env: JEV_API_KEY}\n    d2: {provider: gemini-decisions, model: gemini-decision-2, api_key_env: GEMINI_API_KEY}\n"), 0o600); err != nil {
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
