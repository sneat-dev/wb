package cmdworktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/worktrees"
	"github.com/spf13/cobra"
)

func discardRuntime(filter string) shared.Runtime {
	return shared.Runtime{
		Flags:     func() shared.Flags { return shared.Flags{ProjectsRoot: "projects", Filter: filter} },
		ExitError: func(code int, message string) error { return fmt.Errorf("coded %d: %s", code, message) },
	}
}

type discardCall struct {
	options    worktrees.DiscardOptions
	ran        bool
	released   string
	ownership  bool
	announced  string
	releaseErr error
	ownerErr   error
	machineErr error
}

func discardDeps(call *discardCall, outcome worktrees.DiscardOutcome, runErr error) RetireDependencies {
	return RetireDependencies{Discard: DiscardDependencies{
		Run: func(_ context.Context, options worktrees.DiscardOptions) (worktrees.DiscardOutcome, error) {
			call.options, call.ran = options, true
			if options.Announce != nil {
				var out bytes.Buffer
				command := &cobra.Command{}
				command.SetOut(&out)
				if err := options.Announce(outcome); err != nil {
					return outcome, err
				}
				call.announced = "announced"
			}
			return outcome, runErr
		},
		Admit: func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error) {
			return worktrees.AgentIdentity{WBSessionID: "wbs-1", Model: "m", Runtime: "rt", AgentID: "a"}, func() {}, nil
		},
		CheckOwnership: func(context.Context, string, string) (string, error) {
			call.ownership = true
			return "me/host@t", call.ownerErr
		},
		Release: func(_ *cobra.Command, _, _, generation string) error {
			call.released = generation
			return call.releaseErr
		},
		Machine: func() (string, error) { return "host", call.machineErr },
	}}
}

func runDiscardCLI(t *testing.T, runtime shared.Runtime, deps RetireDependencies, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := retirementExecute(NewRetire(runtime, deps), args, &out, io.Discard)
	return out.String(), err
}

func TestRetireDiscardRefusesUsageErrorsWithExitTwo(t *testing.T) {
	t.Parallel()
	values := map[string]string{"preserve": "branch", "contained-in": "top", "absorbed-by": "5", "superseded-by": "r.json",
		"base": "main", "older-than": "1h", "report-dir": "d", "message": "m", "repo": "acme/app", "peer-evidence": "p",
		"require-host": "h", "merge-receipt": "r", "parallel": "2", "workers": "2"}
	cases := map[string][]string{
		"confirm mismatch":         {"lane", "--discard", "--confirm", "lan"},
		"confirm missing":          {"lane", "--discard"},
		"two tasks":                {"lane", "other", "--discard", "--confirm", "lane"},
		"confirm without":          {"lane", "--confirm", "lane"},
		"keep-tag without":         {"lane", "--keep-tag"},
		"keep-tag=false without":   {"lane", "--keep-tag=false"},
		"plan without":             {"lane", "--plan", "abc"},
		"apply without a plan":     {"lane", "--discard", "--confirm", "lane", "--apply"},
		"apply with an empty plan": {"lane", "--discard", "--confirm", "lane", "--apply", "--plan="},
		"plan without apply":       {"lane", "--discard", "--confirm", "lane", "--plan", "abc"},
		"discard with no tasks":    {"--discard", "--confirm", "lane"},
	}
	for _, name := range discardIncompatibleFlags {
		flag := "--" + name
		if value, ok := values[name]; ok {
			flag += "=" + value
		}
		cases["with --"+name] = []string{"lane", "--discard", "--confirm", "lane", flag}
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var call discardCall
			_, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{}, nil), args...)
			if err == nil || (!strings.HasPrefix(err.Error(), "coded 2: ") && name != "discard with no tasks") || call.ran {
				t.Fatalf("args %q: err = %v, ran %+v", args, err, call.options)
			}
		})
	}
	var call discardCall
	if _, err := runDiscardCLI(t, discardRuntime("acme"), discardDeps(&call, worktrees.DiscardOutcome{}, nil), "lane", "--discard", "--confirm", "lane"); err == nil || !strings.Contains(err.Error(), "coded 2: --discard deletes the task in every repository it holds; --filter") {
		t.Fatalf("--filter err = %v", err)
	}
	if _, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{}, nil), "lane", "--discard", "--confirm", "lane", "--format", "yaml"); err == nil || call.ran {
		t.Fatalf("bad format err = %v", err)
	}
}

