//go:build e2e

package cockpitoptions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/cockpit"
	cockpitfleet "github.com/sneat-dev/wb/internal/cockpit/fleet"
	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/wbconfig"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// recordedPull is the one pull request recorded on the machine of these tests.
type recordedPull struct{}

func (recordedPull) PullRequests(context.Context) ([]worktrees.RegisteredPullRequestBinding, error) {
	return []worktrees.RegisteredPullRequestBinding{{Task: "t", Repository: "acme/app", PullRequest: 5, URL: "https://github.com/acme/app/pull/5"}}, nil
}

// lockedLog is a log the daemon's goroutines write while the test reads it.
type lockedLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lockedLog) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(line)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// launchdPATH gives the test the PATH launchd gives the daemon. Where a system
// directory holds a gh of its own (a Linux package), it is an empty directory
// instead: git is then missing too, which these tests do not need.
func launchdPATH(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", "/usr/bin:/bin")
	if _, err := exec.LookPath("gh"); err == nil {
		t.Setenv("PATH", t.TempDir())
	}
}

// servedFleet is the fleet document as a client of the daemon receives it.
func servedFleet(t *testing.T, snapshotter *cockpitfleet.Snapshotter) (document cockpitfleet.Document) {
	t.Helper()
	recorder := httptest.NewRecorder()
	cockpit.ServePayload(recorder, httptest.NewRequest(http.MethodGet, "/", nil), snapshotter.Payload())
	if err := json.Unmarshal(recorder.Body.Bytes(), &document); err != nil {
		t.Fatalf("the served document: %v: %s", err, recorder.Body)
	}
	return document
}

// daemonOptions is the daemon's own options on a machine with nothing configured,
// with find as its lookup of gh.
func daemonOptions(t *testing.T, find func() (string, error), logs io.Writer) cockpitfleet.Options {
	t.Helper()
	absent := filepath.Join(t.TempDir(), "absent.yaml")
	deps := DefaultDependencies(absent, testError)
	deps.Hostname = func() (string, error) { return "mac", nil }
	deps.FindGH = find
	return Options(Request{ProjectsRoot: t.TempDir(), Home: t.TempDir(), ConfigPath: absent, Config: wbconfig.DefaultCockpitConfig(), Logs: logs}, deps)
}

