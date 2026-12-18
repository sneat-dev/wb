package cmdbrief

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/taskcheck"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// taskHarness drives `wb task check` over the brief-check harness with a
// gather it controls.
type taskHarness struct {
	*harness
	gathered taskcheck.Gathered
	gatherIn []taskcheck.Request
	gatherer func(taskcheck.Request) (taskcheck.Gathered, error)
	cwdErr   error
	ids      int
}

func newTaskHarness(t *testing.T) *taskHarness {
	t.Helper()
	h := &taskHarness{harness: newHarness(t)}
	h.answers = map[string]map[string]float64{"jev": taskYes(), "d2": taskYes()}
	h.files["/work/report.md"] = "I fixed the 403 and added a test."
	prompt := briefcheck.NewText("original-prompt", "please fix the 403")
	h.gathered = taskcheck.Gathered{Worktree: "/wt", Inputs: taskcheck.Inputs{
		Task: "fix-login", Repository: "acme/app", Base: strings.Repeat("b", 40), Head: strings.Repeat("h", 40),
		Brief: briefcheck.NewText("worktree-brief", "## Acceptance criteria\n- The 403 is gone.\n"), OriginalPrompt: &prompt,
		Criteria: []string{"The 403 is gone."},
	}}
	return h
}

func taskYes() map[string]float64 {
	return map[string]float64{"AC1": 0.9, taskcheck.QuestionTests: 0.8, taskcheck.QuestionReport: 0.9}
}

func (h *taskHarness) command() *TaskDependencies {
	return &TaskDependencies{
		Gather: func(_ context.Context, request taskcheck.Request) (taskcheck.Gathered, error) {
			h.gatherIn = append(h.gatherIn, request)
			if h.gatherer != nil {
				return h.gatherer(request)
			}
			gathered := h.gathered
			gathered.Inputs.Report = request.Report
			return gathered, nil
		},
		Getwd: func() (string, error) { return "/wt", h.cwdErr },
		NewID: func() string {
			h.ids++
			return "task-" + strings.Repeat("0", 23) + string(rune('0'+h.ids))
		},
	}
}

func (h *taskHarness) runTask(stdin string, args ...string) (string, string, error) {
	command := NewTaskCheck(testRuntime(), h.deps, *h.command())
	var stdout, stderr bytes.Buffer
	command.SetIn(strings.NewReader(stdin))
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SilenceUsage, command.SilenceErrors = true, true
	command.SetArgs(args)
	err := command.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

// failIfAsked is a provider that fails the test when any model is asked.
type failIfAsked struct{ t *testing.T }

func (provider failIfAsked) Ask(context.Context, string, briefcheck.Questions) (briefcheck.Response, error) {
	provider.t.Error("a model was asked")
	return briefcheck.Response{}, errors.New("asked")
}

func TestMechanicalFindingsExitOneWithoutAskingAModel(t *testing.T) {
	t.Parallel()
	for name, findings := range map[string][]string{
		"dirty tree":   {"dirty-tree: 1 uncommitted path(s); commit or remove them"},
		"out of scope": {"out-of-scope: secrets/key.pem"},
		"head missing": {"head-missing: feedface is not a commit here"},
		"failed check": {"check-failed: `go test ./...` exited 1 at the head", "check-missing: `go vet ./...` has no finished wb run at the head"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newTaskHarness(t)
			h.deps.NewProvider = func(wbconfig.DecisionProfile) (briefcheck.Provider, error) { return failIfAsked{t: t}, nil }
			h.gathered.Findings = findings
			stdout, _, err := h.runTask("")
			if exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "mechanical finding(s); no model was asked") {
				t.Fatalf("err = %v", err)
			}
			for _, finding := range findings {
				if !strings.Contains(stdout, "  "+finding+"\n") {
					t.Fatalf("stdout lacks %q:\n%s", finding, stdout)
				}
			}
			if !strings.HasSuffix(stdout, "\nFIX\ncheck: task-000000000000000000000001\n") {
				t.Fatalf("stdout =\n%s", stdout)
			}
			records := h.records()
			if len(records.Tasks) != 1 || !reflect.DeepEqual(records.Tasks[0].Findings, findings) || records.Tasks[0].Status != briefcheck.StatusFix || len(records.Tasks[0].Requests) != 0 || records.Tasks[0].Criteria != nil {
				t.Fatalf("records = %+v", records.Tasks)
			}
		})
	}
}

