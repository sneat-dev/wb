//go:build e2e

package sessionrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// registerFakeCheckouts adds count linked checkouts to clone by writing the
// files that `git worktree add` writes, so a large fleet costs no Git process.
func registerFakeCheckouts(t *testing.T, clone, store, prefix string, count int) []string {
	t.Helper()
	checkouts := make([]string, 0, count)
	for index := range count {
		name := fmt.Sprintf("%s-%03d", prefix, index)
		checkout, admin := filepath.Join(store, name), filepath.Join(clone, ".git", "worktrees", name)
		for path, content := range map[string]string{
			filepath.Join(admin, "gitdir"):    filepath.Join(checkout, ".git") + "\n",
			filepath.Join(admin, "commondir"): "../..\n",
			filepath.Join(admin, "HEAD"):      "ref: refs/heads/" + name + "\n",
			filepath.Join(checkout, ".git"):   "gitdir: " + admin + "\n",
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		checkouts = append(checkouts, checkout)
	}
	return checkouts
}

// TestE2ESessionListStartsAtMostOneGitProcessForEachClone keeps the cost of the
// production listing tied to the number of clones. It counts processes in Git's
// own trace, because a time limit would depend on the machine.
//
//nolint:paralleltest // t.Setenv traces the Git processes of the listing.
func TestE2ESessionListStartsAtMostOneGitProcessForEachClone(t *testing.T) {
	const clones, checkoutsEach = 4, 75
	projects := t.TempDir()
	store := filepath.Join(projects, ".worktrees")
	var checkouts []string
	for index := range clones {
		name := fmt.Sprintf("app-%d", index)
		clone := filepath.Join(projects, "acme", name)
		testenv.CloneWithOrigin(t, t.TempDir(), name, clone)
		checkouts = append(checkouts, registerFakeCheckouts(t, clone, store, name, checkoutsEach)...)
	}
	directory, err := DirForWrite(projects)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := session.Register(directory, session.Record{PID: os.Getpid(), Runtime: "claude-code", StartedAt: time.Now().UTC().Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if err := worktrees.RecordCustody(checkouts[0], "effort-1", "test", worktrees.AgentIdentity{Runtime: "claude-code", PID: registered.PID}); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(".wb", "local", "worklog", "events.jsonl")
	owned, err := os.ReadFile(filepath.Join(checkouts[0], journal))
	if err != nil {
		t.Fatal(err)
	}
	for _, checkout := range checkouts[1:] {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(checkout, journal)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(checkout, journal), owned, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	trace := t.TempDir()
	t.Setenv("GIT_TRACE2_EVENT", trace)
	rows, err := NewList(DefaultListDependencies()).List(t.Context(), ListRequest{ProjectsRoot: projects}, func(warning string) { t.Errorf("unexpected warning: %s", warning) })
	t.Setenv("GIT_TRACE2_EVENT", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || len(rows[0].Worktrees) != len(checkouts) || len(rows[0].Branches) != len(checkouts) {
		t.Fatalf("rows = %d, worktrees and branches of the first = %+v; want one session with all %d checkouts", len(rows), rows, len(checkouts))
	}
	// Git writes one trace file for each process.
	files, err := os.ReadDir(trace)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 || len(files) > clones {
		t.Errorf("the listing started %d Git processes for %d clones with %d checkouts, want at most one for each clone", len(files), clones, len(checkouts))
	}
	for _, file := range files {
		raw, err := os.ReadFile(filepath.Join(trace, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(raw) {
			var event struct {
				Event string   `json:"event"`
				Argv  []string `json:"argv"`
			}
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}
			if event.Event == "start" && !strings.HasSuffix(strings.Join(event.Argv, " "), "worktree list --porcelain") {
				t.Fatalf("%v ran, want only the worktree registry read", event.Argv)
			}
		}
	}
}