func TestRetireDiscardSeesAnInheritedFilterGivenEmpty(t *testing.T) {
	t.Parallel()
	root := &cobra.Command{Use: "wb"}
	root.PersistentFlags().String("filter", "", "")
	var call discardCall
	root.AddCommand(NewRetire(discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{}, nil)))
	root.SetArgs([]string{"retire", "lane", "--discard", "--confirm", "lane", "--filter="})
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--filter cannot narrow it") || call.ran {
		t.Fatalf("err = %v, ran %t", err, call.ran)
	}
}

func discardEvidenceFixture() []worktrees.DiscardEvidence {
	return []worktrees.DiscardEvidence{{
		Repository: "acme/app", Worktree: "/w/app", Branch: "lane", Base: "main", HeadSHA: "abc", BaseSHA: "def",
		UnmergedCommits: 2, Containment: "not contained", DirtyCount: 3, DirtyFiles: []string{"a.go", "b.go"},
		IgnoredCount: 1, IgnoredFiles: []string{".env"}, RemoteURL: "/r/acme/app.git", RemoteSHA: "abc",
		WorkLogClaim: "claim-1", LockNote: "a task lock is present", TagRef: "refs/tags/retired/20261220-lane-abc", OpenPullRequests: []int{4, 5},
	}, {
		Repository: "acme/lib", Worktree: "/w/lib", Base: "main", HeadSHA: "123", Containment: "unknown: origin/main does not exist",
		TagRef: "refs/tags/retired/20261219-lane-123", TagPushed: true,
	}, {
		Repository: "acme/gone", Worktree: "/w/gone", Branch: "lane", Base: "main", HeadSHA: "789", Containment: "contained",
		CheckoutGone: true, LocalBranchSHA: "789", RemoteURL: "/r/acme/gone.git",
	}}
}

func TestRetireDiscardPrintsTheEvidenceAndPlanOfADryRun(t *testing.T) {
	t.Parallel()
	outcome := worktrees.DiscardOutcome{Task: "lane", Reason: worktrees.DiscardReason, Plan: "feedc0de", Repositories: discardEvidenceFixture()}
	var call discardCall
	out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, outcome, nil), "lane", "--discard", "--confirm", "lane", "--keep-tag")
	if err != nil || call.options.Task != "lane" || call.options.ProjectsRoot != "projects" || !call.options.KeepTag || call.options.Apply || call.ownership || call.released != "" {
		t.Fatalf("dry run err = %v, call %+v", err, call)
	}
	for _, want := range []string{
		"would discard task lane (discarded by founder decision)\n",
		"acme/app /w/app\n  branch lane at abc\n  commits not in origin/main (def): 2\n  squash containment in origin/main: not contained\n",
		"  dirty files: 3 (a.go, b.go, and 1 more)\n  ignored files: 1 (.env)\n  remote: /r/acme/app.git\n",
		"  remote branch: origin/lane at abc (deleted under an exact lease on this SHA)\n  open pull requests: #4, #5\n",
		"  Work Log claim: claim-1\n  note: a task lock is present\n  retired tag: refs/tags/retired/20261220-lane-abc (will push)\n",
		"acme/lib /w/lib\n  branch (detached) at 123\n  squash containment in origin/main: unknown: origin/main does not exist\n  dirty files: 0\n  ignored files: 0\n  retired tag: refs/tags/retired/20261219-lane-123 (already pushed)\n",
		"acme/gone /w/gone\n  branch lane at 789\n  checkout already removed by an interrupted discard; local branch: 789\n  squash containment in origin/main: contained\n  remote: /r/acme/gone.git\n  remote branch: origin/lane does not exist\n",
		"plan: feedc0de\nto discard, run: wb worktree retire lane --discard --confirm lane --keep-tag --plan feedc0de --apply\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output lacks %q:\n%s", want, out)
		}
	}
}

