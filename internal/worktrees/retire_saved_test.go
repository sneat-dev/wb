package worktrees

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/wbhome"
)

var errSavedBoom = errors.New("injected saved failure")

// savedFake scripts the checkout's Git: hook sees every call first.
type savedFake struct {
	hook    func(args []string) (string, bool, error)
	fetched string
}

func (f *savedFake) answer(args []string) (string, error) {
	if f.hook != nil {
		if out, handled, err := f.hook(args); handled {
			return out, err
		}
	}
	if args[0] == "rev-parse" {
		if f.fetched != "" {
			return f.fetched, nil
		}
		return strings.Repeat("b", 40), nil
	}
	return "", nil
}

type savedRecorder struct {
	order    []string
	terminal *workLogTerminalRecord
	pin      *RetireResult
	reports  []RetireResult
	reason   string
}

func retireSavedFixture(t *testing.T) (RetireOptions, retireEntryPorts, *savedFake, *savedRecorder) {
	t.Helper()
	options, ports := retireEntryFixture(t)
	options.Saved = true
	options.Now = func() time.Time { return time.Date(2026, 11, 29, 8, 0, 0, 0, time.UTC) }
	ports.remoteSHA = func(context.Context, string, string, string) (string, error) { return strings.Repeat("b", 40), nil }
	ports.checkPR = func(context.Context, ListResult, RetireOptions) error {
		return errors.New("pull request check consulted")
	}
	fake := &savedFake{}
	ports.git = func(_ context.Context, _ string, args ...string) (string, error) { return fake.answer(args) }
	rec := &savedRecorder{}
	ports.saved = retireSavedPorts{
		listFiles: func(_ context.Context, _ string, args ...string) (string, error) { return fake.answer(args) },
		readTerminal: func(string, string) (*workLogTerminalRecord, error) {
			return rec.terminal, nil
		},
		sealWorkLog: func(_, _, _, reason string) error {
			rec.order = append(rec.order, "seal")
			rec.reason = reason
			return nil
		},
		publishPin: func(_ context.Context, r *RetireResult) error {
			rec.order = append(rec.order, "pin")
			rec.pin = r
			return nil
		},
		removeLocal: func(_ context.Context, _ *cleanupTaskHandle, _ ListResult, r *RetireResult, _ func(string) error, _ string) error {
			rec.order = append(rec.order, "remove")
			r.Phase = "complete"
			return nil
		},
		writeReport: func(r RetireResult) error {
			rec.order = append(rec.order, "report")
			rec.reports = append(rec.reports, r)
			return nil
		},
	}
	return options, ports, fake, rec
}

func TestSavedRetirementRemovesTheLocalCheckoutAndRecordsTheProof(t *testing.T) {
	t.Parallel()
	options, ports, _, rec := retireSavedFixture(t)
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.order, ","); got != "seal,remove,report" {
		t.Fatalf("order = %s", got)
	}
	if result.Phase != "complete" || result.Preserve != "saved" || result.SavedProofRef != "refs/heads/topic" || result.SavedProofSHA != strings.Repeat("b", 40) || result.PinTagRef != "" || result.RetiredRef != "" {
		t.Fatalf("receipt = %+v", result)
	}
}

func TestSavedRetirementPlanChangesNothing(t *testing.T) {
	t.Parallel()
	options, ports, _, rec := retireSavedFixture(t)
	options.Apply = false
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil || result.Phase != "planned" || result.SavedProofSHA == "" || len(rec.order) != 0 {
		t.Fatalf("plan = %+v, %v, %v", result, err, rec.order)
	}
}

func TestSavedRetirementContainedInPinsTheExactHeadBeforeRemoving(t *testing.T) {
	t.Parallel()
	options, ports, fake, rec := retireSavedFixture(t)
	options.ContainedIn = "stack-top"
	fake.fetched = strings.Repeat("c", 40)
	observed := ""
	ports.remoteSHA = func(_ context.Context, _, _, ref string) (string, error) {
		observed = ref
		return strings.Repeat("c", 40), nil
	}
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil || observed != "refs/heads/stack-top" || strings.Join(rec.order, ",") != "seal,pin,remove,report" {
		t.Fatalf("err=%v observed=%q order=%v", err, observed, rec.order)
	}
	if result.RetiredRef != "retired/20261129-task-aaaaaaaaaaaa" || result.PinTagRef != "refs/tags/retired/20261129-task-aaaaaaaaaaaa" || result.SavedProofRef != "refs/heads/stack-top" {
		t.Fatalf("receipt = %+v", result)
	}
}

