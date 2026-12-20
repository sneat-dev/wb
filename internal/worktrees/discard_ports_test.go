package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/wbhome"
)

func writeDiscardFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

const (
	fakeDiscardHead   = "1111111111111111111111111111111111111111"
	fakeDiscardRemote = "2222222222222222222222222222222222222222"
	fakeDiscardBase   = "3333333333333333333333333333333333333333"
	fakeDiscardURL    = "https://github.com/acme/app.git"
)

// fakeDiscardGit answers each read a discard makes of one healthy lane.
type fakeDiscardGit struct {
	root      string
	worktree  string
	overrides map[string]string
	failures  map[string]bool
}

func (fake *fakeDiscardGit) run(_ context.Context, _ string, _ []string, args ...string) (string, error) {
	joined := strings.Join(args, " ")
	for match := range fake.failures {
		if strings.Contains(joined, match) {
			return "", errors.New("injected " + match)
		}
	}
	// The longest matching override wins, so overlapping keys never depend
	// on map order.
	best, found := "", false
	for match := range fake.overrides {
		if strings.Contains(joined, match) && len(match) >= len(best) {
			best, found = match, true
		}
	}
	if found {
		return fake.overrides[best], nil
	}
	switch {
	case args[0] == "hash-object":
		var hashes []string
		for range args[3:] {
			hashes = append(hashes, fakeDiscardHead)
		}
		return strings.Join(hashes, "\n") + "\n", nil
	case strings.HasPrefix(joined, "diff --cached"):
		return "", nil
	case args[0] == "for-each-ref":
		return "refs/heads/lane\x00" + fakeDiscardHead + "\x00\n", nil
	case strings.HasPrefix(joined, "worktree list"):
		return "worktree " + fake.root + "/acme/app\nHEAD " + fakeDiscardBase + "\nbranch refs/heads/main\n\nworktree " + fake.worktree + "\nHEAD " + fakeDiscardHead + "\nbranch refs/heads/lane\n", nil
	case strings.HasPrefix(joined, "config --null"):
		return "remote.origin.url\n" + fakeDiscardURL + "\x00", nil
	case strings.HasPrefix(joined, "remote get-url"):
		return fakeDiscardURL + "\n", nil
	case strings.Contains(joined, "--symref"):
		return "ref: refs/heads/main\tHEAD\n" + fakeDiscardBase + "\tHEAD\n", nil
	case strings.Contains(joined, "status"):
		return " M README.md\x00!! local.env\x00", nil
	case strings.Contains(joined, "refs/heads/lane"):
		return fakeDiscardRemote + "\trefs/heads/lane\n", nil
	case strings.Contains(joined, "refs/heads/main"):
		return fakeDiscardBase + "\trefs/heads/main\n", nil
	case strings.Contains(joined, "--git-common-dir"):
		return fake.root + "/acme/app/.git\n", nil
	case strings.HasPrefix(joined, "rev-list"):
		return "2\n", nil
	case strings.HasPrefix(joined, "merge-tree"):
		return "aaaa\n", nil
	case strings.HasPrefix(joined, "rev-parse"):
		return "bbbb\n", nil
	case strings.Contains(joined, "refs/tags/retired"):
		return "", nil
	}
	return "", nil
}

type fakeDiscardRun struct {
	ports    discardPorts
	git      *fakeDiscardGit
	effects  *[]string
	writes   map[string][]byte
	root     string
	worktree string
}

func newFakeDiscard(t *testing.T) *fakeDiscardRun {
	t.Helper()
	root := t.TempDir()
	worktrees := filepath.Join(root, ".wb", "worktrees")
	worktree := filepath.Join(worktrees, "lane", "acme", "app")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	fake := &fakeDiscardGit{root: root, worktree: worktree, overrides: map[string]string{}, failures: map[string]bool{}}
	effects := &[]string{}
	run := &fakeDiscardRun{git: fake, effects: effects, writes: map[string][]byte{}, root: root, worktree: worktree}
	record := func(effect string) error {
		*effects = append(*effects, effect)
		return nil
	}
	run.ports = discardPorts{
		resolve: func(string) (wbhome.Resolution, error) {
			return wbhome.Resolution{Root: root, Write: wbhome.Layout{Home: filepath.Join(root, ".wb"), WorktreesRoot: worktrees}}, nil
		},
		inventory: func(context.Context, string, string) (ListOutcome, error) {
			return ListOutcome{Results: []ListResult{{
				Task: "lane", Repository: "acme/app", CanonicalDir: filepath.Join(root, "acme", "app"), WorktreeDir: worktree,
				WorktreesRoot: worktrees, Branch: "lane", Base: "main", HeadSHA: fakeDiscardHead,
			}}}, nil
		},
		journal:   func(string, string) (*discardJournal, error) { return nil, nil },
		completed: func(string, string) bool { return false },
		scratch:   func() (string, error) { return t.TempDir(), nil },
		removeAll: func(string) {},
		git:       fake.run,
		openPRs:   func(context.Context, string, string, string) ([]int, error) { return nil, nil },
		workLog: func(string, ListResult) (discardClaim, error) {
			return discardClaim{EffortID: "e", RunID: "r", ClaimID: "c"}, nil
		},
		terminal: func(_, _ string, claim discardClaim, _ string) (discardClaim, error) { return claim, nil },
		lockHeld: func(string, wbhome.Layout, string) (bool, error) { return false, nil },
		acquire: func(string, string) (*discardLock, error) {
			return &discardLock{release: func() { _ = record("release") }}, nil
		},
		mutate: discardMutations{
			pushTag:      func(context.Context, DiscardEvidence) error { return record("tag") },
			deleteRemote: func(context.Context, DiscardEvidence) error { return record("remote") },
			removeCheck:  func(context.Context, *discardLock, DiscardEvidence) error { return record("checkout") },
			deleteBranch: func(context.Context, DiscardEvidence) error { return record("branch") },
			seal:         func(string, string, DiscardEvidence) error { return record("seal") },
		},
		readlink: os.Readlink,
		write: func(directory, name string, content []byte, _ bool) error {
			run.writes[filepath.Join(directory, name)] = content
			return nil
		},
	}
	return run
}

// removeCheckout leaves the lane as an interrupted apply does: its
// checkout directory gone.
func (run *fakeDiscardRun) removeCheckout(t *testing.T) {
	t.Helper()
	if err := os.Remove(run.worktree); err != nil {
		t.Fatal(err)
	}
}

