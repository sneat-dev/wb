package taskcheck

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

const gatherBrief = "## Acceptance criteria\n- It works.\n\n## Scope\n`b/`\n`a/go.sum`\n`a/zz.bin`\n\n## Checks\n- `go test ./...`\n- `go vet ./...`\n"

// fakeWorld answers Gather's effects from fields a test changes.
type fakeWorld struct {
	view      worktrees.WorkLogView
	viewErr   error
	worktrees []string
	listErr   error
	status    string
	missing   map[string]bool
	failing   map[string]error
	events    []runlog.Event
	eventsErr error
	// forkPoint is what merge-base answers; empty means the base itself.
	forkPoint string
	// unchanged makes the diff and its name list empty.
	unchanged bool
	gitCalls  [][]string
}

func exit(code int) *int { return &code }

func newWorld() *fakeWorld {
	prompt := "please fix the login"
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	return &fakeWorld{
		view: worktrees.WorkLogView{
			Worktree:       "/wt",
			Claim:          &worktrees.WorkLogClaimView{Task: "fix-login", Repository: "acme/app", BaseSHA: baseSHA, BriefDigest: digestOf(gatherBrief), PromptDigest: digestOf(prompt)},
			OriginalPrompt: &worktrees.OriginalPromptView{Body: prompt, SHA256: digestOf(prompt)},
			Brief:          &worktrees.BriefView{SHA256: digestOf(gatherBrief), Body: gatherBrief},
		},
		worktrees: []string{"/wt"},
		events: []runlog.Event{
			{Timestamp: at, OperationID: "op-old", State: "failed", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "test", "./..."}), HeadSHA: headSHA, Cwd: ".", ExitCode: exit(1)},
			{Timestamp: at.Add(time.Minute), OperationID: "op-test", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "test", "./..."}), HeadSHA: headSHA, Cwd: ".", ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-vet", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "vet", "./..."}), HeadSHA: headSHA, Cwd: ".", ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-lint", State: "succeeded", Kind: "golangci-lint", ArgsSHA256: runlog.ArgsDigest([]string{"golangci-lint", "run"}), HeadSHA: headSHA, Cwd: ".", ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-build", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "build"}), HeadSHA: headSHA, Cwd: ".", ExitCode: exit(0)},
			{Timestamp: at, OperationID: "op-elsewhere", State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "vet", "./..."}), HeadSHA: baseSHA, Cwd: ".", ExitCode: exit(3)},
			{Timestamp: at, OperationID: "op-running", State: "running", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "vet", "./..."}), HeadSHA: headSHA, Cwd: "."},
		},
	}
}

