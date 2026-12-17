package runlog

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/worktrees"
)

// managedRepository is a committed Git repository with a WB manifest, and its
// HEAD commit.
func managedRepository(t *testing.T) (root, head string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.email=t@example.com", "-c", "user.name=T", "commit", "-q", "--allow-empty", "-m", "one"},
	} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
	output, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	manifest := worktrees.Manifest{
		Version: 1, EffortID: "tail", EffortKind: worktrees.EffortKindFeature,
		Repository: "acme/app", Worktree: root, Branch: "tail", Base: "main",
		BaseSHA: strings.Repeat("a", 40), CreatedAt: time.Now().UTC(),
		RunID: "run-1", ClaimID: strings.Repeat("b", 64), Provenance: worktrees.ProvenanceCreated,
	}
	if err := worktrees.WriteManifest(root, manifest); err != nil {
		t.Fatal(err)
	}
	return root, strings.TrimSpace(string(output))
}

func TestRunEventsCarryTheHeadAndKeepTheLatestOutputTailPerCommand(t *testing.T) {
	t.Parallel()
	root, head := managedRepository(t)
	argv := []string{"go", "test", "./..."}
	started := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	first, err := Begin(root, argv, started)
	if err != nil {
		t.Fatal(err)
	}
	tail := first.CaptureOutput()
	_, _ = tail.Write([]byte(strings.Repeat("x", OutputTailBytes)))
	_, _ = tail.Write([]byte("FAIL\n"))
	if err := first.Finish(1, 0, 0, started.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	events, err := Read(EventsPath(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].HeadSHA != head || events[1].HeadSHA != head || events[1].ArgsSHA256 != ArgsDigest(argv) {
		t.Fatalf("events = %+v, head %s", events, head)
	}
	got, ok := ReadOutputTail(root, ArgsDigest(argv), first.OperationID)
	if !ok || len(got) != OutputTailBytes || !strings.HasSuffix(got, "FAIL\n") {
		t.Fatalf("tail = %d bytes %q..., ok = %v", len(got), got[max(len(got)-5, 0):], ok)
	}
	info, err := os.Stat(filepath.Join(root, ".wb", "local", "run", "tails"))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("tail directory = %v, %v", info, err)
	}
	file, err := os.Stat(filepath.Join(root, ".wb", "local", "run", "tails", ArgsDigest(argv)+".json"))
	if err != nil || file.Mode().Perm() != 0o600 {
		t.Fatalf("tail file = %v, %v", file, err)
	}

	second, err := Begin(root, argv, started.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = second.CaptureOutput().Write([]byte("ok\n"))
	if err := second.Finish(0, 0, 0, started.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadOutputTail(root, ArgsDigest(argv), first.OperationID); ok {
		t.Fatal("a replaced tail was reported for the earlier run")
	}
	if got, ok := ReadOutputTail(root, ArgsDigest(argv), second.OperationID); !ok || got != "ok\n" {
		t.Fatalf("latest tail = %q, %v", got, ok)
	}
}

func TestReadOutputTailRefusesWhatItCannotTrust(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	digest := ArgsDigest([]string{"go", "vet"})
	dir := filepath.Join(root, ".wb", "local", "run", "tails")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, digest+".json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][2]string{
		"not a digest":   {"../escape", "op"},
		"missing file":   {ArgsDigest([]string{"other"}), "op"},
		"malformed":      {digest, "op"},
		"another digest": {digest, "op"},
	} {
		if name == "another digest" {
			if err := os.WriteFile(filepath.Join(dir, digest+".json"), []byte(`{"operation_id":"op","args_sha256":"`+strings.Repeat("0", 64)+`","tail":"x"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got, ok := ReadOutputTail(root, args[0], args[1]); ok || got != "" {
			t.Errorf("%s: tail = %q, ok = %v", name, got, ok)
		}
	}
}

func TestFinishReportsATailThatCannotBeWritten(t *testing.T) {
	t.Parallel()
	root, _ := managedRepository(t)
	recorder, err := Begin(root, []string{"go", "build"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	recorder.CaptureOutput()
	// A file where the tail directory belongs makes the write fail after the
	// event is appended.
	if err := os.WriteFile(filepath.Join(root, ".wb", "local", "run", "tails"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recorder.Finish(0, 0, 0, time.Now()); err == nil || !strings.Contains(err.Error(), "output tail directory") {
		t.Fatalf("err = %v", err)
	}
	events, _ := Read(EventsPath(root))
	if len(events) != 2 {
		t.Fatalf("the terminal event was not kept: %+v", events)
	}
}

func TestWriteOutputTailCleansUpAFailedRename(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	digest := ArgsDigest([]string{"go", "test"})
	// A directory at the destination makes the rename fail.
	if err := os.MkdirAll(filepath.Join(runDir, "tails", digest+".json", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeOutputTail(runDir, tailRecord{OperationID: "op", ArgsSHA256: digest}); err == nil || !strings.Contains(err.Error(), "write output tail") {
		t.Fatalf("err = %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(runDir, "tails"))
	if len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
}

func TestWriteOutputTailReportsAnUnwritableDirectory(t *testing.T) {
	t.Parallel()
	runDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(runDir, "tails"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := writeOutputTail(runDir, tailRecord{ArgsSHA256: ArgsDigest(nil)}); err == nil || !strings.Contains(err.Error(), "create output tail") {
		t.Fatalf("err = %v", err)
	}
}

func TestHeadSHAIsEmptyOutsideARepository(t *testing.T) {
	t.Parallel()
	if got := headSHA(t.TempDir()); got != "" {
		t.Fatalf("head = %q", got)
	}
}

func TestFinishKeepsNoTailWhenTheEventCannotBeAppended(t *testing.T) {
	t.Parallel()
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := Recorder{OperationID: "op", Path: filepath.Join(blocker, "run", "events.jsonl")}
	recorder.CaptureOutput()
	if err := recorder.Finish(0, 0, 0, time.Now()); err == nil || !strings.Contains(err.Error(), "run event directory") {
		t.Fatalf("err = %v", err)
	}
}