func TestRetireDiscardApplyAnnouncesBindsTheActorAndReleasesTheObservedClaim(t *testing.T) {
	t.Parallel()
	evidence := discardEvidenceFixture()[0]
	evidence.RemoteDeleted, evidence.WorktreeGone, evidence.BranchDeleted, evidence.Sealed = true, true, true, true
	evidence.AuditPath, evidence.TagPushed = "/h/audit.json", true
	outcome := worktrees.DiscardOutcome{Task: "lane", Reason: worktrees.DiscardReason, Applied: true, Completed: true,
		Repositories: []worktrees.DiscardEvidence{evidence}, ReportPath: "/h/report.json"}
	var call discardCall
	out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, outcome, nil), "lane", "--discard", "--confirm", "lane", "--plan", "feedc0de", "--apply")
	if err != nil || !call.options.Apply || call.options.Plan != "feedc0de" || !call.ownership || call.released != "me/host@t" || call.announced == "" {
		t.Fatalf("apply err = %v, call %+v", err, call)
	}
	if actor := call.options.Actor; actor.Session != "wbs-1" || actor.Machine != "host" || actor.Model != "m" || actor.Runtime != "rt" || actor.AgentID != "a" {
		t.Fatalf("actor = %+v", actor)
	}
	for _, want := range []string{
		"discarding task lane (discarded by founder decision)\nacme/app /w/app\n",
		"discarded task lane (discarded by founder decision)\n",
		"acme/app: remote branch deleted: true, checkout removed: true, local branch deleted: true, Work Log sealed: true\n  audit: /h/audit.json\n  retired tag: refs/tags/retired/20261220-lane-abc\nreport: /h/report.json\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("apply output lacks %q:\n%s", want, out)
		}
	}
}

func TestRetireDiscardApplyReportsWhatItCouldNotFinish(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		outcome worktrees.DiscardOutcome
		runErr  error
		adjust  func(*discardCall)
		want    string
		exact   string
	}{
		"already discarded": {worktrees.DiscardOutcome{Task: "lane", AlreadyDiscarded: true}, nil, nil, "", "task lane was already discarded"},
		"release refused": {worktrees.DiscardOutcome{Task: "lane", Applied: true, Completed: true}, nil, func(c *discardCall) { c.releaseErr = errors.New("claim changed") },
			"coded 1: task lane was discarded, but its remote claim was not released: claim changed", "discarded task lane"},
		"stopped part-way": {worktrees.DiscardOutcome{Task: "lane", Applied: true, Repositories: []worktrees.DiscardEvidence{{Repository: "acme/app", RemoteDeleted: true}}}, errors.New("checkout busy"), nil,
			"checkout busy", "discard of task lane stopped part-way (checkout busy); dry-run again"},
		"plan changed": {worktrees.DiscardOutcome{Task: "lane", Repositories: discardEvidenceFixture()[:1]}, &worktrees.DiscardPlanError{Task: "lane", Want: "a", Got: "b"}, nil,
			"coded 2: the evidence for task lane changed since the dry run", "refused to discard task lane"},
		"refused": {worktrees.DiscardOutcome{Task: "lane", Repositories: []worktrees.DiscardEvidence{{Repository: "acme/app", Refusal: "open pull request"}}}, &worktrees.DiscardRefusedError{Task: "lane", Refusals: []string{"acme/app: open pull request"}}, nil,
			"coded 1: task lane cannot be discarded", "  refused: open pull request\n"},
		"not found": {worktrees.DiscardOutcome{Task: "lane"}, errors.New("not found"), nil, "not found", ""},
		"ownership": {worktrees.DiscardOutcome{}, nil, func(c *discardCall) { c.ownerErr = errors.New("held by vm/host") },
			"coded 1: refuse to discard task lane: held by vm/host", ""},
		"machine": {worktrees.DiscardOutcome{}, nil, func(c *discardCall) { c.machineErr = errors.New("no hostname") }, "name this machine", ""},
	} {
		var call discardCall
		if test.adjust != nil {
			test.adjust(&call)
		}
		out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, test.outcome, test.runErr), "lane", "--discard", "--confirm", "lane", "--plan", "p", "--apply")
		if (test.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), test.want)) || !strings.Contains(out, test.exact) {
			t.Errorf("%s: err = %v, out %q", name, err, out)
		}
		if name == "already discarded" && call.released != "" {
			t.Errorf("an already discarded task released its claim")
		}
	}
}

