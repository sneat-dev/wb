package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/githubobserver/testfixture"
	"github.com/sneat-dev/wb/internal/mechanicalchange"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// orchCovPullRequestView decodes a pull request view from the wire shape, which
// is how these tests reach the anonymous head/base repository fields a
// hand-written composite literal cannot spell.
func orchCovPullRequestView(t *testing.T, raw string) githubchecks.PullRequestView {
	t.Helper()
	var view githubchecks.PullRequestView
	if err := json.Unmarshal([]byte(raw), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

// orchCovPutMergeScript answers the merge write. exit/stdout/stderr are files
// under the state directory.
const orchCovPutMergeScript = `#!/bin/sh
S="$ORCHCOV_GH_STATE"
if [ "$1" = api ] && [ "$2" = --method ] && [ "$3" = PUT ]; then
  if [ -s "$S/stderr" ]; then cat "$S/stderr" >&2; fi
  if [ -s "$S/stdout" ]; then cat "$S/stdout"; fi
  exit "$(cat "$S/exit")"
fi
echo "unexpected gh args: $*" >&2
exit 30
`

func TestOrchCovMergePullRequestReturnsTheLandedCommit(t *testing.T) {
	state := testfixture.ScriptState(t, orchCovPutMergeScript)
	state.Answer(t, "exit", "0")
	state.Answer(t, "stdout", `{"sha":"0123456789abcdef0123456789abcdef01234567","merged":true}`)
	state.Answer(t, "stderr", "")

	sha, refusal, err := mergePullRequest(context.Background(), "acme/app", "7", "candidate", "squash", "feat: the change", "body")
	if err != nil || refusal != nil {
		t.Fatalf("merge = %q refusal=%+v err=%v", sha, refusal, err)
	}
	if sha != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("merge sha = %q", sha)
	}
}

func TestOrchCovMergePullRequestClassifiesEveryRefusal(t *testing.T) {
	for _, test := range []struct {
		name     string
		exit     string
		stdout   string
		stderr   string
		wantCode string
		wantIn   string
	}{
		{
			name: "head moved", exit: "1",
			stdout:   `{"message":"Head branch was modified. Review and try the merge again."}`,
			wantCode: LandRefusalHeadMoved, wantIn: "the branch moved after its checks were observed",
		},
		{
			name: "base moved", exit: "1",
			stdout:   `{"message":"Base branch was modified. Review and try the merge again."}`,
			wantCode: LandRefusalHeadMoved, wantIn: "Base branch was modified",
		},
		{
			name: "rejected with a message", exit: "1",
			stdout:   `{"message":"Pull Request is not mergeable"}`,
			wantCode: LandRefusalMergeRejected, wantIn: "Pull Request is not mergeable",
		},
		{
			name: "rejected with only stderr", exit: "1",
			stderr:   "gh: Not Found (HTTP 404)",
			wantCode: LandRefusalMergeRejected, wantIn: "gh: Not Found (HTTP 404)",
		},
		{
			name: "rejected with only stdout", exit: "1",
			stdout:   "the server exploded",
			wantCode: LandRefusalMergeRejected, wantIn: "the server exploded",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := testfixture.ScriptState(t, orchCovPutMergeScript)
			state.Answer(t, "exit", test.exit)
			state.Answer(t, "stdout", test.stdout)
			state.Answer(t, "stderr", test.stderr)

			sha, refusal, err := mergePullRequest(context.Background(), "acme/app", "7", "candidate", "squash", "subject", "body")
			if err != nil {
				t.Fatal(err)
			}
			if refusal == nil || refusal.code != test.wantCode || sha != "" {
				t.Fatalf("merge refusal = %+v (sha %q)", refusal, sha)
			}
			if !strings.Contains(refusal.reason, test.wantIn) {
				t.Fatalf("refusal reason %q does not contain %q", refusal.reason, test.wantIn)
			}
		})
	}
}

func TestMergePullRequestLeavesTransientWriteOutcomeResumable(t *testing.T) {
	for _, stderr := range []string{"gh: Internal Server Error (HTTP 500)", "gh: Bad Gateway (HTTP 502)"} {
		t.Run(stderr, func(t *testing.T) {
			state := testfixture.ScriptState(t, orchCovPutMergeScript)
			state.Answer(t, "exit", "1")
			state.Answer(t, "stdout", "")
			state.Answer(t, "stderr", stderr)

			sha, refusal, err := mergePullRequest(context.Background(), "acme/app", "7", "candidate", "squash", "subject", "body")
			if sha != "" || refusal != nil {
				t.Fatalf("transient merge write = sha %q refusal %+v, want neither", sha, refusal)
			}
			if err == nil || !errors.Is(err, githubobserver.ErrTransientMutationOutcomeUnknown) {
				t.Fatalf("transient merge write error = %v, want resumable unknown-outcome error", err)
			}
		})
	}
}

func TestMergePullRequestTreatsCallerDeadlineAfterDispatchAsUnknown(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "mutation-dispatched")
	script := `#!/bin/sh
if [ "$1" = api ] && [ "$2" = --method ] && [ "$3" = PUT ]; then
  printf dispatched >"$ORCHCOV_MUTATION_MARKER"
  exec sleep 60
fi
exit 30
`
	testfixture.InstallGH(t, script)
	t.Setenv("ORCHCOV_MUTATION_MARKER", marker)
	ctx := &mutationFixtureDeadline{Context: context.Background(), done: make(chan struct{})}
	t.Cleanup(ctx.trigger)
	dispatched := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(30 * time.Second)
		for {
			contents, err := os.ReadFile(marker)
			if err == nil && string(contents) == "dispatched" {
				ctx.trigger()
				dispatched <- nil
				return
			}
			if time.Now().After(deadline) {
				ctx.trigger()
				dispatched <- fmt.Errorf("native mutation dispatch readiness: contents=%q err=%v", contents, err)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	sha, refusal, err := mergePullRequest(ctx, "acme/app", "7", "candidate", "squash", "subject", "body")
	if dispatchErr := <-dispatched; dispatchErr != nil {
		t.Fatal(dispatchErr)
	}
	if ctx.Err() != context.DeadlineExceeded {
		t.Fatal("native dispatch did not trigger caller deadline")
	}
	if sha != "" || refusal != nil || err == nil || !errors.Is(err, githubobserver.ErrTransientMutationOutcomeUnknown) {
		t.Fatalf("deadline after merge dispatch = sha %q refusal=%+v err=%v", sha, refusal, err)
	}
	if contents, readErr := os.ReadFile(marker); readErr != nil || string(contents) != "dispatched" {
		t.Fatalf("merge mutation was not dispatched before deadline: contents=%q err=%v", contents, readErr)
	}
}

func TestOrchCovCommitIsOnBranchReadsTheComparisonStatus(t *testing.T) {
	for _, test := range []struct {
		name   string
		status string
		want   bool
	}{
		{name: "identical", status: "identical", want: true},
		{name: "ahead", status: "ahead", want: true},
		{name: "behind", status: "behind", want: false},
		{name: "diverged", status: "diverged", want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := testfixture.ScriptState(t, testfixture.OneEndpointScript)
			state.Answer(t, "body", `{"status":"`+test.status+`"}`)
			state.Answer(t, "exit", "0")
			onBase, err := commitIsOnBranch(context.Background(), "acme/app", "0123456789abcdef", "main")
			if err != nil {
				t.Fatal(err)
			}
			if onBase != test.want {
				t.Fatalf("status %s reported on-base=%t", test.status, onBase)
			}
		})
	}
}

