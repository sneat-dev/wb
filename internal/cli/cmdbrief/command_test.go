package cmdbrief

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

const testStandard = `{"P_goal": {"type": "noul", "instructions": "Goal?", "criteria": {"true": "named", "false": "vague"}},
 "P_ac": {"type": "noul", "instructions": "Testable?"},
 "overall": {"type": "score", "instructions": "How ready?", "criteria": ["bad", "good"]}}`

type codedError struct {
	code    int
	message string
}

func (err *codedError) Error() string { return err.message }

func exitCode(err error) int {
	var coded *codedError
	if errors.As(err, &coded) {
		return coded.code
	}
	if err != nil {
		return -1
	}
	return 0
}

func testRuntime() shared.Runtime {
	return shared.Runtime{
		Flags:     func() shared.Flags { return shared.Flags{ProjectsRoot: "/projects"} },
		ExitError: func(code int, message string) error { return &codedError{code: code, message: message} },
	}
}

// fixedProvider answers every noul question with p and every score with 1.
type fixedProvider struct{ p map[string]float64 }

func (provider fixedProvider) Ask(_ context.Context, _ string, questions briefcheck.Questions) (briefcheck.Response, error) {
	answers := map[string]briefcheck.Answer{}
	for _, question := range questions.List {
		if question.Type == briefcheck.TypeScore {
			score := 1.0
			answers[question.Key] = briefcheck.Answer{Type: question.Type, Score: &score}
			continue
		}
		p := provider.p[question.Key]
		answers[question.Key] = briefcheck.Answer{Type: question.Type, P: &p}
	}
	return briefcheck.Response{Answers: answers, RequestSHA256: "request-sha", Attempts: []briefcheck.Attempt{{HTTPStatus: 200}}, HTTPStatus: 200}, nil
}

type fixedArbiter struct {
	mu       sync.Mutex
	original []*string
}

func (arbiter *fixedArbiter) Arbitrate(_ context.Context, _ string, original *string, cases []briefcheck.ArbiterCase) (briefcheck.ArbiterReply, error) {
	arbiter.mu.Lock()
	arbiter.original = append(arbiter.original, original)
	arbiter.mu.Unlock()
	answers := map[string]briefcheck.ArbiterAnswer{}
	for _, item := range cases {
		answers[item.Question.Key] = briefcheck.ArbiterAnswer{Yes: true, Why: "the brief names the target"}
	}
	return briefcheck.ArbiterReply{PromptSHA256: "arbiter-prompt-sha", Answers: answers, Attempts: []briefcheck.Attempt{{}}, Isolation: briefcheck.IsolationFeatureList}, nil
}

type harness struct {
	t        *testing.T
	deps     Dependencies
	files    map[string]string
	store    string
	answers  map[string]map[string]float64
	arbiter  *fixedArbiter
	decision wbconfig.Decisions
	briefs   wbconfig.Briefs
	prompts  map[string]string
	excluded []string
	// missingKey names the one key variable Getenv reports unset.
	missingKey string
}

