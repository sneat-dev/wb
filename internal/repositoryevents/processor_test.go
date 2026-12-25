package repositoryevents

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/api/githubapp/repositoryevent"
	"github.com/sneat-dev/wb/internal/discover"
	"github.com/sneat-dev/wb/internal/fleetsync"
	"github.com/sneat-dev/wb/internal/lifecyclehooks"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// TestMain disables git's detached gc/maintenance dispatch for every git this
// test binary starts, including this package's own fixture clones and
// pushes, so no background writer can race t.TempDir()'s cleanup (task-21).
// Bare remotes pushed to over a local transport are also configured
// directly with testenv.ConfigureGitAutoMaintenanceOff, because git strips
// GIT_CONFIG_* before spawning the server-side receive-pack.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		if helper, known := worktrees.SecureGitHelperForArgument(os.Args[1]); known {
			os.Exit(helper(os.Args[2:]))
		}
	}
	testenv.IsolateProcess()
	testenv.GitAutoMaintenanceOffProcess()
	os.Exit(m.Run())
}

func TestSyncProcessorFastForwardsCanonicalAndPreservesDirtyState(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	remote := filepath.Join(t.TempDir(), "remote.git")
	runGit(t, "", "init", "--bare", remote)
	testenv.ConfigureGitAutoMaintenanceOff(t, remote)
	seed := filepath.Join(t.TempDir(), "seed")
	runGit(t, "", "clone", remote, seed)
	runGit(t, seed, "config", "user.email", "test@example.com")
	runGit(t, seed, "config", "user.name", "Test")
	runGit(t, seed, "switch", "-c", "main")
	writeCommit(t, seed, "one")
	runGit(t, seed, "push", "-u", "origin", "main")
	runGit(t, remote, "symbolic-ref", "HEAD", "refs/heads/main")
	canonical := filepath.Join(projects, "acme", "app")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, "", "clone", remote, canonical)
	first := strings.TrimSpace(runGit(t, canonical, "rev-parse", "HEAD"))
	writeCommit(t, seed, "two")
	runGit(t, seed, "push", "origin", "main")

	event := repositoryevent.Event{Version: repositoryevent.ContractVersion, ID: "event-sync", Repository: "github.com/acme/app", Ref: "refs/heads/main", Reason: repositoryevent.ReasonDefaultBranchUpdated}
	processor := localSyncProcessor(projects)
	result, err := processor.Process(context.Background(), event, ProcessState{})
	if err != nil || result.Detail != "pulled" {
		t.Fatalf("sync = %+v, %v", result, err)
	}
	second := strings.TrimSpace(runGit(t, canonical, "rev-parse", "HEAD"))
	if first == second {
		t.Fatal("canonical checkout did not fast-forward")
	}
	if err := os.WriteFile(filepath.Join(canonical, "dirty.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeCommit(t, seed, "three")
	runGit(t, seed, "push", "origin", "main")
	result, err = processor.Process(context.Background(), event, ProcessState{})
	if err != nil || result.Detail != "skipped (dirty)" {
		t.Fatalf("dirty sync = %+v, %v", result, err)
	}
	if got := strings.TrimSpace(runGit(t, canonical, "rev-parse", "HEAD")); got != second {
		t.Fatalf("dirty canonical moved from %s to %s", second, got)
	}
	if _, err := os.Stat(filepath.Join(canonical, "dirty.txt")); err != nil {
		t.Fatal("dirty file was discarded")
	}
}

func TestReceiverQueueAndProcessorFastForwardEndToEnd(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	remote := filepath.Join(t.TempDir(), "remote.git")
	runGit(t, "", "init", "--bare", remote)
	testenv.ConfigureGitAutoMaintenanceOff(t, remote)
	seed := filepath.Join(t.TempDir(), "seed")
	runGit(t, "", "clone", remote, seed)
	runGit(t, seed, "config", "user.email", "test@example.com")
	runGit(t, seed, "config", "user.name", "Test")
	runGit(t, seed, "switch", "-c", "main")
	writeCommit(t, seed, "one")
	runGit(t, seed, "push", "-u", "origin", "main")
	runGit(t, remote, "symbolic-ref", "HEAD", "refs/heads/main")
	canonical := filepath.Join(projects, "acme", "app")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, "", "clone", remote, canonical)
	before := strings.TrimSpace(runGit(t, canonical, "rev-parse", "HEAD"))
	writeCommit(t, seed, "two")
	runGit(t, seed, "push", "origin", "main")

	event := receiverEvent("event-end-to-end")
	source := &sourceFake{response: repositoryevent.PollResponse{Version: repositoryevent.ContractVersion, Cursor: "", NextCursor: "cursor-1", Events: []repositoryevent.Event{event}}}
	queue, err := NewQueue(projects)
	if err != nil {
		t.Fatal(err)
	}
	receiver := Receiver{Source: source, Queue: queue, Cursor: CursorStore{Path: filepath.Join(projects, ".wb", "runtime", "daemon", "repository-events", "cursor.json")}}
	if err := receiver.ReceiveOnce(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if len(source.acks) != 1 || queue.jobs[event.ID].State != "queued" {
		t.Fatalf("delivery ack/jobs = %+v / %+v", source.acks, queue.jobs[event.ID])
	}
	queue.workers = 1
	queue.acquire = func(context.Context) (func(), error) { return func() {}, nil }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel() })
	go queue.Run(ctx, localSyncProcessor(projects), nil)
	deadline := time.Now().Add(3 * time.Second)
	for {
		queue.mu.Lock()
		state := queue.jobs[event.ID].State
		queue.mu.Unlock()
		if state == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job state = %q", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	after := strings.TrimSpace(runGit(t, canonical, "rev-parse", "HEAD"))
	if before == after {
		t.Fatal("canonical checkout did not fast-forward after provider delivery")
	}
}

