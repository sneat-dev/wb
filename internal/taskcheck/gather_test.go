package taskcheck

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/runlog"
	"github.com/sneat-dev/wb/internal/worktrees"
)

const (
	baseSHA = "1111111111111111111111111111111111111111"
	headSHA = "2222222222222222222222222222222222222222"
)

const gatherBrief = "## Acceptance criteria\n- It works.\n\n## Scope\n`b/`\n`a/go.sum`\n`a/*.go`\n\n## Checks\n`go test ./...`\n`go vet ./...`\n"

// fakeWorld answers Gather's effects from fields a test changes.
type fakeWorld struct {
	view      worktrees.WorkLogView
	viewErr   error
	worktrees []string
	listErr   error
	status    string
	missing   map[string]bool
	failing   map[string]error
	grep      string
	events    []runlog.Event
	eventsErr error
	tails     map[string]string
	gitCalls  [][]string
}

func exit(code int) *int { return &code }

func newWorld() *fakeWorld {
	prompt := "please fix the login"
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	return &fakeWorld{
		view: worktrees.WorkLogView{
			Worktree:       "/wt",
			Claim:          &worktrees.WorkLogClaimView{Task: "fix-login", Repository: "acme/app", BaseSHA: baseSHA, BriefDigest: digestOf(gatherBrief)},
			OriginalPrompt: &worktrees.OriginalPromptView{Body: prompt, SHA256: digestOf(prompt)},
			Brief:          &worktrees.BriefView{SHA256: digestOf(gatherBrief), Body: gatherBrief},
		},
		worktrees: []string{"/wt"},
		grep:      headSHA + ":a/zz.pb.go\x00",
		events: []runlog.Event{
			{Timestamp: at, OperationID: "op-old", State: "failed", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "test", "./..."}), HeadSHA: headSHA, ExitCode: exit(1)},
			{Timestamp: at.Add(time.Minute), OperationID: "op-test", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "test", "./..."}), HeadSHA: headSHA, ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-vet", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "vet", "./..."}), HeadSHA: headSHA, ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-lint", State: "succeeded", Kind: "golangci-lint", ArgsSHA256: runlog.ArgsDigest([]string{"golangci-lint", "run"}), HeadSHA: headSHA, ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-build", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "build"}), HeadSHA: headSHA, ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-elsewhere", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "vet", "./..."}), HeadSHA: baseSHA, ExitCode: exit(3)},
			{Timestamp: at, OperationID: "op-running", State: "running", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "vet", "./..."}), HeadSHA: headSHA},
		},
		tails: map[string]string{"op-test": "ok with secret-key-value\n", "op-old": "FAIL\n"},
	}
}

func (world *fakeWorld) deps() Deps {
	return Deps{
		Git: func(_ context.Context, dir string, args ...string) (string, error) {
			world.gitCalls = append(world.gitCalls, args)
			if dir != "/wt" {
				return "", errors.New("wrong directory " + dir)
			}
			if err := world.failing[args[0]]; err != nil {
				return "", err
			}
			switch args[0] {
			case "status":
				return world.status, nil
			case "rev-parse":
				revision := strings.TrimSuffix(args[3], "^{commit}")
				if world.missing[revision] {
					return "", errors.New("exit status 1")
				}
				if revision == "HEAD" {
					return headSHA + "\n", nil
				}
				return revision + "\n", nil
			case "grep":
				return world.grep, nil
			}
			if args[1] == "--name-only" {
				return "b/main.go\x00a/go.sum\x00a/zz.pb.go\x00", nil
			}
			if args[0] == "-c" && args[len(args)-3] == baseSHA && args[len(args)-2] == headSHA {
				return rawDiff, nil
			}
			return "", errors.New("unexpected git " + strings.Join(args, " "))
		},
		LoadWorkLog: func(_ context.Context, options worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error) {
			if !options.IncludeBriefBody || !options.IncludePromptBodies || options.Worktree != "/wt" {
				return worktrees.WorkLogView{}, errors.New("unexpected options")
			}
			return world.view, world.viewErr
		},
		TaskWorktrees: func(root, task string) ([]string, error) {
			return world.worktrees, world.listErr
		},
		ReadEvents: func(root string) ([]runlog.Event, error) { return world.events, world.eventsErr },
		ReadTail: func(root, argsSHA256, operationID string) (string, bool) {
			tail, ok := world.tails[operationID]
			return tail, ok
		},
	}
}

func gather(t *testing.T, world *fakeWorld, request Request) (Gathered, error) {
	t.Helper()
	if request.Dir == "" && request.Task == "" {
		request.Dir = "/wt"
	}
	return Gather(context.Background(), world.deps(), request)
}

