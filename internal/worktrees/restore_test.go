package worktrees

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

const restoreTestSHA = "0123456789abcdef0123456789abcdef01234567"
const restoreOtherSHA = "789abcdef0123456789abcdef0123456789abcde"

func restorePRJSON(branch, headRepo, baseRepo, sha string) string {
	return fmt.Sprintf(`{"head":{"sha":%q,"ref":%q,"repo":{"full_name":%q}},"base":{"repo":{"full_name":%q}}}`, sha, branch, headRepo, baseRepo)
}

func TestRestoreResolvesAllRefsBeforeCallingCreateForEachRepository(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"app", "lib", "web"} {
		if err := os.MkdirAll(filepath.Join(root, "acme", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var calls []string
	run := func(_ context.Context, _ string, name string, args ...string) (runner.Result, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch len(calls) {
		case 1:
			return runner.Result{Stdout: restoreTestSHA + "\trefs/heads/topic\n"}, nil
		case 2:
			return runner.Result{Stdout: restoreOtherSHA + "\trefs/tags/pin\n" + restoreTestSHA + "\trefs/tags/pin^{}\n"}, nil
		case 3:
			return runner.Result{Stdout: restorePRJSON("review", "acme/web", "Acme/Web", restoreOtherSHA)}, nil
		default:
			t.Fatalf("unexpected command %s %v", name, args)
			return runner.Result{}, nil
		}
	}
	fault := errors.New("injected refusal")
	beforeCreate := func(string, []string) error { return nil }
	create := func(_ context.Context, repos []string, options CreateOptions) ([]CreateResult, error) {
		if len(calls) < 3 || len(repos) != 1 || options.Operation != "again" || options.Base != "develop" ||
			!options.Resume || !options.SessionRequired || options.WorkLog.Model != "m" || options.restore.beforeCreate == nil {
			t.Fatalf("create %v %+v", repos, options)
		}
		calls = append(calls, repos[0]+" "+options.Branch+" "+options.restore.sha)
		if repos[0] == "acme/lib" {
			options.restore.path = "/expected/lib"
			return nil, fault
		}
		return []CreateResult{{Repository: repos[0], WorktreeDir: options.restore.path, Action: "restored"}}, nil
	}
	results, err := restoreWith(context.Background(), []string{"acme/app:topic", "acme/lib@pin", "acme/web#7"},
		RestoreOptions{ProjectsRoot: root, Task: "again", Base: "develop", WorkLog: WorkLogOptions{Model: "m"}, BeforeCreate: beforeCreate,
			verifyTag: func(_ context.Context, canonical, ref, sha string) error {
				if canonical != filepath.Join(root, "acme", "lib") || ref != "refs/tags/pin" || sha != restoreTestSHA {
					t.Fatalf("verify tag %s %s %s", canonical, ref, sha)
				}
				return nil
			}}, run, create)
	wantCalls := []string{
		"git -C " + filepath.Join(root, "acme/app") + " ls-remote origin refs/heads/topic",
		"git -C " + filepath.Join(root, "acme/lib") + " ls-remote origin refs/tags/pin refs/tags/pin^{}",
		"gh api repos/acme/web/pulls/7",
		"acme/app topic " + restoreTestSHA,
		"acme/lib  " + restoreTestSHA,
		"acme/web review " + restoreOtherSHA,
	}
	if err != nil || !reflect.DeepEqual(calls, wantCalls) || len(results) != 3 {
		t.Fatalf("restore = %+v, %v; calls %v", results, err, calls)
	}
	if results[0].Action != "restored" || !strings.HasSuffix(results[0].WorktreeDir, filepath.Join("again", "acme", "app")) ||
		results[1].Action != "refused" || results[1].WorktreeDir != "/expected/lib" || results[1].SHA != restoreTestSHA ||
		!errors.Is(results[1].Err, fault) || results[2].SHA != restoreOtherSHA {
		t.Fatalf("unexpected outcomes: %+v", results)
	}
}

func TestRestoreReportsEveryUnresolvedRefBeforeAnyCreation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	create := func(context.Context, []string, CreateOptions) ([]CreateResult, error) {
		t.Fatal("creation ran despite unresolved refs")
		return nil, nil
	}
	run := func(_ context.Context, _ string, _ string, args ...string) (runner.Result, error) {
		last := args[len(args)-1]
		switch last {
		case "refs/heads/unreachable":
			return runner.Result{Stderr: "network unreachable"}, errors.New("git failed")
		case "refs/tags/bad^{}":
			return runner.Result{Stdout: "broken\trefs/tags/bad\n"}, nil
		case "repos/acme/app/pulls/7":
			return runner.Result{Stdout: restorePRJSON("topic", "fork/app", "acme/app", restoreTestSHA)}, nil
		case "repos/acme/app/pulls/8":
			return runner.Result{Stderr: "HTTP 403"}, errors.New("gh failed")
		case "repos/acme/app/pulls/9":
			return runner.Result{Stdout: "bad JSON"}, nil
		case "repos/acme/app/pulls/10":
			return runner.Result{Stdout: restorePRJSON("", "acme/app", "acme/app", "123")}, nil
		case "repos/acme/app/pulls/11":
			return runner.Result{Stdout: restorePRJSON("-invalid", "acme/app", "acme/app", restoreTestSHA)}, nil
		default:
			return runner.Result{}, nil
		}
	}
	cases := []struct {
		refs []string
		want []string
	}{
		{[]string{"acme/app#7", "acme/lib:missing", "malformed"}, []string{"differs from base", "origin has no refs/heads/missing", "expected owner/repo"}},
		{[]string{"acme/app:unreachable", "acme/lib@bad", "acme/web#NaN"}, []string{"network unreachable", "invalid remote observation", "invalid pull request number"}},
		{[]string{"acme/app#8", "Acme/APP#9"}, []string{"HTTP 403", "was supplied more than once"}},
		{[]string{"acme/app#9"}, []string{"decode pull request"}},
		{[]string{"acme/app#10"}, []string{"no exact head SHA and branch"}},
		{[]string{"acme/app#11"}, []string{"invalid source branch"}},
		{[]string{"../app:topic"}, []string{"../app:topic:"}},
	}
	for _, tc := range cases {
		results, err := restoreWith(context.Background(), tc.refs, RestoreOptions{ProjectsRoot: root, Task: "task"}, run, create)
		if results != nil || err == nil {
			t.Fatalf("restore %v = %+v, %v", tc.refs, results, err)
		}
		for _, want := range tc.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("restore %v: %v does not contain %q", tc.refs, err, want)
			}
		}
	}
	if results, err := Restore(context.Background(), []string{"acme/app:topic"}, RestoreOptions{}); results != nil || err == nil {
		t.Fatalf("restore with no root = %+v, %v", results, err)
	}
}

