//go:build e2e

package gitwrite

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/sneat-dev/wb/internal/checkoutmarker"
	"github.com/sneat-dev/wb/internal/hostload"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func initTestRepoWithOrigin(t *testing.T, branch string) (repoDir, bareOrigin string) {
	t.Helper()
	root := t.TempDir()
	bareOrigin = filepath.Join(root, "origin.git")
	repoDir = filepath.Join(root, "worktree")

	runGitTest(t, root, "init", "--bare", bareOrigin)
	runGitTest(t, root, "init", "-b", "main", repoDir)
	runGitTest(t, repoDir, "config", "user.name", "Ambient User")
	runGitTest(t, repoDir, "config", "user.email", "ambient@example.test")
	runGitTest(t, repoDir, "remote", "add", "origin", bareOrigin)
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "README.md")
	runGitTest(t, repoDir, "commit", "-m", "initial commit")
	runGitTest(t, repoDir, "push", "-u", "origin", "main")
	runGitTest(t, repoDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	if branch != "" && branch != "main" {
		runGitTest(t, repoDir, "checkout", "-b", branch)
	}
	return repoDir, bareOrigin
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestE2ECommitCanonicalAndDefaultBranchGuards(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	repoDir, _ := initTestRepoWithOrigin(t, "main")

	svc := NewService(Dependencies{
		DescribeCheckout: func(path string, _ checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{
				Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindCanonical, Repository: "acme/app", BaseBranch: "main"},
			}, nil
		},
		ResolvePolicy: func(string, string, string) (wbconfig.ResolvedGitPolicy, error) {
			return wbconfig.ResolvedGitPolicy{Trailers: true}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
	})

	// Missing message without --amend is usage error.
	res, err := svc.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || !res.Refusal.Usage || res.Refusal.Code != RefusalInvalidInput {
		t.Fatalf("expected invalid input usage refusal, res=%+v err=%v", res, err)
	}

	// --allow-canonical without --reason is usage error.
	res, err = svc.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, Message: "fix", AllowCanonical: true})
	if err == nil || res.Refusal == nil || !res.Refusal.Usage {
		t.Fatalf("expected missing reason usage refusal, res=%+v err=%v", res, err)
	}

	// Canonical clone refused by default.
	res, err = svc.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, Message: "fix"})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalCanonicalClone {
		t.Fatalf("expected canonical_clone refusal, res=%+v err=%v", res, err)
	}
	if want := checkoutmarker.StartCommandFor("acme/app"); !strings.Contains(res.Refusal.Remedy, "`"+want+"`") {
		t.Fatalf("remedy %q does not carry the complete start command %q", res.Refusal.Remedy, want)
	}

	// Worktree on default branch refused without --allow-canonical.
	svcWorktree := NewService(Dependencies{
		DescribeCheckout: func(path string, _ checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{
				Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"},
			}, nil
		},
		ResolvePolicy: func(string, string, string) (wbconfig.ResolvedGitPolicy, error) {
			return wbconfig.ResolvedGitPolicy{Trailers: true}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
	})
	res, err = svcWorktree.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, Message: "fix"})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalDefaultBranch {
		t.Fatalf("expected default_branch refusal, res=%+v err=%v", res, err)
	}

	// Override with --allow-canonical --reason succeeds.
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Commit(context.Background(), CommitRequest{
		WorkDir:        repoDir,
		ProjectsRoot:   projectsRoot,
		Message:        "chore: emergency hotfix",
		All:            true,
		AllowCanonical: true,
		Reason:         "emergency release fix",
	})
	if err != nil {
		t.Fatalf("expected override commit to succeed, got %v", err)
	}
	if res.CommitSHA == "" || !res.AllowCanonical {
		t.Fatalf("unexpected override result: %+v", res)
	}
}

