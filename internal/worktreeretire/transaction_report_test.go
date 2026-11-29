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

func savedTestReceipt(t *testing.T) Transaction {
	t.Helper()
	sha := strings.Repeat("b", 40)
	result := Transaction{Version: 1, Task: "stack-top", Repository: "acme/app", Branch: "lane", Preserve: PreserveSaved,
		SourceSHA: sha, Phase: SavedPhaseSealed, SavedLogProof: SavedLogTerminal, SavedProofRef: "refs/heads/top", SavedProofSHA: strings.Repeat("c", 40)}
	result.RetiredRef = SavedRetiredRef(time.Date(2026, 11, 29, 3, 0, 0, 0, time.FixedZone("x", 7200)), result.Task, sha)
	result.PinTagRef = "refs/tags/" + result.RetiredRef
	result.ReportPath = ReportPath(t.TempDir(), result)
	return result
}

func TestSavedRetiredRefNamesTaskDateAndTwelveHexOfTheHead(t *testing.T) {
	t.Parallel()
	got := SavedRetiredRef(time.Date(2026, 11, 29, 23, 30, 0, 0, time.FixedZone("x", -3600)), "stack-top", strings.Repeat("d", 40))
	if want := "retired/20261130-stack-top-dddddddddddd"; got != want {
		t.Fatalf("SavedRetiredRef = %q, want %q", got, want)
	}
	if SourceRef(Transaction{Preserve: PreserveSaved, RetiredRef: got}) != "refs/tags/"+got {
		t.Fatal("a saved pin must publish as a tag")
	}
}

func TestSavedReceiptRoundTripsAndKeepsTheProofRef(t *testing.T) {
	t.Parallel()
	result := savedTestReceipt(t)
	if err := WriteReport(result); err != nil {
		t.Fatal(err)
	}
	got, err := ReadReport(result.ReportPath)
	if err != nil || got.SavedProofRef != "refs/heads/top" || got.SavedProofSHA != result.SavedProofSHA || got.PinTagRef != result.PinTagRef {
		t.Fatalf("read = (%+v, %v)", got, err)
	}
	result.PinTagRef = ""
	if err := WriteReport(result); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadReport(result.ReportPath); err != nil {
		t.Fatalf("receipt without a pin tag (own-upstream proof) = %v", err)
	}
}

func TestSavedReceiptRefusesEveryInconsistency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*Transaction)
		want   string
	}{
		{"archive ref", func(r *Transaction) { r.ArchiveRef = "retired/app/x" }, "invalid saved retirement receipt"},
		{"archive sha", func(r *Transaction) { r.ArchiveSHA = strings.Repeat("e", 40) }, "invalid saved retirement receipt"},
		{"delete intent", func(r *Transaction) { r.DeleteIntentSHA = strings.Repeat("e", 40) }, "invalid saved retirement receipt"},
		{"commit intent", func(r *Transaction) { r.IntentParentSHA = strings.Repeat("e", 40) }, "invalid saved retirement receipt"},
		{"log proof missing once sealed", func(r *Transaction) { r.SavedLogProof = "" }, "does not record its Work Log proof"},
		{"local log digest without a directory", func(r *Transaction) { r.LocalLogDigest = strings.Repeat("a", 64) }, "must name both the local Work Log copy and its digest"},
		{"local log directory without a digest", func(r *Transaction) { r.LocalLogDir = "/private/copy" }, "must name both the local Work Log copy and its digest"},
		{"log proof unknown", func(r *Transaction) { r.SavedLogProof = "guess" }, "unknown Work Log proof"},
		{"proof ref", func(r *Transaction) { r.SavedProofRef = "" }, "does not record the ref that proved the save"},
		{"proof not a branch", func(r *Transaction) { r.SavedProofRef = "refs/tags/top" }, "does not record the ref that proved the save"},
		{"proof sha", func(r *Transaction) { r.SavedProofSHA = "nope" }, "does not record the ref that proved the save"},
		{"retired prefix", func(r *Transaction) { r.RetiredRef = "other/20261129-stack-top-bbbbbbbbbbbb" }, "invalid retired ref date"},
		{"retired short", func(r *Transaction) { r.RetiredRef = "retired/2026" }, "invalid retired ref date"},
		{"retired date", func(r *Transaction) { r.RetiredRef = "retired/notadate-stack-top-bbbbbbbbbbbb" }, "does not bind task and commit"},
		{"retired task", func(r *Transaction) { r.RetiredRef = "retired/20261129-other-bbbbbbbbbbbb" }, "does not bind task and commit"},
		{"pin tag", func(r *Transaction) { r.PinTagRef = "refs/tags/retired/other" }, "pin tag does not match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := savedTestReceipt(t)
			tc.mutate(&result)
			if err := WriteReport(result); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadReport(result.ReportPath); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ReadReport = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSavedReceiptAuthorizesRemovedResumeOnlyAfterTheWorkLogIsSealed(t *testing.T) {
	t.Parallel()
	result := savedTestReceipt(t)
	for _, phase := range []string{SavedPhaseSealed, "complete"} {
		result.Phase = phase
		if err := ValidateRemovedReceipt(result, result.ReportPath, result.Task, ""); err != nil {
			t.Fatalf("phase %s = %v", phase, err)
		}
	}
	for _, phase := range []string{"planned", SavedPhaseVerified, SavedPhasePinned, "original_deleted"} {
		result.Phase = phase
		if err := ValidateRemovedReceipt(result, result.ReportPath, result.Task, ""); err == nil {
			t.Fatalf("phase %s authorized a removed resume", phase)
		}
	}
}
