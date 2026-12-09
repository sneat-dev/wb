package discover

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/testenv"
)

func TestReconcileTransfersResolvesLocalOnlyReposConcurrently(t *testing.T) {
	t.Parallel()
	repos := Reconcile(
		[]Repo{
			{Org: "oldco", Name: "first", Path: "/projects/oldco/first"},
			{Org: "oldco", Name: "second", Path: "/projects/oldco/second"},
		},
		[]Repo{
			{Org: "newco", Name: "first", CloneURL: "git@github.com:newco/first.git"},
			{Org: "newco", Name: "second", CloneURL: "git@github.com:newco/second.git"},
		},
	)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	done := make(chan []Repo, 1)
	go func() {
		done <- ReconcileTransfers(context.Background(), repos, func(_ context.Context, repo Repo) (CanonicalRepository, error) {
			started <- struct{}{}
			<-release
			return CanonicalRepository{
				Slug:          "newco/" + repo.Name,
				CloneURL:      "git@github.com:newco/" + repo.Name + ".git",
				DefaultBranch: "main",
			}, nil
		})
	}()
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("ReconcileTransfers did not resolve local-only repositories concurrently")
		}
	}
	close(release)
	got := <-done
	if len(got) != 2 || got[0].Slug() != "newco/first" || got[0].TransferFrom != "oldco/first" ||
		got[1].Slug() != "newco/second" || got[1].TransferFrom != "oldco/second" {
		t.Fatalf("concurrently reconciled transfers = %#v", got)
	}
}

func TestReconcileTransfersSkipsResolutionWithoutRemoteTargets(t *testing.T) {
	t.Parallel()
	repos := Reconcile(
		[]Repo{{Org: "localco", Name: "only", Path: "/projects/localco/only"}},
		nil,
	)
	got := ReconcileTransfers(context.Background(), repos, func(context.Context, Repo) (CanonicalRepository, error) {
		t.Fatal("resolve must not be called when no remote targets exist")
		return CanonicalRepository{}, nil
	})
	if len(got) != 1 || got[0].Slug() != "localco/only" {
		t.Fatalf("reconciled local-only repos = %#v", got)
	}
}

func TestReconcileTransfersFoldsOldLocalAndNewRemoteIntoOneOperation(t *testing.T) {
	t.Parallel()
	repos := Reconcile(
		[]Repo{{Org: "oldco", Name: "app", Path: "/projects/oldco/app"}},
		[]Repo{{Org: "newco", Name: "renamed", CloneURL: "git@github.com:newco/renamed.git"}},
	)
	got := ReconcileTransfers(context.Background(), repos, func(context.Context, Repo) (CanonicalRepository, error) {
		return CanonicalRepository{Slug: "newco/renamed", CloneURL: "git@github.com:newco/renamed.git", DefaultBranch: "main"}, nil
	})
	if len(got) != 1 || got[0].Slug() != "newco/renamed" || got[0].TransferFrom != "oldco/app" ||
		got[0].Path != "/projects/oldco/app" || !got[0].Local || !got[0].Remote || got[0].DefaultBranch != "main" {
		t.Fatalf("reconciled transfer = %#v", got)
	}
}

func TestReconcileTransfersFoldsAnExistingDestinationClone(t *testing.T) {
	t.Parallel()
	repos := Reconcile(
		[]Repo{
			{Org: "oldco", Name: "app", Path: "/projects/oldco/app"},
			{Org: "newco", Name: "renamed", Path: "/projects/newco/renamed"},
		},
		[]Repo{{Org: "newco", Name: "renamed", CloneURL: "git@github.com:newco/renamed.git"}},
	)
	got := ReconcileTransfers(context.Background(), repos, func(_ context.Context, repo Repo) (CanonicalRepository, error) {
		if repo.Slug() == "oldco/app" {
			return CanonicalRepository{Slug: "newco/renamed", CloneURL: "git@github.com:newco/renamed.git", DefaultBranch: "main"}, nil
		}
		return CanonicalRepository{Slug: repo.Slug()}, nil
	})
	if len(got) != 1 || got[0].TransferFrom != "oldco/app" || got[0].Path != "/projects/oldco/app" {
		t.Fatalf("reconciled duplicate destination = %#v", got)
	}
}

