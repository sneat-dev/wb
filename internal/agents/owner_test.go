package agents

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/testenv"
)

// fakeHarnessScript is a deterministic stand-in for the real coding harness. It
// reads the task from stdin (which is also how it selects its behaviour), emits
// the same JSONL event shapes the real harness emits, writes the last-message
// file when asked with -o, and exits with the requested status.
const fakeHarnessScript = `#!/bin/sh
set -u
workdir="."
last=""
mode="success"
while [ "$#" -gt 0 ]; do
  case "$1" in
    -C) workdir="$2"; shift 2 ;;
    -o) last="$2"; shift 2 ;;
    *) shift ;;
  esac
done
prompt=$(cat)
case "$prompt" in
  *TURNFAIL_MODE*) mode="turnfail" ;;
  *NOTURN_MODE*) mode="noturn" ;;
  *HANG_MODE*) mode="hang" ;;
  *FAIL_MODE*) mode="failure" ;;
esac
echo 'not json on stderr'
echo '{"type":"item.completed","item":{"id":"i0","type":"error","message":"Model metadata not found."}}'
echo '{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"ls","exit_code":0,"status":"completed"}}'
if [ "$mode" = "hang" ]; then
  sleep 600
fi
if [ "$mode" = "success" ]; then
  printf 'touched\n' >> "$workdir/harness-touched.txt"
fi
if [ "$mode" = "turnfail" ]; then
  echo '{"type":"turn.failed"}'
  exit 0
fi
if [ "$mode" != "noturn" ]; then
  echo '{"type":"turn.completed","usage":{"input_tokens":120,"cached_input_tokens":100,"cache_write_input_tokens":0,"output_tokens":9,"reasoning_output_tokens":4}}'
fi
if [ -n "$last" ]; then
  printf 'harness finished mode=%s\n' "$mode" > "$last"
fi
if [ "$mode" = "failure" ]; then
  exit 3
fi
exit 0
`

// noMandatoryExecutionPolicy is the explicit empty loader a test injects when
// it deliberately wants the historical host path. Tests must never depend on
// whatever mandatory policy the ambient user configuration happens to declare.
func noMandatoryExecutionPolicy() (*ExecutionPolicy, error) { return nil, nil }

func writeFakeHarness(t *testing.T) (path string, deps OwnerDeps) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the deterministic fake harness is a POSIX shell script")
	}
	directory := t.TempDir()
	path = filepath.Join(directory, HarnessCodex)
	if err := testenv.WriteExecutableFile(path, []byte(fakeHarnessScript), 0o700); err != nil {
		t.Fatal(err)
	}
	deps = DefaultOwnerDeps()
	deps.LoadExecutionPolicy = noMandatoryExecutionPolicy
	deps.LookPath = func(name string) (string, error) {
		if name != HarnessCodex {
			t.Errorf("owner looked up %q, want the resolved harness %q", name, HarnessCodex)
		}
		return path, nil
	}
	return path, deps
}

// ownedRun persists a run whose worktree is a real directory the fake harness
// can write into.
func ownedRun(t *testing.T, task string, timeout time.Duration) (Store, Record, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("WB_PROJECTS_ROOT", home)
	t.Setenv("DEEPSEEK_API_KEY", "test-credential")
	store := NewStore(home)
	worktree := t.TempDir()
	// The worktree is a real repository so the run's change summary is derived
	// from actual Git state, exactly as it is in production.
	runGit(t, worktree, "init", "-b", "main")
	runGit(t, worktree, "config", "user.email", "test@example.com")
	runGit(t, worktree, "config", "user.name", "Test")
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	record := Record{
		AgentID: id, State: StateRunning, RequestedProfile: "cheap",
		Resolved: Resolved{
			Profile: "cheap", Harness: HarnessCodex, Provider: "deepseek",
			Model: "deepseek-flash", Effort: "high",
			Routing: Provider{BaseURL: "https://api.deepseek.com", CredentialEnv: "DEEPSEEK_API_KEY", WireAPI: WireAPIResponses},
		},
		Task: task, Worktree: "task-one", WorktreeDir: worktree,
		Repository: "acme/app", WorktreeMode: ModeNew,
		TimeoutMS: timeout.Milliseconds(),
		StartedAt: time.Now().UTC(),
	}
	if err := store.Create(record); err != nil {
		t.Fatal(err)
	}
	return store, record, worktree
}