func TestRestoreFetchesAndVerifiesOnlyThePinnedCommit(t *testing.T) {
	t.Parallel()
	fault := errors.New("remote failure")
	type response struct {
		out string
		err error
	}
	for _, tc := range []struct {
		name      string
		responses []response
		want      string
	}{
		{name: "pinned object unavailable", responses: []response{{err: fault}, {err: fault}}, want: "fetch pinned commit"},
		{name: "pinned object is a tag", responses: []response{{err: fault}, {}, {out: restoreOtherSHA}}, want: "is not a commit"},
		{name: "pinned commit fetched", responses: []response{{err: fault}, {}, {out: restoreTestSHA}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			run := func(_ context.Context, args ...string) (string, error) {
				if len(calls) >= len(tc.responses) {
					t.Fatalf("unexpected Git call %v", args)
				}
				response := tc.responses[len(calls)]
				calls = append(calls, args)
				return response.out, response.err
			}
			err := fetchRestoreCommit(context.Background(), run, restoreTestSHA)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("prepare = %v, want %q", err, tc.want)
			}
			if len(calls) != len(tc.responses) || len(calls) > 1 && !reflect.DeepEqual(calls[1], []string{"fetch", "--no-tags", "--no-write-fetch-head", "--refmap=", "origin", restoreTestSHA}) {
				t.Fatalf("unexpected Git calls: %v", calls)
			}
		})
	}
}