// installFakeGhRepoView writes a fake `gh` on PATH that answers `gh repo view
// <slug> --json isArchived --jq .isArchived` with the given stdout, or fails
// the invocation entirely when ok is false — simulating GitHub being
// unreachable, unauthenticated, or rate-limited.
func installFakeGhRepoView(t *testing.T, wantSlug, stdout string, ok bool) {
	t.Helper()
	binDir := t.TempDir()
	script := filepath.Join(binDir, "gh")
	exit := "0"
	if !ok {
		exit = "1"
	}
	content := "#!/bin/sh\nset -eu\n" +
		"if [ \"$1 $2 $3 $4 $5 $6 $7\" != \"repo view " + wantSlug + " --json isArchived --jq .isArchived\" ]; then\n" +
		"  echo \"unexpected gh command: $*\" >&2\n  exit 2\nfi\n" +
		"printf '%s\\n' '" + stdout + "'\nexit " + exit + "\n"
	if err := testenv.WriteExecutableFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestIsArchivedTrue(t *testing.T) {
	installFakeGhRepoView(t, "acme/widgets", "true", true)
	archived, err := IsArchived("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if !archived {
		t.Error("IsArchived() = false, want true")
	}
}

func TestIsArchivedFalse(t *testing.T) {
	installFakeGhRepoView(t, "acme/widgets", "false", true)
	archived, err := IsArchived("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if archived {
		t.Error("IsArchived() = true, want false")
	}
}

func TestIsArchivedFailsClosedOnGhError(t *testing.T) {
	installFakeGhRepoView(t, "acme/widgets", "", false)
	if _, err := IsArchived("acme/widgets"); err == nil {
		t.Fatal("IsArchived() with a failing gh returned no error")
	}
}

func TestReconcile(t *testing.T) {
	t.Parallel()
	local := []Repo{
		{Org: "sneat-dev", Name: "wb", Path: "/p/sneat-dev/wb"},
		{Org: "dalgo", Name: "only-local", Path: "/p/dalgo/only-local"},
	}
	remote := []Repo{
		{Org: "sneat-dev", Name: "wb", CloneURL: "git@gh:sneat-dev/wb.git", Archived: false},
		{Org: "sneat-dev", Name: "only-remote", CloneURL: "git@gh:sneat-dev/only-remote.git", Archived: true},
		{Org: "dalgo", Name: "only-local", CloneURL: "git@gh:dalgo/only-local.git", IsFork: true},
	}
	got := Reconcile(local, remote)
	if len(got) != 3 {
		t.Fatalf("got %d repos, want 3", len(got))
	}
	by := map[string]Repo{}
	for _, r := range got {
		by[r.Slug()] = r
	}

	wb := by["sneat-dev/wb"]
	if !wb.Local || !wb.Remote {
		t.Errorf("workbench should be both local and remote: %+v", wb)
	}
	if wb.Path == "" || wb.CloneURL == "" {
		t.Errorf("workbench should keep local path and gain clone url: %+v", wb)
	}

	ol := by["dalgo/only-local"]
	if !ol.Local || !ol.Remote {
		t.Errorf("only-local flags wrong: %+v", ol)
	}
	if !ol.IsFork {
		t.Errorf("only-local should inherit IsFork from remote: %+v", ol)
	}

	or := by["sneat-dev/only-remote"]
	if or.Local || !or.Remote || !or.Archived {
		t.Errorf("only-remote flags wrong: %+v", or)
	}
}

func TestReconcileSortedDeterministic(t *testing.T) {
	t.Parallel()
	got := Reconcile([]Repo{{Org: "z", Name: "b"}, {Org: "a", Name: "a"}}, nil)
	if got[0].Slug() != "a/a" || got[1].Slug() != "z/b" {
		t.Errorf("not sorted by slug: %v", got)
	}
}

func TestScanLocalExcludesLinkedWorktrees(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	organization := filepath.Join(projectsRoot, "acme")
	canonical := filepath.Join(organization, "widgets")
	worktree := filepath.Join(organization, "widgets-feature")
	for _, directory := range []string{filepath.Join(canonical, ".git"), worktree} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: ../widgets/.git/worktrees/widgets-feature\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repositories, err := ScanLocal(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	if len(repositories) != 1 || repositories[0].Slug() != "acme/widgets" {
		t.Fatalf("ScanLocal() = %+v, want only canonical acme/widgets", repositories)
	}
}