func TestRetireDiscardPrintsJSONWithoutAnnouncing(t *testing.T) {
	t.Parallel()
	var call discardCall
	outcome := worktrees.DiscardOutcome{Task: "lane", Applied: true, Completed: true}
	out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, outcome, nil), "lane", "--discard", "--confirm", "lane", "--plan", "p", "--apply", "--json")
	if err != nil || call.options.Announce != nil || !strings.Contains(out, `"completed": true`) {
		t.Fatalf("json err = %v, out %s", err, out)
	}
}

func TestRetireDiscardRefusesWhenAdmissionFails(t *testing.T) {
	t.Parallel()
	var call discardCall
	deps := discardDeps(&call, worktrees.DiscardOutcome{}, nil)
	deps.Discard.Admit = func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error) {
		return worktrees.AgentIdentity{}, nil, errors.New("not admitted")
	}
	if _, err := runDiscardCLI(t, discardRuntime(""), deps, "lane", "--discard", "--confirm", "lane"); err == nil || err.Error() != "not admitted" || call.ran {
		t.Fatalf("err = %v", err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestRetireDiscardStopsWhenTheOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		outcome worktrees.DiscardOutcome
		args    []string
	}{
		"dry run":           {worktrees.DiscardOutcome{Task: "lane"}, nil},
		"dry run evidence":  {worktrees.DiscardOutcome{Task: "lane", Repositories: discardEvidenceFixture()}, nil},
		"already discarded": {worktrees.DiscardOutcome{Task: "lane", AlreadyDiscarded: true}, nil},
		"applied":           {worktrees.DiscardOutcome{Task: "lane", Applied: true, Completed: true}, []string{"--plan", "p", "--apply"}},
		"announced":         {worktrees.DiscardOutcome{Task: "lane"}, []string{"--plan", "p", "--apply"}},
	} {
		var call discardCall
		command := NewRetire(discardRuntime(""), discardDeps(&call, test.outcome, nil))
		command.SetArgs(append([]string{"lane", "--discard", "--confirm", "lane"}, test.args...))
		command.SetOut(failingWriter{})
		command.SetErr(io.Discard)
		command.SilenceErrors, command.SilenceUsage = true, true
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "closed") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestDefaultDiscardMachineNamesThisHost(t *testing.T) {
	t.Parallel()
	if name, err := DefaultDiscardMachine(); err != nil || name == "" {
		t.Fatalf("machine = %q, %v", name, err)
	}
}

func TestRetireDiscardDryRunSaysWhenOnlyTheCompletionRecordIsMissing(t *testing.T) {
	t.Parallel()
	var call discardCall
	outcome := worktrees.DiscardOutcome{Task: "lane", Reason: worktrees.DiscardReason, Plan: "e3b0c442", Finishing: true}
	out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, outcome, nil), "lane", "--discard", "--confirm", "lane")
	want := "every repository was already discarded and sealed; only the completion record is missing\nplan: e3b0c442\nto discard, run: wb worktree retire lane --discard --confirm lane --plan e3b0c442 --apply\n"
	if err != nil || !strings.HasSuffix(out, want) {
		t.Fatalf("dry run = %q, %v", out, err)
	}
	command := NewRetire(discardRuntime(""), discardDeps(&call, outcome, nil))
	command.SetArgs([]string{"lane", "--discard", "--confirm", "lane"})
	command.SetOut(&lineFailingWriter{fail: "every repository"})
	command.SetErr(io.Discard)
	command.SilenceErrors, command.SilenceUsage = true, true
	if err := command.Execute(); err == nil {
		t.Fatal("a failed write of the finishing line was ignored")
	}
}

// lineFailingWriter fails only the write that contains fail.
type lineFailingWriter struct{ fail string }

func (writer *lineFailingWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), writer.fail) {
		return 0, errors.New("closed")
	}
	return len(p), nil
}