// containedOwnerRun persists a run whose resolution may claim a mandatory
// sandbox. The worktree need not be a Git repository: every case below must be
// refused before the owner touches it.
func containedOwnerRun(t *testing.T, policy *ExecutionPolicy) (Store, Record) {
	t.Helper()
	store := NewStore(t.TempDir())
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	record := Record{
		AgentID: id, State: StateRunning, ExecutionStatus: StatusQueued,
		RequestedProfile: "cheap",
		Resolved: Resolved{
			Profile: "cheap", Harness: HarnessOpenCode, Provider: "deepseek", Model: "m",
		},
		Task: "do the contained thing", Worktree: "task-one", WorktreeDir: t.TempDir(),
		Repository: "acme/app", TimeoutMS: time.Minute.Milliseconds(),
		StartedAt: time.Unix(1700000000, 0).UTC(), Execution: policy,
	}
	if err := store.Create(record); err != nil {
		t.Fatal(err)
	}
	return store, record
}

func TestRunOwnerRefusesAPolicyItCannotHonour(t *testing.T) {
	t.Parallel()
	recorded := executionTestPolicy()
	changed := recorded
	changed.MemoryBytes, changed.MemorySwapBytes = 4294967296, 4294967296
	cases := map[string]struct {
		recorded *ExecutionPolicy
		loader   func() (*ExecutionPolicy, error)
		want     string
	}{
		"matching policy for an unsupported harness": {
			recorded: &recorded,
			loader: func() (*ExecutionPolicy, error) {
				policy := recorded
				return &policy, nil
			},
			want: "can execute only the",
		},
		"stale host record after policy was configured": {
			recorded: nil,
			loader:   func() (*ExecutionPolicy, error) { return &recorded, nil },
			want:     "carries no mandatory policy snapshot",
		},
		"record from a policy the configuration removed": {
			recorded: &recorded,
			loader:   func() (*ExecutionPolicy, error) { return nil, nil },
			want:     "no longer declares",
		},
		"record from a policy the configuration changed": {
			recorded: &recorded,
			loader:   func() (*ExecutionPolicy, error) { return &changed, nil },
			want:     "changed after this run record was resolved",
		},
		"unreadable configuration": {
			recorded: nil,
			loader:   func() (*ExecutionPolicy, error) { return nil, errors.New("broken wb.yaml") },
			want:     "reload the authoritative agents.execution policy",
		},
	}
	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := containedOwnerRun(t, testCase.recorded)
			deps := DefaultOwnerDeps()
			deps.LoadExecutionPolicy = testCase.loader
			lookups, validations := 0, 0
			deps.LookPath = func(string) (string, error) {
				lookups++
				return "", errors.New("a policy-refused owner must not look up a harness")
			}
			deps.Validation = func(context.Context, ValidationOptions) ValidationRecord {
				validations++
				return ValidationRecord{Status: ValidationPassed}
			}
			if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
				t.Fatalf("RunOwner: %v", err)
			}
			if lookups != 0 || validations != 0 {
				t.Fatalf("a policy-refused owner ran host side effects: lookups=%d validations=%d", lookups, validations)
			}
			loaded, err := store.Load(record.AgentID)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(loaded.Failure, testCase.want) {
				t.Fatalf("failure = %q, want %q", loaded.Failure, testCase.want)
			}
			if loaded.State != StateFailed || loaded.ExecutionStatus != StatusFailed {
				t.Fatalf("state = %s/%s, want a truthful failed execution", loaded.State, loaded.ExecutionStatus)
			}
			if loaded.FailureCategory != FailureConfig {
				t.Fatalf("failure category = %q, want %q", loaded.FailureCategory, FailureConfig)
			}
			if loaded.Validation.Status != ValidationSkipped || !strings.Contains(loaded.Validation.Reason, "mandatory execution policy") {
				t.Fatalf("validation = %#v, want a skipped record naming the policy", loaded.Validation)
			}
			if loaded.FinishedAt.IsZero() || loaded.OwnerPID != 0 || loaded.WorkerPID != 0 {
				t.Fatalf("refused record = owner %d worker %d finished %v", loaded.OwnerPID, loaded.WorkerPID, loaded.FinishedAt)
			}
			if testCase.recorded == nil {
				if loaded.Execution != nil {
					t.Fatalf("a host record must not grow a policy: %#v", loaded.Execution)
				}
			} else if loaded.Execution == nil || *loaded.Execution != *testCase.recorded {
				t.Fatalf("recorded policy = %#v, want %#v", loaded.Execution, testCase.recorded)
			}
		})
	}
}