func TestGatherBuildsTheInputsOfCleanFinishedWork(t *testing.T) {
	t.Parallel()
	world := newWorld()
	report := briefcheck.NewText("report.md", "done")
	gathered, err := gather(t, world, Request{Task: "fix-login", Report: &report, Secrets: []string{"secret-key-value", " "}})
	if err != nil || len(gathered.Findings) != 0 {
		t.Fatalf("findings %q, err %v", gathered.Findings, err)
	}
	inputs := gathered.Inputs
	if gathered.Worktree != "/wt" || inputs.Task != "fix-login" || inputs.Repository != "acme/app" || inputs.Base != baseSHA || inputs.Head != headSHA || inputs.Report != &report {
		t.Fatalf("identity = %+v", inputs)
	}
	if inputs.Brief.Text != gatherBrief || inputs.Brief.Path != "worktree-brief" || inputs.OriginalPrompt.Text != "please fix the login" || !reflect.DeepEqual(inputs.Criteria, []string{"It works."}) {
		t.Fatalf("brief = %+v prompt = %+v", inputs.Brief, inputs.OriginalPrompt)
	}
	if !strings.Contains(inputs.Diff.Text(), "[generated file a/zz.pb.go") {
		t.Fatalf("diff =\n%s", inputs.Diff.Text())
	}
	var labels []string
	for _, run := range inputs.Telemetry {
		labels = append(labels, run.Command+"|"+run.Kind+"|"+run.Tail)
	}
	want := []string{"go test ./...|go|ok with [redacted]\n", "go vet ./...|go|", "|go|", "|golangci-lint|"}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("telemetry = %q", labels)
	}
	if strings.Contains(inputs.TelemetryText(), "secret-key-value") {
		t.Fatal("a secret reached the telemetry")
	}
}

func TestGatherNamesEveryMechanicalFinding(t *testing.T) {
	t.Parallel()
	outside := newWorld()
	outside.view.Brief.Body = strings.Replace(gatherBrief, "`b/`", "`c/`", 1)
	failed := newWorld()
	failed.events = failed.events[:1]
	for name, test := range map[string]struct {
		world *fakeWorld
		want  []string
	}{
		"dirty tree":   {func() *fakeWorld { w := newWorld(); w.status = " M a.go\x00?? b.go\x00"; return w }(), []string{"dirty-tree: 2 uncommitted path(s); commit or remove them"}},
		"out of scope": {outside, []string{"out-of-scope: b/main.go"}},
		"failed and missing checks": {failed, []string{
			"check-failed: `go test ./...` exited 1 at the head",
			"check-missing: `go vet ./...` has no finished wb run at the head",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gathered, err := gather(t, test.world, Request{})
			if err != nil || !reflect.DeepEqual(gathered.Findings, test.want) {
				t.Fatalf("findings = %q, err %v", gathered.Findings, err)
			}
		})
	}
}

func TestGatherStopsAtAMissingCommit(t *testing.T) {
	t.Parallel()
	world := newWorld()
	world.missing = map[string]bool{"feedface": true, baseSHA: true}
	gathered, err := gather(t, world, Request{Head: "feedface"})
	want := []string{"head-missing: feedface is not a commit here", "base-missing: " + baseSHA + " is not a commit here"}
	if err != nil || !reflect.DeepEqual(gathered.Findings, want) || gathered.Inputs.Head != "" || gathered.Inputs.Task != "fix-login" {
		t.Fatalf("gathered = %+v, err %v", gathered, err)
	}
	for _, call := range world.gitCalls {
		if call[0] != "status" && call[0] != "rev-parse" {
			t.Fatalf("ran git %q after a missing commit", call)
		}
	}
}

func TestGatherChoosesTheVerifiedBriefElseTheOriginalPrompt(t *testing.T) {
	t.Parallel()
	promptOnly := newWorld()
	promptOnly.view.Brief, promptOnly.view.Claim.BriefDigest = nil, ""
	promptOnly.view.OriginalPrompt.Body = "## Acceptance criteria\n- It works.\n"
	promptOnly.view.OriginalPrompt.SHA256 = digestOf(promptOnly.view.OriginalPrompt.Body)
	gathered, err := gather(t, promptOnly, Request{})
	if err != nil || gathered.Inputs.Brief.Path != "original-prompt" || gathered.Inputs.Brief != *gathered.Inputs.OriginalPrompt || len(gathered.Findings) != 0 {
		t.Fatalf("gathered = %+v, err %v", gathered, err)
	}

	tampered := newWorld()
	tampered.view.Brief = nil
	tamperedPrompt := newWorld()
	tamperedPrompt.view.Brief, tamperedPrompt.view.Claim.BriefDigest = nil, ""
	tamperedPrompt.view.OriginalPrompt.Body = "edited"
	noPrompt := newWorld()
	noPrompt.view.Brief, noPrompt.view.Claim.BriefDigest, noPrompt.view.OriginalPrompt = nil, "", nil
	noCriteria := newWorld()
	noCriteria.view.Brief.Body = "Fix it.\n"
	for name, test := range map[string]struct {
		world *fakeWorld
		want  string
	}{
		"tampered brief archive": {tampered, "no-brief: the archived brief " + digestOf(gatherBrief) + " is missing or does not match its digest"},
		"tampered prompt":        {tamperedPrompt, "no-brief: the worktree recorded neither a brief nor an intact original prompt"},
		"nothing recorded":       {noPrompt, "no-brief: the worktree recorded neither a brief nor an intact original prompt"},
		"brief without criteria": {noCriteria, "no-criteria: the brief has no Acceptance criteria section with items"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gathered, err := gather(t, test.world, Request{})
			if err != nil || len(gathered.Findings) == 0 || gathered.Findings[0] != test.want {
				t.Fatalf("findings = %q, err %v", gathered.Findings, err)
			}
		})
	}
}