// The harness's every configured key has the value "set".
func TestTaskCheckRefusesAnInputHoldingAConfiguredKeyAndKeepsNoText(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	if _, _, err := h.runTask(""); exitCode(err) != 0 {
		t.Fatal(err)
	}
	h.deps.NewProvider = func(wbconfig.DecisionProfile) (briefcheck.Provider, error) { return failIfAsked{t: t}, nil }
	h.files["/work/report.md"] = "Done; the key is set."
	h.gathered.Inputs.Brief = briefcheck.NewText("worktree-brief", "## Acceptance criteria\n- Use the key: set\n")
	h.gathered.Findings = []string{"out-of-scope: set/key.pem"}
	stdout, _, err := h.runTask("", "--report", "/work/report.md")
	if exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "no model was asked") {
		t.Fatalf("err = %v", err)
	}
	want := []string{
		"secret-in-input: a configured API key value appears in the brief; nothing was sent or kept",
		"secret-in-input: a configured API key value appears in the report; nothing was sent or kept",
	}
	for _, finding := range want {
		if !strings.Contains(stdout, finding) {
			t.Fatalf("stdout lacks %q:\n%s", finding, stdout)
		}
	}
	record := h.records().Tasks[1]
	if !reflect.DeepEqual(record.Findings, want) || record.PreviousCheck != "" || len(record.ChangedInputs) != 0 || record.Brief.Text != "" || record.Report != nil || record.OriginalPrompt != nil || record.Task != "" || record.Brief.SHA256 == "" {
		t.Fatalf("record = %+v", record)
	}
	raw, err := os.ReadFile(briefcheck.Store{Dir: h.store}.Path())
	if err != nil || bytes.Contains(raw, []byte("Use the key")) || bytes.Contains(raw, []byte("set/key.pem")) {
		t.Fatalf("store = %s, %v", raw, err)
	}
}

// A key in a flag value or path is refused before anything can echo it.
func TestTaskCheckRefusesAKeyInItsArgumentsBeforeReadingAnything(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"head":        {"--head", "a-set-b"},
		"report path": {"--report", "/work/set.md"},
		"task":        {"--task", "set"},
		"profile":     {"--profile", "jev,set"},
		"consensus":   {"--consensus", "set"},
		"arbitrate":   {"--arbitrate", "set"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newTaskHarness(t)
			_, _, err := h.runTask("", args...)
			if exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "appears in the arguments or the current directory; nothing was sent or kept") || strings.Contains(err.Error(), "set.md") {
				t.Fatalf("err = %v", err)
			}
			if len(h.gatherIn) != 0 || len(h.records().Tasks) != 0 {
				t.Fatalf("gathered %d times, recorded %d", len(h.gatherIn), len(h.records().Tasks))
			}
		})
	}
}

// The default store is resolved from the projects root only after the scan,
// so a key in --projects-root never reaches the store's error message.
func TestTaskCheckScansTheProjectsRootBeforeResolvingTheStore(t *testing.T) {
	t.Parallel()
	run := func(h *taskHarness, root string) error {
		runtime := testRuntime()
		runtime.Flags = func() shared.Flags { return shared.Flags{ProjectsRoot: root} }
		command := NewTaskCheck(runtime, h.deps, *h.command())
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		command.SilenceUsage, command.SilenceErrors = true, true
		command.SetArgs(nil)
		return command.ExecuteContext(context.Background())
	}
	h := newTaskHarness(t)
	h.deps.LoadConfig = noStoreConfig(h.harness)
	h.deps.StoreDir = func(root string) (string, error) { return "", errors.New("cannot create " + root) }
	if err := run(h, "/home/set"); exitCode(err) != shared.ExitFindings || strings.Contains(err.Error(), "/home/set") || !strings.Contains(err.Error(), "appears in the arguments") {
		t.Fatalf("err = %v", err)
	}
	if err := run(h, "/home/me"); exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "resolve the brief store: cannot create /home/me") {
		t.Fatalf("err = %v", err)
	}
	h.deps.StoreDir = func(string) (string, error) { return h.store, nil }
	if err := run(h, "/home/me"); err != nil || len(h.records().Tasks) != 1 {
		t.Fatalf("err = %v, records %d", err, len(h.records().Tasks))
	}
}

