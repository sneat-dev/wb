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
	options  worktrees.DiscardOptions
	released bool
}

func discardDeps(call *discardCall, outcome worktrees.DiscardOutcome, runErr error, leak bool) RetireDependencies {
	return RetireDependencies{Discard: DiscardDependencies{
		Run: func(_ context.Context, options worktrees.DiscardOptions) (worktrees.DiscardOutcome, error) {
			call.options = options
			return outcome, runErr
		},
		Admit: func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error) {
			return worktrees.AgentIdentity{}, func() {}, nil
		},
		Release: func(*cobra.Command, string, string) bool { call.released = true; return leak },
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
		"confirm mismatch":      {"lane", "--discard", "--confirm", "lan"},
		"confirm missing":       {"lane", "--discard"},
		"two tasks":             {"lane", "other", "--discard", "--confirm", "lane"},
		"confirm without":       {"lane", "--confirm", "lane"},
		"keep-tag without":      {"lane", "--keep-tag"},
		"discard with no tasks": {"--discard", "--confirm", "lane"},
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
			_, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{}, nil, false), args...)
			if err == nil || (!strings.HasPrefix(err.Error(), "coded 2: ") && name != "discard with no tasks") || call.options.Task != "" {
				t.Fatalf("args %q: err = %v, ran %+v", args, err, call.options)
			}
		})
	}
	var call discardCall
	if _, err := runDiscardCLI(t, discardRuntime("acme"), discardDeps(&call, worktrees.DiscardOutcome{}, nil, false), "lane", "--discard", "--confirm", "lane"); err == nil || !strings.Contains(err.Error(), "coded 2: --discard deletes the task in every repository it holds; --filter") {
		t.Fatalf("--filter err = %v", err)
	}
	if _, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{}, nil, false), "lane", "--discard", "--confirm", "lane", "--format", "yaml"); err == nil || call.options.Task != "" {
		t.Fatalf("bad format err = %v", err)
	}
}

func TestRetireDiscardPrintsTheEvidenceOfADryRun(t *testing.T) {
	t.Parallel()
	outcome := worktrees.DiscardOutcome{Task: "lane", Reason: worktrees.DiscardReason, Repositories: []worktrees.DiscardEvidence{{
		Repository: "acme/app", Worktree: "/w/app", Branch: "lane", Base: "main", HeadSHA: "abc", BaseSHA: "def",
		UnmergedCommits: 2, Containment: "not contained", DirtyCount: 3, DirtyFiles: []string{"a.go", "b.go"},
		RemoteSHA: "abc", OpenPullRequests: []int{4, 5}, TagRef: "refs/tags/retired/20261220-lane-abc", Refusal: "close them first",
	}, {
		Repository: "acme/lib", Worktree: "/w/lib", Base: "main", HeadSHA: "123", Containment: "unknown: origin/main does not exist",
		TagRef: "refs/tags/retired/20261219-lane-123", TagPushed: true,
	}, {
		Repository: "acme/web", Worktree: "/w/web", Branch: "lane", Base: "main", HeadSHA: "789", Containment: "contained", BaseSHA: "def",
	}, {
		Repository: "acme/old", Worktree: "/w/old", Branch: "lane", HeadSHA: "456", Refusal: "locked by PID 7",
	}, {
		Repository: "acme/gone", Worktree: "/w/gone", Resuming: true, WorktreeGone: true,
	}}}
	var call discardCall
	out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, outcome, nil, false), "lane", "--discard", "--confirm", "lane", "--keep-tag")
	if err != nil || call.options.Task != "lane" || call.options.ProjectsRoot != "projects" || !call.options.KeepTag || call.options.Apply || call.released {
		t.Fatalf("dry run err = %v, call %+v", err, call)
	}
	for _, want := range []string{
		"would discard task lane (discarded by founder decision); nothing is deleted without --apply\n",
		"acme/app /w/app\n  branch lane at abc\n  commits not in origin/main (def): 2\n  squash containment in origin/main: not contained\n",
		"  dirty files: 3 (a.go, b.go, and 1 more)\n",
		"  remote branch: origin/lane at abc (deleted under an exact lease on this SHA)\n  open pull requests: #4, #5\n",
		"  retired tag: refs/tags/retired/20261220-lane-abc (will push)\n  refused: close them first\n",
		"acme/lib /w/lib\n  branch (detached) at 123\n  squash containment in origin/main: unknown: origin/main does not exist\n  dirty files: 0\n  retired tag: refs/tags/retired/20261219-lane-123 (pushed)\n",
		"  remote branch: origin/lane does not exist\n  open pull requests: none\n",
		"acme/old /w/old\n  branch lane at 456\n  refused: locked by PID 7\n",
		"acme/gone /w/gone\n  resuming: the checkout is gone",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestRetireDiscardApplyReleasesTheClaimAndPrintsTheOutcome(t *testing.T) {
	t.Parallel()
	outcome := worktrees.DiscardOutcome{Task: "lane", Reason: worktrees.DiscardReason, Applied: true, ReportPath: "/r.json",
		Repositories: []worktrees.DiscardEvidence{{Repository: "acme/app", Worktree: "/w", Branch: "lane", HeadSHA: "abc", Containment: "contained",
			AuditPath: "/a.json", Applied: true, WorktreeGone: true, BranchDeleted: true, RemoteDeleted: true}}}
	var call discardCall
	out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, outcome, nil, false), "lane", "--discard", "--confirm=lane", "--apply")
	if err != nil || !call.options.Apply || !call.released {
		t.Fatalf("apply err = %v, call %+v", err, call)
	}
	for _, want := range []string{"discarded task lane (discarded by founder decision)\n", "  audit: /a.json\n",
		"  checkout removed: true, local branch deleted: true, remote branch deleted: true\n", "report: /r.json\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q:\n%s", want, out)
		}
	}
	if _, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, outcome, nil, true), "lane", "--discard", "--confirm=lane", "--apply"); err == nil || !strings.Contains(err.Error(), "remote claim release failed") {
		t.Fatalf("release leak err = %v", err)
	}
	out, err = runDiscardCLI(t, discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{Task: "lane", AlreadyDiscarded: true}, nil, false), "lane", "--discard", "--confirm=lane", "--apply")
	if err != nil || out != "task lane was already discarded: nothing is left to delete\n" {
		t.Fatalf("already discarded = %q, %v", out, err)
	}
}

