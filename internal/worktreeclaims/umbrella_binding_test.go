package worktreeclaims

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/worktreesecure"
)

func writeBindingTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadValidatedPullRequestBindingAndOpenWorkLogEffort(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	claimID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	claim := Claim{
		Version:    2,
		EffortID:   "effort",
		RunID:      "run",
		ClaimID:    claimID,
		Task:       "effort",
		Repository: "sneat-co/backstage",
	}
	writeBindingTestJSON(t, filepath.Join(dir, claimID+".json"), claim)

	dirFile, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dirFile.Close() })

	readJSON := func(_ *os.File, name string, dest any) error {
		raw, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			return readErr
		}
		return json.Unmarshal(raw, dest)
	}

	// Absent sidecar returns found=false, err=nil.
	if _, found, err := ReadValidatedPullRequestBinding(dirFile, claim, readJSON); err != nil || found {
		t.Fatalf("absent PR binding = (found=%v, err=%v), want (false, nil)", found, err)
	}

	// Valid sidecar succeeds.
	writeBindingTestJSON(t, filepath.Join(dir, claimID+PullRequestBindingSuffix), ClaimPullRequestBinding{
		Repository:  claim.Repository,
		PullRequest: 42,
		URL:         "https://github.com/sneat-co/backstage/pull/42",
		RecordedAt:  time.Now().UTC(),
	})
	got, found, err := ReadValidatedPullRequestBinding(dirFile, claim, readJSON)
	if err != nil || !found || got.PullRequest != 42 {
		t.Fatalf("valid PR binding = (%+v, found=%v, err=%v)", got, found, err)
	}

	// Mismatched repository is rejected.
	writeBindingTestJSON(t, filepath.Join(dir, claimID+PullRequestBindingSuffix), ClaimPullRequestBinding{
		Repository:  "other/repo",
		PullRequest: 42,
		URL:         "https://github.com/other/repo/pull/42",
		RecordedAt:  time.Now().UTC(),
	})
	if _, _, err := ReadValidatedPullRequestBinding(dirFile, claim, readJSON); err == nil {
		t.Fatal("mismatched repository PR binding accepted")
	}

	// Read error propagates.
	failRead := func(*os.File, string, any) error { return errors.New("boom") }
	if _, _, err := ReadValidatedPullRequestBinding(dirFile, claim, failRead); err == nil {
		t.Fatal("read error ignored")
	}

	// readValidatedClaimPullRequestBinding checks claim identity and presence.
	if err := readValidatedClaimPullRequestBinding(dirFile, claimID, failRead); err == nil {
		t.Fatal("claim read error ignored")
	}
	badClaim := claim
	badClaim.ClaimID = "other"
	writeBindingTestJSON(t, filepath.Join(dir, claimID+".json"), badClaim)
	if err := readValidatedClaimPullRequestBinding(dirFile, claimID, readJSON); err == nil {
		t.Fatal("mismatched claim id accepted")
	}
	writeBindingTestJSON(t, filepath.Join(dir, claimID+".json"), claim)
	if err := os.Remove(filepath.Join(dir, claimID+PullRequestBindingSuffix)); err != nil {
		t.Fatal(err)
	}
	if err := readValidatedClaimPullRequestBinding(dirFile, claimID, readJSON); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing sidecar err = %v, want os.ErrNotExist", err)
	}

	// OpenWorkLogEffort creates and reopens effort directory and rejects invalid segments.
	valid := func(seg string) bool { return seg != "" && seg != "." && seg != ".." }
	home := t.TempDir()
	if _, _, err := OpenWorkLogEffort(home, "..", true, valid); err == nil {
		t.Fatal("invalid effort accepted")
	}
	effortDir, effortPath, err := OpenWorkLogEffort(home, "eff-1", true, valid)
	if err != nil {
		t.Fatalf("OpenWorkLogEffort(create=true): %v", err)
	}
	_ = effortDir.Close()
	if effortPath != filepath.Join(home, "worklogs", "eff-1") {
		t.Fatalf("effortPath = %q", effortPath)
	}
	reopened, _, err := OpenWorkLogEffort(home, "eff-1", false, valid)
	if err != nil {
		t.Fatalf("OpenWorkLogEffort(create=false): %v", err)
	}
	_ = reopened.Close()
	if _, _, err := OpenWorkLogEffort(filepath.Join(home, "missing"), "eff-1", false, valid); err == nil {
		t.Fatal("missing home accepted")
	}
	// Non-directory worklogs and non-directory effort fail cleanly.
	badHome := t.TempDir()
	if err := os.WriteFile(filepath.Join(badHome, "worklogs"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenWorkLogEffort(badHome, "eff-1", false, valid); err == nil {
		t.Fatal("file worklogs accepted")
	}
	badEffortHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badEffortHome, "worklogs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badEffortHome, "worklogs", "eff-1"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenWorkLogEffort(badEffortHome, "eff-1", false, valid); err == nil {
		t.Fatal("file effort accepted")
	}
	var _ worktreesecure.ValidSegment = valid

	// WriteCreationJournal records Umbrella onto the written manifest.
	var wrote Manifest
	wtDir := t.TempDir()
	ports := Ports{
		EnsureExclude: func(string, []string, string) error { return nil },
		ReadBytesAt:   func(*os.File, string) ([]byte, error) { return nil, os.ErrNotExist },
		EncodeManifest: func(m Manifest) ([]byte, error) {
			wrote = m
			return []byte("version: 1\n"), nil
		},
		WriteBytesImmutableAt: func(*os.File, string, []byte, os.FileMode, bool) error { return nil },
		RecordOwner:           func(string, string, string, string, int) error { return nil },
		CurrentPID:            func() int { return 1234 },
	}
	if err := ports.WriteCreationJournal("eff-1", "run-1", claimID, CreationResult{
		Repository: "sneat-co/backstage", WorktreeDir: wtDir, Branch: "b", Base: "main", BaseSHA: "abc",
	}, Options{Umbrella: "github:sneat-co/backstage#845"}, time.Now().UTC()); err != nil {
		t.Fatalf("WriteCreationJournal: %v", err)
	}
	if wrote.Umbrella != "github:sneat-co/backstage#845" {
		t.Fatalf("WriteCreationJournal manifest Umbrella = %q", wrote.Umbrella)
	}
}