func TestOrchCovCommitIsOnBranchFailsClosedOnAnUnusableComparison(t *testing.T) {
	state := testfixture.ScriptState(t, testfixture.OneEndpointScript)
	state.Answer(t, "body", "not json")
	state.Answer(t, "exit", "0")
	if _, err := commitIsOnBranch(context.Background(), "acme/app", "0123456789abcdef", "main"); err == nil ||
		!strings.Contains(err.Error(), "decode comparison of 0123456789ab with main") {
		t.Fatalf("undecodable comparison error = %v", err)
	}

	testfixture.InstallGH(t, testfixture.NotFound)
	if _, err := commitIsOnBranch(context.Background(), "acme/app", "0123456789abcdef", "main"); err == nil ||
		!strings.Contains(err.Error(), "compare 0123456789ab with main") {
		t.Fatalf("unreadable comparison error = %v", err)
	}
}

const orchCovDeleteBranchScript = `#!/bin/sh
S="$ORCHCOV_GH_STATE"
if [ "$1" = api ]; then
  if [ -s "$S/check-stdout" ]; then cat "$S/check-stdout"; fi
  if [ -s "$S/check-stderr" ]; then cat "$S/check-stderr" >&2; fi
  exit "$(cat "$S/check-exit")"
fi
echo "unexpected gh args: $*" >&2
exit 30
`

const orchCovDeleteBranchGitScript = `#!/bin/sh
S="$ORCHCOV_GH_STATE"
if [ "$*" = "remote get-url --push origin" ]; then
  printf '%s\n' "$*" > "$S/git-remote-args"
  cat "$S/git-remote"
  exit 0
fi
if [ "$1 $2" = "config --get-regexp" ]; then
  exit 1
fi
printf '%s\n' "$*" > "$S/git-args"
if [ -s "$S/git-stdout" ]; then cat "$S/git-stdout"; fi
if [ -s "$S/git-stderr" ]; then cat "$S/git-stderr" >&2; fi
exit "$(cat "$S/git-exit")"
`

func orchCovInstallDeleteGit(t *testing.T, state testfixture.State) {
	t.Helper()
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutableFile(filepath.Join(filepath.Dir(gh), "git"), []byte(orchCovDeleteBranchGitScript), 0o755); err != nil {
		t.Fatal(err)
	}
	state.Answer(t, "git-stdout", "")
	state.Answer(t, "git-stderr", "")
	state.Answer(t, "git-remote", "https://user:secret@example.test/acme/app.git")
}

func TestOrchCovDeleteRemoteBranchNeverTouchesAForkHead(t *testing.T) {
	t.Parallel()
	view := orchCovPullRequestView(t, `{"head":{"ref":"candidate"},"base":{"ref":"main"}}`)
	landed := orchCovPullRequestView(t, `{"base":{"ref":"main"}}`)
	if deleted, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA); err != nil || deleted {
		t.Fatalf("head with no repository deleted=%t err=%v", deleted, err)
	}
	view = orchCovPullRequestView(t, `{"head":{"ref":"candidate","repo":{"full_name":"fork/app"}},"base":{"ref":"main"}}`)
	if deleted, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA); err != nil || deleted {
		t.Fatalf("fork head deleted=%t err=%v", deleted, err)
	}
	view = orchCovPullRequestView(t, `{"head":{"ref":"main","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`)
	if deleted, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA); err != nil || deleted {
		t.Fatalf("target branch deleted=%t err=%v", deleted, err)
	}
}