func TestRestoreConfiguresUpstreamAndPreservesItOnFailure(t *testing.T) {
	t.Parallel()
	fault := errors.New("config locked")
	list := []string{"config", "--local", "--null", "--list"}
	remote := []string{"config", "--local", "--replace-all", "branch.task.remote", "origin"}
	merge := []string{"config", "--local", "--replace-all", "branch.task.merge", "refs/heads/topic"}
	unsetRemote := []string{"config", "--local", "--unset-all", "branch.task.remote"}
	unsetMerge := []string{"config", "--local", "--unset-all", "branch.task.merge"}
	restoreRemote := []string{"config", "--local", "--replace-all", "branch.task.remote", "other"}
	restoreSecondRemote := []string{"config", "--local", "--add", "branch.task.remote", "alternative"}
	for _, tc := range []struct {
		name, upstream, config string
		failAt, failAgain      int
		want                   [][]string
	}{
		{"branch", "topic", "", 0, 0, [][]string{list, remote, merge}},
		{"cannot set remote", "topic", "", 2, 0, [][]string{list, remote}},
		{"already uses origin", "topic", "branch.task.remote\norigin\x00", 2, 0, [][]string{list, merge}},
		{"cannot read config", "", "", 1, 0, [][]string{list}},
		{"tag clears tracking", "", "branch.task.merge\nrefs/heads/topic\x00", 0, 0, [][]string{list, unsetMerge}},
		{"tag without prior tracking", "", "branch.main.merge\nrefs/heads/main\x00", 0, 0, [][]string{list}},
		{"merge failure clears new remote", "topic", "", 3, 0, [][]string{list, remote, merge, unsetRemote}},
		{"merge failure restores prior remote", "topic", "branch.task.remote\nother\x00branch.task.remote\nalternative\x00", 3, 0, [][]string{list, remote, merge, restoreRemote, restoreSecondRemote}},
		{"first recovery write fails", "topic", "branch.task.remote\nother\x00", 3, 4, [][]string{list, remote, merge, restoreRemote}},
		{"next recovery write fails", "topic", "branch.task.remote\nother\x00branch.task.remote\nalternative\x00", 3, 5, [][]string{list, remote, merge, restoreRemote, restoreSecondRemote}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls [][]string
			err := configureRestoreUpstream(context.Background(), func(_ context.Context, args ...string) (string, error) {
				calls = append(calls, args)
				if len(calls) == tc.failAt || len(calls) == tc.failAgain {
					return "", fault
				}
				return tc.config, nil
			}, "task", tc.upstream)
			if !reflect.DeepEqual(calls, tc.want) || errors.Is(err, fault) != (tc.failAt != 0) {
				t.Fatalf("configure = %v, calls %v", err, calls)
			}
		})
	}
}

func TestRestoreTagVerificationRequiresACanonicalClone(t *testing.T) {
	t.Parallel()
	if err := verifyRestoreTag(context.Background(), t.TempDir(), "refs/tags/pin", restoreTestSHA); err == nil {
		t.Fatal("tag verification accepted a directory without a canonical clone")
	}
}

