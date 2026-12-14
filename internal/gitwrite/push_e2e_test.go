//go:build e2e

package gitwrite

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/checkoutmarker"
	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/landinglane"
	"github.com/sneat-dev/wb/internal/locallink"
	"github.com/sneat-dev/wb/internal/runqueue"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

func TestE2EPreflightGoLocalReplaceAndGoModSum(t *testing.T) {
	t.Parallel()
	policy := wbconfig.GitPreflightConfig{GoModSumCheck: true, DisallowLocalReplace: true}

	t.Run("non-go repo passes trivially", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		svc := NewService(Dependencies{})
		rep := svc.RunPreflight(context.Background(), dir, policy)
		if !rep.Passed || len(rep.Checks) != 0 {
			t.Fatalf("expected empty passing preflight for non-Go repo: %+v", rep)
		}
	})

	t.Run("detects local replace directive", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		goMod := "module example.com/app\n\ngo 1.24\n\nreplace example.com/lib => ../lib\n"
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
			t.Fatal(err)
		}
		svc := NewService(Dependencies{
			RunCommand: func(context.Context, string, []string, io.Reader, string, ...string) (CommandResult, error) {
				return CommandResult{}, nil
			},
		})
		rep := svc.RunPreflight(context.Background(), dir, policy)
		if rep.Passed || len(rep.FailedChecks) != 1 || rep.FailedChecks[0] != "go-local-replace" {
			t.Fatalf("expected go-local-replace failure, got %+v", rep)
		}
	})

	t.Run("allows versioned module replace and detects dirty go.sum while restoring it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		goMod := "module example.com/app\n\ngo 1.24\n\nreplace example.com/old => example.com/new v1.2.3\n"
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
			t.Fatal(err)
		}
		goSumPath := filepath.Join(dir, "go.sum")
		origSum := "example.com/a v1.0.0 h1:orig=\n"
		if err := os.WriteFile(goSumPath, []byte(origSum), 0o644); err != nil {
			t.Fatal(err)
		}
		svc := NewService(Dependencies{
			RunCommand: func(_ context.Context, d string, _ []string, _ io.Reader, name string, args ...string) (CommandResult, error) {
				// Simulate `go mod download all` mutating go.sum.
				_ = os.WriteFile(filepath.Join(d, "go.sum"), []byte(origSum+"example.com/b v1.0.0 h1:new=\n"), 0o644)
				return CommandResult{}, nil
			},
		})
		rep := svc.RunPreflight(context.Background(), dir, policy)
		if rep.Passed || len(rep.FailedChecks) != 1 || rep.FailedChecks[0] != "go-mod-sum" {
			t.Fatalf("expected go-mod-sum failure, got %+v", rep)
		}
		restored, err := os.ReadFile(goSumPath)
		if err != nil || string(restored) != origSum {
			t.Fatalf("expected go.sum to be restored to original content, got %q err=%v", string(restored), err)
		}
	})

	t.Run("detects newly created go.sum and removes it, and surfaces go mod download failure", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/app\n\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		svcCreate := NewService(Dependencies{
			RunCommand: func(_ context.Context, d string, _ []string, _ io.Reader, _ string, _ ...string) (CommandResult, error) {
				_ = os.WriteFile(filepath.Join(d, "go.sum"), []byte("created\n"), 0o644)
				return CommandResult{}, nil
			},
		})
		rep := svcCreate.RunPreflight(context.Background(), dir, wbconfig.GitPreflightConfig{GoModSumCheck: true})
		if rep.Passed {
			t.Fatalf("expected dirty go.sum failure when created")
		}
		if _, err := os.Stat(filepath.Join(dir, "go.sum")); !os.IsNotExist(err) {
			t.Fatalf("expected created go.sum to be removed after failure")
		}

		svcFail := NewService(Dependencies{
			RunCommand: func(context.Context, string, []string, io.Reader, string, ...string) (CommandResult, error) {
				return CommandResult{Stderr: "network error"}, errors.New("exit 1")
			},
		})
		repFail := svcFail.RunPreflight(context.Background(), dir, wbconfig.GitPreflightConfig{GoModSumCheck: true})
		if repFail.Passed || !strings.Contains(repFail.Checks[0].Message, "network error") {
			t.Fatalf("expected go mod download failure message, got %+v", repFail)
		}

		// go.sum being a directory fails read check cleanly.
		if err := os.Mkdir(filepath.Join(dir, "go.sum"), 0o755); err != nil {
			t.Fatal(err)
		}
		repDir := svcFail.RunPreflight(context.Background(), dir, wbconfig.GitPreflightConfig{GoModSumCheck: true})
		if repDir.Passed || !strings.Contains(repDir.Checks[0].Message, "read go.sum") {
			t.Fatalf("expected read go.sum failure, got %+v", repDir)
		}
	})

	t.Run("invalid go.mod syntax fails go-local-replace cleanly", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module ((\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		svc := NewService(Dependencies{})
		rep := svc.RunPreflight(context.Background(), dir, wbconfig.GitPreflightConfig{DisallowLocalReplace: true})
		if rep.Passed || rep.FailedChecks[0] != "go-local-replace" {
			t.Fatalf("expected parse failure, got %+v", rep)
		}
	})
}

