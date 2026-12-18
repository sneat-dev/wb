package orchestrate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubchecks"
	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/githubobserver/testfixture"

	"github.com/sneat-dev/wb/internal/gitcli/gitclitest"
	"github.com/sneat-dev/wb/internal/streams"
	"github.com/sneat-dev/wb/internal/testenv"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// landFixture is a real repository plus a scripted GitHub. Every GitHub call
// the verb makes is answered from files under state/, so a test can change one
// fact — the head moved, a check failed, the diff touched a .go file — without
// reshaping the whole script.
type landFixture struct {
	root       string
	projects   string
	canonical  string
	remote     string
	state      string
	log        string
	headSHA    string
	baseSHA    string
	commitSHAs []string
}

func newLandFixture(t *testing.T, branch string, files ...string) *landFixture {
	t.Helper()
	// This file's tests are on internal/quality/testdata/unit_tier.pending
	// (task-17): every landing under test here reaches PullRequestLandOptions'
	// git/run seam (pr_land.go), which defaults to production's real
	// gitcli/runner adapters and so starts a real process through
	// task-24's guarded runner exactly as this fixture's own runEngineGit
	// calls already do outside it. AllowRealProcess is what the guard's own
	// refusal message names as the fix for a file already on that list.
	if len(files) == 0 {
		files = []string{"go.sum"}
	}
	root := t.TempDir()
	t.Setenv("WB_PROJECTS_ROOT", filepath.Join(root, "projects"))
	seed := pullRequestGitSeed(t)
	remote := filepath.Join(root, "remote.git")
	projects := filepath.Join(root, "projects")
	canonical := filepath.Join(projects, "acme", "app")
	runEngineGit(t, root, "clone", "--bare", "--no-hardlinks", seed, remote)
	testenv.ConfigureGitAutoMaintenanceOff(t, remote)
	// The fake GitHub commits in the remote itself (update-branch, another
	// landing advancing main), so it needs an identity of its own: a CI runner
	// has no global one to fall back on.
	runEngineGit(t, remote, "config", "user.name", "WB Test")
	runEngineGit(t, remote, "config", "user.email", "wb@example.test")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	runEngineGit(t, root, "clone", "--no-hardlinks", remote, canonical)
	runEngineGit(t, canonical, "config", "user.name", "WB Test")
	runEngineGit(t, canonical, "config", "user.email", "wb@example.test")

	fixture := &landFixture{
		root: root, projects: projects, canonical: canonical, remote: remote,
		state: filepath.Join(root, "state"), log: filepath.Join(root, "gh.log"),
	}
	if err := os.MkdirAll(fixture.state, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture.baseSHA = strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD"))

	// Build the pull request's branch: one commit per named file.
	runEngineGit(t, canonical, "checkout", "-b", branch)
	for index, file := range files {
		writeEngineFile(t, filepath.Join(canonical, file), "change "+file+"\n")
		runEngineGit(t, canonical, "add", "-A")
		runEngineGit(t, canonical, "commit", "-m", "change "+file)
		fixture.commitSHAs = append(fixture.commitSHAs, strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD")))
		_ = index
	}
	runEngineGit(t, canonical, "push", "-u", "origin", branch)
	fixture.headSHA = strings.TrimSpace(runEngineGit(t, canonical, "rev-parse", "HEAD"))
	runEngineGit(t, canonical, "checkout", "main")
	fixture.installGH(t, branch, files)
	return fixture
}

func (fixture *landFixture) writeState(t *testing.T, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(fixture.state, name), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (fixture *landFixture) readState(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixture.state, name))
	if err != nil {
		return ""
	}
	return string(raw)
}

func (fixture *landFixture) ghLog(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(fixture.log)
	if err != nil {
		return ""
	}
	return string(raw)
}

func (fixture *landFixture) installGH(t *testing.T, branch string, files []string) {
	t.Helper()
	filesJSON := make([]map[string]string, 0, len(files))
	for _, file := range files {
		// The classification reads the diff, so the fixture must carry one.
		// A manifest edit that only changes a version is what a mechanical
		// bump looks like on the wire.
		patch := "@@ -1,3 +1,3 @@\n \"dependencies\": {\n-    \"@acme/lib\": \"1.0.0\"\n+    \"@acme/lib\": \"2.0.0\"\n }"
		if file == "go.mod" {
			// The hunk carries its own `require (` opener: go.mod is judged
			// deny-by-default and a bare entry has no directive to judge.
			patch = "@@ -5,3 +5,3 @@\n require (\n-\tgithub.com/acme/lib v1.0.0\n+\tgithub.com/acme/lib v2.0.0\n )"
		}
		if !strings.HasSuffix(file, ".json") && !strings.HasSuffix(file, ".yaml") &&
			file != "go.mod" && file != "go.sum" {
			patch = "@@ -1,2 +1,3 @@\n package app\n+// changed\n"
		}
		filesJSON = append(filesJSON, map[string]string{"filename": file, "status": "modified", "patch": patch})
	}
	encodedFiles, err := json.Marshal(filesJSON)
	if err != nil {
		t.Fatal(err)
	}
	commits := make([]map[string]any, 0, len(fixture.commitSHAs))
	for index, sha := range fixture.commitSHAs {
		commits = append(commits, map[string]any{
			"sha":    sha,
			"commit": map[string]string{"message": "change " + files[index] + "\n\nCo-Authored-By: someone <x@example.test>"},
		})
	}
	encodedCommits, err := json.Marshal(commits)
	if err != nil {
		t.Fatal(err)
	}
	fixture.writeState(t, "pr-state", "open")
	fixture.writeState(t, "merged", "false")
	fixture.writeState(t, "head", fixture.headSHA)
	fixture.writeState(t, "head-repository", "acme/app")
	fixture.writeState(t, "files", string(encodedFiles))
	fixture.writeState(t, "commits", string(encodedCommits))
	fixture.writeState(t, "check-conclusion", "success")

	bin := filepath.Join(fixture.root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >>"$WB_LAND_LOG"
S="$WB_LAND_STATE"
head=$(cat "$S/head")
if [ -f "$S/head-from-remote" ] && git --git-dir="$WB_LAND_REMOTE" show-ref --verify --quiet "refs/heads/$WB_LAND_BRANCH"; then
  head=$(git --git-dir="$WB_LAND_REMOTE" rev-parse "refs/heads/$WB_LAND_BRANCH")
  printf '%s' "$head" >"$S/head"
fi
state=$(cat "$S/pr-state")
merged=$(cat "$S/merged")
case "$*" in
  'api repos/acme/app/pulls/7 --include'|'api repos/acme/app/pulls/7')
	if [ -f "$S/pr-view-fail-count" ]; then
	  failures=$(cat "$S/pr-view-fail-count")
	  if [ "$failures" -gt 0 ]; then
	    printf '%s' "$((failures - 1))" >"$S/pr-view-fail-count"
	    echo 'gh: Bad Gateway (HTTP 502)' >&2
	    exit 1
	  fi
	fi
    if [ -f "$S/fail-pr-view-once" ]; then
      rm -f "$S/fail-pr-view-once"
      # Self-kill with SIGKILL so Go's exec layer reports the exact
      # "signal: killed" *exec.ExitError a saturated host produces when its
      # context deadline expires and the subprocess is killed by signal - a
      # genuine kill classification, not text a PR body could forge by
      # merely appearing in stdout/stderr.
      kill -9 $$
    fi
    merge_sha=""
    if [ "$merged" = true ]; then merge_sha=$(git --git-dir="$WB_LAND_REMOTE" rev-parse refs/heads/main); fi
    # A test may pin the merge commit to one main has since moved past.
    if [ "$merged" = true ] && [ -f "$S/merge-sha" ]; then merge_sha=$(cat "$S/merge-sha"); fi
    # body is JSON-escaped already; a test may replace it through state.
    body='Summary line.\n\n## Details\nhidden'
    if [ -f "$S/body" ]; then body=$(cat "$S/body"); fi
    base_sha=""
    if [ -f "$S/base-sha" ]; then base_sha=$(cat "$S/base-sha"); fi
    # auto_merge mirrors GitHub: null while off, the request once armed. A
    # test may plant a request enabled before the landing (auto-merge-request).
    auto_merge=null
    if [ -f "$S/auto-merge-request" ]; then
      auto_merge=$(cat "$S/auto-merge-request")
    elif [ "$(cat "$S/auto-merge" 2>/dev/null)" = armed ]; then
      auto_merge='{"enabled_by":{"login":"wb-operator"},"merge_method":"merge","commit_title":"feat: the change (#7)","commit_message":"Pull request: acme/app#7\nReview: test\n"}'
    fi
    printf '{"number":7,"node_id":"PR_kwDOtest7","state":"%s","draft":false,"locked":false,"title":"feat: the change","body":"%s","merged":%s,"merge_commit_sha":"%s","mergeable":true,"mergeable_state":"clean","auto_merge":%s,"changed_files":%s,"head":{"ref":"%s","sha":"%s","repo":{"full_name":"%s"}},"base":{"ref":"main","sha":"%s"}}\n' \
      "$state" "$body" "$merged" "$merge_sha" "$auto_merge" "$(cat "$S/changed-files" 2>/dev/null || grep -o '"filename"' "$S/files" | wc -l | tr -d ' ')" "$WB_LAND_BRANCH" "$head" "$(cat "$S/head-repository")" "$base_sha"
    # M3: a force push that landed in the exact window between the
    # update-branch write and this read must be visible on the NEXT read,
    # never THIS one - the response above already used the head captured at
    # the top of this script invocation. Consuming it here, after building
    # this response, lets one scripted test drive two different reads
    # (waitForUpdatedHead's, then awaitLandablePullRequest's own re-read)
    # to two different heads without adding a fragile call counter.
    if [ -f "$S/pending-force-push" ]; then
      raced=$(cat "$S/pending-force-push")
      rm -f "$S/pending-force-push"
      printf '%s' "$raced" >"$S/head"
    fi ;;
  'api user')
    # The account WB acts as; a test may name another.
    login=wb-operator
    if [ -f "$S/viewer-login" ]; then login=$(cat "$S/viewer-login"); fi
    printf '{"login":"%s"}\n' "$login" ;;
  'api repos/acme/app/pulls/7/files?per_page=100 --include'|'api repos/acme/app/pulls/7/files?per_page=100') sed "s#{\"filename\"#{\"contents_url\":\"https://api.github.com/repos/acme/app/contents/f?ref=$head\",\"filename\"#g" "$S/files" ;;
  'api repos/acme/app/pulls/7/commits?per_page=100 --include'|'api repos/acme/app/pulls/7/commits?per_page=100') cat "$S/commits" ;;
  'api repos/acme/app/pulls?state=all&per_page=1&base='*|'api repos/acme/app/pulls?state=all&per_page=1&base='*' --include')
    # Pull requests onto the head branch; a test may name some.
    if [ -f "$S/open-onto-fail" ]; then printf '{"message":"Server Error"}\n'; exit 1; fi
    if [ -f "$S/open-onto" ]; then cat "$S/open-onto"; else printf '[]\n'; fi ;;
  'api repos/acme/app/issues/comments/'*)
    # comment-body is written by the test already JSON-escaped (no
    # surrounding quotes), so the shell only has to wrap it.
    if [ -f "$S/comment-body" ]; then
      printf '{"body":"%s"}\n' "$(cat "$S/comment-body")" ;
    else
      printf '{"message":"Not Found"}\n'; exit 1
    fi ;;
  'api --paginate repos/acme/app/commits/'*'/pulls')
    # The worktree inventory asks GitHub's commit-to-pull-request index while
    # deciding whether a checkout's work landed. Without this the inspection
    # fails, the candidate becomes a diagnostic, and the cleanup that is the
    # whole point of the default path silently has nothing to clean.
    sha=$(basename "$(dirname "$3")")
    merged=$(cat "$S/merged")
    if [ "$merged" = true ]; then
      merge_sha=$(git --git-dir="$WB_LAND_REMOTE" rev-parse refs/heads/main)
      printf '[{"number":7,"html_url":"https://github.com/acme/app/pull/7","state":"closed","merged_at":"2026-09-01T00:00:00Z","merge_commit_sha":"%s","head":{"ref":"%s","sha":"%s"},"base":{"ref":"main","sha":""}}]\n' \
        "$merge_sha" "$WB_LAND_BRANCH" "$sha"
    else
      printf '[]'
    fi ;;
  'api repos/acme/app/branches/main --include'|'api repos/acme/app/branches/main')
    # free-plan: a private repository whose plan offers neither classic
    # protection nor rulesets reports an empty, unenforced block.
    if [ -f "$S/free-plan" ]; then printf '%s\n' '{"protected":false,"protection":{"enabled":false,"required_status_checks":{"checks":[],"contexts":[],"enforcement_level":"off"}}}'; exit 0; fi
    printf '%s\n' '{"protected":true,"protection":{"required_status_checks":{"checks":[{"context":"CI","app_id":42}]}}}' ;;
  'api repos/acme/app/branches/main/protection/required_status_checks --include'|'api repos/acme/app/branches/main/protection/required_status_checks')
    if [ -f "$S/free-plan" ]; then echo 'gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)' >&2; exit 1; fi
    if [ -f "$S/unfenced" ]; then strict=false; else strict=true; fi
    printf '{"strict":%s,"contexts":[],"checks":[{"context":"CI","app_id":42}]}\n' "$strict" ;;
  'api repos/acme/app/rules/branches/main?per_page=100 --include'|'api repos/acme/app/rules/branches/main?per_page=100')
    if [ -f "$S/rules-403" ]; then echo 'gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)' >&2; exit 1; fi
    if [ -f "$S/rules" ]; then cat "$S/rules"; else printf '%s\n' '[]'; fi ;;
  'api repos/acme/app/git/ref/heads/main --include'|'api repos/acme/app/git/ref/heads/main')
    printf '{"object":{"sha":"%s"}}\n' "$(git --git-dir="$WB_LAND_REMOTE" rev-parse refs/heads/main)" ;;
  'api repos/acme/app/git/ref/heads/'*)
    ref="${2#*git/ref/heads/}"; ref="${ref% --include}"
    if git --git-dir="$WB_LAND_REMOTE" show-ref --verify --quiet "refs/heads/$ref"; then
      printf '{"object":{"sha":"%s"}}\n' "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "refs/heads/$ref")"
    else
      printf '{"message":"Not Found"}\n'; exit 1
    fi ;;
  'api --method DELETE repos/acme/app/git/refs/heads/'*)
    ref="${4#*git/refs/heads/}"
    git --git-dir="$WB_LAND_REMOTE" update-ref -d "refs/heads/$ref" ;;
  *'/check-runs?per_page=100 --include'|*'/check-runs?per_page=100')
    if [ -f "$S/fail-check-runs-once" ]; then
      # A hard, non-transient failure (no HTTP status code, no signal-killed
      # text) reading checks - used to prove a fix made earlier in the same
      # attempt (an update-branch fast-forward note, M1) survives a later
      # step in the same call failing outright.
      rm -f "$S/fail-check-runs-once"
      printf '{"message":"deliberately failed for a test"}\n' >&2
      exit 1
    fi
    if [ -f "$S/advance-on-checks" ]; then
      # Another landing reaches main while this candidate's checks run.
      rm -f "$S/advance-on-checks"
      tip=$(git --git-dir="$WB_LAND_REMOTE" rev-parse refs/heads/main)
      next=$(git --git-dir="$WB_LAND_REMOTE" commit-tree "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$tip^{tree}")" -p "$tip" -m "landed mid-wait")
      git --git-dir="$WB_LAND_REMOTE" update-ref refs/heads/main "$next"
    fi
    if [ -f "$S/foreign-push-on-checks" ]; then
      # A commit nobody reviewed is pushed to the pull request's branch
      # while its checks run.
      rm -f "$S/foreign-push-on-checks"
      next=$(git --git-dir="$WB_LAND_REMOTE" commit-tree "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$head^{tree}")" -p "$head" -m "fix pushed mid-wait, not reviewed")
      git --git-dir="$WB_LAND_REMOTE" update-ref "refs/heads/$WB_LAND_BRANCH" "$next"
      printf '%s' "$next" >"$S/head"
      if [ -f "$S/github-merges-foreign-push" ]; then
        # An auto-merge someone else enabled lands that push once green.
        git --git-dir="$WB_LAND_REMOTE" update-ref refs/heads/main "$next"
        printf 'true' >"$S/merged"
        printf 'closed' >"$S/pr-state"
      fi
    fi
    if [ -f "$S/auto-merge-lands-on-checks" ]; then
      # GitHub's own armed auto-merge lands the exact candidate head right
      # between the wait's own stable-terminal decision (reached after the
      # FIRST check-runs read leaves the target untouched) and its final
      # re-read of the target (which this, the SECOND check-runs read,
      # precedes within the same iteration) - the precise race #600
      # reports: main moves to the candidate head itself (an ordinary
      # fast-forward, not a foreign commit) and the pull request reports
      # merged/closed from here on, with every check still green.
      count=$(( $(cat "$S/checkruns-count" 2>/dev/null || echo 0) + 1 ))
      printf '%s' "$count" >"$S/checkruns-count"
      if [ "$count" -ge 2 ]; then
        rm -f "$S/auto-merge-lands-on-checks"
        git --git-dir="$WB_LAND_REMOTE" update-ref refs/heads/main "$head"
        printf 'true' >"$S/merged"
        printf 'closed' >"$S/pr-state"
      fi
    fi
    if [ -f "$S/check-runs" ]; then
      cat "$S/check-runs"
    else
      if [ -f "$S/check-pending" ]; then
        printf '%s\n' '{"total_count":1,"check_runs":[{"name":"CI","status":"in_progress","conclusion":null,"app":{"id":42}}]}'
      else
        printf '{"total_count":1,"check_runs":[{"name":"CI","status":"completed","conclusion":"%s","app":{"id":42}}]}\n' "$(cat "$S/check-conclusion")"
      fi
    fi ;;
  'api --method PUT repos/acme/app/pulls/7/merge')
    echo "merge called with no arguments" >&2; exit 2 ;;
  *'/status?per_page=100 --include'|*'/status?per_page=100')
    if [ -f "$S/statuses" ]; then cat "$S/statuses"; else printf '%s\n' '{"total_count":0,"statuses":[]}'; fi ;;
  'api repos/acme/app/commits/'*' --include'|'api repos/acme/app/commits/'*)
    # A singular commit lookup (#586's parent-shape check), never a
    # /check-runs or /status suffix — those match the patterns above first.
    if [ -f "$S/commit-read-fails" ]; then
      echo 'gh: Server Error (HTTP 502)' >&2; exit 1
    fi
    sha="${2#*commits/}"
    sha="${sha% --include}"
    parents=$(git --git-dir="$WB_LAND_REMOTE" show -s --format=%P "$sha" 2>/dev/null)
    parents_json="[]"
    if [ -n "$parents" ]; then
      parents_json="["
      first=1
      for p in $parents; do
        if [ "$first" -eq 0 ]; then parents_json="$parents_json,"; fi
        parents_json="$parents_json{\"sha\":\"$p\"}"
        first=0
      done
      parents_json="$parents_json]"
    fi
    printf '{"sha":"%s","parents":%s}\n' "$sha" "$parents_json" ;;
  'api repos/acme/app/compare/'*)
    if [ -f "$S/fail-compare-once" ]; then
      # A hard, non-transient failure (no HTTP status code, no signal-killed
      # text) on the FIRST post-update-branch behind-check - used to prove a
      # fix made earlier in the same attempt (an update-branch fast-forward
      # note, M1) survives a later step in the same call failing outright.
      rm -f "$S/fail-compare-once"
      printf '{"message":"deliberately failed for a test"}\n' >&2
      exit 1
    fi
    pair="${2#*compare/}"
    left="${pair%%...*}"
    right="${pair#*...}"
    if git --git-dir="$WB_LAND_REMOTE" merge-base --is-ancestor "$left" "$right" 2>/dev/null; then
      status=ahead
      if [ "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$left")" = "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$right")" ]; then status=identical; fi
    else
      status=behind
    fi
    printf '{"status":"%s","base_commit":{"sha":"%s"},"merge_base_commit":{"sha":"%s"}}\n' \
      "$status" "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$left")" "$(git --git-dir="$WB_LAND_REMOTE" merge-base "$left" "$right" 2>/dev/null || git --git-dir="$WB_LAND_REMOTE" rev-parse "$left")" ;;
  'api --method PUT repos/acme/app/pulls/7/merge'*)
    if [ -f "$S/merge-forbidden" ]; then
      echo 'gh: Resource not accessible by integration (HTTP 403)' >&2; exit 1
    fi
    if [ -f "$S/github-merges-foreign-push-at-merge" ]; then
      # After the wait passed, someone pushed and an auto-merge someone else
      # enabled merged that push before WB's own merge write arrived.
      rm -f "$S/github-merges-foreign-push-at-merge"
      head=$(cat "$S/head")
      next=$(git --git-dir="$WB_LAND_REMOTE" commit-tree "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$head^{tree}")" -p "$head" -m "fix pushed after the wait, not reviewed")
      git --git-dir="$WB_LAND_REMOTE" update-ref "refs/heads/$WB_LAND_BRANCH" "$next"
      git --git-dir="$WB_LAND_REMOTE" update-ref refs/heads/main "$next"
      printf '%s' "$next" >"$S/head"
      printf 'true' >"$S/merged"
      printf 'closed' >"$S/pr-state"
    fi
    if [ "$(cat "$S/merged")" = true ]; then
      printf '{"message":"Pull Request is not mergeable"}\n'; exit 1
    fi
    requested=""
    for arg in "$@"; do
      case "$arg" in sha=*) requested="${arg#sha=}" ;; esac
    done
    if [ "$requested" != "$(cat "$S/head")" ]; then
      printf '{"message":"Head branch was modified. Review and try the merge again."}\n'; exit 1
    fi
    printf '%s' "$*" >"$S/merge-args"
    git --git-dir="$WB_LAND_REMOTE" update-ref refs/heads/main "$requested"
    printf 'true' >"$S/merged"
    printf 'closed' >"$S/pr-state"
	if [ -f "$S/merge-transient-after-success" ]; then
	  printf '20' >"$S/pr-view-fail-count"
	  echo 'gh: Bad Gateway (HTTP 502)' >&2
	  exit 1
	fi
    printf '{"sha":"%s","merged":true,"message":"Pull Request successfully merged"}\n' "$requested" ;;
  'api --method POST repos/acme/app/issues/7/comments'*)
    printf '%s\n' "$*" >>"$S/posted-comments"
    printf '{"html_url":"https://github.com/acme/app/pull/7#issuecomment-1"}\n' ;;
  'api graphql'*)
    # Auto-merge is armed and withdrawn through GraphQL. The fixture records
    # that it was asked, so a test can assert arming without a real GitHub.
    case "$*" in
      *closingIssuesReferences*)
        if [ -f "$S/closes" ]; then
          printf '{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":%s}}}}}\n' "$(cat "$S/closes")"
        else
          printf '{"data":{"repository":{"pullRequest":{"closingIssuesReferences":{"nodes":[]}}}}}\n'
        fi ;;
      *enablePullRequestAutoMerge*)
        if [ -f "$S/auto-merge-unavailable" ]; then
          printf '{"errors":[{"message":"Pull request Auto merge is not allowed for this repository"}]}\n' >&2
          exit 1
        fi
        printf 'armed' >"$S/auto-merge"
        printf '%s' "$*" >"$S/auto-merge-args"
        printf '{"data":{"enablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":{"enabledAt":"2026-09-18T00:00:00Z"}}}}}\n' ;;
      *disablePullRequestAutoMerge*)
        printf '%s\n' "$*" >>"$S/auto-merge-disable-calls"
        if [ -f "$S/disable-auto-merge-fails" ]; then
          printf '{"errors":[{"message":"Resource not accessible by integration"}]}\n' >&2
          exit 1
        fi
        printf 'disabled' >"$S/auto-merge"
        rm -f "$S/auto-merge-request"
        printf '{"data":{"disablePullRequestAutoMerge":{"pullRequest":{"autoMergeRequest":null}}}}\n' ;;
      *enqueuePullRequest*)
        # GitHub's merge queue: the fixture records the pinned head and
        # queues the pull request; queue-outcome decides what the queue does
        # on its next observation (see the isInMergeQueue case).
        printf '%s' "$*" >"$S/enqueue-args"
        printf '1' >"$S/queued"
        printf '{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"state":"QUEUED","position":1}}}}\n' ;;
      *isInMergeQueue*)
        if [ -f "$S/queued" ]; then
          case "$(cat "$S/queue-outcome" 2>/dev/null)" in
            merge)
              tip=$(git --git-dir="$WB_LAND_REMOTE" rev-parse refs/heads/main)
              group=$(git --git-dir="$WB_LAND_REMOTE" commit-tree "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$head^{tree}")" -p "$tip" -p "$head" -m "Merge pull request #7")
              git --git-dir="$WB_LAND_REMOTE" update-ref refs/heads/main "$group"
              rm -f "$S/queued"; printf 'true' >"$S/merged"; printf 'closed' >"$S/pr-state"; merged=true ;;
            fail)
              rm -f "$S/queued"; printf 'failed_checks' >"$S/queue-removed" ;;
          esac
        fi
        gstate=OPEN; queued=false; entry=null; nodes='[]'; commit=null
        if [ "$merged" = true ]; then gstate=MERGED; commit="{\"oid\":\"$(git --git-dir="$WB_LAND_REMOTE" rev-parse refs/heads/main)\"}"; fi
        if [ -f "$S/queued" ]; then
          queued=true; entry='{"state":"AWAITING_CHECKS","position":1}'; nodes='[{"__typename":"AddedToMergeQueueEvent"}]'
        elif [ -f "$S/queue-removed" ]; then
          nodes="[{\"__typename\":\"RemovedFromMergeQueueEvent\",\"reason\":\"$(cat "$S/queue-removed")\",\"createdAt\":\"2026-10-21T12:00:00Z\"}]"
        fi
        printf '{"data":{"repository":{"pullRequest":{"id":"PR_kwDOtest7","state":"%s","merged":%s,"headRefOid":"%s","isInMergeQueue":%s,"mergeCommit":%s,"mergeQueueEntry":%s,"timelineItems":{"nodes":%s}}}}}\n' \
          "$gstate" "$merged" "$head" "$queued" "$commit" "$entry" "$nodes" ;;
      *) echo "unexpected graphql: $*" >&2; exit 2 ;;
    esac ;;
  'api --method PUT repos/acme/app/pulls/7/update-branch'*)
    if [ -f "$S/update-conflict" ]; then
      printf '{"message":"merge conflict between base and head"}\n' >&2; exit 1
    fi
    # #1107: someone pushes application code between WB's read and its
    # update-branch write, so the compare-and-swap fails and WB adopts the
    # pushed head (one parent, never an update merge) on its re-read.
    if [ -f "$S/foreign-push-before-update" ]; then
      rm -f "$S/foreign-push-before-update"
      tip=$(cat "$S/head")
      blob=$(printf 'package app\n\nfunc injected() {}\n' | git --git-dir="$WB_LAND_REMOTE" hash-object -w --stdin)
      tree=$( (git --git-dir="$WB_LAND_REMOTE" ls-tree "$tip"; printf '100644 blob %s\tinjected.go\n' "$blob") | git --git-dir="$WB_LAND_REMOTE" mktree)
      pushed=$(git --git-dir="$WB_LAND_REMOTE" commit-tree "$tree" -p "$tip" -m "foreign push adding application code")
      git --git-dir="$WB_LAND_REMOTE" update-ref "refs/heads/$(cat "$S/head-ref" 2>/dev/null || echo feature)" "$pushed"
      printf '%s' "$pushed" >"$S/head"
    fi
    expected=""
    for arg in "$@"; do
      case "$arg" in expected_head_sha=*) expected="${arg#expected_head_sha=}" ;; esac
    done
    if [ "$expected" != "$(cat "$S/head")" ]; then
      printf '{"message":"expected head sha didn'"'"'t match current head ref"}\n' >&2; exit 1
    fi
    # Move the branch onto main, exactly as GitHub would, and publish the new
    # head so the verb re-reads a different SHA.
    git --git-dir="$WB_LAND_REMOTE" fetch . refs/heads/main >/dev/null 2>&1 || true
    merged=$(git --git-dir="$WB_LAND_REMOTE" commit-tree "$(git --git-dir="$WB_LAND_REMOTE" rev-parse "$(cat "$S/head")^{tree}")" \
      -p "$(cat "$S/head")" -p "$(git --git-dir="$WB_LAND_REMOTE" rev-parse refs/heads/main)" -m "Merge main into feature")
    git --git-dir="$WB_LAND_REMOTE" update-ref "refs/heads/$(cat "$S/head-ref" 2>/dev/null || echo feature)" "$merged"
    printf '%s' "$merged" >"$S/head"
    printf 'updated' >"$S/update-branch"
    # The pull request's diff as GitHub serves it once the update lands.
    if [ -f "$S/files-after-update" ]; then mv "$S/files-after-update" "$S/files"; fi
    if [ -f "$S/fail-compare-after-update" ]; then
      rm -f "$S/fail-compare-after-update"
      printf '1' >"$S/fail-compare-once"
    fi
    # M3: a test arms a force push that "lands" in the exact race window
    # between this write and the engine's own re-read, by naming the head it
    # should land as. See the pulls/7 read case above for how it surfaces on
    # the NEXT read only.
    if [ -f "$S/force-push-race" ]; then
      raced=$(cat "$S/force-push-race")
      rm -f "$S/force-push-race"
      printf '%s' "$raced" >"$S/pending-force-push"
    fi
    printf '{"message":"Updating pull request branch.","url":"https://api.github.com/repos/acme/app/pulls/7"}\n' ;;
  'api --paginate repos/acme/app/pulls?'*)
    # Open pull requests by head or base, as cleanup's guard asks.
    if [ -f "$S/open-pulls" ]; then cat "$S/open-pulls"; else printf '[]\n'; fi ;;
  *) echo "unexpected gh command: $*" >&2; exit 2 ;;
