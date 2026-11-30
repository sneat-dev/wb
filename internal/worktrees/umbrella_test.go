package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreeretire"
)

func writeUmbrellaTestJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func makeUmbrellaTestClaim(t *testing.T, projectsRoot, task, repo, branch, umbrellaRef string, recordedAt time.Time) workLogClaim {
	t.Helper()
	return makeUmbrellaTestClaimInEffortRun(t, projectsRoot, task, task, "run-1", repo, branch, umbrellaRef, recordedAt)
}

func makeUmbrellaTestClaimInEffortRun(t *testing.T, projectsRoot, effortID, task, runID, repo, branch, umbrellaRef string, recordedAt time.Time) workLogClaim {
	t.Helper()
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	wtDir := filepath.Join(projectsRoot, ".worktrees", task, repo)
	baseSHA := strings.Repeat("a", 40)
	claimID := worktreeclaims.WorkLogClaimID(effortID, worktreeclaims.CreationResult{
		Repository:  repo,
		WorktreeDir: wtDir,
		Branch:      branch,
		Base:        "main",
		BaseSHA:     baseSHA,
	})
	claim := workLogClaim{
		Version:         2,
		EffortID:        effortID,
		RunID:           runID,
		ClaimID:         claimID,
		Task:            task,
		Repository:      repo,
		Worktree:        wtDir,
		Branch:          branch,
		Base:            "main",
		BaseSHA:         baseSHA,
		Lifecycle:       "active",
		RecordedAt:      recordedAt,
		Umbrella:        umbrellaRef,
		Model:           "unknown",
		ModelProvenance: modelProvenanceUnknown,
	}
	claimsDir := filepath.Join(home, "worklogs", effortID, "runs", runID, "claims")
	writeUmbrellaTestJSON(t, filepath.Join(claimsDir, claimID+".json"), claim)
	return claim
}

func TestSetTaskUmbrellaWritesSingleEffortFileAndSupersedesClaimField(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()

	c1 := makeUmbrellaTestClaim(t, projectsRoot, "cross-task", "sneat-co/backstage", "cross-task", "github:sneat-co/backstage#1", now)
	c2 := makeUmbrellaTestClaim(t, projectsRoot, "cross-task", "trakhimenok/workbench", "cross-task", "", now.Add(time.Second))

	// Legacy claim.Umbrella is used before umbrella.json exists.
	if got := UmbrellaForTask(projectsRoot, "cross-task"); got != "github:sneat-co/backstage#1" {
		t.Fatalf("legacy UmbrellaForTask = %q", got)
	}

	// Set writes ONE authoritative worklogs/<effort>/umbrella.json file.
	ref := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#845"}
	res, err := SetTaskUmbrella(context.Background(), projectsRoot, "cross-task", ref)
	if err != nil {
		t.Fatalf("SetTaskUmbrella: %v", err)
	}
	if res.Task != "cross-task" || res.Umbrella != "github:sneat-co/backstage#845" || res.Claims != 2 || len(res.Repositories) != 2 {
		t.Fatalf("unexpected SetUmbrellaResult: %+v", res)
	}

	// Verify single effort file schema and absence of per-claim .umbrella.json sidecars.
	effortFile := filepath.Join(home, "worklogs", "cross-task", effortUmbrellaFileName)
	raw, err := os.ReadFile(effortFile)
	if err != nil {
		t.Fatalf("read effort umbrella.json: %v", err)
	}
	var doc EffortUmbrella
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode effort umbrella.json: %v", err)
	}
	if doc.Version != 1 || doc.Ref != ref.String() || doc.SetAt.IsZero() || doc.SetBy == "" {
		t.Fatalf("unexpected EffortUmbrella doc: %+v", doc)
	}
	claimsDir := filepath.Join(home, "worklogs", "cross-task", "runs", "run-1", "claims")
	entries, err := os.ReadDir(claimsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".umbrella.json") || strings.HasSuffix(entry.Name(), ".landed.json") {
			t.Fatalf("unexpected legacy sidecar %q", entry.Name())
		}
	}

	// Once umbrella.json exists, legacy claim.Umbrella (#1) is NEVER consulted.
	if got := UmbrellaForTask(projectsRoot, "cross-task"); got != ref.String() {
		t.Fatalf("UmbrellaForTask = %q, want %q", got, ref.String())
	}
	if oldMembers, err := UmbrellaMembers(projectsRoot, umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#1"}); err != nil || len(oldMembers) != 0 {
		t.Fatalf("old claim.Umbrella still matched after umbrella.json existed: (%+v, %v)", oldMembers, err)
	}
	members, err := UmbrellaMembers(projectsRoot, ref)
	if err != nil || len(members) != 2 {
		t.Fatalf("UmbrellaMembers = (%+v, %v), want 2 members", members, err)
	}
	for _, m := range members {
		if m.ReadyToClose {
			t.Fatalf("local UmbrellaMembers must never set ReadyToClose=true: %+v", m)
		}
	}

	// UmbrellaForPullRequest resolves explicit PR binding, cleaned task, and unbound same-repo branch.
	writeUmbrellaTestJSON(t, filepath.Join(claimsDir, c1.ClaimID+worktreeclaims.PullRequestBindingSuffix), worktreeclaims.ClaimPullRequestBinding{
		Repository: c1.Repository, PullRequest: 846,
		URL:        "https://github.com/sneat-co/backstage/pull/846",
		RecordedAt: now,
	})
	if gotRef, gotTask, ok := UmbrellaForPullRequest(projectsRoot, c1.Repository, 846, c1.Repository, "other", nil); !ok || gotRef != ref || gotTask != "cross-task" {
		t.Fatalf("UmbrellaForPullRequest(explicit) = (%+v, %q, %v)", gotRef, gotTask, ok)
	}
	if gotRef, gotTask, ok := UmbrellaForPullRequest(projectsRoot, c2.Repository, 77, c2.Repository, "other", []string{"cross-task"}); !ok || gotRef != ref || gotTask != "cross-task" {
		t.Fatalf("UmbrellaForPullRequest(cleanedTask) = (%+v, %q, %v)", gotRef, gotTask, ok)
	}
	if gotRef, gotTask, ok := UmbrellaForPullRequest(projectsRoot, c2.Repository, 99, c2.Repository, c2.Branch, nil); !ok || gotRef != ref || gotTask != "cross-task" {
		t.Fatalf("UmbrellaForPullRequest(branch) = (%+v, %q, %v)", gotRef, gotTask, ok)
	}
	// Fork head repo does NOT match branch fallback.
	if _, _, ok := UmbrellaForPullRequest(projectsRoot, c2.Repository, 99, "fork/workbench", c2.Branch, nil); ok {
		t.Fatal("fork PR matched branch fallback")
	}

	// Terminal and cleanup records populate HeadSHA and informational State.
	finalSHA := strings.Repeat("b", 40)
	term := workLogTerminalRecord{Claim: c1, FinalCommit: finalSHA, Disposition: "retired", SealedAt: now.Add(2 * time.Second)}
	term.Lifecycle = "terminal"
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "cross-task", "runs", "run-1", "terminals", c1.ClaimID+".json"), term)
	cleanSHA := strings.Repeat("c", 40)
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "cross-task", "runs", "run-1", "cleanups", c2.ClaimID+".json"), workLogCleanupRecord{
		ClaimID: c2.ClaimID, FinalCommit: cleanSHA, CleanedAt: now.Add(2 * time.Second),
	})
	gotUmb, taskMembers, err := TaskUmbrellaMembers(projectsRoot, "cross-task")
	if err != nil || gotUmb != ref.String() || len(taskMembers) != 2 {
		t.Fatalf("TaskUmbrellaMembers = (%q, %+v, %v)", gotUmb, taskMembers, err)
	}
	if taskMembers[0].HeadSHA != finalSHA || taskMembers[0].State != "retired" || taskMembers[0].PullRequest != 846 {
		t.Fatalf("member 0 = %+v", taskMembers[0])
	}
	if taskMembers[1].HeadSHA != cleanSHA || taskMembers[1].State != "active" {
		t.Fatalf("member 1 = %+v", taskMembers[1])
	}
}

func TestUmbrellaRepeatedClaimIDsAcrossRunsNeverHideActiveClaim(t *testing.T) {
	t.Parallel()
	// Round-2 Finding #2 regression:
	// Run 1 hands off C -> S and archives S; Run 2 recreates the same task/branch/base
	// producing an active claim with the SAME ClaimID C. Run 1's handoff MUST NOT
	// supersede Run 2's active C.
	projectsRoot := t.TempDir()
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)
	sha1 := strings.Repeat("1", 40)

	cRun1 := makeUmbrellaTestClaimInEffortRun(t, projectsRoot, "repeat-eff", "repeat-task", "run-1", "acme/app", "repeat-br", "", t0)
	sRun1 := cRun1
	sRun1.ClaimID = strings.Repeat("9", 64)
	sRun1.ParentClaimID = cRun1.ClaimID
	sRun1.RecordedAt = t1
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "repeat-eff", "runs", "run-1", "claims", sRun1.ClaimID+".json"), sRun1)

	handTerm := workLogTerminalRecord{
		Claim: cRun1, FinalCommit: sha1, Disposition: "handoff", SealedAt: t1,
		SuccessorClaimID: sRun1.ClaimID, SuccessorAgentID: "agent-2",
	}
	handTerm.Lifecycle = "terminal"
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "repeat-eff", "runs", "run-1", "terminals", cRun1.ClaimID+".json"), handTerm)

	archTerm := workLogTerminalRecord{Claim: sRun1, FinalCommit: sha1, Disposition: "retired", SealedAt: t1}
	archTerm.Lifecycle = "terminal"
	writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "repeat-eff", "runs", "run-1", "terminals", sRun1.ClaimID+".json"), archTerm)

	// Run 2 recreates the same task/repo/branch/base -> identical ClaimID!
	cRun2 := makeUmbrellaTestClaimInEffortRun(t, projectsRoot, "repeat-eff", "repeat-task", "run-2", "acme/app", "repeat-br", "", t2)
	if cRun2.ClaimID != cRun1.ClaimID {
		t.Fatalf("expected repeated ClaimID across runs, got %s vs %s", cRun2.ClaimID, cRun1.ClaimID)
	}

	ref := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#845"}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "repeat-task", ref); err != nil {
		t.Fatal(err)
	}
	members, err := UmbrellaMembers(projectsRoot, ref)
	if err != nil || len(members) != 1 {
		t.Fatalf("UmbrellaMembers = (%+v, %v), want 1", members, err)
	}
	if members[0].ClaimID != cRun2.ClaimID || members[0].State != "active" || members[0].HeadSHA != "" {
		t.Fatalf("expected active run-2 claim %s, got %+v", cRun2.ClaimID, members[0])
	}
}

