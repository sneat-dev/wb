package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func TestBriefWiringRegistersEveryVerbWithRealDependencies(t *testing.T) {
	t.Parallel()
	command := newBriefCmd(&invocation{})
	var names []string
	for _, sub := range command.Commands() {
		names = append(names, sub.Name())
	}
	if strings.Join(names, ",") != "check,checks,label,show,stats" {
		t.Fatalf("brief verbs = %v", names)
	}
	deps := briefDependencies()
	if deps.LoadConfig == nil || deps.NewProvider == nil || deps.NewArbiter == nil || deps.ReadFile == nil || deps.OriginalPrompt == nil || deps.StoreDir == nil || deps.Run == nil || deps.Now == nil || deps.NewID == nil || deps.DefaultConfigPath() == "" {
		t.Fatalf("dependencies are incomplete: %+v", deps)
	}
	if _, err := deps.NewProvider(briefTestProfile("typesafe")); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.NewArbiter(briefTestProfile("codex"), []string{"JEV_API_KEY"}); err != nil {
		t.Fatal(err)
	}
}

func TestBriefShowRejectsAnUnknownCheckAsUsage(t *testing.T) {
	t.Parallel()
	root := newRootCmdFor(&invocation{})
	var out, stderr bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&stderr)
	config := filepath.Join(t.TempDir(), "wb.yaml")
	root.SetArgs([]string{"brief", "show", "brief-unknown", "--projects-root", t.TempDir(), "--config", config})
	err := root.Execute()
	if exitCodeFor(err, true) != exitUsage || !strings.Contains(err.Error(), "no recorded brief check brief-unknown") {
		t.Fatalf("err = %v (code %d)", err, exitCodeFor(err, true))
	}
}

func TestWorktreeOriginalPromptReadsTheRecordedPromptBody(t *testing.T) {
	t.Parallel()
	load := func(_ context.Context, options worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error) {
		switch options.Worktree {
		case "/broken":
			return worktrees.WorkLogView{}, errors.New("not a worktree")
		case "/bare":
			return worktrees.WorkLogView{}, nil
		}
		if !options.IncludePromptBodies || options.ProjectsRoot != "/projects" {
			t.Errorf("options = %+v", options)
		}
		return worktrees.WorkLogView{OriginalPrompt: &worktrees.OriginalPromptView{Body: "the request"}}, nil
	}
	read := worktreeOriginalPrompt(load)
	if body, ok := read(context.Background(), "/projects", "/work"); !ok || body != "the request" {
		t.Fatalf("body = %q, ok = %v", body, ok)
	}
	for _, dir := range []string{"/broken", "/bare"} {
		if body, ok := read(context.Background(), "/projects", dir); ok || body != "" {
			t.Fatalf("%s: body = %q, ok = %v", dir, body, ok)
		}
	}
}

func TestBriefStoreDirLivesInTheWBHome(t *testing.T) {
	t.Parallel()
	dir, err := briefStoreDir(func(root string) (string, error) { return filepath.Join(root, ".wb"), nil })("/projects")
	if err != nil || dir != filepath.Join("/projects", ".wb", "briefs") {
		t.Fatalf("dir = %q, err = %v", dir, err)
	}
	if _, err := briefStoreDir(func(string) (string, error) { return "", errors.New("no home") })("/projects"); err == nil {
		t.Fatal("a missing WB home resolved a store")
	}
}

func briefTestProfile(provider string) wbconfig.DecisionProfile {
	profile := wbconfig.DecisionProfile{Provider: provider, Model: "m"}
	if provider == wbconfig.DecisionProviderCodex {
		profile.Model = "gpt-6-luna"
	} else {
		profile.APIKeyEnv = "UNSET_TEST_KEY"
	}
	return profile
}