func (run *fakeDiscardRun) plan(t *testing.T) string {
	t.Helper()
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
	if err != nil {
		t.Fatalf("dry run = %v", err)
	}
	return outcome.Plan
}

func TestDiscardAppliesInOrderAndSealsOnlyAfterEveryDeletion(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	options := DiscardOptions{Task: "lane", Apply: true, Plan: run.planWithTag(t), KeepTag: true,
		Now: func() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC) }}
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: run.plan(t), KeepTag: true}, run.ports); err == nil {
		t.Fatal("a plan made without --keep-tag applied with it")
	}
	*run.effects = nil
	outcome, err := discardWithPorts(context.Background(), options, run.ports)
	if err != nil || !outcome.Completed {
		t.Fatalf("apply = %+v, %v", outcome, err)
	}
	if got := strings.Join(*run.effects, ","); got != "tag,remote,checkout,branch,seal,release" {
		t.Fatalf("effects = %s", got)
	}
	evidence := outcome.Repositories[0]
	if evidence.DirtyCount != 1 || evidence.IgnoredCount != 1 || evidence.UnmergedCommits != 2 || evidence.Containment != "not contained" {
		t.Fatalf("evidence = %+v", evidence)
	}
}

func TestDiscardDigestBindsEveryListedField(t *testing.T) {
	t.Parallel()
	base := DiscardEvidence{Repository: "acme/app", Worktree: "/w", Branch: "lane", HeadSHA: "h", RemoteURL: "u", RemoteSHA: "r", WorkLogClaim: "c"}
	other := DiscardEvidence{Repository: "acme/lib", Worktree: "/v", HeadSHA: "x"}
	if discardDigest([]DiscardEvidence{base, other}) != discardDigest([]DiscardEvidence{other, base}) {
		t.Fatal("the digest depends on repository order")
	}
	for name, change := range map[string]func(*DiscardEvidence){
		"head": func(e *DiscardEvidence) { e.HeadSHA = "h2" }, "remote sha": func(e *DiscardEvidence) { e.RemoteSHA = "r2" },
		"url": func(e *DiscardEvidence) { e.RemoteURL = "u2" }, "dirty": func(e *DiscardEvidence) { e.DirtyCount = 1 },
		"ignored": func(e *DiscardEvidence) { e.IgnoredCount = 1 }, "claim": func(e *DiscardEvidence) { e.WorkLogClaim = "c2" },
		"gone": func(e *DiscardEvidence) { e.CheckoutGone = true }, "local": func(e *DiscardEvidence) { e.LocalBranchSHA = "l" },
		"branch": func(e *DiscardEvidence) { e.Branch = "" }, "worktree": func(e *DiscardEvidence) { e.Worktree = "/x" },
		"tag": func(e *DiscardEvidence) { e.TagRef = "refs/tags/retired/x" },
	} {
		changed := base
		change(&changed)
		if discardDigest([]DiscardEvidence{changed}) == discardDigest([]DiscardEvidence{base}) {
			t.Errorf("changing the %s left the digest unchanged", name)
		}
	}
	if discardDigest([]DiscardEvidence{base, other}) == discardDigest([]DiscardEvidence{base}) {
		t.Error("a repository joining left the digest unchanged")
	}
}

func TestDiscardRefusesBeforeReadingWhenTheRequestIsMalformed(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "../x"}, run.ports); err == nil || !strings.Contains(err.Error(), "invalid task") {
		t.Fatalf("invalid task = %v", err)
	}
	var planErr *DiscardPlanError
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true}, run.ports); !errors.As(err, &planErr) || !strings.Contains(err.Error(), "needs --plan") {
		t.Fatalf("apply without a plan = %v", err)
	}
	if len(*run.effects) != 0 {
		t.Fatalf("effects = %v", *run.effects)
	}
}

func TestDiscardReportsAnAlreadyFinishedTaskOnlyFromItsCompletionRecord(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.ports.inventory = func(context.Context, string, string) (ListOutcome, error) { return ListOutcome{}, nil }
	var notFound *discardTaskNotFoundError
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports); !errors.As(err, &notFound) {
		t.Fatalf("no record = %v", err)
	}
	run.ports.completed = func(string, string) bool { return true }
	if outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: "p"}, run.ports); err != nil || !outcome.AlreadyDiscarded {
		t.Fatalf("completed = %+v, %v", outcome, err)
	}
}

func TestDiscardRefusesAnInventoryDiagnosticForTheTask(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.ports.inventory = func(context.Context, string, string) (ListOutcome, error) {
		return ListOutcome{Diagnostics: []ListDiagnostic{{Task: "lane", Path: "/p", Message: "unreadable"}, {Task: "other", Path: "/q", Message: "x"}}}, nil
	}
	_, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || len(refused.Refusals) != 1 || refused.Refusals[0] != "/p: unreadable" {
		t.Fatalf("dry run = %v", err)
	}
}

func TestDiscardRefusesAPlanThatChangedUnderTheLock(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	plan := run.plan(t)
	acquire := run.ports.acquire
	run.ports.acquire = func(root, task string) (*discardLock, error) {
		run.git.overrides[fakeDiscardURL+" refs/heads/lane"] = "4444444444444444444444444444444444444444\trefs/heads/lane\n"
		return acquire(root, task)
	}
	_, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: plan}, run.ports)
	var planErr *DiscardPlanError
	if !errors.As(err, &planErr) || planErr.Got == plan {
		t.Fatalf("apply = %v", err)
	}
	if got := strings.Join(*run.effects, ","); got != "release" {
		t.Fatalf("effects = %s", got)
	}
}

func TestDiscardStopsWithNothingDeletedWhenTheAnnouncementFails(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	options := DiscardOptions{Task: "lane", Apply: true, Plan: run.plan(t), Announce: func(DiscardOutcome) error { return errors.New("stdout closed") }}
	if _, err := discardWithPorts(context.Background(), options, run.ports); err == nil || err.Error() != "stdout closed" {
		t.Fatalf("apply = %v", err)
	}
	if got := strings.Join(*run.effects, ","); got != "release" {
		t.Fatalf("effects = %s", got)
	}
}