func TestRestoreRefusesWhenExistingCheckoutCannotBeVerified(t *testing.T) {
	t.Parallel()
	worktree, canonical := "/projects/checkouts/task/app", "/projects/acme/app"
	fault := errors.New("Git inspection failed")
	commands := []struct {
		args []string
		out  string
	}{
		{[]string{"branch", "--show-current"}, "topic"},
		{[]string{"rev-parse", "--show-toplevel"}, worktree},
		{[]string{"rev-parse", "--absolute-git-dir"}, canonical + "/.git/worktrees/app"},
		{[]string{"rev-parse", "--path-format=absolute", "--git-common-dir"}, canonical + "/.git"},
		{[]string{"branch", "--show-current"}, "topic"},
		{[]string{"rev-parse", "--verify", "HEAD"}, restoreTestSHA},
		{[]string{"--no-optional-locks", "status", "--porcelain=v1", "--untracked-files=all", "--ignore-submodules=none"}, ""},
	}
	for message, failAt := range map[string]int{"read branch": 1, "verify checkout": 2, "verify HEAD": 6, "read status": 7} {
		t.Run(message, func(t *testing.T) {
			t.Parallel()
			fake := runnertest.New(t)
			for _, cmd := range commands {
				fake.ExpectArgv(append([]string{"git", "-C", worktree}, cmd.args...), runner.Result{CombinedOutput: cmd.out}, nil)
			}
			fake.FailCall(failAt, fault)
			ctx := context.WithValue(context.Background(), gitRunnerContextKey{}, fake)
			results, err := checkRestoredCheckout(ctx, &canonicalRepository{path: canonical}, CreateResult{WorktreeDir: worktree}, restoreTestSHA)
			if results != nil || err == nil || !strings.Contains(err.Error(), fault.Error()) || fake.CallCount() != failAt {
				t.Fatalf("inspect checkout = %+v, %v (Git calls %d)", results, err, fake.CallCount())
			}
		})
	}
}

func TestRestoreRejectsAnExistingBranchThatMovesDuringPublication(t *testing.T) {
	t.Parallel()
	request, close := fakeSecurePublication(t)
	t.Cleanup(close)
	request.pinned = restoreTestSHA
	request.branchExists = true
	if err := addWorktreeAtSecureDestination(context.Background(), request); err == nil || !strings.Contains(err.Error(), "expected "+restoreTestSHA) {
		t.Fatalf("publication accepted a moved branch: %v", err)
	}
	if *request.publication != nil {
		t.Fatal("moved branch received a publication receipt")
	}
}

func TestRestorePreservesBranchInspectionErrors(t *testing.T) {
	t.Parallel()
	fault := errors.New("cannot inspect local branch")
	for _, phase := range []string{"registry", "tip"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ports := createWorkflowPorts{
				branchWorktree: func(context.Context, *canonicalRepository, string) (bool, string, error) {
					if phase == "registry" {
						return false, "", fault
					}
					return false, "", nil
				},
				git: func(context.Context, *canonicalRepository, ...string) (string, error) { return "", fault },
			}
			if err := checkRestoreBranch(context.Background(), ports, nil, "topic", "", restoreTestSHA); !errors.Is(err, fault) {
				t.Fatalf("check branch = %v", err)
			}
		})
	}
}

func TestRestorePreservesInspectionPreflightErrors(t *testing.T) {
	t.Parallel()
	fault := errors.New("cannot locate restore path")
	for _, phase := range []string{"canonical clone", "store placement", "destination path"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			options := fakeCreateOptions(t)
			ports := options.ports
			switch phase {
			case "canonical clone":
				ports.openCanonical = func(string) (*canonicalRepository, error) { return nil, fault }
			case "store placement":
				ports.userPlacement = func(context.Context, userStorePolicy, string, string) (WorktreePlacement, error) {
					return WorktreePlacement{}, fault
				}
			case "destination path":
				ports.worktreePath = func(WorktreePlacement, string, string) (string, error) { return "", fault }
			}
			got, err := inspectRestoreCheckout(context.Background(), ports, userStorePolicy{}, options.ProjectsRoot, options.ProjectsRoot, "acme/app", options)
			if got != nil || !errors.Is(err, fault) {
				t.Fatalf("inspect restore = %+v, %v", got, err)
			}
		})
	}
}

func TestRestoreRefusesWhenTaskLockCannotBeInspected(t *testing.T) {
	t.Parallel()
	options := fakeCreateOptions(t)
	options.restore = &restorePin{}
	ports := options.ports
	path := t.TempDir()
	ports.worktreePath = func(WorktreePlacement, string, string) (string, error) { return path, nil }
	home := filepath.Join(options.ProjectsRoot, strings.Repeat("x", 300))
	got, err := inspectRestoreCheckout(context.Background(), ports, userStorePolicy{}, home, path, "acme/app", options)
	if got != nil || err == nil || !strings.Contains(err.Error(), "inspect restore task lock") {
		t.Fatalf("inspect restore = %+v, %v", got, err)
	}
}