func TestGatherRefusesAWorktreeItCannotIdentify(t *testing.T) {
	t.Parallel()
	none := newWorld()
	none.worktrees = nil
	two := newWorld()
	two.worktrees = []string{"/wt", "/wt2"}
	unreadable := newWorld()
	unreadable.viewErr = errors.New("no manifest")
	unclaimed := newWorld()
	unclaimed.view.Claim = nil
	for name, test := range map[string]struct {
		world   *fakeWorld
		request Request
		want    string
	}{
		"task without a worktree": {none, Request{Task: "fix-login"}, "task fix-login has no active worktree"},
		"task in two worktrees":   {two, Request{Task: "fix-login"}, "more than one repository (/wt, /wt2)"},
		"not a worktree":          {unreadable, Request{}, "/wt is not a WB worktree: no manifest"},
		"no claim":                {unclaimed, Request{}, "/wt has no Work Log claim"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := gather(t, test.world, test.request)
			if !IsUsage(err) || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestGatherReportsEffectsThatFail(t *testing.T) {
	t.Parallel()
	listFails := newWorld()
	listFails.listErr = errors.New("unreadable home")
	eventsFail := newWorld()
	eventsFail.eventsErr = errors.New("bad events")
	for name, test := range map[string]struct {
		world   *fakeWorld
		failing map[string]error
		request Request
		want    string
	}{
		"task lookup": {listFails, nil, Request{Task: "fix-login"}, "find the worktrees of task fix-login: unreadable home"},
		"status":      {newWorld(), map[string]error{"status": errors.New("boom")}, Request{}, "read the worktree status: boom"},
		"name list":   {newWorld(), map[string]error{"diff": errors.New("boom")}, Request{}, "list the changed files: boom"},
		"diff":        {newWorld(), map[string]error{"-c": errors.New("boom")}, Request{}, "diff " + baseSHA + ".." + headSHA + ": boom"},
		"events":      {eventsFail, nil, Request{}, "read wb run telemetry: bad events"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.world.failing = test.failing
			_, err := gather(t, test.world, test.request)
			if err == nil || IsUsage(err) || err.Error() != test.want {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestCanonicalDiffTreatsAFailedGrepAsNoGeneratedFile(t *testing.T) {
	t.Parallel()
	world := newWorld()
	world.failing = map[string]error{"grep": errors.New("exit status 1")}
	diff, err := canonicalDiff(context.Background(), world.deps(), "/wt", baseSHA, headSHA)
	if err != nil || strings.Contains(diff.Text(), "generated file") || !strings.Contains(diff.Text(), "Code generated by protoc") {
		t.Fatalf("diff =\n%s\nerr %v", diff.Text(), err)
	}
}

func TestCanonicalDiffOfNoChangeIsEmpty(t *testing.T) {
	t.Parallel()
	calls := 0
	deps := Deps{Git: func(_ context.Context, _ string, args ...string) (string, error) {
		calls++
		return "", nil
	}}
	diff, err := canonicalDiff(context.Background(), deps, "/wt", baseSHA, baseSHA)
	if err != nil || len(diff.Files) != 0 || calls != 2 {
		t.Fatalf("diff %+v, calls %d, err %v", diff, calls, err)
	}
}

func TestDefaultDepsRunTheRealGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	deps := DefaultDeps()
	if deps.LoadWorkLog == nil || deps.TaskWorktrees == nil || deps.ReadTail == nil {
		t.Fatal("a default effect is missing")
	}
	dir := t.TempDir()
	if _, err := deps.Git(context.Background(), dir, "init", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if out, err := deps.Git(context.Background(), dir, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true\n" {
		t.Fatalf("out %q, err %v", out, err)
	}
	if events, err := deps.ReadEvents(dir); err != nil || len(events) != 0 {
		t.Fatalf("events %v, err %v", events, err)
	}
}
