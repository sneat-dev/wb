package umbrella

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestNeedsDefaultRegistryAndAllMembersReady(t *testing.T) {
	t.Parallel()
	if NeedsDefaultRegistry("github:sneat-co/backstage#845") {
		t.Fatal("explicit typed ref should not need default registry")
	}
	if NeedsDefaultRegistry("sneat-co/backstage#845") {
		t.Fatal("bare GitHub ref should not need default registry")
	}
	if !NeedsDefaultRegistry("SYNC-42") {
		t.Fatal("non-GitHub bare ref should need default registry")
	}
	if AllMembersReady(nil) {
		t.Fatal("empty members should not be ready")
	}
	if AllMembersReady([]Member{{ReadyToClose: true}, {ReadyToClose: false}}) {
		t.Fatal("mixed members should not be ready")
	}
	if !AllMembersReady([]Member{{ReadyToClose: true}}) {
		t.Fatal("all-ready members should be ready")
	}
}

func TestVerifyGitHubMembersContainmentScenarios(t *testing.T) {
	t.Parallel()
	shaDirect := strings.Repeat("1", 40)
	shaBatchSource := strings.Repeat("2", 40)
	shaNewerThanMergedPR := strings.Repeat("3", 40)
	shaRetiredBranch := strings.Repeat("4", 40)
	shaRetiredTag := strings.Repeat("5", 40)
	shaArchiveTag := strings.Repeat("6", 40)
	shaDiverged := strings.Repeat("7", 40)
	shaTransportErr := strings.Repeat("8", 40)
	sha64 := strings.Repeat("a", 64)

	// Empty members returns nil.
	if got := VerifyGitHubMembers(context.Background(), nil, nil); got != nil {
		t.Fatalf("VerifyGitHubMembers(nil) = %+v", got)
	}

	// Nil exec falls back to defaultGitHubExecutor (verified with an unreachable cancelled context).
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	resNilExec := VerifyGitHubMembers(cancelledCtx, nil, []Member{{Task: "t", Repository: "acme/app", HeadSHA: shaDirect}})
	if len(resNilExec) != 1 || resNilExec[0].ReadyToClose {
		t.Fatalf("cancelled default exec = %+v", resNilExec)
	}

	routes := map[string]CommandResult{
		"api repos/acme/app": {Stdout: []byte(`{"default_branch":"main"}`)},

		// 1. Direct-push landing (head SHA identical to default branch, no PR at all).
		"api repos/acme/app/compare/main..." + shaDirect: {Stdout: []byte(`{"status":"identical"}`)},

		// 2. Candidate-PR / batch landing (source commit is behind main via merge commit).
		"api repos/acme/app/compare/main..." + shaBatchSource: {Stdout: []byte(`{"status":"behind"}`)},

		// 3. Final head newer than a merged PR (branch deleted or moved, PR recorded, final head D ahead of main).
		"api repos/acme/app/compare/main..." + shaNewerThanMergedPR: {Stdout: []byte(`{"status":"ahead"}`)},

		// 4. Default `retire --preserve branch` flow (`refs/heads/retired/...` with flattened branch slug).
		"api repos/acme/app/compare/main..." + shaRetiredBranch:                                                        {Stdout: []byte(`{"status":"diverged"}`)},
		"api repos/acme/app/compare/refs/heads/retired/20261128-feat-retire-branch-444444444444..." + shaRetiredBranch: {Stdout: []byte(`{"status":"identical"}`)},

		// 5. `retire --preserve tag` flow (`refs/tags/retired/...`).
		"api repos/acme/app/compare/main..." + shaRetiredTag:                           {Stdout: []byte(`{"status":"ahead"}`)},
		"api repos/acme/app/compare/refs/tags/retired/task-ret-tag..." + shaRetiredTag: {Stdout: []byte(`{"status":"behind"}`)},

		// 6. Archive tag flow (`refs/tags/archive/...`).
		"api repos/acme/app/compare/main..." + shaArchiveTag:                           {Stdout: []byte(`{"status":"ahead"}`)},
		"api repos/acme/app/compare/refs/tags/archive/feat-archive..." + shaArchiveTag: {Stdout: []byte(`{"status":"identical"}`)},

		// 7. Diverged from default branch and not in any retired/archive ref (e.g. squash-merged).
		"api repos/acme/app/compare/main..." + shaDiverged:                                                   {Stdout: []byte(`{"status":"diverged"}`)},
		"api repos/acme/app/compare/refs/heads/retired/20261128-feat-diverged-777777777777..." + shaDiverged: {Stdout: []byte(`{"status":"diverged"}`)},

		// 8. Transport error containing "404" in branch/URL text MUST refuse, never pass.
		"api repos/acme/app/compare/main..." + shaTransportErr: {
			Stderr: []byte("Post \"https://api.github.com/repos/acme/app/compare/fix/404\": dial tcp: i/o timeout"),
			Err:    errors.New("exit 1"),
		},

		// 9. SHA-256 (64-hex) head commit contained in main.
		"api repos/acme/app/compare/main..." + sha64: {Stdout: []byte(`{"status":"behind"}`)},

		// Matching retired/archive refs across all three namespaces.
		"api repos/acme/app/git/matching-refs/heads/retired/": {Stdout: []byte(`[
			{"ref":"refs/heads/other"},
			{"ref":"refs/heads/retired/20261128-unrelated-000000000000"},
			{"ref":"refs/heads/retired/20261128-feat-retire-branch-444444444444"},
			{"ref":"refs/heads/retired/20261128-feat-diverged-777777777777"}
		]`)},
		"api repos/acme/app/git/matching-refs/tags/retired/": {Stdout: []byte(`[
			{"ref":"refs/tags/retired/task-ret-tag"}
		]`)},
		"api repos/acme/app/git/matching-refs/tags/archive/": {Stdout: []byte(`[
			{"ref":"refs/tags/archive/feat-archive"}
		]`)},
	}

	exec := func(_ context.Context, args ...string) CommandResult {
		key := strings.Join(args, " ")
		if res, ok := routes[key]; ok {
			return res
		}
		return CommandResult{Stderr: []byte("unexpected call: " + key), Err: errors.New("unexpected call")}
	}

	reg := DefaultProviders(exec)
	members := []Member{
		{Task: "direct-task", Repository: "acme/app", Branch: "feat/direct", HeadSHA: shaDirect, State: "active"},
		{Task: "batch-task", Repository: "acme/app", Branch: "feat/batch", HeadSHA: shaBatchSource, State: "active"},
		// Final head newer than a merged PR #10 (PR #10 existed earlier, but claim final head is D).
		{Task: "post-merge-task", Repository: "acme/app", Branch: "feat/post-merge", PullRequest: 10, HeadSHA: shaNewerThanMergedPR, State: "landed"},
		// Default retire --preserve branch.
		{Task: "ret-branch-task", Repository: "acme/app", Branch: "feat/retire-branch", HeadSHA: shaRetiredBranch, State: "retired"},
		// retire --preserve tag.
		{Task: "task-ret-tag", Repository: "acme/app", Branch: "other", HeadSHA: shaRetiredTag, State: "retired"},
		// Archive tag.
		{Task: "arch-task", Repository: "acme/app", Branch: "feat-archive", HeadSHA: shaArchiveTag, State: "retired"},
		// Diverged (e.g. squash-merged).
		{Task: "div-task", Repository: "acme/app", Branch: "feat/diverged", HeadSHA: shaDiverged, State: "active"},
		// Transport error mentioning 404.
		{Task: "err-task", Repository: "acme/app", Branch: "fix/404", PullRequest: 404, HeadSHA: shaTransportErr, State: "active"},
		// 64-hex SHA contained in main.
		{Task: "sha256-task", Repository: "acme/app", Branch: "feat/sha256", HeadSHA: sha64, State: "active"},
		// Missing final head SHA.
		{Task: "no-sha-task", Repository: "acme/app", Branch: "feat/no-sha", State: "active"},
		// Unverifiable checkout reason preserved when head SHA is missing.
		{Task: "unverifiable-task", Repository: "acme/app", Branch: "feat/unverifiable", State: "active", BlockingReason: "unverifiable checkout identity: branch mismatch"},
		// Invalid repository metadata.
		{Task: "bad-repo", Repository: "invalid", HeadSHA: shaDirect},
		// Empty task and branch, not on default branch -> skips matching-refs and refuses.
		{Task: "", Repository: "acme/app", Branch: "", HeadSHA: shaNewerThanMergedPR},
	}

	got := reg.VerifyMembers(context.Background(), Ref{Registry: RegistryGitHub, ID: "acme/app#1"}, members)
	if len(got) != len(members) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(members))
	}

	// Ready cases:
	if !got[0].ReadyToClose || got[0].State != "landed in main" || got[0].LandedSHA != shaDirect {
		t.Fatalf("direct-push = %+v", got[0])
	}
	if !got[1].ReadyToClose || got[1].State != "landed in main" || got[1].LandedSHA != shaBatchSource {
		t.Fatalf("batch-landing = %+v", got[1])
	}
	if !got[3].ReadyToClose || got[3].State != "archived at retired/20261128-feat-retire-branch-444444444444" ||
		got[3].ArchiveRef != "refs/heads/retired/20261128-feat-retire-branch-444444444444" ||
		got[3].RestorePointer != "refs/heads/retired/20261128-feat-retire-branch-444444444444" {
		t.Fatalf("retire-preserve-branch = %+v", got[3])
	}
	if !got[4].ReadyToClose || got[4].State != "archived at retired/task-ret-tag" || got[4].RestorePointer != "refs/tags/retired/task-ret-tag" {
		t.Fatalf("retire-preserve-tag = %+v", got[4])
	}
	if !got[5].ReadyToClose || got[5].State != "archived at archive/feat-archive" || got[5].RestorePointer != "refs/tags/archive/feat-archive" {
		t.Fatalf("archive-tag = %+v", got[5])
	}
	if !got[8].ReadyToClose || got[8].State != "landed in main" || got[8].LandedSHA != sha64 {
		t.Fatalf("sha256 = %+v", got[8])
	}

	// Refused cases:
	if got[2].ReadyToClose || !strings.Contains(got[2].BlockingReason, "squash-merged?") {
		t.Fatalf("final head newer than merged PR should refuse with squash hint, got %+v", got[2])
	}
	if got[6].ReadyToClose || !strings.Contains(got[6].BlockingReason, "diverged") || !strings.Contains(got[6].BlockingReason, "squash-merged?") {
		t.Fatalf("diverged should refuse naming diverged and squash hint, got %+v", got[6])
	}
	if got[7].ReadyToClose || !strings.Contains(got[7].BlockingReason, "i/o timeout") {
		t.Fatalf("transport error must refuse, got %+v", got[7])
	}
	for _, idx := range []int{9, 10, 11, 12} {
		if got[idx].ReadyToClose || got[idx].BlockingReason == "" {
			t.Fatalf("member[%d] (%s) unexpectedly ready or lacked reason: %+v", idx, got[idx].Task, got[idx])
		}
	}
	if got[10].BlockingReason != "unverifiable checkout identity: branch mismatch" {
		t.Fatalf("unverifiable-task BlockingReason = %q, want preserved reason", got[10].BlockingReason)
	}
}

