package runexec

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runlog"
	"github.com/sneat-dev/wb/internal/runqueue"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// A command that queued for CPU while the checkout moved records the commit
// it ran against, so its result cannot satisfy a check of the old commit.
func TestExecuteRecordsTheHeadAfterAdmissionNotTheHeadItQueuedAt(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	commit := func() string {
		testenv.Git(t, root, "-c", "user.email=t@example.com", "-c", "user.name=T", "commit", "-q", "--allow-empty", "-m", "c")
		return strings.TrimSpace(testenv.Git(t, root, "rev-parse", "HEAD"))
	}
	testenv.Git(t, root, "init", "-q", "-b", "main")
	commit() // queued at
	if err := worktrees.WriteManifest(root, worktrees.Manifest{Version: 1, EffortID: "head", EffortKind: worktrees.EffortKindFeature, Repository: "acme/app", Worktree: root, Branch: "head", Base: "main", BaseSHA: strings.Repeat("a", 40), CreatedAt: time.Now().UTC(), RunID: "run-1", ClaimID: strings.Repeat("b", 64), Provenance: worktrees.ProvenanceCreated}); err != nil {
		t.Fatal(err)
	}
	ops := fakeExecuteOperations(t)
	ops.Getwd = func() (string, error) { return root, nil }
	ops.Begin = runlog.Begin
	ops.Finish = func(recorder *runlog.Recorder, code int, user, system time.Duration, at time.Time) error {
		return recorder.Finish(code, user, system, at)
	}
	var ranAt string
	ops.Admit = func(context.Context, string, []string, runqueue.Participant, func(QueueEvent), time.Duration) (runqueue.Admission, error) {
		ranAt = commit()
		return runqueue.Admission{}, nil
	}
	if _, err := (Executor{ops: &ops}).Run(context.Background(), ExecuteRequest{Argv: []string{"go", "test", "./..."}}); err != nil {
		t.Fatal(err)
	}
	events, err := runlog.Read(runlog.EventsPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.ExitCode == nil || last.HeadSHA != ranAt {
		t.Fatalf("finished event = %+v, ran at %s", last, ranAt)
	}
}