func TestTaskCheckRefusesARecordTooLargeForTheStoreBeforeAskingAModel(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	h.deps.NewProvider = func(wbconfig.DecisionProfile) (briefcheck.Provider, error) { return failIfAsked{t: t}, nil }
	// The inputs alone fit the store's 64 MiB line; with the 12 MiB kept for
	// the arbiter's answer they do not.
	h.gathered.Inputs.Brief = briefcheck.NewText("worktree-brief", strings.Repeat("x", 52<<20))
	if _, _, err := h.runTask(""); exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "line limit; no model was asked") {
		t.Fatalf("err = %v", err)
	}
}

func TestTaskCheckRefusesADiffNoVoterCouldMostlySee(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	h.deps.NewProvider = func(wbconfig.DecisionProfile) (briefcheck.Provider, error) { return failIfAsked{t: t}, nil }
	raw := "diff --git a/big.go b/big.go\n--- a/big.go\n+++ b/big.go\n@@ -1 +1,2000 @@\n" + strings.Repeat("+a line of new code\n", 2000)
	diff, err := taskcheck.ParseDiff(raw, []string{"big.go"})
	if err != nil {
		t.Fatal(err)
	}
	h.gathered.Inputs.Diff = diff
	stdout, _, err := h.runTask("")
	if exitCode(err) != shared.ExitFindings || !strings.Contains(stdout, "diff-too-large: jev would see 0 of 2000 changed lines within its 32768-byte limit") {
		t.Fatalf("err = %v stdout =\n%s", err, stdout)
	}
}

func TestTaskCheckReadyRecordsEveryInputAndRequestDigest(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	stdout, _, err := h.runTask("", "--report", "/work/report.md", "--task", "fix-login", "--head", "abc")
	if exitCode(err) != 0 {
		t.Fatalf("err = %v\n%s", err, stdout)
	}
	request := h.gatherIn[0]
	if request.ProjectsRoot != "/projects" || request.Dir != "/wt" || request.Task != "fix-login" || request.Head != "abc" || request.Report.Text != "I fixed the 403 and added a test." {
		t.Fatalf("gather request = %+v", request)
	}
	for _, fragment := range []string{"task fix-login in acme/app: bbbbbbbbbbbb..hhhhhhhhhhhh\n", "## Acceptance criteria\n", "## Report\n", "AC1", taskcheck.QuestionReport, "\nREADY\ncheck: task-000000000000000000000001\n"} {
		if !strings.Contains(stdout, fragment) {
			t.Fatalf("stdout lacks %q:\n%s", fragment, stdout)
		}
	}
	record := h.records().Tasks[0]
	if record.Kind != briefcheck.KindTask || record.Status != briefcheck.StatusReady || record.Verdict != briefcheck.VerdictReady || record.WBVersion != "test" || record.Report == nil || record.ReportCheck == nil || record.PreviousCheck != "" {
		t.Fatalf("record = %+v", record)
	}
	if len(record.Inputs) != 7 || record.Telemetry != "(no wb run result recorded at the head)\n" {
		t.Fatalf("inputs = %+v telemetry %q", record.Inputs, record.Telemetry)
	}
	if len(record.Requests) != 4 {
		t.Fatalf("requests = %+v", record.Requests)
	}
	for _, request := range record.Requests {
		if request.RequestSHA256 != "request-sha" || len(request.DocumentSHA256) != 64 || request.Truncated {
			t.Fatalf("request = %+v", request)
		}
	}
}

func TestTaskCheckNamesTheInputsChangedSinceThePreviousCheck(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	if _, _, err := h.runTask(""); exitCode(err) != 0 {
		t.Fatal(err)
	}
	stdout, _, err := h.runTask("")
	if exitCode(err) != 0 || !strings.Contains(stdout, "inputs unchanged since task-000000000000000000000001\n") {
		t.Fatalf("err = %v stdout =\n%s", err, stdout)
	}
	stdout, _, err = h.runTask("", "--report", "/work/report.md", "--format", "json")
	if exitCode(err) != 0 {
		t.Fatal(err)
	}
	var view map[string]any
	if err := json.Unmarshal([]byte(stdout), &view); err != nil {
		t.Fatal(err)
	}
	if view["previous_check"] != "task-000000000000000000000002" || !reflect.DeepEqual(view["changed_inputs"], []any{"report"}) || view["check_id"] != "task-000000000000000000000003" {
		t.Fatalf("view = %v", view)
	}
	if _, ok := view["report_check"]; !ok || strings.Contains(stdout, "I fixed the 403") {
		t.Fatalf("json view:\n%s", stdout)
	}
	h.gathered.Inputs.Head = strings.Repeat("c", 40)
	stdout, _, _ = h.runTask("")
	if !strings.Contains(stdout, "changed since task-000000000000000000000003: head, report\n") {
		t.Fatalf("stdout =\n%s", stdout)
	}
}