func TestRetireDiscardReportsRefusalsAndFailures(t *testing.T) {
	t.Parallel()
	var call discardCall
	refused := &worktrees.DiscardRefusedError{Task: "lane", Refusals: []string{"acme/app: open pull request"}}
	if _, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{Task: "lane"}, refused, false), "lane", "--discard", "--confirm", "lane", "--apply"); err == nil || !strings.HasPrefix(err.Error(), "coded 1: task lane cannot be discarded") || call.released {
		t.Fatalf("refusal err = %v, released %t", err, call.released)
	}
	partial := worktrees.DiscardOutcome{Task: "lane", Repositories: []worktrees.DiscardEvidence{{Repository: "acme/app", Worktree: "/w", Branch: "lane", HeadSHA: "abc", Containment: "contained", WorktreeGone: true}}}
	out, err := runDiscardCLI(t, discardRuntime(""), discardDeps(&call, partial, errors.New("interrupted"), false), "lane", "--discard", "--confirm", "lane", "--apply")
	if err == nil || err.Error() != "interrupted" || !strings.Contains(out, "discard of task lane did not finish; rerun the same command to resume\n") ||
		!strings.Contains(out, "checkout removed: true, local branch deleted: false") {
		t.Fatalf("partial = %q, %v", out, err)
	}
	out, err = runDiscardCLI(t, discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{Task: "lane", Repositories: []worktrees.DiscardEvidence{}}, nil, false), "lane", "--discard", "--confirm", "lane", "--json")
	if err != nil || !strings.Contains(out, `"task": "lane"`) {
		t.Fatalf("json = %q, %v", out, err)
	}
	deps := discardDeps(&call, worktrees.DiscardOutcome{}, nil, false)
	deps.Discard.Admit = func(*cobra.Command, bool) (worktrees.AgentIdentity, func(), error) {
		return worktrees.AgentIdentity{}, nil, errors.New("not admitted")
	}
	if _, err := runDiscardCLI(t, discardRuntime(""), deps, "lane", "--discard", "--confirm", "lane", "--apply"); err == nil || err.Error() != "not admitted" {
		t.Fatalf("admission err = %v", err)
	}
}

func TestRetireDiscardStopsWhenTheOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	var call discardCall
	command := NewRetire(discardRuntime(""), discardDeps(&call, worktrees.DiscardOutcome{Task: "lane"}, nil, false))
	command.SetArgs([]string{"lane", "--discard", "--confirm", "lane"})
	command.SetOut(failingWriter{})
	command.SetErr(io.Discard)
	command.SilenceUsage, command.SilenceErrors = true, true
	if err := command.Execute(); err == nil {
		t.Fatal("a failed write was reported as success")
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }
