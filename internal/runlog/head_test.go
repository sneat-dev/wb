package runlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func TestARunRecordsTheHeadSampledWhenItStartsNotWhenItQueued(t *testing.T) {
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
	commit()
	if err := worktrees.WriteManifest(root, worktrees.Manifest{Version: 1, EffortID: "head", EffortKind: worktrees.EffortKindFeature, Repository: "acme/app", Worktree: root, Branch: "head", Base: "main", BaseSHA: strings.Repeat("a", 40), CreatedAt: time.Now().UTC(), RunID: "run-1", ClaimID: strings.Repeat("b", 64), Provenance: worktrees.ProvenanceCreated}); err != nil {
		t.Fatal(err)
	}
	argv := []string{"go", "test", "./..."}
	recorder, err := Begin(root, argv, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	moved := commit() // the checkout moves while the command waits for CPU
	recorder.RecordHead()
	if err := recorder.Finish(0, 0, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	events, err := Read(EventsPath(root))
	if err != nil || len(events) != 2 || events[0].HeadSHA != "" || events[1].HeadSHA != moved || events[1].ArgsSHA256 != ArgsDigest(argv) {
		t.Fatalf("events = %+v, err %v; moved head %s", events, err, moved)
	}
	if events[0].Cwd != "." || events[1].Cwd != "." {
		t.Fatalf("cwd at the root = %q, %q", events[0].Cwd, events[1].Cwd)
	}
	sub := filepath.Join(root, "internal", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	below, err := Begin(sub, argv, time.Now())
	if err != nil || below.event.Cwd != "internal/app" {
		t.Fatalf("cwd below the root = %q, err %v", below.event.Cwd, err)
	}
	outside, err := Begin(t.TempDir(), argv, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	outside.RecordHead()
	if outside.event.HeadSHA != "" || headSHA(t.TempDir()) != "" {
		t.Fatalf("head outside a managed repository = %q", outside.event.HeadSHA)
	}
}