func TestTaskCheckIsFixWhenACriterionIsNotMet(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	for _, voter := range []string{"jev", "d2"} {
		h.answers[voter]["AC1"] = 0.1
	}
	stdout, _, err := h.runTask("")
	if exitCode(err) != shared.ExitFindings || err.Error() != "task check: FIX; see the report above" || !strings.HasSuffix(stdout, "\nFIX\ncheck: task-000000000000000000000001\n") {
		t.Fatalf("err = %v stdout =\n%s", err, stdout)
	}
	if record := h.records().Tasks[0]; record.Status != briefcheck.StatusFix || record.ReportCheck != nil {
		t.Fatalf("record = %+v", record)
	}
}

func TestTaskCheckArbitratesADisputedCriterionWithTheWholeWork(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	h.answers["d2"]["AC1"] = 0.2
	var mu sync.Mutex
	var subjects []string
	h.deps.NewArbiter = func(wbconfig.DecisionProfile, []string) (briefcheck.Arbiter, error) {
		return subjectRecorder{inner: h.arbiter, mu: &mu, subjects: &subjects}, nil
	}
	stdout, _, err := h.runTask("")
	if exitCode(err) != 0 || !strings.Contains(stdout, "Arbiter on AC1: yes (reasoning: wb brief show task-000000000000000000000001)") {
		t.Fatalf("err = %v stdout =\n%s", err, stdout)
	}
	if len(subjects) != 1 || !strings.Contains(subjects[0], "<<<BRIEF\n## Acceptance criteria\n- The 403 is gone.\nBRIEF>>>") || h.arbiter.original[0] != nil {
		t.Fatalf("arbiter subjects = %q", subjects)
	}
}

type subjectRecorder struct {
	inner    briefcheck.Arbiter
	mu       *sync.Mutex
	subjects *[]string
}

func (recorder subjectRecorder) Arbitrate(ctx context.Context, subject string, original *string, cases []briefcheck.ArbiterCase) (briefcheck.ArbiterReply, error) {
	recorder.mu.Lock()
	*recorder.subjects = append(*recorder.subjects, subject)
	recorder.mu.Unlock()
	return recorder.inner.Arbitrate(ctx, subject, original, cases)
}

type downProvider struct{}

func (downProvider) Ask(context.Context, string, briefcheck.Questions) (briefcheck.Response, error) {
	return briefcheck.Response{Attempts: []briefcheck.Attempt{{}}}, errors.New("down")
}

func TestTaskCheckIsAnErrorWithoutItsQuorum(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	h.deps.NewProvider = func(wbconfig.DecisionProfile) (briefcheck.Provider, error) { return downProvider{}, nil }
	stdout, _, err := h.runTask("")
	if exitCode(err) != shared.ExitFindings || err.Error() != "task check failed: too few voters answered" || !strings.HasSuffix(stdout, "\nERROR\ncheck: task-000000000000000000000001\n") {
		t.Fatalf("err = %v stdout =\n%s", err, stdout)
	}
}

func TestTaskCheckRejectsUsageErrorsBeforeAskingAnything(t *testing.T) {
	t.Parallel()
	// A cobra argument error carries no exit code here; the root command maps
	// it to usage.
	const cobraArgumentError = -1
	for name, test := range map[string]struct {
		args   []string
		gather func(taskcheck.Request) (taskcheck.Gathered, error)
		code   int
		want   string
	}{
		"argument":       {[]string{"extra"}, nil, cobraArgumentError, "unknown command"},
		"timeout":        {[]string{"--timeout", "0s"}, nil, shared.ExitUsage, "--timeout must be positive"},
		"unknown config": {[]string{"--config", "/bad.yaml"}, nil, shared.ExitUsage, "unknown field"},
		"unknown voter":  {[]string{"--profile", "nobody"}, nil, shared.ExitUsage, "--profile"},
		"missing report": {[]string{"--report", "/work/none.md"}, nil, shared.ExitUsage, "report"},
		"gather usage": {nil, func(taskcheck.Request) (taskcheck.Gathered, error) {
			return taskcheck.Gathered{}, &taskcheck.UsageError{Message: "task fix-login has no active worktree"}
		}, shared.ExitUsage, "task fix-login has no active worktree"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newTaskHarness(t)
			h.deps.NewProvider = func(wbconfig.DecisionProfile) (briefcheck.Provider, error) { return failIfAsked{t: t}, nil }
			h.gatherer = test.gather
			_, _, err := h.runTask("", test.args...)
			if exitCode(err) != test.code || err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("exit %d, err = %v", exitCode(err), err)
			}
			if len(h.records().Tasks) != 0 {
				t.Fatal("a refused check was recorded")
			}
		})
	}
}

