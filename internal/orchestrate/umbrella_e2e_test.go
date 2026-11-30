//go:build e2e

package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/worktreebranches"
	"github.com/sneat-dev/wb/internal/worktrees"
)

func gitBackedGitHubExecutor(t *testing.T, bareRemote, slug, defaultBranch string) umbrella.GitHubExecutor {
	t.Helper()
	run := runner.Real{}
	return func(ctx context.Context, args ...string) umbrella.CommandResult {
		if len(args) != 2 || args[0] != "api" {
			return umbrella.CommandResult{Stderr: []byte("unexpected gh call: " + strings.Join(args, " ")), Err: errors.New("unexpected call")}
		}
		endpoint := args[1]
		repoPrefix := "repos/" + slug
		if endpoint == repoPrefix {
			return umbrella.CommandResult{Stdout: []byte(`{"default_branch":"` + defaultBranch + `"}`)}
		}
		if strings.HasPrefix(endpoint, repoPrefix+"/git/matching-refs/") {
			prefix := strings.TrimPrefix(endpoint, repoPrefix+"/git/matching-refs/")
			res, err := run.Run(ctx, bareRemote, "git", "for-each-ref", "--format=%(refname)", "refs/"+prefix)
			if err != nil {
				return umbrella.CommandResult{Stderr: []byte(res.Stderr), Err: err}
			}
			type refItem struct {
				Ref string `json:"ref"`
			}
			var items []refItem
			for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
				if line = strings.TrimSpace(line); line != "" {
					items = append(items, refItem{Ref: line})
				}
			}
			raw, _ := json.Marshal(items)
			return umbrella.CommandResult{Stdout: raw}
		}
		if strings.HasPrefix(endpoint, repoPrefix+"/compare/") {
			pair := strings.TrimPrefix(endpoint, repoPrefix+"/compare/")
			baseRef, headSHA, ok := strings.Cut(pair, "...")
			if !ok {
				return umbrella.CommandResult{Stderr: []byte("invalid compare pair"), Err: errors.New("invalid compare pair")}
			}
			baseCommit, err := run.Run(ctx, bareRemote, "git", "rev-parse", "--verify", baseRef+"^{commit}")
			if err != nil {
				return umbrella.CommandResult{Stderr: []byte("unknown base ref: " + baseRef), Err: err}
			}
			headCommit, err := run.Run(ctx, bareRemote, "git", "rev-parse", "--verify", headSHA+"^{commit}")
			if err != nil {
				return umbrella.CommandResult{Stderr: []byte("unknown head commit: " + headSHA), Err: err}
			}
			if strings.TrimSpace(baseCommit.Stdout) == strings.TrimSpace(headCommit.Stdout) {
				return umbrella.CommandResult{Stdout: []byte(`{"status":"identical"}`)}
			}
			counts, err := run.Run(ctx, bareRemote, "git", "rev-list", "--left-right", "--count", baseRef+"..."+headSHA)
			if err != nil {
				return umbrella.CommandResult{Stderr: []byte(counts.Stderr), Err: err}
			}
			fields := strings.Fields(counts.Stdout)
			if len(fields) != 2 {
				return umbrella.CommandResult{Stderr: []byte("unexpected rev-list output"), Err: errors.New("unexpected rev-list output")}
			}
			left, _ := strconv.Atoi(fields[0])
			right, _ := strconv.Atoi(fields[1])
			status := "diverged"
			switch {
			case left == 0 && right == 0:
				status = "identical"
			case right == 0:
				status = "behind"
			case left == 0:
				status = "ahead"
			}
			return umbrella.CommandResult{Stdout: []byte(`{"status":"` + status + `"}`)}
		}
		return umbrella.CommandResult{Stderr: []byte("unexpected endpoint: " + endpoint), Err: errors.New("unexpected endpoint")}
	}
}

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

	// Land directly without cleanup (--cleanup=false): posts informational status comments and carries trailer on target.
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
	targetMsg := runEngineGit(t, fixture.canonical, "log", "-1", "--format=%B", landed.LandingSHA)
	if !strings.Contains(targetMsg, "Wb-Umbrella: github:sneat-co/backstage#845") {
		t.Fatalf("landed target merge commit lacks Wb-Umbrella trailer:\n%s", targetMsg)
	}

	// Real git containment verification immediately after direct batch landing (no PRs at all!):
	// both members' source commits are merge-contained in origin/main -> ReadyToClose=true.
	ghExec := gitBackedGitHubExecutor(t, fixture.repository.CloneURL, fixture.repository.Slug, "main")
	membersAfterLand, err := worktrees.UmbrellaMembers(fixture.githubDir, ref)
	if err != nil || len(membersAfterLand) != 2 {
		t.Fatalf("UmbrellaMembers after land = (%+v, %v)", membersAfterLand, err)
	}
	verifiedAfterLand := umbrella.VerifyGitHubMembers(context.Background(), ghExec, membersAfterLand)
	if !umbrella.AllMembersReady(verifiedAfterLand) {
		t.Fatalf("direct batch landing should verify both members ready via main containment: %+v", verifiedAfterLand)
	}
	for _, m := range verifiedAfterLand {
		if m.State != "landed in main" {
			t.Fatalf("expected state 'landed in main', got %+v", m)
		}
	}

	// Hand off retained checkout, commit additional unlanded work D, and verify closure is refused!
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

	membersAfterHandoff, err := worktrees.UmbrellaMembers(fixture.githubDir, ref)
	if err != nil || len(membersAfterHandoff) != 2 {
		t.Fatalf("UmbrellaMembers after handoff = (%+v, %v)", membersAfterHandoff, err)
	}
	// Unpushed follow-up commit -> refused!
	verifiedUnpushed := umbrella.VerifyGitHubMembers(context.Background(), ghExec, membersAfterHandoff)
	if umbrella.AllMembersReady(verifiedUnpushed) {
		t.Fatalf("unpushed successor work was falsely marked ready: %+v", verifiedUnpushed)
	}

	// Pushing follow-up commit to default branch-preserving retirement ref `refs/heads/retired/...`
	// (as produced by `wb worktree retire --preserve branch`) proves containment and unlocks closure!
	retiredBranch := worktreebranches.RetiredBranchDestination(time.Now().UTC(), "feature/umb-merge-a", successorHead)
	runEngineGit(t, first.WorktreeDir, "push", "origin", "HEAD:refs/heads/"+retiredBranch)
	verifiedRetired := umbrella.VerifyGitHubMembers(context.Background(), ghExec, membersAfterHandoff)
	if !umbrella.AllMembersReady(verifiedRetired) {
		t.Fatalf("branch-preserving retirement should verify ready: %+v", verifiedRetired)
	}
	if verifiedRetired[0].State != "archived at "+retiredBranch || verifiedRetired[0].RestorePointer != "refs/heads/"+retiredBranch {
		t.Fatalf("retired member = %+v, want archived at %s", verifiedRetired[0], retiredBranch)
	}
}