func TestRunOwnerKeepsHistoricalHostRunsWhenConfigurationDeclaresNoPolicy(t *testing.T) {
	t.Parallel()
	store, record := containedOwnerRun(t, nil)
	deps := DefaultOwnerDeps()
	deps.LoadExecutionPolicy = noMandatoryExecutionPolicy
	lookups := 0
	deps.LookPath = func(string) (string, error) {
		lookups++
		return "", errors.New("harness is not installed")
	}
	if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
		t.Fatalf("RunOwner: %v", err)
	}
	if lookups != 1 {
		t.Fatalf("host run reached LookPath %d times, want 1", lookups)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.FailureCategory != FailureHarnessMiss || strings.Contains(loaded.Failure, "mandatory") {
		t.Fatalf("a historical host run must fail on the harness, not on policy: %#v", loaded)
	}
}

func TestProductionOwnerDepsWiresTheAuthoritativePolicyLoader(t *testing.T) {
	t.Parallel()
	if DefaultOwnerDeps().LoadExecutionPolicy != nil {
		t.Fatal("the test-safe defaults must not read the ambient user configuration")
	}
	deps := ProductionOwnerDeps()
	if deps.LoadExecutionPolicy == nil {
		t.Fatal("production owner deps must reload the authoritative policy")
	}
	if deps.LookPath == nil || deps.Validation == nil || deps.Now == nil {
		t.Fatalf("production owner deps lost their existing seams: %#v", deps)
	}
}

func TestRunOwnerRecordsASuccessfulRun(t *testing.T) {
	_, deps := writeFakeHarness(t)
	store, record, worktree := ownedRun(t, "please do the thing", time.Minute)

	if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
		t.Fatalf("RunOwner: %v", err)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != StateCompleted {
		t.Fatalf("state = %s (failure=%q)", loaded.State, loaded.Failure)
	}
	if loaded.ExitCode == nil || *loaded.ExitCode != 0 {
		t.Fatalf("exit code = %v", loaded.ExitCode)
	}
	if loaded.WorkerPID <= 0 || loaded.OwnerPID != os.Getpid() {
		t.Fatalf("process identities = owner %d worker %d", loaded.OwnerPID, loaded.WorkerPID)
	}
	if loaded.FinishedAt.IsZero() || loaded.DurationMS < 0 {
		t.Fatalf("timing = %v %d", loaded.FinishedAt, loaded.DurationMS)
	}
	if loaded.Usage == nil || loaded.Usage.InputTokens != 120 || loaded.Usage.OutputTokens != 9 || loaded.Usage.ReasoningOutputTokens != 4 {
		t.Fatalf("usage = %#v", loaded.Usage)
	}
	if loaded.ToolCalls != 1 {
		t.Fatalf("tool calls = %d", loaded.ToolCalls)
	}
	if !strings.Contains(loaded.Result, "harness finished mode=success") {
		t.Fatalf("the worker's final message must be captured: %q", loaded.Result)
	}
	if len(loaded.HarnessEvents) != 1 || !strings.Contains(loaded.HarnessEvents[0], "Model metadata") {
		t.Fatalf("non-fatal harness diagnostics must be recorded, not treated as failure: %#v", loaded.HarnessEvents)
	}
	if loaded.Changes == nil || loaded.Changes.FilesChanged != 1 {
		t.Fatalf("changes = %#v", loaded.Changes)
	}
	if _, err := os.Stat(filepath.Join(worktree, "harness-touched.txt")); err != nil {
		t.Fatalf("the worker's change must survive: %v", err)
	}

	// The transcript is preserved privately, and the private harness home is
	// created rather than the user's own harness state being used.
	logInfo, err := os.Stat(store.LogPath(record.AgentID))
	if err != nil || logInfo.Mode().Perm() != 0o600 {
		t.Fatalf("run log must exist and be private: %v %v", logInfo, err)
	}
	if contents, err := os.ReadFile(store.LogPath(record.AgentID)); err != nil || !strings.Contains(string(contents), "turn.completed") {
		t.Fatalf("the transcript must be captured: %v", err)
	}
	homeInfo, err := os.Stat(store.HarnessHomePath(record.AgentID))
	if err != nil || !homeInfo.IsDir() {
		t.Fatalf("the private harness home must exist: %v %v", homeInfo, err)
	}
}

