package agents

import "testing"

// A run reports the sha256 of its exact task, the brief digest `wb brief
// checks` takes, so a dispatch into an existing worktree can be traced to
// its brief's checks without touching the worktree's creation brief.
func TestRunStatusReportsTheTaskDigest(t *testing.T) {
	t.Parallel()
	digest, _ := TaskIdentity("the task")
	if result := (Store{Root: t.TempDir()}).Render(Record{AgentID: IDPrefix + "x", State: StateCompleted, TaskSHA256: digest}); result.TaskSHA256 != digest {
		t.Fatalf("task_sha256 = %q", result.TaskSHA256)
	}
}