func TestOrchCovDeleteRemoteBranchVerifiesTheEffect(t *testing.T) {
	view := orchCovPullRequestView(t, `{"head":{"ref":"candidate","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`)
	landed := orchCovPullRequestView(t, `{"base":{"ref":"main"}}`)
	t.Run("deleted and absent", func(t *testing.T) {
		state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
		orchCovInstallDeleteGit(t, state)
		state.Answer(t, "git-exit", "0")
		state.Answer(t, "check-exit", "1")
		state.Answer(t, "check-stdout", "")
		state.Answer(t, "check-stderr", "Not Found")
		deleted, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA)
		if err != nil || !deleted {
			t.Fatalf("deleted=%t err=%v", deleted, err)
		}
		args, err := os.ReadFile(filepath.Join(state.Dir, "git-args"))
		if err != nil {
			t.Fatal(err)
		}
		gotArgs := strings.TrimSpace(string(args))
		if !strings.HasPrefix(gotArgs, "push --force-with-lease=refs/heads/candidate:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa wb-landing-") ||
			!strings.HasSuffix(gotArgs, " :refs/heads/candidate") {
			t.Fatalf("git args = %q, want an isolated wb-landing-* remote", gotArgs)
		}
		remoteArgs, err := os.ReadFile(filepath.Join(state.Dir, "git-remote-args"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(remoteArgs)) != "remote get-url --push origin" {
			t.Fatalf("remote args = %q", strings.TrimSpace(string(remoteArgs)))
		}
	})
	t.Run("verification read failed", func(t *testing.T) {
		state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
		orchCovInstallDeleteGit(t, state)
		state.Answer(t, "git-exit", "0")
		state.Answer(t, "check-exit", "1")
		state.Answer(t, "check-stdout", "")
		state.Answer(t, "check-stderr", "gh: HTTP 502 Bad Gateway")
		if _, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA); err == nil ||
			!strings.Contains(err.Error(), "verify branch candidate is absent") {
			t.Fatalf("verification error = %v", err)
		}
	})
	t.Run("already gone", func(t *testing.T) {
		state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
		orchCovInstallDeleteGit(t, state)
		state.Answer(t, "git-exit", "1")
		state.Answer(t, "git-stderr", "stale info")
		state.Answer(t, "check-exit", "1")
		state.Answer(t, "check-stdout", "")
		state.Answer(t, "check-stderr", "Not Found")
		deleted, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA)
		if err != nil || !deleted {
			t.Fatalf("deleted=%t err=%v", deleted, err)
		}
	})
	t.Run("delete refused", func(t *testing.T) {
		state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
		orchCovInstallDeleteGit(t, state)
		state.Answer(t, "git-exit", "1")
		state.Answer(t, "git-stderr", "remote rejected")
		state.Answer(t, "check-exit", "0")
		state.Answer(t, "check-stdout", `{"object":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`)
		state.Answer(t, "check-stderr", "")
		if _, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA); err == nil ||
			!strings.Contains(err.Error(), "delete branch candidate at merged head") {
			t.Fatalf("refused deletion error = %v", err)
		}
	})
	t.Run("delete failure redacts push URL credentials", func(t *testing.T) {
		state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
		orchCovInstallDeleteGit(t, state)
		state.Answer(t, "git-exit", "1")
		state.Answer(t, "git-stderr", "fatal: unable to access https://user:secret@example.test/acme/app.git")
		state.Answer(t, "check-exit", "0")
		state.Answer(t, "check-stdout", `{"object":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`)
		state.Answer(t, "check-stderr", "")
		_, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA)
		if err == nil {
			t.Fatal("credential-bearing push failure succeeded")
		}
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "user:") {
			t.Fatalf("push credentials leaked: %v", err)
		}
		if !strings.Contains(err.Error(), "<redacted-origin-push-url>") {
			t.Fatalf("redaction marker missing: %v", err)
		}
	})
	t.Run("still present", func(t *testing.T) {
		state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
		orchCovInstallDeleteGit(t, state)
		state.Answer(t, "git-exit", "0")
		state.Answer(t, "check-exit", "0")
		state.Answer(t, "check-stdout", `{"object":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`)
		state.Answer(t, "check-stderr", "")
		if _, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA); err == nil ||
			!strings.Contains(err.Error(), "still exists on origin") {
			t.Fatalf("unverified deletion error = %v", err)
		}
	})
	t.Run("advanced after merge", func(t *testing.T) {
		state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
		orchCovInstallDeleteGit(t, state)
		state.Answer(t, "git-exit", "1")
		state.Answer(t, "git-stderr", "stale info")
		state.Answer(t, "check-exit", "0")
		state.Answer(t, "check-stdout", `{"object":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}`)
		state.Answer(t, "check-stderr", "")
		if _, err := deleteRemoteBranch(context.Background(), defaultRunner, ".", "acme/app", view, landed, view.Head.SHA); err == nil ||
			!strings.Contains(err.Error(), "stale info") {
			t.Fatalf("advanced branch error = %v", err)
		}
	})
}

func TestDeleteRemoteBranchIgnoresAPreexistingLandingRemote(t *testing.T) {
	root := t.TempDir()
	seed := filepath.Join(root, "seed")
	canonical := filepath.Join(root, "canonical")
	origin := filepath.Join(root, "origin.git")
	malicious := filepath.Join(root, "malicious.git")
	writeEngineFile(t, filepath.Join(seed, "README.md"), "initial\n")
	runEngineGit(t, seed, "init", "-b", "main")
	runEngineGit(t, seed, "config", "user.name", "WB Test")
	runEngineGit(t, seed, "config", "user.email", "wb@example.test")
	runEngineGit(t, seed, "add", "README.md")
	runEngineGit(t, seed, "commit", "-m", "initial")
	runEngineGit(t, root, "clone", "--bare", seed, origin)
	testenv.ConfigureGitAutoMaintenanceOff(t, origin)
	runEngineGit(t, root, "clone", "--bare", seed, malicious)
	testenv.ConfigureGitAutoMaintenanceOff(t, malicious)
	runEngineGit(t, root, "clone", origin, canonical)
	runEngineGit(t, canonical, "config", "user.name", "WB Test")
	runEngineGit(t, canonical, "config", "user.email", "wb@example.test")
	runEngineGit(t, canonical, "checkout", "-b", "candidate")
	writeEngineFile(t, filepath.Join(canonical, "candidate.txt"), "candidate\n")
	runEngineGit(t, canonical, "add", "candidate.txt")
	runEngineGit(t, canonical, "commit", "-m", "candidate")
	head := strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD"))
	runEngineGit(t, canonical, "push", "origin", "candidate")
	runEngineGit(t, canonical, "push", malicious, "candidate")
	runEngineGit(t, canonical, "remote", "add", "wb-landing", malicious)
	runEngineGit(t, canonical, "remote", "set-url", "--add", "--push", "wb-landing", malicious)

	state := testfixture.ScriptState(t, orchCovDeleteBranchScript)
	state.Answer(t, "check-exit", "1")
	state.Answer(t, "check-stdout", "")
	state.Answer(t, "check-stderr", "Not Found")
	view := orchCovPullRequestView(t, fmt.Sprintf(`{"head":{"ref":"candidate","sha":%q,"repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`, head))
	landed := orchCovPullRequestView(t, `{"base":{"ref":"main"}}`)
	deleted, err := deleteRemoteBranch(context.Background(), defaultRunner, canonical, "acme/app", view, landed, head)
	if err != nil || !deleted {
		t.Fatalf("deleted=%t err=%v", deleted, err)
	}
	if got := strings.TrimSpace(runEngineGit(t, canonical, "ls-remote", origin, "refs/heads/candidate")); got != "" {
		t.Fatalf("origin candidate still exists: %s", got)
	}
	if got := strings.TrimSpace(runEngineGit(t, canonical, "ls-remote", malicious, "refs/heads/candidate")); !strings.HasPrefix(got, head+"\t") {
		t.Fatalf("pre-existing wb-landing target was changed: %s", got)
	}
}

func TestOrchCovBranchAlreadyGoneRecognisesBothSpellings(t *testing.T) {
	t.Parallel()
	if !branchAlreadyGone([]byte("Reference does not exist"), nil) {
		t.Fatal("stdout spelling was not recognised")
	}
	if !branchAlreadyGone(nil, []byte("gh: Not Found (HTTP 404)")) {
		t.Fatal("stderr spelling was not recognised")
	}
	if branchAlreadyGone([]byte("HTTP 403 Forbidden"), nil) {
		t.Fatal("an authoritative failure was read as an absent branch")
	}
}