func yesTo(keys ...string) map[string]float64 {
	answers := map[string]float64{"P_goal": 0.1, "P_ac": 0.1}
	for _, key := range keys {
		answers[key] = 0.9
	}
	return answers
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		t:       t,
		files:   map[string]string{"/q.json": testStandard, "/work/brief.md": "# Brief\nFix the 403.\n", "/prompt.txt": "please fix the 403"},
		store:   filepath.Join(t.TempDir(), "briefs"),
		answers: map[string]map[string]float64{"jev": yesTo("P_goal", "P_ac"), "d2": yesTo("P_goal", "P_ac")},
		arbiter: &fixedArbiter{},
		prompts: map[string]string{},
		decision: wbconfig.Decisions{Profiles: map[string]wbconfig.DecisionProfile{
			"jev":  {Provider: wbconfig.DecisionProviderTypesafe, Model: "jev-latest", APIKeyEnv: "JEV_API_KEY", Timeout: time.Second},
			"d2":   {Provider: wbconfig.DecisionProviderGemini, Model: "gemini-decision-2", APIKeyEnv: "GEMINI_API_KEY"},
			"luna": {Provider: wbconfig.DecisionProviderCodex, Model: "gpt-6-luna", Effort: "low"},
		}},
		briefs: wbconfig.Briefs{Standard: "/q.json", MinResponses: 2, Arbiter: "luna"},
	}
	clock := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	ids := 0
	h.deps = Dependencies{
		DefaultConfigPath: func() string { return "/config/wb.yaml" },
		LoadConfig: func(path string) (wbconfig.Decisions, wbconfig.Briefs, error) {
			if path == "/bad.yaml" {
				return wbconfig.Decisions{}, wbconfig.Briefs{}, errors.New("/bad.yaml: decisions: unknown field")
			}
			briefs := h.briefs
			if briefs.Store == "" {
				briefs.Store = h.store
			}
			return h.decision, briefs, nil
		},
		NewProvider: func(profile wbconfig.DecisionProfile) (briefcheck.Provider, error) {
			for name, candidate := range h.decision.Profiles {
				if candidate == profile {
					return fixedProvider{p: h.answers[name]}, nil
				}
			}
			return nil, errors.New("unknown profile")
		},
		NewArbiter: func(_ wbconfig.DecisionProfile, exclude []string) (briefcheck.Arbiter, error) {
			h.excluded = exclude
			return h.arbiter, nil
		},
		ReadFile: func(path string) ([]byte, error) {
			content, ok := h.files[path]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(content), nil
		},
		OriginalPrompt: func(_ context.Context, root, dir string) (string, bool) {
			if root != "/projects" {
				return "", false
			}
			body, ok := h.prompts[dir]
			return body, ok
		},
		Getenv: func(name string) string {
			if name == "" || name == h.missingKey {
				return ""
			}
			return "set"
		},
		StoreDir: func(string) (string, error) { return h.store, nil },
		Run:      briefcheck.Run,
		Now:      func() time.Time { return clock },
		NewID: func() string {
			ids++
			return fmt.Sprintf("brief-%024d", ids)
		},
		Version: "test",
	}
	return h
}