func TestTaskCheckReportsWhatItCannotRead(t *testing.T) {
	t.Parallel()
	failing := newTaskHarness(t)
	failing.gatherer = func(taskcheck.Request) (taskcheck.Gathered, error) {
		return taskcheck.Gathered{}, errors.New("git broke")
	}
	if _, _, err := failing.runTask(""); exitCode(err) != shared.ExitFindings || err.Error() != "task check: git broke" {
		t.Fatalf("gather failure = %v", err)
	}
	cwd := newTaskHarness(t)
	cwd.cwdErr = errors.New("deleted")
	if _, _, err := cwd.runTask(""); exitCode(err) != shared.ExitFindings || err.Error() != "read the current directory: deleted" {
		t.Fatalf("cwd failure = %v", err)
	}
	store := newTaskHarness(t)
	if err := os.WriteFile(store.store, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.runTask(""); exitCode(err) != shared.ExitFindings || !strings.HasSuffix(err.Error(), "; no model was asked") {
		t.Fatalf("store failure = %v", err)
	}
	keyless := newTaskHarness(t)
	keyless.missingKey = "GEMINI_API_KEY"
	if _, _, err := keyless.runTask(""); exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "GEMINI_API_KEY is not set; no model was asked") {
		t.Fatalf("missing key = %v", err)
	}
}

// storeBreaker answers like fixedProvider after making the store unusable.
type storeBreaker struct {
	fixedProvider
	once  *sync.Once
	store string
	t     *testing.T
}

func (provider storeBreaker) Ask(ctx context.Context, document string, questions briefcheck.Questions) (briefcheck.Response, error) {
	provider.once.Do(func() {
		if err := os.RemoveAll(provider.store); err != nil {
			provider.t.Error(err)
		}
		if err := os.WriteFile(provider.store, nil, 0o600); err != nil {
			provider.t.Error(err)
		}
	})
	return provider.fixedProvider.Ask(ctx, document, questions)
}

func TestTaskCheckKeepsTheVerdictWhenItsRecordOrOutputFails(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	once := &sync.Once{}
	h.deps.NewProvider = func(wbconfig.DecisionProfile) (briefcheck.Provider, error) {
		return storeBreaker{fixedProvider: fixedProvider{p: taskYes()}, once: once, store: h.store, t: t}, nil
	}
	stdout, stderr, err := h.runTask("")
	if exitCode(err) != 0 || !strings.Contains(stderr, "wb task check: warning: ") || !strings.Contains(stdout, "READY") {
		t.Fatalf("err = %v, stderr = %q", err, stderr)
	}
	broken := newTaskHarness(t)
	command := NewTaskCheck(testRuntime(), broken.deps, *broken.command())
	command.SetOut(failingWriter{})
	command.SetErr(io.Discard)
	command.SilenceUsage, command.SilenceErrors = true, true
	command.SetArgs(nil)
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "closed pipe") {
		t.Fatalf("write failure = %v", err)
	}
}

func TestShowPrintsARecordedTaskCheck(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	h.answers["d2"]["AC1"] = 0.2
	h.gathered.Inputs.Telemetry = []taskcheck.Run{{Command: "go test ./...", Kind: "go", ArgsSHA256: strings.Repeat("a", 64)}}
	if _, _, err := h.runTask("", "--report", "/work/report.md"); exitCode(err) != 0 {
		t.Fatal(err)
	}
	id := "task-000000000000000000000001"
	stdout, _, err := h.run("", "show", id)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"check_id: " + id + "\n", "input diff: sha256 ", "request criteria jev: sha256 request-sha truncated=false\n", "## Brief (worktree-brief, 42 bytes", "## Original prompt (original-prompt", "## Report (/work/report.md", "## Command results\n- `go test ./...` (argument sha256 aaaaaaaaaaaa): exit 0\n", "Arbiter on AC1: yes. the brief names the target"} {
		if !strings.Contains(stdout, fragment) {
			t.Fatalf("show lacks %q:\n%s", fragment, stdout)
		}
	}
	stdout, _, err = h.run("", "show", id, "--format", "json")
	var record briefcheck.TaskRecord
	if err != nil || json.Unmarshal([]byte(stdout), &record) != nil || record.CheckID != id || record.Report == nil {
		t.Fatalf("json show = %v\n%s", err, stdout)
	}
	if _, _, err := h.run("", "show", "task-unknown"); exitCode(err) != shared.ExitUsage {
		t.Fatalf("unknown task check = %v", err)
	}
	if err := os.RemoveAll(h.store); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.store, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.run("", "show", id); exitCode(err) != shared.ExitFindings {
		t.Fatalf("unreadable store = %v", err)
	}
}