func TestOrchCovLandPreflightRefusalNamesEachBlockedState(t *testing.T) {
	t.Parallel()
	notMergeable := false
	for _, test := range []struct {
		name string
		view githubchecks.PullRequestView
		want string
	}{
		{name: "already merged", view: githubchecks.PullRequestView{Merged: true, MergeCommitSHA: "0123456789abcdef"}, want: LandRefusalNotOpen},
		{name: "closed", view: githubchecks.PullRequestView{State: "closed"}, want: LandRefusalNotOpen},
		{name: "draft", view: githubchecks.PullRequestView{State: "open", Draft: true}, want: LandRefusalDraft},
		{name: "locked", view: githubchecks.PullRequestView{State: "open", Locked: true}, want: LandRefusalLocked},
		{name: "not mergeable", view: githubchecks.PullRequestView{State: "open", Mergeable: &notMergeable, MergeableState: "dirty"}, want: LandRefusalNotMergeable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			refusal := landPreflightRefusal(test.view, "acme/app", "7")
			if refusal == nil || refusal.code != test.want {
				t.Fatalf("preflight refusal = %+v, want %s", refusal, test.want)
			}
			if refusal.command == "" || refusal.reason == "" {
				t.Fatalf("refusal must name a sanctioned command and a reason: %+v", refusal)
			}
			if !strings.Contains(refusal.command, "acme/app") && !strings.Contains(refusal.command, "wb clean") {
				t.Fatalf("sanctioned command does not address the repository: %q", refusal.command)
			}
		})
	}
	if refusal := landPreflightRefusal(githubchecks.PullRequestView{State: "open"}, "acme/app", "7"); refusal != nil {
		t.Fatalf("landable pull request refused: %+v", refusal)
	}
}

func TestOrchCovPullRequestLandResumeCommandCarriesEveryOption(t *testing.T) {
	t.Parallel()
	options := PullRequestLandOptions{
		Repository: "acme/app", PullRequest: "acme/app#7",
		MergeMethod: "squash", MergeMethodExplicit: true,
		Keep: true, AllowUnfenced: true, NoUpdateBranch: true,
		KeepCommits: []string{"aaa111", "bbb222"},
		Reason:      `has "quotes"`, Subject: "the subject",
		ApprovedBy: "reviewer@example.test",
	}
	got := pullRequestLandResumeCommand(options, "7", "")
	want := `wb pr land acme/app#7 --merge-method squash --keep --allow-unfenced --no-update-branch ` +
		`--keep-commits aaa111,bbb222 --reason 'has "quotes"' --subject 'the subject' ` +
		`--approved-by 'reviewer@example.test'`
	if got != want {
		t.Fatalf("resume command =\n%s\nwant\n%s", got, want)
	}
	bare := pullRequestLandResumeCommand(PullRequestLandOptions{Repository: "acme/app"}, "7", "")
	if bare != "wb pr land acme/app#7" {
		t.Fatalf("bare resume command = %q", bare)
	}
	// #584: the checks-pending resume additionally carries a --timeout floor,
	// printed first so the budget is the first thing a caller sees.
	withTimeout := pullRequestLandResumeCommand(PullRequestLandOptions{Repository: "acme/app"}, "7", "45m")
	if withTimeout != "wb pr land acme/app#7 --timeout 45m" {
		t.Fatalf("timeout-carrying resume command = %q", withTimeout)
	}
}

func TestOrchCovWithPullRequestLandResumeGuidanceAnnotatesOnlyTransientFailures(t *testing.T) {
	t.Parallel()
	if got := withPullRequestLandResumeGuidance(nil, PullRequestLandOptions{}, PullRequestLandResult{}); got != nil {
		t.Fatalf("nil error became %v", got)
	}
	plain := errors.New("an authoritative refusal")
	if got := withPullRequestLandResumeGuidance(plain, PullRequestLandOptions{}, PullRequestLandResult{}); !errors.Is(got, plain) {
		t.Fatalf("authoritative error was rewritten to %v", got)
	}
	exhausted := fmt.Errorf("%w: gh api failed after 3 attempts", githubobserver.ErrTransientRetriesExhausted)
	got := withPullRequestLandResumeGuidance(exhausted, PullRequestLandOptions{Repository: "acme/app", PullRequest: "acme/app#7", Keep: true}, PullRequestLandResult{})
	if !errors.Is(got, githubobserver.ErrTransientRetriesExhausted) ||
		!strings.Contains(got.Error(), "resumable: wb pr land acme/app#7 --keep") {
		t.Fatalf("exhausted transient error = %v", got)
	}
	unknownMutation := fmt.Errorf("%w: HTTP 502", githubobserver.ErrTransientMutationOutcomeUnknown)
	got = withPullRequestLandResumeGuidance(unknownMutation, PullRequestLandOptions{Repository: "acme/app", PullRequest: "7"}, PullRequestLandResult{})
	if !errors.Is(got, githubobserver.ErrTransientMutationOutcomeUnknown) ||
		!strings.Contains(got.Error(), "resumable: wb pr land acme/app#7") {
		t.Fatalf("unknown transient mutation error = %v", got)
	}
	// An unaddressable selector cannot name a resume command, so the error is
	// returned unchanged rather than decorated with a guess.
	if got := withPullRequestLandResumeGuidance(exhausted, PullRequestLandOptions{}, PullRequestLandResult{}); strings.Contains(got.Error(), "resumable") {
		t.Fatalf("unaddressable selector gained resume guidance: %v", got)
	}
}