func TestRunOwnerRecordsFailureTimeoutAndUnfinishedTurns(t *testing.T) {
	cases := []struct {
		name      string
		task      string
		timeout   time.Duration
		wantState State
		wantExit  int
		hasExit   bool
		fragment  string
	}{
		{"non-zero exit", "FAIL_MODE", time.Minute, StateFailed, 3, true, "harness exited"},
		{"failed turn despite exit zero", "TURNFAIL_MODE", time.Minute, StateFailed, 0, true, "failed turn"},
		{"no terminal turn event", "NOTURN_MODE", time.Minute, StateFailed, 0, true, "no terminal turn event"},
		{"timeout", "HANG_MODE", 2 * time.Second, StateTimeout, 0, false, "exceeded its timeout"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, deps := writeFakeHarness(t)
			store, record, _ := ownedRun(t, testCase.task, testCase.timeout)
			started := time.Now()
			if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
				t.Fatalf("RunOwner: %v", err)
			}
			loaded, err := store.Load(record.AgentID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.State != testCase.wantState {
				t.Fatalf("state = %s, want %s (failure=%q)", loaded.State, testCase.wantState, loaded.Failure)
			}
			if !strings.Contains(loaded.Failure, testCase.fragment) {
				t.Fatalf("failure %q does not mention %q", loaded.Failure, testCase.fragment)
			}
			if testCase.hasExit {
				if loaded.ExitCode == nil || *loaded.ExitCode != testCase.wantExit {
					t.Fatalf("exit code = %v, want %d", loaded.ExitCode, testCase.wantExit)
				}
			}
			if loaded.FinishedAt.IsZero() {
				t.Fatal("a terminal state must carry a finish time")
			}
			if err := RunOwner(context.Background(), store, "agt-00000000000000000000000000000000", deps); err == nil {
				t.Fatal("an unknown run id must be reported")
			}
			if testCase.wantState == StateTimeout && time.Since(started) > 30*time.Second {
				t.Fatal("the timeout did not bound the run")
			}
		})
	}
}

