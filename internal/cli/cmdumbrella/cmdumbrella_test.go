package cmdumbrella

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/umbrella"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeclaims"
	"github.com/sneat-dev/wb/internal/worktreeretire"
	"github.com/sneat-dev/wb/internal/worktrees"
)

type testExitError struct {
	code    int
	message string
}

func (e *testExitError) Error() string { return e.message }

func testRuntime(projectsRoot string) shared.Runtime {
	return shared.Runtime{
		Flags: func() shared.Flags {
			return shared.Flags{ProjectsRoot: projectsRoot}
		},
		ExitError: func(code int, message string) error {
			return &testExitError{code: code, message: message}
		},
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

type nthFailWriter struct {
	failAt int
	calls  int
}

func (w *nthFailWriter) Write(p []byte) (int, error) {
	w.calls++
	if w.calls == w.failAt {
		return 0, errors.New("write failed")
	}
	return len(p), nil
}

func fakeGitHubProviders(t *testing.T, state string, closeErr error, routes map[string]umbrella.CommandResult, calls *[][]string) *umbrella.Registry {
	t.Helper()
	return umbrella.DefaultProviders(func(_ context.Context, args ...string) umbrella.CommandResult {
		if calls != nil {
			*calls = append(*calls, append([]string(nil), args...))
		}
		key := strings.Join(args, " ")
		if res, ok := routes[key]; ok {
			return res
		}
		if len(args) == 2 && args[0] == "api" && strings.Contains(args[1], "/issues/") {
			return umbrella.CommandResult{Stdout: []byte(`{"state":"` + state + `"}`)}
		}
		if len(args) >= 4 && args[0] == "api" && args[1] == "--method" {
			if closeErr != nil {
				return umbrella.CommandResult{Stderr: []byte(closeErr.Error()), Err: closeErr}
			}
			return umbrella.CommandResult{Stdout: []byte(`{"state":"closed"}`)}
		}
		return umbrella.CommandResult{Stderr: []byte("404 Not Found"), Err: errors.New("404 Not Found")}
	})
}

func readyRoutes(t *testing.T) map[string]umbrella.CommandResult {
	t.Helper()
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	merge1 := "0123456789abcdef0123456789abcdef01234567"
	merge2 := "2222222222222222222222222222222222222222"
	now := time.Now().UTC().Format(time.RFC3339)
	return map[string]umbrella.CommandResult{
		"api repos/sneat-co/backstage":                                                                   {Stdout: []byte(`{"default_branch":"main"}`)},
		"api repos/sneat-co/backstage/git/ref/heads/cross-repo-umbrella-issue":                           {Stderr: []byte("404 Not Found"), Err: errors.New("404")},
		"api repos/sneat-co/backstage/pulls/846":                                                         {Stdout: []byte(`{"number":846,"html_url":"https://github.com/sneat-co/backstage/pull/846","state":"closed","merged":true,"merged_at":"` + now + `","merge_commit_sha":"` + merge1 + `","head":{"ref":"cross-repo-umbrella-issue","sha":"` + sha1 + `","repo":{"full_name":"sneat-co/backstage"}}}`)},
		"api repos/sneat-co/backstage/compare/" + merge1 + "...main":                                     {Stdout: []byte(`{"status":"ahead"}`)},
		"api repos/trakhimenok/workbench":                                                                {Stdout: []byte(`{"default_branch":"main"}`)},
		"api repos/trakhimenok/workbench/git/ref/heads/cross-repo-umbrella-issue":                        {Stderr: []byte("404 Not Found"), Err: errors.New("404")},
		"api repos/trakhimenok/workbench/pulls/33":                                                       {Stdout: []byte(`{"number":33,"html_url":"https://github.com/trakhimenok/workbench/pull/33","state":"closed","merged":true,"merged_at":"` + now + `","merge_commit_sha":"` + merge2 + `","head":{"ref":"cross-repo-umbrella-issue","sha":"` + sha2 + `","repo":{"full_name":"trakhimenok/workbench"}}}`)},
		"api repos/trakhimenok/workbench/compare/" + merge2 + "...main":                                  {Stdout: []byte(`{"status":"identical"}`)},
		"api repos/sneat-dev/wb":                                                                         {Stdout: []byte(`{"default_branch":"main"}`)},
		"api repos/sneat-dev/wb/git/ref/heads/cross-repo-umbrella-issue":                                 {Stderr: []byte("404 Not Found"), Err: errors.New("404")},
		"api repos/sneat-dev/wb/pulls?state=all&head=sneat-dev%3Across-repo-umbrella-issue&per_page=100": {Stdout: []byte(`[]`)},
		"api repos/sneat-dev/wb/git/matching-refs/tags/retired/":                                         {Stdout: []byte(`[{"ref":"refs/tags/retired/wb","object":{"sha":"` + sha1 + `","type":"commit"}}]`)},
		"api repos/o/r":                               {Stdout: []byte(`{"default_branch":"main"}`)},
		"api repos/o/r/git/ref/heads/feat":            {Stderr: []byte("404 Not Found"), Err: errors.New("404")},
		"api repos/o/r/pulls/1":                       {Stdout: []byte(`{"number":1,"state":"closed","merged":true,"merged_at":"` + now + `","merge_commit_sha":"` + merge1 + `","head":{"ref":"feat","sha":"` + sha1 + `","repo":{"full_name":"o/r"}}}`)},
		"api repos/o/r/compare/" + merge1 + "...main": {Stdout: []byte(`{"status":"identical"}`)},
	}
}

func TestUmbrellaShowDisplaysStateMembersAndCloseOffer(t *testing.T) {
	t.Parallel()
	sha1 := strings.Repeat("1", 40)
	members := []umbrella.Member{
		{
			Task:        "cross-repo-umbrella-issue",
			Repository:  "sneat-co/backstage",
			Branch:      "cross-repo-umbrella-issue",
			PullRequest: 846,
			State:       "active",
		},
		{
			Task:       "cross-repo-umbrella-issue",
			Repository: "sneat-dev/wb",
			Branch:     "cross-repo-umbrella-issue",
			HeadSHA:    sha1,
			State:      "retired",
		},
	}

	var out bytes.Buffer
	cmd := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), nil),
		Members: func(projectsRoot string, ref umbrella.Ref) ([]umbrella.Member, error) {
			if projectsRoot != "/projects" || ref.String() != "github:sneat-co/backstage#845" {
				t.Fatalf("Members(%q, %q)", projectsRoot, ref.String())
			}
			return members, nil
		},
	})
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"show", "sneat-co/backstage#845"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("umbrella show text: %v", err)
	}
	for _, want := range []string{
		"umbrella: github:sneat-co/backstage#845 (sneat-co/backstage#845)",
		"state:    open",
		"members:  2",
		"0123456789ab",
		"refs/tags/retired/wb",
		"next: wb umbrella close sneat-co/backstage#845 --apply",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("show output missing %q:\n%s", want, out.String())
		}
	}

	// JSON output
	out.Reset()
	cmdJSON := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return members, nil },
	})
	cmdJSON.SetOut(&out)
	cmdJSON.SetArgs([]string{"show", "github:sneat-co/backstage#845", "--format", "json"})
	if err := cmdJSON.Execute(); err != nil {
		t.Fatalf("umbrella show json: %v", err)
	}
	var doc ShowDocument
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("decode show json: %v", err)
	}
	if !doc.ReadyToClose || doc.CloseCommand != "wb umbrella close sneat-co/backstage#845 --apply" || len(doc.Members) != 2 {
		t.Fatalf("unexpected show json doc: %+v", doc)
	}

	// Empty members text output
	out.Reset()
	cmdEmpty := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, nil, nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return nil, nil },
	})
	cmdEmpty.SetOut(&out)
	cmdEmpty.SetArgs([]string{"show", "sneat-co/backstage#845"})
	if err := cmdEmpty.Execute(); err != nil {
		t.Fatalf("umbrella show empty: %v", err)
	}
	if !strings.Contains(out.String(), "no recorded members") {
		t.Fatalf("expected 'no recorded members', got:\n%s", out.String())
	}

	// Show with active (unmerged) member omits close offer.
	out.Reset()
	cmdActive := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, map[string]umbrella.CommandResult{
			"api repos/o/r":                                           {Stdout: []byte(`{"default_branch":"main"}`)},
			"api repos/o/r/git/ref/heads/wip":                         {Stderr: []byte("404"), Err: errors.New("404")},
			"api repos/o/r/pulls?state=all&head=o%3Awip&per_page=100": {Stdout: []byte(`[]`)},
		}, nil),
		Members: func(string, umbrella.Ref) ([]umbrella.Member, error) {
			return []umbrella.Member{{Task: "t", Repository: "o/r", Branch: "wip", State: "active"}}, nil
		},
	})
	cmdActive.SetOut(&out)
	cmdActive.SetArgs([]string{"show", "sneat-co/backstage#845"})
	if err := cmdActive.Execute(); err != nil {
		t.Fatalf("umbrella show active: %v", err)
	}
	if strings.Contains(out.String(), "next: wb umbrella close") {
		t.Fatalf("active member must not trigger close offer:\n%s", out.String())
	}

	// writeMemberLine ArchiveRef branch (when RestorePointer is empty).
	var lineBuf bytes.Buffer
	if err := writeMemberLine(&lineBuf, umbrella.Member{Task: "t", Repository: "o/r", State: "archived", ArchiveRef: "refs/tags/archive/x"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(lineBuf.String(), "refs/tags/archive/x") {
		t.Fatalf("writeMemberLine = %q", lineBuf.String())
	}
	// formatBlockingRefusal default reason branch.
	if msg := formatBlockingRefusal(umbrella.Ref{Registry: "github", ID: "o/r#1"}, []umbrella.Member{{Task: "t", Repository: "o/r", State: "active"}}); !strings.Contains(msg, "neither landed nor archived") {
		t.Fatalf("formatBlockingRefusal = %q", msg)
	}
}

func TestUmbrellaCloseDryRunApplyAndRefusals(t *testing.T) {
	t.Parallel()
	readyMembers := []umbrella.Member{
		{Task: "cross-repo-umbrella-issue", Repository: "sneat-co/backstage", Branch: "cross-repo-umbrella-issue", PullRequest: 846, State: "active"},
		{Task: "cross-repo-umbrella-issue", Repository: "trakhimenok/workbench", Branch: "cross-repo-umbrella-issue", PullRequest: 33, State: "active"},
	}

	// 1. Dry run (default): does not post comment or close issue.
	var dryCalls [][]string
	var out bytes.Buffer
	cmdDry := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), &dryCalls),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return readyMembers, nil },
	})
	cmdDry.SetOut(&out)
	cmdDry.SetArgs([]string{"close", "sneat-co/backstage#845"})
	if err := cmdDry.Execute(); err != nil {
		t.Fatalf("umbrella close dry-run: %v", err)
	}
	for _, call := range dryCalls {
		if strings.Contains(strings.Join(call, " "), "--method") {
			t.Fatalf("dry-run must not mutate GitHub, saw %v", call)
		}
	}
	if !strings.Contains(out.String(), "dry-run:") || !strings.Contains(out.String(), "apply with: wb umbrella close sneat-co/backstage#845 --apply") {
		t.Fatalf("unexpected dry-run output:\n%s", out.String())
	}

	// Dry run JSON
	out.Reset()
	cmdDryJSON := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return readyMembers, nil },
	})
	cmdDryJSON.SetOut(&out)
	cmdDryJSON.SetArgs([]string{"close", "sneat-co/backstage#845", "--format", "json"})
	if err := cmdDryJSON.Execute(); err != nil {
		t.Fatalf("umbrella close dry-run json: %v", err)
	}
	var dryDoc CloseDocument
	if err := json.Unmarshal(out.Bytes(), &dryDoc); err != nil || dryDoc.Applied || dryDoc.Closed || dryDoc.ApplyCommand == "" {
		t.Fatalf("unexpected dry-run json: %+v (%v)", dryDoc, err)
	}

	// 2. Apply posts closing summary and closes issue.
	var applyCalls [][]string
	out.Reset()
	cmdApply := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), &applyCalls),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return readyMembers, nil },
	})
	cmdApply.SetOut(&out)
	cmdApply.SetArgs([]string{"close", "sneat-co/backstage#845", "--apply"})
	if err := cmdApply.Execute(); err != nil {
		t.Fatalf("umbrella close --apply: %v", err)
	}
	mutating := 0
	for _, call := range applyCalls {
		if strings.Contains(strings.Join(call, " "), "--method") {
			mutating++
		}
	}
	if mutating != 2 {
		t.Fatalf("apply made %d mutating calls, want 2 (POST comment, PATCH closed): %v", mutating, applyCalls)
	}
	if !strings.Contains(out.String(), "closed umbrella github:sneat-co/backstage#845") {
		t.Fatalf("unexpected apply output:\n%s", out.String())
	}

	// Apply JSON
	out.Reset()
	cmdApplyJSON := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return readyMembers, nil },
	})
	cmdApplyJSON.SetOut(&out)
	cmdApplyJSON.SetArgs([]string{"close", "sneat-co/backstage#845", "--apply", "--format", "json"})
	if err := cmdApplyJSON.Execute(); err != nil {
		t.Fatalf("umbrella close --apply json: %v", err)
	}
	var applyDoc CloseDocument
	if err := json.Unmarshal(out.Bytes(), &applyDoc); err != nil || !applyDoc.Closed || applyDoc.State != umbrella.StateClosed {
		t.Fatalf("unexpected apply json: %+v (%v)", applyDoc, err)
	}

	// 3. Refuses while any member is neither merged nor archived remotely, or cannot be fetched.
	blockingMembers := []umbrella.Member{
		readyMembers[0],
		{Task: "cross-repo-umbrella-issue", Repository: "trakhimenok/workbench", Branch: "unmerged-branch", State: "active"},
		{Task: "cross-repo-umbrella-issue", Repository: "sneat-dev/wb", Branch: "fetch-err-branch", State: "active"},
	}
	routes := readyRoutes(t)
	routes["api repos/trakhimenok/workbench/git/ref/heads/unmerged-branch"] = umbrella.CommandResult{Stderr: []byte("404"), Err: errors.New("404")}
	routes["api repos/trakhimenok/workbench/pulls?state=all&head=trakhimenok%3Aunmerged-branch&per_page=100"] = umbrella.CommandResult{Stdout: []byte(`[]`)}
	routes["api repos/sneat-dev/wb/git/ref/heads/fetch-err-branch"] = umbrella.CommandResult{Stderr: []byte("503 unavailable"), Err: errors.New("503")}
	var blockedCalls [][]string
	out.Reset()
	cmdBlocked := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, routes, &blockedCalls),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return blockingMembers, nil },
	})
	cmdBlocked.SetOut(&out)
	cmdBlocked.SetArgs([]string{"close", "sneat-co/backstage#845", "--apply"})
	err := cmdBlocked.Execute()
	var exitErr *testExitError
	if !errors.As(err, &exitErr) || exitErr.code != shared.ExitUsage {
		t.Fatalf("blocked close error = %v, want ExitUsage", err)
	}
	for _, call := range blockedCalls {
		if strings.Contains(strings.Join(call, " "), "--method") {
			t.Fatalf("blocked close must not mutate provider, saw %v", call)
		}
	}
	for _, want := range []string{"trakhimenok/workbench", "sneat-dev/wb", "503 unavailable"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("blocked close error missing %q: %v", want, err)
		}
	}

	// 4. Refuses already-closed umbrella (JSON mode too).
	out.Reset()
	cmdAlreadyClosed := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "closed", nil, readyRoutes(t), nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return readyMembers, nil },
	})
	cmdAlreadyClosed.SetOut(&out)
	cmdAlreadyClosed.SetArgs([]string{"close", "sneat-co/backstage#845", "--format", "json"})
	if err := cmdAlreadyClosed.Execute(); err == nil || !strings.Contains(err.Error(), "already closed") {
		t.Fatalf("already closed error = %v", err)
	}

	// 5. Refuses umbrella with no recorded members.
	out.Reset()
	cmdNoMembers := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, nil, nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return nil, nil },
	})
	cmdNoMembers.SetOut(&out)
	cmdNoMembers.SetArgs([]string{"close", "sneat-co/backstage#845"})
	if err := cmdNoMembers.Execute(); err == nil || !strings.Contains(err.Error(), "no recorded members") {
		t.Fatalf("no members error = %v", err)
	}

	// 6. Propagates provider Close error on --apply.
	out.Reset()
	cmdCloseErr := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", errors.New("api boom"), readyRoutes(t), nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return readyMembers, nil },
	})
	cmdCloseErr.SetOut(&out)
	cmdCloseErr.SetArgs([]string{"close", "sneat-co/backstage#845", "--apply"})
	if err := cmdCloseErr.Execute(); err == nil || !strings.Contains(err.Error(), "api boom") {
		t.Fatalf("provider close error = %v", err)
	}
}