func TestSavedRetirementSkipsSealingAnAlreadySealedWorkLog(t *testing.T) {
	t.Parallel()
	options, ports, _, rec := retireSavedFixture(t)
	rec.terminal = &workLogTerminalRecord{FinalCommit: strings.Repeat("a", 40)}
	if _, err := retireWithEntryPorts(context.Background(), options, ports); err != nil || strings.Join(rec.order, ",") != "remove,report" {
		t.Fatalf("err=%v order=%v", err, rec.order)
	}
}

func TestSavedRetirementRefusesEachUnmetCondition(t *testing.T) {
	t.Parallel()
	on := func(prefix string, out string, err error) func(*savedFake) {
		return func(f *savedFake) {
			f.hook = func(args []string) (string, bool, error) {
				if strings.HasPrefix(strings.Join(args, " "), prefix) {
					return out, true, err
				}
				return "", false, nil
			}
		}
	}
	cases := []struct {
		name   string
		change func(*RetireOptions, *retireEntryPorts, *savedFake)
		want   string
	}{
		{"remote unreadable", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", errSavedBoom }
		}, "is not proven saved"},
		{"no remote branch", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", nil }
		}, "origin has no branch topic; name a remote branch that contains it with --contained-in"},
		{"fetch fails", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) { on("fetch", "", errSavedBoom)(f) }, "cannot fetch origin/topic"},
		{"fetched ref unresolvable", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) { on("rev-parse", "", errSavedBoom)(f) }, "cannot resolve the fetched origin/topic"},
		{"force-push between observation and fetch", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) {
			f.fetched = strings.Repeat("d", 40)
		}, "moved while it was fetched: observed bbbbbbbbbbbb, fetched dddddddddddd"},
		{"not an ancestor", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) { on("merge-base", "", errSavedBoom)(f) }, "is not contained in the freshly fetched origin/topic at bbbbbbbbbbbb; name a remote branch"},
		{"invalid contained-in", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake) { o.ContainedIn = "bad..name" }, "is not a valid branch name"},
		{"contained-in without the branch", func(o *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			o.ContainedIn = "gone"
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", nil }
		}, "origin has no branch gone"},
		{"owner", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.checkCustody = func(context.Context, string, string, ListResult) (retireCustodyFence, error) {
				return retireCustodyFence{}, errSavedBoom
			}
		}, "the owner condition is not met"},
		{"no remote owner check", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake) { o.RemoteOwnership = nil }, "authoritative remote owner check"},
		{"remote owner", func(o *RetireOptions, _ *retireEntryPorts, _ *savedFake) {
			o.RemoteOwnership = func(context.Context, string) error { return errSavedBoom }
		}, "remote owner check"},
		{"stash", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) {
			on("stash", "WIP on topic: abc\nOn other: x", nil)(f)
		}, "a stash entry was created on this branch"},
		{"stash on this branch by name", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) { on("stash", "On topic: mine", nil)(f) }, "a stash entry was created"},
		{"stash list fails", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) { on("stash", "", errSavedBoom)(f) }, "cannot list stash entries"},
		{"branch held by another worktree", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) {
			on("worktree", "worktree /elsewhere\x00HEAD a\x00branch refs/heads/topic\x00\x00", nil)(f)
		}, "branch topic is also checked out at /elsewhere"},
		{"worktree list fails", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) { on("worktree", "", errSavedBoom)(f) }, "cannot list worktrees"},
		{"tracked change", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) { on("diff", "a.go\x00b.go\x00", nil)(f) }, "tracked changes: a.go, b.go"},
		{"hidden change", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) {
			on("ls-files -v", "H a.go\x00h hidden.go\x00", nil)(f)
		}, "assume-unchanged or skip-worktree) for: hidden.go"},
		{"populated submodule", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) {
			on("submodule", "-0000 gone\n 1111 sub (heads/main)\n", nil)(f)
		}, "populated submodule: 1111 sub (heads/main)"},
		{"untracked file", func(_ *RetireOptions, _ *retireEntryPorts, f *savedFake) {
			on("ls-files --others --exclude-standard", "z.txt\x00a.txt\x00", nil)(f)
		}, "outside the cache directories: a.txt, z.txt"},
		{"seal fails", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.saved.sealWorkLog = func(string, string, string, string) error { return errSavedBoom }
		}, "the work log cannot be sealed"},
		{"removal fails", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.saved.removeLocal = func(context.Context, *cleanupTaskHandle, ListResult, *RetireResult, func(string) error, string) error {
				return errSavedBoom
			}
		}, "injected saved failure"},
		{"receipt write fails", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.saved.writeReport = func(RetireResult) error { return errSavedBoom }
		}, "injected saved failure"},
		{"pin fails", func(o *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			o.ContainedIn = "top"
			p.saved.publishPin = func(context.Context, *RetireResult) error { return errSavedBoom }
		}, "injected saved failure"},
		{"no checkout", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.inventory = func(context.Context, ListOptions) (ListOutcome, error) { return ListOutcome{}, nil }
		}, "has no checkout; a saved retirement does not resume"},
		{"nothing selected", func(o *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			o.Apply = false
			p.inventory = func(context.Context, ListOptions) (ListOutcome, error) { return ListOutcome{}, nil }
		}, "exactly one managed repository"},
		{"inventory", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.inventory = func(context.Context, ListOptions) (ListOutcome, error) { return ListOutcome{}, errSavedBoom }
		}, "injected saved failure"},
		{"root", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.absoluteRoot = func(string) (string, error) { return "", errSavedBoom }
		}, "injected saved failure"},
		{"home", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.resolve = func(string) (wbhome.Resolution, error) { return wbhome.Resolution{}, errSavedBoom }
		}, "injected saved failure"},
		{"task lock", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.acquireTask = func(string, string) (*cleanupTaskHandle, error) { return nil, errSavedBoom }
		}, "acquire retirement task lock"},
		{"task validation", func(_ *RetireOptions, p *retireEntryPorts, _ *savedFake) {
			p.validateTask = func(*cleanupTaskHandle) error { return errSavedBoom }
		}, "injected saved failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			options, ports, fake, rec := retireSavedFixture(t)
			tc.change(&options, &ports, fake)
			_, err := retireWithEntryPorts(context.Background(), options, ports)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if strings.Contains(tc.want, "work log") || strings.Contains(tc.name, "fails") && tc.name != "seal fails" {
				return
			}
			for _, step := range rec.order {
				if step == "remove" {
					t.Fatalf("a refused retirement removed the checkout: %v", rec.order)
				}
			}
		})
	}
}

