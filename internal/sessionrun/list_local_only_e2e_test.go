//go:build e2e

package sessionrun

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/session"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// TestE2ESessionListAttributesWorktreesWithoutContactingTheRemote runs the
// production composition against real Git. The remote's upload-pack program is
// a tripwire: every fetch, pull or ls-remote from origin has to start it.
func TestE2ESessionListAttributesWorktreesWithoutContactingTheRemote(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	clone := filepath.Join(projects, "acme", "app")
	testenv.CloneWithOrigin(t, t.TempDir(), "app", clone)
	checkout := filepath.Join(projects, ".worktrees", "task-1", "acme", "app")
	testenv.Git(t, clone, "worktree", "add", "-b", "feature/task-1", checkout)

	contacted := filepath.Join(t.TempDir(), "contacted")
	tripwire := filepath.Join(t.TempDir(), "upload-pack")
	if err := testenv.WriteExecutableFile(tripwire, []byte("#!/bin/sh\n: > '"+contacted+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	testenv.Git(t, clone, "config", "remote.origin.uploadpack", tripwire)

	directory, err := DirForWrite(projects)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := session.Register(directory, session.Record{PID: os.Getpid(), Runtime: "codex", StartedAt: time.Now().UTC().Add(-time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if err := worktrees.RecordCustody(checkout, "effort-1", "test", worktrees.AgentIdentity{Runtime: "codex", PID: registered.PID}); err != nil {
		t.Fatal(err)
	}

	// Without its exclude rule, a reader that repairs it would change the clone.
	exclude := filepath.Join(clone, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before := testenv.SnapshotTrees(t, projects)

	rows, err := NewList(DefaultListDependencies()).List(t.Context(), ListRequest{ProjectsRoot: projects}, func(warning string) { t.Errorf("unexpected warning: %s", warning) })
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !reflect.DeepEqual(rows[0].Efforts, []string{"effort-1"}) ||
		!reflect.DeepEqual(rows[0].Worktrees, []string{checkout}) || !reflect.DeepEqual(rows[0].Branches, []string{"feature/task-1"}) {
		t.Fatalf("rows = %+v, want the registered session with its effort, worktree and branch", rows)
	}
	if after := testenv.SnapshotTrees(t, projects); !reflect.DeepEqual(after, before) {
		t.Fatal("session list changed files below the projects root")
	}
	if _, err := os.Stat(contacted); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("session list contacted the remote: %v", err)
	}
	// Positive control: the tripwire does record a remote command.
	if err := exec.Command("git", "-C", clone, "ls-remote", "origin").Run(); err == nil {
		t.Fatal("the tripwire remote answered ls-remote")
	}
	if _, err := os.Stat(contacted); err != nil {
		t.Fatalf("the tripwire missed a real ls-remote: %v", err)
	}
}