func TestUmbrellaStaleRetirementReceiptDoesNotCount(t *testing.T) {
	t.Parallel()
	// Round-2 Finding #3 regression:
	// Stale local retirement receipts (both matching ClaimID and empty ClaimID) are
	// never consulted and cannot mark an active claim archived or ready to close.
	projectsRoot := t.TempDir()
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	c1 := makeUmbrellaTestClaim(t, projectsRoot, "ret-task", "acme/one", "ret-task", "", now)
	c2 := makeUmbrellaTestClaim(t, projectsRoot, "ret-task", "acme/two", "ret-task", "", now)

	// Write stale retirement receipts: one with matching ClaimID, one with empty ClaimID.
	txMatch := worktreeretire.Transaction{
		Version: 1, Task: c1.Task, Repository: c1.Repository, ClaimID: c1.ClaimID,
		EffortID: c1.EffortID, RunID: "old-run", SourceSHA: strings.Repeat("b", 40),
		RetiredRef: "retired/ret-task", ArchiveRef: "retired/one/ret-task", Phase: "complete",
	}
	writeUmbrellaTestJSON(t, worktreeretire.ReportPath(home, txMatch), txMatch)
	txEmpty := worktreeretire.Transaction{
		Version: 1, Task: c2.Task, Repository: c2.Repository, ClaimID: "",
		SourceSHA: strings.Repeat("c", 40), RetiredRef: "retired/ret-task",
		ArchiveRef: "retired/two/ret-task", Phase: "complete",
	}
	writeUmbrellaTestJSON(t, worktreeretire.ReportPath(home, txEmpty), txEmpty)

	ref := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#845"}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "ret-task", ref); err != nil {
		t.Fatal(err)
	}
	members, err := UmbrellaMembers(projectsRoot, ref)
	if err != nil || len(members) != 2 {
		t.Fatalf("UmbrellaMembers = (%+v, %v)", members, err)
	}
	for _, m := range members {
		if m.ReadyToClose || m.State != "active" || m.ArchiveRef != "" || m.RestorePointer != "" {
			t.Fatalf("stale retirement receipt leaked into member: %+v", m)
		}
	}
}

func TestSetTaskUmbrellaTaskAndEffortAliasesSerialize(t *testing.T) {
	t.Parallel()
	// Round-2 Finding #4 regression:
	// For claims with Task="task-alias" and EffortID="effort-alias", concurrent setters
	// targeting the task alias and effort alias resolve to the SAME effort before
	// locking, serialize under the effort lock, and leave ONE consistent reference.
	projectsRoot := t.TempDir()
	now := time.Now().UTC()
	makeUmbrellaTestClaimInEffortRun(t, projectsRoot, "effort-alias", "task-alias", "run-1", "acme/one", "task-alias", "", now)
	makeUmbrellaTestClaimInEffortRun(t, projectsRoot, "effort-alias", "task-alias", "run-1", "acme/two", "task-alias", "", now.Add(time.Second))

	refA := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#100"}
	refB := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#200"}

	var mu sync.Mutex
	var events []string
	record := func(ev string) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	}

	firstLocked := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondEntered := make(chan struct{})
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)

	go func() {
		_, err := setTaskUmbrellaWithHooks(context.Background(), projectsRoot, "task-alias", refA, func() {
			record("first-acquired")
			close(firstLocked)
			<-releaseFirst
			record("first-releasing")
		}, nil)
		done1 <- err
	}()
	<-firstLocked

	go func() {
		_, err := setTaskUmbrellaWithHooks(context.Background(), projectsRoot, "effort-alias", refB, func() {
			record("second-acquired")
			close(secondEntered)
		}, nil)
		done2 <- err
	}()

	// While first holds the effort lock, second MUST NOT acquire it.
	select {
	case <-secondEntered:
		t.Fatal("effort-alias setter acquired lock while task-alias setter held it")
	case <-time.After(40 * time.Millisecond):
	}
	close(releaseFirst)

	if err := <-done1; err != nil {
		t.Fatalf("task-alias setter failed: %v", err)
	}
	if err := <-done2; err != nil {
		t.Fatalf("effort-alias setter failed: %v", err)
	}
	if len(events) != 3 || events[0] != "first-acquired" || events[1] != "first-releasing" || events[2] != "second-acquired" {
		t.Fatalf("expected strict serialization, got event order %v", events)
	}
	if got := UmbrellaForTask(projectsRoot, "task-alias"); got != refB.String() {
		t.Fatalf("UmbrellaForTask(task-alias) = %q, want %q", got, refB.String())
	}
	if got := UmbrellaForTask(projectsRoot, "effort-alias"); got != refB.String() {
		t.Fatalf("UmbrellaForTask(effort-alias) = %q, want %q", got, refB.String())
	}
	membersB, err := UmbrellaMembers(projectsRoot, refB)
	if err != nil || len(membersB) != 2 {
		t.Fatalf("refB members = (%+v, %v), want all 2 repos on refB", membersB, err)
	}
	membersA, err := UmbrellaMembers(projectsRoot, refA)
	if err != nil || len(membersA) != 0 {
		t.Fatalf("refA members = (%+v, %v), want 0 (no split membership)", membersA, err)
	}
}