func TestE2ECommitAppliesAuthorIdentityTrailersHooksAndAmend(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	repoDir, _ := initTestRepoWithOrigin(t, "feat-auth")

	// Install a real pre-commit hook that logs invocation.
	hookMarker := filepath.Join(repoDir, ".hook-ran")
	hookPath := filepath.Join(repoDir, ".git", "hooks", "pre-commit")
	if err := testenv.WriteExecutableFile(hookPath, []byte("#!/bin/sh\necho ran > "+hookMarker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "app.txt")

	cfgPath := filepath.Join(t.TempDir(), "wb.yaml")
	if err := os.WriteFile(cfgPath, []byte(`git:
  organizations:
    acme:
      author:
        name: "Acme Agent"
        email: "agent@acme.example"
  allow_no_verify: false
  trailers: true
`), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(Dependencies{
		DescribeCheckout: func(path string, _ checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{
				Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"},
			}, nil
		},
		ReadManifest: func(string) (worktrees.Manifest, error) {
			return worktrees.Manifest{EffortID: "effort-123", Repository: "acme/app", Base: "main", RunID: "run-1", Model: "gemini-4", AgentRuntime: "antigravity"}, nil
		},
		CurrentSessionIdentity: func() worktrees.AgentIdentity {
			return worktrees.AgentIdentity{WBSessionID: "wbs-abc", Runtime: "antigravity", Model: "gemini-4"}
		},
		UmbrellaForWorktree: func(string, string) string {
			return "github:acme/backstage#42"
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
	})

	// --no-verify refused when policy forbids it.
	res, err := svc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, ConfigPath: cfgPath,
		Message: "feat: v1", NoVerify: true, Reason: "urgent",
	})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalNoVerifyDisallowed {
		t.Fatalf("expected no_verify_disallowed refusal, res=%+v err=%v", res, err)
	}

	// Normal governed commit succeeds with configured author, trailers, and hook.
	res, err = svc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, ConfigPath: cfgPath,
		Message: "feat: v1",
	})
	if err != nil {
		t.Fatalf("Commit failed: %v", err)
	}
	if !res.HookRan || !res.HookPassed || res.CommitSHA == "" {
		t.Fatalf("unexpected commit result: %+v", res)
	}
	if _, statErr := os.Stat(hookMarker); statErr != nil {
		t.Fatalf("expected pre-commit hook to have executed: %v", statErr)
	}
	author := runGitTest(t, repoDir, "log", "-1", "--format=%an <%ae>")
	if author != "Acme Agent <agent@acme.example>" {
		t.Fatalf("commit author = %q, want configured org author", author)
	}
	body := runGitTest(t, repoDir, "log", "-1", "--format=%B")
	for _, want := range []string{"Wb-Effort: effort-123", "Wb-Session: wbs-abc", "Wb-Umbrella: github:acme/backstage#42"} {
		if !strings.Contains(body, want) {
			t.Fatalf("commit message missing trailer %q:\n%s", want, body)
		}
	}

	// --amend without -m preserves existing message and does not duplicate trailers.
	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	amendRes, err := svc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, ConfigPath: cfgPath,
		All: true, Amend: true,
	})
	if err != nil {
		t.Fatalf("Commit --amend failed: %v", err)
	}
	if amendRes.CommitSHA == res.CommitSHA {
		t.Fatalf("expected amend to create new commit SHA")
	}
	amendedBody := runGitTest(t, repoDir, "log", "-1", "--format=%B")
	if strings.Count(amendedBody, "Wb-Effort: effort-123") != 1 {
		t.Fatalf("expected no duplicate trailers on amend:\n%s", amendedBody)
	}

	// Nothing to commit produces RefusalNothingToCommit.
	res, err = svc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, ConfigPath: cfgPath,
		Message: "empty",
	})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalNothingToCommit {
		t.Fatalf("expected nothing_to_commit refusal, res=%+v err=%v", res, err)
	}

	// Failing pre-commit hook stops commit and records hook catch.
	if err := testenv.WriteExecutableFile(hookPath, []byte("#!/bin/sh\necho lint error >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("v3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, ConfigPath: cfgPath,
		All: true, Message: "feat: v3",
	})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalHookFailed || !res.HookRan || res.HookPassed {
		t.Fatalf("expected hook_failed refusal, res=%+v err=%v", res, err)
	}

	// Authorized --no-verify bypasses failing hook when policy allows + --reason supplied.
	allowCfg := filepath.Join(t.TempDir(), "allow.yaml")
	if err := os.WriteFile(allowCfg, []byte("git:\n  allow_no_verify: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Missing reason still refused as usage error.
	res, err = svc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, ConfigPath: allowCfg,
		All: true, Message: "feat: v3", NoVerify: true,
	})
	if err == nil || res.Refusal == nil || !res.Refusal.Usage {
		t.Fatalf("expected --no-verify without reason to fail usage, res=%+v err=%v", res, err)
	}
	res, err = svc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, ConfigPath: allowCfg,
		All: true, Message: "feat: v3", NoVerify: true, Reason: "emergency bypass",
	})
	if err != nil || !res.NoVerify || res.HookRan {
		t.Fatalf("expected authorized --no-verify to succeed, res=%+v err=%v", res, err)
	}

	// Telemetry log captured commits and hook failure.
	tPath, err := TelemetryPath(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	events, err := ReadTelemetry(tPath)
	if err != nil || len(events) < 4 {
		t.Fatalf("expected recorded telemetry events, got len=%d err=%v", len(events), err)
	}
}