// TestOrchCovWithPullRequestLandResumeGuidancePrePostTransientNeverEchoesReviewText
// proves round 4's second half of B4: a transient GitHub read failure that
// happens BEFORE the identity form's comment is ever posted — in
// ReadPullRequest, pullRequestChangedFiles, or lane acquisition — leaves
// result.ReviewCommentURL empty, so the earlier fix (swap in the posted
// URL) never triggers. The review's own literal text — which can contain a
// backtick or "$(...)" — must still never appear in the printed resume
// command; a placeholder takes its place instead.
func TestOrchCovWithPullRequestLandResumeGuidancePrePostTransientNeverEchoesReviewText(t *testing.T) {
	t.Parallel()
	exhausted := fmt.Errorf("%w: gh api failed after 3 attempts", githubobserver.ErrTransientRetriesExhausted)
	options := PullRequestLandOptions{
		Repository:    "acme/app",
		PullRequest:   "acme/app#7",
		ApprovedBy:    "opus@codex@run-42",
		ReviewComment: "looks good, do not run `rm -rf $HOME` or $(whoami) please",
	}
	// result.ReviewCommentURL is empty: the comment was never posted.
	got := withPullRequestLandResumeGuidance(exhausted, options, PullRequestLandResult{})
	if got == nil {
		t.Fatal("expected a wrapped error")
	}
	message := got.Error()
	for _, fragment := range []string{"looks good", "rm -rf", "whoami", "$HOME", "$(whoami)"} {
		if strings.Contains(message, fragment) {
			t.Fatalf("resume guidance echoed the review text (%q): %q", fragment, message)
		}
	}
	if strings.ContainsRune(message, '`') || strings.ContainsRune(message, '$') {
		t.Fatalf("resume guidance contains an unquoted backtick or $: %q", message)
	}
	if !strings.Contains(message, reviewCommentFilePlaceholder) {
		t.Fatalf("resume guidance = %q, want the review-comment-file placeholder", message)
	}
}

func TestOrchCovLandPullRequestRejectsUnusableOptions(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		options PullRequestLandOptions
		wantIn  string
	}{
		{name: "no selector", options: PullRequestLandOptions{Repository: "acme/app"}, wantIn: "pull request selector is required"},
		{name: "no repository", options: PullRequestLandOptions{PullRequest: "7"}, wantIn: "repository is required"},
		{name: "unsupported method", options: PullRequestLandOptions{Repository: "acme/app", PullRequest: "7", MergeMethod: "octopus"}, wantIn: "unsupported merge method"},
		{name: "subject without squash", options: PullRequestLandOptions{Repository: "acme/app", PullRequest: "7", Subject: "a subject"}, wantIn: "--subject requires --merge-method squash"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := LandPullRequest(context.Background(), test.options); err == nil || !strings.Contains(err.Error(), test.wantIn) {
				t.Fatalf("error = %v, want %q", err, test.wantIn)
			}
		})
	}
}

func TestOrchCovWaitForPullRequestLandChecksRejectsAnUnusableBudget(t *testing.T) {
	t.Parallel()
	noop := func(context.Context, githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
		return githubchecks.PullRequestWaitResult{}, nil
	}
	if _, err := waitForPullRequestLandChecksWith(context.Background(), githubchecks.PullRequestWaitOptions{}, noop); err == nil ||
		!strings.Contains(err.Error(), "timeout must be positive") {
		t.Fatalf("empty budget error = %v", err)
	}
	options := githubchecks.PullRequestWaitOptions{Slice: time.Second, CheckPollInterval: time.Second}
	if _, err := waitForPullRequestLandChecksWith(context.Background(), options, noop); err == nil ||
		!strings.Contains(err.Error(), "poll interval must be shorter") {
		t.Fatalf("poll interval error = %v", err)
	}
}

func TestOrchCovWaitForPullRequestLandChecksDrainsEverySlice(t *testing.T) {
	t.Parallel()
	options := githubchecks.PullRequestWaitOptions{Slice: 20 * time.Minute, CheckPollInterval: time.Millisecond}
	var observed []time.Duration
	waited, err := waitForPullRequestLandChecksWith(context.Background(), options,
		func(_ context.Context, current githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
			observed = append(observed, current.Slice)
			return githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPending, Reason: "still pending"}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{9 * time.Minute, 9 * time.Minute, 2 * time.Minute}
	if len(observed) != 3 || observed[0] != want[0] || observed[1] != want[1] || observed[2] != want[2] {
		t.Fatalf("observed slices = %v, want %v", observed, want)
	}
	if waited.Status != githubchecks.PullRequestWaitPending || waited.Reason != "still pending" {
		t.Fatalf("drained result = %+v", waited)
	}
}

func TestOrchCovWaitForPullRequestLandChecksStopsOnError(t *testing.T) {
	t.Parallel()
	failure := errors.New("the read failed")
	options := githubchecks.PullRequestWaitOptions{Slice: time.Minute, CheckPollInterval: time.Millisecond}
	if _, err := waitForPullRequestLandChecksWith(context.Background(), options,
		func(context.Context, githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
			return githubchecks.PullRequestWaitResult{}, failure
		}); !errors.Is(err, failure) {
		t.Fatalf("error = %v", err)
	}
}

func TestOrchCovApproximateTokensSwitchesToThousands(t *testing.T) {
	t.Parallel()
	if got := approximateTokens(999); got != "999" {
		t.Fatalf("sub-thousand estimate = %q", got)
	}
	if got := approximateTokens(12345); got != "12.3k" {
		t.Fatalf("thousand estimate = %q", got)
	}
}

func TestOrchCovWithSavingsNeverCountsARefusal(t *testing.T) {
	t.Parallel()
	refused := withSavings(PullRequestLandResult{Outcome: LandRefused, AbsorbedPolls: 40})
	if refused.SavedToolCalls != 0 || refused.SavedTokensEstimate != 0 {
		t.Fatalf("refusal savings = %+v", refused)
	}
	// A --keep landing that absorbed nothing still counts as one saved call
	// rather than a negative one.
	kept := withSavings(PullRequestLandResult{Outcome: LandSuccess, Kept: true})
	if kept.SavedToolCalls != 0 || kept.SavedTokensEstimate != 0 {
		t.Fatalf("kept savings = %+v", kept)
	}
	polled := withSavings(PullRequestLandResult{
		Outcome: LandSuccess, AbsorbedPolls: 4, ChangedFiles: []string{"go.mod", "go.sum"},
		Checks: &githubchecks.PullRequestWaitResult{Checks: []githubchecks.RemoteCheck{{Name: "CI", Link: "https://example.test/ci", Bucket: "pass"}}},
	})
	if polled.SavedToolCalls <= 0 || polled.SavedTokensEstimate <= 0 {
		t.Fatalf("absorbed polls produced no savings: %+v", polled)
	}
}

func TestOrchCovAggregatedCommitMessageCarriesCommitBodiesAndProvenance(t *testing.T) {
	t.Parallel()
	view := githubchecks.PullRequestView{Number: 7, Title: "feat: the change", Body: "Summary line.\n\n## Details\nhidden\n"}
	commits := []SourceCommit{
		{SHA: "0123456789abcdef0123456789abcdef01234567", Subject: "change one", Body: "why one changed\n\nCo-Authored-By: someone <x@example.test>\n"},
	}
	message := aggregatedCommitMessage(view, commits, "reviewer@example.test", "the first commit stands alone")
	for _, want := range []string{
		"Summary line.", "Source commits:", "0123456789ab change one", "  why one changed",
		"Commits kept separate because: the first commit stands alone",
		"Pull request: #7", "Review: reviewer@example.test",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("aggregate is missing %q:\n%s", want, message)
		}
	}
	if strings.Contains(message, "Co-Authored-By") || strings.Contains(message, "## Details") {
		t.Fatalf("aggregate leaked trailers or the review template:\n%s", message)
	}
	mechanical := aggregatedCommitMessage(githubchecks.PullRequestView{Number: 7}, nil, "", "")
	if !strings.Contains(mechanical, "mechanical dependency bump") {
		t.Fatalf("mechanical aggregate = %q", mechanical)
	}
}