func (h *harness) run(stdin string, args ...string) (string, string, error) {
	command := New(testRuntime(), h.deps)
	var stdout, stderr bytes.Buffer
	command.SetIn(strings.NewReader(stdin))
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SilenceUsage, command.SilenceErrors = true, true
	command.SetArgs(args)
	err := command.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

func (h *harness) records() briefcheck.Records {
	h.t.Helper()
	records, err := briefcheck.Store{Dir: h.store}.Read()
	if err != nil {
		h.t.Fatal(err)
	}
	return records
}

func TestCheckReadyPrintsTheTableAndEndsWithTheCheckID(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	stdout, _, err := h.run("", "check", "/work/brief.md")
	if exitCode(err) != 0 {
		t.Fatalf("err = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if lines[len(lines)-1] != "check: brief-000000000000000000000001" || !strings.Contains(stdout, "QUESTION") || !strings.Contains(stdout, "READY  2 responses (minimum 2), unanimous") || !strings.Contains(stdout, "mean 1.00") {
		t.Fatalf("stdout =\n%s", stdout)
	}
	if len(h.arbiter.original) != 0 {
		t.Fatal("the arbiter was called without a dispute")
	}
}

func TestCheckRecordsTheBriefInFullWithEveryDigest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.answers["d2"] = yesTo("P_goal")
	stdout, _, err := h.run("", "check", "/work/brief.md", "--original-prompt", "/prompt.txt", "--tag", "pilot", "--tag", "v2", "--source", "orchestrator", "--json")
	if exitCode(err) != 0 {
		t.Fatalf("err = %v\n%s", err, stdout)
	}
	records := h.records()
	if len(records.Checks) != 1 {
		t.Fatalf("records = %+v", records)
	}
	record := records.Checks[0]
	if record.Brief.Text != "# Brief\nFix the 403.\n" || record.Brief.SHA256 != briefcheck.NewText("", record.Brief.Text).SHA256 || record.Brief.Path != "/work/brief.md" {
		t.Fatalf("brief = %+v", record.Brief)
	}
	if record.OriginalPrompt == nil || record.OriginalPrompt.Text != "please fix the 403" || record.OriginalPrompt.SHA256 != briefcheck.NewText("", "please fix the 403").SHA256 {
		t.Fatalf("original prompt = %+v", record.OriginalPrompt)
	}
	if record.StandardSHA256 != briefcheck.NewText("", testStandard).SHA256 || record.StandardPath != "/q.json" {
		t.Fatalf("standard = %s %s", record.StandardPath, record.StandardSHA256)
	}
	if record.Questions[0].Version == "" || record.Voters[0].RequestSHA256 != "request-sha" || record.Arbiter.PromptSHA256 != "arbiter-prompt-sha" {
		t.Fatalf("digests = %+v %+v %+v", record.Questions[0], record.Voters[0], record.Arbiter)
	}
	if strings.Join(record.Tags, ",") != "pilot,v2" || record.Source != "orchestrator" || record.WBVersion != "test" {
		t.Fatalf("labels = %+v", record)
	}
	if *h.arbiter.original[0] != "please fix the 403" {
		t.Fatalf("arbiter original prompt = %v", h.arbiter.original)
	}
	var view map[string]any
	if err := json.Unmarshal([]byte(stdout), &view); err != nil {
		t.Fatal(err)
	}
	if view["check_id"] != record.CheckID || view["brief_sha256"] != record.Brief.SHA256 || view["original_prompt_sha256"] != record.OriginalPrompt.SHA256 || strings.Contains(stdout, "Fix the 403") || strings.Contains(stdout, "the brief names the target") {
		t.Fatalf("json = %s", stdout)
	}
	if info, err := os.Stat(filepath.Join(h.store, "checks.jsonl")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("store file: %v %v", info, err)
	}
}

func TestCheckFixAndErrorExitWithFindings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.answers["jev"], h.answers["d2"] = yesTo("P_goal"), yesTo("P_goal")
	stdout, _, err := h.run("", "check", "/work/brief.md")
	if exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "FIX (1 agreed no, 0 disputed)") || !strings.Contains(stdout, "Agreed no: P_ac") {
		t.Fatalf("fix: err = %v\n%s", err, stdout)
	}
	h.decision.Profiles["d2"] = wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderGemini, Model: "broken", APIKeyEnv: "GEMINI_API_KEY"}
	_, _, err = h.run("", "check", "/work/brief.md", "--arbitrate", "never", "--min-responses", "1", "--profile", "jev")
	if exitCode(err) != shared.ExitFindings {
		t.Fatalf("single fix: err = %v", err)
	}
	h.answers["jev"] = yesTo("P_goal", "P_ac")
	stdout, _, err = h.run("", "check", "/work/brief.md", "--arbitrate", "never", "--profile", "jev", "--profile", "jev", "--min-responses", "1", "--timeout", "5s")
	if exitCode(err) != 0 || !strings.Contains(stdout, "READY  1 responses (minimum 1)") {
		t.Fatalf("lone ready: err = %v\n%s", err, stdout)
	}
	h.deps.Run = func(context.Context, briefcheck.Plan, func() time.Time) briefcheck.Outcome {
		return briefcheck.Outcome{Status: briefcheck.StatusError, Error: "1 of 2 providers answered", Voters: []briefcheck.VoterResult{{Profile: "d2", ErrorClass: "timeout", Error: "timed out after 1s"}}, Arbiter: &briefcheck.ArbiterResult{Profile: "luna", ErrorClass: "failed", Error: "quota"}}
	}
	stdout, _, err = h.run("", "check", "/work/brief.md")
	if exitCode(err) != shared.ExitFindings || err.Error() != "brief check failed: 1 of 2 providers answered" || !strings.Contains(stdout, "ERROR  0 responses") || !strings.Contains(stdout, "failed: d2 (timeout)") || !strings.Contains(stdout, "arbiter luna failed (failed): quota") || !strings.Contains(stdout, "error: 1 of 2") {
		t.Fatalf("error: err = %v\n%s", err, stdout)
	}
}

