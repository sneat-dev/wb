//go:build e2e && !windows

package orchestrate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

//nolint:paralleltest // Real temporary Git repositories and fixture PATH own process environment.
func TestE2EMergedPRExplicitSourceRunsTheOrdinaryCleanupTransaction(t *testing.T) {
	const branch = "bound-source"
	fixture := newLandFixture(t, branch, "go.sum")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// The fixture transport maps GitHub to its private bare remote. Only Git's
	// hosted get-url response is simulated; all fetch/ref/cleanup writes are real.
	const origin = "https://github.com/acme/app.git"
	runEngineGit(t, fixture.canonical, "remote", "set-url", "origin", origin)
	runEngineGit(t, fixture.canonical, "config", "url."+fixture.remote+".insteadOf", origin)
	bin := filepath.Join(fixture.root, "bound-bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$*" in *'remote get-url'*) printf '%s\n' 'https://github.com/acme/app.git';; *) exec ` + shellSingleQuote(realGit) + ` "$@";; esac
`
	if err := testenv.WriteExecutableFile(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	created, err := worktrees.Create(t.Context(), []string{"acme/app"}, worktrees.CreateOptions{ProjectsRoot: fixture.projects, Operation: "bound-source", Branch: branch, BranchChosen: true, Resume: true, WorkLog: worktrees.WorkLogOptions{Model: "unknown"}})
	if err != nil || len(created) != 1 {
		t.Fatalf("create: %+v %v", created, err)
	}
	other := filepath.Join(fixture.projects, "github.com", "acme", "app")
	if err := os.MkdirAll(filepath.Dir(other), 0755); err != nil {
		t.Fatal(err)
	}
	runEngineGit(t, fixture.root, "clone", fixture.remote, other)
	otherHead := strings.TrimSpace(runEngineGit(t, other, "rev-parse", "HEAD"))
	runEngineGit(t, fixture.remote, "update-ref", "refs/heads/main", fixture.headSHA)
	fixture.writeState(t, "merged", "true")
	fixture.writeState(t, "pr-state", "closed")
	refuseCleanup := false
	baseCtx := t.Context()
	ctx := githubobserver.WithReader(baseCtx, githubobserver.Reader{Execute: func(_ context.Context, dir string, args ...string) githubobserver.CommandResponse {
		joined := strings.Join(args, " ")
		switch {
		case joined == "api repos/acme/app":
			if refuseCleanup {
				command := exec.CommandContext(baseCtx, realGit, "--git-dir="+fixture.remote, "show-ref", "--verify", "refs/heads/"+branch)
				if command.Run() != nil {
					return githubobserver.CommandResponse{Stdout: []byte(`{"id":72,"full_name":"acme/app"}`)}
				}
			}
			return githubobserver.CommandResponse{Stdout: []byte(`{"id":71,"full_name":"acme/app"}`)}
		case joined == "api repos/acme/app/pulls/7":
			return githubobserver.CommandResponse{Stdout: []byte(fmt.Sprintf(`{"number":7,"merged":true,"merge_commit_sha":%q,"head":{"ref":%q,"sha":%q,"repo":{"id":71,"full_name":"acme/app"}},"base":{"ref":"main","repo":{"id":71,"full_name":"acme/app"}}}`, fixture.headSHA, branch, fixture.headSHA))}
		case strings.Contains(joined, "state=open"):
			return githubobserver.CommandResponse{Stdout: []byte(`[]`)}
		default:
			return githubobserver.Execute(baseCtx, dir, args...)
		}
	}})
	options := landOptions(fixture)
	options.Keep = false
	options.SourceWorktree = created[0].WorktreeDir
	options.CheckoutUpdated = func(context.Context, CheckoutUpdate) {
		runEngineGit(t, fixture.canonical, "remote", "set-url", "origin", "https://github.com/foreign/repo.git")
	}
	stopped, stopErr := LandPullRequest(ctx, options)
	if stopErr != nil || stopped.RefusalCode != "cleanup-incomplete" || !strings.Contains(stopped.Reason, "before remote retirement") {
		t.Fatalf("late origin drift was not refused: %+v %v", stopped, stopErr)
	}
	if _, err := os.Stat(created[0].WorktreeDir); err != nil {
		t.Fatal("drift removed source", err)
	}
	runEngineGit(t, fixture.canonical, "remote", "set-url", "origin", origin)
	options.CheckoutUpdated = nil
	refuseCleanup = true
	stopped, stopErr = LandPullRequest(ctx, options)
	if stopErr != nil || stopped.RefusalCode != "cleanup-incomplete" || !strings.Contains(stopped.SanctionedCommand, "--source-worktree") {
		t.Fatalf("late cleanup proof refusal lost explicit retry: %+v %v", stopped, stopErr)
	}
	if _, err := os.Stat(created[0].WorktreeDir); err != nil {
		t.Fatal("refused cleanup removed source", err)
	}
	refuseCleanup = false
	result, err := LandPullRequest(ctx, options)
	if err != nil || result.Outcome != LandSuccess || len(result.CleanedTasks) != 1 {
		t.Fatalf("bound recovery: %+v %v", result, err)
	}
	if result.Evidence["cleanup_remote_repository_id"] != "71" || result.Evidence["cleanup_source_canonical"] != fixture.canonical {
		t.Fatalf("missing bound audit identity: %+v", result.Evidence)
	}
	if _, err := os.Stat(created[0].WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("source retained: %v", err)
	}
	if got := strings.TrimSpace(runEngineGit(t, other, "rev-parse", "HEAD")); got != otherHead {
		t.Fatal("unselected canonical was changed", got)
	}
	if !strings.Contains(pullRequestLandResumeCommand(options, "7", ""), "--source-worktree "+shellSingleQuote(options.SourceWorktree)) {
		t.Fatal("retry lost source path")
	}
}

//nolint:paralleltest // Existing offline landing fixture owns process environment.
func TestE2EExplicitSourceRefusesOpenPRAndKeepBeforeMutation(t *testing.T) {
	fixture := newLandFixture(t, "source-flag", "go.sum")
	options := landOptions(fixture)
	options.SourceWorktree = "/explicit/source"
	options.Keep = false
	if _, err := LandPullRequest(t.Context(), options); err == nil || !strings.Contains(err.Error(), "already merged") {
		t.Fatalf("open PR accepted: %v", err)
	}
	fixture.writeState(t, "merged", "true")
	options.Keep = true
	if _, err := LandPullRequest(t.Context(), options); err == nil || !strings.Contains(err.Error(), "cleanup enabled") {
		t.Fatalf("keep accepted: %v", err)
	}
	options.Keep = false
	runEngineGit(t, fixture.remote, "update-ref", "refs/heads/main", fixture.headSHA)
	result, err := LandPullRequest(t.Context(), options)
	if err != nil || result.RefusalCode != "cleanup-incomplete" || !strings.Contains(result.SanctionedCommand, "--source-worktree") {
		t.Fatalf("invalid explicit producer accepted: %+v %v", result, err)
	}
	if got := fixture.readState(t, "merged"); got != "true" {
		t.Fatal("flag refusal changed PR")
	}
}
