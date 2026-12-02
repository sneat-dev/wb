//go:build e2e && !windows

package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/testenv"
)

// Only hosted identity reads are simulated; Git registrations, claims, fetches,
// target containment, retirement and the unrelated original use native Git.
type boundOriginRunner struct {
	runner.Real
	origin         string
	fail           bool
	push           string
	configuredPush string
	configRaw      string
	failMatch      string
	driftAfter     int
	reads          int
}

func (r *boundOriginRunner) RunOpts(ctx context.Context, dir string, options runner.RunOptions, name string, args ...string) (runner.Result, error) {
	joined := strings.Join(args, " ")
	if r.failMatch != "" && strings.Contains(joined, r.failMatch) {
		return runner.Result{}, errors.New("selected Git read failed")
	}
	if name == "git" && (strings.Contains(joined, "config --null --get-regexp") || strings.Contains(joined, "remote get-url")) {
		if r.fail {
			return runner.Result{}, errors.New("origin read failed")
		}
		origin := r.origin
		if strings.Contains(joined, "config --null") {
			r.reads++
			if r.driftAfter > 0 && r.reads >= r.driftAfter {
				r.origin = "https://github.com/foreign/repo.git"
			}
			origin = "remote.origin.url\n" + r.origin + "\x00"
			if r.configRaw != "" {
				origin = r.configRaw
			}
			if r.configuredPush != "" {
				origin += "remote.origin.pushurl\n" + r.configuredPush + "\x00"
			}
		}
		if strings.Contains(joined, "--push") && r.push != "" {
			origin = r.push
		}
		return runner.Result{CombinedOutput: origin, Stdout: origin}, nil
	}
	return r.Real.RunOpts(ctx, dir, options, name, args...)
}

func boundPRMetadata(t *testing.T, dir, branch, head, landing string) map[string]any {
	t.Helper()
	repo := map[string]any{"id": 71, "full_name": "newco/moved"}
	body := map[string]any{"number": 3, "merged": true, "merge_commit_sha": landing, "merged_at": "2026-07-01T12:00:00Z",
		"head": map[string]any{"ref": branch, "sha": head, "repo": repo},
		"base": map[string]any{"ref": "main", "repo": repo}}
	writeBoundJSON(t, filepath.Join(dir, "pull"), body)
	return body
}
func writeBoundJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func boundGitHubFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
set -eu
endpoint=''
for arg in "$@"; do case "$arg" in repos/*) endpoint="$arg";; esac; done
case "$endpoint" in
 repos/newco/moved) cat "$WB_BOUND_FIXTURE/repo";;
 repos/newco/moved/pulls/3) cat "$WB_BOUND_FIXTURE/pull";;
 repos/newco/moved/pulls\?*) cat "$WB_BOUND_FIXTURE/open";;
 repos/newco/moved/commits/*/pulls) printf '['; cat "$WB_BOUND_FIXTURE/pull"; printf ']';;
 *) echo "unexpected endpoint $endpoint" >&2; exit 9;;