func TestDiscardStopsAtEachFailedBoundary(t *testing.T) {
	t.Parallel()
	failing := errors.New("boom")
	for _, test := range []struct {
		name      string
		apply     bool
		breakPort func(*fakeDiscardRun)
		want      string
	}{
		{"resolve", false, func(r *fakeDiscardRun) {
			r.ports.resolve = func(string) (wbhome.Resolution, error) { return wbhome.Resolution{}, failing }
		}, "boom"},
		{"inventory", false, func(r *fakeDiscardRun) {
			r.ports.inventory = func(context.Context, string, string) (ListOutcome, error) { return ListOutcome{}, failing }
		}, "boom"},
		{"journal", false, func(r *fakeDiscardRun) {
			r.ports.journal = func(string, string) (*discardJournal, error) { return nil, failing }
		}, "boom"},
		{"scratch", false, func(r *fakeDiscardRun) { r.ports.scratch = func() (string, error) { return "", failing } }, "private object directory"},
		{"lock state", false, func(r *fakeDiscardRun) {
			r.ports.lockHeld = func(string, wbhome.Layout, string) (bool, error) { return false, failing }
		}, "inspect the task lock"},
		{"pull requests", false, func(r *fakeDiscardRun) {
			r.ports.openPRs = func(context.Context, string, string, string) ([]int, error) { return nil, failing }
		}, "inspect open pull requests"},
		{"merge base fetch", false, func(r *fakeDiscardRun) { r.git.failures["cat-file"] = true; r.git.failures["fetch"] = true }, "fetch origin/main"},
		{"acquire", true, func(r *fakeDiscardRun) {
			r.ports.acquire = func(string, string) (*discardLock, error) { return nil, failing }
		}, "lock task lane"},
		{"journal write", true, func(r *fakeDiscardRun) {
			r.ports.write = func(string, string, []byte, bool) error { return failing }
		}, "record discard progress"},
		{"audit write", true, func(r *fakeDiscardRun) {
			r.ports.write = func(_ string, name string, _ []byte, _ bool) error {
				if name == "journal.json" {
					return nil
				}
				return failing
			}
		}, "record founder discard"},
		{"tag", true, func(r *fakeDiscardRun) {
			r.ports.mutate.pushTag = func(context.Context, DiscardEvidence) error { return failing }
		}, "push refs/tags/retired"},
		{"pull request recheck", true, func(r *fakeDiscardRun) {
			calls := 0
			r.ports.openPRs = func(context.Context, string, string, string) ([]int, error) {
				calls++
				if calls > 2 {
					return nil, failing
				}
				return nil, nil
			}
		}, "recheck open pull requests"},
		{"remote", true, func(r *fakeDiscardRun) {
			r.ports.mutate.deleteRemote = func(context.Context, DiscardEvidence) error { return failing }
		}, "under its lease"},
		{"checkout", true, func(r *fakeDiscardRun) {
			r.ports.mutate.removeCheck = func(context.Context, *discardLock, DiscardEvidence) error { return failing }
		}, "remove the checkout"},
		{"branch", true, func(r *fakeDiscardRun) {
			r.ports.mutate.deleteBranch = func(context.Context, DiscardEvidence) error { return failing }
		}, "delete local branch"},
		{"seal", true, func(r *fakeDiscardRun) {
			r.ports.mutate.seal = func(string, string, DiscardEvidence) error { return failing }
		}, "seal the Work Log claim"},
		{"completion", true, func(r *fakeDiscardRun) { r.failWrite("completed-") }, "record the completed discard"},
		{"report", true, func(r *fakeDiscardRun) { r.failWrite("reports") }, "write discard report"},
		{"save after the remote", true, func(r *fakeDiscardRun) { r.failJournalAfter(1) }, "record discard progress"},
		{"save after the checkout", true, func(r *fakeDiscardRun) { r.failJournalAfter(2) }, "record discard progress"},
		{"save after the branch", true, func(r *fakeDiscardRun) { r.failJournalAfter(3) }, "record discard progress"},
		{"save after the seal", true, func(r *fakeDiscardRun) { r.failJournalAfter(4) }, "record discard progress"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			run := newFakeDiscard(t)
			options := DiscardOptions{Task: "lane", KeepTag: true}
			if test.apply {
				options.Apply, options.Plan = true, run.planWithTag(t)
			}
			test.breakPort(run)
			if _, err := discardWithPorts(context.Background(), options, run.ports); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("%s: %v, want %q", test.name, err, test.want)
			}
		})
	}
}

func (run *fakeDiscardRun) planWithTag(t *testing.T) string {
	t.Helper()
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", KeepTag: true}, run.ports)
	if err != nil {
		t.Fatal(err)
	}
	return outcome.Plan
}

func (run *fakeDiscardRun) failWrite(fragment string) {
	write := run.ports.write
	run.ports.write = func(directory, name string, content []byte, exclusive bool) error {
		if strings.Contains(filepath.Join(directory, name), fragment) {
			return errors.New("boom")
		}
		return write(directory, name, content, exclusive)
	}
}

// failJournalAfter lets the first journal write and the next saves pass,
// then fails the save after the given number of later progress steps.
func (run *fakeDiscardRun) failJournalAfter(saves int) {
	write := run.ports.write
	count := 0
	run.ports.write = func(directory, name string, content []byte, exclusive bool) error {
		if name == "journal.json" {
			count++
			if count == saves+1 {
				return errors.New("boom")
			}
		}
		return write(directory, name, content, exclusive)
	}
}

func TestDiscardInterruptionSeamAfterTheRemoteStopsTheApply(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	options := DiscardOptions{Task: "lane", Apply: true, Plan: run.plan(t), afterRemoteDelete: func(string) error { return errors.New("interrupted") },
		beforeRemoval: func(string) { t.Error("removal ran after the interruption") }}
	if _, err := discardWithPorts(context.Background(), options, run.ports); err == nil || err.Error() != "interrupted" {
		t.Fatalf("apply = %v", err)
	}
}

func TestDiscardRecheckRefusesAPullRequestOpenedAfterPreflight(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	plan := run.plan(t)
	calls := 0
	run.ports.openPRs = func(context.Context, string, string, string) ([]int, error) {
		calls++
		if calls > 1 {
			return []int{5}, nil
		}
		return nil, nil
	}
	_, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: plan}, run.ports)
	var refused *DiscardRefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "#5") {
		t.Fatalf("apply = %v", err)
	}
	if got := strings.Join(*run.effects, ","); got != "release" {
		t.Fatalf("effects = %s", got)
	}
}