func TestSetTaskUmbrellaRacingHandoffEndsWithOneReference(t *testing.T) {
	t.Parallel()
	// Round-2 Finding #5 regression:
	// Even when handoff reads before set writes worklogs/<effort>/umbrella.json and
	// then publishes its successor claim after set completes, EVERY reader sees the
	// single authoritative reference in umbrella.json and membership is never split.
	projectsRoot := t.TempDir()
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	c := makeUmbrellaTestClaim(t, projectsRoot, "race-task", "acme/app", "race-br", "", now)
	makeUmbrellaTestClaim(t, projectsRoot, "race-task", "acme/lib", "race-br", "", now.Add(time.Second))
	head := strings.Repeat("b", 40)
	proj := workLogProjection{Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active"}
	writeUmbrellaTestJSON(t, filepath.Join(c.Worktree, workLogProjectionDirectory, workLogProjectionName), proj)

	ref := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#777"}
	ports := defaultTransferClaimPorts()
	ports.corroborate = func(string, string, workLogProjection, workLogClaim) error { return nil }
	ports.writeProjection = func(worktree string, p workLogProjection) error {
		writeUmbrellaTestJSON(t, filepath.Join(worktree, workLogProjectionDirectory, workLogProjectionName), p)
		return nil
	}
	// Interleave: right when handoff writes the successor claim (AFTER it already read
	// empty umbrella earlier in transferWorkLogClaim), SetTaskUmbrella attaches ref!
	origWrite := ports.writeImmutable
	ports.writeImmutable = func(dir *os.File, name string, value any, idempotent bool) error {
		if strings.HasSuffix(name, ".json") && !strings.Contains(name, "-") {
			if _, setErr := SetTaskUmbrella(context.Background(), projectsRoot, "race-task", ref); setErr != nil {
				return setErr
			}
		}
		return origWrite(dir, name, value, idempotent)
	}
	if err := ports.transferWorkLogClaim(home, c.Worktree, head, "handoff", "next-agent", ClaimExecutionIdentity{Model: "unknown"}); err != nil {
		t.Fatalf("interleaved transferWorkLogClaim: %v", err)
	}

	// Successor claim was written with stale empty claim.Umbrella, yet EVERY reader
	// consults worklogs/<effort>/umbrella.json and sees the ONE authoritative ref!
	nextProj, err := readWorkLogProjection(c.Worktree)
	if err != nil || nextProj.ClaimID == c.ClaimID {
		t.Fatalf("expected successor projection, got (%+v, %v)", nextProj, err)
	}
	succRaw, err := os.ReadFile(filepath.Join(home, "worklogs", c.EffortID, "runs", c.RunID, "claims", nextProj.ClaimID+".json"))
	if err != nil {
		t.Fatalf("read successor claim: %v", err)
	}
	var succClaim workLogClaim
	if err := json.Unmarshal(succRaw, &succClaim); err != nil {
		t.Fatalf("decode successor claim: %v", err)
	}
	if succClaim.Umbrella != "" {
		t.Fatalf("expected interleaved successor claim to have stale empty Umbrella, got %q", succClaim.Umbrella)
	}
	if got := effectiveClaimUmbrella(home, succClaim); got != ref.String() {
		t.Fatalf("effectiveClaimUmbrella(successor) after racing handoff = %q, want %q", got, ref.String())
	}
	if got := UmbrellaForTask(projectsRoot, "race-task"); got != ref.String() {
		t.Fatalf("UmbrellaForTask after racing handoff = %q, want %q", got, ref.String())
	}
	members, err := UmbrellaMembers(projectsRoot, ref)
	if err != nil || len(members) != 2 {
		t.Fatalf("UmbrellaMembers after racing handoff = (%+v, %v), want 2", members, err)
	}
	if members[0].ClaimID != nextProj.ClaimID {
		t.Fatalf("expected successor claim %s in UmbrellaMembers, got %+v", nextProj.ClaimID, members[0])
	}

	// Extension also reads the authoritative effort umbrella.json and refuses corrupt umbrella.json.
	extended, err := workLogOptionsForClaimExtension(home, WorkLogOptions{AgentID: c.AgentID, Model: "unknown"}, c)
	if err != nil || extended.Umbrella != ref.String() {
		t.Fatalf("workLogOptionsForClaimExtension = (%q, %v), want %q", extended.Umbrella, err, ref.String())
	}
	// Calling ensureEffortUmbrella on an effort that already has umbrella.json never clobbers it.
	if err := ensureEffortUmbrella(home, c.EffortID, "github:sneat-co/backstage#999", "wb", now); err != nil {
		t.Fatalf("ensureEffortUmbrella existing: %v", err)
	}
	if got := UmbrellaForTask(projectsRoot, "race-task"); got != ref.String() {
		t.Fatalf("ensureEffortUmbrella clobbered existing ref: got %q, want %q", got, ref.String())
	}
	// Corrupt umbrella.json is refused by extension and handoff.
	if err := os.WriteFile(filepath.Join(home, "worklogs", c.EffortID, effortUmbrellaFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := workLogOptionsForClaimExtension(home, WorkLogOptions{AgentID: c.AgentID, Model: "unknown"}, c); err == nil {
		t.Fatal("workLogOptionsForClaimExtension accepted corrupt umbrella.json")
	}
	ports2 := defaultTransferClaimPorts()
	ports2.corroborate = func(string, string, workLogProjection, workLogClaim) error { return nil }
	if err := ports2.transferWorkLogClaim(home, c.Worktree, head, "handoff", "third-agent", ClaimExecutionIdentity{Model: "unknown"}); err == nil {
		t.Fatal("transferWorkLogClaim accepted corrupt umbrella.json")
	}
}

func TestInterruptedHandoffThenSetUmbrellaThenRetrySucceeds(t *testing.T) {
	t.Parallel()
	// Round-3 Finding #4 regression:
	// Handoff writes immutable successor claim without copying mutable umbrella
	// metadata, then fails before publishing the projection. Changing the effort
	// umbrella via SetTaskUmbrella and retrying the same handoff rebuilds
	// byte-identical successor content and advances the projection cleanly.
	projectsRoot := t.TempDir()
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// Seed a legacy claim carrying claim.Umbrella (no umbrella.json yet) so we
	// also verify legacy umbrella preservation across handoff.
	refA := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#101"}
	refB := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#202"}
	c := makeUmbrellaTestClaim(t, projectsRoot, "retry-handoff", "acme/app", "retry-br", refA.String(), now)
	head := strings.Repeat("b", 40)
	proj := workLogProjection{Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active"}
	writeUmbrellaTestJSON(t, filepath.Join(c.Worktree, workLogProjectionDirectory, workLogProjectionName), proj)

	// 1. First handoff attempt seals predecessor and writes immutable successor S,
	// then fails right before publishing the successor projection.
	portsFail := defaultTransferClaimPorts()
	portsFail.corroborate = func(string, string, workLogProjection, workLogClaim) error { return nil }
	portsFail.writeProjection = func(string, workLogProjection) error {
		return errors.New("injected interruption before projection")
	}
	if err := portsFail.transferWorkLogClaim(home, c.Worktree, head, "handoff", "agent-next", ClaimExecutionIdentity{Model: "unknown"}); err == nil {
		t.Fatal("expected injected projection failure")
	}
	// Legacy umbrella was preserved in worklogs/<effort>/umbrella.json.
	if got := UmbrellaForTask(projectsRoot, "retry-handoff"); got != refA.String() {
		t.Fatalf("after interrupted legacy handoff, UmbrellaForTask = %q, want %q", got, refA.String())
	}

	// 2. Change umbrella from A to B while handoff is interrupted.
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "retry-handoff", refB); err != nil {
		t.Fatalf("SetTaskUmbrella(refB): %v", err)
	}

	// 3. Retry the exact same handoff — must succeed with byte-identical immutable successor S!
	portsOK := defaultTransferClaimPorts()
	portsOK.corroborate = func(string, string, workLogProjection, workLogClaim) error { return nil }
	portsOK.writeProjection = func(worktree string, p workLogProjection) error {
		writeUmbrellaTestJSON(t, filepath.Join(worktree, workLogProjectionDirectory, workLogProjectionName), p)
		return nil
	}
	if err := portsOK.transferWorkLogClaim(home, c.Worktree, head, "handoff", "agent-next", ClaimExecutionIdentity{Model: "unknown"}); err != nil {
		t.Fatalf("retried transferWorkLogClaim after umbrella change failed: %v", err)
	}

	nextProj, err := readWorkLogProjection(c.Worktree)
	if err != nil || nextProj.ClaimID == c.ClaimID {
		t.Fatalf("expected advanced successor projection, got (%+v, %v)", nextProj, err)
	}
	succRaw, err := os.ReadFile(filepath.Join(home, "worklogs", c.EffortID, "runs", c.RunID, "claims", nextProj.ClaimID+".json"))
	if err != nil {
		t.Fatalf("read successor claim: %v", err)
	}
	var succClaim workLogClaim
	if err := json.Unmarshal(succRaw, &succClaim); err != nil {
		t.Fatalf("decode successor claim: %v", err)
	}
	if succClaim.Umbrella != "" {
		t.Fatalf("successor claim must not embed mutable umbrella ref, got %q", succClaim.Umbrella)
	}
	if got := effectiveClaimUmbrella(home, succClaim); got != refB.String() {
		t.Fatalf("effectiveClaimUmbrella(successor) after retry = %q, want %q", got, refB.String())
	}
	if got := UmbrellaForTask(projectsRoot, "retry-handoff"); got != refB.String() {
		t.Fatalf("UmbrellaForTask after retry = %q, want %q", got, refB.String())
	}
	if membersB, err := UmbrellaMembers(projectsRoot, refB); err != nil || len(membersB) != 1 || membersB[0].ClaimID != nextProj.ClaimID {
		t.Fatalf("UmbrellaMembers(refB) = (%+v, %v), want successor %s", membersB, err, nextProj.ClaimID)
	}
	if membersA, err := UmbrellaMembers(projectsRoot, refA); err != nil || len(membersA) != 0 {
		t.Fatalf("UmbrellaMembers(refA) = (%+v, %v), want empty", membersA, err)
	}
}

func TestSetTaskUmbrellaWriteFailureBeforeAndAfterRenameLeavesConsistentFile(t *testing.T) {
	t.Parallel()
	// Round-2 Finding #6 regression:
	// Because there is ONE atomic file per effort (worklogs/<effort>/umbrella.json),
	// a failure before rename preserves the old valid file and a failure after rename
	// (SyncDir failure) preserves the new valid file — never torn, partial, or split.
	projectsRoot := t.TempDir()
	now := time.Now().UTC()
	makeUmbrellaTestClaim(t, projectsRoot, "atomic-task", "acme/one", "atomic-task", "", now)
	makeUmbrellaTestClaim(t, projectsRoot, "atomic-task", "acme/two", "atomic-task", "", now.Add(time.Second))

	refA := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#10"}
	refB := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#20"}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "atomic-task", refA); err != nil {
		t.Fatalf("initial SetTaskUmbrella(refA): %v", err)
	}

	// 1. Failure BEFORE rename leaves old content (refA) intact and readable across all members.
	injBefore := &filewrite.Injector{Step: filewrite.StepRename, Err: errors.New("injected rename failure")}
	if _, err := setTaskUmbrellaWithHooks(context.Background(), projectsRoot, "atomic-task", refB, nil, func(dir *os.File, name string, data []byte) error {
		return filewrite.WriteBytesAtomicAtInjected(dir, name, data, 0o600, injBefore)
	}); err == nil {
		t.Fatal("expected error on failure before rename")
	}
	if membersA, err := UmbrellaMembers(projectsRoot, refA); err != nil || len(membersA) != 2 {
		t.Fatalf("after pre-rename failure, refA members = (%+v, %v), want 2", membersA, err)
	}

	// 2. Failure AFTER rename (StepDirSync) leaves new content (refB) consistent and readable across all members.
	injAfter := &filewrite.Injector{Step: filewrite.StepDirSync, Err: errors.New("injected sync-dir failure after rename")}
	if _, err := setTaskUmbrellaWithHooks(context.Background(), projectsRoot, "atomic-task", refB, nil, func(dir *os.File, name string, data []byte) error {
		return filewrite.WriteBytesAtomicAtInjected(dir, name, data, 0o600, injAfter)
	}); err == nil {
		t.Fatal("expected error on failure after rename")
	}
	if got := UmbrellaForTask(projectsRoot, "atomic-task"); got != refB.String() {
		t.Fatalf("after post-rename failure, UmbrellaForTask = %q, want %q", got, refB.String())
	}
	if membersB, err := UmbrellaMembers(projectsRoot, refB); err != nil || len(membersB) != 2 {
		t.Fatalf("after post-rename failure, refB members = (%+v, %v), want 2 consistent members", membersB, err)
	}
}

func TestSetTaskUmbrellaValidationErrorsAndRegistryResolution(t *testing.T) {
	t.Parallel()
	projectsRoot := t.TempDir()
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "missing-task", umbrella.Ref{}); err == nil {
		t.Fatal("SetTaskUmbrella accepted zero ref")
	}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "missing-task", umbrella.Ref{Registry: "github", ID: "bad"}); err == nil {
		t.Fatal("SetTaskUmbrella accepted invalid github ref")
	}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "../bad-task", umbrella.Ref{Registry: "github", ID: "o/r#1"}); err == nil {
		t.Fatal("SetTaskUmbrella accepted unsafe task name")
	}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, "missing-task", umbrella.Ref{Registry: "github", ID: "o/r#1"}); err == nil {
		t.Fatal("SetTaskUmbrella accepted unknown task")
	}
	if _, err := SetTaskUmbrella(context.Background(), projectsRoot, t.TempDir(), umbrella.Ref{Registry: "github", ID: "o/r#1"}); err == nil {
		t.Fatal("SetTaskUmbrella accepted unmanaged directory")
	}
	if _, err := UmbrellaMembers(projectsRoot, umbrella.Ref{}); err == nil {
		t.Fatal("UmbrellaMembers accepted zero ref")
	}
	if got := UmbrellaForTask(projectsRoot, "   "); got != "" {
		t.Fatalf("empty task UmbrellaForTask = %q", got)
	}

	// ensureEffortUmbrella creates umbrella.json cleanly and validates inputs/errors.
	now := time.Now().UTC()
	c := makeUmbrellaTestClaim(t, projectsRoot, "init-eff", "acme/app", "init-br", "", now)
	if err := ensureEffortUmbrella(home, c.EffortID, "bad", "wb", now); err == nil {
		t.Fatal("ensureEffortUmbrella accepted invalid ref")
	}
	if err := ensureEffortUmbrella(home, "missing-eff", "github:acme/app#1", "wb", now); err == nil {
		t.Fatal("ensureEffortUmbrella accepted missing effort")
	}
	if err := ensureEffortUmbrella(home, c.EffortID, "github:acme/app#1", "agent-1", now); err != nil {
		t.Fatalf("ensureEffortUmbrella: %v", err)
	}
	if got := UmbrellaForTask(projectsRoot, c.EffortID); got != "github:acme/app#1" {
		t.Fatalf("UmbrellaForTask after ensureEffortUmbrella = %q", got)
	}

	// umbrellaCreatorActor & currentUmbrellaActorFrom & UmbrellaForWorktree manifest fallback branches.
	if got := umbrellaCreatorActor(WorkLogOptions{AgentID: "a1"}); got != "a1" {
		t.Fatalf("umbrellaCreatorActor(AgentID) = %q", got)
	}
	if got := umbrellaCreatorActor(WorkLogOptions{Initiator: "u1"}); got != "u1" {
		t.Fatalf("umbrellaCreatorActor(Initiator) = %q", got)
	}
	if got := umbrellaCreatorActor(WorkLogOptions{}); got != "wb" {
		t.Fatalf("umbrellaCreatorActor(empty) = %q", got)
	}
	if got := currentUmbrellaActorFrom(func() (AgentIdentity, bool) { return AgentIdentity{AgentID: "agent-x"}, true }); got != "agent-x" {
		t.Fatalf("currentUmbrellaActorFrom = %q", got)
	}
	manifestOnlyWT := t.TempDir()
	if got := UmbrellaForWorktree(projectsRoot, manifestOnlyWT); got != "" {
		t.Fatalf("empty dir UmbrellaForWorktree = %q", got)
	}
	if err := os.MkdirAll(filepath.Join(manifestOnlyWT, ".wb", "local"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifestYAML := "version: 1\neffort_id: m\neffort_kind: feature\nrepository: acme/app\nworktree: " + manifestOnlyWT + "\nbranch: b\nbase: main\nbase_sha: " + strings.Repeat("a", 40) + "\ncreated_at: 2026-11-28T00:00:00Z\numbrella: github:acme/app#77\nprovenance: created\n"
	if err := os.WriteFile(filepath.Join(manifestOnlyWT, ".wb", "local", "manifest.yaml"), []byte(manifestYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := UmbrellaForWorktree(projectsRoot, manifestOnlyWT); got != "github:acme/app#77" {
		t.Fatalf("manifest fallback UmbrellaForWorktree = %q", got)
	}

	// effectiveEffortUmbrella handles invalid segment, missing effort, and unreadable effort.
	if got, err := effectiveEffortUmbrella(home, "..", "github:o/r#1"); err != nil || got != "github:o/r#1" {
		t.Fatalf("invalid effort fallback = (%q, %v)", got, err)
	}
	if got, err := effectiveEffortUmbrella(home, "no-such-effort", "github:o/r#1"); err != nil || got != "github:o/r#1" {
		t.Fatalf("missing effort fallback = (%q, %v)", got, err)
	}
	fileEffortPath := filepath.Join(home, "worklogs", "not-a-dir")
	if err := os.WriteFile(fileEffortPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := effectiveEffortUmbrella(home, "not-a-dir", ""); err == nil {
		t.Fatal("effectiveEffortUmbrella accepted non-directory effort")
	}
	if got := effectiveClaimUmbrella(home, workLogClaim{EffortID: "not-a-dir"}); got != "" {
		t.Fatalf("effectiveClaimUmbrella on error = %q", got)
	}
	_ = os.Remove(fileEffortPath)

	// Conflicting default registries across repos are refused; single repo overrides default.
	repoA := t.TempDir()
	repoB := t.TempDir()
	for _, pair := range []struct{ dir, reg string }{
		{repoA, "synchestra"},
		{repoB, "github"},
	} {
		if err := os.MkdirAll(filepath.Join(pair.dir, ".wb"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pair.dir, ".wb", "worktrees.yaml"),
			[]byte("version: 1\numbrella:\n  default_registry: "+pair.reg+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ResolveUmbrellaDefaultRegistry("", repoA); err != nil || got != "synchestra" {
		t.Fatalf("ResolveUmbrellaDefaultRegistry(repoA) = (%q, %v)", got, err)
	}
	if _, err := ResolveUmbrellaDefaultRegistry(repoA, repoB); err == nil || !strings.Contains(err.Error(), "disagree") {
		t.Fatalf("ResolveUmbrellaDefaultRegistry(repoA, repoB) error = %v", err)
	}
	badRepo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badRepo, ".wb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badRepo, ".wb", "worktrees.yaml"), []byte("version: 99\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveUmbrellaDefaultRegistry(badRepo); err == nil {
		t.Fatal("ResolveUmbrellaDefaultRegistry accepted invalid yaml")
	}

	// claimRecordSupersedesMember tie-breakers (terminal vs active, timestamp, runID, claimID).
	activeRec := claimRecord{claim: workLogClaim{RunID: "r1", ClaimID: "c1", RecordedAt: now}}
	termRec := claimRecord{claim: workLogClaim{RunID: "r2", ClaimID: "c2", RecordedAt: now.Add(time.Hour)}, terminal: &workLogTerminalRecord{}}
	if !claimRecordSupersedesMember(activeRec, termRec) || claimRecordSupersedesMember(termRec, activeRec) {
		t.Fatal("active claim must supersede terminal claim")
	}
	newerActive := claimRecord{claim: workLogClaim{RunID: "r1", ClaimID: "c1", RecordedAt: now.Add(time.Minute)}}
	if !claimRecordSupersedesMember(newerActive, activeRec) || claimRecordSupersedesMember(activeRec, newerActive) {
		t.Fatal("newer RecordedAt must win among active claims")
	}
	r2 := claimRecord{claim: workLogClaim{RunID: "r2", ClaimID: "c1", RecordedAt: now}}
	if !claimRecordSupersedesMember(r2, activeRec) {
		t.Fatal("higher RunID must win timestamp tie")
	}
	c2Rec := claimRecord{claim: workLogClaim{RunID: "r1", ClaimID: "c2", RecordedAt: now}}
	if !claimRecordSupersedesMember(c2Rec, activeRec) {
		t.Fatal("higher ClaimID must win RunID tie")
	}
}

func TestCollectClaimsFailsClosedOnCorruptMetadata(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()

	// 1. Corrupt effort umbrella.json fails closed.
	root1 := t.TempDir()
	home1, _ := wbhome.Root(root1)
	makeUmbrellaTestClaim(t, root1, "t1", "acme/app", "t1", "", now)
	writeUmbrellaTestJSON(t, filepath.Join(home1, "worklogs", "t1", effortUmbrellaFileName), EffortUmbrella{Version: 2, Ref: "github:acme/app#1", SetAt: now})
	if _, err := collectClaimsInHome(home1); err == nil || !strings.Contains(err.Error(), effortUmbrellaFileName) {
		t.Fatalf("corrupt umbrella.json err = %v", err)
	}
	// Also verify ensureEffortUmbrella refuses corrupt umbrella.json and lock failure.
	if err := ensureEffortUmbrella(home1, "t1", "github:acme/app#1", "wb", now); err == nil {
		t.Fatal("ensureEffortUmbrella accepted corrupt umbrella.json")
	}
	makeUmbrellaTestClaim(t, root1, "t1-lock", "acme/app", "t1-lock", "", now)
	if err := os.WriteFile(filepath.Join(home1, "worklogs", "t1-lock", "locks"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureEffortUmbrella(home1, "t1-lock", "github:acme/app#1", "wb", now); err == nil {
		t.Fatal("ensureEffortUmbrella succeeded with blocked locks dir")
	}
	if _, err := SetTaskUmbrella(context.Background(), root1, "t1-lock", umbrella.Ref{Registry: "github", ID: "acme/app#1"}); err == nil {
		t.Fatal("SetTaskUmbrella succeeded with blocked locks")
	}

	// 2. Blocked locks dir on valid effort fails SetTaskUmbrella cleanly.
	rootLock := t.TempDir()
	homeLock, _ := wbhome.Root(rootLock)
	makeUmbrellaTestClaim(t, rootLock, "tl", "acme/app", "tl", "", now)
	if err := os.WriteFile(filepath.Join(homeLock, "worklogs", "tl", "locks"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SetTaskUmbrella(context.Background(), rootLock, "tl", umbrella.Ref{Registry: "github", ID: "acme/app#1"}); err == nil {
		t.Fatal("SetTaskUmbrella succeeded when effort locks dir was a file")
	}

	// 3. Unsafe effort/run/claim entries, bad PR binding, mismatched claim/terminal/cleanup.
	badEntries := []struct {
		name  string
		setup func(home string, c workLogClaim)
	}{
		{
			name: "unsafe effort",
			setup: func(home string, _ workLogClaim) {
				_ = os.MkdirAll(filepath.Join(home, "worklogs", ".bad"), 0o700)
			},
		},
		{
			name: "file effort",
			setup: func(home string, _ workLogClaim) {
				_ = os.WriteFile(filepath.Join(home, "worklogs", "file-eff"), []byte("x"), 0o600)
			},
		},
		{
			name: "file runs",
			setup: func(home string, _ workLogClaim) {
				_ = os.MkdirAll(filepath.Join(home, "worklogs", "e2"), 0o700)
				_ = os.WriteFile(filepath.Join(home, "worklogs", "e2", "runs"), []byte("x"), 0o600)
			},
		},
		{
			name: "unsafe run",
			setup: func(home string, _ workLogClaim) {
				_ = os.MkdirAll(filepath.Join(home, "worklogs", "t", "runs", ".bad"), 0o700)
			},
		},
		{
			name: "file run",
			setup: func(home string, _ workLogClaim) {
				_ = os.WriteFile(filepath.Join(home, "worklogs", "t", "runs", "file-run"), []byte("x"), 0o600)
			},
		},
		{
			name: "file claims",
			setup: func(home string, _ workLogClaim) {
				_ = os.MkdirAll(filepath.Join(home, "worklogs", "t", "runs", "r2"), 0o700)
				_ = os.WriteFile(filepath.Join(home, "worklogs", "t", "runs", "r2", "claims"), []byte("x"), 0o600)
			},
		},
		{
			name: "file terminals",
			setup: func(home string, _ workLogClaim) {
				_ = os.WriteFile(filepath.Join(home, "worklogs", "t", "runs", "run-1", "terminals"), []byte("x"), 0o600)
			},
		},
		{
			name: "file cleanups",
			setup: func(home string, _ workLogClaim) {
				_ = os.WriteFile(filepath.Join(home, "worklogs", "t", "runs", "run-1", "cleanups"), []byte("x"), 0o600)
			},
		},
		{
			name: "unsafe claim filename",
			setup: func(home string, _ workLogClaim) {
				_ = os.WriteFile(filepath.Join(home, "worklogs", "t", "runs", "run-1", "claims", "bad.txt"), []byte("x"), 0o600)
			},
		},
		{
			name: "invalid PR binding for an existing claim",
			setup: func(home string, c workLogClaim) {
				_ = os.WriteFile(filepath.Join(home, "worklogs", "t", "runs", "run-1", "claims", c.ClaimID+worktreeclaims.PullRequestBindingSuffix), []byte("{}"), 0o600)
			},
		},
		{
			name: "orphaned PR binding",
			setup: func(home string, _ workLogClaim) {
				_ = os.WriteFile(filepath.Join(home, "worklogs", "t", "runs", "run-1", "claims", strings.Repeat("1", 64)+worktreeclaims.PullRequestBindingSuffix), []byte("{}"), 0o600)
			},
		},
		{
			name: "corroboration mismatch",
			setup: func(home string, c workLogClaim) {
				c.Repository = ""
				writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "t", "runs", "run-1", "claims", c.ClaimID+".json"), c)
			},
		},
		{
			name: "bad terminal identity",
			setup: func(home string, c workLogClaim) {
				writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "t", "runs", "run-1", "terminals", c.ClaimID+".json"), workLogTerminalRecord{Claim: c})
			},
		},
		{
			name: "bad terminal json",
			setup: func(home string, c workLogClaim) {
				p := filepath.Join(home, "worklogs", "t", "runs", "run-1", "terminals", c.ClaimID+".json")
				_ = os.MkdirAll(filepath.Dir(p), 0o700)
				_ = os.WriteFile(p, []byte("{"), 0o600)
			},
		},
		{
			name: "bad cleanup identity",
			setup: func(home string, c workLogClaim) {
				writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "t", "runs", "run-1", "cleanups", c.ClaimID+".json"), workLogCleanupRecord{ClaimID: "wrong"})
			},
		},
		{
			name: "bad cleanup json",
			setup: func(home string, c workLogClaim) {
				p := filepath.Join(home, "worklogs", "t", "runs", "run-1", "cleanups", c.ClaimID+".json")
				_ = os.MkdirAll(filepath.Dir(p), 0o700)
				_ = os.WriteFile(p, []byte("{"), 0o600)
			},
		},
		{
			name: "cleanup terminal_final_commit mismatch",
			setup: func(home string, c workLogClaim) {
				term := workLogTerminalRecord{Claim: c, FinalCommit: strings.Repeat("a", 40), Disposition: "landed", SealedAt: now}
				term.Lifecycle = "terminal"
				writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "t", "runs", "run-1", "terminals", c.ClaimID+".json"), term)
				writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", "t", "runs", "run-1", "cleanups", c.ClaimID+".json"), workLogCleanupRecord{
					Version:             1,
					ClaimID:             c.ClaimID,
					TerminalFinalCommit: strings.Repeat("d", 40),
					FinalCommit:         strings.Repeat("e", 40),
					CleanedAt:           now.Add(time.Second),
				})
			},
		},
	}

	for _, tc := range badEntries {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			home, _ := wbhome.Root(root)
			c := makeUmbrellaTestClaim(t, root, "t", "acme/app", "t", "", now)
			tc.setup(home, c)
			if _, err := collectClaimsInHome(home); err == nil {
				t.Fatalf("case %q unexpectedly succeeded", tc.name)
			}
		})
	}

	// Readdirnames failure at worklogs, runs, and claims levels propagates cleanly.
	rootRN := t.TempDir()
	homeRN, _ := wbhome.Root(rootRN)
	makeUmbrellaTestClaim(t, rootRN, "t", "acme/app", "t", "", now)
	for failAt := 1; failAt <= 3; failAt++ {
		calls := 0
		if _, err := collectClaimsInHomeWithReadNames(homeRN, func(dir *os.File) ([]string, error) {
			calls++
			if calls == failAt {
				return nil, errors.New("readdir boom")
			}
			return dir.Readdirnames(-1)
		}); err == nil {
			t.Fatalf("failAt=%d ignored Readdirnames error", failAt)
		}
	}
}