func TestRunOwnerTerminatesTheWholeWorkerProcessGroupOnTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are a POSIX concept")
	}
	directory := t.TempDir()
	path := filepath.Join(directory, HarnessCodex)
	// The harness ignores SIGTERM and spawns a child that also ignores it, so
	// only a process-group kill can stop the tree.
	script := `#!/bin/sh
trap '' TERM
sh -c 'trap "" TERM; printf ready > grandchild-ready; sleep 600' &
echo $! > grandchild.pid
while [ ! -f grandchild-ready ]; do sleep 0.01; done
printf ready > harness-ready
sleep 600
`
	if err := testenv.WriteExecutableFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	deps := DefaultOwnerDeps()
	deps.LoadExecutionPolicy = noMandatoryExecutionPolicy
	deps.LookPath = func(string) (string, error) { return path, nil }

	// Expire the caller only after the real harness and grandchild installed
	// their traps. Startup latency must not stand in for process-tree evidence.
	store, record, worktree := ownedRun(t, "HANG_MODE", 0)
	ctx := &ownerFixtureDeadline{Context: context.Background(), done: make(chan struct{})}
	ownerDone := make(chan error, 1)
	go func() { ownerDone <- RunOwner(ctx, store, record.AgentID, deps) }()
	joined := false
	t.Cleanup(func() {
		ctx.trigger()
		if !joined {
			select {
			case err := <-ownerDone:
				joined = true
				if err != nil {
					t.Errorf("owner cleanup: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Error("owner did not join after fixture deadline")
			}
		}
	})
	readyDeadline := time.Now().Add(30 * time.Second)
	for {
		if raw, err := os.ReadFile(filepath.Join(worktree, "harness-ready")); err == nil && string(raw) == "ready" {
			break
		}
		select {
		case err := <-ownerDone:
			joined = true
			t.Fatalf("owner finished before harness readiness: %v", err)
		default:
		}
		if time.Now().After(readyDeadline) {
			t.Fatal("harness and grandchild did not report readiness")
		}
		time.Sleep(10 * time.Millisecond)
	}
	ctx.trigger()
	if ctx.Err() != context.DeadlineExceeded {
		t.Fatal("ready harness did not receive caller deadline")
	}
	select {
	case err := <-ownerDone:
		joined = true
		if err != nil {
			t.Fatalf("RunOwner: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("owner did not finish after ready harness deadline")
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != StateTimeout {
		t.Fatalf("state = %s", loaded.State)
	}
	// The grandchild inherited the worker's process group and ignores SIGTERM
	// too, so only a group kill can stop it. Asserting on the direct child
	// alone would pass even if the tree survived.
	var grandchildRaw []byte
	grandchildDeadline := time.Now().Add(15 * time.Second)
	for {
		var readErr error
		grandchildRaw, readErr = os.ReadFile(filepath.Join(worktree, "grandchild.pid"))
		if readErr == nil {
			break
		}
		if time.Now().After(grandchildDeadline) {
			t.Fatalf("the harness never reported its grandchild: %v", readErr)
		}
		time.Sleep(50 * time.Millisecond)
	}
	grandchild, convErr := strconv.Atoi(strings.TrimSpace(string(grandchildRaw)))
	if convErr != nil || grandchild <= 0 {
		t.Fatalf("grandchild pid %q", grandchildRaw)
	}
	for _, pid := range []int{loaded.WorkerPID, grandchild} {
		// The assertion is that the tree dies, not that it dies within a
		// particular number of milliseconds on an idle machine.
		deadline := time.Now().Add(30 * time.Second)
		for processAlive(pid) {
			if time.Now().After(deadline) {
				t.Fatalf("process %d survived the timeout termination", pid)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestRunOwnerFailsActionablyWithoutAHarnessOrCredential(t *testing.T) {
	store, record, _ := ownedRun(t, "anything", time.Minute)

	missing := DefaultOwnerDeps()
	missing.LoadExecutionPolicy = noMandatoryExecutionPolicy
	missing.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	if err := RunOwner(context.Background(), store, record.AgentID, missing); err != nil {
		t.Fatalf("RunOwner: %v", err)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != StateFailed || !strings.Contains(loaded.Failure, HarnessCodex) || !strings.Contains(loaded.Failure, "PATH") {
		t.Fatalf("a missing harness must fail naming the executable and PATH: %#v", loaded)
	}

	store, record, _ = ownedRun(t, "anything", time.Minute)
	t.Setenv("DEEPSEEK_API_KEY", "")
	_, deps := writeFakeHarness(t)
	if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
		t.Fatalf("RunOwner: %v", err)
	}
	loaded, err = store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != StateFailed || !strings.Contains(loaded.Failure, "DEEPSEEK_API_KEY") {
		t.Fatalf("a missing credential must fail naming the variable: %#v", loaded)
	}
	if loaded.WorkerPID != 0 {
		t.Fatal("no worker may be started without a credential")
	}
}

func TestRunOwnerReportsAnUnwritableRunDirectory(t *testing.T) {
	_, deps := writeFakeHarness(t)
	store, record, _ := ownedRun(t, "anything", time.Minute)
	// A run directory whose harness home cannot be created fails before launch.
	if err := os.MkdirAll(filepath.Join(store.Dir(record.AgentID), harnessHomeDirName), 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(store.Dir(record.AgentID), harnessHomeDirName), 0o700) })
	if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
		t.Fatalf("RunOwner: %v", err)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	// Whether this fails depends on the umask and the filesystem, so assert the
	// invariant rather than one platform's answer: the run is terminal and any
	// failure names the cause.
	if !loaded.State.Terminal() {
		t.Fatalf("state = %s", loaded.State)
	}
	if loaded.State == StateFailed && loaded.Failure == "" {
		t.Fatal("a failed run must explain itself")
	}
}

func TestRunOwnerRunsToCompletionWithoutABound(t *testing.T) {
	_, deps := writeFakeHarness(t)
	store, record, _ := ownedRun(t, "no timeout configured", 0)
	if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
		t.Fatalf("RunOwner: %v", err)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != StateCompleted {
		t.Fatalf("a zero timeout must mean no bound, not an immediate one: %s", loaded.State)
	}
}

func TestBoundedLogCapsGrowthWithoutFailingTheWriter(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	log := &boundedLog{writer: file, remaining: 10}

	written, err := log.Write([]byte("0123456789ABCDEF"))
	if err != nil || written != 16 {
		t.Fatalf("a truncated write must still report the full length, got %d %v", written, err)
	}
	if !log.truncated() {
		t.Fatal("the log must know it was truncated")
	}
	// Once exhausted every further write is accepted and discarded.
	if written, err := log.Write([]byte("more")); err != nil || written != 4 {
		t.Fatalf("writes past the bound must be reported as successful: %d %v", written, err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "0123456789" {
		t.Fatalf("log contents = %q", contents)
	}
	if log.truncated() != true {
		t.Fatal("truncation flag was lost")
	}
}

func TestRunOwnerSurvivesAMissingFinalMessage(t *testing.T) {
	_, deps := writeFakeHarness(t)
	store, record, _ := ownedRun(t, "no final message channel", time.Minute)
	// Occupy the last-message path with a directory so the harness cannot write
	// it and the owner cannot read it. The run must still be reported honestly.
	if err := os.MkdirAll(store.LastMessagePath(record.AgentID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := RunOwner(context.Background(), store, record.AgentID, deps); err != nil {
		t.Fatalf("RunOwner: %v", err)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != StateCompleted {
		t.Fatalf("state = %s", loaded.State)
	}
	if loaded.Result != "" {
		t.Fatalf("a missing final message must be absent, not invented: %q", loaded.Result)
	}
}

func TestExitCodeOfToleratesAProcessThatNeverStarted(t *testing.T) {
	t.Parallel()
	if code := exitCodeOf(&exec.Cmd{}); code != nil {
		t.Fatalf("exitCodeOf on a process that never started = %v, want nil", *code)
	}
}

func TestSummarizeLogToleratesAMissingLog(t *testing.T) {
	t.Parallel()
	if summary := summarizeLogFile(filepath.Join(t.TempDir(), "absent.jsonl"), codexHarness{}); summary.TurnCompleted || summary.Tokens != nil {
		t.Fatalf("a missing log must yield an empty summary: %#v", summary)
	}
}

func TestOwnerCLIParsesItsPrivateArguments(t *testing.T) {
	_, deps := writeFakeHarness(t)

	if code := OwnerCLI(nil, deps); code != 2 {
		t.Fatalf("a missing --run-dir must be a usage failure, got %d", code)
	}
	if code := OwnerCLI([]string{"--run-dir"}, deps); code != 2 {
		t.Fatalf("a --run-dir with no value must be a usage failure, got %d", code)
	}
	if code := OwnerCLI([]string{"--run-dir", filepath.Join(t.TempDir(), "agt-00000000000000000000000000000000")}, deps); code != 1 {
		t.Fatalf("an unknown run must exit non-zero, got %d", code)
	}

	store, record, _ := ownedRun(t, "run through the private entry point", time.Minute)
	if code := OwnerCLI([]string{"--run-dir", store.Dir(record.AgentID)}, deps); code != 0 {
		t.Fatalf("a healthy run through OwnerCLI exited %d", code)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.State != StateCompleted {
		t.Fatalf("state = %s", loaded.State)
	}
}

func TestStopRunTerminatesTheWorkerAndLeavesTheOwnerToRecordIt(t *testing.T) {
	_, deps := writeFakeHarness(t)
	if runtime.GOOS == "windows" {
		t.Skip("process-group termination is POSIX-only")
	}
	store, record, _ := ownedRun(t, "HANG_MODE", 60*time.Second)

	// A live worker is required for the stop to have a target; run the owner in
	// the background and wait for it to record the worker's PID.
	done := make(chan struct{})
	go func() {
		_ = RunOwner(context.Background(), store, record.AgentID, deps)
		close(done)
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		loaded, err := store.Load(record.AgentID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.WorkerPID > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the owner never recorded a worker PID")
		}
		time.Sleep(25 * time.Millisecond)
	}

	stopped, err := StopRun(store, record.AgentID, DefaultOwnerDeps())
	if err != nil {
		t.Fatalf("StopRun: %v", err)
	}
	if stopped.AgentID != record.AgentID {
		t.Fatalf("StopRun returned %q", stopped.AgentID)
	}
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the owner did not observe the stopped worker")
	}
	final, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	if final.State != StateFailed {
		t.Fatalf("a stopped worker must reach a terminal outcome, got %s", final.State)
	}
	if _, err := StopRun(store, record.AgentID, DefaultOwnerDeps()); err == nil {
		t.Fatal("stopping a terminal run must be refused")
	}
	if _, err := StopRun(store, "agt-00000000000000000000000000000000", DefaultOwnerDeps()); err == nil {
		t.Fatal("stopping an unknown run must be refused")
	}
}

func TestStopRunEscalatesPastAWorkerThatIgnoresTermination(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process-group termination is POSIX-only")
	}
	directory := t.TempDir()
	path := filepath.Join(directory, HarnessCodex)
	// The loop keeps the shell itself alive: a bare `sleep` would be killed by
	// the group signal, letting the shell exit before escalation is needed. It
	// reports readiness by touching a file, because signalling before the shell
	// has installed its trap would kill it outright and never exercise
	// escalation.
	if err := testenv.WriteExecutableFile(path, []byte("#!/bin/sh\ntrap '' TERM\n: > ignored-termination.ready\nwhile true; do sleep 1; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	deps := DefaultOwnerDeps()
	deps.LoadExecutionPolicy = noMandatoryExecutionPolicy
	deps.LookPath = func(string) (string, error) { return path, nil }
	// The real StopGrace exists to give a well-behaved worker time to exit
	// on its own; this test's whole point is a worker that never will, so
	// shrinking the grace (and its poll interval) here, as a struct field
	// rather than a package-level var, only removes dead wall-clock time —
	// it never changes what is exercised: StopRun still polls, still times
	// the grace period out, and still escalates to SIGKILL. Sleep stays the
	// real time.Sleep (DefaultOwnerDeps' default): this loop genuinely
	// waits on a real OS process, which no fake clock can shortcut.
	deps.StopGrace = 200 * time.Millisecond
	deps.StopPollInterval = 5 * time.Millisecond

	store, record, worktree := ownedRun(t, "ignore termination", time.Minute)
	done := make(chan struct{})
	go func() {
		_ = RunOwner(context.Background(), store, record.AgentID, deps)
		close(done)
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		loaded, err := store.Load(record.AgentID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.WorkerPID > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the owner never recorded a worker PID")
		}
		time.Sleep(25 * time.Millisecond)
	}
	for {
		if _, err := os.Stat(filepath.Join(worktree, "ignored-termination.ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the harness never installed its termination trap")
		}
		time.Sleep(25 * time.Millisecond)
	}

	if _, err := StopRun(store, record.AgentID, deps); err != nil {
		t.Fatalf("StopRun: %v", err)
	}
	loaded, err := store.Load(record.AgentID)
	if err != nil {
		t.Fatal(err)
	}
	killDeadline := time.Now().Add(30 * time.Second)
	for processAlive(loaded.WorkerPID) {
		if time.Now().After(killDeadline) {
			t.Fatalf("a worker that ignores SIGTERM survived stop (pid %d)", loaded.WorkerPID)
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the owner did not observe the killed worker")
	}
}

func TestStopRunRefusesARunWithNoLiveWorker(t *testing.T) {
	t.Parallel()
	store := newTestStore(t)
	record := sampleRecord(t)
	if err := store.Create(record); err != nil {
		t.Fatal(err)
	}
	if _, err := StopRun(store, record.AgentID, DefaultOwnerDeps()); err == nil {
		t.Fatal("a run with no recorded worker must be refused")
	}
	record.WorkerPID = 999999999
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	if _, err := StopRun(store, record.AgentID, DefaultOwnerDeps()); err == nil || !strings.Contains(err.Error(), "already gone") {
		t.Fatalf("a dead worker must be reported: %v", err)
	}
}

// TestWaitForProcessExitPollsUntilAliveReportsFalse proves StopRun's grace
// poll (waitForProcessExit) sleeps exactly once per still-alive check, at
// exactly pollInterval, and stops the instant alive() reports false — on a
// fake clock, so no real process and no real wait are needed to prove the
// exact call count.
func TestWaitForProcessExitPollsUntilAliveReportsFalse(t *testing.T) {
	t.Parallel()
	virtual := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var slept []time.Duration
	now := func() time.Time { return virtual }
	sleep := func(d time.Duration) {
		slept = append(slept, d)
		virtual = virtual.Add(d)
	}
	remainingAliveChecks := 3
	alive := func() bool {
		if remainingAliveChecks <= 0 {
			return false
		}
		remainingAliveChecks--
		return true
	}

	exited := waitForProcessExit(now, sleep, 10*time.Millisecond, virtual.Add(time.Hour), alive)

	if !exited {
		t.Fatal("waitForProcessExit = false, want true once alive() reported false")
	}
	if len(slept) != 3 {
		t.Fatalf("waitForProcessExit slept %d times, want 3 (once per still-alive check)", len(slept))
	}
	for _, d := range slept {
		if d != 10*time.Millisecond {
			t.Fatalf("waitForProcessExit slept %v, want every wait to be the 10ms poll interval", slept)
		}
	}
}

// TestWaitForProcessExitReturnsFalseWhenDeadlinePasses proves the timeout
// branch: a worker that never exits makes waitForProcessExit stop polling
// once now() reaches the deadline, reporting false — StopRun's signal to
// escalate to SIGKILL — never blocking past it.
func TestWaitForProcessExitReturnsFalseWhenDeadlinePasses(t *testing.T) {
	t.Parallel()
	virtual := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	deadline := virtual.Add(50 * time.Millisecond)
	var slept []time.Duration
	now := func() time.Time { return virtual }
	sleep := func(d time.Duration) {
		slept = append(slept, d)
		virtual = virtual.Add(d)
	}
	alive := func() bool { return true }

	exited := waitForProcessExit(now, sleep, 20*time.Millisecond, deadline, alive)

	if exited {
		t.Fatal("waitForProcessExit = true, want false: alive() never reported false")
	}
	wantSleeps := int(50*time.Millisecond/(20*time.Millisecond)) + 1
	if len(slept) != wantSleeps {
		t.Fatalf("waitForProcessExit slept %d times, want exactly %d (50ms deadline in 20ms steps)", len(slept), wantSleeps)
	}
	for _, d := range slept {
		if d != 20*time.Millisecond {
			t.Fatalf("waitForProcessExit slept %v, want every wait to be the 20ms poll interval", slept)
		}
	}
}

func TestSpawnOwnerStartsADetachedProcessAndReportsItsPID(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the detached owner uses a POSIX session")
	}
	// Spawn this test binary in a mode that exits immediately, which is enough
	// to prove the owner is started, released, and reported.
	runDir := t.TempDir()
	pid, err := SpawnOwner(runDir, func() (string, error) { return "/bin/sleep", nil }, nil)
	if err != nil {
		t.Fatalf("SpawnOwner: %v", err)
	}
	if pid <= 0 {
		t.Fatalf("SpawnOwner returned pid %d", pid)
	}
	// The owner is released rather than waited on, so it may briefly outlive
	// this call; it must not become a zombie this process has to reap.
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := SpawnOwner(runDir, func() (string, error) { return "", os.ErrNotExist }, nil); err == nil {
		t.Fatal("an unresolvable executable must be reported")
	}
	if _, err := SpawnOwner(runDir, func() (string, error) { return "/nonexistent/wb", nil }, nil); err == nil {
		t.Fatal("a failed exec must be reported")
	}
}

func TestProcessAliveIsFalseForNonsensePIDs(t *testing.T) {
	t.Parallel()
	for _, pid := range []int{0, -1, -9999} {
		if processAlive(pid) {
			t.Fatalf("processAlive(%d) = true", pid)
		}
	}
	if !processAlive(os.Getpid()) {
		t.Fatal("this process must be alive")
	}
}

func TestTerminateOwnerIgnoresAnAlreadyGoneProcessGroup(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("process groups are a POSIX concept")
	}
	// A group that no longer exists must be treated as success: the caller's
	// intent — "make sure this is not running" — is already satisfied, and
	// reporting ESRCH as a failure would make a stop racing a natural exit look
	// like an error.
	if err := terminateOwner(999999999, terminationSignal()); err != nil {
		t.Fatalf("terminateOwner on a gone group = %v, want nil", err)
	}
}

// ownerFixtureDeadline controls only the negative caller-deadline observation;
// process creation, group cancellation and durable owner state stay native.
type ownerFixtureDeadline struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func (c *ownerFixtureDeadline) Done() <-chan struct{} { return c.done }
func (c *ownerFixtureDeadline) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (c *ownerFixtureDeadline) trigger() { c.once.Do(func() { close(c.done) }) }

//nolint:paralleltest // ownedRun sets WB_PROJECTS_ROOT and DEEPSEEK_API_KEY with t.Setenv.
func TestOwnerRefusesCockpitReviewWithUnsupportedHarness(t *testing.T) {
	store, record, _ := ownedRun(t, "review selected work", time.Minute)
	record.TaskType = "cockpit-review"
	record.Resolved.Harness = HarnessOpenCode
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	deps := DefaultOwnerDeps()
	deps.LoadExecutionPolicy = noMandatoryExecutionPolicy
	deps.LookPath = func(string) (string, error) { return "/unused/review-harness", nil }
	if err := RunOwner(t.Context(), store, record.AgentID, deps); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(record.AgentID)
	if err != nil || got.State != StateFailed || !strings.Contains(got.Failure, "read-only Codex sandbox") {
		t.Fatalf("unsupported review outcome = %+v, %v", got, err)
	}
}