func TestOrchCovRepositoryOfNamesTheBaseRepository(t *testing.T) {
	t.Parallel()
	view := orchCovPullRequestView(t, `{"head":{"ref":"candidate","repo":{"full_name":"fork/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}`)
	if got := repositoryOf(view); got != "acme/app" {
		t.Fatalf("repositoryOf = %q, want the base repository", got)
	}
	head := orchCovPullRequestView(t, `{"head":{"repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`)
	if got := repositoryOf(head); got != "acme/app" {
		t.Fatalf("repositoryOf = %q, want the head repository", got)
	}
	if got := repositoryOf(githubchecks.PullRequestView{}); got != "" {
		t.Fatalf("repositoryOf with no repository = %q", got)
	}
}

const orchCovPagesScript = `#!/bin/sh
S="$ORCHCOV_GH_STATE"
if [ "$1" = api ]; then cat "$S/body"; exit "$(cat "$S/exit")"; fi
echo "unexpected gh args: $*" >&2
exit 30
`

func TestOrchCovPullRequestChangedFilesDropsEmptyAndDuplicateNames(t *testing.T) {
	state := testfixture.ScriptState(t, orchCovPagesScript)
	state.Answer(t, "body", `[{"filename":"b.txt"},{"filename":""},{"filename":"b.txt"},{"filename":"a.txt"}]`)
	state.Answer(t, "exit", "0")
	files, err := pullRequestChangedFiles(context.Background(), "acme/app", "7")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Filename != "a.txt" || files[1].Filename != "b.txt" {
		t.Fatalf("changed files = %+v", files)
	}
}

func TestOrchCovPullRequestChangedFilesFailsClosed(t *testing.T) {
	state := testfixture.ScriptState(t, orchCovPagesScript)
	state.Answer(t, "body", "not json")
	state.Answer(t, "exit", "0")
	if _, err := pullRequestChangedFiles(context.Background(), "acme/app", "7"); err == nil ||
		!strings.Contains(err.Error(), "decode changed files for acme/app#7") {
		t.Fatalf("undecodable changed files error = %v", err)
	}
	testfixture.InstallGH(t, testfixture.NotFound)
	if _, err := pullRequestChangedFiles(context.Background(), "acme/app", "7"); err == nil ||
		!strings.Contains(err.Error(), "read changed files for acme/app#7") {
		t.Fatalf("unreadable changed files error = %v", err)
	}
}

func TestOrchCovPullRequestCommitsSplitsSubjectFromBody(t *testing.T) {
	state := testfixture.ScriptState(t, orchCovPagesScript)
	state.Answer(t, "body", `[{"sha":"aaa","commit":{"message":"the subject\n\nthe body\n"}},{"sha":"bbb","commit":{"message":"only a subject"}}]`)
	state.Answer(t, "exit", "0")
	commits, err := pullRequestCommits(context.Background(), "acme/app", "7")
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 || commits[0].Subject != "the subject" || commits[0].Body != "the body" ||
		commits[1].Subject != "only a subject" || commits[1].Body != "" {
		t.Fatalf("commits = %+v", commits)
	}
}

func TestOrchCovPullRequestCommitsFailsClosed(t *testing.T) {
	state := testfixture.ScriptState(t, orchCovPagesScript)
	state.Answer(t, "body", "not json")
	state.Answer(t, "exit", "0")
	if _, err := pullRequestCommits(context.Background(), "acme/app", "7"); err == nil ||
		!strings.Contains(err.Error(), "decode commits of acme/app#7") {
		t.Fatalf("undecodable commits error = %v", err)
	}
	testfixture.InstallGH(t, testfixture.NotFound)
	if _, err := pullRequestCommits(context.Background(), "acme/app", "7"); err == nil ||
		!strings.Contains(err.Error(), "read commits of acme/app#7") {
		t.Fatalf("unreadable commits error = %v", err)
	}
}

func TestOrchCovAppendLandEventRecordsARefusalWithItsReason(t *testing.T) {
	t.Parallel()
	recorder := &recordingEvents{}
	options := PullRequestLandOptions{
		Repository: "acme/app", PullRequest: "7", Stream: "stream-1", Events: recorder,
	}
	result := PullRequestLandResult{
		Outcome: LandRefused, RefusalCode: LandRefusalDraft,
		Reason: "pull request is a draft", HeadSHA: "0123456789abcdef",
		KeptCommits: []string{"aaa111"}, CleanedTasks: []string{"task-1"},
		MergeSHA: "fedcba9876543210", ApprovedBy: "reviewer",
	}
	appendLandEvent(options, result, time.Now(), nil)
	if len(recorder.events) != 1 {
		t.Fatalf("recorded events = %d", len(recorder.events))
	}
	event := recorder.events[0]
	if event.Outcome != string(LandRefused) || event.RefusalCode != LandRefusalDraft ||
		event.Evidence["pull_request"] != "acme/app#7" || event.Evidence["kept_commits"] != "aaa111" ||
		event.Evidence["cleaned_tasks"] != "task-1" || event.Evidence["merge_commit"] != "fedcba9876543210" ||
		event.Evidence["approved_by"] != "reviewer" {
		t.Fatalf("recorded event = %+v", event)
	}
	// An error that reached the caller replaces the detail and the outcome.
	appendLandEvent(options, PullRequestLandResult{}, time.Now(), errors.New("the read failed"))
	if len(recorder.events) != 2 || recorder.events[1].Outcome != string(LandFindings) ||
		recorder.events[1].Detail != "the read failed" {
		t.Fatalf("recorded error event = %+v", recorder.events)
	}
	// A nil appender discards.
	appendLandEvent(PullRequestLandOptions{}, result, time.Now(), nil)
}