func TestE2ECommitEdgeCasesAndErrorPaths(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()

	// Non-git directory.
	nonGit := t.TempDir()
	svc := NewService(Dependencies{})
	res, err := svc.Commit(context.Background(), CommitRequest{WorkDir: nonGit, ProjectsRoot: projectsRoot, Message: "x"})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalWorktreeMarkerUnknown {
		t.Fatalf("expected non-git refusal, res=%+v err=%v", res, err)
	}

	// Host saturated refuses before hook runs.
	repoDir, _ := initTestRepoWithOrigin(t, "feat-sat")
	satSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 1.0, "" },
		CheckHostLoad:    func(_ hostload.Reader, _ float64, _ bool) error { return errors.New("load 12.0 > 1.0") },
	})
	res, err = satSvc.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, Message: "x"})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalHostSaturated {
		t.Fatalf("expected host_saturated refusal, res=%+v err=%v", res, err)
	}

	// Policy load error bubbles cleanly.
	badPolicySvc := NewService(Dependencies{
		ResolvePolicy: func(string, string, string) (wbconfig.ResolvedGitPolicy, error) {
			return wbconfig.ResolvedGitPolicy{}, errors.New("bad config")
		},
	})
	if _, err := badPolicySvc.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, Message: "x"}); err == nil {
		t.Fatal("expected policy error")
	}

	// Generic git commit failure (non-"nothing to commit") returns error.
	failCommitSvc := NewService(Dependencies{
		Now: func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) },
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app"}}, nil
		},
		ResolvePolicy: func(string, string, string) (wbconfig.ResolvedGitPolicy, error) {
			return wbconfig.ResolvedGitPolicy{AllowNoVerify: true}, nil
		},
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) > 0 && args[0] == "commit" {
				return CommandResult{Stderr: "gpg failed to sign"}, errors.New("exit 1")
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	if _, err := failCommitSvc.Commit(context.Background(), CommitRequest{
		WorkDir: repoDir, ProjectsRoot: projectsRoot, Message: "x", NoVerify: true, Reason: "test",
	}); err == nil || !strings.Contains(err.Error(), "gpg failed to sign") {
		t.Fatalf("expected git commit failure error, got %v", err)
	}

	// Helper unit checks for parseRepoSlugFromURL and appendGitTrailer.
	if got := parseRepoSlugFromURL("git@github.com:sneat-dev/wb.git"); got != "sneat-dev/wb" {
		t.Fatalf("ssh slug = %q", got)
	}
	if got := parseRepoSlugFromURL("https://github.com/sneat-dev/wb.git"); got != "sneat-dev/wb" {
		t.Fatalf("https slug = %q", got)
	}
	if got := parseRepoSlugFromURL(""); got != "" {
		t.Fatalf("empty slug = %q", got)
	}
	if got := parseRepoSlugFromURL("https://example.com/single"); got != "" {
		t.Fatalf("single segment slug = %q", got)
	}
	if got := appendGitTrailer("", "Wb-Effort", "e1"); got != "Wb-Effort: e1" {
		t.Fatalf("empty msg trailer = %q", got)
	}
	if got := appendGitTrailer("msg", "", "v"); got != "msg" {
		t.Fatalf("empty key trailer = %q", got)
	}
	ref := &RefusalError{Code: "c", Reason: "reason only"}
	if ref.Error() != "reason only" {
		t.Fatalf("unexpected refusal error string: %q", ref.Error())
	}
	ref2 := &RefusalError{Code: "c", Reason: "r", Remedy: "fix it"}
	if ref2.Error() != "r (fix it)" {
		t.Fatalf("unexpected refusal with remedy: %q", ref2.Error())
	}
	if isProtectedBranch("", "main") {
		t.Fatal("empty branch must not be protected")
	}
	if got := parseRepoSlugFromURL("https://example.com"); got != "" {
		t.Fatalf("host-only url = %q", got)
	}
	if endsWithGitTrailerBlock("subject\n\nnot a trailer") {
		t.Fatal("non-trailer paragraph must return false")
	}

	// prepareTempAllIndex error paths (rev-parse fail, missing index, git add -u fail).
	svcIdxRevErr := NewService(Dependencies{
		RunCommand: func(context.Context, string, []string, io.Reader, string, ...string) (CommandResult, error) {
			return CommandResult{}, errors.New("rev-parse fail")
		},
	})
	if tmp, cleanup, err := svcIdxRevErr.prepareTempAllIndex(context.Background(), repoDir); err != nil || tmp != "" {
		t.Fatalf("expected noop when rev-parse fails: tmp=%q err=%v", tmp, err)
	} else {
		cleanup()
	}
	svcIdxMissing := NewService(Dependencies{
		RunCommand: func(context.Context, string, []string, io.Reader, string, ...string) (CommandResult, error) {
			return CommandResult{Stdout: filepath.Join(t.TempDir(), "missing-index")}, nil
		},
	})
	if tmp, cleanup, err := svcIdxMissing.prepareTempAllIndex(context.Background(), repoDir); err != nil || tmp != "" {
		t.Fatalf("expected noop when index missing: tmp=%q err=%v", tmp, err)
	} else {
		cleanup()
	}
	svcIdxAddFail := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app"}}, nil
		},
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) >= 2 && args[0] == "add" && args[1] == "-u" {
				return CommandResult{}, errors.New("add -u fail")
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	if _, err := svcIdxAddFail.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, All: true, Message: "x"}); err == nil {
		t.Fatal("expected prepareTempAllIndex add -u error")
	}

	// --amend failure when git log -1 fails.
	svcLogFail := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app"}}, nil
		},
		ResolvePolicy: func(string, string, string) (wbconfig.ResolvedGitPolicy, error) {
			return wbconfig.ResolvedGitPolicy{AllowNoVerify: true}, nil
		},
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) > 0 && args[0] == "log" {
				return CommandResult{}, errors.New("log failed")
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	if _, err := svcLogFail.Commit(context.Background(), CommitRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, Amend: true, NoVerify: true, Reason: "test"}); err == nil {
		t.Fatal("expected git log -1 error on amend")
	}

	// inspectCheckout fallback paths: empty WorkDir, manifest fallback, missing origin/HEAD, branch --show-current failure, actor manifest provenance.
	bareLocal := t.TempDir()
	runGitTest(t, bareLocal, "init", "-b", "dev")
	runGitTest(t, bareLocal, "config", "user.name", "T")
	runGitTest(t, bareLocal, "config", "user.email", "t@example.test")
	svcFallback := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{}, errors.New("no marker")
		},
		ReadManifest: func(string) (worktrees.Manifest, error) {
			return worktrees.Manifest{Repository: "acme/fallback", Base: "develop", EffortID: "eff-1", Model: "m1", AgentRuntime: "codex", AgentID: "ag-1"}, nil
		},
		CurrentSessionIdentity: func() worktrees.AgentIdentity { return worktrees.AgentIdentity{} },
	})
	info, err := svcFallback.inspectCheckout(context.Background(), bareLocal, projectsRoot)
	if err != nil || info.Repository != "acme/fallback" || info.BaseBranch != "develop" {
		t.Fatalf("unexpected fallback checkout info: %+v err=%v", info, err)
	}
	actor := svcFallback.resolveActorProvenance(info)
	if actor.Model != "m1" || actor.Harness != "codex" || actor.AgentID != "ag-1" {
		t.Fatalf("unexpected manifest fallback actor: %+v", actor)
	}
	// When origin/HEAD and manifest are absent, BaseBranch falls back to "main".
	svcEmptyBase := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{}, errors.New("no marker")
		},
		ReadManifest: func(string) (worktrees.Manifest, error) { return worktrees.Manifest{}, errors.New("no manifest") },
	})
	infoUnborn, err := svcEmptyBase.inspectCheckout(context.Background(), bareLocal, projectsRoot)
	if err != nil || infoUnborn.BaseBranch != "main" {
		t.Fatalf("expected base branch fallback to main: %+v err=%v", infoUnborn, err)
	}
	// Empty workDir uses os.Getwd().
	if _, err := svcEmptyBase.inspectCheckout(context.Background(), "", projectsRoot); err != nil {
		t.Fatalf("inspectCheckout empty workDir from repo: %v", err)
	}
	// git branch --show-current failure bubbles.
	svcBranchErr := NewService(Dependencies{
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) > 0 && args[0] == "branch" {
				return CommandResult{}, errors.New("branch fail")
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	if _, err := svcBranchErr.inspectCheckout(context.Background(), bareLocal, projectsRoot); err == nil {
		t.Fatal("expected branch inspect error")
	}

	// writePrivateTempFileIn error path + hook stdin reader / temp file error paths + prepareTempAllIndex temp file error path.
	if _, err := writePrivateTempFileIn(filepath.Join(t.TempDir(), "missing"), "p-*", []byte("x")); err == nil {
		t.Fatal("expected temp file creation error in missing dir")
	}
	hookSvc := NewService(Dependencies{ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" }})
	if _, err := hookSvc.runGovernedHook(context.Background(), repoDir, projectsRoot, "", "pre-push", 1, nil, iotest.ErrReader(errors.New("read fail"))); err == nil || !strings.Contains(err.Error(), "read pre-push hook stdin") {
		t.Fatalf("expected hook stdin read error, got %v", err)
	}
	tmpFailSvc := NewService(Dependencies{
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
		WriteTempFile:    func(string, []byte) (string, error) { return "", errors.New("disk full") },
	})
	if _, err := tmpFailSvc.runGovernedHook(context.Background(), repoDir, projectsRoot, "", "pre-push", 1, nil, strings.NewReader("ref\n")); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("expected hook temp file error, got %v", err)
	}
	if _, _, err := tmpFailSvc.prepareTempAllIndex(context.Background(), repoDir); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("expected temp index error, got %v", err)
	}
}
