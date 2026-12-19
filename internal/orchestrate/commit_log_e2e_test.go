//go:build e2e

package orchestrate

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/testenv"
)

// signedCommit writes a commit of the base tree with message and parents
// carrying a gpgsig header, as a signing commit would, and returns it.
func (repo *laneGateRepo) signedCommit(message string, parents ...string) string {
	repo.t.Helper()
	var object strings.Builder
	object.WriteString("tree " + strings.TrimSpace(hermeticGit(repo.t, repo.work, "rev-parse", repo.base+"^{tree}")) + "\n")
	for _, parent := range parents {
		object.WriteString("parent " + parent + "\n")
	}
	object.WriteString("author WB Test <wb@example.test> 1700000000 +0000\ncommitter WB Test <wb@example.test> 1700000000 +0000\n")
	object.WriteString("gpgsig -----BEGIN PGP SIGNATURE-----\n \n c3R1Yg==\n -----END PGP SIGNATURE-----\n\n")
	object.WriteString(message)
	file := filepath.Join(repo.t.TempDir(), "commit")
	if err := os.WriteFile(file, []byte(object.String()), 0o644); err != nil {
		repo.t.Fatal(err)
	}
	return strings.TrimSpace(hermeticGit(repo.t, repo.work, "hash-object", "-t", "commit", "-w", file))
}

// Astra M44: with log.showSignature=true git prints each signed commit's
// signature check ahead of its record. No reader of lane identity or commit
// messages reads that output: each reads exactly what it reads with
// signatures not shown.
func TestE2ELaneIdentityReadersIgnoreSignedHistory(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the signing program stub is a POSIX shell script")
	}
	repo := newLaneGateRepo(t)
	fixture := newIdentityFixtureOf(t, repo, repo.signedCommit)
	want := fixture.identity(t)
	program := filepath.Join(t.TempDir(), "gpg")
	if err := testenv.WriteExecutableFile(program, []byte("#!/bin/sh\necho 'gpg: stub signature check' >&2\necho 'Good signature, really' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gateGit(t, repo.work, "config", "gpg.program", program)
	gateGit(t, repo.work, "config", "log.showSignature", "true")
	// The configuration takes effect: git prints the stub's check.
	if shown := gateGit(t, repo.work, "log", "-1", "--format=%H", fixture.merge); !strings.Contains(shown, "gpg: stub signature check") {
		t.Fatalf("log.showSignature printed no signature check: %q", shown)
	}
	if got := fixture.identity(t); got != want {
		t.Fatalf("log.showSignature=true reads\n%s\nwant\n%s", got, want)
	}
	// wb history line traces a line through signed history too.
	gateGit(t, repo.work, "push", "--quiet", "origin", fixture.merge+":refs/heads/main")
	ctx := context.Background()
	result, err := HistoryLine(ctx, HistoryLineOptions{Location: "a.txt:1", Ref: "main", Worktree: repo.work})
	if err != nil || result.Finding != HistoryLineNoLane {
		t.Fatalf("history line on signed history: %+v %v", result, err)
	}
}