esac
`
	if err := testenv.WriteExecutableFile(filepath.Join(bin, "gh"), []byte(testfixture.WithEmptyActionsRuns(script)), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WB_LAND_STATE", fixture.state)
	t.Setenv("WB_LAND_LOG", fixture.log)
	t.Setenv("WB_LAND_REMOTE", fixture.remote)
	t.Setenv("WB_LAND_BRANCH", branch)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// failNextPullRequestReadWithSignalKilled arranges for the next `gh api
// repos/.../pulls/7` read to fail exactly once as a saturated host would: the
// gh subprocess killed by signal when its exec context ran out, with no HTTP
// status ever parsed. It must not stop the landing that reads it.
func (fixture *landFixture) failNextPullRequestReadWithSignalKilled(t *testing.T) {
	t.Helper()
	fixture.writeState(t, "fail-pr-view-once", "1")
}

// pushForeignCommit simulates a push WB did not make: one ordinary,
// single-parent commit on top of the pull request's current head, published
// directly in the fixture's fake remote (and reflected in the fake gh's
// "head" state, which is what the PR-view endpoint serves). #586's
// review-stale check must see this as a foreign advance: an update-branch
// merge always has two parents, and this commit has one.
func (fixture *landFixture) pushForeignCommit(t *testing.T, branch string) string {
	t.Helper()
	tip := strings.TrimSpace(fixture.readState(t, "head"))
	tree := strings.TrimSpace(runEngineGit(t, fixture.remote, "rev-parse", tip+"^{tree}"))
	next := strings.TrimSpace(runEngineGit(t, fixture.remote, "commit-tree", tree, "-p", tip, "-m", "foreign fix, not reviewed"))
	runEngineGit(t, fixture.remote, "update-ref", "refs/heads/"+branch, next)
	fixture.writeState(t, "head", next)
	return next
}

