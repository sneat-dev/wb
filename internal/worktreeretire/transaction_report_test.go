package worktreeretire

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/worktreebranches"
)

func TestTransactionReportReadPreservesNoFollowAndReadFailures(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	result := Transaction{Version: 1, Task: "task", Repository: "acme/app", Branch: "topic", SourceSHA: sha, Phase: "committed"}
	result.RetiredRef = worktreebranches.RetiredBranchDestination(time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC), result.Branch, sha)
	result.ArchiveRef = ArchiveRef(result)
	result.ReportPath = ReportPath(root, result)
	if err := WriteReport(result); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadReport(result.ReportPath); err != nil || got.SourceSHA != sha {
		t.Fatalf("read = (%+v, %v)", got, err)
	}
	boom := errors.New("reader failed")
	if _, err := readReportWithOps(result.ReportPath, reportReadOps{stat: func(*os.File) (os.FileInfo, error) { return nil, boom }, read: io.ReadAll}); !errors.Is(err, boom) {
		t.Fatalf("stat error = %v", err)
	}
	if _, err := readReportWithOps(result.ReportPath, reportReadOps{stat: (*os.File).Stat, read: func(io.Reader) ([]byte, error) { return nil, boom }}); !errors.Is(err, boom) {
		t.Fatalf("read error = %v", err)
	}
	alias := filepath.Join(root, "alias.json")
	if err := os.Symlink(result.ReportPath, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadReport(alias); err == nil {
		t.Fatal("symlinked report was followed")
	}
}

func TestSavedReceiptRoundTripsAndRefusesAnArchiveOrAMissingProof(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("b", 40)
	got := SavedRetiredRef(time.Date(2026, 11, 29, 23, 30, 0, 0, time.FixedZone("x", -3600)), "stack-top", sha)
	if want := "retired/20261130-stack-top-bbbbbbbbbbbb"; got != want {
		t.Fatalf("SavedRetiredRef = %q, want %q", got, want)
	}
	if SourceRef(Transaction{Preserve: PreserveSaved, RetiredRef: got}) != "refs/tags/"+got {
		t.Fatal("a saved pin must publish as a tag")
	}
	for name, tc := range map[string]struct {
		mutate func(*Transaction)
		want   string
	}{
		"valid":        {func(*Transaction) {}, ""},
		"archive":      {func(r *Transaction) { r.ArchiveRef = "retired/app/x" }, "invalid saved retirement receipt"},
		"proof ref":    {func(r *Transaction) { r.SavedProofRef = "refs/tags/top" }, "invalid saved retirement receipt"},
		"proof sha":    {func(r *Transaction) { r.SavedProofSHA = "nope" }, "invalid saved retirement receipt"},
		"missing both": {func(r *Transaction) { r.SavedProofRef, r.SavedProofSHA = "", "" }, "invalid saved retirement receipt"},
	} {
		result := Transaction{Version: 1, Task: "stack-top", Repository: "acme/app", Branch: "lane", Preserve: PreserveSaved, SourceSHA: sha,
			Phase: "complete", SavedProofRef: "refs/heads/top", SavedProofSHA: strings.Repeat("c", 40)}
		tc.mutate(&result)
		result.ReportPath = ReportPath(t.TempDir(), result)
		if err := WriteReport(result); err != nil {
			t.Fatal(err)
		}
		_, err := ReadReport(result.ReportPath)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
