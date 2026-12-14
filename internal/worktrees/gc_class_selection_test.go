package worktrees

import (
	"context"
	"os"
	"testing"
	"time"
)

//nolint:paralleltest // the Git fixture configures isolated HOME and fake gh with t.Setenv.
func TestGCOnlyLandedKeepsLiveLandedCheckoutAndDoesNotSweep(t *testing.T) {
	fixture, result, _, _ := prepareMergedTask(t, "only-landed-live")
	installPerCommitPullRequestFixture(t, nil)
	if err := RecordCustody(result.WorktreeDir, result.Branch, "test", AgentIdentity{AgentID: "active-owner", Model: "unknown", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	TouchHeartbeat(result.WorktreeDir, "review ongoing")
	for _, apply := range []bool{false, true} {
		swept := false
		outcome, err := gcObserved(context.Background(), GCOptions{ProjectsRoot: fixture.projectsRoot, Only: CleanOnlyLanded, Apply: apply, SkipSizes: true, Now: func() time.Time { return time.Now().Add(3 * time.Hour) }}, func(phase string) {
			if phase == "sweep" {
				swept = true
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if swept || len(outcome.Entries) != 0 {
			t.Fatalf("live checkout selected: %+v sweep=%v", outcome.Entries, swept)
		}
		if _, err = os.Stat(result.WorktreeDir); err != nil {
			t.Fatalf("live checkout changed: %v", err)
		}
	}
}