func TestE2EPushSafetyGuardsLaneOwnershipAndReceiptSync(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()

	// Protected branch refused.
	mainDir, _ := initTestRepoWithOrigin(t, "main")
	svc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
	})
	res, err := svc.Push(context.Background(), PushRequest{WorkDir: mainDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalProtectedBranch {
		t.Fatalf("expected protected_branch refusal, res=%+v err=%v", res, err)
	}

	// Detached HEAD refused.
	runGitTest(t, mainDir, "checkout", "--detach", "HEAD")
	res, err = svc.Push(context.Background(), PushRequest{WorkDir: mainDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalDetachedHead {
		t.Fatalf("expected detached_head refusal, res=%+v err=%v", res, err)
	}

	// Live local link refused with Usage=true.
	featDir, _ := initTestRepoWithOrigin(t, "feat-push")
	linkSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		CheckLiveLinks: func(string, string) ([]locallink.LiveLink, error) {
			return []locallink.LiveLink{{Source: "go.work", Detail: "acme/lib", Sanctioned: "wb deps propagate local acme/lib --to acme/app --undo"}}, nil
		},
	})
	res, err = linkSvc.Push(context.Background(), PushRequest{WorkDir: featDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || !res.Refusal.Usage || res.Refusal.Code != RefusalLiveLocalLink {
		t.Fatalf("expected live_local_link usage refusal, res=%+v err=%v", res, err)
	}

	// Foreign live lane owner refused.
	laneConflictSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ReadLandingLane: func(string, string, string) (landinglane.Record, bool, error) {
			return landinglane.Record{
				Owner: landinglane.Owner{WBSessionID: "wbs-other", PID: os.Getpid()},
			}, true, nil
		},
	})
	res, err = laneConflictSvc.Push(context.Background(), PushRequest{WorkDir: featDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalLaneConflict {
		t.Fatalf("expected lane_conflict refusal, res=%+v err=%v", res, err)
	}

	// Branch claimed by active merge lane refused.
	claimedSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ActiveMergeLaneClaim: func(string, string, string) (*MergeLaneClaimView, error) {
			return &MergeLaneClaimView{Lane: "acme/app:main", Target: "main", Status: "prepared", ReceiptPath: "/tmp/rcpt.json"}, nil
		},
	})
	res, err = claimedSvc.Push(context.Background(), PushRequest{WorkDir: featDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalBranchClaimedByLane {
		t.Fatalf("expected branch_claimed_by_merge_lane refusal, res=%+v err=%v", res, err)
	}
}

func TestE2EPushIntegrationBranchReceiptSyncAndCIWait(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	intBranch := "wb/integration/main/batch-1"
	repoDir, _ := initTestRepoWithOrigin(t, intBranch)

	// Push initial candidate commit to origin.
	if err := os.WriteFile(filepath.Join(repoDir, "f.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "f.txt")
	runGitTest(t, repoDir, "commit", "-m", "candidate v1")
	runGitTest(t, repoDir, "push", "-u", "origin", intBranch)
	publishedV1 := runGitTest(t, repoDir, "rev-parse", "HEAD")

	// Add follow-up fix commit locally.
	if err := os.WriteFile(filepath.Join(repoDir, "f.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repoDir, "add", "f.txt")
	runGitTest(t, repoDir, "commit", "-m", "fix: v2")
	headV2 := runGitTest(t, repoDir, "rev-parse", "HEAD")

	// 1. Force-with-lease on integration branch without --reason is refused.
	svcNoReason := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
	})
	res, err := svcNoReason.Push(context.Background(), PushRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, ForceWithLease: true})
	if err == nil || res.Refusal == nil || !res.Refusal.Usage || res.Refusal.Code != RefusalForceReasonRequired {
		t.Fatalf("expected force_push_reason_required refusal, res=%+v err=%v", res, err)
	}

	// 2. Out-of-sync merge receipt refused cleanly.
	outOfSyncSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		FindIntegrationReceipt: func(string, string, string) (*IntegrationReceiptView, error) {
			return &IntegrationReceiptView{
				ReceiptID:             "rcpt-1",
				ReceiptPath:           "/tmp/rcpt-1.json",
				Target:                "main",
				Branch:                intBranch,
				PublishedCandidateSHA: strings.Repeat("a", 40),
			}, nil
		},
	})
	res, err = outOfSyncSvc.Push(context.Background(), PushRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalReceiptOutOfSync {
		t.Fatalf("expected receipt_out_of_sync refusal, res=%+v err=%v", res, err)
	}

	// 3. Matching integration receipt syncs PublishedCandidateSHA and chains --wait with PR corroboration.
	syncedPrev, syncedNew := "", ""
	var waitedOpts githubchecks.PullRequestWaitOptions
	syncSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
		FindIntegrationReceipt: func(string, string, string) (*IntegrationReceiptView, error) {
			return &IntegrationReceiptView{
				ReceiptID:             "rcpt-1",
				ReceiptPath:           "/tmp/rcpt-1.json",
				Target:                "main",
				Branch:                intBranch,
				PublishedCandidateSHA: publishedV1,
				PullRequest:           "https://github.com/acme/app/pull/55",
			}, nil
		},
		SyncIntegrationReceipt: func(receiptPath, prev, next string, _ time.Time) error {
			syncedPrev, syncedNew = prev, next
			return nil
		},
		LookupOpenPullRequest: func(context.Context, string, string, string) (*OpenPullRequestView, error) {
			return &OpenPullRequestView{Number: 55, URL: "https://github.com/acme/app/pull/55", BaseBranch: "main"}, nil
		},
		WaitChecks: func(_ context.Context, opts githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
			waitedOpts = opts
			return githubchecks.PullRequestWaitResult{
				Status:     githubchecks.PullRequestWaitPassed,
				Repository: opts.Repository,
				Target:     opts.Target,
				Head:       opts.Head,
				Reason:     "all required checks passed",
			}, nil
		},
	})

	res, err = syncSvc.Push(context.Background(), PushRequest{WorkDir: repoDir, ProjectsRoot: projectsRoot, Wait: true})
	if err != nil {
		t.Fatalf("Push with receipt sync and --wait failed: %v", err)
	}
	if !res.MergeReceiptUpdated || syncedPrev != publishedV1 || syncedNew != headV2 {
		t.Fatalf("expected receipt sync %s -> %s, got updated=%v (%s -> %s)", publishedV1, headV2, res.MergeReceiptUpdated, syncedPrev, syncedNew)
	}
	if waitedOpts.Head != headV2 || waitedOpts.PullRequest != "https://github.com/acme/app/pull/55" || waitedOpts.Target != "main" || waitedOpts.Slice != defaultCIWaitSliceWindow || waitedOpts.CheckPollInterval != githubchecks.DefaultCheckPollInterval {
		t.Fatalf("unexpected WaitChecks options: %+v", waitedOpts)
	}
	if res.CIWait == nil || res.CIWait.Status != "passed" || res.PRNumber != 55 {
		t.Fatalf("unexpected CIWait summary: %+v", res)
	}

	// 4. First push of a brand-new branch auto-sets upstream and handles pending CI wait with ResumeArgs.
	newBranchDir, _ := initTestRepoWithOrigin(t, "feat-new")
	if err := os.WriteFile(filepath.Join(newBranchDir, "x.txt"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, newBranchDir, "add", "x.txt")
	runGitTest(t, newBranchDir, "commit", "-m", "feat: new")
	var directWaitOpts githubchecks.PullRequestWaitOptions
	pendingSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
		LookupOpenPullRequest: func(context.Context, string, string, string) (*OpenPullRequestView, error) {
			return nil, errors.New("no pr")
		},
		WaitChecks: func(_ context.Context, opts githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
			directWaitOpts = opts
			return githubchecks.PullRequestWaitResult{
				Status: githubchecks.PullRequestWaitPending,
				Reason: "checks still running",
			}, nil
		},
	})
	pendingRes, err := pendingSvc.Push(context.Background(), PushRequest{WorkDir: newBranchDir, ProjectsRoot: projectsRoot, SkipPreflight: true, Wait: true})
	if err == nil || pendingRes.Refusal == nil || pendingRes.Refusal.Code != RefusalCIWaitIncomplete {
		t.Fatalf("expected ci_wait_incomplete refusal, res=%+v err=%v", pendingRes, err)
	}
	if directWaitOpts.Target != "feat-new" || directWaitOpts.Slice != defaultCIWaitSliceWindow || directWaitOpts.CheckPollInterval != githubchecks.DefaultCheckPollInterval {
		t.Fatalf("expected direct-push wait target feat-new and positive slice/interval, got %+v", directWaitOpts)
	}
	if !pendingRes.SetUpstream || !pendingRes.PreflightSkipped || pendingRes.CIWait == nil || len(pendingRes.CIWait.ResumeArgs) == 0 {
		t.Fatalf("expected SetUpstream, PreflightSkipped, and ResumeArgs: %+v", pendingRes)
	}
}