func TestCheckReportsTheArbiterRulingOnADispute(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.answers["d2"] = yesTo("P_goal")
	h.prompts["/work"] = "the worktree's original prompt"
	stdout, _, err := h.run("", "check", "/work/brief.md")
	if exitCode(err) != 0 || !strings.Contains(stdout, "yes (arbiter)") || !strings.Contains(stdout, "arbiter luna decided P_ac (isolation: feature_list)") || !strings.Contains(stdout, "Arbiter on P_ac: yes (reasoning: wb brief show brief-000000000000000000000001)") || strings.Contains(stdout, "the brief names the target") {
		t.Fatalf("err = %v\n%s", err, stdout)
	}
	if record := h.records().Checks[0]; record.OriginalPrompt == nil || record.OriginalPrompt.Path != "worktree:/work" || record.OriginalPrompt.Text != "the worktree's original prompt" {
		t.Fatalf("original prompt = %+v", record.OriginalPrompt)
	}
	_, _, err = h.run("", "check", "/work/brief.md", "--arbitrate", "never")
	if exitCode(err) != shared.ExitFindings {
		t.Fatalf("disputed without arbiter: err = %v", err)
	}
	stdout, _, _ = h.run("", "check", "/work/brief.md", "--arbitrate", "never")
	if !strings.Contains(stdout, "Disputed: P_ac (d2 0.10, jev 0.90)") {
		t.Fatalf("stdout =\n%s", stdout)
	}
}

func TestCheckFindsTheOriginalPromptOnlyWhereOneIsRecorded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.prompts["/elsewhere"] = "named worktree prompt"
	if _, _, err := h.run("# Brief\n", "check", "-"); exitCode(err) != 0 {
		t.Fatal(err)
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--worktree", "/elsewhere"); exitCode(err) != 0 {
		t.Fatal(err)
	}
	if _, _, err := h.run("prompt from stdin", "check", "/work/brief.md", "--original-prompt", "-"); exitCode(err) != 0 {
		t.Fatal(err)
	}
	checks := h.records().Checks
	if checks[0].OriginalPrompt != nil || checks[0].Brief.Path != "-" {
		t.Fatalf("stdin brief = %+v", checks[0])
	}
	if checks[1].OriginalPrompt == nil || checks[1].OriginalPrompt.Text != "named worktree prompt" {
		t.Fatalf("--worktree = %+v", checks[1].OriginalPrompt)
	}
	if checks[2].OriginalPrompt == nil || checks[2].OriginalPrompt.Text != "prompt from stdin" || checks[2].OriginalPrompt.Path != "-" {
		t.Fatalf("stdin prompt = %+v", checks[2].OriginalPrompt)
	}
	raw, _ := os.ReadFile(filepath.Join(h.store, "checks.jsonl"))
	if !strings.Contains(strings.Split(string(raw), "\n")[0], `"original_prompt":null`) {
		t.Fatalf("absent original prompt is not null: %s", raw)
	}
}