// installFakeGH puts into directory a gh that answers every read with a merged
// pull request.
func installFakeGH(t *testing.T, directory string) {
	t.Helper()
	script := "#!/bin/sh\n" + `printf 'HTTP/2.0 200 OK\n\n{"number":5,"state":"closed","merged":true,"head":{"sha":"abc"},"base":{"ref":"main"}}'` + "\n"
	if err := testenv.WriteExecutableFile(filepath.Join(directory, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// startedDaemon is the fleet snapshotter with the daemon's own options, which
// looks for gh in directories, refreshed until its document satisfies until.
func startedDaemon(t *testing.T, directories []string, logs *lockedLog, until func(cockpitfleet.Document) bool) cockpitfleet.Document {
	t.Helper()
	options := daemonOptions(t, func() (string, error) { return githubobserver.FindExecutable(directories) }, logs)
	options.Collectors.PullRequests = recordedPull{}
	snapshotter := cockpitfleet.New(options)
	if err := snapshotter.Refresh(t.Context()); err != nil {
		t.Logf("refresh: %v", err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		document := servedFleet(t, snapshotter)
		if until(document) {
			return document
		}
		if time.Now().After(deadline) {
			t.Fatalf("the document never came to the expected state: %+v\nlog: %s", document, logs)
		}
	}
}

//nolint:paralleltest // PATH is process-wide; this test gives itself the daemon's.
func TestE2EADaemonStartedByLaunchdReadsPullRequestsWithAnInstalledGH(t *testing.T) {
	launchdPATH(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	installed := t.TempDir()
	installFakeGH(t, installed)
	logs := &lockedLog{}
	document := startedDaemon(t, []string{t.TempDir(), installed}, logs, func(document cockpitfleet.Document) bool {
		return len(document.PullRequests) == 1 && document.PullRequests[0].State != ""
	})
	if pull := document.PullRequests[0]; pull.State != "merged" || pull.CheckedAt.IsZero() || document.PullRequestsReason != "" {
		t.Fatalf("pull request %+v, reason %q; want it merged and no reason", pull, document.PullRequestsReason)
	}
	if strings.Contains(logs.String(), "pull request") {
		t.Errorf("a pull request that was read is in the log: %s", logs)
	}
}

//nolint:paralleltest // PATH is process-wide; this test gives itself the daemon's.
func TestE2EADaemonWithNoGHSaysSoInItsDocumentAndLog(t *testing.T) {
	launchdPATH(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	logs := &lockedLog{}
	document := startedDaemon(t, []string{t.TempDir()}, logs, func(document cockpitfleet.Document) bool {
		return document.PullRequestsReason == cockpitfleet.PullRequestsGHNotFound
	})
	if len(document.PullRequests) != 1 || document.PullRequests[0].State != "" {
		t.Fatalf("pull requests = %+v, want one of unknown state", document.PullRequests)
	}
	for deadline := time.Now().Add(20 * time.Second); strings.Count(logs.String(), githubobserver.ErrGHNotFound.Error()) != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("log = %q, want the cause once", logs)
		}
	}
}

// TestE2EGHInstalledAfterTheDaemonStartedIsUsedWithoutARestart asks the running
// daemon's own observer before and after gh is installed in a directory that is
// not on PATH, and shows that the lookup ends once it has succeeded.
//
//nolint:paralleltest // PATH is process-wide; this test gives itself the daemon's.
func TestE2EGHInstalledAfterTheDaemonStartedIsUsedWithoutARestart(t *testing.T) {
	launchdPATH(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	directory, lookups := t.TempDir(), 0
	logs := &lockedLog{}
	observer := daemonOptions(t, func() (string, error) {
		lookups++
		return githubobserver.FindExecutable([]string{directory})
	}, logs).PullRequests
	pull := worktrees.RegisteredPullRequestBinding{Task: "t", Repository: "acme/app", PullRequest: 5}
	for range 2 {
		if outcome, err := observer.Evaluate(t.Context(), pull); err != nil || !errors.Is(outcome.Snapshot.Err, githubobserver.ErrGHNotFound) {
			t.Fatalf("a read with no gh = %v, %v; want ErrGHNotFound", outcome.Snapshot.Err, err)
		}
	}
	installFakeGH(t, directory)
	before := lookups
	for range 3 {
		if outcome, err := observer.Evaluate(t.Context(), pull); err != nil || !outcome.Snapshot.Merged {
			t.Fatalf("a read after gh was installed = %+v, %v; want the merged pull request", outcome.Snapshot, err)
		}
	}
	if before < 2 || lookups != before+1 {
		t.Errorf("%d lookups with no gh and %d after it was installed, want one for each read and then one more in all", before, lookups-before)
	}
	if strings.Contains(logs.String(), "gh") {
		t.Errorf("a failed lookup is in the log: %s", logs)
	}
}

// TestE2ETheDaemonLooksForGHWhereItIsInstalled pins the lookup the daemon starts
// with, without depending on what this machine has installed.
//
//nolint:paralleltest // PATH is process-wide; this test gives itself the daemon's.
func TestE2ETheDaemonLooksForGHWhereItIsInstalled(t *testing.T) {
	launchdPATH(t)
	want, wantErr := githubobserver.FindExecutable(githubobserver.InstallDirectories())
	got, err := DefaultDependencies("", testError).FindGH()
	if got != want || (err == nil) != (wantErr == nil) || (err != nil && !errors.Is(err, githubobserver.ErrGHNotFound)) {
		t.Fatalf("FindGH = %q, %v; want %q, %v", got, err, want, wantErr)
	}
}