func TestDiscardResumesAJournaledRepositoryWhoseCheckoutIsGone(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.removeCheckout(t)
	run.ports.inventory = func(context.Context, string, string) (ListOutcome, error) { return ListOutcome{}, nil }
	journal := &discardJournal{Members: []discardJournalMember{
		{Repository: "acme/app", Canonical: filepath.Join(run.root, "acme", "app"), WorktreesRoot: filepath.Dir(filepath.Dir(filepath.Dir(run.worktree))),
			Worktree: run.worktree, Branch: "lane", Base: "main", HeadSHA: fakeDiscardHead, Claim: discardClaim{ClaimID: "c"}},
		{Repository: "acme/done", Worktree: "/done", Sealed: true},
	}}
	run.ports.journal = func(string, string) (*discardJournal, error) { return journal, nil }
	run.git.overrides["worktree list"] = "worktree " + run.root + "/acme/app\nbranch refs/heads/main\n"
	run.git.overrides["for-each-ref"] = "refs/heads/lane\x00" + fakeDiscardHead + "\x00\n"
	run.git.overrides[fakeDiscardURL+" refs/heads/lane"] = ""
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
	if err != nil || len(outcome.Repositories) != 1 || !outcome.Repositories[0].CheckoutGone || outcome.Repositories[0].LocalBranchSHA != fakeDiscardHead {
		t.Fatalf("dry run = %+v, %v", outcome, err)
	}
	outcome, err = discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: outcome.Plan}, run.ports)
	if err != nil || !outcome.Completed {
		t.Fatalf("apply = %+v, %v", outcome, err)
	}
	if got := strings.Join(*run.effects, ","); got != "branch,seal,release" {
		t.Fatalf("effects = %s", got)
	}
	run.git.failures["for-each-ref"] = true
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports); err == nil || !strings.Contains(err.Error(), "read local branch") {
		t.Fatalf("failed branch read = %v", err)
	}
	delete(run.git.failures, "for-each-ref")
	run.ports.terminal = func(string, string, discardClaim, string) (discardClaim, error) {
		return discardClaim{}, errors.New("sealed landed")
	}
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports); err == nil || !strings.Contains(err.Error(), "cannot be sealed: sealed landed") {
		t.Fatalf("conflicting terminal = %v", err)
	}
}

func TestDiscardRefusesAWorkLogClaimThatCannotBeSealed(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.ports.workLog = func(string, ListResult) (discardClaim, error) { return discardClaim{}, errors.New("claim mismatch") }
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports); err == nil || !strings.Contains(err.Error(), "cannot be sealed: claim mismatch") {
		t.Fatalf("dry run = %v", err)
	}
}

func TestDiscardReportsALockNoteAndTagPlan(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.ports.lockHeld = func(string, wbhome.Layout, string) (bool, error) { return true, nil }
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", KeepTag: true, Now: func() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC) }}, run.ports)
	if err != nil || outcome.Repositories[0].LockNote == "" || outcome.Repositories[0].TagRef != "refs/tags/retired/20261220-lane-"+fakeDiscardHead[:12] {
		t.Fatalf("dry run = %+v, %v", outcome, err)
	}
}

func TestDiscardBaseEvidenceHandlesAMovedOrContainedBase(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.git.failures["cat-file"] = true
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
	if err != nil || outcome.Repositories[0].Containment != "unknown: origin/main moved while it was read" {
		t.Fatalf("moved base = %+v, %v", outcome, err)
	}
	run = newFakeDiscard(t)
	run.git.overrides["merge-tree"] = "bbbb\n"
	outcome, err = discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
	if err != nil || outcome.Repositories[0].Containment != "contained" {
		t.Fatalf("contained = %+v, %v", outcome, err)
	}
	run = newFakeDiscard(t)
	run.ports.scratch = func() (string, error) { return filepath.Join(run.root, "missing", "\x00"), nil }
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports); err == nil || !strings.Contains(err.Error(), "private object directory") {
		t.Fatalf("unusable scratch = %v", err)
	}
}