esac
`
	if err := testenv.WriteExecutableFile(filepath.Join(dir, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WB_BOUND_FIXTURE", dir)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeBoundJSON(t, filepath.Join(dir, "repo"), map[string]any{"id": 71, "full_name": "newco/moved"})
	writeBoundJSON(t, filepath.Join(dir, "open"), []any{})
	return dir
}

//nolint:paralleltest // Native Git and scripted GitHub own isolated process environment.
func TestE2EBoundMergedPRCleanupPreservesLocalCustodyAndUnmergedOriginal(t *testing.T) {
	fixture, source, head, _ := prepareMergedTask(t, "replacement")
	original, err := Create(t.Context(), []string{"acme/app"}, CreateOptions{ProjectsRoot: fixture.projectsRoot, Operation: "original", WorkLog: WorkLogOptions{Model: "unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	writeBoundFile(t, filepath.Join(original[0].WorktreeDir, "unmerged.txt"), "original")
	gitTest(t, original[0].WorktreeDir, "add", "unmerged.txt")
	gitTest(t, original[0].WorktreeDir, "commit", "-m", "unmerged original")
	originalHead := gitTestOutput(t, original[0].WorktreeDir, "rev-parse", "HEAD")
	other := filepath.Join(fixture.projectsRoot, "github.com", "newco", "moved")
	if err := os.MkdirAll(filepath.Dir(other), 0755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, fixture.projectsRoot, "clone", fixture.remote, other)
	otherHead := gitTestOutput(t, other, "rev-parse", "HEAD")
	gitTest(t, fixture.canonical, "push", "origin", ":refs/heads/"+source.Branch)
	dir := boundGitHubFixture(t)
	boundPRMetadata(t, dir, source.Branch, head, head)
	r := &boundOriginRunner{origin: "git@github.com:newco/moved.git"}
	ctx := withGitRunner(t.Context(), r)
	proof, err := BoundPullRequestCleanupProof(ctx, fixture.projectsRoot, source.WorktreeDir, "newco/moved", 3, source.Branch, head, "main", head)
	if err != nil {
		t.Fatal(err)
	}
	if proof.Repository != "acme/app" || proof.CanonicalDir != fixture.canonical || proof.RemoteRepositoryID != 71 {
		t.Fatalf("custody changed: %+v", proof)
	}
	manifest, err := ReadManifest(source.WorktreeDir)
	if err != nil || manifest.Repository != "acme/app" {
		t.Fatalf("manifest changed: %+v %v", manifest, err)
	}
	// A matching destination and source commit do not authorize retiring a
	// different local task. Reject the conflicting proof before any seal.
	projection, err := readWorkLogProjection(source.WorktreeDir)
	if err != nil {
		t.Fatal(err)
	}
	wrongTask := proof
	wrongTask.SourceTask = "another-task"
	listed, listErr := ListWithDiagnostics(ctx, ListOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{source.Branch}, Filter: "acme/app", Base: "main", GitHub: true, MergeReceiptProofs: []MergeReceiptCleanupProof{wrongTask}})
	if listErr != nil {
		t.Fatal(listErr)
	}
	foundIdentityRefusal := false
	for _, diagnostic := range listed.Diagnostics {
		foundIdentityRefusal = foundIdentityRefusal || strings.Contains(diagnostic.Message, "bound pull-request cleanup source identity changed")
	}
	if len(listed.Results) != 0 || !foundIdentityRefusal {
		t.Fatalf("conflicting local task was not diagnosed: %+v", listed)
	}
	refused, refusalErr := Cleanup(ctx, CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{source.Branch}, ExactRepository: "acme/app", Base: "main", Apply: true, MergeReceiptProofs: []MergeReceiptCleanupProof{wrongTask}})
	// The exact-repository controller rejects the now-excluded producer;
	// the diagnostic above proves which native inspection veto excluded it.
	if refusalErr == nil || !strings.Contains(refusalErr.Error(), `has no repository "acme/app"`) || len(refused.Results) != 0 {
		t.Fatalf("conflicting local task cleanup accepted: %+v %v", refused, refusalErr)
	}
	if hasExistingWorkLogTerminal(fixture.home, projection) {
		t.Fatal("conflicting proof sealed the source claim")
	}
	if got := gitTestOutput(t, source.WorktreeDir, "rev-parse", "HEAD"); got != head {
		t.Fatal("conflicting proof changed the source", got)
	}
	if err := ValidateBoundCleanupPush(ctx, proof, r.origin); err != nil {
		t.Fatal(err)
	}
	if err := ValidateBoundCleanupPush(ctx, proof, "https://github.com/foreign/repo.git"); err == nil {
		t.Fatal("accepted foreign captured push URL")
	}
	// A drift after sealing must retain the source and fail closed. Explicit
	// merged-PR retry rebuilds authority; it never installs a permanent alias.
	interrupted, interruptErr := Cleanup(ctx, CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{source.Branch}, ExactRepository: "acme/app", Base: "main", Apply: true, MergeReceiptProofs: []MergeReceiptCleanupProof{proof}, afterCleanupGitAuthorization: func(stage string) {
		if stage == "remove worktree" {
			r.origin = "https://github.com/foreign/repo.git"
		}
	}})
	if interruptErr == nil || len(interrupted.Results) == 0 {
		t.Fatalf("late drift accepted: %+v %v", interrupted, interruptErr)
	}
	if _, err := os.Stat(source.WorktreeDir); err != nil {
		t.Fatal("interrupted source lost", err)
	}
	r.origin = "git@github.com:newco/moved.git"
	proof, err = BoundPullRequestCleanupProof(ctx, fixture.projectsRoot, source.WorktreeDir, "newco/moved", 3, source.Branch, head, "main", head)
	if err != nil {
		t.Fatal("explicit sealed retry", err)
	}
	outcome, err := Cleanup(ctx, CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{source.Branch}, ExactRepository: "acme/app", Base: "main", Apply: true, MergeReceiptProofs: []MergeReceiptCleanupProof{proof}})
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.Results) != 1 || !outcome.Results[0].Applied {
		t.Fatalf("not retired: %+v", outcome)
	}
	if _, err := os.Stat(source.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("source retained: %v", err)
	}
	if got := gitTestOutput(t, other, "rev-parse", "HEAD"); got != otherHead {
		t.Fatal("other clone changed", got)
	}
	if got := gitTestOutput(t, original[0].WorktreeDir, "rev-parse", "HEAD"); got != originalHead {
		t.Fatalf("original changed: %s", got)
	}
}

//nolint:paralleltest // Native Git and scripted GitHub own isolated process environment.
func TestE2EBoundMergedPRCleanupRefusesForeignDirtyAmbiguousAndDriftingProof(t *testing.T) {
	fixture, source, head, _ := prepareMergedTask(t, "bound-refusals")
	dir := boundGitHubFixture(t)
	body := boundPRMetadata(t, dir, source.Branch, head, head)
	r := &boundOriginRunner{origin: "https://github.com/newco/moved.git"}
	ctx := withGitRunner(t.Context(), r)
	makeProof := func() (MergeReceiptCleanupProof, error) {
		return BoundPullRequestCleanupProof(ctx, fixture.projectsRoot, source.WorktreeDir, "newco/moved", 3, source.Branch, head, "main", head)
	}
	proof, err := makeProof()
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(source.WorktreeDir, journalRootDirectory, journalLocalDirectory, manifestName)
	manifestBytes, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	writeBoundFile(t, manifestPath, "[: malformed")
	if _, err := makeProof(); err == nil {
		t.Fatal("accepted unreadable local creation identity")
	}
	if err := os.WriteFile(manifestPath, manifestBytes, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := BoundPullRequestCleanupProof(ctx, "", source.WorktreeDir, "newco/moved", 3, source.Branch, head, "main", head); err == nil {
		t.Fatal("accepted absent projects root")
	}
	if _, err := BoundPullRequestCleanupProof(ctx, fixture.projectsRoot, t.TempDir(), "newco/moved", 3, source.Branch, head, "main", head); err == nil {
		t.Fatal("accepted unregistered path")
	}
	if _, err := BoundPullRequestCleanupProof(ctx, fixture.projectsRoot, fixture.canonical, "newco/moved", 3, source.Branch, head, "main", head); err == nil {
		t.Fatal("accepted canonical as source")
	}
	r.configuredPush = "https://github.com/foreign/repo.git"
	if _, err := makeProof(); err == nil {
		t.Fatal("accepted a foreign configured push URL hidden by transport expansion")
	}
	r.configuredPush = ""
	r.configuredPush = r.origin
	if _, err := makeProof(); err != nil {
		t.Fatal("equivalent configured push destination", err)
	}
	r.configuredPush = ""
	for _, raw := range []string{"broken", "remote.other.url\n" + r.origin + "\x00", "remote.origin.url\n" + r.origin + "\x00remote.origin.url\n" + r.origin + "\x00"} {
		r.configRaw = raw
		if _, err := makeProof(); err == nil {
			t.Fatal("accepted malformed/ambiguous configured origins")
		}
	}
	r.configRaw = ""
	for _, operation := range []string{"remote get-url", "worktree list --porcelain -z"} {
		r.failMatch = operation
		if _, err := makeProof(); err == nil {
			t.Fatal("ignored required Git evidence failure", operation)
		}
	}
	r.failMatch = ""
	r.reads = 0
	r.driftAfter = 3
	if _, err := makeProof(); err == nil {
		t.Fatal("ignored origin drift while source inventory was read")
	}
	r.driftAfter = 0
	r.origin = "https://github.com/newco/moved.git"
	if err := verifyBoundCleanupRemote(ctx, MergeReceiptCleanupProof{}); err == nil {
		t.Fatal("accepted incomplete binding")
	}
	invalid := proof
	invalid.RemoteRepository = "invalid"
	if err := boundCleanupOrigins(ctx, invalid); err == nil {
		t.Fatal("accepted invalid repository coordinate")
	}
	for _, raw := range []string{"{", `{"id":0,"full_name":"newco/moved"}`, `{"id":71,"full_name":"foreign/repo"}`} {
		writeBoundFile(t, filepath.Join(dir, "repo"), raw)
		if _, err := makeProof(); err == nil {
			t.Fatal("accepted malformed/foreign repository metadata")
		}
		if err := verifyBoundCleanupRemote(ctx, proof); err == nil {
			t.Fatal("ignored failed repository recheck")
		}
	}
	writeBoundJSON(t, filepath.Join(dir, "repo"), map[string]any{"id": 71, "full_name": "newco/moved"})
	if err := os.Rename(filepath.Join(dir, "repo"), filepath.Join(dir, "repo-hidden")); err != nil {
		t.Fatal(err)
	}
	if _, err := makeProof(); err == nil {
		t.Fatal("ignored unavailable repository proof")
	}
	if err := os.Rename(filepath.Join(dir, "repo-hidden"), filepath.Join(dir, "repo")); err != nil {
		t.Fatal(err)
	}
	writeBoundFile(t, filepath.Join(dir, "pull"), "{")
	if _, err := makeProof(); err == nil {
		t.Fatal("ignored unreadable merged PR proof")
	}
	if err := verifyBoundCleanupRemote(ctx, proof); err == nil {
		t.Fatal("ignored unreadable merged PR recheck")
	}
	boundPRMetadata(t, dir, source.Branch, head, head)
	writeBoundFile(t, filepath.Join(dir, "open"), "{")
	if _, err := makeProof(); err == nil {
		t.Fatal("ignored unavailable open PR proof")
	}
	writeBoundJSON(t, filepath.Join(dir, "open"), []any{})
	for _, origin := range []string{"https://github.com/foreign/repo.git", fixture.remote, "https://gitlab.com/newco/moved.git", "https://github.com/newco/moved.git\nhttps://github.com/foreign/repo.git"} {
		r.origin = origin
		if _, err := makeProof(); err == nil {
			t.Fatalf("accepted foreign/ambiguous origin %q", origin)
		}
	}
	r.origin = "https://github.com/newco/moved.git"
	r.push = "git@github.com:foreign/repo.git"
	if _, err := makeProof(); err == nil {
		t.Fatal("accepted foreign push origin")
	}
	r.push = ""
	r.fail = true
	if _, err := makeProof(); err == nil {
		t.Fatal("ignored origin read failure")
	}
	r.fail = false
	writeBoundFile(t, filepath.Join(source.WorktreeDir, "dirty.txt"), "keep")
	if _, err := makeProof(); err == nil {
		t.Fatal("accepted dirty producer")
	}
	if err := os.Remove(filepath.Join(source.WorktreeDir, "dirty.txt")); err != nil {
		t.Fatal(err)
	}
	duplicate := filepath.Join(t.TempDir(), "detached")
	gitTest(t, fixture.canonical, "worktree", "add", "--detach", duplicate, head)
	if _, err := makeProof(); err == nil {
		t.Fatal("accepted ambiguous exact-head producer")
	}
	gitTest(t, fixture.canonical, "worktree", "remove", duplicate)
	for _, field := range []string{"number", "merged", "merge_commit_sha"} {
		old := body[field]
		body[field] = nil
		writeBoundJSON(t, filepath.Join(dir, "pull"), body)
		if err := verifyBoundCleanupRemote(ctx, proof); err == nil {
			t.Fatalf("accepted changed PR %s", field)
		}
		body[field] = old
	}
	boundPRMetadata(t, dir, source.Branch, head, head)
	writeBoundJSON(t, filepath.Join(dir, "repo"), map[string]any{"id": 72, "full_name": "newco/moved"})
	if err := verifyBoundCleanupRemote(ctx, proof); err == nil {
		t.Fatal("accepted repository ID drift")
	}
	writeBoundJSON(t, filepath.Join(dir, "repo"), map[string]any{"id": 71, "full_name": "newco/moved"})
	writeBoundJSON(t, filepath.Join(dir, "open"), []any{map[string]any{"number": 4, "state": "open", "head": map[string]any{"ref": "child", "repo": map[string]any{"full_name": "newco/moved"}}, "base": map[string]any{"ref": source.Branch, "repo": map[string]any{"full_name": "newco/moved"}}}})
	if err := verifyBoundCleanupRemote(ctx, proof); err == nil {
		t.Fatal("accepted open base PR")
	}
	if _, err := os.Stat(source.WorktreeDir); err != nil {
		t.Fatalf("refusal changed source: %v", err)
	}
}

func writeBoundFile(t *testing.T, path, value string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}
