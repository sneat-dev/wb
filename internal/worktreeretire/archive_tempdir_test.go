package worktreeretire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// symlinkedTempRoot points TMPDIR at a symlink to a real directory, the shape
// of the macOS default /var/folders/... TMPDIR (/var -> /private/var). Linux
// CI has no symlinked /var, so the alias is created explicitly.
func symlinkedTempRoot(t *testing.T) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	physical := filepath.Join(root, "physical-tmp")
	if err := os.Mkdir(physical, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked-tmp")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", link)
}

// historyArchiveFixture is archiveFixture with a claimed base, so publication
// backs up source history through a bundle staged inside the temporary
// archive working directory. plant replaces the fake "git bundle create".
func historyArchiveFixture(t *testing.T, plant func(t *testing.T, bundle string)) (string, Receipt, Ports, *bool) {
	t.Helper()
	home, result, ports := archiveFixture(t)
	base := strings.Repeat("c", 40)
	readClaim := ports.ReadClaim
	ports.ReadClaim = func(home, worktree string) (Claim, error) {
		claim, err := readClaim(home, worktree)
		claim.BaseSHA = base
		return claim, err
	}
	calls := 0
	ports.RemoteSHA = func(context.Context, string, string, string) (string, error) {
		calls++
		if calls == 1 {
			return "", nil
		}
		return strings.Repeat("b", 40), nil
	}
	pushed := false
	fixtureGit := ports.Git
	ports.Git = func(ctx context.Context, dir string, args ...string) (string, error) {
		switch {
		case args[0] == "bundle" && args[1] == "create":
			plant(t, args[2])
			return "", nil
		case args[0] == "bundle" && args[1] == "list-heads":
			return result.SourceSHA + " refs/heads/preserved-source\n" + base + " refs/heads/preserved-base", nil
		case args[0] == "fsck":
			return "", nil
		case args[0] == "push":
			pushed = true
		}
		return fixtureGit(ctx, dir, args...)
	}
	return home, result, ports, &pushed
}

//nolint:paralleltest // the symlinked temporary root changes process-wide TMPDIR.
func TestPublishArchiveAcceptsSymlinkedSystemTemporaryDirectory(t *testing.T) {
	symlinkedTempRoot(t)
	home, result, ports, pushed := historyArchiveFixture(t, func(t *testing.T, bundle string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(bundle), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bundle, []byte("history"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if err := PublishArchive(context.Background(), home, "private", &result, ports); err != nil {
		t.Fatalf("archive under a symlinked TMPDIR refused: %v", err)
	}
	if !*pushed || result.Phase != "archive_published" || result.ArchiveSHA != strings.Repeat("b", 40) {
		t.Fatalf("archive not published: %+v", result)
	}
}

//nolint:paralleltest // the symlinked temporary root changes process-wide TMPDIR.
func TestPublishArchiveRefusesSymlinkPlantedBeneathResolvedTemporaryBase(t *testing.T) {
	symlinkedTempRoot(t)
	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, result, ports, pushed := historyArchiveFixture(t, func(t *testing.T, bundle string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(outside, filepath.Base(bundle)), []byte("substituted"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Dir(bundle)); err != nil {
			t.Fatal(err)
		}
	})
	err = PublishArchive(context.Background(), home, "private", &result, ports)
	if err == nil || !strings.Contains(err.Error(), "refusing symlinked secure worktree directory .git") {
		t.Fatalf("planted symlink beneath the temporary base = %v, want refusal", err)
	}
	if *pushed || result.Phase == "archive_published" || result.ArchiveSHA != "" {
		t.Fatalf("planted symlink produced a publication: %+v", result)
	}
}

//nolint:paralleltest // changes process-wide TMPDIR.
func TestPublishArchiveRefusesTemporaryBaseThatIsNotADirectory(t *testing.T) {
	home, result, ports := archiveFixture(t)
	file := filepath.Join(home, "tmp-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", file)
	err := PublishArchive(context.Background(), home, "private", &result, ports)
	if err == nil || !strings.Contains(err.Error(), "not a directory") || result.Phase == "archive_published" {
		t.Fatalf("file TMPDIR = (%+v, %v), want refusal", result, err)
	}
}