func TestCheckRejectsUsageErrorsBeforeAskingAnyModel(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mutate func(*harness)
		stdin  string
		args   []string
		want   string
	}{
		"timeout":           {nil, "", []string{"check", "/work/brief.md", "--timeout", "0s"}, "--timeout must be positive"},
		"consensus":         {nil, "", []string{"check", "/work/brief.md", "--consensus", "most"}, "--consensus must be unanimous or majority"},
		"min responses":     {nil, "", []string{"check", "/work/brief.md", "--min-responses", "0"}, "--min-responses must be at least 1"},
		"two stdins":        {nil, "", []string{"check", "-", "--original-prompt", "-"}, "cannot both be read from stdin"},
		"config":            {nil, "", []string{"check", "/work/brief.md", "--config", "/bad.yaml"}, "unknown field"},
		"no standard":       {func(h *harness) { h.briefs.Standard = "" }, "", []string{"check", "/work/brief.md"}, "no standard: pass --standard"},
		"standard stdin":    {nil, "", []string{"check", "/work/brief.md", "--standard", "-"}, "must be a file, not stdin"},
		"standard missing":  {nil, "", []string{"check", "/work/brief.md", "--standard", "/absent.json"}, "read standard /absent.json"},
		"standard invalid":  {func(h *harness) { h.files["/bad.json"] = `{"a": 1}` }, "", []string{"check", "/work/brief.md", "--standard", "/bad.json"}, "standard /bad.json"},
		"no voters":         {func(h *harness) { h.decision.Profiles = map[string]wbconfig.DecisionProfile{} }, "", []string{"check", "/work/brief.md"}, "no voting decision profile is configured in /config/wb.yaml; configured profiles: (none)"},
		"unknown voter":     {nil, "", []string{"check", "/work/brief.md", "--profile", "jev,ghost"}, "--profile"},
		"broken provider":   {func(h *harness) { h.deps.NewProvider = failingProvider }, "", []string{"check", "/work/brief.md"}, "decision profile"},
		"broken arbiter":    {func(h *harness) { h.deps.NewArbiter = failingArbiter }, "", []string{"check", "/work/brief.md"}, `arbiter "luna"`},
		"unreachable min":   {nil, "", []string{"check", "/work/brief.md", "--min-responses", "4"}, "can never be met by 2 distinct voter(s)"},
		"unreachable alone": {nil, "", []string{"check", "/work/brief.md", "--min-responses", "2", "--arbitrate", "never", "--profile", "jev"}, "can never be met by 1 distinct voter(s);"},
		"brief missing":     {nil, "", []string{"check", "/absent.md"}, "read brief /absent.md"},
		"brief empty":       {nil, "  \n", []string{"check", "-"}, "brief stdin is empty"},
		"brief too large":   {nil, strings.Repeat("x", maxInputBytes+1), []string{"check", "-"}, "is larger than"},
		"prompt missing":    {nil, "", []string{"check", "/work/brief.md", "--original-prompt", "/absent.txt"}, "read original prompt /absent.txt"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			if test.mutate != nil {
				test.mutate(h)
			}
			asked := false
			run := h.deps.Run
			h.deps.Run = func(ctx context.Context, plan briefcheck.Plan, now func() time.Time) briefcheck.Outcome {
				asked = true
				return run(ctx, plan, now)
			}
			_, _, err := h.run(test.stdin, test.args...)
			if exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), test.want) || asked {
				t.Fatalf("err = %v (code %d), asked = %v; want usage %q", err, exitCode(err), asked, test.want)
			}
		})
	}
}

func failingProvider(wbconfig.DecisionProfile) (briefcheck.Provider, error) {
	return nil, errors.New("unsupported")
}

func failingArbiter(wbconfig.DecisionProfile, []string) (briefcheck.Arbiter, error) {
	return nil, errors.New("unsupported")
}

func failingStoreDir(string) (string, error) { return "", errors.New("no home") }

func noStoreConfig(h *harness) func(string) (wbconfig.Decisions, wbconfig.Briefs, error) {
	return func(string) (wbconfig.Decisions, wbconfig.Briefs, error) { return h.decision, h.briefs, nil }
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed pipe") }

// Round 2 ruling 7: a store that cannot take the record, or a voter without
// its key, stops the check with exit 1 before any model is asked.
func TestCheckRefusesToPayWithoutAWritableStoreOrEveryKey(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.store = filepath.Join(blocker, "briefs")
	asked := false
	h.deps.Run = func(context.Context, briefcheck.Plan, func() time.Time) briefcheck.Outcome {
		asked = true
		return briefcheck.Outcome{}
	}
	stdout, _, err := h.run("", "check", "/work/brief.md")
	if exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "create brief store") || !strings.Contains(err.Error(), "no model was asked") || asked || stdout != "" {
		t.Fatalf("store: err = %v, asked %v, stdout %q", err, asked, stdout)
	}
	readOnly := filepath.Join(t.TempDir(), "briefs")
	if err := os.Mkdir(readOnly, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readOnly, "checks.jsonl"), nil, 0o400); err != nil {
		t.Fatal(err)
	}
	h.store = readOnly
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != shared.ExitFindings || !strings.Contains(err.Error(), "open brief store") || asked {
		t.Fatalf("read-only store: err = %v, asked %v", err, asked)
	}
	h = newHarness(t)
	h.missingKey = "GEMINI_API_KEY"
	h.deps.Run = func(context.Context, briefcheck.Plan, func() time.Time) briefcheck.Outcome {
		asked = true
		return briefcheck.Outcome{}
	}
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != shared.ExitFindings || err.Error() != `decision profile "d2": GEMINI_API_KEY is not set; no model was asked` || asked {
		t.Fatalf("missing key: err = %v, asked %v", err, asked)
	}
}