func TestUmbrellaFinalHeadContinuationAndCleanupPrecedence(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	ref := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#1027"}
	shaA := strings.Repeat("a", 40)
	shaB := strings.Repeat("b", 40)
	shaC := strings.Repeat("c", 40)

	t.Run("retained terminal checkout uses current HEAD B over terminal A", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		home, err := wbhome.Root(root)
		if err != nil {
			t.Fatal(err)
		}
		claim := makeUmbrellaTestClaim(t, root, "cont-task", "acme/app", "feat/cont", "", now)
		if _, err := SetTaskUmbrella(context.Background(), root, "cont-task", ref); err != nil {
			t.Fatal(err)
		}
		// Finalize failure at base A while checkout remains on disk.
		term := workLogTerminalRecord{Claim: claim, FinalCommit: shaA, Disposition: "not_landed", SealedAt: now.Add(time.Second)}
		term.Lifecycle = "terminal"
		writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", claim.EffortID, "runs", claim.RunID, "terminals", claim.ClaimID+".json"), term)
		// Also attach a matching cleanup record at A to verify live checkout still wins if retained.
		writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", claim.EffortID, "runs", claim.RunID, "cleanups", claim.ClaimID+".json"), workLogCleanupRecord{
			Version: 1, ClaimID: claim.ClaimID, TerminalFinalCommit: shaA, FinalCommit: shaA, CleanedAt: now.Add(2 * time.Second),
		})
		writeUmbrellaTestJSON(t, filepath.Join(claim.Worktree, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
			Version: 1, EffortID: claim.EffortID, RunID: claim.RunID, ClaimID: claim.ClaimID, Lifecycle: "terminal",
		})
		if err := os.WriteFile(filepath.Join(claim.Worktree, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		fake := runnertest.New(t)
		fake.ExpectArgv([]string{"git", "-C", claim.Worktree, "symbolic-ref", "--quiet", "--short", "HEAD"},
			runner.Result{CombinedOutput: claim.Branch + "\n"}, nil)
		fake.ExpectArgv([]string{"git", "-C", claim.Worktree, "rev-parse", "HEAD"},
			runner.Result{CombinedOutput: shaB + "\n"}, nil)

		members, err := umbrellaMembersWithContext(withGitRunner(context.Background(), fake), root, ref)
		if err != nil || len(members) != 1 {
			t.Fatalf("umbrellaMembersWithContext = (%+v, %v), want 1 member", members, err)
		}
		if members[0].HeadSHA != shaB {
			t.Fatalf("retained terminal checkout HeadSHA = %q, want continued commit B %q (not terminal A %q)", members[0].HeadSHA, shaB, shaA)
		}

		// A is already on main, but B is NOT yet contained -> close MUST refuse.
		routes := map[string]umbrella.CommandResult{
			"api repos/acme/app":                                  {Stdout: []byte(`{"default_branch":"main"}`)},
			"api repos/acme/app/compare/main..." + shaA:           {Stdout: []byte(`{"status":"identical"}`)},
			"api repos/acme/app/compare/main..." + shaB:           {Stdout: []byte(`{"status":"ahead"}`)},
			"api repos/acme/app/git/matching-refs/heads/retired/": {Stdout: []byte(`[]`)},
			"api repos/acme/app/git/matching-refs/tags/retired/":  {Stdout: []byte(`[]`)},
			"api repos/acme/app/git/matching-refs/tags/archive/":  {Stdout: []byte(`[]`)},
		}
		ghExec := func(_ context.Context, args ...string) umbrella.CommandResult {
			return routes[strings.Join(args, " ")]
		}
		verifiedBefore := umbrella.VerifyGitHubMembers(context.Background(), ghExec, members)
		if umbrella.AllMembersReady(verifiedBefore) {
			t.Fatalf("close permitted while continued commit B was unlanded: %+v", verifiedBefore)
		}

		// Once B is contained in main -> close succeeds.
		routes["api repos/acme/app/compare/main..."+shaB] = umbrella.CommandResult{Stdout: []byte(`{"status":"behind"}`)}
		verifiedAfter := umbrella.VerifyGitHubMembers(context.Background(), ghExec, members)
		if !umbrella.AllMembersReady(verifiedAfter) || verifiedAfter[0].LandedSHA != shaB {
			t.Fatalf("close failed after continued commit B landed: %+v", verifiedAfter)
		}
	})

	t.Run("removed checkout with both terminal A and cleanup C prefers cleanup C", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		home, err := wbhome.Root(root)
		if err != nil {
			t.Fatal(err)
		}
		claim := makeUmbrellaTestClaim(t, root, "rebase-task", "acme/app", "feat/rebase", "", now)
		if _, err := SetTaskUmbrella(context.Background(), root, "rebase-task", ref); err != nil {
			t.Fatal(err)
		}
		// Finalize at A, then rebase->land->cleanup records landed replacement C on the SAME claim.
		term := workLogTerminalRecord{Claim: claim, FinalCommit: shaA, Disposition: "landed", SealedAt: now.Add(time.Second)}
		term.Lifecycle = "terminal"
		writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", claim.EffortID, "runs", claim.RunID, "terminals", claim.ClaimID+".json"), term)
		writeUmbrellaTestJSON(t, filepath.Join(home, "worklogs", claim.EffortID, "runs", claim.RunID, "cleanups", claim.ClaimID+".json"), workLogCleanupRecord{
			Version: 1, ClaimID: claim.ClaimID, TerminalFinalCommit: shaA, FinalCommit: shaC, CleanedAt: now.Add(2 * time.Second),
		})

		members, err := UmbrellaMembers(root, ref)
		if err != nil || len(members) != 1 {
			t.Fatalf("UmbrellaMembers = (%+v, %v), want 1 member", members, err)
		}
		if members[0].HeadSHA != shaC || members[0].State != "landed" {
			t.Fatalf("member = %+v, want cleanup FinalCommit %q and state landed", members[0], shaC)
		}

		// Obsolete terminal A diverged from main, but cleanup replacement C is contained -> close succeeds!
		routes := map[string]umbrella.CommandResult{
			"api repos/acme/app":                        {Stdout: []byte(`{"default_branch":"main"}`)},
			"api repos/acme/app/compare/main..." + shaA: {Stdout: []byte(`{"status":"diverged"}`)},
			"api repos/acme/app/compare/main..." + shaC: {Stdout: []byte(`{"status":"behind"}`)},
		}
		verified := umbrella.VerifyGitHubMembers(context.Background(), func(_ context.Context, args ...string) umbrella.CommandResult {
			return routes[strings.Join(args, " ")]
		}, members)
		if !umbrella.AllMembersReady(verified) || verified[0].LandedSHA != shaC {
			t.Fatalf("cleanup replacement C should verify ready: %+v", verified)
		}
	})
}

