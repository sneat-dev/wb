package worktrees

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/runner/runnertest"
	"github.com/sneat-dev/wb/internal/worktreejournal"
)

// ownedCheckoutClone lays out one canonical clone with a non-empty worktree
// registry. The registry's content comes from the scripted git answer.
func ownedCheckoutClone(t *testing.T, projects, name string) string {
	t.Helper()
	clone := filepath.Join(projects, "acme", name)
	if err := os.MkdirAll(filepath.Join(clone, ".git", "worktrees", "linked"), 0o755); err != nil {
		t.Fatal(err)
	}
	return clone
}

// linkCheckout writes the two files that bind a linked checkout to its clone.
func linkCheckout(t *testing.T, clone, name, branch, checkout string) {
	t.Helper()
	admin := filepath.Join(clone, ".git", "worktrees", name)
	for path, content := range map[string]string{
		filepath.Join(admin, "HEAD"):    "ref: refs/heads/" + branch + "\n",
		filepath.Join(checkout, ".git"): "gitdir: " + admin + "\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func writeOwnerJournal(t *testing.T, checkout, content string) {
	t.Helper()
	directory := filepath.Join(checkout, ".wb", "local", "worklog")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "events.jsonl"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func ownerJournal(t *testing.T, owner OwnerRegistration) string {
	t.Helper()
	record := worktreejournal.OwnerRegistration(owner)
	raw, err := json.Marshal(LocalWorkLogEvent{Version: 1, ID: "owner", Type: "owner", At: owner.At, Owner: &record})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func registryAnswer(entries ...string) runner.Result {
	return runner.Result{CombinedOutput: strings.Join(entries, "\n") + "\n"}
}

func TestListOwnedCheckoutsReadsOnlyEachCloneRegistryAndTheOwnerJournals(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	app, broken := ownedCheckoutClone(t, projects, "app"), ownedCheckoutClone(t, projects, "broken")
	if err := os.MkdirAll(filepath.Join(projects, "acme", "no-worktrees", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(projects, ".worktrees")
	owned, detached, unowned, damaged := filepath.Join(store, "owned"), filepath.Join(store, "detached"), filepath.Join(store, "unowned"), filepath.Join(store, "damaged")
	owner := OwnerRegistration{Agent: "codex", PID: os.Getpid(), Effort: "effort-1", At: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
	linkCheckout(t, app, "owned", "feature/one", owned)
	writeOwnerJournal(t, owned, ownerJournal(t, owner))
	writeOwnerJournal(t, detached, ownerJournal(t, owner))
	writeOwnerJournal(t, damaged, "{not json}\n")
	if err := os.MkdirAll(unowned, 0o755); err != nil {
		t.Fatal(err)
	}

	fake := runnertest.New(t)
	fake.Expect(func(call runnertest.Call) bool { return ordinaryGitCall(call, app, "worktree") }, registryAnswer(
		"worktree "+app, "branch refs/heads/main", "",
		"worktree "+owned, "branch refs/heads/feature/one", "",
		"worktree "+detached, "detached", "",
		"worktree "+unowned, "branch refs/heads/unowned", "",
		"worktree "+damaged, "branch refs/heads/damaged", "",
		"worktree "+filepath.Join(store, "gone"), "branch refs/heads/gone", "prunable gitdir file points to non-existent location",
	), nil)
	fake.Expect(func(call runnertest.Call) bool { return ordinaryGitCall(call, broken, "worktree") }, runner.Result{}, errors.New("unreadable registry"))

	results, err := ListOwnedCheckouts(withGitRunner(t.Context(), fake), projects)
	if err == nil || !strings.Contains(err.Error(), "1 clones or checkouts cannot be read") || !strings.Contains(err.Error(), "worktree registry of "+broken) {
		t.Fatalf("error = %v, want it to name the clone whose registry fails", err)
	}
	if len(results) != 1 || results[0].WorktreeDir != owned || results[0].Branch != "feature/one" ||
		len(results[0].Owners) != 1 || results[0].Owners[0].PID != owner.PID || results[0].Owners[0].Effort != "effort-1" || !results[0].Owners[0].At.Equal(owner.At) {
		t.Fatalf("results = %+v, want only the owned checkout on its branch", results)
	}
	// One local registry read per clone that has worktrees is the whole Git
	// cost: any fetch, ls-remote or per-checkout inspection would show here.
	for _, call := range fake.Calls() {
		if got := strings.Join(call.Args[2:], " "); got != "worktree list --porcelain" {
			t.Fatalf("git %s ran, want only the local worktree registry read", got)
		}
	}
	if fake.CallCount() != 2 {
		t.Fatalf("git calls = %d, want one for each of the two clones with worktrees", fake.CallCount())
	}
	if _, err := os.Lstat(filepath.Join(projects, ".wb")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a read-only listing created WB state: %v", err)
	}
}

func TestListOwnedCheckoutsFindsNothingWhereNoCloneHasWorktrees(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projects, "acme", "app", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if results, err := ListOwnedCheckouts(withGitRunner(t.Context(), runnertest.New(t)), projects); results != nil || err != nil {
		t.Fatalf("results = %+v, %v; want nothing and no Git process", results, err)
	}
}

func TestListOwnedCheckoutsStopsWhenItsCallerIsCancelled(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	for _, name := range []string{"one", "two", "three"} {
		ownedCheckoutClone(t, projects, name)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fake := runnertest.New(t)
	results, err := ListOwnedCheckouts(withGitRunner(ctx, fake), projects)
	if results != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled listing = %+v, %v; want context.Canceled", results, err)
	}
	if fake.CallCount() != 0 {
		t.Fatalf("cancelled listing still ran %d git commands", fake.CallCount())
	}
}

func TestOwnedCheckoutsStopBetweenCheckoutsWhenTheCallerIsCancelled(t *testing.T) {
	t.Parallel()
	clone := ownedCheckoutClone(t, t.TempDir(), "app")
	fake := runnertest.New(t)
	fake.Expect(func(call runnertest.Call) bool { return ordinaryGitCall(call, clone, "worktree") }, registryAnswer(
		"worktree "+clone, "branch refs/heads/main", "",
		"worktree /fixture/one", "branch refs/heads/one", "",
		"worktree /fixture/two", "branch refs/heads/two", "",
		"worktree /fixture/three", "branch refs/heads/three",
	), nil)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	ports := readOnlyOwnerPorts()
	var opened []string
	ports.ReadEvents = func(worktree string) ([]LocalWorkLogEvent, error) {
		opened = append(opened, worktree)
		cancel()
		return nil, nil
	}
	if results, unreadable := ownedCheckoutsOf(withGitRunner(ctx, fake), ports, t.TempDir(), clone); results != nil || unreadable != nil {
		t.Fatalf("cancelled read = %+v, %v, want nothing", results, unreadable)
	}
	if len(opened) != 1 || opened[0] != "/fixture/one" {
		t.Fatalf("journals opened = %v, want none after the cancellation", opened)
	}
}

// TestOwnedCheckoutsPairBranchAndOwnerOfTheSameCheckout changes the path of a
// listed checkout after Git reported it and while its journal is read, which is
// when another checkout can take the path.
func TestOwnedCheckoutsPairBranchAndOwnerOfTheSameCheckout(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(t *testing.T, clone, other, checkout string)
		listed bool
	}{
		{"the registered checkout stays", func(*testing.T, string, string, string) {}, true},
		{"its pointer is relative", func(t *testing.T, clone, _, checkout string) {
			relative, err := filepath.Rel(checkout, filepath.Join(clone, ".git", "worktrees", "one"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(checkout, ".git"), []byte("gitdir: "+relative+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"its clone keeps branches in a reftable", func(t *testing.T, clone, _, checkout string) {
			linkCheckout(t, clone, "one", ".invalid", checkout)
		}, true},
		{"its HEAD is a link to the branch", func(t *testing.T, clone, _, _ string) {
			linkHead(t, clone, "one", "refs/heads/feature/one")
		}, true},
		{"its HEAD became a link to another branch", func(t *testing.T, clone, _, _ string) {
			linkHead(t, clone, "one", "refs/heads/feature/two")
		}, false},
		{"another checkout of the clone took the path", func(t *testing.T, clone, _, checkout string) {
			linkCheckout(t, clone, "two", "feature/two", checkout)
		}, false},
		{"a checkout of another clone took the path", func(t *testing.T, _, other, checkout string) {
			linkCheckout(t, other, "one", "feature/one", checkout)
		}, false},
		{"the checkout is gone", func(t *testing.T, _, _, checkout string) {
			if err := os.Remove(filepath.Join(checkout, ".git")); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			projects := t.TempDir()
			clone, other := ownedCheckoutClone(t, projects, "app"), ownedCheckoutClone(t, projects, "other")
			checkout := filepath.Join(projects, ".worktrees", "one")
			linkCheckout(t, clone, "one", "feature/one", checkout)
			fake := runnertest.New(t)
			fake.Expect(func(call runnertest.Call) bool { return ordinaryGitCall(call, clone, "worktree") }, registryAnswer(
				"worktree "+clone, "branch refs/heads/main", "",
				"worktree "+checkout, "HEAD "+strings.Repeat("a", 40), "branch refs/heads/feature/one",
			), nil)
			ports := readOnlyOwnerPorts()
			ports.ReadEvents = func(string) ([]LocalWorkLogEvent, error) {
				test.change(t, clone, other, checkout)
				return []LocalWorkLogEvent{{Owner: &OwnerRegistration{Agent: "codex", PID: os.Getpid()}}}, nil
			}
			results, _ := ownedCheckoutsOf(withGitRunner(t.Context(), fake), ports, t.TempDir(), clone)
			if listed := len(results) == 1 && results[0].Branch == "feature/one"; listed != test.listed || len(results) > 1 {
				t.Fatalf("results = %+v, want listed %t", results, test.listed)
			}
		})
	}
}

// TestOwnedCheckoutsReportWhatThisUserMayNotRead revokes the rights on the
// journal of one checkout, on the folder of another one, which Git then calls
// prunable, on the Git pointer of a third one, and on the HEAD of a fourth one,
// for which Git names no branch.
func TestOwnedCheckoutsReportWhatThisUserMayNotRead(t *testing.T) {
	t.Parallel()
	projects := t.TempDir()
	clone := ownedCheckoutClone(t, projects, "app")
	readable, closed, hidden := filepath.Join(projects, "one"), filepath.Join(projects, "two"), filepath.Join(projects, "folder", "three")
	sealed := filepath.Join(projects, "four")
	linkCheckout(t, clone, "four", "feature/four", sealed)
	if err := os.Chmod(filepath.Join(sealed, ".git"), 0); err != nil {
		t.Fatal(err)
	}
	headless := filepath.Join(projects, "five")
	linkCheckout(t, clone, "five", "feature/five", headless)
	if err := os.Chmod(filepath.Join(clone, ".git", "worktrees", "five", "HEAD"), 0); err != nil {
		t.Fatal(err)
	}
	linkCheckout(t, clone, "one", "feature/one", readable)
	linkCheckout(t, clone, "two", "feature/two", closed)
	linkCheckout(t, clone, "three", "feature/three", hidden)
	folder := filepath.Dir(hidden)
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) }) //nolint:gosec // the test's own folder
	if _, err := os.Lstat(filepath.Join(hidden, ".git")); !errors.Is(err, os.ErrPermission) {
		t.Skipf("rights do not bind this user: %v", err)
	}
	fake := runnertest.New(t)
	fake.Expect(func(call runnertest.Call) bool { return ordinaryGitCall(call, clone, "worktree") }, registryAnswer(
		"worktree "+clone, "branch refs/heads/main", "",
		"worktree "+readable, "branch refs/heads/feature/one", "",
		"worktree "+closed, "branch refs/heads/feature/two", "",
		"worktree "+hidden, "branch refs/heads/feature/three", "prunable gitdir file points to non-existent location", "",
		"worktree "+sealed, "branch refs/heads/feature/four", "",
		"worktree "+headless,
	), nil)
	ports := readOnlyOwnerPorts()
	ports.ReadEvents = func(worktree string) ([]LocalWorkLogEvent, error) {
		if worktree == closed {
			return nil, &os.PathError{Op: "open", Path: closed, Err: os.ErrPermission}
		}
		return []LocalWorkLogEvent{{Owner: &OwnerRegistration{Agent: "codex", PID: os.Getpid()}}}, nil
	}
	results, unreadable := ownedCheckoutsOf(withGitRunner(t.Context(), fake), ports, t.TempDir(), clone)
	if len(results) != 1 || results[0].WorktreeDir != readable {
		t.Fatalf("results = %+v, want the readable checkout", results)
	}
	if len(unreadable) != 4 || !strings.Contains(unreadable[0].Error(), closed) || !strings.Contains(unreadable[1].Error(), hidden) || !strings.Contains(unreadable[2].Error(), sealed) || !strings.Contains(unreadable[3].Error(), "five") {
		t.Fatalf("unreadable = %v, want the four others by name", unreadable)
	}
}

// linkHead turns the HEAD of a registered checkout into a link, as Git writes it
// with core.preferSymlinkRefs.
func linkHead(t *testing.T, clone, name, target string) {
	t.Helper()
	head := filepath.Join(clone, ".git", "worktrees", name, "HEAD")
	if err := os.Remove(head); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, head); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
}

func TestReadOnlyOwnerPortsReadAnOldParkedJournalWithoutTouchingTheCheckout(t *testing.T) {
	t.Parallel()
	owner := OwnerRegistration{Agent: "codex", PID: os.Getpid(), Effort: "effort-1", At: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
	extra := map[string]any{}
	for _, key := range []string{"resume_id", "parked_session_id", "member_id", "repository", "predecessor_wb_session_id",
		"successor_wb_session_id", "source_work_log_reference", "target_work_log_reference", "attempt_id"} {
		extra[key] = key
	}
	old, err := json.Marshal(LocalWorkLogEvent{Version: 0, Seq: 1, ID: "completed", Type: LocalEventHandoff, At: owner.At,
		Message: "parked successor proved live; target member custody completed", Result: "completed", Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	// No Git repository: repairing an exclude rule here would fail.
	checkout := t.TempDir()
	writeOwnerJournal(t, checkout, ownerJournal(t, owner)+string(old)+"\n")
	before := treeOf(t, checkout)
	events, compatible, err := readOnlyOwnerPorts().ReadForInspection(checkout, func(event LocalWorkLogEvent) bool { return event.ID == "completed" })
	if err != nil || !compatible || len(events) != 1 || events[0].Owner == nil || events[0].Owner.PID != owner.PID {
		t.Fatalf("events = %+v, %t, %v; want the owner before the old completion", events, compatible, err)
	}
	if after := treeOf(t, checkout); !maps.Equal(after, before) {
		t.Fatalf("reading changed the checkout: %v -> %v", before, after)
	}
}

// TestRecordedClaimIsReadFromFilesAndBoundToItsCheckout uses directories that
// are no Git repositories, so a claim that is accepted was read without Git.
func TestRecordedClaimIsReadFromFilesAndBoundToItsCheckout(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("c", 40)
	type stored struct {
		run, worktree string
		claim         *workLogClaim
	}
	// interrupted records a move to the checkout that has no receipt yet.
	interrupted := func(change func(*workLogRelocationIntent)) func(*testing.T, stored) {
		return func(t *testing.T, at stored) {
			intent := workLogRelocationIntent{Version: 1, Type: workLogRelocationIntentType, OperationID: "move",
				ClaimID: at.claim.ClaimID, Task: at.claim.Task, Repository: at.claim.Repository, Branch: at.claim.Branch,
				HeadSHA: head, Source: at.claim.Worktree, Destination: at.worktree, To: "shared", At: time.Unix(200, 0).UTC()}
			change(&intent)
			wtLifeCovWriteJSON(t, filepath.Join(at.run, "relocations", relocationIntentName(at.claim.ClaimID, intent.OperationID)), intent)
		}
	}
	elsewhere := func(t *testing.T, at stored) { at.claim.Worktree = filepath.Join(t.TempDir(), "elsewhere") }
	for _, test := range []struct {
		name   string
		branch string
		before func(*testing.T, stored)
		after  func(*testing.T, stored)
		want   string
	}{
		{name: "matching claim"},
		{name: "claim of another checkout", want: "the claim records the checkout at", before: elsewhere},
		{name: "interrupted relocation to the checkout", before: elsewhere, after: interrupted(func(*workLogRelocationIntent) {})},
		{name: "checkout on another branch", branch: "another-branch", want: "does not match private claim"},
		{name: "interrupted relocation, then another branch", branch: "another-branch", want: "does not match private claim", before: elsewhere,
			after: interrupted(func(*workLogRelocationIntent) {})},
		{name: "interrupted relocation at another commit", want: "the claim records the checkout at", before: elsewhere,
			after: interrupted(func(intent *workLogRelocationIntent) { intent.HeadSHA = strings.Repeat("d", 40) })},
		{name: "interrupted relocation to another place", want: "the claim records the checkout at", before: elsewhere,
			after: interrupted(func(intent *workLogRelocationIntent) { intent.Destination += "-other" })},
		{name: "pending attestation of a legacy checkout", want: "the claim records the checkout at", before: elsewhere,
			after: interrupted(func(intent *workLogRelocationIntent) {
				intent.To, intent.SourceRepository, intent.DestinationRepository = workLogRelocationLegacyCheckout, "acme/app", "acme/renamed"
				intent.RemoteURL = "https://github.com/acme/renamed.git"
			})},
		{name: "altered claim", want: "claim digest mismatch", after: func(t *testing.T, at stored) {
			altered := *at.claim
			altered.Branch = "another-branch"
			wtLifeCovWriteJSON(t, filepath.Join(at.run, "claims", altered.ClaimID+".json"), altered)
		}},
		{name: "another valid claim under the projected name", want: "does not match the projected claim", after: func(t *testing.T, at stored) {
			another := *at.claim
			another.BaseSHA = strings.Repeat("e", 40)
			var err error
			if another.ClaimID, err = expectedWorkLogClaimID(another); err != nil {
				t.Fatal(err)
			}
			wtLifeCovWriteJSON(t, filepath.Join(at.run, "claims", at.claim.ClaimID+".json"), another)
		}},
		{name: "damaged relocation record", want: "decode relocation journal", after: func(t *testing.T, at stored) {
			wtLifeCovWriteJSON(t, filepath.Join(at.run, "relocations", at.claim.ClaimID+"-move.intent.json"), "not a record")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			home, worktree := t.TempDir(), t.TempDir()
			claim := workLogClaim{Version: 2, EffortID: "effort", RunID: "run", Task: "effort", Repository: "acme/app",
				Worktree: worktree, Branch: "effort", Base: "main", BaseSHA: strings.Repeat("b", 40), Lifecycle: "active",
				Model: "unknown", ModelProvenance: modelProvenanceUnknown, RecordedAt: time.Unix(100, 0).UTC()}
			at := stored{run: filepath.Join(home, "worklogs", claim.EffortID, "runs", claim.RunID), worktree: worktree, claim: &claim}
			if test.before != nil {
				test.before(t, at)
			}
			var err error
			if claim.ClaimID, err = expectedWorkLogClaimID(claim); err != nil {
				t.Fatal(err)
			}
			wtLifeCovWriteJSON(t, filepath.Join(at.run, "claims", claim.ClaimID+".json"), claim)
			wtLifeCovWriteJSON(t, filepath.Join(worktree, workLogProjectionDirectory, workLogProjectionName),
				workLogProjection{Version: 1, EffortID: claim.EffortID, RunID: claim.RunID, ClaimID: claim.ClaimID, Lifecycle: "active"})
			if test.after != nil {
				test.after(t, at)
			}
			got, err := recordedClaimOf(home, worktree, cmp.Or(test.branch, claim.Branch), head)
			if test.want == "" && (err != nil || got.ClaimID != claim.ClaimID) {
				t.Fatalf("claim = %+v, %v", got, err)
			}
			if test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want) || got.ClaimID != "") {
				t.Fatalf("claim = %+v, %v; want a refusal that says %q", got, err, test.want)
			}
		})
	}
}

func TestListOwnedCheckoutsRefusesAnUnresolvableProjectsRoot(t *testing.T) {
	t.Parallel()
	loop := filepath.Join(t.TempDir(), "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	if results, err := ListOwnedCheckouts(t.Context(), loop); results != nil || err == nil {
		t.Fatalf("listing = %+v, %v; want a projects-root refusal", results, err)
	}
}
