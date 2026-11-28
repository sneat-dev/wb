package umbrella

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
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

func TestVerifyGitHubMembersMergedArchivedAndRefusals(t *testing.T) {
	t.Parallel()
	sha1 := strings.Repeat("1", 40)
	sha2 := strings.Repeat("2", 40)
	sha3 := strings.Repeat("3", 40)
	sha4 := strings.Repeat("4", 40)
	mergeSHA := strings.Repeat("a", 40)
	mergeSHA2 := strings.Repeat("b", 40)
	tagObjSHA := strings.Repeat("c", 40)
	baseSHA := strings.Repeat("0", 40)
	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(5 * time.Minute)
	t2 := t0.Add(10 * time.Minute)
	t3 := t0.Add(15 * time.Minute)

	// Empty members returns nil.
	if got := VerifyGitHubMembers(context.Background(), nil, nil); got != nil {
		t.Fatalf("VerifyGitHubMembers(nil) = %+v", got)
	}

	// Nil exec falls back to defaultGitHubExecutor (verified with an unreachable cancelled context).
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	resNilExec := VerifyGitHubMembers(cancelledCtx, nil, []Member{{Task: "t", Repository: "acme/app", Branch: "feat"}})
	if len(resNilExec) != 1 || resNilExec[0].ReadyToClose {
		t.Fatalf("cancelled default exec = %+v", resNilExec)
	}

	// Build a programmable fake gh executor covering all remote scenarios.
	routes := map[string]CommandResult{
		// Repo metadata (also exercises defaultBranch cache on repeated acme/app queries).
		"api repos/acme/app": {Stdout: []byte(`{"default_branch":"main"}`)},

		// 1. Explicit PR merged on default branch (branch deleted -> 404).
		"api repos/acme/app/git/ref/heads/feat-merged-pr": {Stderr: []byte("gh: Not Found (HTTP 404)"), Err: errors.New("exit 1")},
		"api repos/acme/app/pulls/10": {Stdout: []byte(`{
			"number":10,"html_url":"https://github.com/acme/app/pull/10","state":"closed",
			"merged":true,"merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `",
			"head":{"ref":"feat-merged-pr","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}
		}`)},
		"api repos/acme/app/compare/" + mergeSHA + "...main": {Stdout: []byte(`{"status":"ahead"}`)},

		// 2. Unbound branch lookup finds latest merged PR (ignores older merged PR & fork PR).
		"api repos/acme/app/git/ref/heads/feat-unbound": {Stdout: []byte(`{"ref":"refs/heads/feat-unbound","object":{"sha":"` + sha2 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls?state=all&head=acme%3Afeat-unbound&per_page=100": {Stdout: []byte(`[
			{"number":1,"state":"closed","merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `","head":{"ref":"feat-unbound","sha":"` + sha1 + `","repo":{"full_name":"fork/app"}}},
			{"number":2,"state":"closed","merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `","head":{"ref":"feat-unbound","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}},
			{"number":3,"html_url":"https://github.com/acme/app/pull/3","state":"closed","merged_at":"` + t2.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA2 + `","head":{"ref":"feat-unbound","sha":"` + sha2 + `","repo":{"full_name":"acme/app"}}}
		]`)},
		"api repos/acme/app/compare/" + mergeSHA2 + "...main": {Stdout: []byte(`{"status":"identical"}`)},

		// 3. Round-2 Finding #1: successor handed off AFTER PR #10 merged stays open until its own PR merges.
		"api repos/acme/app/git/ref/heads/feat-handoff": {Stdout: []byte(`{"ref":"refs/heads/feat-handoff","object":{"sha":"` + sha4 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls?state=all&head=acme%3Afeat-handoff&per_page=100": {Stdout: []byte(`[
			{"number":10,"state":"closed","merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `","head":{"ref":"feat-handoff","sha":"` + sha4 + `","repo":{"full_name":"acme/app"}}}
		]`)},

		// 4. Open PR on branch blocks close even if an older PR merged.
		"api repos/acme/app/git/ref/heads/feat-open-pr": {Stdout: []byte(`{"ref":"refs/heads/feat-open-pr","object":{"sha":"` + sha4 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls?state=all&head=acme%3Afeat-open-pr&per_page=100": {Stdout: []byte(`[
			{"number":11,"html_url":"https://github.com/acme/app/pull/11","state":"open","head":{"ref":"feat-open-pr","sha":"` + sha4 + `","repo":{"full_name":"acme/app"}}}
		]`)},

		// 5. Explicit open PR blocks close.
		"api repos/acme/app/git/ref/heads/feat-explicit-open": {Stdout: []byte(`{"ref":"refs/heads/feat-explicit-open","object":{"sha":"` + sha4 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls/12": {Stdout: []byte(`{
			"number":12,"html_url":"https://github.com/acme/app/pull/12","state":"open",
			"head":{"ref":"feat-explicit-open","sha":"` + sha4 + `","repo":{"full_name":"acme/app"}}
		}`)},

		// 6. Remote branch moved past merged PR head blocks close.
		"api repos/acme/app/git/ref/heads/feat-moved": {Stdout: []byte(`{"ref":"refs/heads/feat-moved","object":{"sha":"` + sha4 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls/13": {Stdout: []byte(`{
			"number":13,"html_url":"https://github.com/acme/app/pull/13","state":"closed","merged":true,
			"merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `",
			"head":{"ref":"feat-moved","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}
		}`)},

		// 7. Merge commit NOT on default branch blocks close.
		"api repos/acme/app/git/ref/heads/feat-off-default": {Stderr: []byte("404 Not Found"), Err: errors.New("exit 1")},
		"api repos/acme/app/pulls/14": {Stdout: []byte(`{
			"number":14,"html_url":"https://github.com/acme/app/pull/14","state":"closed","merged":true,
			"merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + sha3 + `",
			"head":{"ref":"feat-off-default","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}
		}`)},
		"api repos/acme/app/compare/" + sha3 + "...main": {Stdout: []byte(`{"status":"diverged"}`)},

		// 8. Closed unmerged explicit PR & mismatched branch explicit PR.
		"api repos/acme/app/git/ref/heads/feat-closed-unmerged": {Stderr: []byte("404"), Err: errors.New("exit 1")},
		"api repos/acme/app/pulls/15": {Stdout: []byte(`{
			"number":15,"state":"closed","merged":false,
			"head":{"ref":"feat-closed-unmerged","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}
		}`)},
		"api repos/acme/app/pulls/16": {Stdout: []byte(`{
			"number":16,"state":"closed","merged":true,"merged_at":"` + t1.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `",
			"head":{"ref":"other-branch","sha":"` + sha1 + `","repo":{"full_name":"acme/app"}}
		}`)},

		// 9. Archived via lightweight refs/tags/retired/* with branch gone.
		"api repos/acme/app/git/ref/heads/feat-retired":                            {Stderr: []byte("404 Not Found"), Err: errors.New("exit 1")},
		"api repos/acme/app/pulls?state=all&head=acme%3Afeat-retired&per_page=100": {Stdout: []byte(`[]`)},

		// 10. Archived via annotated refs/tags/archive/* with active branch unchanged at remoteSHA != BaseSHA.
		"api repos/acme/app/git/ref/heads/feat-archived-unchanged":                            {Stdout: []byte(`{"ref":"refs/heads/feat-archived-unchanged","object":{"sha":"` + sha2 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls?state=all&head=acme%3Afeat-archived-unchanged&per_page=100": {Stdout: []byte(`[]`)},

		// 11. Archived claim whose branch moved past HeadSHA is refused.
		"api repos/acme/app/git/ref/heads/feat-archived-moved":                            {Stdout: []byte(`{"ref":"refs/heads/feat-archived-moved","object":{"sha":"` + sha3 + `","type":"commit"}}`)},
		"api repos/acme/app/pulls?state=all&head=acme%3Afeat-archived-moved&per_page=100": {Stdout: []byte(`[]`)},

		// Tags for acme/app (retired lightweight at sha1, archive annotated at sha2).
		"api repos/acme/app/git/matching-refs/tags/retired/": {Stdout: []byte(`[
			{"ref":"refs/tags/unrelated","object":{"sha":"` + sha1 + `","type":"commit"}},
			{"ref":"refs/tags/retired/feat-retired","object":{"sha":"` + sha1 + `","type":"commit"}}
		]`)},
		"api repos/acme/app/git/matching-refs/tags/archive/": {Stdout: []byte(`[
			{"ref":"refs/tags/archive/feat-archived-unchanged","object":{"sha":"` + tagObjSHA + `","type":"tag"}}
		]`)},
		"api repos/acme/app/git/tags/" + tagObjSHA: {Stdout: []byte(`{"object":{"sha":"` + sha2 + `","type":"commit"}}`)},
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
		{Task: "t1", Repository: "acme/app", Branch: "feat-merged-pr", PullRequest: 10, RecordedAt: t0},
		{Task: "t2", Repository: "acme/app", Branch: "feat-unbound", RecordedAt: t0},
		{Task: "t3", Repository: "acme/app", Branch: "feat-handoff", BaseSHA: baseSHA, RecordedAt: t2}, // handed off after t1 merge
		{Task: "t4", Repository: "acme/app", Branch: "feat-open-pr", RecordedAt: t0},
		{Task: "t5", Repository: "acme/app", Branch: "feat-explicit-open", PullRequest: 12, RecordedAt: t0},
		{Task: "t6", Repository: "acme/app", Branch: "feat-moved", PullRequest: 13, RecordedAt: t0},
		{Task: "t7", Repository: "acme/app", Branch: "feat-off-default", PullRequest: 14, RecordedAt: t0},
		{Task: "t8", Repository: "acme/app", Branch: "feat-closed-unmerged", PullRequest: 15, RecordedAt: t0},
		{Task: "t9", Repository: "acme/app", Branch: "feat-closed-unmerged", PullRequest: 16, RecordedAt: t0},
		{Task: "t10", Repository: "acme/app", Branch: "feat-retired", HeadSHA: sha1, RecordedAt: t0},
		{Task: "t11", Repository: "acme/app", Branch: "feat-archived-unchanged", BaseSHA: baseSHA, RecordedAt: t0},
		{Task: "t12", Repository: "acme/app", Branch: "feat-archived-moved", HeadSHA: sha1, RecordedAt: t0},
		// Finding #3: active claim (no HeadSHA) at same BaseSHA as retired tag, branch gone -> NOT archived.
		{Task: "t13", Repository: "acme/app", Branch: "feat-retired", BaseSHA: sha1, RecordedAt: t3},
		// Missing metadata.
		{Task: "t14", Repository: "invalid", Branch: ""},
	}
	got := reg.VerifyMembers(context.Background(), Ref{Registry: RegistryGitHub, ID: "acme/app#1"}, members)
	if len(got) != len(members) {
		t.Fatalf("len(got) = %d, want %d", len(got), len(members))
	}
	// Ready cases: t1 (merged PR #10), t2 (unbound merged PR #3), t10 (retired tag), t11 (archive annotated tag).
	if !got[0].ReadyToClose || got[0].State != "landed" || got[0].LandedSHA != mergeSHA {
		t.Fatalf("t1 = %+v", got[0])
	}
	if !got[1].ReadyToClose || got[1].State != "landed" || got[1].LandedSHA != mergeSHA2 || got[1].PullRequest != 3 {
		t.Fatalf("t2 = %+v", got[1])
	}
	if !got[9].ReadyToClose || got[9].State != "archived" || got[9].ArchiveRef != "refs/tags/retired/feat-retired" {
		t.Fatalf("t10 = %+v", got[9])
	}
	if !got[10].ReadyToClose || got[10].State != "archived" || got[10].ArchiveRef != "refs/tags/archive/feat-archived-unchanged" {
		t.Fatalf("t11 = %+v", got[10])
	}
	// Refused cases: t3..t9, t12, t13, t14.
	for _, idx := range []int{2, 3, 4, 5, 6, 7, 8, 11, 12, 13} {
		if got[idx].ReadyToClose || got[idx].BlockingReason == "" {
			t.Fatalf("expected member[%d] (%s) refused with reason, got %+v", idx, got[idx].Task, got[idx])
		}
	}
	if !strings.Contains(got[5].BlockingReason, "moved past merged PR #13") {
		t.Fatalf("t6 reason = %q", got[5].BlockingReason)
	}
	if !strings.Contains(got[6].BlockingReason, "not on default branch") {
		t.Fatalf("t7 reason = %q", got[6].BlockingReason)
	}
	if !strings.Contains(got[11].BlockingReason, "moved past last known head") {
		t.Fatalf("t12 reason = %q", got[11].BlockingReason)
	}
}

func TestVerifyGitHubMembersRefusesFetchErrorsAndFallbackProvider(t *testing.T) {
	t.Parallel()
	sha1 := strings.Repeat("1", 40)
	mergeSHA := strings.Repeat("a", 40)
	tagObjSHA := strings.Repeat("c", 40)
	now := time.Now().UTC()

	cases := []struct {
		name   string
		member Member
		routes map[string]CommandResult
		want   string
	}{
		{
			name:   "branch ref error",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stderr: []byte("500 error"), Err: errors.New("boom")},
			},
			want: "cannot fetch remote branch",
		},
		{
			name:   "branch ref bad json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stdout: []byte("{")},
			},
			want: "cannot fetch remote branch",
		},
		{
			name:   "branch ref bad sha",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stdout: []byte(`{"object":{"sha":"not-a-sha"}}`)},
			},
			want: "invalid remote branch head SHA",
		},
		{
			name:   "default branch api error",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                 {Stderr: []byte("502"), Err: errors.New("502")},
			},
			want: "cannot fetch default branch",
		},
		{
			name:   "default branch bad json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                 {Stdout: []byte("{")},
			},
			want: "cannot fetch default branch",
		},
		{
			name:   "default branch empty",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                 {Stdout: []byte(`{"default_branch":""}`)},
			},
			want: "omitted default_branch",
		},
		{
			name:   "explicit pr error",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", PullRequest: 9},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                 {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls/9":         {Stderr: []byte("500"), Err: errors.New("500")},
			},
			want: "cannot fetch pull request state",
		},
		{
			name:   "explicit pr bad json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", PullRequest: 9},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b": {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                 {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls/9":         {Stdout: []byte("{")},
			},
			want: "cannot fetch pull request state",
		},
		{
			name:   "list prs error",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                            {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                            {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls?state=all&head=acme%3Ab&per_page=100": {Stderr: []byte("500"), Err: errors.New("500")},
			},
			want: "cannot fetch pull request state",
		},
		{
			name:   "list prs bad json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b"},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                            {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                            {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls?state=all&head=acme%3Ab&per_page=100": {Stdout: []byte("{")},
			},
			want: "cannot fetch pull request state",
		},
		{
			name:   "compare error",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", PullRequest: 9},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                 {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                 {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls/9":                         {Stdout: []byte(`{"number":9,"state":"closed","merged":true,"merged_at":"` + now.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `","head":{"ref":"b","sha":"` + sha1 + `"}}`)},
				"api repos/acme/r/compare/" + mergeSHA + "...main": {Stderr: []byte("500"), Err: errors.New("500")},
			},
			want: "cannot verify merge commit",
		},
		{
			name:   "compare bad json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", PullRequest: 9},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                 {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                 {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls/9":                         {Stdout: []byte(`{"number":9,"state":"closed","merged":true,"merged_at":"` + now.Format(time.RFC3339) + `","merge_commit_sha":"` + mergeSHA + `","head":{"ref":"b","sha":"` + sha1 + `"}}`)},
				"api repos/acme/r/compare/" + mergeSHA + "...main": {Stdout: []byte("{")},
			},
			want: "cannot verify merge commit",
		},
		{
			name:   "archive tags api error",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                            {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                            {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls?state=all&head=acme%3Ab&per_page=100": {Stdout: []byte(`[]`)},
				"api repos/acme/r/git/matching-refs/tags/retired/":            {Stderr: []byte("500"), Err: errors.New("500")},
			},
			want: "cannot fetch archive tags",
		},
		{
			name:   "archive tags bad json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                            {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                            {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls?state=all&head=acme%3Ab&per_page=100": {Stdout: []byte(`[]`)},
				"api repos/acme/r/git/matching-refs/tags/retired/":            {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r/git/matching-refs/tags/archive/":            {Stdout: []byte("{")},
			},
			want: "cannot fetch archive tags",
		},
		{
			name:   "annotated tag deref error",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                            {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                            {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls?state=all&head=acme%3Ab&per_page=100": {Stdout: []byte(`[]`)},
				"api repos/acme/r/git/matching-refs/tags/retired/":            {Stdout: []byte(`[{"ref":"refs/tags/retired/x","object":{"sha":"` + tagObjSHA + `","type":"tag"}}]`)},
				"api repos/acme/r/git/tags/" + tagObjSHA:                      {Stderr: []byte("500"), Err: errors.New("500")},
			},
			want: "cannot fetch archive tags",
		},
		{
			name:   "annotated tag deref bad json",
			member: Member{Task: "t", Repository: "acme/r", Branch: "b", HeadSHA: sha1},
			routes: map[string]CommandResult{
				"api repos/acme/r/git/ref/heads/b":                            {Stderr: []byte("404"), Err: errors.New("404")},
				"api repos/acme/r":                                            {Stdout: []byte(`{"default_branch":"main"}`)},
				"api repos/acme/r/pulls?state=all&head=acme%3Ab&per_page=100": {Stdout: []byte(`[]`)},
				"api repos/acme/r/git/matching-refs/tags/retired/":            {Stdout: []byte(`[{"ref":"refs/tags/retired/x","object":{"sha":"` + tagObjSHA + `","type":"tag"}}]`)},
				"api repos/acme/r/git/tags/" + tagObjSHA:                      {Stdout: []byte("{")},
			},
			want: "cannot fetch archive tags",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exec := func(_ context.Context, args ...string) CommandResult {
				return tc.routes[strings.Join(args, " ")]
			}
			got := VerifyGitHubMembers(context.Background(), exec, []Member{tc.member})
			if len(got) != 1 || got[0].ReadyToClose || !strings.Contains(got[0].BlockingReason, tc.want) {
				t.Fatalf("got = %+v, want BlockingReason containing %q", got, tc.want)
			}
		})
	}

	// Helpers: isGitHubNotFound nil err, isGitSHA invalid char, Registry.VerifyMembers fallback.
	if isGitHubNotFound(CommandResult{}) {
		t.Fatal("nil error should not be 404")
	}
	if isGitSHA(strings.Repeat("z", 40)) {
		t.Fatal("non-hex string accepted as SHA")
	}
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	customReg := NewRegistry(&dummyProvider{name: "custom"})
	fallback := customReg.VerifyMembers(cancelledCtx, Ref{Registry: "custom", ID: "1"}, []Member{{Task: "t", Repository: "acme/r", Branch: "b"}})
	if len(fallback) != 1 || fallback[0].ReadyToClose {
		t.Fatalf("fallback VerifyMembers = %+v", fallback)
	}
}

type dummyProvider struct{ name string }

func (d *dummyProvider) Registry() string                                { return d.name }
func (d *dummyProvider) Resolve(context.Context, Ref) (Info, error)      { return Info{}, nil }
func (d *dummyProvider) AppendStatus(context.Context, Ref, string) error { return nil }
func (d *dummyProvider) Close(context.Context, Ref, string) error        { return nil }
func (d *dummyProvider) RenderLink(Ref) (string, error)                  { return "", nil }
