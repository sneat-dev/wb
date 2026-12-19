package quality

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseCommandDocsPendingReadsOneCommandPerLine(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "command_docs.pending")
	if err := os.WriteFile(path, []byte("# comment\n\nwb\nwb  agent   run\r\nwb task check\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ParseCommandDocsPending(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"wb": true, "wb agent run": true, "wb task check": true}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pending = %v", got)
	}
	if _, err := ParseCommandDocsPending(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a missing list parsed")
	}
}

func TestParseCommandDocsPendingRejectsForeignAndDuplicateLines(t *testing.T) {
	t.Parallel()
	_, err := ParseCommandDocsPendingBytes([]byte("wb a\ngit status\nwb a\nwbx\n"), "list")
	if err == nil {
		t.Fatal("a broken list parsed")
	}
	for _, want := range []string{"3 command docs pending-list problem(s)", `list:2: "git status" is not a wb command path`, "list:3: duplicate entry for wb a", `list:4: "wbx"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

func TestCommittedCommandDocsPendingListParses(t *testing.T) {
	t.Parallel()
	root, err := ParallelGuardModuleRoot()
	if err != nil {
		t.Fatal(err)
	}
	pending, err := ParseCommandDocsPending(filepath.Join(root, filepath.FromSlash(CommandDocsPendingPath)))
	// An empty list is the goal: every command documented.
	if err != nil {
		t.Fatalf("committed list (%d entries): %v", len(pending), err)
	}
}
