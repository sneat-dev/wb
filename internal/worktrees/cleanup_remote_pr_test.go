package worktrees

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/testenv"
)

func cleanupPRFixture(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	head := filepath.Join(dir, "head.json")
	base := filepath.Join(dir, "base.json")
	fail := filepath.Join(dir, "fail")
	for _, path := range []string{head, base} {
		if err := os.WriteFile(path, []byte("[]"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
set -eu
case "$3" in
 */commits/*/pulls) printf '[]';;
 *head=*|*base=*)
   if [ -f "$WB_CLEAN_PR_FAIL" ]; then echo 'fixture PR evidence unavailable' >&2; exit 7; fi
   case "$3" in *head=*) /bin/cat "$WB_CLEAN_PR_HEAD";; *base=*) /bin/cat "$WB_CLEAN_PR_BASE";; esac;;
 *) echo "unexpected endpoint $3" >&2; exit 9;;
esac
`
	if err := testenv.WriteExecutableFile(filepath.Join(dir, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WB_CLEAN_PR_HEAD", head)
	t.Setenv("WB_CLEAN_PR_BASE", base)
	t.Setenv("WB_CLEAN_PR_FAIL", fail)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	return head, base, fail
}

//nolint:paralleltest // Native Git and executable fixture isolate process-wide environment.
func TestCleanupRemoteMutationRechecksHeadBaseAndUnavailablePRs(t *testing.T) {
	for _, phase := range []string{"before seal", "before terminal", "before lease"} {
		for _, kind := range []string{"head", "base", "unavailable"} {
			//nolint:paralleltest // Each native case sets HOME/PATH and fixture environment.
			t.Run(phase+"/"+kind, func(t *testing.T) {
				fixture, result, headSHA, _ := prepareMergedTask(t, "cleanup-pr-fence")
				head, base, fail := cleanupPRFixture(t)
				change := func(string) {
					path := head
					var body []byte
					switch kind {
					case "unavailable":
						path = fail
						body = []byte("fail")
					case "head":
						body = []byte(`[{"number":31,"html_url":"https://example.test/31","state":"open","head":{"ref":"` + result.Branch + `","sha":"` + headSHA + `","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}}}]`)
					case "base":
						path = base
						body = []byte(`[{"number":32,"html_url":"https://example.test/32","state":"open","head":{"ref":"child","repo":{"full_name":"acme/app"}},"base":{"ref":"` + result.Branch + `","repo":{"full_name":"acme/app"}}}]`)
					}
					if err := os.WriteFile(path, body, 0600); err != nil {
						t.Fatal(err)
					}
				}
				options := CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"cleanup-pr-fence"}, Apply: true, DeleteRemote: true}
				if phase == "before seal" {
					options.beforeCleanupWorktreeRemoval = change
				} else if phase == "before terminal" {
					options.beforeCleanupTerminalSeal = change
				} else {
					options.beforeCleanupNetworkBranchOperation = change
				}
				_, err := Cleanup(t.Context(), options)
				if err == nil || !strings.Contains(err.Error(), "pull-request") && !strings.Contains(err.Error(), "pull request") {
					t.Fatalf("PR evidence did not veto: %v", err)
				}
				if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got != headSHA {
					t.Fatalf("remote changed: %s", got)
				}
				if _, err := os.Stat(result.WorktreeDir); err != nil {
					t.Fatalf("checkout changed: %v", err)
				}
				projection, err := readWorkLogProjection(result.WorktreeDir)
				if err != nil {
					t.Fatal(err)
				}
				if sealed := hasExistingWorkLogTerminal(fixture.home, projection); sealed != (phase == "before lease") {
					t.Fatalf("terminal stage changed: sealed=%v phase=%s", sealed, phase)
				}
				if phase == "before lease" {
					// A genuine interrupted record must not bypass the same PR guard once
					// its original checkout is already absent and normal recovery resumes.
					entries, err := os.ReadDir(lifecycleBacklogDirectory(fixture.home))
					if err != nil {
						t.Fatal(err)
					}
					if len(entries) != 1 {
						t.Fatalf("recovery records: %v", entries)
					}
					raw, err := os.ReadFile(filepath.Join(lifecycleBacklogDirectory(fixture.home), entries[0].Name()))
					if err != nil {
						t.Fatal(err)
					}
					var record lifecycleBacklogRecord
					if err := json.Unmarshal(raw, &record); err != nil {
						t.Fatal(err)
					}
					gitTest(t, fixture.canonical, "worktree", "remove", result.WorktreeDir)
					if err := resumeLifecycleBacklog(t.Context(), fixture.home, &record, true); err == nil {
						t.Fatal("recovery bypassed PR veto")
					}
					if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got != headSHA {
						t.Fatalf("recovery changed remote: %s", got)
					}
				}
			})
		}
	}
}

//nolint:paralleltest // Real Git and fake gh isolate process-wide environment.
func TestRecoveryRemoteDeleteChecksActivityAfterPRRead(t *testing.T) {
	fixture, result, head, _ := prepareMergedTask(t, "recovery-after-pr")
	cleanupPRFixture(t)
	canonical, err := openCanonicalRepository(fixture.canonical)
	if err != nil {
		t.Fatal(err)
	}
	defer canonical.close()
	window := time.Hour
	record := lifecycleBacklogRecord{Disposition: "removed", Repository: "acme/app", CanonicalDir: fixture.canonical, WorktreeDir: result.WorktreeDir, Branch: result.Branch, HeadSHA: head, RemoteHeadSHA: head, GCFreshness: &window}
	if err := productionCleanupBacklogPorts().DeleteRemote(t.Context(), canonical, &record); err == nil || !strings.Contains(err.Error(), "activity") {
		t.Fatalf("post-PR activity not refused: %v", err)
	}
	if got := remoteBranchForTest(t, fixture.canonical, result.Branch); got != head {
		t.Fatalf("remote changed: %s", got)
	}
}

//nolint:paralleltest // Real Git and fake gh isolate process-wide environment.
func TestCleanupRefusesUnreadableMatchingGCRecoveryRecord(t *testing.T) {
	fixture, result, head, _ := prepareMergedTask(t, "gc-invalid-recovery")
	installPerCommitPullRequestFixture(t, nil)
	entry := ListResult{Task: "gc-invalid-recovery", Repository: "acme/app", CanonicalDir: fixture.canonical, WorktreeDir: result.WorktreeDir, Branch: result.Branch, HeadSHA: head}
	directory := lifecycleBacklogDirectory(fixture.home)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, lifecycleBacklogID(entry, "removed")+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	outcome, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, Tasks: []string{"gc-invalid-recovery"}, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(outcome.Results) != 1 || outcome.Results[0].Eligible || outcome.Results[0].Applied || !strings.Contains(outcome.Results[0].Reason, "GC recovery policy unavailable") {
		t.Fatalf("unreadable matching GC recovery accepted: %+v", outcome.Results)
	}
	if _, err := os.Stat(result.WorktreeDir); err != nil {
		t.Fatalf("checkout changed: %v", err)
	}
}

//nolint:paralleltest // Multiple native tasks share an isolated HOME and fake gh.
func TestCleanupQuarantinesInvalidGCPolicyWithoutBlockingHealthySibling(t *testing.T) {
	fixture := newGitFixture(t)
	bad, head, _ := prepareMergedTaskInFixture(t, fixture, "gc-bad-policy")
	healthy, _, _ := prepareMergedTaskInFixture(t, fixture, "gc-healthy-sibling")
	installPerCommitPullRequestFixture(t, nil)
	directory := lifecycleBacklogDirectory(fixture.home)
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	entry := ListResult{Task: "gc-bad-policy", Repository: "acme/app", CanonicalDir: fixture.canonical, WorktreeDir: bad.WorktreeDir, Branch: bad.Branch, HeadSHA: head}
	if err := os.WriteFile(filepath.Join(directory, lifecycleBacklogID(entry, "removed")+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	outcome, err := Cleanup(t.Context(), CleanupOptions{ProjectsRoot: fixture.projectsRoot, AllMerged: true, Apply: true, DeleteRemote: true})
	if err != nil {
		t.Fatal(err)
	}
	seenBad, seenHealthy := false, false
	for _, r := range outcome.Results {
		switch r.Task {
		case "gc-bad-policy":
			seenBad = true
			if r.Eligible || r.Applied || !strings.Contains(r.Reason, "GC recovery policy unavailable") {
				t.Fatalf("bad policy not held: %+v", r)
			}
		case "gc-healthy-sibling":
			seenHealthy = true
			if !r.Applied {
				t.Fatalf("healthy sibling blocked: %+v", r)
			}
		}
	}
	if !seenBad || !seenHealthy {
		t.Fatalf("missing siblings: %+v", outcome.Results)
	}
	if _, err := os.Stat(bad.WorktreeDir); err != nil {
		t.Fatalf("unsafe checkout changed: %v", err)
	}
	if _, err := os.Stat(healthy.WorktreeDir); !os.IsNotExist(err) {
		t.Fatalf("healthy checkout not retired: %v", err)
	}
}
