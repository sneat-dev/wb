//go:build e2e

package worktrees

import (
	"path/filepath"
	"strings"
	"testing"
)

// A run's first brief also binds at publication: a claim published in the
// same run with different brief bytes (one that raced past the
// PrepareOptions check) is refused by the immutable archive. It runs real
// Git, so it lives in the e2e tier.
func TestE2EPublicationRefusesADifferentBriefInARunThatArchivedOne(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	publish := func(task, brief string) error {
		worktree, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		gitTest(t, worktree, "init")
		_, err = recordWorkLogWithHooks(home, task, CreateResult{
			Repository: "acme/app", WorktreeDir: worktree, Branch: task, Base: "main", BaseSHA: strings.Repeat("a", 40),
		}, WorkLogOptions{EffortID: "shared", RunID: "run", Model: "unknown", Brief: []byte(brief)}, workLogPublicationHooks{})
		return err
	}
	if err := publish("first-claim", "brief one\n"); err != nil {
		t.Fatal(err)
	}
	if err := publish("second-claim", "brief two\n"); err == nil || !strings.Contains(err.Error(), "archive brief") {
		t.Fatalf("a different brief at publication: err = %v", err)
	}
}