func TestRenderTaskShortensCommitsAndNamesTruncatedRequests(t *testing.T) {
	t.Parallel()
	text := renderTask(briefcheck.TaskRecord{CheckID: "task-1", Task: "t", Repository: "r", Base: "", Head: "abc", Status: briefcheck.StatusError,
		Requests: []briefcheck.TaskRequest{{Profile: "jev", Kind: briefcheck.RequestCriteria, Truncated: true}}}, false)
	if text != "task t in r: ?..abc\ndiff truncated for jev (criteria request)\n\nERROR\ncheck: task-1\n" {
		t.Fatalf("text = %q", text)
	}
}

func TestStatsReportTaskChecksInTheirOwnSection(t *testing.T) {
	t.Parallel()
	h := newTaskHarness(t)
	h.answers["d2"]["AC1"] = 0.2
	if _, _, err := h.runTask("", "--report", "/work/report.md"); exitCode(err) != 0 {
		t.Fatal(err)
	}
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != shared.ExitFindings {
		t.Fatal(err)
	}
	stdout, _, err := h.run("", "stats")
	if err != nil || stdout != taskStatsGolden {
		t.Fatalf("err = %v, stats =\n%s", err, stdout)
	}
}

const taskStatsGolden = `1 checks: 0 ready, 1 fix, 0 error; 0 labelled answers
arbiter called in 0 check(s), skipped in 0

QUESTION  YES       DISPUTED  ARBITRATED
P_goal    0% (0/1)  0% (0/1)  0% (0/1)
P_ac      0% (0/1)  0% (0/1)  0% (0/1)

MODEL                                                  PROFILES  AGREEMENT   P50  P95  FAILED    ACCURACY  TOKENS (in/cached/out/reasoning)
gemini-decisions/gemini-decision-2 (snapshot unknown)  d2        100% (2/2)  0ms  0ms  0% (0/1)  -         0(+1?)/0(+1?)/0(+1?)/0(+1?) over 1 attempt(s)
typesafe/jev-latest (snapshot unknown)                 jev       100% (2/2)  0ms  0ms  0% (0/1)  -         0(+1?)/0(+1?)/0(+1?)/0(+1?) over 1 attempt(s)
consensus accuracy: -

task checks (wb task check)
1 checks: 1 ready, 0 fix, 0 error; 0 labelled answers
arbiter called in 1 check(s), skipped in 0

QUESTION                 YES         DISPUTED    ARBITRATED
AC1                      100% (1/1)  100% (1/1)  100% (1/1)
tests_exercise_criteria  100% (1/1)  0% (0/1)    0% (0/1)
report_matches_diff      100% (1/1)  0% (0/1)    0% (0/1)

MODEL                                                  PROFILES  AGREEMENT   P50  P95  FAILED    ACCURACY  TOKENS (in/cached/out/reasoning)
gemini-decisions/gemini-decision-2 (snapshot unknown)  d2        67% (2/3)   0ms  0ms  0% (0/2)  -         0(+2?)/0(+2?)/0(+2?)/0(+2?) over 2 attempt(s)
typesafe/jev-latest (snapshot unknown)                 jev       100% (3/3)  0ms  0ms  0% (0/2)  -         0(+2?)/0(+2?)/0(+2?)/0(+2?) over 2 attempt(s)

arbiter: failed 0% (0/1), p50 0ms, p95 0ms, accuracy -, tokens 0(+1?)/0(+1?)/0(+1?)/0(+1?) over 1 attempt(s)
  sided with gemini-decisions/gemini-decision-2 (snapshot unknown): 0% (0/1)
  sided with typesafe/jev-latest (snapshot unknown): 100% (1/1)
consensus accuracy: -
`