func TestUmbrellaCloseRound2RegressionsWithFakeGHRunner(t *testing.T) {
	t.Parallel()
	ref := umbrella.Ref{Registry: "github", ID: "sneat-co/backstage#845"}
	baseSHA := strings.Repeat("0", 40)
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	merge1 := strings.Repeat("a", 40)
	merge2 := strings.Repeat("b", 40)
	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Minute)
	t2 := t0.Add(10 * time.Minute)
	t3 := t0.Add(15 * time.Minute)

	writeJSON := func(path string, value any) {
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

	// Regression #1: successor after handoff stays open until its own PR merges on default branch.
	root1 := t.TempDir()
	home1, err := wbhome.Root(root1)
	if err != nil {
		t.Fatal(err)
	}
	wt1 := filepath.Join(root1, ".worktrees", "handoff-task", "acme/app")
	c1ID := worktreeclaims.WorkLogClaimID("handoff-task", worktreeclaims.CreationResult{
		Repository: "acme/app", WorktreeDir: wt1, Branch: "handoff-task", Base: "main", BaseSHA: baseSHA,
	})
	c2ID := strings.Repeat("9", 64)
	c1 := worktreeclaims.Claim{
		Version: 2, EffortID: "handoff-task", RunID: "run-1", ClaimID: c1ID,
		Task: "handoff-task", Repository: "acme/app", Worktree: wt1, Branch: "handoff-task",
		Base: "main", BaseSHA: baseSHA, Lifecycle: "active", RecordedAt: t0,
	}
	c2 := c1
	c2.ClaimID = c2ID
	c2.ParentClaimID = c1ID
	c2.RecordedAt = t2
	term1 := worktreeclaims.TerminalRecord{
		Claim: c1, FinalCommit: sha1, Disposition: "handoff", SealedAt: t2, SuccessorClaimID: c2ID, SuccessorAgentID: "agent-2",
	}
	term1.Lifecycle = "terminal"
	writeJSON(filepath.Join(home1, "worklogs", "handoff-task", "runs", "run-1", "claims", c1ID+".json"), c1)
	writeJSON(filepath.Join(home1, "worklogs", "handoff-task", "runs", "run-1", "terminals", c1ID+".json"), term1)
	writeJSON(filepath.Join(home1, "worklogs", "handoff-task", "runs", "run-1", "claims", c2ID+".json"), c2)
	if _, err := worktrees.SetTaskUmbrella(context.Background(), root1, "handoff-task", ref); err != nil {
		t.Fatal(err)
	}

	// Only PR #10 (merged at t1, BEFORE c2 was handed off at t2) exists -> MUST refuse close.
	routes1 := map[string]umbrella.CommandResult{
		"api repos/acme/app":                                                       {Stdout: []byte(`{"default_branch":"main"}`)},
		"api repos/acme/app/git/ref/heads/handoff-task":                            {Stdout: []byte(`{"object":{"sha":"` + sha2 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls?state=all&head=acme%3Ahandoff-task&per_page=100": {Stdout: []byte(`[{"number":10,"state":"closed","merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + merge1 + `","head":{"ref":"handoff-task","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}}]`)},
	}
	cmd1 := New(testRuntime(root1), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, routes1, nil),
		Members:   worktrees.UmbrellaMembers,
	})
	cmd1.SetOut(&bytes.Buffer{})
	cmd1.SetArgs([]string{"close", "sneat-co/backstage#845"})
	if err := cmd1.Execute(); err == nil {
		t.Fatal("umbrella close succeeded for handed-off successor before its own PR merged")
	}

	// Once successor's own PR #11 merges at t3 onto main -> close succeeds.
	routes1["api repos/acme/app/pulls?state=all&head=acme%3Ahandoff-task&per_page=100"] = umbrella.CommandResult{
		Stdout: []byte(`[
			{"number":10,"state":"closed","merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + merge1 + `","head":{"ref":"handoff-task","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}},
			{"number":11,"html_url":"https://github.com/acme/app/pull/11","state":"closed","merged_at":"` + t3.Format(time.RFC3339) + `","merge_commit_sha":"` + merge2 + `","head":{"ref":"handoff-task","sha":"` + sha2 + `","repo":{"full_name":"acme/app"}}}
		]`),
	}
	routes1["api repos/acme/app/compare/"+merge2+"...main"] = umbrella.CommandResult{Stdout: []byte(`{"status":"ahead"}`)}
	cmd1After := New(testRuntime(root1), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, routes1, nil),
		Members:   worktrees.UmbrellaMembers,
	})
	cmd1After.SetOut(&bytes.Buffer{})
	cmd1After.SetArgs([]string{"close", "sneat-co/backstage#845", "--apply"})
	if err := cmd1After.Execute(); err != nil {
		t.Fatalf("umbrella close failed after successor PR merged: %v", err)
	}

	// Regression #2 & #3: repeated claim ID across runs + stale retirement receipt cannot permit close.
	root2 := t.TempDir()
	home2, err := wbhome.Root(root2)
	if err != nil {
		t.Fatal(err)
	}
	wt2 := filepath.Join(root2, ".worktrees", "repeat-task", "acme/app")
	repeatID := worktreeclaims.WorkLogClaimID("repeat-task", worktreeclaims.CreationResult{
		Repository: "acme/app", WorktreeDir: wt2, Branch: "repeat-task", Base: "main", BaseSHA: baseSHA,
	})
	succID := strings.Repeat("8", 64)
	r1c := worktreeclaims.Claim{
		Version: 2, EffortID: "repeat-task", RunID: "run-1", ClaimID: repeatID,
		Task: "repeat-task", Repository: "acme/app", Worktree: wt2, Branch: "repeat-task",
		Base: "main", BaseSHA: baseSHA, Lifecycle: "active", RecordedAt: t0,
	}
	r1s := r1c
	r1s.ClaimID = succID
	r1s.RecordedAt = t1
	r2c := r1c
	r2c.RunID = "run-2"
	r2c.RecordedAt = t2
	// Run 1: hand off repeatID -> succID and retire succID.
	r1Term := worktreeclaims.TerminalRecord{
		Claim: r1c, FinalCommit: sha1, Disposition: "handoff", SealedAt: t1, SuccessorClaimID: succID, SuccessorAgentID: "agent-2",
	}
	r1Term.Lifecycle = "terminal"
	r1sTerm := worktreeclaims.TerminalRecord{
		Claim: r1s, FinalCommit: sha1, Disposition: "retired", SealedAt: t1,
	}
	r1sTerm.Lifecycle = "terminal"
	writeJSON(filepath.Join(home2, "worklogs", "repeat-task", "runs", "run-1", "claims", repeatID+".json"), r1c)
	writeJSON(filepath.Join(home2, "worklogs", "repeat-task", "runs", "run-1", "terminals", repeatID+".json"), r1Term)
	writeJSON(filepath.Join(home2, "worklogs", "repeat-task", "runs", "run-1", "claims", succID+".json"), r1s)
	writeJSON(filepath.Join(home2, "worklogs", "repeat-task", "runs", "run-1", "terminals", succID+".json"), r1sTerm)
	// Stale retirement receipt in reports/worktree-retire matching repeatID.
	retireTx := worktreeretire.Transaction{
		Version: 1, Task: "repeat-task", Repository: "acme/app", ClaimID: repeatID,
		EffortID: "repeat-task", RunID: "run-1", SourceSHA: sha1, RetiredRef: "retired/repeat-task",
		ArchiveRef: "retired/app/repeat-task", Phase: "complete",
	}
	writeJSON(worktreeretire.ReportPath(home2, retireTx), retireTx)
	// Run 2: fresh active claim with the same ClaimID repeatID!
	writeJSON(filepath.Join(home2, "worklogs", "repeat-task", "runs", "run-2", "claims", repeatID+".json"), r2c)
	if _, err := worktrees.SetTaskUmbrella(context.Background(), root2, "repeat-task", ref); err != nil {
		t.Fatal(err)
	}
	routes2 := map[string]umbrella.CommandResult{
		"api repos/acme/app":                                                      {Stdout: []byte(`{"default_branch":"main"}`)},
		"api repos/acme/app/git/ref/heads/repeat-task":                            {Stderr: []byte("404"), Err: errors.New("404")},
		"api repos/acme/app/pulls?state=all&head=acme%3Arepeat-task&per_page=100": {Stdout: []byte(`[]`)},
		"api repos/acme/app/git/matching-refs/tags/retired/":                      {Stdout: []byte(`[{"ref":"refs/tags/retired/repeat-task","object":{"sha":"` + sha1 + `","type":"commit"}}]`)},
	}
	cmd2 := New(testRuntime(root2), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, routes2, nil),
		Members:   worktrees.UmbrellaMembers,
	})
	cmd2.SetOut(&bytes.Buffer{})
	cmd2.SetArgs([]string{"close", "sneat-co/backstage#845"})
	if err := cmd2.Execute(); err == nil {
		t.Fatal("umbrella close succeeded despite active run-2 claim with repeated ClaimID and stale retirement receipt")
	}
}

func TestUmbrellaCommandsRefuseUnknownRegistryAndErrors(t *testing.T) {
	t.Parallel()
	// Unknown registry (synchestra) refused clearly on both show and close.
	for _, sub := range []string{"show", "close"} {
		cmd := New(testRuntime("/projects"), Dependencies{
			DefaultRegistry: func() (string, error) { return "github", nil },
			Providers:       fakeGitHubProviders(t, "open", nil, nil, nil),
			Members:         func(string, umbrella.Ref) ([]umbrella.Member, error) { return nil, nil },
		})
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetArgs([]string{sub, "synchestra:effort-1"})
		err := cmd.Execute()
		var exitErr *testExitError
		if !errors.As(err, &exitErr) || exitErr.code != shared.ExitUsage || !strings.Contains(err.Error(), "synchestra") {
			t.Fatalf("%s synchestra error = %v, want ExitUsage naming synchestra", sub, err)
		}
	}

	// Invalid format, DefaultRegistry error (for non-GitHub bare ref), bypass for explicit & bare GitHub refs.
	for _, sub := range []string{"show", "close"} {
		cmdBadFmt := New(testRuntime("/projects"), Dependencies{})
		cmdBadFmt.SetArgs([]string{sub, "sneat-co/backstage#845", "--format", "xml"})
		if err := cmdBadFmt.Execute(); err == nil {
			t.Fatalf("%s accepted invalid format", sub)
		}
	}

	cmdDefErr := New(testRuntime("/projects"), Dependencies{
		DefaultRegistry: func() (string, error) { return "", errors.New("bad config") },
	})
	cmdDefErr.SetArgs([]string{"show", "SYNC-42"})
	if err := cmdDefErr.Execute(); err == nil || !strings.Contains(err.Error(), "bad config") {
		t.Fatalf("DefaultRegistry error = %v", err)
	}

	// Both explicit typed AND bare GitHub references bypass DefaultRegistry resolution (Round-2 Minor #7).
	for _, rawRef := range []string{"github:sneat-co/backstage#845", "sneat-co/backstage#845"} {
		var out bytes.Buffer
		cmd := New(testRuntime("/projects"), Dependencies{
			DefaultRegistry: func() (string, error) { return "", errors.New("should not be called") },
			Providers:       fakeGitHubProviders(t, "open", nil, nil, nil),
			Members:         func(string, umbrella.Ref) ([]umbrella.Member, error) { return nil, nil },
		})
		cmd.SetOut(&out)
		cmd.SetArgs([]string{"show", rawRef})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%q failed despite bypassing default registry: %v", rawRef, err)
		}
	}

	cmdBadRef := New(testRuntime("/projects"), Dependencies{})
	cmdBadRef.SetArgs([]string{"show", "not-a-valid-ref"})
	if err := cmdBadRef.Execute(); err == nil {
		t.Fatal("malformed ref accepted")
	}

	cmdResolveErr := New(testRuntime("/projects"), Dependencies{
		Providers: umbrella.DefaultProviders(func(context.Context, ...string) umbrella.CommandResult {
			return umbrella.CommandResult{Stderr: []byte("404 Not Found"), Err: errors.New("exit 1")}
		}),
	})
	cmdResolveErr.SetArgs([]string{"show", "sneat-co/backstage#845"})
	if err := cmdResolveErr.Execute(); err == nil || !strings.Contains(err.Error(), "404 Not Found") {
		t.Fatalf("Resolve error = %v", err)
	}

	cmdMembersErr := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, nil, nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return nil, errors.New("members failed") },
	})
	cmdMembersErr.SetArgs([]string{"show", "sneat-co/backstage#845"})
	if err := cmdMembersErr.Execute(); err == nil || !strings.Contains(err.Error(), "members failed") {
		t.Fatalf("Members error = %v", err)
	}

	// Default Providers fallback when nil (canceled context so no real network call).
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmdNilProviders := New(testRuntime("/projects"), Dependencies{})
	cmdNilProviders.SetArgs([]string{"show", "sneat-co/backstage#845"})
	if err := cmdNilProviders.ExecuteContext(ctx); err == nil {
		t.Fatal("expected canceled context error with default providers")
	}

	// Writer error paths for show, close, refusal.
	ready := []umbrella.Member{{Task: "t", Repository: "o/r", Branch: "feat", PullRequest: 1, State: "active"}}
	for failAt := 1; failAt <= 4; failAt++ {
		w := &nthFailWriter{failAt: failAt}
		cmd := New(testRuntime("/projects"), Dependencies{
			Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), nil),
			Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return ready, nil },
		})
		cmd.SetOut(w)
		cmd.SetArgs([]string{"show", "o/r#1"})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("show failAt=%d succeeded", failAt)
		}
	}
	for failAt := 1; failAt <= 3; failAt++ {
		w := &nthFailWriter{failAt: failAt}
		cmd := New(testRuntime("/projects"), Dependencies{
			Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), nil),
			Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return ready, nil },
		})
		cmd.SetOut(w)
		cmd.SetArgs([]string{"close", "o/r#1"})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("close dry-run failAt=%d succeeded", failAt)
		}
	}
	cmdApplyWriteErr := New(testRuntime("/projects"), Dependencies{
		Providers: fakeGitHubProviders(t, "open", nil, readyRoutes(t), nil),
		Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return ready, nil },
	})
	cmdApplyWriteErr.SetOut(failingWriter{})
	cmdApplyWriteErr.SetArgs([]string{"close", "o/r#1", "--apply"})
	if err := cmdApplyWriteErr.Execute(); err == nil {
		t.Fatal("close apply write error ignored")
	}
	for _, fmtName := range []string{"text", "json"} {
		cmdRefuseWriteErr := New(testRuntime("/projects"), Dependencies{
			Providers: fakeGitHubProviders(t, "closed", nil, readyRoutes(t), nil),
			Members:   func(string, umbrella.Ref) ([]umbrella.Member, error) { return ready, nil },
		})
		cmdRefuseWriteErr.SetOut(failingWriter{})
		cmdRefuseWriteErr.SetArgs([]string{"close", "o/r#1", "--format", fmtName})
		if err := cmdRefuseWriteErr.Execute(); err == nil {
			t.Fatalf("refusal write error (%s) ignored", fmtName)
		}
	}
}
