package orchestrate

import (
	"context"
	"errors"
	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/worktrees"
	"strconv"
	"strings"
	"testing"
)

func TestBoundSourceLeasedDeletionRefusesAForeignCapturedURL(t *testing.T) {
	t.Parallel()
	fake := runnertest.New(t)
	fake.Expect(func(call runnertest.Call) bool { return call.Name == "git" }, runner.Result{CombinedOutput: "https://github.com/foreign/repo.git"}, nil)
	view := orchCovPullRequestView(t, `{"head":{"ref":"source","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`)
	deleted, err := deleteRemoteBranch(t.Context(), fake, t.TempDir(), "acme/app", view, view, landOwnerHead, worktrees.MergeReceiptCleanupProof{RemoteRepository: "acme/app"})
	if deleted || err == nil || !strings.Contains(err.Error(), "explicit GitHub repository") {
		t.Fatalf("foreign leased URL accepted: %t %v", deleted, err)
	}
	if fake.CallCount() != 1 {
		t.Fatal("foreign URL reached a push")
	}
}

func TestBoundSourceRefusesAnOverflowingSelectorBeforeAnyMutation(t *testing.T) {
	t.Parallel()
	number := strings.Repeat("9", 100)
	raw := `{"number":7,"merged":true,"merge_commit_sha":"` + landOwnerHead + `","head":{"ref":"source","sha":"` + landOwnerHead + `"},"base":{"ref":"main"}}`
	ctx := githubobserver.WithReader(t.Context(), githubobserver.Reader{Get: func(_ context.Context, r githubobserver.GetRequest) (githubobserver.Response, error) {
		body := raw
		if strings.Contains(r.Endpoint, "/compare/") {
			body = `{"status":"identical"}`
		}
		return githubobserver.Response{Body: []byte(body)}, nil
	}})
	view := orchCovPullRequestView(t, raw)
	_, err := finalizeLandedPullRequest(ctx, PullRequestLandOptions{Repository: "acme/app", SourceWorktree: "/explicit"}, PullRequestLandResult{Evidence: map[string]string{}}, view, landOwnerHead, number)
	var parse *strconv.NumError
	if !errors.As(err, &parse) {
		t.Fatalf("overflowing selector accepted: %v", err)
	}
}
