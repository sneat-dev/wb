package worktreeretire

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandoffHoldsAreBoundToReceiptBytes(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	check := func(count int, fail bool) {
		t.Helper()
		holds, err := Handoffs(home)
		if (err != nil) != fail || len(holds) != count {
			t.Fatal(holds, err)
		}
	}
	check(0, false)
	sha := strings.Repeat("a", 40)
	tr := Transaction{Version: 1, Task: "task", Repository: "acme/app", Branch: "seed", RemoteOutcome: "handed_off", SourceSHA: sha, SavedProofSHA: sha, SavedProofRef: "refs/heads/seed", Preserve: "saved", ReportPath: filepath.Join(home, "reports", "worktree-retire", "task", "acme-app.saved-run.json")}
	if err := WriteReport(tr); err != nil {
		t.Fatal(err)
	}
	check(1, false)
	snap, err := ReadReportSnapshot(tr.ReportPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := HandoffReleased(home, snap, true); err != nil {
		t.Fatal(err)
	}
	check(0, false)
	tr.RemoteOwner = "another"
	if err := WriteReport(tr); err != nil {
		t.Fatal(err)
	}
	check(1, false)
	if err := os.WriteFile(filepath.Join(home, "reports", "saved-handoffs", snap.SHA256+".json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := HandoffReleased(home, snap, false); err == nil {
		t.Fatal("corrupt release")
	}
	if err := os.WriteFile(tr.ReportPath, snap.Bytes, 0600); err != nil {
		t.Fatal(err)
	}
	check(0, true)
	if err := os.WriteFile(tr.ReportPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(0, true)
	home = "invalid\x00"
	check(0, true)
	if _, err := HandoffReleased(home, snap, true); err == nil {
		t.Fatal("invalid home")
	}
}