func TestOrchCovRefuseLinkedWorktreeIgnoresAnUnlinkedCheckout(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	checkout := filepath.Join(t.TempDir(), "checkout")
	if err := os.MkdirAll(checkout, 0o755); err != nil {
		t.Fatal(err)
	}
	refusal := refuseLinkedWorktree(projectsRoot, worktrees.ListResult{
		Task: "unlinked-task", Repository: "acme/app", Branch: "wb/keep/candidate", WorktreeDir: checkout,
	})
	if refusal != nil {
		t.Fatalf("unlinked checkout refused: %+v", refusal)
	}
}

func TestOrchCovPreflightLandingCleanupRefusesAnUnreadableInventory(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	view := orchCovPullRequestView(t, `{"head":{"ref":"candidate","sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`)
	refusal := preflightLandingCleanup(context.Background(), PullRequestLandOptions{
		Repository: "acme/app", ProjectsRoot: file,
	}, view, "7", true)
	if refusal == nil || refusal.code != "cleanup-unverifiable" || !strings.Contains(refusal.reason, "inventory could not be read") {
		t.Fatalf("unreadable inventory refusal = %+v", refusal)
	}
}

func TestOrchCovChecksFailedSanctionedCommandBuildsAGHCommandFromAnActionsJobURL(t *testing.T) {
	t.Parallel()
	got := checksFailedSanctionedCommand([]githubchecks.CIFailureDetail{
		{Check: "CI", JobURL: "https://github.com/acme/app/actions/runs/123/job/456"},
	}, "acme/app", "7")
	want := "gh run view 123 --job 456 --repo acme/app --log-failed"
	if got != want {
		t.Fatalf("checksFailedSanctionedCommand = %q, want %q", got, want)
	}
}

func TestOrchCovChecksFailedSanctionedCommandNeverEmitsAProviderURL(t *testing.T) {
	t.Parallel()
	// A commit status's Link is the provider-controlled TargetURL, which is
	// not necessarily a GitHub Actions job URL (#584 round 3, minor 8). The
	// sanctioned command must never be a bare URL.
	got := checksFailedSanctionedCommand([]githubchecks.CIFailureDetail{
		{Check: "sonar", JobURL: "https://sonar.example.test/dashboard?id=acme_app"},
	}, "acme/app", "7")
	want := "gh pr view 7 --repo acme/app --web"
	if got != want {
		t.Fatalf("checksFailedSanctionedCommand = %q, want %q", got, want)
	}
	if strings.HasPrefix(got, "http") {
		t.Fatalf("checksFailedSanctionedCommand must never be a bare URL: %q", got)
	}
}

func TestOrchCovChecksFailedSanctionedCommandFallsBackWhenThereAreNoDetails(t *testing.T) {
	t.Parallel()
	got := checksFailedSanctionedCommand(nil, "acme/app", "7")
	want := "gh pr view 7 --repo acme/app --web"
	if got != want {
		t.Fatalf("checksFailedSanctionedCommand = %q, want %q", got, want)
	}
}

// mutationFixtureDeadline controls only the negative caller-deadline observation;
// the dispatched GH child and native command cancellation stay unchanged.
type mutationFixtureDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func (c *mutationFixtureDeadline) Done() <-chan struct{} { return c.done }
func (c *mutationFixtureDeadline) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (c *mutationFixtureDeadline) trigger() { c.once.Do(func() { close(c.done) }) }

// A hunk deep inside a manifest section cannot be placed from the patch alone,
// so the head file is read for package.json only, and a failed read leaves the
// content empty (the classifier then refuses the unplaceable hunk).
const orchCovManifestScript = `#!/bin/sh
S="$ORCHCOV_GH_STATE"
if [ "$1" != api ]; then echo "unexpected gh args: $*" >&2; exit 30; fi
case "$*" in
  *"Accept: application/vnd.github.raw"*)
    if [ "$(cat "$S/contents_exit")" != 0 ]; then exit 1; fi
    cat "$S/contents"; exit 0 ;;
esac
cat "$S/body"
`

func TestPullRequestChangedFilesCarryHeadContentOfPackageManifestsOnly(t *testing.T) {
	state := testfixture.ScriptState(t, orchCovManifestScript)
	state.Answer(t, "body", `[`+
		`{"filename":"package.json","contents_url":"https://api.github.com/repos/acme/app/contents/package.json?ref=abc"},`+
		`{"filename":"pnpm-lock.yaml","contents_url":"https://api.github.com/repos/acme/app/contents/pnpm-lock.yaml?ref=abc"},`+
		`{"filename":"pnpm-workspace.yaml","contents_url":"https://api.github.com/repos/acme/app/contents/pnpm-workspace.yaml?ref=abc"},`+
		`{"filename":"go.mod","contents_url":"https://api.github.com/repos/acme/app/contents/go.mod?ref=abc"},`+
		`{"filename":"web/package.json","contents_url":"https://example.test/not-github"}]`)
	state.Answer(t, "contents", "{\"dependencies\": {}}\n")
	state.Answer(t, "contents_exit", "0")
	files, err := pullRequestChangedFiles(context.Background(), "acme/app", "7")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, file := range files {
		got[file.Filename] = file.Content
	}
	if got["package.json"] != "{\"dependencies\": {}}\n" || got["pnpm-workspace.yaml"] != "{\"dependencies\": {}}\n" || got["go.mod"] != "{\"dependencies\": {}}\n" || got["pnpm-lock.yaml"] != "" || got["web/package.json"] != "" {
		t.Fatalf("head content by file = %q", got)
	}
}

func TestPullRequestChangedFilesLeaveContentEmptyWhenTheHeadFileCannotBeRead(t *testing.T) {
	state := testfixture.ScriptState(t, orchCovManifestScript)
	state.Answer(t, "body", `[{"filename":"package.json","contents_url":"https://api.github.com/repos/acme/app/contents/package.json?ref=abc"}]`)
	state.Answer(t, "contents", "ignored")
	state.Answer(t, "contents_exit", "1")
	files, err := pullRequestChangedFiles(context.Background(), "acme/app", "7")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Content != "" {
		t.Fatalf("unreadable head file produced content: %+v", files)
	}
}

const classifyHead = "dddddddddddddddddddddddddddddddddddddddd"

func classifyTestView(login, title string, commits int) githubchecks.PullRequestView {
	var view githubchecks.PullRequestView
	view.Title = title
	view.User.Login = login
	view.Commits = commits
	view.Head.SHA = classifyHead
	return view
}