func TestCheckKeepsTheVerdictWhenItsRecordOrOutputFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The store passed its preflight, then became unusable during the calls.
	h.deps.Run = func(ctx context.Context, plan briefcheck.Plan, now func() time.Time) briefcheck.Outcome {
		if err := os.RemoveAll(h.store); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(h.store, nil, 0o600); err != nil {
			t.Error(err)
		}
		return briefcheck.Run(ctx, plan, now)
	}
	stdout, stderr, err := h.run("", "check", "/work/brief.md")
	if exitCode(err) != 0 || !strings.Contains(stderr, "wb brief check: warning: ") || !strings.Contains(stdout, "READY") {
		t.Fatalf("err = %v, stderr = %q", err, stderr)
	}
	command := New(testRuntime(), newHarness(t).deps)
	command.SetOut(failingWriter{})
	command.SetErr(io.Discard)
	command.SilenceUsage, command.SilenceErrors = true, true
	command.SetArgs([]string{"check", "/work/brief.md"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "closed pipe") {
		t.Fatalf("write failure = %v", err)
	}
}

func TestShowPrintsTheStoredRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.answers["d2"] = yesTo("P_goal")
	if _, _, err := h.run("", "check", "/work/brief.md", "--original-prompt", "/prompt.txt", "--tag", "pilot", "--source", "orchestrator"); exitCode(err) != 0 {
		t.Fatal(err)
	}
	id := "brief-000000000000000000000001"
	stdout, _, err := h.run("", "show", id)
	for _, want := range []string{"check_id: " + id, "source: orchestrator", "tags: pilot", "standard: /q.json sha256 ", "request jev: sha256 request-sha", "arbiter prompt: sha256 arbiter-prompt-sha", "## Brief (/work/brief.md, 21 bytes, sha256 ", "Fix the 403.", "## Original prompt (/prompt.txt", "please fix the 403\n", "## Check", "check: " + id, "Arbiter on P_ac: yes. the brief names the target"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("show lacks %q (err %v):\n%s", want, err, stdout)
		}
	}
	stdout, _, err = h.run("", "show", id, "--format", "json")
	var record briefcheck.CheckRecord
	if exitCode(err) != 0 || json.Unmarshal([]byte(stdout), &record) != nil || record.Brief.Text != "# Brief\nFix the 403.\n" || record.CheckID != id {
		t.Fatalf("json show: err = %v\n%s", err, stdout)
	}
}

func TestShowWithoutTagsOrOriginalPromptSaysNoneRecorded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.deps.Run = func(context.Context, briefcheck.Plan, func() time.Time) briefcheck.Outcome {
		return briefcheck.Outcome{Status: briefcheck.StatusError, Error: "no providers", Voters: []briefcheck.VoterResult{{Profile: "jev"}}, Arbiter: &briefcheck.ArbiterResult{Profile: "luna"}}
	}
	h.files["/work/brief.md"] = "no trailing newline"
	_, _, _ = h.run("", "check", "/work/brief.md")
	stdout, _, err := h.run("", "show", "brief-000000000000000000000001")
	if exitCode(err) != 0 || !strings.Contains(stdout, "## Original prompt\n(none recorded)") || strings.Contains(stdout, "tags:") || strings.Contains(stdout, "request jev") || strings.Contains(stdout, "arbiter prompt") || !strings.Contains(stdout, "no trailing newline\n") {
		t.Fatalf("err = %v\n%s", err, stdout)
	}
}

func TestShowRejectsUnknownChecksAndUnreadableStores(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if _, _, err := h.run("", "show", "brief-unknown"); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), "no recorded brief check brief-unknown") {
		t.Fatalf("unknown: %v", err)
	}
	if _, _, err := h.run("", "show", "x", "--config", "/bad.yaml"); exitCode(err) != shared.ExitUsage {
		t.Fatalf("config: %v", err)
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.store = blocker
	if _, _, err := h.run("", "show", "x"); exitCode(err) != shared.ExitFindings {
		t.Fatalf("unreadable: %v", err)
	}
}