func (world *fakeWorld) deps() Deps {
	return Deps{
		Git: func(_ context.Context, dir string, args ...string) (string, error) {
			world.gitCalls = append(world.gitCalls, args)
			if dir != "/wt" {
				return "", errors.New("wrong directory " + dir)
			}
			rest := args
			for len(rest) > 2 && rest[0] == "-c" {
				rest = rest[2:]
			}
			verb := rest[0]
			if verb == "diff" && rest[1] == "--name-only" {
				verb = "names"
			}
			if err := world.failing[verb]; err != nil {
				return "", err
			}
			switch verb {
			case "status":
				return world.status, nil
			case "merge-base":
				if world.forkPoint != "" {
					return world.forkPoint + "\n", nil
				}
				return args[len(args)-2] + "\n", nil
			case "rev-parse":
				revision := strings.TrimSuffix(args[3], "^{commit}")
				if world.missing[revision] {
					return "", errors.New("exit status 1")
				}
				if revision == "HEAD" {
					return headSHA + "\n", nil
				}
				return revision + "\n", nil
			case "names":
				if world.unchanged {
					return "", nil
				}
				return "b/main.go\x00a/go.sum\x00a/zz.bin\x00", nil
			}
			if world.unchanged {
				return "", nil
			}
			if from := args[len(args)-3]; (from == baseSHA || from == world.forkPoint) && args[len(args)-2] == headSHA {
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
	gathered, err := gather(t, world, Request{Task: "fix-login", Report: &report})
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
	if !strings.Contains(inputs.Diff.Text(), "[binary file a/zz.bin") {
		t.Fatalf("diff =\n%s", inputs.Diff.Text())
	}
	var labels []string
	for _, run := range inputs.Telemetry {
		labels = append(labels, fmt.Sprintf("%s|%s|%d", run.Command, run.Kind, run.ExitCode))
	}
	want := []string{"go test ./...|go|0", "go vet ./...|go|0", "|go|0", "|golangci-lint|0"}
	if !reflect.DeepEqual(labels, want) {
		t.Fatalf("telemetry = %q", labels)
	}
}

// A malformed argument digest in the event log is ignored, never sliced.
func TestGatherIgnoresTelemetryWithAMalformedDigest(t *testing.T) {
	t.Parallel()
	world := newWorld()
	for _, digest := range []string{"", "abc", strings.Repeat("Z", 64)} {
		world.events = append(world.events, runlog.Event{Timestamp: time.Now(), State: "succeeded", Kind: "odd", ArgsSHA256: digest, HeadSHA: headSHA, Cwd: ".", ExitCode: exit(0)})
	}
	gathered, err := gather(t, world, Request{})
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range gathered.Inputs.Telemetry {
		if run.Kind == "odd" {
			t.Fatalf("telemetry kept %+v", run)
		}
	}
	short := Inputs{Telemetry: []Run{{Kind: "go", ArgsSHA256: "abc", Dir: "."}}}
	if text := short.TelemetryText(); text != "- `go command` (argument sha256 abc): exit 0\n" {
		t.Fatalf("text = %q", text)
	}
}

func TestGatherNamesEveryMechanicalFinding(t *testing.T) {
	t.Parallel()
	outside := newWorld()
	outside.view.Brief.Body = strings.Replace(gatherBrief, "`b/`", "`c/`", 1)
	failed := newWorld()
	failed.events = failed.events[:1]
	unchanged := newWorld()
	unchanged.unchanged = true
	unrelated := newWorld()
	unrelated.failing = map[string]error{"merge-base": errors.New("exit status 1")}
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
		"empty diff":     {unchanged, []string{"empty-diff: the head " + headSHA + " changes nothing since the base " + baseSHA}},
		"unrelated base": {unrelated, []string{"base-unrelated: the base " + baseSHA + " and the head " + headSHA + " share no history"}},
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

func TestGatherNeedsTheArchivedBriefAndNeverFallsBackToThePrompt(t *testing.T) {
	t.Parallel()
	promptOnly := newWorld()
	promptOnly.view.Brief, promptOnly.view.Claim.BriefDigest = nil, ""
	promptOnly.view.OriginalPrompt.Body = "## Acceptance criteria\n- It works.\n"
	promptOnly.view.Claim.PromptDigest = digestOf(promptOnly.view.OriginalPrompt.Body)
	tampered := newWorld()
	tampered.view.Brief = nil
	noCriteria := newWorld()
	noCriteria.view.Brief.Body = "Fix it.\n"
	emptyChecks := newWorld()
	emptyChecks.view.Brief.Body = "## Acceptance criteria\n- It works.\n## Checks\nRun the tests.\n"
	shellCheck := newWorld()
	shellCheck.view.Brief.Body = "## Acceptance criteria\n- It works.\n## Checks\n- `go vet; go test`\n"
	for name, test := range map[string]struct {
		world *fakeWorld
		want  string
	}{
		"prompt with criteria":   {promptOnly, "no-brief: the worktree was created without --brief-file; task check needs its archived brief"},
		"tampered brief archive": {tampered, "no-brief: the archived brief " + digestOf(gatherBrief) + " is missing or does not match its digest"},
		"brief without criteria": {noCriteria, "no-criteria: the brief has no Acceptance criteria section with items"},
		"checks naming nothing":  {emptyChecks, "brief-section-empty: the brief's Checks section names nothing; list each entry as a list item's first `code span`"},
		"shell check":            {shellCheck, "check-unsupported: the check on line 4 uses shell syntax task check does not read (quotes, \\, $, ;, |, && after anything but a leading cd DIR, a leading NAME=value, or white space other than spaces and tabs)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gathered, err := gather(t, test.world, Request{})
			if err != nil || len(gathered.Findings) == 0 || gathered.Findings[0] != test.want {
				t.Fatalf("findings = %q, err %v", gathered.Findings, err)
			}
			if test.world.view.Brief == nil && gathered.Inputs.Brief.Text != "" {
				t.Fatalf("brief = %+v without an archived brief", gathered.Inputs.Brief)
			}
		})
	}
}

func TestGatherVerifiesTheOriginalPromptAgainstTheClaimsDigest(t *testing.T) {
	t.Parallel()
	view := func(body, journalDigest, claimDigest string) *briefcheck.Text {
		return verifiedPrompt(&worktrees.OriginalPromptView{Body: body, SHA256: journalDigest}, claimDigest)
	}
	// The journal's own digest is not trusted: an edited prompt whose
	// journal digest was rewritten to match still fails the claim's.
	if got := view("edited", digestOf("edited"), digestOf("please fix the login")); got != nil {
		t.Fatalf("a prompt that does not match the claim = %+v", got)
	}
	// The journal adds a final newline to a prompt that had none.
	if got := view("no newline\n", "", digestOf("no newline")); got == nil || got.Text != "no newline" {
		t.Fatalf("a prompt the journal gave a newline = %+v", got)
	}
	if got := view("kept\n", "", digestOf("kept\n")); got == nil || got.Text != "kept\n" {
		t.Fatalf("a prompt with its own newline = %+v", got)
	}
	for _, missing := range []*briefcheck.Text{view("x", "", ""), verifiedPrompt(nil, digestOf("x")), view("", "", digestOf(""))} {
		if missing != nil {
			t.Fatalf("an unverifiable prompt = %+v", missing)
		}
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
	otherTask := newWorld()
	otherTask.view.Claim.Task = "other-task"
	for name, test := range map[string]struct {
		world   *fakeWorld
		request Request
		want    string
	}{
		"task without a worktree": {none, Request{Task: "fix-login"}, "task fix-login has no active worktree"},
		"task in two worktrees":   {two, Request{Task: "fix-login"}, "more than one repository (/wt, /wt2)"},
		"not a worktree":          {unreadable, Request{}, "/wt is not a WB worktree: no manifest"},
		"no claim":                {unclaimed, Request{}, "/wt has no Work Log claim"},
		"claim of another task":   {otherTask, Request{Task: "fix-login"}, `/wt belongs to task "other-task", not "fix-login"`},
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
		"name list":   {newWorld(), map[string]error{"names": errors.New("boom")}, Request{}, "list the changed files: boom"},
		"diff":        {newWorld(), map[string]error{"diff": errors.New("boom")}, Request{}, "diff " + baseSHA + ".." + headSHA + ": boom"},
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
	if deps.LoadWorkLog == nil || deps.TaskWorktrees == nil {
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

// A named check is the run from the worktree root: the root run failing and
// a later run of the same command from a subdirectory passing is still a
// failed check, while `cd DIR && cmd` names the run from DIR.
func TestGatherMatchesACheckOnlyToARunFromTheDirectoryItNames(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	test := runlog.ArgsDigest([]string{"go", "test", "./..."})
	world := newWorld()
	world.view.Brief.Body = strings.Replace(gatherBrief, "- `go vet ./...`\n", "- `cd internal/app && wb run -- go test ./...`\n- `cd lib/ && go test ./...`\n", 1)
	world.view.Claim.BriefDigest, world.view.Brief.SHA256 = digestOf(world.view.Brief.Body), digestOf(world.view.Brief.Body)
	world.events = []runlog.Event{
		{Timestamp: at, OperationID: "op-root", State: "failed", Kind: "go", ArgsSHA256: test, HeadSHA: headSHA, Cwd: ".", ExitCode: exit(1)},
		{Timestamp: at.Add(time.Minute), OperationID: "op-sub", State: "succeeded", Kind: "go", ArgsSHA256: test, HeadSHA: headSHA, Cwd: "internal/app", ExitCode: exit(0)},
		{Timestamp: at.Add(time.Minute), OperationID: "op-legacy", State: "succeeded", Kind: "go", ArgsSHA256: test, HeadSHA: headSHA, ExitCode: exit(0)},
		{Timestamp: at.Add(time.Minute), OperationID: "op-other", State: "succeeded", Kind: "go", ArgsSHA256: test, HeadSHA: headSHA, Cwd: "cmd", ExitCode: exit(0)},
	}
	gathered, err := gather(t, world, Request{})
	want := []string{"check-failed: `go test ./...` exited 1 at the head", "check-missing: `cd lib/ && go test ./...` has no finished wb run at the head"}
	if err != nil || !reflect.DeepEqual(gathered.Findings, want) {
		t.Fatalf("findings = %q, err %v", gathered.Findings, err)
	}
	telemetry := gathered.Inputs.TelemetryText()
	for _, line := range []string{
		"- `go test ./...` (argument sha256 " + test[:12] + "): exit 1\n",
		"- `cd internal/app && go test ./...` (argument sha256 " + test[:12] + "): exit 0\n",
		"- `go command in an unrecorded directory` (argument sha256 " + test[:12] + "): exit 0\n",
		"- `go command in cmd` (argument sha256 " + test[:12] + "): exit 0\n",
	} {
		if !strings.Contains(telemetry, line) {
			t.Fatalf("telemetry lacks %q:\n%s", line, telemetry)
		}
	}
}

// An unreadable line could be the latest run of a check: an older pass must
// not stand in for it, so no result is read and the line is named.
func TestGatherReadsNoTelemetryWhenALineIsUnreadable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := runlog.EventsPath(dir)
	pass := runlog.Event{SchemaVersion: runlog.EventSchemaVersion, State: "succeeded", Kind: "go", ArgsSHA256: runlog.ArgsDigest([]string{"go", "test", "./..."}), HeadSHA: headSHA, Cwd: ".", ExitCode: exit(0)}
	for _, later := range []string{`{"state":`, fmt.Sprintf(`{"schema_version":%d,"state":"failed"}`, runlog.EventSchemaVersion+1)} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := runlog.Append(path, pass); err != nil {
			t.Fatal(err)
		}
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.WriteString(later + "\n")
		_ = file.Close()
		world := newWorld()
		world.events, world.eventsErr = DefaultDeps().ReadEvents(dir)
		gathered, err := gather(t, world, Request{})
		want := []string{"telemetry-unreadable: line 2 of the wb run telemetry is malformed or uses a newer schema; no run result is read"}
		if err != nil || !reflect.DeepEqual(gathered.Findings, want) || gathered.Inputs.Telemetry != nil {
			t.Fatalf("%s: findings = %q, telemetry %+v, err %v", later, gathered.Findings, gathered.Inputs.Telemetry, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// The diff starts where the head forked from the base, so commits the base
// gained since are not counted as the agent's work.
func TestGatherDiffsFromWhereTheHeadForkedFromTheBase(t *testing.T) {
	t.Parallel()
	world := newWorld()
	fork := strings.Repeat("f", 40)
	world.forkPoint = fork
	world.view.Claim.BaseSHA = strings.Repeat("e", 40)
	gathered, err := gather(t, world, Request{})
	if err != nil || gathered.Inputs.Base != fork {
		t.Fatalf("gathered = %+v, err %v", gathered.Inputs, err)
	}
	last := world.gitCalls[len(world.gitCalls)-1]
	if last[len(last)-3] != fork || last[len(last)-2] != headSHA {
		t.Fatalf("diffed %q", last)
	}
}

// The canonical diff of a real repository is the same whatever the diff
// environment and configuration say: GIT_DIFF_OPTS, an external diff,
// injected configuration, a tiny core.bigFileThreshold, an order file and no
// prefixes. A path whose type changed has two patches.
// gitRepository is a new repository, a git runner in it and a file writer.
func gitRepository(t *testing.T) (string, func(...string) string, func(string, string)) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	setup := func(args ...string) string {
		t.Helper()
		output, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@example.com", "-c", "user.name=T"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	setup("init", "-q", "-b", "main")
	return dir, setup, write
}

// No attribute source changes the canonical diff: not $GIT_DIR/info/attributes
// (-diff, a diff driver with binary, textconv, command and algorithm set),
// not a worktree .gitattributes (binary), not core.attributesFile (-diff),
// not GIT_ATTR_SOURCE. Binary content is still summarised by name.
func TestCanonicalDiffIgnoresEveryAttributeSource(t *testing.T) {
	t.Parallel()
	dir, setup, write := gitRepository(t)
	for _, name := range []string{"a.go", "b.txt", "c.md", "d.go"} {
		write(name, "1\n2\n3\n")
	}
	write("bin.dat", "x\x00y\n")
	setup("add", ".")
	setup("commit", "-q", "-m", "base")
	base := setup("rev-parse", "HEAD")
	for _, name := range []string{"a.go", "b.txt", "c.md", "d.go"} {
		write(name, "1\nTWO\n3\n")
	}
	write("bin.dat", "x\x00z\n")
	setup("commit", "-q", "-am", "head")
	head := setup("rev-parse", "HEAD")
	deps := Deps{Git: func(ctx context.Context, dir string, args ...string) (string, error) {
		return runGit(ctx, append(os.Environ(), "GIT_ATTR_SOURCE="+base), dir, args...)
	}}
	clean, err := canonicalDiff(context.Background(), deps, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(clean.Text(), "[binary file bin.dat:") || !strings.Contains(clean.Text(), "--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@\n 1\n-2\n+TWO\n 3\n") {
		t.Fatalf("clean diff =\n%s", clean.Text())
	}
	write(".git/info/attributes", "a.go diff=hide\nd.go -diff\n")
	write(".gitattributes", "b.txt binary\n")
	write("global-attributes", "c.md -diff\n")
	setup("config", "core.attributesFile", filepath.Join(dir, "global-attributes"))
	for key, value := range map[string]string{"binary": "true", "textconv": "false", "command": "false", "algorithm": "patience", "xfuncname": "^(.*)$"} {
		setup("config", "diff.hide."+key, value)
	}
	attributed, err := canonicalDiff(context.Background(), deps, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	if attributed.Text() != clean.Text() {
		t.Fatalf("attributes changed the diff:\n%s\nwant\n%s", attributed.Text(), clean.Text())
	}
}

func TestCanonicalDiffIgnoresTheDiffEnvironmentAndConfiguration(t *testing.T) {
	t.Parallel()
	dir, setup, write := gitRepository(t)
	write("a.txt", "1\n2\n3\n4\n5\n6\n7\n8\n9\n")
	write("z.txt", "old\n")
	write("link", "a regular file\n")
	setup("add", ".")
	setup("commit", "-q", "-m", "base")
	base := setup("rev-parse", "HEAD")
	write("a.txt", "1\n2\n3\n4\nfive\n6\n7\n8\n9\n")
	write("z.txt", "new\n")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	write("order", "z.txt\nlink\na.txt\n")
	setup("add", "a.txt", "z.txt", "link")
	setup("commit", "-q", "-m", "head")
	head := setup("rev-parse", "HEAD")
	setup("config", "core.bigFileThreshold", "1")
	setup("config", "diff.orderFile", "order")
	setup("config", "diff.noprefix", "true")
	setup("config", "diff.context", "0")
	environ := append(os.Environ(), "GIT_DIFF_OPTS=--unified=0", "GIT_EXTERNAL_DIFF=false",
		"GIT_CONFIG_PARAMETERS='diff.context'='0'", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.bigFileThreshold", "GIT_CONFIG_VALUE_0=1")
	deps := Deps{Git: func(ctx context.Context, dir string, args ...string) (string, error) {
		return runGit(ctx, environ, dir, args...)
	}}
	diff, err := canonicalDiff(context.Background(), deps, dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	text := diff.Text()
	if !strings.Contains(text, "@@ -2,7 +2,7 @@\n 2\n 3\n 4\n-5\n+five\n 6\n 7\n 8\n") || strings.Contains(text, "Binary") || !strings.Contains(text, "--- a/z.txt\n+++ b/z.txt\n") {
		t.Fatalf("diff =\n%s", text)
	}
	if paths := diff.Paths(); !reflect.DeepEqual(paths, []string{"a.txt", "link", "z.txt"}) || len(diff.Files) != 4 {
		t.Fatalf("paths %q, %d patches", paths, len(diff.Files))
	}
	if got := gitEnvironment([]string{"GIT_DIFF_OPTS=x", "PATH=/bin", "GIT_CONFIG_KEY_3=k", "GIT_CONFIG_SYSTEM=/etc/x", "GIT_ATTR_SOURCE=HEAD"}); !reflect.DeepEqual(got, []string{"PATH=/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1"}) {
		t.Fatalf("environment = %q", got)
	}
}
