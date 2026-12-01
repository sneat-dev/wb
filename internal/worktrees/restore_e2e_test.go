//go:build e2e

package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/pathguard"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/session"
)

func restoreTestSession(t *testing.T, f *gitFixture, pid int, name, model string) {
	t.Helper()
	record, err := session.Register(filepath.Join(f.home, session.DirName), session.Record{
		PID: pid, Runtime: "codex", Model: model, NativeHarnessID: name,
	})
	if err != nil {
		t.Fatal(err)
	}
	SetSessionResolver(func() (AgentIdentity, bool) {
		return AgentIdentity{PID: pid, Runtime: record.Runtime, Model: record.Model, AgentID: name,
			WBSessionID: record.WBSessionID, Registered: true}, true
	})
	t.Cleanup(func() { SetSessionResolver(nil) })
}

func restoreTestOptions(t *testing.T, f *gitFixture) RestoreOptions {
	t.Helper()
	log, err := (WorkLogOptions{Model: "restore-model", RequireOriginalPrompt: true}).WithOriginalPromptFromStdin([]byte("exact restore request\n"))
	if err != nil {
		t.Fatal(err)
	}
	return RestoreOptions{ProjectsRoot: f.projectsRoot, Task: "restore-me", WorkLog: log}
}

func createSavedRestoreSource(t *testing.T, f *gitFixture, repository, task, branch string) (CreateResult, string) {
	t.Helper()
	created, err := Create(context.Background(), []string{repository}, CreateOptions{
		ProjectsRoot: f.projectsRoot, Operation: task, Branch: branch, WorkLog: WorkLogOptions{Model: "original-model"},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkout := created[0]
	writeRestoreFile(t, checkout.WorktreeDir, "README.md", "saved request\n")
	gitTest(t, checkout.WorktreeDir, "add", "README.md")
	gitTest(t, checkout.WorktreeDir, "commit", "-m", "saved work")
	gitTest(t, checkout.WorktreeDir, "push", "-u", "origin", checkout.Branch)
	return checkout, gitTestOutput(t, checkout.WorktreeDir, "rev-parse", "HEAD")
}

func writeRestoreFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func retireRestoreSource(t *testing.T, f *gitFixture, c CreateResult, task, containedIn string) RetireResult {
	t.Helper()
	result, err := Retire(context.Background(), RetireOptions{
		ProjectsRoot: f.projectsRoot, Task: task, Repository: c.Repository, Saved: true, Apply: true,
		ContainedIn: containedIn, RemoteOwnership: retireAllowRemoteOwner,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("retired checkout remains: %v", err)
	}
	return result
}

//nolint:paralleltest // The Git fixtures and registered session set process-wide identity and paths.
func TestE2ERestoreSavedWorktreesAcrossRepositories(t *testing.T) {
	f := newGitFixture(t)
	configureFixtureSharedWorktrees(t, f)
	restoreTestSession(t, f, os.Getpid(), "restore-first", "restore-model")
	b := &gitFixture{projectsRoot: f.projectsRoot, home: f.home, remote: filepath.Join(t.TempDir(), "lib.git"),
		canonical: filepath.Join(f.projectsRoot, "acme", "lib")}
	gitTest(t, f.projectsRoot, "clone", "--bare", f.remote, b.remote)
	seedFreshFixtureGitConfig(t, b.remote, true)
	gitTest(t, f.projectsRoot, "clone", b.remote, b.canonical)
	seedFreshFixtureGitConfig(t, b.canonical, false)
	options := restoreTestOptions(t, f)
	aCheckout, aSHA := createSavedRestoreSource(t, f, "acme/app", options.Task, "feature-a")
	bCheckout, bSHA := createSavedRestoreSource(t, b, "acme/lib", options.Task, "feature-b")
	gitTest(t, bCheckout.WorktreeDir, "push", "origin", "HEAD:refs/heads/other-branch")
	retireRestoreSource(t, f, aCheckout, options.Task, "")
	bRetired := retireRestoreSource(t, b, bCheckout, options.Task, "other-branch")
	gitTest(t, b.canonical, "push", "origin", "--delete", "feature-b")
	refs := []string{"acme/app:feature-a", "acme/lib@" + strings.TrimPrefix(bRetired.PinTagRef, "refs/tags/")}

	injected := errors.New("injected repoB worktree creation failure")
	first, err := restoreWith(context.Background(), refs, options, runner.New().Run,
		func(ctx context.Context, repos []string, options CreateOptions) ([]CreateResult, error) {
			if repos[0] == "acme/lib" {
				options.afterStagedWorktreeAdd = func() error { return injected }
			}
			return Create(ctx, repos, options)
		})
	if err != nil || len(first) != 2 || first[0].Action != "restored" || first[0].SHA != aSHA ||
		first[1].Action != "refused" || first[1].Repository != "acme/lib" || first[1].SHA != bSHA ||
		first[1].WorktreeDir != bCheckout.WorktreeDir || !errors.Is(first[1].Err, injected) {
		t.Fatalf("first restore = %+v, %v", first, err)
	}
	if got := gitTestOutput(t, aCheckout.WorktreeDir, "rev-parse", "HEAD"); got != aSHA {
		t.Fatalf("repoA was not preserved: %s", got)
	}
	if _, err := os.Stat(bCheckout.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("repoB checkout remains after failed creation: %v", err)
	}

	second, err := Restore(context.Background(), refs, options)
	if err != nil || len(second) != 2 || second[0].Action != "already" || second[1].Action != "restored" {
		t.Fatalf("second restore = %+v, %v", second, err)
	}
	if got := gitTestOutput(t, aCheckout.WorktreeDir, "rev-parse", "--abbrev-ref", "@{upstream}"); got != "origin/feature-a" {
		t.Fatalf("repoA upstream = %s", got)
	}
	if got := gitTestOutput(t, bCheckout.WorktreeDir, "for-each-ref", "--format=%(upstream)", "refs/heads/"+options.Task); got != "" {
		t.Fatalf("repoB unexpectedly tracks %s", got)
	}
	identity, _ := RegisteredIdentity()
	claimPaths := []string{aCheckout.WorkLogPath, bCheckout.WorkLogPath}
	shas := []string{aSHA, bSHA}
	snapshots := make([]restoreLogSnapshot, 2)
	for i, result := range second {
		if got := gitTestOutput(t, result.WorktreeDir, "rev-parse", "HEAD"); got != shas[i] || result.SHA != shas[i] {
			t.Fatalf("%s HEAD=%s outcome=%+v", result.Repository, got, result)
		}
		claim, _, claimPath, err := activeWorkLogClaim(f.home, result.WorktreeDir)
		if err != nil || claimPath == claimPaths[i] || claim.WBSessionID != identity.WBSessionID ||
			claim.Model != options.WorkLog.Model || claim.Base != "main" || claim.BaseSHA == shas[i] || claim.PromptDigest == "" {
			t.Fatalf("%s active claim = %+v at %s, %v", result.Repository, claim, claimPath, err)
		}
		runDir := filepath.Dir(filepath.Dir(claimPaths[i]))
		terminal, err := os.ReadFile(filepath.Join(runDir, "terminals", filepath.Base(claimPaths[i])))
		if err != nil || !strings.Contains(string(terminal), shas[i]) {
			t.Fatalf("%s's old Work Log no longer has its sealed terminal: %v", result.Repository, err)
		}
		owners, err := ownerViews(result.WorktreeDir)
		if err != nil || len(owners) != 1 || owners[0].PID != identity.PID || owners[0].Model != options.WorkLog.Model {
			t.Fatalf("%s owner records = %+v, %v", result.Repository, owners, err)
		}
		snapshots[i] = snapshotRestoreLog(t, f, result.WorktreeDir)
	}

	restoreTestSession(t, f, os.Getppid(), "restore-second", "another-model")
	options.WorkLog.Model = "another-model"
	third, err := Restore(context.Background(), refs, options)
	if err != nil || len(third) != 2 {
		t.Fatalf("third restore = %+v, %v", third, err)
	}
	for i, result := range third {
		if result.Action != "already" || result.Err != nil || !reflect.DeepEqual(snapshots[i], snapshotRestoreLog(t, f, result.WorktreeDir)) {
			t.Fatalf("%s rerun altered its Work Log or ownership: %+v", result.Repository, result)
		}
	}
}

type restoreLogSnapshot struct {
	path, claim string
	events      []LocalWorkLogEvent
}

func snapshotRestoreLog(t *testing.T, f *gitFixture, worktree string) restoreLogSnapshot {
	t.Helper()
	_, _, path, err := activeWorkLogClaim(f.home, worktree)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	events, err := readLocalEvents(worktree)
	if err != nil {
		t.Fatal(err)
	}
	return restoreLogSnapshot{path: path, claim: string(claim), events: events}
}

//nolint:paralleltest // Each Git case sets process-wide fixture paths and session identity.
func TestE2ERestoreRefusesCheckoutChangesAndLocalBranchConflicts(t *testing.T) {
	for _, scenario := range []string{"staged", "unstaged", "untracked", "different HEAD", "different branch tip", "occupied branch"} {
		t.Run(scenario, func(t *testing.T) { //nolint:paralleltest // The Git fixture sets environment and custody for the current process.
			f := newGitFixture(t)
			restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
			options := restoreTestOptions(t, f)
			checkout, sha := createSavedRestoreSource(t, f, "acme/app", options.Task, "topic")
			filename, body := "README.md", "local bytes\n"
			path := checkout.WorktreeDir
			wantReason := "local changes"
			switch scenario {
			case "different branch tip", "occupied branch":
				retireRestoreSource(t, f, checkout, options.Task, "")
				path = filepath.Join(f.projectsRoot, "other-checkout")
				gitTest(t, f.canonical, "worktree", "add", "-b", checkout.Branch, path, sha)
				if scenario == "different branch tip" {
					writeRestoreFile(t, path, filename, body)
					gitTest(t, path, "commit", "-am", "unpublished")
					wantReason = gitTestOutput(t, path, "rev-parse", "HEAD")
					gitTest(t, f.canonical, "worktree", "remove", path)
					path = ""
				} else {
					writeRestoreFile(t, path, filename, body)
					wantReason = path
				}
			case "different HEAD":
				writeRestoreFile(t, path, filename, body)
				gitTest(t, path, "commit", "-am", "unpublished")
				wantReason = gitTestOutput(t, path, "rev-parse", "HEAD")
			default:
				if scenario == "untracked" {
					filename = "new.txt"
					// Even a user preference to hide untracked files cannot
					// hide dirty work from restore.
					gitTest(t, f.canonical, "config", "status.showUntrackedFiles", "no")
				}
				writeRestoreFile(t, path, filename, body)
				if scenario == "staged" {
					gitTest(t, path, "add", filename)
				}
			}
			beforeTip := gitTestOutput(t, f.canonical, "rev-parse", checkout.Branch)
			var beforeStatus string
			if path != "" {
				beforeStatus = gitTestOutput(t, path, "status", "--porcelain", "--untracked-files=all")
			}
			results, err := Restore(context.Background(), []string{"acme/app:topic"}, options)
			if err != nil || len(results) != 1 || results[0].Action != "refused" || results[0].Err == nil ||
				!strings.Contains(results[0].Err.Error(), wantReason) || results[0].WorktreeDir != checkout.WorktreeDir || results[0].SHA != sha {
				t.Fatalf("restore = %+v, %v", results, err)
			}
			if got := gitTestOutput(t, f.canonical, "rev-parse", checkout.Branch); got != beforeTip {
				t.Fatalf("branch moved from %s to %s", beforeTip, got)
			}
			if path != "" {
				content, err := os.ReadFile(filepath.Join(path, filename))
				if err != nil || string(content) != body || beforeStatus != gitTestOutput(t, path, "status", "--porcelain", "--untracked-files=all") {
					t.Fatalf("local checkout bytes or index changed: %q, %v", content, err)
				}
			}
			if path != checkout.WorktreeDir {
				if _, err := os.Stat(checkout.WorktreeDir); !os.IsNotExist(err) {
					t.Fatalf("refused target checkout exists: %v", err)
				}
			}
		})
	}
}

//nolint:paralleltest // Each Git case sets process-wide fixture paths and session identity.
func TestE2ERestorePinsHeadSeparatelyFromLifecycleBase(t *testing.T) {
	for _, base := range []string{"main", "develop"} {
		t.Run(base, func(t *testing.T) { //nolint:paralleltest // The Git fixture configures process-wide paths.
			f := newGitFixture(t)
			restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
			options := restoreTestOptions(t, f)
			gitTest(t, f.canonical, "push", "origin", "main:refs/heads/develop")
			gitTest(t, f.remote, "symbolic-ref", "HEAD", "refs/heads/develop")
			checkout, sha := createSavedRestoreSource(t, f, "acme/app", options.Task, "topic")
			retireRestoreSource(t, f, checkout, options.Task, "")
			if base == "develop" {
				options.Base = base
			}
			// The lifecycle branch can advance independently of the saved
			// work. The new Work Log still needs an ancestor of its HEAD.
			main := gitTestOutput(t, f.canonical, "rev-parse", "main")
			later := gitTestOutput(t, f.canonical, "commit-tree", main+"^{tree}", "-p", main, "-m", "base advanced")
			gitTest(t, f.canonical, "push", "origin", later+":refs/heads/"+base)
			writeRestoreFile(t, f.canonical, "README.md", "dirty canonical clone\n")
			canonicalStatus := gitTestOutput(t, f.canonical, "status", "--porcelain")
			results, err := restoreWith(context.Background(), []string{"acme/app:topic"}, options, runner.New().Run,
				func(ctx context.Context, repos []string, o CreateOptions) ([]CreateResult, error) {
					// Advance the remote branch after ls-remote has returned.
					// The pinned commit is still reachable and must win.
					advanced := gitTestOutput(t, f.canonical, "commit-tree", sha+"^{tree}", "-p", sha, "-m", "remote advanced")
					gitTest(t, f.canonical, "push", "origin", advanced+":refs/heads/topic")
					return Create(ctx, repos, o)
				})
			if err != nil || len(results) != 1 || results[0].Action != "restored" || results[0].SHA != sha || results[0].Base != base {
				t.Fatalf("restore = %+v, %v", results, err)
			}
			claim, _, _, err := activeWorkLogClaim(f.home, results[0].WorktreeDir)
			if err != nil || claim.Base != base || claim.BaseSHA != main || gitTestOutput(t, results[0].WorktreeDir, "rev-parse", "HEAD") != sha ||
				canonicalStatus != gitTestOutput(t, f.canonical, "status", "--porcelain") {
				t.Fatalf("restore head, claim base or canonical state changed: %+v, %v", claim, err)
			}
		})
	}
}

//nolint:paralleltest // The Git fixture sets environment and custody for the current process.
func TestE2ERestoreResolvesPRHeadAndRefusesUnresolvedOrDuplicateRepos(t *testing.T) {
	f := newGitFixture(t)
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	options := restoreTestOptions(t, f)
	checkout, sha := createSavedRestoreSource(t, f, "acme/app", options.Task, "topic")
	retireRestoreSource(t, f, checkout, options.Task, "")
	gh := func(ctx context.Context, dir, name string, args ...string) (runner.Result, error) {
		if name == "gh" {
			headRepo := "acme/app"
			if args[1] == "repos/acme/app/pulls/8" {
				headRepo = "other/app"
			}
			return runner.Result{Stdout: restorePRJSON("topic", headRepo, "acme/app", sha)}, nil
		}
		return runner.New().Run(ctx, dir, name, args...)
	}
	for _, refs := range [][]string{
		{"acme/app:topic", "acme/lib:nonexistent"},
		{"acme/app:topic", "acme/app#7"},
		{"acme/app#8"},
	} {
		results, err := restoreWith(context.Background(), refs, options, gh, Create)
		if err == nil || len(results) != 0 {
			t.Fatalf("restore %v = %+v, %v", refs, results, err)
		}
		if _, err := os.Stat(checkout.WorktreeDir); !os.IsNotExist(err) {
			t.Fatalf("checkout created before resolving %v: %v", refs, err)
		}
	}
	// The branch at origin deliberately differs from the pull request head
	// reported by the fake. Only the API SHA may determine the checkout HEAD.
	gitTest(t, f.canonical, "push", "--force", "origin", "main:refs/heads/topic")
	results, err := restoreWith(context.Background(), []string{"acme/app#7"}, options, gh, Create)
	if err != nil || len(results) != 1 || results[0].Action != "restored" || results[0].SHA != sha ||
		gitTestOutput(t, checkout.WorktreeDir, "rev-parse", "HEAD") != sha ||
		gitTestOutput(t, checkout.WorktreeDir, "rev-parse", "--abbrev-ref", "@{upstream}") != "origin/topic" {
		t.Fatalf("restore from PR = %+v, %v", results, err)
	}
}

//nolint:paralleltest // Each Git case registers process-wide session identity.
func TestE2ERestoreReportsCreationFailuresWithoutLeavingACheckout(t *testing.T) {
	injected := errors.New("injected creation failure")
	for _, scenario := range []string{"unrelated history", "missing prompt", "hook refresh", "Work Log reservation", "upstream config", "pinned object unavailable"} {
		t.Run(scenario, func(t *testing.T) { //nolint:paralleltest // Git fixtures and registered sessions configure the process.
			f := newGitFixture(t)
			restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
			options := restoreTestOptions(t, f)
			ctx := context.Background()
			sha := gitTestOutput(t, f.canonical, "rev-parse", "HEAD")
			if scenario == "unrelated history" {
				sha = gitTestOutput(t, f.canonical, "commit-tree", sha+"^{tree}", "-m", "orphan")
			}
			gitTest(t, f.canonical, "push", "origin", sha+":refs/heads/topic")
			want := injected.Error()
			switch scenario {
			case "unrelated history":
				want = "find Work Log base"
			case "missing prompt":
				options.WorkLog = WorkLogOptions{Model: "restore-model", RequireOriginalPrompt: true}
				want = "--original-prompt-file"
			case "hook refresh":
				options.BeforeCreate = func(string, []string) error { return injected }
			case "upstream config":
				ctx = context.WithValue(ctx, canonicalGitInterceptorKey{}, canonicalGitInterceptor(
					func(_ context.Context, args []string, next func() ([]byte, error)) ([]byte, error) {
						if reflect.DeepEqual(args, []string{"config", "--local", "--replace-all", "branch.topic.remote", "origin"}) {
							return nil, injected
						}
						return next()
					}))
			}
			results, err := restoreWith(ctx, []string{"acme/app:topic"}, options, runner.New().Run,
				func(ctx context.Context, repos []string, o CreateOptions) ([]CreateResult, error) {
					if scenario == "Work Log reservation" {
						o.ports.reserveLog = func(string, string, WorkLogOptions) error { return injected }
					}
					if scenario == "pinned object unavailable" {
						o.ports.git = func(ctx context.Context, canonical *canonicalRepository, args ...string) (string, error) {
							if args[len(args)-1] == sha || args[len(args)-1] == sha+"^{commit}" {
								return "", injected
							}
							return gitCanonical(ctx, canonical, args...)
						}
					}
					return Create(ctx, repos, o)
				})
			if err != nil || len(results) != 1 || results[0].Action != "refused" || results[0].Err == nil ||
				!strings.Contains(results[0].Err.Error(), want) {
				t.Fatalf("restore = %+v, %v, want refusal %q", results, err, want)
			}
			if _, err := os.Stat(results[0].WorktreeDir); !os.IsNotExist(err) {
				t.Fatalf("refused checkout remains: %v", err)
			}
			if branch := gitTestOutput(t, f.canonical, "branch", "--list", "topic"); branch != "" {
				t.Fatalf("refused local branch remains: %s", branch)
			}
		})
	}
}

//nolint:paralleltest // These Git cases set the fixture's process-wide paths and identity.
func TestE2ERestoreChecksRequestedBranchBeforeAlready(t *testing.T) {
	for _, refKind := range []string{"branch", "tag"} {
		t.Run(refKind, func(t *testing.T) { //nolint:paralleltest // Each case configures a real Git fixture.
			f := newGitFixture(t)
			restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
			options := restoreTestOptions(t, f)
			checkout, sha := createSavedRestoreSource(t, f, "acme/app", options.Task, "detour")
			branch, ref := "topic", "acme/app:topic"
			gitTest(t, checkout.WorktreeDir, "push", "origin", "HEAD:refs/heads/topic")
			other := filepath.Join(f.projectsRoot, "other")
			reason := "local branch"
			if refKind == "tag" {
				branch, ref = options.Task, "acme/app@pin"
				gitTest(t, checkout.WorktreeDir, "tag", "pin", sha)
				gitTest(t, checkout.WorktreeDir, "push", "origin", "refs/tags/pin")
				gitTest(t, f.canonical, "worktree", "add", "-b", branch, other, sha)
				reason = other
			} else {
				advanced := gitTestOutput(t, checkout.WorktreeDir, "commit-tree", sha+"^{tree}", "-p", sha, "-m", "unpublished")
				gitTest(t, f.canonical, "branch", branch, advanced)
			}
			before := gitTestOutput(t, f.canonical, "rev-parse", branch)
			originalLog := snapshotRestoreLog(t, f, checkout.WorktreeDir)
			result, err := Restore(context.Background(), []string{ref}, options)
			if err != nil || len(result) != 1 || result[0].Action != "refused" || result[0].Err == nil ||
				!strings.Contains(result[0].Err.Error(), reason) || result[0].SHA != sha {
				t.Fatalf("restore = %+v, %v", result, err)
			}
			if gitTestOutput(t, f.canonical, "rev-parse", branch) != before ||
				!reflect.DeepEqual(originalLog, snapshotRestoreLog(t, f, checkout.WorktreeDir)) {
				t.Fatal("restore changed a conflicting branch or the task's Work Log")
			}
		})
	}
}

//nolint:paralleltest // The Git fixture configures process-wide paths and session identity.
func TestE2ERestoreRejectsNonCommitTagsBeforeAnyCreation(t *testing.T) {
	f := newGitFixture(t)
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	options := restoreTestOptions(t, f)
	gitTest(t, f.canonical, "push", "origin", "HEAD:refs/heads/topic")
	b := filepath.Join(f.projectsRoot, "acme", "lib")
	gitTest(t, f.projectsRoot, "clone", f.remote, b)
	seedFreshFixtureGitConfig(t, b, false)
	blob := gitTestOutput(t, b, "rev-parse", "HEAD:README.md")
	tree := gitTestOutput(t, b, "rev-parse", "HEAD^{tree}")
	gitTest(t, b, "tag", "-a", "-m", "blob", "blob-pin", blob)
	gitTest(t, b, "tag", "tree-pin", tree)
	gitTest(t, b, "push", "origin", "refs/tags/blob-pin", "refs/tags/tree-pin")
	results, err := Restore(context.Background(), []string{"acme/app:topic", "acme/lib@blob-pin"}, options)
	if results != nil || err == nil || !strings.Contains(err.Error(), "acme/lib@blob-pin") || !strings.Contains(err.Error(), "is not a commit") {
		t.Fatalf("blob tag restore = %+v, %v", results, err)
	}
	results, err = Restore(context.Background(), []string{"acme/app@tree-pin", "acme/lib@blob-pin"}, options)
	if results != nil || err == nil || !strings.Contains(err.Error(), "acme/app@tree-pin") || !strings.Contains(err.Error(), "acme/lib@blob-pin") {
		t.Fatalf("invalid tags restore = %+v, %v", results, err)
	}
	if _, err := os.Stat(filepath.Join(f.canonical, ".worktrees", options.Task)); !os.IsNotExist(err) {
		t.Fatalf("checkout was created before tag validation: %v", err)
	}
}

//nolint:paralleltest // The Git fixture installs and then clears process-wide session identity.
func TestE2ERestoreRequiresRegistrationAndWritableStoreOnlyForNewCheckouts(t *testing.T) {
	f := newGitFixture(t)
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	options := restoreTestOptions(t, f)
	checkout, sha := createSavedRestoreSource(t, f, "acme/app", options.Task, "topic")
	SetSessionResolver(nil)
	refs := []string{"acme/app:topic"}
	results, err := restoreWith(context.Background(), refs, options, runner.New().Run,
		func(ctx context.Context, repositories []string, options CreateOptions) ([]CreateResult, error) {
			options.ports.checkWritable = func(string, []pathguard.Requirement, pathguard.Probe) error {
				t.Fatal("existing checkout required write access")
				return nil
			}
			return Create(ctx, repositories, options)
		})
	if err != nil || len(results) != 1 || results[0].Action != "already" || results[0].SHA != sha ||
		results[0].WorktreeDir != checkout.WorktreeDir {
		t.Fatalf("unregistered restore = %+v, %v", results, err)
	}
	options.Task = "another-task"
	results, err = Restore(context.Background(), refs, options)
	if err != nil || len(results) != 1 || results[0].Err == nil || !strings.Contains(results[0].Err.Error(), "requires a live registered") {
		t.Fatalf("new restore from unregistered caller = %+v, %v", results, err)
	}
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	denied := errors.New("store is read-only")
	results, err = restoreWith(context.Background(), refs, options, runner.New().Run,
		func(ctx context.Context, repositories []string, options CreateOptions) ([]CreateResult, error) {
			options.ports.checkWritable = func(string, []pathguard.Requirement, pathguard.Probe) error {
				return denied
			}
			return Create(ctx, repositories, options)
		})
	if err != nil || len(results) != 1 || !errors.Is(results[0].Err, denied) {
		t.Fatalf("restore with read-only destination = %+v, %v", results, err)
	}
	if _, err := os.Stat(filepath.Join(f.home, "worktrees", options.Task)); !os.IsNotExist(err) {
		t.Fatalf("refused restore prepared a task directory: %v", err)
	}
}

//nolint:paralleltest // The Git fixture sets environment and custody for the current process.
func TestE2ERestoreFailedPublicationPreservesExistingBranchUpstream(t *testing.T) {
	f := newGitFixture(t)
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	options := restoreTestOptions(t, f)
	gitTest(t, f.canonical, "push", "origin", "HEAD:refs/heads/topic")
	gitTest(t, f.canonical, "remote", "add", "alternate", f.remote)
	gitTest(t, f.canonical, "fetch", "alternate", "main")
	gitTest(t, f.canonical, "branch", "--track", "topic", "alternate/main")
	injected := errors.New("injected publication failure")
	for _, failClaim := range []bool{true, false} {
		ctx := context.WithValue(context.Background(), canonicalGitInterceptorKey{}, canonicalGitInterceptor(
			func(_ context.Context, args []string, next func() ([]byte, error)) ([]byte, error) {
				if !failClaim && reflect.DeepEqual(args, []string{"config", "--local", "--replace-all", "branch.topic.merge", "refs/heads/topic"}) {
					return nil, injected
				}
				return next()
			}))
		results, err := restoreWith(ctx, []string{"acme/app:topic"}, options, runner.New().Run,
			func(ctx context.Context, repositories []string, options CreateOptions) ([]CreateResult, error) {
				if failClaim {
					options.afterWorkLogClaim = func(CreateResult) error { return injected }
				}
				return Create(ctx, repositories, options)
			})
		if err != nil || len(results) != 1 || results[0].Action != "refused" || !errors.Is(results[0].Err, injected) {
			t.Fatalf("restore = %+v, %v", results, err)
		}
		if upstream := gitTestOutput(t, f.canonical, "rev-parse", "--abbrev-ref", "topic@{upstream}"); upstream != "alternate/main" {
			t.Fatalf("refused restore changed pre-existing upstream to %q", upstream)
		}
		if _, err := os.Stat(results[0].WorktreeDir); !os.IsNotExist(err) {
			t.Fatalf("refused checkout remains: %v", err)
		}
	}
}

//nolint:paralleltest // The Git fixture configures process-wide paths and session identity.
func TestE2ERestoreReportsTagBranchNamingAndInspectionFailures(t *testing.T) {
	f := newGitFixture(t)
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	options := restoreTestOptions(t, f)
	checkout, sha := createSavedRestoreSource(t, f, "acme/app", options.Task, "detour")
	gitTest(t, checkout.WorktreeDir, "tag", "pin", sha)
	gitTest(t, checkout.WorktreeDir, "push", "origin", "refs/tags/pin")
	fault := errors.New("injected tag branch inspection failure")
	for _, scenario := range []string{"base fetch", "branch policy", "branch lookup"} {
		results, err := restoreWith(context.Background(), []string{"acme/app@pin"}, options, runner.New().Run,
			func(ctx context.Context, repositories []string, options CreateOptions) ([]CreateResult, error) {
				switch scenario {
				case "base fetch":
					options.ports.git = func(ctx context.Context, canonical *canonicalRepository, args ...string) (string, error) {
						if args[0] == "fetch" {
							return "", fault
						}
						return gitCanonical(ctx, canonical, args...)
					}
				case "branch policy":
					options.ports.deriveBranch = func(context.Context, branchNamingOptions) (string, error) {
						return "", fault
					}
				case "branch lookup":
					options.ports.branchExists = func(context.Context, *canonicalRepository, string) (bool, error) {
						return false, fault
					}
				}
				return Create(ctx, repositories, options)
			})
		if err != nil || len(results) != 1 || results[0].Action != "refused" || !errors.Is(results[0].Err, fault) {
			t.Fatalf("%s restore = %+v, %v", scenario, results, err)
		}
	}
}

//nolint:paralleltest // The Git fixture configures process-wide paths and session identity.
func TestE2ERestoreRechecksCheckoutAfterWritePreflight(t *testing.T) {
	f := newGitFixture(t)
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	options := restoreTestOptions(t, f)
	sha := gitTestOutput(t, f.canonical, "rev-parse", "HEAD")
	gitTest(t, f.canonical, "push", "origin", sha+":refs/heads/topic")
	var concurrent []CreateResult
	results, err := restoreWith(context.Background(), []string{"acme/app:topic"}, options, runner.New().Run,
		func(ctx context.Context, repos []string, options CreateOptions) ([]CreateResult, error) {
			options.ports.checkWritable = func(string, []pathguard.Requirement, pathguard.Probe) error {
				var err error
				concurrent, err = Create(ctx, repos, CreateOptions{
					ProjectsRoot: f.projectsRoot, Operation: options.Operation, Branch: "topic",
					WorkLog: WorkLogOptions{Model: "concurrent-model"},
				})
				return err
			}
			return Create(ctx, repos, options)
		})
	if err != nil || len(concurrent) != 1 || len(results) != 1 || results[0].Action != "already" ||
		results[0].WorktreeDir != concurrent[0].WorktreeDir || results[0].SHA != sha {
		t.Fatalf("restore = %+v, %v; concurrent create = %+v", results, err, concurrent)
	}
	claim, _, _, err := activeWorkLogClaim(f.home, results[0].WorktreeDir)
	if err != nil || claim.Model != "concurrent-model" {
		t.Fatalf("restore changed concurrent Work Log: %+v, %v", claim, err)
	}
}

//nolint:paralleltest // The Git fixture configures process-wide paths and session identity.
func TestE2ERestoreRefusesWhileAnotherRestoreIsPublishing(t *testing.T) {
	f := newGitFixture(t)
	restoreTestSession(t, f, os.Getpid(), "restore-owner", "restore-model")
	options := restoreTestOptions(t, f)
	sha := gitTestOutput(t, f.canonical, "rev-parse", "HEAD")
	gitTest(t, f.canonical, "push", "origin", sha+":refs/heads/topic")
	refs := []string{"acme/app:topic"}
	fault := errors.New("injected first restore failure")
	outer, err := restoreWith(context.Background(), refs, options, runner.New().Run,
		func(ctx context.Context, repos []string, creation CreateOptions) ([]CreateResult, error) {
			creation.afterWorkLogClaim = func(CreateResult) error {
				inner, err := Restore(ctx, refs, options)
				if err != nil || len(inner) != 1 || inner[0].Action != "refused" ||
					inner[0].Err == nil || !strings.Contains(inner[0].Err.Error(), "locked by another operation") {
					t.Errorf("restore during publication = %+v, %v", inner, err)
				}
				return fault
			}
			return Create(ctx, repos, creation)
		})
	if err != nil || len(outer) != 1 || !errors.Is(outer[0].Err, fault) {
		t.Fatalf("first restore = %+v, %v", outer, err)
	}
	if _, err := os.Stat(outer[0].WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("checkout remains after failed publication: %v", err)
	}
}