var classifyWorkflowFiles = []mechanicalchange.ChangedFile{{
	Filename: ".github/workflows/ci.yml", Status: "modified",
	ContentsURL: "https://api.github.com/repos/acme/app/contents/.github/workflows/ci.yml?ref=" + classifyHead,
	Patch:       "@@ -1,2 +1,2 @@\n-      - uses: actions/checkout@v4\n+      - uses: actions/checkout@v5\n",
}}

func classifyCommit(sha, author, committer string, verified bool) string {
	login := func(name string) string {
		if name == "" {
			return "null"
		}
		return `{"login":"` + name + `"}`
	}
	return fmt.Sprintf(`{"sha":%q,"author":%s,"committer":%s,"commit":{"verification":{"verified":%t}}}`,
		sha, login(author), login(committer), verified)
}

func TestClassifyPullRequestChangeAcceptsBotWorkflowBumpOnlyWhenEveryCommitIsVerifiedAndByABot(t *testing.T) {
	good := classifyCommit("c1", "renovate[bot]", "web-flow", true)
	head := classifyCommit(classifyHead, "renovate[bot]", "renovate[bot]", true)
	many := make([]string, 250)
	for index := range many {
		many[index] = classifyCommit(fmt.Sprintf("c%d", index), "renovate[bot]", "web-flow", true)
	}
	many[249] = head
	for name, test := range map[string]struct {
		login   string
		body    string
		exit    string
		commits int
		want    bool
	}{
		"all bot commits, verified, ending at the head": {"renovate[bot]", "[" + good + "," + head + "]", "0", 2, true},
		"a Copilot repair commit": {"renovate[bot]",
			"[" + good + "," + classifyCommit(classifyHead, "Copilot", "web-flow", true) + "]", "0", 2, false},
		"a forged bot identity with no signature": {"renovate[bot]",
			"[" + good + "," + classifyCommit(classifyHead, "renovate[bot]", "web-flow", false) + "]", "0", 2, false},
		"a commit with no GitHub account":    {"renovate[bot]", "[" + classifyCommit(classifyHead, "", "web-flow", true) + "]", "0", 1, false},
		"a commit with no committer account": {"renovate[bot]", "[" + classifyCommit(classifyHead, "renovate[bot]", "", true) + "]", "0", 1, false},
		"the commits API fails":              {"renovate[bot]", `[]`, "1", 1, false},
		"the commits are not JSON":           {"renovate[bot]", `not json`, "0", 1, false},
		"an empty commit list":               {"renovate[bot]", `[]`, "0", 0, false},
		"fewer listed than the PR has":       {"renovate[bot]", "[" + head + "]", "0", 2, false},
		"the list ends before the head":      {"renovate[bot]", "[" + good + "]", "0", 1, false},
		"a list capped at 250":               {"renovate[bot]", "[" + strings.Join(many, ",") + "]", "0", 250, false},
		"a person's pull request":            {"alex", "[" + head + "]", "0", 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			state := testfixture.ScriptState(t, orchCovPagesScript)
			state.Answer(t, "body", test.body)
			state.Answer(t, "exit", test.exit)
			verdict := classifyPullRequestChange(context.Background(), "acme/app", "7",
				classifyTestView(test.login, "chore(deps): update actions/checkout to v5", test.commits), classifyWorkflowFiles)
			if verdict.Mechanical != test.want {
				t.Fatalf("mechanical = %t, want %t (%s)", verdict.Mechanical, test.want, verdict.Summary())
			}
		})
	}
}

func TestClassifyPullRequestChangeRefusesAnUnknownHeadAndFilesReadAtAnotherCommit(t *testing.T) {
	view := classifyTestView("alex", "bump", 1)
	view.Head.SHA = ""
	if verdict := classifyPullRequestChange(context.Background(), "acme/app", "7", view, classifyWorkflowFiles); verdict.Mechanical ||
		!strings.Contains(verdict.Summary(), "head commit is unknown") {
		t.Fatalf("unknown head verdict = %+v", verdict)
	}
	files := []mechanicalchange.ChangedFile{{
		Filename: "go.sum", Patch: "@@\n-a v1 h1:x\n+a v2 h1:y",
		ContentsURL: "https://api.github.com/repos/acme/app/contents/go.sum?ref=" + classifyHead,
	}}
	if verdict := classifyPullRequestChange(context.Background(), "acme/app", "7", classifyTestView("alex", "bump", 1), files); !verdict.Mechanical {
		t.Fatalf("files at the head were refused: %s", verdict.Summary())
	}
	files[0].ContentsURL = "https://api.github.com/repos/acme/app/contents/go.sum?ref=eeee"
	if verdict := classifyPullRequestChange(context.Background(), "acme/app", "7", classifyTestView("alex", "bump", 1), files); verdict.Mechanical {
		t.Fatal("files read at another commit than the head were accepted")
	}
}

// A refusal's rerun command repeats the original invocation: its own
// --timeout and --poll-interval when they differ from the defaults, and
// nothing extra when they do not (#925: no flag of the original is dropped).
func TestPullRequestLandRerunCommandRepeatsTheOriginalWaitFlags(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		options PullRequestLandOptions
		want    string
	}{
		{name: "defaults", options: PullRequestLandOptions{Repository: "acme/app", Slice: recommendedPRLandResumeTimeout, CheckPollInterval: githubchecks.DefaultCheckPollInterval},
			want: "wb pr land acme/app#7"},
		{name: "unset", options: PullRequestLandOptions{Repository: "acme/app"}, want: "wb pr land acme/app#7"},
		{name: "explicit wait flags", options: PullRequestLandOptions{Repository: "acme/app", Slice: 90 * time.Minute, CheckPollInterval: 5 * time.Second, NoUpdateBranch: true},
			want: "wb pr land acme/app#7 --timeout 90m --no-update-branch --poll-interval 5s"},
		{name: "a lane takeover", options: PullRequestLandOptions{Repository: "acme/app", Lane: LaneGuardRequest{TakeOver: true, TakeoverReason: "the owner's session ended"}},
			want: "wb pr land acme/app#7 --take-over-lane --lane-reason 'the owner'\\''s session ended'"},
		{name: "a projects root", options: PullRequestLandOptions{Repository: "acme/app", ProjectsRoot: "/work/projects"},
			want: "wb pr land acme/app#7 --projects-root '/work/projects'"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := pullRequestLandRerunCommand(row.options, "7"); got != row.want {
				t.Fatalf("rerun command = %q, want %q", got, row.want)
			}
		})
	}
}