func TestUmbrellaCheckoutIdentityCorroborationFailsClosed(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	shaA := strings.Repeat("a", 40)
	shaMain := strings.Repeat("f", 40)
	baseClaim := func(wt string) workLogClaim {
		return workLogClaim{
			Version:    2,
			EffortID:   "eff-1",
			RunID:      "run-1",
			ClaimID:    strings.Repeat("1", 64),
			Task:       "task-1",
			Repository: "acme/app",
			Worktree:   wt,
			Branch:     "feat/expected",
			Base:       "main",
			BaseSHA:    shaA,
			Lifecycle:  "active",
			RecordedAt: now,
		}
	}

	cases := []struct {
		name           string
		setup          func(t *testing.T, wt string, c *workLogClaim, fake *runnertest.Fake) claimRecord
		wantReasonPart string
		wantGitCalls   int
	}{
		{
			name: "missing projection",
			setup: func(t *testing.T, wt string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				if err := os.MkdirAll(wt, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return claimRecord{claim: *c}
			},
			wantReasonPart: "projection",
			wantGitCalls:   0,
		},
		{
			name: "corrupt projection",
			setup: func(t *testing.T, wt string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				p := filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("{corrupt"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				return claimRecord{claim: *c}
			},
			wantReasonPart: "projection",
			wantGitCalls:   0,
		},
		{
			name: "reused path at main without projection",
			setup: func(t *testing.T, wt string, c *workLogClaim, fake *runnertest.Fake) claimRecord {
				if err := os.MkdirAll(wt, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /fake/main\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fake.ExpectArgv([]string{"git", "-C", wt, "rev-parse", "HEAD"}, runner.Result{CombinedOutput: shaMain + "\n"}, nil)
				return claimRecord{claim: *c}
			},
			wantReasonPart: "projection",
			wantGitCalls:   0,
		},
		{
			name: "effort_id mismatch",
			setup: func(t *testing.T, wt string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: "other-effort", RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active",
				})
				return claimRecord{claim: *c}
			},
			wantReasonPart: "effort_id",
			wantGitCalls:   0,
		},
		{
			name: "run_id mismatch",
			setup: func(t *testing.T, wt string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: c.EffortID, RunID: "run-999", ClaimID: c.ClaimID, Lifecycle: "active",
				})
				return claimRecord{claim: *c}
			},
			wantReasonPart: "run_id",
			wantGitCalls:   0,
		},
		{
			name: "claim_id mismatch",
			setup: func(t *testing.T, wt string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: strings.Repeat("2", 64), Lifecycle: "active",
				})
				return claimRecord{claim: *c}
			},
			wantReasonPart: "claim_id",
			wantGitCalls:   0,
		},
		{
			name: "missing git metadata",
			setup: func(t *testing.T, wt string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active",
				})
				return claimRecord{claim: *c}
			},
			wantReasonPart: "git metadata",
			wantGitCalls:   0,
		},
		{
			name: "branch lookup failure (detached HEAD)",
			setup: func(t *testing.T, wt string, c *workLogClaim, fake *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active",
				})
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fake.ExpectArgv([]string{"git", "-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"},
					runner.Result{}, errors.New("exit status 1"))
				return claimRecord{claim: *c}
			},
			wantReasonPart: "branch",
			wantGitCalls:   1,
		},
		{
			name: "branch mismatch (switched to main)",
			setup: func(t *testing.T, wt string, c *workLogClaim, fake *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active",
				})
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fake.ExpectArgv([]string{"git", "-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"},
					runner.Result{CombinedOutput: "main\n"}, nil)
				return claimRecord{claim: *c}
			},
			wantReasonPart: "branch",
			wantGitCalls:   1,
		},
		{
			name: "rev-parse HEAD error",
			setup: func(t *testing.T, wt string, c *workLogClaim, fake *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active",
				})
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fake.ExpectArgv([]string{"git", "-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"},
					runner.Result{CombinedOutput: c.Branch + "\n"}, nil)
				fake.ExpectArgv([]string{"git", "-C", wt, "rev-parse", "HEAD"},
					runner.Result{CombinedOutput: "fatal: ambiguous argument 'HEAD'\n"}, errors.New("exit 128"))
				return claimRecord{claim: *c}
			},
			wantReasonPart: "head",
			wantGitCalls:   2,
		},
		{
			name: "rev-parse HEAD non-SHA output",
			setup: func(t *testing.T, wt string, c *workLogClaim, fake *runnertest.Fake) claimRecord {
				writeUmbrellaTestJSON(t, filepath.Join(wt, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
					Version: 1, EffortID: c.EffortID, RunID: c.RunID, ClaimID: c.ClaimID, Lifecycle: "active",
				})
				if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fake.ExpectArgv([]string{"git", "-C", wt, "symbolic-ref", "--quiet", "--short", "HEAD"},
					runner.Result{CombinedOutput: c.Branch + "\n"}, nil)
				fake.ExpectArgv([]string{"git", "-C", wt, "rev-parse", "HEAD"},
					runner.Result{CombinedOutput: "not-a-sha\n"}, nil)
				return claimRecord{claim: *c}
			},
			wantReasonPart: "head",
			wantGitCalls:   2,
		},
		{
			name: "stat error on invalid worktree path",
			setup: func(_ *testing.T, _ string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				c.Worktree = "bad\x00worktree"
				return claimRecord{claim: *c}
			},
			wantReasonPart: "checkout path",
			wantGitCalls:   0,
		},
		{
			name: "cleanup effort_id mismatch",
			setup: func(_ *testing.T, _ string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				return claimRecord{
					claim: *c,
					cleanup: &claimCleanupRecord{
						effortID: "other-effort",
						runID:    c.RunID,
						record:   workLogCleanupRecord{ClaimID: c.ClaimID, FinalCommit: shaMain, CleanedAt: now},
					},
				}
			},
			wantReasonPart: "effort_id",
			wantGitCalls:   0,
		},
		{
			name: "cleanup run_id mismatch",
			setup: func(_ *testing.T, _ string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				return claimRecord{
					claim: *c,
					cleanup: &claimCleanupRecord{
						effortID: c.EffortID,
						runID:    "other-run",
						record:   workLogCleanupRecord{ClaimID: c.ClaimID, FinalCommit: shaMain, CleanedAt: now},
					},
				}
			},
			wantReasonPart: "run_id",
			wantGitCalls:   0,
		},
		{
			name: "cleanup claim_id mismatch",
			setup: func(_ *testing.T, _ string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				return claimRecord{
					claim: *c,
					cleanup: &claimCleanupRecord{
						effortID: c.EffortID,
						runID:    c.RunID,
						record:   workLogCleanupRecord{ClaimID: strings.Repeat("9", 64), FinalCommit: shaMain, CleanedAt: now},
					},
				}
			},
			wantReasonPart: "cleanup",
			wantGitCalls:   0,
		},
		{
			name: "terminal invalid final_commit",
			setup: func(_ *testing.T, _ string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				term := workLogTerminalRecord{Claim: *c, FinalCommit: "", Disposition: "not_landed", SealedAt: now}
				term.Lifecycle = "terminal"
				return claimRecord{claim: *c, terminal: &term}
			},
			wantReasonPart: "final_commit",
			wantGitCalls:   0,
		},
		{
			name: "missing checkout without cleanup or terminal",
			setup: func(_ *testing.T, _ string, c *workLogClaim, _ *runnertest.Fake) claimRecord {
				return claimRecord{claim: *c}
			},
			wantReasonPart: "checkout missing",
			wantGitCalls:   0,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wt := filepath.Join(t.TempDir(), "wt")
			c := baseClaim(wt)
			fake := runnertest.New(t)
			rec := tc.setup(t, wt, &c, fake)
			if rec.home == "" {
				rec.home = umbrellaTestRunHome(t, rec.claim)
			}
			member := memberFromClaim(withGitRunner(context.Background(), fake), rec)
			if member.HeadSHA != "" || member.ReadyToClose {
				t.Fatalf("case %q accepted uncorroborated member: %+v", tc.name, member)
			}
			if !strings.Contains(member.BlockingReason, tc.wantReasonPart) {
				t.Fatalf("case %q BlockingReason = %q, want substring %q", tc.name, member.BlockingReason, tc.wantReasonPart)
			}
			if got := fake.CallCount(); got != tc.wantGitCalls {
				t.Fatalf("case %q made %d git calls, want %d", tc.name, got, tc.wantGitCalls)
			}
			// Verify remote verification refuses without making any GitHub calls and preserves the failed-field reason.
			verified := umbrella.VerifyGitHubMembers(context.Background(), func(_ context.Context, args ...string) umbrella.CommandResult {
				t.Fatalf("case %q unexpectedly called GitHub: %v", tc.name, args)
				return umbrella.CommandResult{}
			}, []umbrella.Member{member})
			if len(verified) != 1 || verified[0].ReadyToClose || !strings.Contains(verified[0].BlockingReason, tc.wantReasonPart) {
				t.Fatalf("case %q verified = %+v, want refused with %q", tc.name, verified, tc.wantReasonPart)
			}
		})
	}
}