func TestVerifyGitHubMembersErrorPathsAndHelpers(t *testing.T) {
	t.Parallel()
	sha1 := strings.Repeat("1", 40)

	cases := []struct {
		name   string
		member Member
		routes map[string]CommandResult
		want   string
	}{
		{
			name:   "repo metadata error",
			member: Member{Task: "t", Repository: "acme/r", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r": {Stderr: []byte("500 error"), Err: errors.New("500")},
			},
			want: "default branch",
		},
		{
			name:   "repo metadata invalid json",
			member: Member{Task: "t", Repository: "acme/r", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r": {Stdout: []byte("{")},
			},
			want: "default branch",
		},
		{
			name:   "repo metadata empty default branch",
			member: Member{Task: "t", Repository: "acme/r", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r": {Stdout: []byte(`{"default_branch":""}`)},
			},
			want: "omitted default_branch",
		},
		{
			name:   "compare invalid json",
			member: Member{Task: "t", Repository: "acme/r", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r":                        {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/compare/main..." + sha1: {Stdout: []byte("{")},
			},
			want: "cannot verify final head",
		},
		{
			name:   "compare unexpected status",
			member: Member{Task: "t", Repository: "acme/r", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r":                        {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/compare/main..." + sha1: {Stdout: []byte(`{"status":"mystery"}`)},
			},
			want: "unexpected compare status",
		},
		{
			name:   "matching-refs transport error refuses (even with 404 text)",
			member: Member{Task: "t", Repository: "acme/r", Branch: "feat", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r":                                  {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/compare/main..." + sha1:           {Stdout: []byte(`{"status":"ahead"}`)},
				"api repos/acme/r/git/matching-refs/heads/retired/": {Stderr: []byte("404 Not Found"), Err: errors.New("404")},
			},
			want: "cannot verify final head",
		},
		{
			name:   "matching-refs invalid json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "feat", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r":                                  {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/compare/main..." + sha1:           {Stdout: []byte(`{"status":"ahead"}`)},
				"api repos/acme/r/git/matching-refs/heads/retired/": {Stdout: []byte("{")},
			},
			want: "cannot verify final head",
		},
		{
			name:   "archive ref compare error refuses",
			member: Member{Task: "t", Repository: "acme/r", Branch: "feat", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r":                                           {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/compare/main..." + sha1:                    {Stdout: []byte(`{"status":"ahead"}`)},
				"api repos/acme/r/git/matching-refs/heads/retired/":          {Stdout: []byte(`[{"ref":"refs/heads/retired/feat"}]`)},
				"api repos/acme/r/compare/refs/heads/retired/feat..." + sha1: {Stderr: []byte("502 bad gateway"), Err: errors.New("502")},
			},
			want: "502 bad gateway",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exec := func(_ context.Context, args ...string) CommandResult {
				if res, ok := tc.routes[strings.Join(args, " ")]; ok {
					return res
				}
				return CommandResult{Stderr: []byte("unexpected"), Err: errors.New("unexpected")}
			}
			got := VerifyGitHubMembers(context.Background(), exec, []Member{tc.member})
			if len(got) != 1 || got[0].ReadyToClose || !strings.Contains(got[0].BlockingReason, tc.want) {
				t.Fatalf("case %q = %+v, want BlockingReason containing %q", tc.name, got, tc.want)
			}
		})
	}

	// Verify helper edge cases.
	if !isGitSHA(strings.Repeat("a", 40)) || !isGitSHA(strings.Repeat("A", 64)) {
		t.Fatal("valid SHAs rejected")
	}
	if isGitSHA("short") || isGitSHA(strings.Repeat("z", 40)) {
		t.Fatal("invalid SHAs accepted")
	}
	if got := escapeRefPath("refs/heads/retired/foo#bar"); got != "refs/heads/retired/foo%23bar" {
		t.Fatalf("escapeRefPath = %q", got)
	}

	// Verify Registry.VerifyMembers fallback when provider does not implement VerifyMembers.
	customReg := NewRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := customReg.VerifyMembers(ctx, Ref{Registry: RegistryGitHub, ID: "o/r#1"}, []Member{{Task: "t", Repository: "o/r", HeadSHA: sha1}})
	if len(got) != 1 || got[0].ReadyToClose {
		t.Fatalf("fallback VerifyMembers = %+v", got)
	}
}