func TestDiscardIdentityRefusesEverythingButAWBCheckoutOfTheTask(t *testing.T) {
	t.Parallel()
	healthy := ListResult{CanonicalDir: "/p/acme/app", WorktreeDir: "/w/lane/acme/app", WorktreesRoot: "/w"}
	for name, test := range map[string]struct {
		change func(*ListResult)
		want   string
	}{
		"reservation":  {func(r *ListResult) { r.WorktreeDir = "" }, "reservation"},
		"adopted":      {func(r *ListResult) { r.External = true }, "adopted from outside WB"},
		"canonical":    {func(r *ListResult) { r.WorktreeDir = r.CanonicalDir }, "is the canonical clone"},
		"outside task": {func(r *ListResult) { r.WorktreeDir = "/w/other/acme/app" }, "not under the task directory"},
		"prefix task":  {func(r *ListResult) { r.WorktreeDir = "/w/lane-two/acme/app" }, "not under the task directory"},
	} {
		member := discardMember{ListResult: healthy}
		test.change(&member.ListResult)
		if got := discardIdentityRefusal(member, "lane"); !strings.Contains(got, test.want) {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
	if got := discardIdentityRefusal(discardMember{ListResult: healthy}, "lane"); got != "" {
		t.Errorf("healthy checkout refused: %s", got)
	}
}

func TestDiscardCheckoutRefusals(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	worktree := filepath.Join(root, "lane")
	residue := filepath.Join(root, "residue")
	if err := os.MkdirAll(residue, 0o700); err != nil {
		t.Fatal(err)
	}
	primary := discardCheckout{path: filepath.Join(root, "canonical"), branch: "main"}
	member := discardMember{ListResult: ListResult{WorktreeDir: worktree, Branch: "lane"}}
	for name, test := range map[string]struct {
		member    discardMember
		checkouts []discardCheckout
		want      string
	}{
		"primary":         {member, []discardCheckout{{path: worktree, branch: "lane"}}, "primary worktree"},
		"locked":          {member, []discardCheckout{primary, {path: worktree, branch: "lane", locked: true}}, "git worktree lock"},
		"shared branch":   {member, []discardCheckout{primary, {path: worktree, branch: "lane"}, {path: "/other", branch: "lane"}}, "also checked out at /other"},
		"unregistered":    {member, []discardCheckout{primary}, "does not register"},
		"gone registered": {discardMember{ListResult: member.ListResult, gone: true}, []discardCheckout{primary, {path: worktree}}, "Git still registers it"},
		"gone residue":    {discardMember{ListResult: ListResult{WorktreeDir: residue}, gone: true}, []discardCheckout{primary}, "no longer registers it"},
		"gone clean":      {discardMember{ListResult: member.ListResult, gone: true}, []discardCheckout{primary}, ""},
		"healthy":         {member, []discardCheckout{primary, {path: worktree, branch: "lane"}}, ""},
	} {
		got := discardCheckoutRefusal(test.member, test.checkouts)
		if (test.want == "") != (got == "") || !strings.Contains(got, test.want) {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
	checkouts := parseDiscardCheckouts("worktree /a\nHEAD x\nbranch refs/heads/main\n\nworktree /b\ndetached\nlocked reason\n\n\n")
	if len(checkouts) != 2 || checkouts[0].branch != "main" || !checkouts[1].locked || checkouts[1].branch != "" {
		t.Fatalf("parsed = %+v", checkouts)
	}
}

func TestDiscardGitAdminDirectoryFollowsTheCheckoutGitFile(t *testing.T) {
	t.Parallel()
	worktree := t.TempDir()
	if got := gitAdminDirectoryFor(worktree); got != filepath.Join(worktree, ".git") {
		t.Fatalf("no .git file = %s", got)
	}
	writeDiscardFile(t, filepath.Join(worktree, ".git"), "gitdir: admin\n")
	if got := gitAdminDirectoryFor(worktree); got != filepath.Join(worktree, "admin") {
		t.Fatalf("relative gitdir = %s", got)
	}
	writeDiscardFile(t, filepath.Join(worktree, ".git"), "gitdir: /abs/admin\n")
	if got := gitAdminDirectoryFor(worktree); got != "/abs/admin" {
		t.Fatalf("absolute gitdir = %s", got)
	}
}

func TestDiscardOriginURLNeedsOneDestinationNamingTheRepository(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		overrides map[string]string
		failures  map[string]bool
		want      string
	}{
		"unconfigured":  {nil, map[string]bool{"config": true}, "not configured"},
		"two fetches":   {map[string]string{"config --null": "remote.origin.url\na\x00remote.origin.url\nb\x00"}, nil, "2 fetch and 0 push URLs"},
		"unreadable":    {nil, map[string]bool{"get-url": true}, "read origin"},
		"two urls":      {map[string]string{"get-url": "a\nb\n"}, nil, "resolves to 2 URLs"},
		"split push":    {map[string]string{"--push": "https://github.com/acme/mirror.git\n"}, nil, "one destination"},
		"foreign":       {map[string]string{"get-url": "https://github.com/acme/other.git\n"}, nil, "does not identify acme/app"},
		"unparseable":   {map[string]string{"get-url": "not a url\n"}, nil, "resolves to 3 URLs"},
		"relative path": {map[string]string{"get-url": "relative/app\n"}, nil, "does not identify"},
		"push rewrite":  {map[string]string{"config --null --list": "core.bare\nfalse\x00url.ssh://git@mirror.example/.pushinsteadof\nhttps://github.com/\x00"}, nil, "rewrites https://github.com/acme/app.git"},
		"fetch rewrite": {map[string]string{"config --null --list": "url.https://mirror.example/.insteadOf\nhttps://github.com/acme\x00"}, nil, "rewrites"},
		"config unread": {nil, map[string]bool{"--list": true}, "read the Git configuration"},
	} {
		run := newFakeDiscard(t)
		for match, output := range test.overrides {
			run.git.overrides[match] = output
		}
		for match := range test.failures {
			run.git.failures[match] = true
		}
		if _, err := discardOriginURL(context.Background(), run.ports, "/p", "/p/acme/app", "acme/app"); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
	run := newFakeDiscard(t)
	run.git.overrides["config --null --list"] = "url.https://mirror.example/.insteadof\nhttps://gitlab.com/\x00"
	for _, canonical := range []string{"/p/acme/app", "/p/github.com/acme/app"} {
		if got, err := discardOriginURL(context.Background(), run.ports, "/p", canonical, "ACME/App"); err != nil || got != fakeDiscardURL {
			t.Fatalf("healthy origin of %s = %q, %v", canonical, got, err)
		}
	}
	if _, err := discardOriginURL(context.Background(), run.ports, "/p", "/p/gitlab.com/acme/app", "acme/app"); err == nil || !strings.Contains(err.Error(), "not on gitlab.com") {
		t.Fatalf("another forge's repository of the same name = %v", err)
	}
	if _, err := discardOriginURL(context.Background(), run.ports, "/p", "/elsewhere/app", "acme/app"); err == nil || !strings.Contains(err.Error(), "locate the canonical clone's forge") {
		t.Fatalf("a canonical clone outside the layout = %v", err)
	}
}

func TestDiscardProtectedBranchesRefuse(t *testing.T) {
	t.Parallel()
	member := discardMember{ListResult: ListResult{Branch: "lane", Base: "main"}}
	primary := []discardCheckout{{path: "/c", branch: "main"}}
	run := newFakeDiscard(t)
	if got, err := discardProtectedRefusal(context.Background(), run.ports, discardMember{}, "u", primary); err != nil || got != "" {
		t.Fatalf("detached = %q, %v", got, err)
	}
	if got, err := discardProtectedRefusal(context.Background(), run.ports, member, "u", primary); err != nil || got != "" {
		t.Fatalf("feature branch = %q, %v", got, err)
	}
	run.git.overrides["--symref"] = "ref: refs/heads/lane\tHEAD\n"
	if got, _ := discardProtectedRefusal(context.Background(), run.ports, member, "u", primary); !strings.Contains(got, "origin's default branch") {
		t.Fatalf("default branch = %q", got)
	}
	run.git.overrides["--symref"] = "ref: refs/heads/main\tHEAD\n"
	if got, _ := discardProtectedRefusal(context.Background(), run.ports, member, "u", []discardCheckout{{branch: "lane"}}); !strings.Contains(got, "canonical clone's current HEAD") {
		t.Fatalf("canonical HEAD = %q", got)
	}
	if got, _ := discardProtectedRefusal(context.Background(), run.ports, discardMember{ListResult: ListResult{Branch: "master", Base: "main"}}, "u", nil); !strings.Contains(got, "protected branch name") {
		t.Fatalf("protected name = %q", got)
	}
	run.git.overrides["--symref"] = "garbage"
	if _, err := discardProtectedRefusal(context.Background(), run.ports, member, "u", primary); err == nil {
		t.Fatal("an unreadable default branch was accepted")
	}
	run.git.failures["--symref"] = true
	if _, err := discardProtectedRefusal(context.Background(), run.ports, member, "u", primary); err == nil {
		t.Fatal("a failed default branch read was accepted")
	}
}

func TestDiscardStatusPathsSplitDirtyFromIgnoredAndDropWBMetadata(t *testing.T) {
	t.Parallel()
	dirty, ignored, entries := discardStatusPaths("R  new.txt\x00old.txt\x00?? .worktree.md\x00!! build/\x00!! .env\x00 M a.txt\x00x\x00")
	if strings.Join(dirty, ",") != "a.txt,new.txt" || strings.Join(ignored, ",") != ".env,build/" {
		t.Fatalf("dirty %v ignored %v", dirty, ignored)
	}
	if len(entries) != 4 || entries[0] != (discardStatusEntry{code: "R ", path: "new.txt"}) || entries[1] != (discardStatusEntry{code: "!!", path: "build/"}) {
		t.Fatalf("entries %v", entries)
	}
}

func TestDiscardWriteFileKeepsAppendOnlyRecords(t *testing.T) {
	t.Parallel()
	directory := filepath.Join(t.TempDir(), "records")
	if err := discardWriteFile(directory, "a.json", []byte("1"), true); err != nil {
		t.Fatal(err)
	}
	if err := discardWriteFile(directory, "a.json", []byte("2"), true); err == nil {
		t.Fatal("an append-only record was overwritten")
	}
	if err := discardWriteFile(directory, "j.json", []byte("1"), false); err != nil {
		t.Fatal(err)
	}
	if err := discardWriteFile(directory, "j.json", []byte("2"), false); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	writeDiscardFile(t, blocker, "x")
	if err := discardWriteFile(filepath.Join(blocker, "dir"), "a.json", []byte("1"), false); err == nil {
		t.Fatal("wrote under a file")
	}
}

func TestDiscardJournalAndCompletionRecordsRoundTrip(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if journal, err := readDiscardJournal(home, "lane"); err != nil || journal != nil {
		t.Fatalf("missing journal = %+v, %v", journal, err)
	}
	directory := discardDirectory(home, "lane")
	if err := os.MkdirAll(filepath.Join(directory, "journal.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := readDiscardJournal(home, "lane"); err == nil {
		t.Fatal("read a directory as the journal")
	}
	if err := os.Remove(filepath.Join(directory, "journal.json")); err != nil {
		t.Fatal(err)
	}
	writeDiscardFile(t, filepath.Join(directory, "journal.json"), "{")
	if _, err := readDiscardJournal(home, "lane"); err == nil {
		t.Fatal("decoded a broken journal")
	}
	writeDiscardFile(t, filepath.Join(directory, "journal.json"), `{"task":"lane","members":[{"repository":"acme/app","worktree":"/w"}]}`)
	journal, err := readDiscardJournal(home, "lane")
	if err != nil || journal.member("acme/app", "/w/") == nil || journal.member("acme/app", "/x") != nil {
		t.Fatalf("journal = %+v, %v", journal, err)
	}
	if discardCompleted(home, "lane") {
		t.Fatal("completed without a record")
	}
	writeDiscardFile(t, filepath.Join(directory, "completed-x.json"), "{}")
	if !discardCompleted(home, "lane") {
		t.Fatal("the completion record was not found")
	}
}

func TestDiscardMutationsRefuseWhatTheyCannotProve(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	evidence := DiscardEvidence{Canonical: missing, Branch: "lane", HeadSHA: fakeDiscardHead, RemoteSHA: fakeDiscardRemote, RemoteURL: fakeDiscardURL, TagRef: "refs/tags/retired/x"}
	if err := discardPushTag(context.Background(), evidence); err == nil {
		t.Fatal("pushed a tag from a missing clone")
	}
	if err := discardDeleteRemote(context.Background(), evidence); err == nil {
		t.Fatal("deleted a remote from a missing clone")
	}
	bad := evidence
	bad.RemoteSHA = "not-a-sha"
	if err := discardDeleteRemote(context.Background(), bad); err == nil {
		t.Fatal("deleted a remote under a malformed lease")
	}
	for _, failing := range []string{"for-each-ref", "worktree"} {
		read := func(_ context.Context, _ string, args ...string) (string, error) {
			if args[0] == failing {
				return "", errors.New("injected " + failing)
			}
			return "", nil
		}
		if err := discardDeleteBranchWith(read)(context.Background(), evidence); err == nil || !strings.Contains(err.Error(), "injected "+failing) {
			t.Fatalf("delete after a failed %s read = %v", failing, err)
		}
	}
	unread := func(context.Context, string, ...string) (string, error) { return "", nil }
	if err := discardDeleteBranchWith(unread)(context.Background(), evidence); err == nil {
		t.Fatal("deleted a branch in a missing clone")
	}
	if err := sealDiscardClaim(t.TempDir(), "lane", DiscardEvidence{}); err != nil {
		t.Fatalf("a checkout without a claim = %v", err)
	}
	if err := sealDiscardClaim(t.TempDir(), "lane", DiscardEvidence{claim: discardClaim{EffortID: "e", RunID: "r", ClaimID: "c"}}); err == nil {
		t.Fatal("sealed a claim whose run is missing")
	}
	if _, err := discardTerminalState(t.TempDir(), "/w", discardClaim{}, fakeDiscardHead); err == nil || !strings.Contains(err.Error(), "no Work Log claim") {
		t.Fatalf("a checkout without a claim = %v", err)
	}
	if _, err := discardTerminalState(t.TempDir(), "/w", discardClaim{EffortID: "e", RunID: "r", ClaimID: "c"}, fakeDiscardHead); err == nil {
		t.Fatal("read a terminal of a missing run")
	}
}

func TestDiscardWorkLogClaimProvesTheClaimBeforeTrustingIt(t *testing.T) {
	t.Parallel()
	projection := workLogProjection{EffortID: "e", RunID: "r", ClaimID: "c"}
	found := func(string) (workLogProjection, error) { return projection, nil }
	open := func(_, _ string, claim discardClaim, _ string) (discardClaim, error) { return claim, nil }
	agrees := func(string, string, string, workLogProjection) error { return nil }
	failing := errors.New("boom")
	for name, test := range map[string]struct {
		read        func(string) (workLogProjection, error)
		terminal    func(string, string, discardClaim, string) (discardClaim, error)
		corroborate func(string, string, string, workLogProjection) error
		want        discardClaim
		wantErr     string
	}{
		"legacy checkout": {func(string) (workLogProjection, error) { return workLogProjection{}, errWorkLogProjectionNotFound }, open, agrees, discardClaim{}, "no Work Log claim"},
		"unreadable":      {func(string) (workLogProjection, error) { return workLogProjection{}, failing }, open, agrees, discardClaim{}, "boom"},
		"conflicting terminal": {found, func(string, string, discardClaim, string) (discardClaim, error) {
			return discardClaim{}, errors.New("already sealed landed")
		}, agrees, discardClaim{}, "already sealed landed"},
		"already sealed discarded": {found, func(_, _ string, claim discardClaim, _ string) (discardClaim, error) {
			claim.Sealed = true
			return claim, nil
		}, func(string, string, string, workLogProjection) error { return failing }, discardClaim{EffortID: "e", RunID: "r", ClaimID: "c", Sealed: true}, ""},
		"uncorroborated": {found, open, func(string, string, string, workLogProjection) error { return failing }, discardClaim{}, "boom"},
		"healthy":        {found, open, agrees, discardClaim{EffortID: "e", RunID: "r", ClaimID: "c"}, ""},
	} {
		got, err := discardWorkLogClaim(test.read, test.terminal, test.corroborate)("/home", ListResult{WorktreeDir: "/w", HeadSHA: "h"})
		if (test.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), test.wantErr)) || (err == nil && got != test.want) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestDiscardNamesAMissingTask(t *testing.T) {
	t.Parallel()
	if got := (&discardTaskNotFoundError{task: "lane"}).Error(); got != `WB worktree task "lane" was not found` {
		t.Fatalf("message = %q", got)
	}
}

func TestDiscardLockIsCreatedOnFirstUseAndRefusedUnderAFile(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "worktrees")
	lock, err := acquireDiscardLock(root, "lane")
	if err != nil {
		t.Fatalf("first lock = %v", err)
	}
	lock.release()
	blocker := filepath.Join(t.TempDir(), "file")
	writeDiscardFile(t, blocker, "x")
	if _, err := acquireDiscardLock(filepath.Join(blocker, "worktrees"), "lane"); err == nil {
		t.Fatal("locked a task under a file")
	}
}

func TestDiscardInventoryKeepsOnlyTheTaskInStableOrder(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	worktrees := filepath.Join(run.root, ".wb", "worktrees")
	entry := func(task, worktree string) ListResult {
		return ListResult{Task: task, Repository: "acme/app", CanonicalDir: filepath.Join(run.root, "acme", "app"), WorktreeDir: worktree,
			WorktreesRoot: worktrees, Branch: "lane", Base: "main", HeadSHA: fakeDiscardHead}
	}
	second := filepath.Join(worktrees, "lane", "acme", "app-two")
	run.ports.inventory = func(context.Context, string, string) (ListOutcome, error) {
		return ListOutcome{Results: []ListResult{entry("lane", second), entry("lane-two", "/x"), entry("lane", run.worktree)}}, nil
	}
	members, _, err := discardMembers(context.Background(), run.ports, wbhome.Resolution{Write: wbhome.Layout{Home: filepath.Join(run.root, ".wb"), WorktreesRoot: worktrees}}, run.root, "lane")
	if err != nil || len(members) != 2 || members[0].WorktreeDir != run.worktree || members[1].WorktreeDir != second {
		t.Fatalf("members = %+v, %v", members, err)
	}
}

func TestDiscardAsksAboutPullRequestsFromTheCanonicalCloneOnceTheCheckoutIsGone(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.removeCheckout(t)
	run.ports.inventory = func(context.Context, string, string) (ListOutcome, error) { return ListOutcome{}, nil }
	canonical := filepath.Join(run.root, "acme", "app")
	run.ports.journal = func(string, string) (*discardJournal, error) {
		return &discardJournal{Members: []discardJournalMember{{Repository: "acme/app", Canonical: canonical,
			WorktreesRoot: filepath.Join(run.root, ".wb", "worktrees"), Worktree: run.worktree, Branch: "lane", Base: "main", HeadSHA: fakeDiscardHead}}}, nil
	}
	run.git.overrides["worktree list"] = "worktree " + canonical + "\nbranch refs/heads/main\n"
	run.git.overrides["for-each-ref"] = "refs/heads/lane\x00" + fakeDiscardHead + "\x00\n"
	var asked string
	run.ports.openPRs = func(_ context.Context, directory, _, _ string) ([]int, error) { asked = directory; return nil, nil }
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
	if err != nil || outcome.Repositories[0].RemoteSHA != fakeDiscardRemote || asked != canonical {
		t.Fatalf("dry run = %+v, %v (asked %s)", outcome, err, asked)
	}
}

func TestDiscardRunsTheRemovalSeamAfterTheRemoteIsDeleted(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	var order []string
	options := DiscardOptions{Task: "lane", Apply: true, Plan: run.plan(t), beforeRemoval: func(repository string) {
		order = append(order, strings.Join(*run.effects, ",")+" then remove "+repository)
	}}
	if _, err := discardWithPorts(context.Background(), options, run.ports); err != nil {
		t.Fatal(err)
	}
	if len(order) != 1 || order[0] != "remote then remove acme/app" {
		t.Fatalf("order = %v", order)
	}
}

func TestDiscardOpenPullRequestsFailsClosedOnAnUnreadableAnswer(t *testing.T) {
	t.Parallel()
	answer := func(head, base githubobserver.CommandResponse) context.Context {
		return githubobserver.WithReader(context.Background(), githubobserver.Reader{
			Execute: func(_ context.Context, _ string, args ...string) githubobserver.CommandResponse {
				if strings.Contains(strings.Join(args, " "), "head=") {
					return head
				}
				return base
			},
		})
	}
	empty := githubobserver.CommandResponse{Stdout: []byte("[]")}
	for name, test := range map[string]struct {
		ctx  context.Context
		want string
	}{
		"head query":  {answer(githubobserver.CommandResponse{Err: errors.New("offline")}, empty), "query open pull requests with head lane"},
		"head decode": {answer(githubobserver.CommandResponse{Stdout: []byte("{")}, empty), "decode open pull requests with head lane"},
		"base query":  {answer(empty, githubobserver.CommandResponse{Err: errors.New("offline")}), "query open pull requests with base lane"},
	} {
		if _, err := discardOpenPullRequests(test.ctx, "/w", "acme/app", "lane"); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
	numbers, err := discardOpenPullRequests(answer(githubobserver.CommandResponse{Stdout: []byte(`[{"number":7,"state":"open"},{"number":8,"state":"closed"}]`)}, empty), "/w", "acme/app", "lane")
	if err != nil || len(numbers) != 1 || numbers[0] != 7 {
		t.Fatalf("open pull requests = %v, %v", numbers, err)
	}
}

func TestDiscardFinishesATaskWhoseRepositoriesAreAllSealed(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	run.ports.inventory = func(context.Context, string, string) (ListOutcome, error) { return ListOutcome{}, nil }
	journals := []*discardJournal{{Members: []discardJournalMember{{Repository: "acme/app", Worktree: run.worktree, LockRoot: "/locks", Sealed: true}}}}
	run.ports.journal = func(string, string) (*discardJournal, error) { return journals[0], nil }
	var lockedAt string
	acquire := run.ports.acquire
	run.ports.acquire = func(root, task string) (*discardLock, error) { lockedAt = root; return acquire(root, task) }
	planned, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
	if err != nil || !planned.Finishing || planned.Plan != discardDigest(nil) {
		t.Fatalf("dry run = %+v, %v", planned, err)
	}
	outcome, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: planned.Plan}, run.ports)
	if err != nil || !outcome.Completed || lockedAt != "/locks" || strings.Join(*run.effects, ",") != "release" {
		t.Fatalf("apply = %+v, %v (locked at %q, effects %v)", outcome, err, lockedAt, *run.effects)
	}
	for name := range run.writes {
		if filepath.Base(name) == "journal.json" {
			t.Fatalf("the finishing run rewrote the journal at %s", name)
		}
	}
	journals[0] = &discardJournal{}
	var notFound *discardTaskNotFoundError
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports); !errors.As(err, &notFound) {
		t.Fatalf("empty journal = %v", err)
	}
	// The first read (the inventory's) succeeds; the finishing check's fails.
	reads := 0
	run.ports.journal = func(string, string) (*discardJournal, error) {
		reads++
		if reads > 1 {
			return nil, errors.New("unreadable journal")
		}
		return nil, nil
	}
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports); err == nil || err.Error() != "unreadable journal" {
		t.Fatalf("unreadable journal = %v", err)
	}
}

// Each new refusal of a live or journaled repository refuses the whole
// plan; a finished or earlier generation's journal does not.
func TestDiscardRefusesWhatTheEvidenceCannotBind(t *testing.T) {
	t.Parallel()
	live := func(recorded discardJournalMember) func(*fakeDiscardRun) {
		return func(run *fakeDiscardRun) {
			recorded.Repository, recorded.Worktree = "acme/app", run.worktree
			run.ports.journal = func(string, string) (*discardJournal, error) {
				return &discardJournal{Members: []discardJournalMember{recorded}}, nil
			}
		}
	}
	for name, test := range map[string]struct {
		setup func(*fakeDiscardRun)
		want  string
	}{
		"nested repository": {func(run *fakeDiscardRun) {
			if err := os.MkdirAll(filepath.Join(run.worktree, "sub", ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "inside the checkout"},
		"local branch read": {func(run *fakeDiscardRun) { run.git.failures["for-each-ref"] = true }, "read local branch"},
		"symbolic ref": {func(run *fakeDiscardRun) {
			run.git.overrides["for-each-ref"] = "refs/heads/lane\x00" + fakeDiscardHead + "\x00refs/heads/victim\n"
		}, "symbolic ref to refs/heads/victim"},
		"staged read":      {func(run *fakeDiscardRun) { run.git.failures["diff --cached"] = true }, "read the staged changes"},
		"recreated remote": {live(discardJournalMember{RemoteDeleted: true, Claim: discardClaim{ClaimID: "c"}}), "exists again"},
		"earlier claim":    {live(discardJournalMember{RemoteDeleted: true, Claim: discardClaim{ClaimID: "old"}}), ""},
		"finished member":  {live(discardJournalMember{RemoteDeleted: true, Sealed: true, Claim: discardClaim{ClaimID: "c"}}), ""},
		"recreated branch": {func(run *fakeDiscardRun) {
			run.removeCheckout(t)
			run.ports.inventory = func(context.Context, string, string) (ListOutcome, error) { return ListOutcome{}, nil }
			run.ports.journal = func(string, string) (*discardJournal, error) {
				return &discardJournal{Members: []discardJournalMember{{Repository: "acme/app", Canonical: filepath.Join(run.root, "acme", "app"),
					WorktreesRoot: filepath.Join(run.root, ".wb", "worktrees"), Worktree: run.worktree, Branch: "lane", Base: "main",
					HeadSHA: fakeDiscardHead, Claim: discardClaim{ClaimID: "c"}, BranchDeleted: true}}}, nil
			}
			run.git.overrides["worktree list"] = "worktree " + run.root + "/acme/app\nbranch refs/heads/main\n"
		}, "local branch lane exists again"},
	} {
		run := newFakeDiscard(t)
		test.setup(run)
		_, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane"}, run.ports)
		if (test.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: %v, want %q", name, err, test.want)
		}
	}
}

func TestDiscardApplyStopsWhenTheJournalCannotBeRead(t *testing.T) {
	t.Parallel()
	run := newFakeDiscard(t)
	plan := run.plan(t)
	reads := 0
	run.ports.journal = func(string, string) (*discardJournal, error) {
		if reads++; reads == 3 {
			return nil, errors.New("journal unreadable")
		}
		return nil, nil
	}
	*run.effects = nil
	if _, err := discardWithPorts(context.Background(), DiscardOptions{Task: "lane", Apply: true, Plan: plan}, run.ports); err == nil || !strings.Contains(err.Error(), "journal unreadable") {
		t.Fatalf("apply = %v", err)
	}
	if got := strings.Join(*run.effects, ","); got != "release" {
		t.Fatalf("effects = %s", got)
	}
}