func TestSyncProcessorLeavesUnsafeRenameQueuedFromSharedGuard(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	oldPath := filepath.Join(projects, "acme", "old-app")
	if err := os.MkdirAll(oldPath, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, oldPath, "init", "-b", "main")
	runGit(t, oldPath, "config", "user.email", "test@example.com")
	runGit(t, oldPath, "config", "user.name", "Test")
	writeCommit(t, oldPath, "one")
	event := repositoryevent.Event{Version: repositoryevent.ContractVersion, ID: "event-rename", Repository: "github.com/acme/new-app", PreviousRepository: "github.com/acme/old-app", Ref: "refs/heads/main", Reason: repositoryevent.ReasonRepositoryRenamed}
	processor := SyncProcessor{ProjectsRoot: projects, relocate: func(_ context.Context, options worktrees.RepositoryRelocateOptions) (worktrees.RepositoryRelocateResult, error) {
		if options.SourceRepository != "acme/old-app" || options.DestinationRepository != "acme/new-app" || options.RemoteURL != "git@github.com:acme/new-app.git" || options.DefaultBranch != "main" || !options.Apply {
			t.Fatalf("relocation options = %+v", options)
		}
		return worktrees.RepositoryRelocateResult{Reason: "worktree has local changes"}, nil
	}}
	if _, err := processor.Process(context.Background(), event, ProcessState{}); err == nil || !strings.Contains(err.Error(), "worktree has local changes") {
		t.Fatalf("rename error = %v", err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatal("old canonical path was moved")
	}
}

func TestSyncProcessorUsesSharedRelocationThenSafeSync(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	oldPath := filepath.Join(projects, "acme", "old-app")
	newPath := filepath.Join(projects, "acme", "new-app")
	if err := os.MkdirAll(oldPath, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, oldPath, "init", "-b", "main")
	runGit(t, oldPath, "config", "user.email", "test@example.com")
	runGit(t, oldPath, "config", "user.name", "Test")
	writeCommit(t, oldPath, "one")
	processor := SyncProcessor{
		ProjectsRoot: projects,
		verifyOrigin: func(string, string) error { return nil },
		relocate: func(_ context.Context, _ worktrees.RepositoryRelocateOptions) (worktrees.RepositoryRelocateResult, error) {
			if err := os.Rename(oldPath, newPath); err != nil {
				t.Fatal(err)
			}
			return worktrees.RepositoryRelocateResult{Eligible: true, Applied: true}, nil
		},
		sync: func(_ context.Context, repo discover.Repo, root string, _, _ bool) fleetsync.Result {
			// The canonical resolver states the physical path, so the
			// expectation resolves this fixture's temporary root the same way.
			wantPath, evalErr := filepath.EvalSymlinks(newPath)
			if evalErr != nil {
				t.Fatal(evalErr)
			}
			if repo.Path != wantPath || repo.CloneURL != "git@github.com:acme/new-app.git" || root != projects {
				t.Fatalf("sync input = %+v, root=%q, want path %q", repo, root, wantPath)
			}
			return fleetsync.Result{Status: fleetsync.Pulled}
		},
	}
	event := repositoryevent.Event{Version: repositoryevent.ContractVersion, ID: "event-rename", Repository: "github.com/acme/new-app", PreviousRepository: "github.com/acme/old-app", Ref: "refs/heads/main", Reason: repositoryevent.ReasonRepositoryRenamed}
	if result, err := processor.Process(context.Background(), event, ProcessState{}); err != nil || result.Detail != "relocated; pulled" {
		t.Fatalf("rename process = %+v, %v", result, err)
	}
}

func TestSyncProcessorPersistsAndRecoversExactPendingTransferCleanup(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	oldPath := filepath.Join(projects, "acme", "old-app")
	newPath := filepath.Join(projects, "acme", "new-app")
	if err := os.MkdirAll(oldPath, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, oldPath, "init", "-b", "main")
	runGit(t, oldPath, "config", "user.email", "test@example.com")
	runGit(t, oldPath, "config", "user.name", "Test")
	writeCommit(t, oldPath, "one")
	receipt := filepath.Join(projects, ".wb", "reports", "repository-transfers", "pending.json")
	command := "wb repo transfer cleanup --receipt " + receipt + " --apply"
	processor := SyncProcessor{
		ProjectsRoot: projects,
		verifyOrigin: func(string, string) error { return nil },
		relocate: func(_ context.Context, _ worktrees.RepositoryRelocateOptions) (worktrees.RepositoryRelocateResult, error) {
			if err := os.Rename(oldPath, newPath); err != nil {
				t.Fatal(err)
			}
			return worktrees.RepositoryRelocateResult{Applied: true, CleanupPending: true, ReplacementCleanupReceipt: receipt, RecoveryCommand: command, Reason: "cleanup evidence_pending"}, nil
		},
		recoverCleanup: func(_ context.Context, options worktrees.RepositoryTransferCleanupOptions) (worktrees.RepositoryTransferCleanupResult, error) {
			if options.ProjectsRoot != projects || options.ReceiptPath != receipt || !options.Apply {
				t.Fatalf("cleanup options = %+v", options)
			}
			return worktrees.RepositoryTransferCleanupResult{Eligible: true, Applied: true, Outcome: "retired"}, nil
		},
		sync: func(context.Context, discover.Repo, string, bool, bool) fleetsync.Result {
			return fleetsync.Result{Status: fleetsync.Pulled}
		},
	}
	event := repositoryevent.Event{Version: repositoryevent.ContractVersion, ID: "event-cleanup", Repository: "github.com/acme/new-app", PreviousRepository: "github.com/acme/old-app", Ref: "refs/heads/main", Reason: repositoryevent.ReasonRepositoryRenamed}
	pending, err := processor.Process(context.Background(), event, ProcessState{})
	if err == nil || pending.CleanupReceipt != receipt || pending.RecoveryCommand != command {
		t.Fatalf("pending result = %+v, %v", pending, err)
	}
	completed, err := processor.Process(context.Background(), event, ProcessState{CleanupReceipt: pending.CleanupReceipt, RecoveryCommand: pending.RecoveryCommand})
	if err != nil || completed.Detail != "pulled" || completed.CleanupReceipt != "" {
		t.Fatalf("completed result = %+v, %v", completed, err)
	}
}

func TestSyncProcessorDoesNotAcknowledgeFailedWorkLogFinalization(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	newPath := filepath.Join(projects, "acme", "new-app")
	if err := os.MkdirAll(newPath, 0o755); err != nil {
		t.Fatal(err)
	}
	forced := errors.New("forced Work Log finalization failure")
	processor := SyncProcessor{
		ProjectsRoot: projects,
		finalizeRelocation: func(context.Context, worktrees.RepositoryRelocateOptions) ([]string, error) {
			return nil, forced
		},
		sync: func(context.Context, discover.Repo, string, bool, bool) fleetsync.Result {
			t.Fatal("sync ran before Work Log finalization succeeded")
			return fleetsync.Result{}
		},
	}
	event := repositoryevent.Event{Version: repositoryevent.ContractVersion, ID: "event-finalize", Repository: "github.com/acme/new-app", PreviousRepository: "github.com/acme/old-app", Ref: "refs/heads/main", Reason: repositoryevent.ReasonRepositoryRenamed}
	if _, err := processor.Process(context.Background(), event, ProcessState{}); !errors.Is(err, forced) {
		t.Fatalf("processor finalization error = %v", err)
	}
}

func TestQueueCheckpointFailureRestoresReplacementBeforeRestart(t *testing.T) {
	projects, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WB_PROJECTS_ROOT", projects)
	remoteRoot := filepath.Join(t.TempDir(), "remotes")
	oldRemote := filepath.Join(remoteRoot, "acme", "old-app.git")
	newRemote := filepath.Join(remoteRoot, "acme", "new-app.git")
	if err := os.MkdirAll(filepath.Dir(oldRemote), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, "", "init", "--bare", oldRemote)
	testenv.ConfigureGitAutoMaintenanceOff(t, oldRemote)
	seed := filepath.Join(t.TempDir(), "seed")
	runGit(t, "", "clone", oldRemote, seed)
	runGit(t, seed, "config", "user.email", "test@example.com")
	runGit(t, seed, "config", "user.name", "Test")
	runGit(t, seed, "switch", "-c", "main")
	writeCommit(t, seed, "one")
	runGit(t, seed, "push", "-u", "origin", "main")
	runGit(t, oldRemote, "symbolic-ref", "HEAD", "refs/heads/main")
	oldPath := filepath.Join(projects, "acme", "old-app")
	if err := os.MkdirAll(filepath.Dir(oldPath), 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, "", "clone", oldRemote, oldPath)
	if err := os.Rename(oldRemote, newRemote); err != nil {
		t.Fatal(err)
	}
	newPath := filepath.Join(projects, "acme", "new-app")
	runGit(t, "", "clone", newRemote, newPath)

	queue, err := NewQueue(projects)
	if err != nil {
		t.Fatal(err)
	}
	event := repositoryevent.Event{Version: repositoryevent.ContractVersion, ID: "event-checkpoint-failure", Repository: "github.com/acme/new-app", PreviousRepository: "github.com/acme/old-app", Ref: "refs/heads/main", Reason: repositoryevent.ReasonRepositoryRenamed}
	if _, err := queue.Enqueue(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if claimed := queue.claimNext(); claimed == nil || claimed.Event.ID != event.ID {
		t.Fatalf("claim = %+v", claimed)
	}
	forced := true
	queue.beforePersist = func(item *job) error {
		if forced && item.CleanupReceipt != "" {
			forced = false
			return errors.New("forced cleanup checkpoint failure")
		}
		return nil
	}
	queue.acquire = func(context.Context) (func(), error) { return func() {}, nil }
	processor := SyncProcessor{
		ProjectsRoot: projects,
		relocate: func(ctx context.Context, options worktrees.RepositoryRelocateOptions) (worktrees.RepositoryRelocateResult, error) {
			options.RemoteURL = newRemote
			return worktrees.RelocateRepository(ctx, options)
		},
	}
	queue.runClaimed(context.Background(), processor, event.ID)
	if forced {
		t.Fatalf("cleanup checkpoint persistence was not attempted: %+v", queue.jobs[event.ID])
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("source moved after failed checkpoint: %v", err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("replacement was not restored after failed checkpoint: %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(projects, "acme", ".wb-replaced-new-app-*")); err != nil || len(matches) != 0 {
		t.Fatalf("replacement quarantine remains: %v, %v", matches, err)
	}
	if matches, err := filepath.Glob(filepath.Join(projects, ".wb", "reports", "repository-transfers", "*-cleanup-restored.json")); err != nil || len(matches) != 1 {
		t.Fatalf("restored terminal evidence = %v, %v", matches, err)
	}
	restarted, err := NewQueue(projects)
	if err != nil {
		t.Fatal(err)
	}
	item := restarted.jobs[event.ID]
	if item == nil || item.State != "queued" || item.CleanupReceipt != "" || !strings.Contains(item.Error, "forced cleanup checkpoint failure") {
		t.Fatalf("restarted job = %+v", item)
	}
}

func TestSyncProcessorRejectsMismatchedCanonicalOrigin(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	path := filepath.Join(projects, "acme", "app")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, path, "init", "-b", "main")
	runGit(t, path, "config", "user.email", "test@example.com")
	runGit(t, path, "config", "user.name", "Test")
	writeCommit(t, path, "one")
	runGit(t, path, "remote", "add", "origin", "git@github.com:other/repository.git")
	event := receiverEvent("event-wrong-origin")
	if _, err := (SyncProcessor{ProjectsRoot: projects}).Process(context.Background(), event, ProcessState{}); err == nil || !strings.Contains(err.Error(), "does not identify") {
		t.Fatalf("mismatched origin error = %v", err)
	}
}

func TestSyncLifecycleEventOnlyDescribesChangedCheckout(t *testing.T) {
	t.Parallel()
	repository := "github.com/acme/app"
	path := "/projects/acme/app"
	tests := []struct {
		name   string
		result fleetsync.Result
		want   bool
		oldSHA string
		newSHA string
	}{
		{name: "clone", result: fleetsync.Result{Repo: discover.Repo{Path: path}, Status: fleetsync.Cloned, HeadSHA: "clone"}, want: true, newSHA: "clone"},
		{name: "updated", result: fleetsync.Result{Repo: discover.Repo{Path: path}, Status: fleetsync.Pulled, Updated: true, BeforeHeadSHA: "old", HeadSHA: "new"}, want: true, oldSHA: "old", newSHA: "new"},
		{name: "current", result: fleetsync.Result{Repo: discover.Repo{Path: path}, Status: fleetsync.Pulled, BeforeHeadSHA: "same", HeadSHA: "same"}},
		{name: "dirty", result: fleetsync.Result{Repo: discover.Repo{Path: path}, Status: fleetsync.SkippedDirty, HeadSHA: "dirty"}},
		{name: "failed", result: fleetsync.Result{Repo: discover.Repo{Path: path}, Status: fleetsync.Failed, HeadSHA: "failed"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			event, ok := syncLifecycleEvent(repository, test.result)
			if ok != test.want {
				t.Fatalf("event=%+v ok=%t, want ok=%t", event, ok, test.want)
			}
			if ok && (event.Repository != repository || event.Checkout != path || event.OldSHA != test.oldSHA || event.NewSHA != test.newSHA) {
				t.Fatalf("event=%+v", event)
			}
		})
	}
}

func localSyncProcessor(projects string) SyncProcessor {
	return SyncProcessor{
		ProjectsRoot: projects,
		verifyOrigin: func(string, string) error { return nil },
		dispatchLifecycle: func(context.Context, []lifecyclehooks.Event) (lifecyclehooks.Report, error) {
			return lifecyclehooks.Report{}, nil
		},
	}
}

func writeCommit(t *testing.T, directory, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, "value.txt"), []byte(value), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, directory, "add", "value.txt")
	runGit(t, directory, "commit", "-m", value)
}

func runGit(t *testing.T, directory string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	if directory != "" {
		command.Dir = directory
	}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return string(output)
}
