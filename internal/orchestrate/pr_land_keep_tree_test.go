package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
)

// treeStubGit answers RevParse("<sha>^{tree}") from a table, so the #1106
// tree proof can be judged without a real repository.
type treeStubGit struct {
	Git
	trees map[string]string
	err   map[string]error
}

func (g treeStubGit) RevParse(_ context.Context, _ string, revision string) (string, error) {
	sha := strings.TrimSuffix(revision, "^{tree}")
	return g.trees[sha], g.err[sha]
}

// #1106: a --keep-commits rewrite merges under the approval of the landed
// head only when WB proves it carries that head's content, and the proof is
// judged before anything is published.
func TestRewrittenHeadTreeRefusalBindsOnlyProvenContent(t *testing.T) {
	t.Parallel()
	const (
		base      = "base000000000000000000000000000000000000"
		landed    = "land000000000000000000000000000000000000"
		rewritten = "rewr000000000000000000000000000000000000"
	)
	mergeTree := []string{"git", "merge-tree", "--write-tree", base, landed}
	for _, row := range []struct {
		name        string
		trees       map[string]string
		readErr     map[string]error
		merge       *runner.Result
		mergeErr    error
		wantCode    string
		wantCommand string
	}{
		{name: "same tree", trees: map[string]string{landed: "T1", rewritten: "T1"}},
		{name: "a behind head proven by a clean merge of the base", trees: map[string]string{landed: "T1", rewritten: "T2"},
			merge: &runner.Result{Stdout: "T2\n"}},
		{name: "different content", trees: map[string]string{landed: "T1", rewritten: "T2"},
			merge: &runner.Result{Stdout: "T3\n"}, wantCode: LandRefusalReviewStale},
		{name: "a merge of the base conflicts", trees: map[string]string{landed: "T1", rewritten: "T2"},
			merge: &runner.Result{Stdout: "T2\nconflict\n", ExitCode: 1}, mergeErr: errors.New("exit status 1"), wantCode: LandRefusalReviewStale},
		// A conflicted exit observed only after the call was stopped is no
		// verdict: the review stays unverified, never stale.
		{name: "a conflict reported after the merge was stopped", trees: map[string]string{landed: "T1", rewritten: "T2"},
			merge: &runner.Result{Stdout: "T2\nconflict\n", ExitCode: 1}, mergeErr: fmt.Errorf("%w: %w", errors.New("exit status 1"), context.DeadlineExceeded), wantCode: LandRefusalReviewUnverified},
		{name: "merge-tree cannot run", trees: map[string]string{landed: "T1", rewritten: "T2"},
			merge: &runner.Result{ExitCode: 128}, mergeErr: errors.New("exit status 128"), wantCode: LandRefusalReviewUnverified},
		{name: "rewritten tree unreadable", readErr: map[string]error{rewritten: errors.New("bad object")}, wantCode: LandRefusalReviewUnverified},
		{name: "landed tree unreadable", trees: map[string]string{rewritten: "T2"},
			readErr: map[string]error{landed: errors.New("bad object")}, wantCode: LandRefusalReviewUnverified},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := runnertest.New(t)
			if row.merge != nil {
				run.ExpectArgv(mergeTree, *row.merge, row.mergeErr)
			}
			refusal := rewrittenHeadTreeRefusal(context.Background(), treeStubGit{trees: row.trees, err: row.readErr}, run,
				"/scratch", "acme/app", base, landed, rewritten, 7, "it's reviewed.md")
			if row.wantCode == "" {
				if refusal != nil {
					t.Fatalf("proven rewrite refused: %+v", refusal)
				}
				return
			}
			if refusal == nil || refusal.code != row.wantCode {
				t.Fatalf("refusal = %+v, want %s", refusal, row.wantCode)
			}
			if refusal.command != "wb pr land acme/app#7 --approved-by 'it'\\''s reviewed.md'" {
				t.Fatalf("command = %q", refusal.command)
			}
			if !strings.Contains(refusal.reason, "nothing was published") {
				t.Fatalf("reason = %q", refusal.reason)
			}
		})
	}
}

func TestRewrittenHeadTreeRefusalNamesNoApprovalForAMechanicalLanding(t *testing.T) {
	t.Parallel()
	refusal := rewrittenHeadTreeRefusal(context.Background(), treeStubGit{err: map[string]error{"r": errors.New("bad object")}},
		runnertest.New(t), "/scratch", "acme/app", "b", "l", "r", 7, " ")
	if refusal == nil || refusal.command != "wb pr land acme/app#7" {
		t.Fatalf("refusal = %+v", refusal)
	}
}