func landOptions(fixture *landFixture) PullRequestLandOptions {
	return PullRequestLandOptions{
		Repository: "acme/app", PullRequest: "7", ProjectsRoot: fixture.projects,
		Keep: true, CheckPollInterval: time.Millisecond, Slice: 10 * time.Second,
	}
}

func TestPullRequestLandPartitionsLongTimeoutIntoBoundedSlices(t *testing.T) {
	t.Parallel()
	var got []time.Duration
	for remaining := 20 * time.Minute; remaining > 0; {
		slice, err := pullRequestLandWaitSlice(remaining)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, slice)
		remaining -= slice
	}
	want := []time.Duration{9 * time.Minute, 9 * time.Minute, 2 * time.Minute}
	if !slices.Equal(got, want) {
		t.Fatalf("wait slices = %v, want %v", got, want)
	}
	for _, slice := range got {
		if slice > githubchecks.MaxForegroundCheckWaitSlice {
			t.Fatalf("slice %s exceeds %s", slice, githubchecks.MaxForegroundCheckWaitSlice)
		}
	}
}

func TestPullRequestLandContinuesPendingBoundedSlicesWithinTotalBudget(t *testing.T) {
	t.Parallel()
	options := githubchecks.PullRequestWaitOptions{
		Repository: "acme/app", PullRequest: "7", Target: "main", Head: strings.Repeat("a", 40),
		Slice: 20 * time.Minute, CheckPollInterval: time.Minute,
	}
	var observed []time.Duration
	result, err := waitForPullRequestLandChecksWith(context.Background(), options, func(_ context.Context, current githubchecks.PullRequestWaitOptions) (githubchecks.PullRequestWaitResult, error) {
		observed = append(observed, current.Slice)
		status := githubchecks.PullRequestWaitPending
		if len(observed) == 3 {
			status = githubchecks.PullRequestWaitPassed
		}
		return githubchecks.PullRequestWaitResult{Status: status}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != githubchecks.PullRequestWaitPassed {
		t.Fatalf("status = %s, want %s", result.Status, githubchecks.PullRequestWaitPassed)
	}
	want := []time.Duration{9 * time.Minute, 9 * time.Minute, 2 * time.Minute}
	if !slices.Equal(observed, want) {
		t.Fatalf("observed slices = %v, want %v", observed, want)
	}
}

func TestPullRequestLandRejectsNonPositiveTimeout(t *testing.T) {
	t.Parallel()
	for _, timeout := range []time.Duration{0, -time.Second} {
		if _, err := pullRequestLandWaitSlice(timeout); err == nil {
			t.Fatalf("timeout %s was accepted", timeout)
		}
	}
}

// A dependency bump whose diff touches only manifests lands with no review
// ledger entry, on the batch verification alone.
func TestLandMechanicalBumpNeedsNoApproval(t *testing.T) {
	fixture := newLandFixture(t, "bump/deps", "go.mod", "go.sum")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if !result.Mechanical || len(result.NonManifest) != 0 {
		t.Fatalf("classification = %#v", result)
	}
	if result.MergeSHA == "" || !result.LandingOnBase {
		t.Fatalf("landing evidence = %#v", result)
	}
	if result.CanonicalSync != "fast_forwarded" {
		t.Fatalf("canonical sync = %q, want fast_forwarded", result.CanonicalSync)
	}
	if canonicalHead := strings.TrimSpace(runEngineGit(t, fixture.canonical, "rev-parse", "HEAD")); canonicalHead != result.MergeSHA {
		t.Fatalf("canonical HEAD = %s, want exact landing %s", canonicalHead, result.MergeSHA)
	}
	if !result.BranchDeleted {
		t.Fatal("the source branch must be retired by the landing that made it redundant")
	}
	if result.ExitCode() != 0 {
		t.Fatalf("exit code = %d", result.ExitCode())
	}
	if log := fixture.ghLog(t); strings.Contains(log, "pr checks") || strings.Contains(log, "--slurp") {
		t.Fatalf("the verb must not use gh CLI surfaces the installed 2.45 lacks:\n%s", log)
	}
}

func TestLandPullRequestResumeReconcilesMergeAfterTransientWriteAndRead(t *testing.T) {
	fixture := newLandFixture(t, "bump/transient-recovery", "go.mod", "go.sum")
	fixture.writeState(t, "merge-transient-after-success", "1")
	options := landOptions(fixture)
	options.Keep = false

	first, err := LandPullRequest(context.Background(), options)
	if err == nil || !githubobserver.IsTransientGitHubFailure(err) || !strings.Contains(err.Error(), "resumable: wb pr land acme/app#7") {
		t.Fatalf("first landing = %+v err=%v, want resumable transient failure", first, err)
	}
	if fixture.readState(t, "merged") != "true" {
		t.Fatal("fixture did not merge before losing the response")
	}
	fixture.writeState(t, "pr-view-fail-count", "0")

	resumed, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatalf("resume already-merged pull request: result=%+v err=%v", resumed, err)
	}
	if resumed.Outcome != LandSuccess || !resumed.LandingOnBase || resumed.CanonicalSync == "" || !resumed.BranchDeleted {
		t.Fatalf("resume did not finish remote verification, canonical sync, and branch cleanup: %+v", resumed)
	}
}

// The same pull request, titled as a bump, whose diff also edits a source file:
// classified from the diff, and refused without a recorded approval.
func TestLandRefusesABumpWhoseDiffTouchesCode(t *testing.T) {
	fixture := newLandFixture(t, "bump/deps-and-code", "go.mod", "main.go")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != LandRefusalUnapprovedPatch {
		t.Fatalf("outcome = %s (%s)", result.Outcome, result.RefusalCode)
	}
	if result.Mechanical {
		t.Fatal("a diff touching main.go is not a mechanical bump, whatever the pull request is titled")
	}
	if !strings.Contains(result.Reason, "main.go") {
		t.Fatalf("the refusal must name what made it non-mechanical: %q", result.Reason)
	}
	if !strings.Contains(result.SanctionedCommand, "--approved-by") {
		t.Fatalf("sanctioned command = %q", result.SanctionedCommand)
	}
	if result.ExitCode() != 2 {
		t.Fatalf("a refusal exits 2, not %d", result.ExitCode())
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("a refused landing must not have merged anything")
	}

	approved := landOptions(fixture)
	approved.ApprovedBy = "https://github.com/acme/app/pull/7#issuecomment-1"
	// #1105: the review comment names the head it reviewed.
	fixture.writeState(t, "comment-body", "Approved.\\nReviewed-Head: "+fixture.headSHA)
	landed, err := LandPullRequest(context.Background(), approved)
	if err != nil {
		t.Fatal(err)
	}
	if landed.Outcome != LandSuccess || landed.ApprovedBy == "" {
		t.Fatalf("approved landing = %#v", landed)
	}
}

func TestLandRefusesADraftAndAFailedCheck(t *testing.T) {
	fixture := newLandFixture(t, "feature/failing", "go.mod")
	fixture.writeState(t, "check-conclusion", "failure")

	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandFindings || result.RefusalCode != LandRefusalChecksFailed {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.ExitCode() != 1 {
		t.Fatalf("a failing check is a finding (exit 1), not a refusal: %d", result.ExitCode())
	}
	// #600: the finding must name the failing check. This fixture's mocked
	// check-run carries no annotation and no Actions run/job link, so the
	// finding falls back to the quoted check name alone ("CI") rather than
	// fabricating a diagnosis line.
	if !strings.HasSuffix(result.Reason, `; "check-run:CI"`) {
		t.Fatalf("reason must end with the quoted failing check name: %q", result.Reason)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("a red pull request must not merge")
	}
}

// The squash message aggregates the branch: the pull request's title as the
// subject, and every source commit named in the body.
func TestLandAggregatesSourceCommitsIntoTheSquashMessage(t *testing.T) {
	fixture := newLandFixture(t, "feature/aggregate", "go.mod", "go.sum")
	options := landOptions(fixture)
	options.MergeMethod = "squash"
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s: %s", result.Outcome, result.Reason)
	}
	arguments := fixture.readState(t, "merge-args")
	if !strings.Contains(arguments, "merge_method=squash") {
		t.Fatalf("explicit squash landing route: %q", arguments)
	}
	if !strings.Contains(arguments, "commit_title=feat: the change (#7)") {
		t.Fatalf("the subject must be the pull request title, not the branch's first commit: %q", arguments)
	}
	for _, wanted := range []string{"Source commits:", "change go.mod", "change go.sum", "Summary line."} {
		if !strings.Contains(arguments, wanted) {
			t.Fatalf("the aggregated body is missing %q:\n%s", wanted, arguments)
		}
	}
	if strings.Contains(arguments, "Co-Authored-By") {
		t.Fatalf("trailers are provenance, not information about the change:\n%s", arguments)
	}
	if got := result.ManualEquivalent[3]; !strings.HasSuffix(got, "--squash") {
		t.Fatalf("manual squash equivalent = %q", got)
	}
	if strings.Contains(arguments, "## Details") {
		t.Fatalf("the body summary must stop at the first heading:\n%s", arguments)
	}
}

func TestLandDefaultsToMergeCommit(t *testing.T) {
	fixture := newLandFixture(t, "feature/merge-default", "go.mod")
	result, err := LandPullRequest(context.Background(), landOptions(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s: %s", result.Outcome, result.Reason)
	}
	arguments := fixture.readState(t, "merge-args")
	if !strings.Contains(arguments, "merge_method=merge") {
		t.Fatalf("merge commit must be the default landing route: %q", arguments)
	}
	if strings.Contains(arguments, "commit_title=") || strings.Contains(arguments, "commit_message=") {
		t.Fatalf("default merge must defer to repository PR-title/PR-body policy: %q", arguments)
	}
}

func TestLandPreservesExplicitRebaseMethod(t *testing.T) {
	fixture := newLandFixture(t, "feature/rebase-explicit", "go.mod")
	options := landOptions(fixture)
	options.MergeMethod = "rebase"
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s: %s", result.Outcome, result.Reason)
	}
	if arguments := fixture.readState(t, "merge-args"); !strings.Contains(arguments, "merge_method=rebase") {
		t.Fatalf("explicit rebase method was not preserved: %q", arguments)
	}
	if got := result.ManualEquivalent[3]; !strings.HasSuffix(got, "--rebase") {
		t.Fatalf("manual rebase equivalent = %q", got)
	}
}

func TestLandRequiresExplicitSquashForKeepCommits(t *testing.T) {
	fixture := newLandFixture(t, "feature/keep-method", "go.mod")
	for _, testCase := range []struct {
		name     string
		method   string
		explicit bool
	}{
		{name: "default merge", method: "merge"},
		{name: "explicit merge", method: "merge", explicit: true},
		{name: "explicit rebase", method: "rebase", explicit: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			options := landOptions(fixture)
			options.MergeMethod = testCase.method
			options.MergeMethodExplicit = testCase.explicit
			options.KeepCommits = []string{fixture.commitSHAs[0]}
			options.Reason = "it must stand alone"
			if _, err := LandPullRequest(context.Background(), options); err == nil || !strings.Contains(err.Error(), "explicit --merge-method squash") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestLandRefusesKeepCommitsWithoutAReason(t *testing.T) {
	fixture := newLandFixture(t, "feature/keep", "go.mod", "go.sum")
	options := landOptions(fixture)
	options.MergeMethod = "squash"
	options.MergeMethodExplicit = true
	options.KeepCommits = []string{fixture.commitSHAs[0]}

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != LandRefusalKeepReasonMissing {
		t.Fatalf("outcome = %s (%s)", result.Outcome, result.RefusalCode)
	}
	if !strings.Contains(result.SanctionedCommand, "--reason") {
		t.Fatalf("the refusal must name --reason: %q", result.SanctionedCommand)
	}
}

// #1106: a mechanical bump lands without a review, so --keep-commits (which
// rewrites its commits) is refused before anything is rewritten, naming the
// same landing without it.
//
//nolint:paralleltest // newLandFixture installs the fake gh with t.Setenv (PATH and fixture state)
func TestLandRefusesKeepCommitsOnAMechanicalBump(t *testing.T) {
	fixture := newLandFixture(t, "feature/keep-bump", "go.mod")
	options := landOptions(fixture)
	options.MergeMethod = "squash"
	options.MergeMethodExplicit = true
	options.KeepCommits = []string{fixture.commitSHAs[0]}
	options.Reason = "it is worth its own commit"

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != LandRefusalKeepCommitsMechanical {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if strings.Contains(result.SanctionedCommand, "--keep-commits") || !strings.Contains(result.SanctionedCommand, "--merge-method squash") {
		t.Fatalf("command = %q, want the same landing without --keep-commits", result.SanctionedCommand)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("a refused landing merged")
	}
}

func TestLandRefusesAKeptCommitThatIsNotOnTheBranch(t *testing.T) {
	fixture := newLandFixture(t, "feature/keep-unknown", "main.go")
	options := landOptions(fixture)
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)
	options.MergeMethod = "squash"
	options.MergeMethodExplicit = true
	options.KeepCommits = []string{strings.Repeat("b", 40)}
	options.Reason = "it is worth its own commit"

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != LandRefusalKeepUnknownCommit {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
}

func TestLandKeepCommitsRetiresTheRewrittenRemoteHead(t *testing.T) {
	fixture := newLandFixture(t, "feature/keep-success", "a.go", "b.go")
	if _, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{
		ProjectsRoot: fixture.projects, Operation: "keep-success",
		Branch: "feature/keep-success", BranchChosen: true, Resume: true,
		WorkLog: worktrees.WorkLogOptions{Model: "test-model"},
	}); err != nil {
		t.Fatal(err)
	}
	fixture.writeState(t, "head-from-remote", "true")
	options := landOptions(fixture)
	options.MergeMethod = "squash"
	options.MergeMethodExplicit = true
	options.KeepCommits = []string{fixture.commitSHAs[0]}
	options.Reason = "the first commit must remain independently bisectable"
	options.BuildCommand = []string{"sh", "-c", "exit 0"}
	options.ApprovedBy = reviewFileFor(t, fixture.headSHA)

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if result.HeadSHA == fixture.headSHA {
		t.Fatalf("head was not rewritten: %s", result.HeadSHA)
	}
	if !result.BranchDeleted {
		t.Fatal("rewritten pull request branch was not retired")
	}
	if output, err := runGitAllowFail(defaultRunner, fixture.canonical, "ls-remote", "origin", "refs/heads/feature/keep-success"); err != nil {
		t.Fatal(err)
	} else if strings.TrimSpace(output) != "" {
		t.Fatalf("rewritten remote branch still exists: %s", output)
	}
}

func TestPlanKeptCommitsPreservesOrderAroundOneAggregate(t *testing.T) {
	t.Parallel()
	commits := []SourceCommit{
		{SHA: "1111111111111111111111111111111111111111", Subject: "one"},
		{SHA: "2222222222222222222222222222222222222222", Subject: "two"},
		{SHA: "3333333333333333333333333333333333333333", Subject: "three"},
		{SHA: "4444444444444444444444444444444444444444", Subject: "four"},
		{SHA: "5555555555555555555555555555555555555555", Subject: "five"},
	}
	plan, refusal := planKeptCommits(commits, []string{"2222222", "4444444"})
	if refusal != nil {
		t.Fatalf("refusal = %#v", refusal)
	}
	// Five commits, two kept: three commits land. The kept ones keep their
	// order, and the aggregate lands AFTER the kept commits that precede its
	// last member ("five" comes after "four"), never hoisted to the front —
	// everything it absorbs has to be in place before a later kept commit can
	// replay.
	if len(plan.steps) != 3 {
		t.Fatalf("steps = %#v", plan.steps)
	}
	if plan.steps[0].aggregate || plan.steps[0].sources[0].Subject != "two" {
		t.Fatalf("step 0 = %#v, want the first kept commit", plan.steps[0])
	}
	if plan.steps[1].aggregate || plan.steps[1].sources[0].Subject != "four" {
		t.Fatalf("step 1 = %#v, want the second kept commit", plan.steps[1])
	}
	if !plan.steps[2].aggregate || len(plan.steps[2].sources) != 3 {
		t.Fatalf("step 2 = %#v, want the aggregate absorbing one, three and five", plan.steps[2])
	}
	for index, subject := range []string{"one", "three", "five"} {
		if plan.steps[2].sources[index].Subject != subject {
			t.Fatalf("the aggregate must keep its members in branch order: %#v", plan.steps[2].sources)
		}
	}
}

// When every unkept commit precedes the kept ones, the aggregate lands first —
// which is the same rule, not a special case.
func TestPlanKeptCommitsPutsTheAggregateFirstWhenItsMembersComeFirst(t *testing.T) {
	t.Parallel()
	commits := []SourceCommit{
		{SHA: "1111111111111111111111111111111111111111", Subject: "one"},
		{SHA: "2222222222222222222222222222222222222222", Subject: "two"},
		{SHA: "3333333333333333333333333333333333333333", Subject: "three"},
	}
	plan, refusal := planKeptCommits(commits, []string{"3333333"})
	if refusal != nil {
		t.Fatalf("refusal = %#v", refusal)
	}
	if len(plan.steps) != 2 || !plan.steps[0].aggregate || plan.steps[1].sources[0].Subject != "three" {
		t.Fatalf("steps = %#v", plan.steps)
	}
}

func TestSavingsCountEveryAbsorbedCallAndLabelTheEstimate(t *testing.T) {
	t.Parallel()
	result := PullRequestLandResult{
		ManualEquivalent: []string{"a", "b", "c", "d", "e", "f", "g", "h"},
		AbsorbedPolls:    3,
		ChangedFiles:     []string{"go.mod", "go.sum"},
	}
	saved := withSavings(result)
	if saved.SavedToolCalls != 9 {
		t.Fatalf("saved tool calls = %d, want the manual sequence plus the extra polls, minus the one call made", saved.SavedToolCalls)
	}
	if saved.SavedTokensEstimate <= 0 {
		t.Fatalf("saved tokens = %d", saved.SavedTokensEstimate)
	}
	if !strings.Contains(saved.FooterLine(), "estimate") {
		t.Fatalf("footer = %q, want the figure labelled an estimate", saved.FooterLine())
	}
}

// M1: the aggregate has to name the pull request, so a reader of `git log` can
// find it. It used to interpolate the base branch, which named nothing.
func TestAggregatedBodyNamesTheRepositoryAndNumber(t *testing.T) {
	t.Parallel()
	view := githubchecks.PullRequestView{Number: 41, Title: "feat: the change", Body: "Summary."}
	view.Base.Ref = "main"
	view.Base.Repo = &struct {
		FullName string `json:"full_name"`
	}{FullName: "acme/app"}
	body := aggregatedCommitMessage(view, []SourceCommit{{SHA: strings.Repeat("a", 40), Subject: "one"}}, "review.md", "")
	if !strings.Contains(body, "Pull request: acme/app#41") {
		t.Fatalf("body must name the pull request, not the base branch:\n%s", body)
	}
	if strings.Contains(body, "main#41") {
		t.Fatalf("the base branch is not a pull-request identity:\n%s", body)
	}
}

// M6 and M7: every invocation leaves exactly one event, including a refusal —
// and a refusal saved the caller nothing, so it records zero.
func TestEveryLandingLeavesOneEventAndARefusalSavesNothing(t *testing.T) {
	fixture := newLandFixture(t, "bump/events", "go.mod", "main.go")
	recorder := &recordingEvents{}
	options := landOptions(fixture)
	options.Events = recorder
	options.Stream = "night-shift"

	refused, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if refused.Outcome != LandRefused {
		t.Fatalf("outcome = %s", refused.Outcome)
	}
	if refused.SavedToolCalls != 0 || refused.SavedTokensEstimate != 0 {
		t.Fatalf("a refusal saved the caller nothing: %d calls, %d tokens",
			refused.SavedToolCalls, refused.SavedTokensEstimate)
	}
	if len(recorder.events) != 1 {
		t.Fatalf("events = %#v, want exactly one", recorder.events)
	}
	event := recorder.events[0]
	if event.Verb != "pr land" || event.Outcome != "refused" || event.RefusalCode != LandRefusalUnapprovedPatch {
		t.Fatalf("event = %#v", event)
	}
	if event.Stream != "night-shift" || event.Repository != "acme/app" {
		t.Fatalf("event identity = %#v", event)
	}
	if event.Evidence["pull_request"] != "acme/app#7" || event.Evidence["saved_tool_calls"] != "0" {
		t.Fatalf("event evidence = %#v", event.Evidence)
	}

	// The same is true of a success, and of --keep.
	approved := options
	// #1105: the review names the head it reviewed.
	approved.ApprovedBy = filepath.Join(t.TempDir(), "review.md")
	if err := os.WriteFile(approved.ApprovedBy, []byte("Reviewed-Head: "+fixture.headSHA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	landed, err := LandPullRequest(context.Background(), approved)
	if err != nil {
		t.Fatal(err)
	}
	if landed.Outcome != LandSuccess {
		t.Fatalf("outcome = %s: %s", landed.Outcome, landed.Reason)
	}
	if len(recorder.events) != 2 {
		t.Fatalf("events = %d, want one per invocation", len(recorder.events))
	}
	success := recorder.events[1]
	if success.Outcome != "success" || success.Evidence["approved_by"] != approved.ApprovedBy || success.Evidence["kept"] != "true" {
		t.Fatalf("success event = %#v", success)
	}
	if success.Evidence["merge_commit"] == "" {
		t.Fatal("a landing event must record the commit it produced")
	}
}

// A saturated host that kills one `gh api` read by signal must not make
// `wb pr land` fail outright: the read recovers in-process on the next
// attempt, exactly the incident this AC (transient-github-read-recovers-in-
// process) exists to close.
func TestLandRecoversFromASignalKilledPullRequestReadThenSucceeds(t *testing.T) {
	fixture := newLandFixture(t, "bump/signal-killed", "go.mod")
	fixture.failNextPullRequestReadWithSignalKilled(t)
	options := landOptions(fixture)
	options.ApprovedBy = "review.md"

	landed, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatalf("a transient signal-killed read must recover in-process: %v", err)
	}
	if landed.Outcome != LandSuccess {
		t.Fatalf("outcome = %s: %s", landed.Outcome, landed.Reason)
	}
	if landed.Evidence["github_read_retries"] == "" {
		t.Fatalf("evidence = %#v, want the recovered retry recorded", landed.Evidence)
	}
}

type recordingEvents struct{ events []streams.Event }

func (recorder *recordingEvents) Append(event streams.Event) error {
	recorder.events = append(recorder.events, event)
	return nil
}

// Cleanup is the default, and a landing with no WB worktree says so rather than
// leaving the reader to assume one was retired.
func TestLandWithoutKeepSaysWhenNoWorktreeMatched(t *testing.T) {
	fixture := newLandFixture(t, "bump/no-worktree", "go.mod")
	options := landOptions(fixture)
	options.Keep = false

	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s: %s", result.Outcome, result.Reason)
	}
	if result.Kept {
		t.Fatal("cleanup is the default")
	}
	if !strings.Contains(result.Evidence["cleanup"], "nothing to retire") {
		t.Fatalf("evidence = %#v, want it to say no worktree matched", result.Evidence)
	}
}

// Cleanup is the default, and the default has to be exercised end to end: a
// real WB worktree on the branch being landed, retired by the landing, with its
// Work Log sealed. The measured failure was an opt-in cleanup nobody passed, so
// a test that never lets the cleanup run proves nothing about it.
func TestLandRetiresTheWorktreeThatProducedTheBranch(t *testing.T) {
	fixture := newLandFixture(t, "bump/retire-me", "go.mod")
	created, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{
		ProjectsRoot: fixture.projects, Operation: "bump-retire",
		Branch: "bump/retire-me", BranchChosen: true, Resume: true,
		WorkLog: worktrees.WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 {
		t.Fatalf("created = %#v", created)
	}

	options := landOptions(fixture)
	options.Keep = false
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if len(result.CleanedTasks) != 1 || result.CleanedTasks[0] != "bump-retire" {
		t.Fatalf("cleaned tasks = %#v, want the worktree that produced the branch", result.CleanedTasks)
	}
	if _, statErr := os.Stat(created[0].WorktreeDir); !os.IsNotExist(statErr) {
		t.Fatalf("the worktree survived a landing whose cleanup is the default: %v", statErr)
	}
	if len(result.CleanupReports) == 0 {
		t.Fatal("retiring a worktree must leave its durable receipt")
	}
}

// The pull request base proved during landing is the cleanup target even when
// the immutable creation record names the integration branch the worktree was
// originally stacked on. The historical record remains untouched; the exact
// in-memory landing receipt authorizes this one cleanup transaction.
func TestLandRetiresWorktreeWhenManifestBaseDiffersFromPullRequestBase(t *testing.T) {
	fixture := newLandFixture(t, "bump/retargeted", "go.mod")
	runEngineGit(t, fixture.canonical, "branch", "feature/integration", fixture.baseSHA)
	runEngineGit(t, fixture.canonical, "push", "origin", "feature/integration")

	created, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{
		ProjectsRoot: fixture.projects, Operation: "bump-retargeted",
		Base: "feature/integration", Branch: "bump/retargeted", BranchChosen: true, Resume: true,
		WorkLog: worktrees.WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0].Base != "feature/integration" {
		t.Fatalf("created = %#v, want worktree recorded against feature/integration", created)
	}

	options := landOptions(fixture)
	options.Keep = false
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandSuccess {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if len(result.CleanedTasks) != 1 || result.CleanedTasks[0] != "bump-retargeted" {
		t.Fatalf("cleaned tasks = %#v, want the retargeted worktree", result.CleanedTasks)
	}
	if len(result.CleanupReports) != 1 {
		t.Fatalf("cleanup reports = %#v, want one append-only receipt", result.CleanupReports)
	}
	report, readErr := os.ReadFile(result.CleanupReports[0])
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(report), `"base": "main"`) || !strings.Contains(string(report), `"recorded_base": "feature/integration"`) {
		t.Fatalf("cleanup receipt did not preserve proven and recorded targets:\n%s", report)
	}
	if _, statErr := os.Stat(created[0].WorktreeDir); !os.IsNotExist(statErr) {
		t.Fatalf("the retargeted worktree survived landing cleanup: %v", statErr)
	}
}

// A landing whose worktree cannot be retired must say so rather than report a
// clean success. The landing itself is done and irreversible; the finding is
// what tells the operator there is still something on their disk.
func TestLandReportsAFindingWhenTheWorktreeCannotBeRetired(t *testing.T) {
	fixture := newLandFixture(t, "bump/blocked", "go.mod")
	created, err := worktrees.Create(context.Background(), []string{"acme/app"}, worktrees.CreateOptions{
		ProjectsRoot: fixture.projects, Operation: "bump-blocked",
		Branch: "bump/blocked", BranchChosen: true, Resume: true,
		WorkLog: worktrees.WorkLogOptions{Model: "unknown"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Dirty after the pre-flight would be a race; dirty before it is the
	// ordinary case, and the refusal is the point: it happens while refusing is
	// still free.
	if err := os.WriteFile(filepath.Join(created[0].WorktreeDir, "wip.txt"), []byte("in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	options := landOptions(fixture)
	options.Keep = false
	result, err := LandPullRequest(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != LandRefused || result.RefusalCode != "cleanup-blocked-dirty" {
		t.Fatalf("outcome = %s (%s): %s", result.Outcome, result.RefusalCode, result.Reason)
	}
	if !strings.Contains(result.SanctionedCommand, "bump-blocked") || !strings.Contains(result.SanctionedCommand, "--keep") {
		t.Fatalf("the refusal must name both ways forward: %q", result.SanctionedCommand)
	}
	if fixture.readState(t, "merged") != "false" {
		t.Fatal("the refusal must happen before the merge, while refusing is still free")
	}
	if fixtureHasMarker(fixture, "auto-merge") {
		t.Fatal("auto-merge was armed before the cleanup pre-flight refused; GitHub would merge it anyway")
	}
	if _, statErr := os.Stat(created[0].WorktreeDir); statErr != nil {
		t.Fatalf("a refused landing must leave the worktree alone: %v", statErr)
	}

	// --keep lands it and says the worktree was kept, because --keep opts out
	// of retiring the checkout rather than out of the landing.
	kept := options
	kept.Keep = true
	keptResult, err := LandPullRequest(context.Background(), kept)
	if err != nil {
		t.Fatal(err)
	}
	if keptResult.Outcome != LandSuccess || !keptResult.Kept {
		t.Fatalf("--keep result = %#v", keptResult)
	}
}

// TestVerifyUpdateBranchMergeProofPropagatesACommitExistsLocallyErrorAfterFetch
// covers worktree_merge_pr_land.go:464-465, the second of
// verifyUpdateBranchMergeProof's two commitExistsLocally error returns: once
// the best-effort `git fetch` for a not-yet-local head succeeds, the
// retried commitExistsLocally call gets exactly the same treatment as the
// first one (ports_seam_coverage_test.go's B5 test) -- a real command
// failure must come back as an error, never be folded into headLocal=false.
// Reaching it needs a real worktree with a real origin remote holding the
// branch, so the fetch itself (worktree_merge_pr_land.go still calls
// runCommand directly for it, not through the Git port) actually succeeds;
// newLandFixture already builds exactly that pair, so this test borrows it
// instead of standing up its own repo. The gitclitest.Fake standing in for
// the Git port then answers the two commitExistsLocally calls differently
// via FailCall, exactly as its doc comment describes for this case.
//
//nolint:paralleltest // calls a fixture helper (newLandFixture) that calls t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestVerifyUpdateBranchMergeProofPropagatesACommitExistsLocallyErrorAfterFetch(t *testing.T) {
	fixture := newLandFixture(t, "feature/proof-retry", "go.mod")

	const headSHA = "abc123headsha"
	wantErr := errors.New("boom: guarded runner refused to start")
	fake := &gitclitest.Fake{
		CommitObjectExistsByCase: map[string]gitclitest.BoolResult{
			fixture.canonical + "\x00" + headSHA: {Value: false},
		},
	}
	fake.FailCall(2, wantErr)

	proved, err := verifyUpdateBranchMergeProof(context.Background(), fake, defaultRunner, fixture.canonical,
		"feature/proof-retry", "main", "acme/app", "candidatesha", "targetparentsha", headSHA)
	if proved {
		t.Fatalf("proved = true, want false when the retried commitExistsLocally errors")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want it to be (or wrap) %v", err, wantErr)
	}
	if got := fake.CallCount(); got != 2 {
		t.Fatalf("CallCount() = %d, want 2: commitExistsLocally must be called once before the fetch and once after it", got)
	}
}

// TestFastForwardWorktreeToUpdatedHeadNotesAMismatchedUpdatedHeadUnitTier
// covers pr_land_local_sync.go's fastForwardWorktreeToUpdatedHead: once the
// real `git fetch` for branch succeeds, a fetched head that disagrees with
// the caller's updatedHead must be reported rather than silently
// fast-forwarded to the wrong commit. This, and the two tests below, regressed
// to uncovered in the unit tier the same way as this file's proof-retry test
// above: every one of this function's own unit tests moved to the e2e tier
// when it started resolving its Git port through orchestrateGit
// (pr_land_local_sync_test.go), even though the fetch/merge steps
// (worktree_merge.go's mergeRevision, and the runCommand calls in
// pr_land_local_sync.go itself) still need a real git repository, which
// newLandFixture already provides.
//
//nolint:paralleltest // calls a fixture helper (newLandFixture) that calls t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestFastForwardWorktreeToUpdatedHeadNotesAMismatchedUpdatedHeadUnitTier(t *testing.T) {
	fixture := newLandFixture(t, "feature/ff-mismatch", "go.mod")
	fake := &gitclitest.Fake{
		StatusPorcelainByDir:   map[string]gitclitest.Result{fixture.canonical: {Value: ""}},
		BranchShowCurrentByDir: map[string]gitclitest.Result{fixture.canonical: {Value: "feature/ff-mismatch"}},
	}
	note := fastForwardWorktreeToUpdatedHead(context.Background(), fake, defaultRunner, fixture.canonical, "feature/ff-mismatch", "not-the-real-head")
	if !strings.Contains(note, "does not match updated head") {
		t.Fatalf("note = %q, want it to name the fetched/updated head mismatch", note)
	}
}

// TestFastForwardWorktreeToUpdatedHeadNotesDivergedLocalCommitsUnitTier
// covers the same function's diverged-local-commits note: the fetched head
// matches updatedHead (so the mismatch branch above is bypassed), but the
// injected Fake's MergeBaseIsAncestorStrict reports the ancestor check
// failed, exactly as a real diverged local HEAD would.
//
//nolint:paralleltest // calls a fixture helper (newLandFixture) that calls t.Setenv, which Go's testing package forbids combined with t.Parallel
func TestFastForwardWorktreeToUpdatedHeadNotesDivergedLocalCommitsUnitTier(t *testing.T) {
	fixture := newLandFixture(t, "feature/ff-diverged", "go.mod")
	wantErr := errors.New("boom: merge-base --is-ancestor failed")
	fake := &gitclitest.Fake{
		StatusPorcelainByDir:   map[string]gitclitest.Result{fixture.canonical: {Value: ""}},
		BranchShowCurrentByDir: map[string]gitclitest.Result{fixture.canonical: {Value: "feature/ff-diverged"}},
		MergeBaseIsAncestorStrictErrByCase: map[string]error{
			fixture.canonical + "\x00HEAD\x00refs/remotes/origin/feature/ff-diverged": wantErr,
		},
	}
	note := fastForwardWorktreeToUpdatedHead(context.Background(), fake, defaultRunner, fixture.canonical, "feature/ff-diverged", fixture.headSHA)
	if !strings.Contains(note, "diverged local commits") {
		t.Fatalf("note = %q, want it to name diverged local commits", note)
	}
}