func TestSavedCleanProofRefusesAnythingTheRemovalCouldLose(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, dir := range []string{"node_modules", "pkg/dist", "kept/node_modules"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "coverage"), []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(answers map[string]string) func(context.Context, string, ...string) (string, error) {
		return func(_ context.Context, _ string, args ...string) (string, error) {
			key := strings.Join(args, " ")
			if out, ok := answers[key]; ok {
				if out == "fail" {
					return "", errSavedBoom
				}
				return out, nil
			}
			return "", nil
		}
	}
	const ignored = "ls-files --others --ignored --exclude-standard --directory -z"
	if err := retireSavedCleanProof(context.Background(), run(map[string]string{
		ignored: "node_modules/\x00pkg/dist/f.js\x00.wb/\x00.worktree.md\x00.wb-worklog/e.json\x00",
		"ls-files --others --ignored --exclude-standard -z -- .wb/": ".wb/local/state\x00",
	}), root); err != nil {
		t.Fatalf("caches and WB metadata = %v", err)
	}
	for name, tc := range map[string]struct {
		answers map[string]string
		want    string
	}{
		"leading whitespace is kept": {map[string]string{
			ignored: " local/\x00", "ls-files --others --ignored --exclude-standard -z --  local/": " local/notes.txt\x00",
		}, "outside the cache directories:  local/notes.txt"},
		"ignored file": {map[string]string{ignored: ".env\x00"}, "outside the cache directories: .env"},
		"nested repository inside an ignored directory": {map[string]string{
			ignored: "vendor/\x00", "ls-files --others --ignored --exclude-standard -z -- vendor/": "vendor/repo/\x00",
		}, "outside the cache directories: vendor/repo/"},
		"file named like a cache":  {map[string]string{ignored: "coverage\x00"}, "coverage is named like a cache directory but is not a real directory"},
		"cache root that vanished": {map[string]string{ignored: "absent/node_modules/f\x00"}, "absent/node_modules is named like a cache directory"},
		"tracked file in a cache":  {map[string]string{ignored: "kept/node_modules/gen.js\x00", "ls-files -z -- kept/node_modules": "kept/node_modules/manifest.json\x00"}, "kept/node_modules holds tracked files: kept/node_modules/manifest.json"},
		"diff fails":               {map[string]string{"diff --name-only -z HEAD --": "fail"}, "cannot inspect the checkout"},
		"flags fail":               {map[string]string{"ls-files -v -z": "fail"}, "cannot inspect the checkout"},
		"submodule fails":          {map[string]string{"submodule status": "fail"}, "cannot inspect submodules"},
		"untracked fails":          {map[string]string{"ls-files --others --exclude-standard -z": "fail"}, "cannot inspect the checkout"},
		"ignored fails":            {map[string]string{ignored: "fail"}, "cannot inspect the checkout"},
		"expansion fails":          {map[string]string{ignored: "vendor/\x00", "ls-files --others --ignored --exclude-standard -z -- vendor/": "fail"}, "cannot inspect the checkout"},
		"tracked listing fails":    {map[string]string{ignored: "node_modules/\x00", "ls-files -z -- node_modules": "fail"}, "cannot inspect the checkout"},
		"skip-worktree":            {map[string]string{"ls-files -v -z": "S sparse.go\x00"}, "for: sparse.go"},
		"uninitialized submodule is fine but a nested one is not": {map[string]string{"submodule status": "-0 a\n+1 b (x)\n"}, "populated submodule: +1 b (x)"},
	} {
		err := retireSavedCleanProof(context.Background(), run(tc.answers), root)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestSavedProductionPortsAreWired(t *testing.T) {
	t.Parallel()
	ports := productionRetireSavedPorts()
	for name, set := range map[string]bool{"list": ports.listFiles != nil, "terminal": ports.readTerminal != nil, "seal": ports.sealWorkLog != nil,
		"pin": ports.publishPin != nil, "remove": ports.removeLocal != nil, "report": ports.writeReport != nil} {
		if !set {
			t.Fatalf("%s port is unset", name)
		}
	}
	result := RetireResult{Canonical: filepath.Join(t.TempDir(), "absent"), Preserve: "saved", RetiredRef: "retired/20261129-t-aaaaaaaaaaaa", SourceSHA: strings.Repeat("a", 40)}
	if err := ports.publishPin(context.Background(), &result); err == nil {
		t.Fatal("pin publish against a missing repository succeeded")
	}
}

func TestNormalizeRetireOptionsKeepsSavedExclusive(t *testing.T) {
	t.Parallel()
	for name, options := range map[string]RetireOptions{
		"external preserve saved":    {Task: "t", Preserve: "saved"},
		"saved with preserve":        {Task: "t", Saved: true, Preserve: "tag"},
		"contained-in with preserve": {Task: "t", Saved: true, ContainedIn: "top", Preserve: "branch"},
		"contained-in without saved": {Task: "t", ContainedIn: "top"},
	} {
		if _, err := normalizeRetireOptions(options); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	if _, err := normalizeRetireOptions(RetireOptions{Task: "t", Preserve: "saved"}); err == nil || err.Error() != "--preserve saved is not an option: use --saved to retire a checkout whose work is saved remotely" {
		t.Fatalf("external preserve saved = %v", err)
	}
	got, err := normalizeRetireOptions(RetireOptions{Task: "t", Saved: true, ContainedIn: "top"})
	if err != nil || !got.Saved || got.ContainedIn != "top" {
		t.Fatalf("contained-in = %+v, %v", got, err)
	}
}

func TestCleanNamesTheSavedRetirementCommandWhenTheHeadIsOnOrigin(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	base := ListResult{Task: "stack", Repository: "acme/app", Branch: "lane", HeadSHA: sha, RemoteHeadSHA: sha, Clean: true,
		OpenPullRequest: &PullRequest{URL: "https://example.test/pr/1"}}
	want := "wb worktree retire stack --filter acme/app --saved --apply"
	open := classifyForGC(base, GCOptions{SessionFreshness: DisableSessionFreshness}, time.Now())
	if open.Class != GCClassOpenPR || open.Eligible || open.SanctionedCommand != want || !strings.Contains(open.Reason, "its head is saved on origin/lane") {
		t.Fatalf("open pull request row = %+v", open)
	}
	unmerged := base
	unmerged.OpenPullRequest = nil
	if row := classifyForGC(unmerged, GCOptions{SessionFreshness: DisableSessionFreshness}, time.Now()); row.Class != GCClassUnmerged || row.Eligible || row.SanctionedCommand != want {
		t.Fatalf("unmerged row = %+v", row)
	}
	for name, mutate := range map[string]func(*ListResult){
		"head ahead of origin": func(r *ListResult) { r.RemoteHeadSHA = strings.Repeat("b", 40) },
		"no remote branch":     func(r *ListResult) { r.RemoteHeadSHA = "" },
	} {
		other := unmerged
		mutate(&other)
		if got := classifyForGC(other, GCOptions{SessionFreshness: DisableSessionFreshness}, time.Now()); strings.Contains(got.SanctionedCommand, "--saved") {
			t.Fatalf("%s: offered %q", name, got.SanctionedCommand)
		}
	}
}

func TestSavedRetirementReadsCheckoutPathsWithNewlinesFromNULOutput(t *testing.T) {
	t.Parallel()
	options, ports, fake, rec := retireSavedFixture(t)
	outcome, _ := ports.inventory(context.Background(), ListOptions{})
	outcome.Results[0].WorktreeDir += "\nsecond-line"
	ports.inventory = func(context.Context, ListOptions) (ListOutcome, error) { return outcome, nil }
	fake.hook = func(args []string) (string, bool, error) {
		if args[0] == "worktree" {
			return "worktree " + outcome.Results[0].WorktreeDir + "\x00HEAD a\x00branch refs/heads/topic\x00\x00", true, nil
		}
		return "", false, nil
	}
	if _, err := retireWithEntryPorts(context.Background(), options, ports); err != nil || len(rec.order) == 0 {
		t.Fatalf("own checkout path with a newline was refused: %v", err)
	}
}

// keepRemoteFixture is a saved fixture whose head equals origin/topic.
func keepRemoteFixture(t *testing.T) (RetireOptions, retireEntryPorts, *savedFake, *savedRecorder) {
	t.Helper()
	options, ports, fake, rec := retireSavedFixture(t)
	options.Saved, options.KeepRemote, options.Reason = false, true, "  PR closed on purpose; branch kept as a reference  "
	head := strings.Repeat("a", 40)
	fake.fetched = head
	ports.remoteSHA = func(context.Context, string, string, string) (string, error) { return head, nil }
	return options, ports, fake, rec
}

func TestKeepRemoteRetirementSealsTheReasonAndNeverTouchesTheRemote(t *testing.T) {
	t.Parallel()
	options, ports, fake, rec := keepRemoteFixture(t)
	fake.hook = func(args []string) (string, bool, error) {
		if args[0] == "push" {
			t.Errorf("keep-remote retirement pushed: %v", args)
		}
		return "", false, nil
	}
	result, err := retireWithEntryPorts(context.Background(), options, ports)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "PR closed on purpose; branch kept as a reference"
	if got := strings.Join(rec.order, ","); got != "seal,remove,report" || rec.reason != reason {
		t.Fatalf("order = %s, sealed reason = %q", got, rec.reason)
	}
	if result.Phase != "complete" || result.Preserve != "saved" || result.Reason != reason || result.SavedProofRef != "refs/heads/topic" ||
		result.SavedProofSHA != strings.Repeat("a", 40) || result.PinTagRef != "" || len(rec.reports) != 1 || rec.reports[0].Reason != reason {
		t.Fatalf("receipt = %+v", result)
	}
	options.Apply = false
	rec.order = nil
	if planned, err := retireWithEntryPorts(context.Background(), options, ports); err != nil || planned.Phase != "planned" || len(rec.order) != 0 {
		t.Fatalf("plan = %+v, %v, %v", planned, err, rec.order)
	}
}

func TestKeepRemoteRetirementRefusesUnlessTheCleanHeadEqualsOrigin(t *testing.T) {
	t.Parallel()
	on := func(prefix, out string, err error) func(*savedFake) {
		return func(f *savedFake) {
			f.hook = func(args []string) (string, bool, error) {
				return out, strings.HasPrefix(strings.Join(args, " "), prefix), err
			}
		}
	}
	for name, tc := range map[string]struct {
		change func(*retireEntryPorts, *savedFake)
		want   string
	}{
		"dirty": {func(_ *retireEntryPorts, f *savedFake) { on("diff", "a.go\x00", nil)(f) }, "the checkout has tracked changes: a.go"},
		"untracked": {func(_ *retireEntryPorts, f *savedFake) {
			on("ls-files --others --exclude-standard", "notes.txt\x00", nil)(f)
		}, "outside the cache directories: notes.txt"},
		"head ahead of origin": {func(p *retireEntryPorts, f *savedFake) {
			on("merge-base", "", errSavedBoom)(f)
			f.fetched = strings.Repeat("b", 40)
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return strings.Repeat("b", 40), nil }
		}, "head aaaaaaaaaaaa is not contained in the freshly fetched origin/topic at bbbbbbbbbbbb; push the branch first"},
		"head behind origin": {func(p *retireEntryPorts, f *savedFake) {
			f.fetched = strings.Repeat("b", 40)
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return strings.Repeat("b", 40), nil }
		}, "head aaaaaaaaaaaa is behind the freshly fetched origin/topic at bbbbbbbbbbbb; --keep-remote needs the head to equal it"},
		"origin branch missing": {func(p *retireEntryPorts, _ *savedFake) {
			p.remoteSHA = func(context.Context, string, string, string) (string, error) { return "", nil }
		}, "origin has no branch topic; push the branch first"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options, ports, fake, rec := keepRemoteFixture(t)
			tc.change(&ports, fake)
			_, err := retireWithEntryPorts(context.Background(), options, ports)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.HasPrefix(err.Error(), savedRefusalPrefix) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if len(rec.order) != 0 {
				t.Fatalf("a refused keep-remote retirement acted: %v", rec.order)
			}
		})
	}
}

