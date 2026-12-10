package runenv

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runqueue"
)

func TestWithCCISetsDefaultsAndWorktreeMetadataWithoutDerivingPrincipalFromWorktree(t *testing.T) {
	t.Parallel()
	base := []string{"PATH=/bin", "KEEP=1"}
	original := append([]string(nil), base...)

	first := WithCCI(base, "/projects", "/projects/.worktrees/task-a/repo", "session:wbs-123")
	second := WithCCI(base, "/projects", "/projects/.worktrees/task-b/repo", "session:wbs-123")

	wantDir := filepath.Join("/projects", ".wb", "cci")
	if got := runqueue.LookupEnv(first, "WB_CCI_DIR"); got != wantDir {
		t.Fatalf("first WB_CCI_DIR = %q, want %q", got, wantDir)
	}
	if got := runqueue.LookupEnv(first, "WB_CCI_PRINCIPAL"); got != "session:wbs-123" {
		t.Fatalf("first WB_CCI_PRINCIPAL = %q, want session:wbs-123", got)
	}
	if got := runqueue.LookupEnv(first, "WB_WORKTREE"); got != "/projects/.worktrees/task-a/repo" {
		t.Fatalf("first WB_WORKTREE = %q", got)
	}
	if got := runqueue.LookupEnv(second, "WB_CCI_DIR"); got != wantDir {
		t.Fatalf("second WB_CCI_DIR = %q, want %q", got, wantDir)
	}
	if got := runqueue.LookupEnv(second, "WB_CCI_PRINCIPAL"); got != runqueue.LookupEnv(first, "WB_CCI_PRINCIPAL") {
		t.Fatalf("principal changed across worktrees: first=%q second=%q", runqueue.LookupEnv(first, "WB_CCI_PRINCIPAL"), got)
	}
	if got := runqueue.LookupEnv(second, "WB_WORKTREE"); got != "/projects/.worktrees/task-b/repo" {
		t.Fatalf("second WB_WORKTREE = %q", got)
	}
	if !reflect.DeepEqual(base, original) {
		t.Fatalf("base mutated: %v", base)
	}
	first[0] = "changed"
	if base[0] != "PATH=/bin" {
		t.Fatalf("output aliases base: %v", base)
	}
}

func TestWithCCIPreservesCallerOverridesAndReplacesEmptyEntries(t *testing.T) {
	t.Parallel()
	preserved := WithCCI(
		[]string{"PATH=/bin", "WB_CCI_DIR=/caller/cci", "WB_CCI_PRINCIPAL=caller-id", "WB_WORKTREE=/caller/wt"},
		"/projects",
		"/projects/.worktrees/task/repo",
		"resolved-principal",
	)
	if got := runqueue.LookupEnv(preserved, "WB_CCI_DIR"); got != "/caller/cci" {
		t.Fatalf("caller WB_CCI_DIR overridden: %q", got)
	}
	if got := runqueue.LookupEnv(preserved, "WB_CCI_PRINCIPAL"); got != "caller-id" {
		t.Fatalf("caller WB_CCI_PRINCIPAL overridden: %q", got)
	}
	if got := runqueue.LookupEnv(preserved, "WB_WORKTREE"); got != "/caller/wt" {
		t.Fatalf("caller WB_WORKTREE overridden: %q", got)
	}

	replaced := WithCCI(
		[]string{"PATH=/bin", "WB_CCI_DIR=", "WB_CCI_PRINCIPAL=  ", "WB_WORKTREE="},
		"/projects",
		"/projects/.worktrees/task/repo",
		"resolved-principal",
	)
	joined := strings.Join(replaced, "\n")
	wantDir := filepath.Join("/projects", ".wb", "cci")
	if got := runqueue.LookupEnv(replaced, "WB_CCI_DIR"); got != wantDir || strings.Count(joined, "WB_CCI_DIR=") != 1 {
		t.Fatalf("empty WB_CCI_DIR not replaced cleanly: %v", replaced)
	}
	if got := runqueue.LookupEnv(replaced, "WB_CCI_PRINCIPAL"); got != "resolved-principal" || strings.Count(joined, "WB_CCI_PRINCIPAL=") != 1 {
		t.Fatalf("empty WB_CCI_PRINCIPAL not replaced cleanly: %v", replaced)
	}
	if got := runqueue.LookupEnv(replaced, "WB_WORKTREE"); got != "/projects/.worktrees/task/repo" || strings.Count(joined, "WB_WORKTREE=") != 1 {
		t.Fatalf("empty WB_WORKTREE not replaced cleanly: %v", replaced)
	}
}

func TestWithCCIOmitsEmptyInputsWithoutDerivingPrincipalFromWorktree(t *testing.T) {
	t.Parallel()
	onlyWorktree := WithCCI([]string{"PATH=/bin"}, "", "/projects/.worktrees/task/repo", "")
	if got := runqueue.LookupEnv(onlyWorktree, "WB_CCI_DIR"); got != "" {
		t.Fatalf("unexpected WB_CCI_DIR for empty projectsRoot: %q", got)
	}
	if got := runqueue.LookupEnv(onlyWorktree, "WB_CCI_PRINCIPAL"); got != "" {
		t.Fatalf("unexpected WB_CCI_PRINCIPAL derived from worktree: %q", got)
	}
	if got := runqueue.LookupEnv(onlyWorktree, "WB_WORKTREE"); got != "/projects/.worktrees/task/repo" {
		t.Fatalf("WB_WORKTREE = %q", got)
	}

	none := WithCCI([]string{"PATH=/bin"}, "  ", "", "")
	if !reflect.DeepEqual(none, []string{"PATH=/bin"}) {
		t.Fatalf("unexpected additions for empty inputs: %v", none)
	}
}