func TestE2EPushPreflightHookFailureForceLeaseAndErrors(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()

	// 1. Preflight failure stops push before hooks or git push.
	goDir, _ := initTestRepoWithOrigin(t, "feat-go")
	if err := os.WriteFile(filepath.Join(goDir, "go.mod"), []byte("module example.com/app\n\ngo 1.24\n\nreplace example.com/lib => ../lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
	})
	res, err := svc.Push(context.Background(), PushRequest{WorkDir: goDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalPreflightFailed {
		t.Fatalf("expected preflight_failed refusal, res=%+v err=%v", res, err)
	}

	// 2. Failing pre-push hook stops push and records hook catch.
	hookDir, _ := initTestRepoWithOrigin(t, "feat-hook")
	if err := testenv.WriteExecutableFile(filepath.Join(hookDir, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\necho pre-push failed >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Push(context.Background(), PushRequest{WorkDir: hookDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalHookFailed || !res.HookRan || res.HookPassed {
		t.Fatalf("expected hook_failed refusal, res=%+v err=%v", res, err)
	}

	// 3. Non-fast-forward integration candidate refused without --force-with-lease, succeeds with --force-with-lease --reason.
	intBranch := "wb/integration/main/batch-nff"
	nffDir, _ := initTestRepoWithOrigin(t, intBranch)
	if err := os.WriteFile(filepath.Join(nffDir, "n.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, nffDir, "add", "n.txt")
	runGitTest(t, nffDir, "commit", "-m", "v1")
	runGitTest(t, nffDir, "push", "-u", "origin", intBranch)
	publishedV1 := runGitTest(t, nffDir, "rev-parse", "HEAD")

	// Amend commit so HEAD is no longer a descendant of publishedV1.
	if err := os.WriteFile(filepath.Join(nffDir, "n.txt"), []byte("v1-amended\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, nffDir, "add", "n.txt")
	runGitTest(t, nffDir, "commit", "--amend", "-m", "v1 amended")

	receiptMatch := &IntegrationReceiptView{
		ReceiptID:             "rcpt-nff",
		ReceiptPath:           "/tmp/rcpt-nff.json",
		Target:                "main",
		Branch:                intBranch,
		PublishedCandidateSHA: publishedV1,
		PullRequest:           "https://github.com/acme/app/pull/88",
	}
	nffSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor:       func(string) (float64, string) { return 0, "ci" },
		FindIntegrationReceipt: func(string, string, string) (*IntegrationReceiptView, error) { return receiptMatch, nil },
		SyncIntegrationReceipt: func(string, string, string, time.Time) error { return nil },
		LookupOpenPullRequest: func(context.Context, string, string, string) (*OpenPullRequestView, error) {
			return nil, errors.New("gh unavailable")
		},
		WaitChecks: func(context.Context, githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
			return githubchecks.PullRequestWaitResult{}, errors.New("github api 500")
		},
	})
	res, err = nffSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot})
	if err == nil || res.Refusal == nil || res.Refusal.Code != RefusalNonFastForward {
		t.Fatalf("expected non_fast_forward_candidate refusal, res=%+v err=%v", res, err)
	}

	// With --force-with-lease --reason, push succeeds; --wait falls back to receipt PR URL and surfaces WaitChecks error.
	res, err = nffSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot, ForceWithLease: true, Reason: "amended commit", Wait: true})
	if err == nil || !strings.Contains(err.Error(), "ci wait failed") || res.PRURL != "https://github.com/acme/app/pull/88" {
		t.Fatalf("expected ci wait error with fallback PR URL, res=%+v err=%v", res, err)
	}

	// 4. SyncIntegrationReceipt error and git push failure error.
	syncFailSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
		FindIntegrationReceipt: func(string, string, string) (*IntegrationReceiptView, error) {
			return &IntegrationReceiptView{ReceiptPath: "/x.json", Target: "main", Branch: intBranch}, nil
		},
		SyncIntegrationReceipt: func(string, string, string, time.Time) error { return errors.New("cas mismatch") },
	})
	if _, err := syncFailSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil || !strings.Contains(err.Error(), "failed to update merge receipt") {
		t.Fatalf("expected sync failure error, got %v", err)
	}

	pushFailSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) > 0 && args[0] == "push" {
				return CommandResult{Stderr: "remote rejected"}, errors.New("exit 1")
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	if _, err := pushFailSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil || !strings.Contains(err.Error(), "remote rejected") {
		t.Fatalf("expected git push failure error, got %v", err)
	}

	// 5. Helper unit tests: lookupOpenPullRequestWithRunner, isForeignLiveLaneOwner, buildCIWaitResumeArgs, ReadTelemetryForProjectsRoot.
	pr, err := lookupOpenPullRequestWithRunner(context.Background(), func(context.Context, string, []string, io.Reader, string, ...string) (CommandResult, error) {
		return CommandResult{Stdout: `[{"number":7,"url":"https://github.com/acme/app/pull/7","baseRefName":"main"}]`}, nil
	}, nffDir, "acme/app", "feat")
	if err != nil || pr == nil || pr.Number != 7 || pr.BaseBranch != "main" {
		t.Fatalf("unexpected parsed PR: %+v err=%v", pr, err)
	}
	if prEmpty, err := lookupOpenPullRequestWithRunner(context.Background(), func(context.Context, string, []string, io.Reader, string, ...string) (CommandResult, error) {
		return CommandResult{Stdout: `[]`}, nil
	}, nffDir, "acme/app", "feat"); err != nil || prEmpty != nil {
		t.Fatalf("expected nil PR for empty list: %+v err=%v", prEmpty, err)
	}
	if _, err := lookupOpenPullRequestWithRunner(context.Background(), func(context.Context, string, []string, io.Reader, string, ...string) (CommandResult, error) {
		return CommandResult{}, errors.New("gh failed")
	}, nffDir, "acme/app", "feat"); err == nil {
		t.Fatal("expected error from gh runner failure")
	}

	if isForeignLiveLaneOwner(landinglane.Record{}, "s1") {
		t.Fatal("empty owner must not be foreign")
	}
	if isForeignLiveLaneOwner(landinglane.Record{Owner: landinglane.Owner{WBSessionID: "s1", PID: os.Getpid()}}, "s1") {
		t.Fatal("same session must not be foreign")
	}
	if isForeignLiveLaneOwner(landinglane.Record{Owner: landinglane.Owner{WBSessionID: "s2", PID: 0}}, "s1") {
		t.Fatal("non-positive PID must not be foreign")
	}
	args := buildCIWaitResumeArgs("acme/app", "main", "deadbeef", "https://github.com/acme/app/pull/7")
	if !strings.Contains(strings.Join(args, " "), "--pr https://github.com/acme/app/pull/7") {
		t.Fatalf("expected --pr in resume args: %v", args)
	}
	if events, err := ReadTelemetryForProjectsRoot(projectsRoot); err != nil || len(events) == 0 {
		t.Fatalf("expected telemetry events via ReadTelemetryForProjectsRoot, len=%d err=%v", len(events), err)
	}

	// 6. Push error paths: non-git dir, bad policy, rev-parse HEAD error, FindIntegrationReceipt error, ActiveMergeLaneClaim error, ls-remote error, AdmitCPU error.
	if _, err := svc.Push(context.Background(), PushRequest{WorkDir: t.TempDir(), ProjectsRoot: projectsRoot}); err == nil {
		t.Fatal("expected non-git push error")
	}
	badPolSvc := NewService(Dependencies{
		ResolvePolicy: func(string, string, string) (wbconfig.ResolvedGitPolicy, error) {
			return wbconfig.ResolvedGitPolicy{}, errors.New("pol err")
		},
	})
	if _, err := badPolSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil {
		t.Fatal("expected policy push error")
	}
	headErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) >= 2 && args[0] == "rev-parse" && args[1] == "HEAD" {
				return CommandResult{}, errors.New("no head")
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	if _, err := headErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil {
		t.Fatal("expected rev-parse HEAD error")
	}
	findErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		FindIntegrationReceipt: func(string, string, string) (*IntegrationReceiptView, error) { return nil, errors.New("find err") },
	})
	if _, err := findErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil {
		t.Fatal("expected FindIntegrationReceipt error")
	}
	claimErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ActiveMergeLaneClaim: func(string, string, string) (*MergeLaneClaimView, error) { return nil, errors.New("claim err") },
	})
	if _, err := claimErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil {
		t.Fatal("expected ActiveMergeLaneClaim error")
	}
	lsRemoteErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) > 0 && args[0] == "ls-remote" {
				return CommandResult{}, errors.New("ls-remote err")
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	if _, err := lsRemoteErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil {
		t.Fatal("expected ls-remote error")
	}
	admitErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
		AdmitCPU: func(context.Context, string, int, runqueue.Participant) (runqueue.Admission, error) {
			return runqueue.Admission{}, errors.New("queue timeout")
		},
	})
	if _, err := admitErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot, SkipPreflight: true}); err == nil {
		t.Fatal("expected AdmitCPU push error")
	}
	if _, err := admitErrSvc.Commit(context.Background(), CommitRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot, Message: "x"}); err == nil {
		t.Fatal("expected AdmitCPU commit error")
	}

	// Default LookupOpenPullRequest delegates through deps.RunCommand.
	defaultPRSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ResolveLoadFloor: func(string) (float64, string) { return 0, "ci" },
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if name == "gh" {
				return CommandResult{Stdout: `[{"number":12,"url":"https://github.com/acme/app/pull/12","baseRefName":"main"}]`}, nil
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
		WaitChecks: func(context.Context, githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
			return githubchecks.PullRequestWaitResult{Status: githubchecks.PullRequestWaitPassed}, nil
		},
	})
	prRes, err := defaultPRSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot, SkipPreflight: true, Wait: true})
	if err != nil || prRes.PRNumber != 12 {
		t.Fatalf("expected default LookupOpenPullRequest PR #12, res=%+v err=%v", prRes, err)
	}

	// Fail-closed error checks: CheckLiveLinks error, wbhome.Root error, ReadLandingLane error.
	liveLinkErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		CheckLiveLinks: func(string, string) ([]locallink.LiveLink, error) { return nil, errors.New("stream corrupt") },
	})
	if _, err := liveLinkErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil || !strings.Contains(err.Error(), "check live local links") {
		t.Fatalf("expected fail-closed CheckLiveLinks error, got %v", err)
	}

	loopDir := t.TempDir()
	loopA, loopB := filepath.Join(loopDir, "a"), filepath.Join(loopDir, "b")
	if err := os.Symlink(loopB, loopA); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loopA, loopB); err != nil {
		t.Fatal(err)
	}
	laneHomeErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		CheckLiveLinks: func(string, string) ([]locallink.LiveLink, error) { return nil, nil },
	})
	if _, err := laneHomeErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: loopA}); err == nil || !strings.Contains(err.Error(), "resolve WB home") {
		t.Fatalf("expected fail-closed wbhome.Root error, got %v", err)
	}

	laneReadErrSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		ReadLandingLane: func(string, string, string) (landinglane.Record, bool, error) {
			return landinglane.Record{}, false, errors.New("corrupt lane")
		},
	})
	if _, err := laneReadErrSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot}); err == nil || !strings.Contains(err.Error(), "read landing lane") {
		t.Fatalf("expected fail-closed ReadLandingLane error, got %v", err)
	}

	// Deleted remote branch on integration receipt fails with RefusalReceiptOutOfSync.
	deletedRemoteSvc := NewService(Dependencies{
		DescribeCheckout: func(string, checkoutmarker.DescribeOptions) (checkoutmarker.Inspection, error) {
			return checkoutmarker.Inspection{Descriptor: checkoutmarker.Descriptor{Kind: checkoutmarker.KindWorktree, Repository: "acme/app", BaseBranch: "main"}}, nil
		},
		FindIntegrationReceipt: func(string, string, string) (*IntegrationReceiptView, error) {
			return &IntegrationReceiptView{ReceiptID: "rcpt-del", ReceiptPath: "/tmp/rcpt-del.json", Target: "main", Branch: intBranch, PublishedCandidateSHA: publishedV1}, nil
		},
		RunCommand: func(ctx context.Context, dir string, env []string, stdin io.Reader, name string, args ...string) (CommandResult, error) {
			if len(args) > 0 && args[0] == "ls-remote" {
				return CommandResult{Stdout: ""}, nil
			}
			return defaultCommandRunner(ctx, dir, env, stdin, name, args...)
		},
	})
	delRes, err := deletedRemoteSvc.Push(context.Background(), PushRequest{WorkDir: nffDir, ProjectsRoot: projectsRoot})
	if err == nil || delRes.Refusal == nil || delRes.Refusal.Code != RefusalReceiptOutOfSync || !strings.Contains(delRes.Refusal.Reason, "<absent>") {
		t.Fatalf("expected receipt_out_of_sync on deleted remote ref, res=%+v err=%v", delRes, err)
	}
}