func TestNormalizeRetireOptionsRequiresAOneLineReasonForKeepRemote(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		options RetireOptions
		want    string
	}{
		"no reason":         {RetireOptions{Task: "t", KeepRemote: true, Reason: "  "}, "--reason is required with --keep-remote"},
		"multi-line reason": {RetireOptions{Task: "t", KeepRemote: true, Reason: "a\nb"}, "--reason is required with --keep-remote"},
		"overlong reason":   {RetireOptions{Task: "t", KeepRemote: true, Reason: strings.Repeat("r", 501)}, "at most 500 characters"},
		"with contained-in": {RetireOptions{Task: "t", KeepRemote: true, Reason: "r", ContainedIn: "top"}, "cannot be combined with --contained-in"},
		"with preserve":     {RetireOptions{Task: "t", KeepRemote: true, Reason: "r", Preserve: "tag"}, "cannot be combined with --preserve"},
		"reason without it": {RetireOptions{Task: "t", Saved: true, Reason: "r"}, "--reason is valid only with --keep-remote"},
	} {
		if _, err := normalizeRetireOptions(tc.options); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v, want %q", name, err, tc.want)
		}
	}
	got, err := normalizeRetireOptions(RetireOptions{Task: "t", KeepRemote: true, Reason: " kept "})
	if err != nil || !got.Saved || got.Reason != "kept" {
		t.Fatalf("keep-remote = %+v, %v", got, err)
	}
}
