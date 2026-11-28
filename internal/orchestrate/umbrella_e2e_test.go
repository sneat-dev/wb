//go:build e2e

package orchestrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/worktrees"
)

//nolint:paralleltest // engine fixture installs process-wide hosted metadata scripts and t.Setenv.
func TestE2EWorktreeMergeIntegrationCommitTrailerAndHandoffAfterLandWithoutCleanup(t *testing.T) {
	fixture := newEngineFixture(t)
	first := createMergeSource(t, fixture, "umb-merge-a", "feature/umb-merge-a", "a.txt", "a\n")
	second := createMergeSource(t, fixture, "umb-merge-b", "feature/umb-merge-b", "b.txt", "b\n")

	ref := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#845"}
	if _, err := worktrees.SetTaskUmbrella(context.Background(), fixture.githubDir, "umb-merge-a", ref); err != nil {
		t.Fatalf("SetTaskUmbrella(a): %v", err)
	}
	if _, err := worktrees.SetTaskUmbrella(context.Background(), fixture.githubDir, "umb-merge-b", ref); err != nil {
		t.Fatalf("SetTaskUmbrella(b): %v", err)
	}

	// Integrating two divergent umbrella-bound sources produces a WB merge commit with Wb-Umbrella trailer.
	receipt, err := PrepareWorktreeMerge(context.Background(), WorktreeMergePrepareOptions{
		ProjectsRoot: fixture.githubDir,
		Sources:      []string{first.WorktreeDir, second.WorktreeDir},
		Target:       "main",
		Model:        "test-model",
		AgentRuntime: "test",
	})
	if err != nil {
		t.Fatalf("PrepareWorktreeMerge: %v", err)
	}
	mergeMsg := runEngineGit(t, receipt.Candidate.Worktree, "log", "-1", "--format=%B", receipt.Candidate.SHA)
	if !strings.Contains(mergeMsg, "Wb-Umbrella: github:sneat-co/backstage#845") {
		t.Fatalf("integration merge commit lacks Wb-Umbrella trailer:\n%s", mergeMsg)
	}

	// Land without cleanup (--cleanup=false): posts informational status comments and carries trailer on target.
	var posted []string
	providers := umbrella.DefaultProviders(func(_ context.Context, args ...string) umbrella.CommandResult {
		posted = append(posted, strings.Join(args, " "))
		return umbrella.CommandResult{Stdout: []byte(`{"id":1}`)}
	})
	installWorktreeMergeDirectGH(t)
	t.Setenv("WB_TEST_TARGET_SHA", receipt.Candidate.SHA)
	landed, err := LandWorktreeMerge(context.Background(), WorktreeMergeLandOptions{
		ProjectsRoot:      fixture.githubDir,
		Receipt:           receipt.ReceiptPath,
		Route:             WorktreeMergeRouteAuto,
		Cleanup:           false,
		Timeout:           5 * time.Second,
		CheckPollInterval: time.Millisecond,
		UmbrellaProviders: providers,
	})
	if err != nil || landed.Status != WorktreeMergeLanded {
		t.Fatalf("LandWorktreeMerge(--cleanup=false) = (%+v, %v)", landed, err)
	}
	if len(posted) != 2 {
		t.Fatalf("expected 2 umbrella status comments, got %d: %v", len(posted), posted)
	}
	// Verify the landed target commit itself carries the trailer.
	targetMsg := runEngineGit(t, fixture.canonical, "log", "-1", "--format=%B", landed.LandingSHA)
	if !strings.Contains(targetMsg, "Wb-Umbrella: github:sneat-co/backstage#845") {
		t.Fatalf("landed target merge commit lacks Wb-Umbrella trailer:\n%s", targetMsg)
	}

	// Round-2 Finding #1 E2E regression: hand off the retained checkout, add unlanded work,
	// and verify the successor stays unready (not closed by the old landing receipt) until its own PR merges!
	if _, err := worktrees.LogHandoff(context.Background(), worktrees.LogHandoffOptions{
		ProjectsRoot: fixture.githubDir,
		Worktree:     first.WorktreeDir,
		Successor:    "agent-successor",
		Model:        "test-model-2",
		Summary:      "continue on retained checkout",
		Apply:        true,
	}); err != nil {
		t.Fatalf("LogHandoff: %v", err)
	}
	if err := os.WriteFile(filepath.Join(first.WorktreeDir, "followup.txt"), []byte("unlanded\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runEngineGit(t, first.WorktreeDir, "add", "followup.txt")
	runEngineGit(t, first.WorktreeDir, "commit", "-m", "feat: unlanded successor work")
	successorHead := strings.TrimSpace(runEngineGit(t, first.WorktreeDir, "rev-parse", "HEAD"))

	members, err := worktrees.UmbrellaMembers(fixture.githubDir, ref)
	if err != nil || len(members) != 2 {
		t.Fatalf("UmbrellaMembers = (%+v, %v)", members, err)
	}
	// Verify against fake gh where only an older PR merged before handoff and branch moved to successorHead -> refused!
	oldMergeAt := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	fakeGH := func(_ context.Context, args ...string) umbrella.CommandResult {
		key := strings.Join(args, " ")
		switch key {
		case "api repos/acme/repo":
			return umbrella.CommandResult{Stdout: []byte(`{"default_branch":"main"}`)}
		case "api repos/acme/repo/git/ref/heads/feature/umb-merge-a":
			return umbrella.CommandResult{Stdout: []byte(`{"object":{"sha":"` + successorHead + `","type":"commit"}}`)}
		case "api repos/acme/repo/pulls?state=all&head=acme%3Afeature%2Fumb-merge-a&per_page=100":
			return umbrella.CommandResult{Stdout: []byte(`[{"number":10,"state":"closed","merged_at":"` + oldMergeAt + `","merge_commit_sha":"` + landed.LandingSHA + `","head":{"ref":"feature/umb-merge-a","sha":"` + receipt.Sources[0].SHA + `","repo":{"full_name":"acme/repo"}}}]`)}
		case "api repos/acme/repo/git/ref/heads/feature/umb-merge-b":
			return umbrella.CommandResult{Stderr: []byte("404"), Err: errors.New("404")}
		case "api repos/acme/repo/pulls?state=all&head=acme%3Afeature%2Fumb-merge-b&per_page=100":
			return umbrella.CommandResult{Stdout: []byte(`[{"number":11,"state":"closed","merged_at":"` + time.Now().UTC().Add(time.Minute).Format(time.RFC3339) + `","merge_commit_sha":"` + landed.LandingSHA + `","head":{"ref":"feature/umb-merge-b","sha":"` + receipt.Sources[1].SHA + `","repo":{"full_name":"acme/repo"}}}]`)}
		case "api repos/acme/repo/compare/" + landed.LandingSHA + "...main":
			return umbrella.CommandResult{Stdout: []byte(`{"status":"identical"}`)}
		default:
			return umbrella.CommandResult{Stderr: []byte("404"), Err: errors.New("404")}
		}
	}
	verified := umbrella.VerifyGitHubMembers(context.Background(), fakeGH, members)
	if umbrella.AllMembersReady(verified) {
		t.Fatalf("handed-off successor with unlanded work was falsely marked ready: %+v", verified)
	}
}