// umbrellaTestRunHome returns a WB home holding the claim's (empty) Work Log
// run directory, so relocation-chain resolution finds no receipts and keeps
// the claim's immutable path, as it does for a never-relocated claim.
func umbrellaTestRunHome(t *testing.T, claim workLogClaim) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "worklogs", claim.EffortID, "runs", claim.RunID), 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

// A relocated checkout is found through its relocation chain: the claim's
// immutable path P no longer exists, but continued work at the relocated path
// Q is the member's final head, never the stale terminal head; and an
// unresolvable chain is unverifiable instead of "checkout removed".
//
//nolint:paralleltest // replaces the package-level resolveClaimRelocation seam
func TestUmbrellaMemberFollowsRelocationChain(t *testing.T) {
	shaA := strings.Repeat("a", 40)
	shaB := strings.Repeat("b", 40)
	restore := resolveClaimRelocation
	t.Cleanup(func() { resolveClaimRelocation = restore })

	original := filepath.Join(t.TempDir(), "original") // never created: moved away
	relocated := filepath.Join(t.TempDir(), "relocated")
	if err := os.MkdirAll(relocated, 0o700); err != nil {
		t.Fatal(err)
	}
	claim := workLogClaim{
		Version: 2, EffortID: "eff-r", RunID: "run-r", ClaimID: strings.Repeat("2", 64),
		Task: "task-r", Repository: "acme/app", Worktree: original, Branch: "feat/moved",
		Base: "main", BaseSHA: shaA, Lifecycle: "terminal", RecordedAt: time.Now().UTC(),
	}
	writeUmbrellaTestJSON(t, filepath.Join(relocated, workLogProjectionDirectory, workLogProjectionName), workLogProjection{
		Version: 1, EffortID: claim.EffortID, RunID: claim.RunID, ClaimID: claim.ClaimID, Lifecycle: "terminal",
	})
	if err := os.WriteFile(filepath.Join(relocated, ".git"), []byte("gitdir: /fake\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	terminal := &workLogTerminalRecord{Claim: claim, FinalCommit: shaA, Disposition: "not_landed"}
	rec := claimRecord{home: t.TempDir(), claim: claim, terminal: terminal}

	var gotHome string
	resolveClaimRelocation = func(home string, c workLogClaim) (settledRelocation, error) {
		gotHome = home
		if c.ClaimID != claim.ClaimID {
			t.Fatalf("resolved claim %q, want %q", c.ClaimID, claim.ClaimID)
		}
		return settledRelocation{workLogRelocationResolution: workLogRelocationResolution{repository: "acme/moved", worktree: relocated}}, nil
	}
	fake := runnertest.New(t)
	fake.ExpectArgv([]string{"git", "-C", relocated, "symbolic-ref", "--quiet", "--short", "HEAD"},
		runner.Result{CombinedOutput: claim.Branch + "\n"}, nil)
	fake.ExpectArgv([]string{"git", "-C", relocated, "rev-parse", "HEAD"},
		runner.Result{CombinedOutput: shaB + "\n"}, nil)
	member := memberFromClaim(withGitRunner(context.Background(), fake), rec)
	if gotHome != rec.home {
		t.Fatalf("relocation resolved against home %q, want %q", gotHome, rec.home)
	}
	if member.HeadSHA != shaB || member.BlockingReason != "" {
		t.Fatalf("relocated member = %+v, want continued head B %q (not terminal A)", member, shaB)
	}
	if member.Repository != "acme/moved" {
		t.Fatalf("relocated member repository = %q, want the relocation's destination", member.Repository)
	}

	// An unresolvable relocation chain must refuse, not fall back to terminal A.
	resolveClaimRelocation = func(string, workLogClaim) (settledRelocation, error) {
		return settledRelocation{}, errors.New("relocation receipt r1 does not continue the immutable claim path")
	}
	noGit := runnertest.New(t)
	member = memberFromClaim(withGitRunner(context.Background(), noGit), rec)
	if member.HeadSHA != "" || !strings.Contains(member.BlockingReason, "relocation chain") {
		t.Fatalf("unresolvable relocation member = %+v, want unverifiable relocation chain", member)
	}
	if noGit.CallCount() != 0 {
		t.Fatalf("unresolvable relocation ran %d git calls, want 0", noGit.CallCount())
	}
}

// An interrupted relocation leaves a durable intent without its completion
// receipt; the checkout (and work newer than its terminal record) may already
// sit at the destination, so the member is unverifiable rather than falling
// back to the stale terminal head. Uses a real pending-intent journal and the
// production resolver.
func TestUmbrellaMemberRefusesPendingRelocationIntent(t *testing.T) {
	t.Parallel()
	claim, source, destination := wtLogCovRelocationClaim(t)
	shaA := strings.Repeat("a", 40)
	claim.Lifecycle = "terminal"
	home := t.TempDir()
	run, _, err := openWorkLogRun(home, claim.EffortID, claim.RunID, true)
	if err != nil {
		t.Fatal(err)
	}
	wtLogCovWriteRelocationFile(t, run, relocationIntentName(claim.ClaimID, "op-1"), workLogRelocationIntent{
		Version: 1, Type: workLogRelocationIntentType, OperationID: "op-1",
		ClaimID: claim.ClaimID, Task: claim.Task, Repository: claim.Repository, Branch: claim.Branch,
		HeadSHA: shaA, Source: source, Destination: destination, To: "local", At: time.Now().UTC(),
	})
	_ = run.Close()
	terminal := &workLogTerminalRecord{Claim: claim, FinalCommit: shaA, Disposition: "not_landed"}
	noGit := runnertest.New(t)
	member := memberFromClaim(withGitRunner(context.Background(), noGit), claimRecord{home: home, claim: claim, terminal: terminal})
	if member.HeadSHA != "" || !strings.Contains(member.BlockingReason, "relocation op-1 is pending") {
		t.Fatalf("member with pending relocation = %+v, want unverifiable pending relocation", member)
	}
	if noGit.CallCount() != 0 {
		t.Fatalf("pending relocation ran %d git calls, want 0", noGit.CallCount())
	}
}

// The settled resolver refuses when the claim's Work Log run or its
// relocation journal cannot be read.
func TestResolveSettledRelocationChainReadFailures(t *testing.T) {
	t.Parallel()
	claim, source, destination := wtLogCovRelocationClaim(t)
	if _, err := resolveSettledRelocationChain(t.TempDir(), claim); err == nil {
		t.Fatal("missing Work Log run was accepted")
	}
	home := t.TempDir()
	run, _, err := openWorkLogRun(home, claim.EffortID, claim.RunID, true)
	if err != nil {
		t.Fatal(err)
	}
	wtLogCovWriteRelocationFile(t, run, relocationIntentName(claim.ClaimID, "op-other"), workLogRelocationIntent{
		Version: 1, Type: workLogRelocationIntentType, OperationID: "op-1",
		ClaimID: claim.ClaimID, Task: claim.Task, Repository: claim.Repository, Branch: claim.Branch,
		HeadSHA: "head", Source: source, Destination: destination, To: "local", At: time.Now().UTC(),
	})
	_ = run.Close()
	if _, err := resolveSettledRelocationChain(home, claim); err == nil {
		t.Fatal("misnamed relocation intent was accepted")
	}
	// A never-relocated claim with a run directory resolves to its own path.
	plain := t.TempDir()
	if err := os.MkdirAll(filepath.Join(plain, "worklogs", claim.EffortID, "runs", claim.RunID), 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := resolveSettledRelocationChain(plain, claim)
	if err != nil || resolved.worktree != filepath.Clean(claim.Worktree) {
		t.Fatalf("never-relocated claim resolved to (%+v, %v), want its own path", resolved, err)
	}
}

// A relocation that starts after the first journal read and moves the
// checkout away is caught by the re-read before any terminal fallback: a
// pending intent or a changed location refuses instead of accepting the stale
// terminal head.
//
//nolint:paralleltest // replaces the package-level resolveClaimRelocation seam
func TestUmbrellaMemberRereadsRelocationBeforeTerminalFallback(t *testing.T) {
	shaA := strings.Repeat("a", 40)
	restore := resolveClaimRelocation
	t.Cleanup(func() { resolveClaimRelocation = restore })
	gone := filepath.Join(t.TempDir(), "moved-away") // never created: moved mid-inspection
	claim := workLogClaim{
		Version: 2, EffortID: "eff-c", RunID: "run-c", ClaimID: strings.Repeat("3", 64),
		Task: "task-c", Repository: "acme/app", Worktree: gone, Branch: "feat/race",
		Base: "main", BaseSHA: shaA, Lifecycle: "terminal", RecordedAt: time.Now().UTC(),
	}
	rec := claimRecord{home: t.TempDir(), claim: claim,
		terminal: &workLogTerminalRecord{Claim: claim, FinalCommit: shaA, Disposition: "not_landed"}}
	at := func(repository, worktree, key string) settledRelocation {
		return settledRelocation{workLogRelocationResolution: workLogRelocationResolution{repository: repository, worktree: worktree}, journalKey: key}
	}
	settled := at(claim.Repository, gone, "")

	cases := []struct {
		name   string
		second func() (settledRelocation, error)
		want   string
	}{
		{"intent recorded between reads", func() (settledRelocation, error) {
			return settledRelocation{}, errors.New("relocation op-9 is pending (interrupted move)")
		}, "relocation op-9 is pending"},
		{"move completed between reads", func() (settledRelocation, error) {
			return at(claim.Repository, "/elsewhere", "op-1"), nil
		}, "relocated during inspection"},
		{"repository moved between reads", func() (settledRelocation, error) {
			return at("acme/other", gone, "op-1"), nil
		}, "relocated during inspection"},
		{"move and reversal (P->Q->P) between reads", func() (settledRelocation, error) {
			return at(claim.Repository, gone, "op-1,op-2"), nil
		}, "relocated during inspection"},
	}
	for _, tc := range cases {
		calls := 0
		resolveClaimRelocation = func(string, workLogClaim) (settledRelocation, error) {
			calls++
			if calls == 1 {
				return settled, nil
			}
			return tc.second()
		}
		member := memberFromClaim(withGitRunner(context.Background(), runnertest.New(t)), rec)
		if member.HeadSHA != "" || !strings.Contains(member.BlockingReason, tc.want) {
			t.Fatalf("%s: member = %+v, want refusal containing %q", tc.name, member, tc.want)
		}
		if calls != 2 {
			t.Fatalf("%s: relocation resolved %d times, want 2 (initial + re-read)", tc.name, calls)
		}
	}

	// A stable journal still allows the corroborated terminal fallback.
	resolveClaimRelocation = func(string, workLogClaim) (settledRelocation, error) { return settled, nil }
	if member := memberFromClaim(withGitRunner(context.Background(), runnertest.New(t)), rec); member.HeadSHA != shaA {
		t.Fatalf("stable journal member = %+v, want terminal head A", member)
	}
}

// A completed-chain failure after the pending check passes is propagated.
//
//nolint:paralleltest // replaces the package-level resolveCompletedRelocationChain seam
func TestResolveSettledRelocationChainPropagatesChainFailure(t *testing.T) {
	restore := resolveCompletedRelocationChain
	t.Cleanup(func() { resolveCompletedRelocationChain = restore })
	resolveCompletedRelocationChain = func(string, workLogClaim) (workLogRelocationResolution, error) {
		return workLogRelocationResolution{}, errors.New("receipt does not continue the chain")
	}
	claim, _, _ := wtLogCovRelocationClaim(t)
	home := umbrellaTestRunHome(t, claim)
	if _, err := resolveSettledRelocationChain(home, claim); err == nil || !strings.Contains(err.Error(), "does not continue") {
		t.Fatalf("resolveSettledRelocationChain err = %v, want the chain failure", err)
	}
}

// Umbrella lookups by task or pull request report "no umbrella" when the WB
// home cannot be resolved, rather than guessing.
func TestUmbrellaLookupsRefuseUnresolvableHome(t *testing.T) {
	t.Parallel()
	if got := UmbrellaForTask("bad\x00root", "task"); got != "" {
		t.Fatalf("UmbrellaForTask with unresolvable home = %q, want empty", got)
	}
	if ref, task, ok := UmbrellaForPullRequest("bad\x00root", "acme/app", 1, "acme/app", "feat", nil); ok || task != "" || ref != (umbrella.Ref{}) {
		t.Fatalf("UmbrellaForPullRequest with unresolvable home = (%v, %q, %v), want none", ref, task, ok)
	}
}

// The production settled resolver keys the journal by its operations: a real
// bound P->Q->P round trip resolves to the original endpoint P with a key that
// differs from the never-relocated journal, and repeated reads agree.
func TestResolveSettledRelocationChainKeysRoundTrip(t *testing.T) {
	t.Parallel()
	claim, source, destination := wtLogCovRelocationClaim(t)
	home := t.TempDir()
	_, runPath, err := openWorkLogRun(home, claim.EffortID, claim.RunID, true)
	if err != nil {
		t.Fatal(err)
	}
	before, err := resolveSettledRelocationChain(home, claim)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(runPath, "relocations"), 0o700); err != nil {
		t.Fatal(err)
	}
	fixture := repositoryRelocationReceiptFixture{home: home, claim: claim, directory: filepath.Join(runPath, "relocations")}
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	out := workLogRelocationIntent{Version: 1, Type: workLogRelocationIntentType, OperationID: "op-1",
		ClaimID: claim.ClaimID, Task: claim.Task, Repository: claim.Repository, Branch: claim.Branch,
		HeadSHA: strings.Repeat("b", 40), Source: source, Destination: destination, To: "local", At: at}
	back := out
	back.OperationID, back.Source, back.Destination, back.At = "op-2", destination, source, at.Add(time.Minute)
	journalTailWriteBoundPair(t, fixture, out)
	journalTailWriteBoundPair(t, fixture, back)

	after, err := resolveSettledRelocationChain(home, claim)
	if err != nil {
		t.Fatal(err)
	}
	if after.worktree != before.worktree || after.repository != before.repository {
		t.Fatalf("round trip endpoint = (%s, %s), want original (%s, %s)", after.worktree, after.repository, before.worktree, before.repository)
	}
	if after.journalKey == before.journalKey || after.journalKey != "op-1,op-2" {
		t.Fatalf("round trip journal key = %q (before %q), want a changed key op-1,op-2", after.journalKey, before.journalKey)
	}
	again, err := resolveSettledRelocationChain(home, claim)
	if err != nil || again.journalKey != after.journalKey {
		t.Fatalf("repeated read key = (%q, %v), want stable %q", again.journalKey, err, after.journalKey)
	}
}
