package briefcheck

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/sneat-dev/wb/internal/wbconfig"
)

func TestCodexArbiterArgvIsTheApprovedReadOnlyShape(t *testing.T) {
	t.Parallel()
	got := CodexArbiterArgv("/tmp/x/work", "/tmp/x/schema.json", "/tmp/x/answer.json", "gpt-6-luna", "low")
	want := []string{
		"exec", "--ephemeral", "--ignore-user-config", "--skip-git-repo-check",
		"-s", "read-only", "-C", "/tmp/x/work", "-m", "gpt-6-luna",
		"--disable", "shell_tool", "--disable", "unified_exec", "--disable", "view_image",
		"--disable", "apps", "--disable", "plugins", "--disable", "browser_use",
		"--disable", "browser_use_external", "--disable", "computer_use", "--disable", "in_app_browser",
		"--disable", "image_generation", "--disable", "memories", "--disable", "multi_agent",
		"-c", `web_search="disabled"`,
		"-c", `approval_policy="never"`,
		"-c", `shell_environment_policy.inherit="core"`,
		"-c", `shell_environment_policy.exclude=["*KEY*","*TOKEN*","*SECRET*"]`,
		"-c", `model_reasoning_effort="low"`,
		"--output-schema", "/tmp/x/schema.json", "-o", "/tmp/x/answer.json",
		"--json", "--color", "never", "-",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv =\n%q\nwant\n%q", got, want)
	}
	for _, forbidden := range []string{"--add-dir", "workspace-write", "danger-full-access", "--dangerously-bypass-approvals-and-sandbox"} {
		for _, arg := range got {
			if arg == forbidden {
				t.Fatalf("argv contains %s", forbidden)
			}
		}
	}
	noEffort := CodexArbiterArgv("w", "s", "a", "m", "")
	if strings.Contains(strings.Join(noEffort, " "), "model_reasoning_effort") {
		t.Fatalf("argv without effort = %q", noEffort)
	}
}

// fakeCodex stands in for the codex process: it records each call, checks
// the private directory it was given, and writes the next queued answer.
type fakeCodex struct {
	mu      sync.Mutex
	answers []string
	stdout  string
	err     error
	calls   []Command
	workDir []string
	checks  []string
}

func (fake *fakeCodex) run(_ context.Context, command Command) ([]byte, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.calls = append(fake.calls, command)
	args := command.Args
	work := args[indexOf(args, "-C")+1]
	fake.workDir = append(fake.workDir, work)
	entries, readErr := os.ReadDir(work)
	info, statErr := os.Stat(work)
	parent, parentErr := os.Stat(filepath.Dir(work))
	if readErr != nil || statErr != nil || parentErr != nil || len(entries) != 0 || info.Mode().Perm() != 0o700 || parent.Mode().Perm() != 0o700 {
		fake.checks = append(fake.checks, "work directory is not a fresh empty private directory")
	}
	if schema, err := os.ReadFile(args[indexOf(args, "--output-schema")+1]); err != nil || !strings.Contains(string(schema), `"answers"`) {
		fake.checks = append(fake.checks, "schema missing")
	}
	if len(fake.answers) > 0 {
		answer := fake.answers[0]
		fake.answers = fake.answers[1:]
		if err := os.WriteFile(args[indexOf(args, "-o")+1], []byte(answer), 0o600); err != nil {
			return nil, err
		}
	}
	return []byte(fake.stdout), fake.err
}

func indexOf(values []string, value string) int {
	for index, candidate := range values {
		if candidate == value {
			return index
		}
	}
	return -1
}

func testCases(t *testing.T) []ArbiterCase {
	t.Helper()
	questions := mustQuestions(t, testStandard)
	return []ArbiterCase{{
		Question: questions.List[0],
		Votes: []QuestionVote{
			{Profile: "jev", Model: "jev-latest", Snapshot: "jev-1.14.0", P: 0.62},
			{Profile: "d2", Model: "gemini-decision-2", P: 0.41},
		},
	}}
}

func arbiterFor(t *testing.T, fake *fakeCodex, root string) Arbiter {
	t.Helper()
	deps := DefaultArbiterDeps()
	deps.LookPath = func(string) (string, error) { return "/fake/codex", nil }
	deps.Run = fake.run
	deps.TempRoot = root
	arbiter, err := NewArbiter(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-6-luna", Effort: "low"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	return arbiter
}

func TestArbiterSendsTheBriefRequesterWordsAndOnlyDisputedQuestionsOnStdin(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fake := &fakeCodex{
		answers: []string{`{"answers": {"P_goal": {"yes": false, "why": "No target is stated."}}}`},
		stdout:  `{"type":"item.completed"}` + "\n" + `{"type":"turn.completed","usage":{"input_tokens":4321,"cached_input_tokens":4000,"output_tokens":12}}` + "\nnot json\n",
	}
	original := "please fix the 403"
	reply, err := arbiterFor(t, fake, root).Arbitrate(context.Background(), "THE BRIEF TEXT", &original, testCases(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.checks) > 0 {
		t.Fatal(fake.checks)
	}
	call := fake.calls[0]
	if call.Path != "/fake/codex" || call.Args[len(call.Args)-1] != "-" || strings.Contains(strings.Join(call.Args, " "), "THE BRIEF TEXT") {
		t.Fatalf("command = %+v", call)
	}
	for _, fragment := range []string{"THE BRIEF TEXT", "please fix the 403", "The requester's own words", "## P_goal", "Is the goal concrete?", "Answer yes when: symptom and target named", "Answer no when: only an issue number", "Reviewer jev-1.14.0 voted yes, with probability 0.620 that", "Reviewer gemini-decision-2 voted no, with probability 0.410 that"} {
		if !strings.Contains(call.Stdin, fragment) {
			t.Fatalf("prompt lacks %q:\n%s", fragment, call.Stdin)
		}
	}
	if strings.Contains(call.Stdin, "P_ac") || strings.Contains(call.Stdin, "overall") {
		t.Fatalf("prompt carries undisputed questions:\n%s", call.Stdin)
	}
	if reply.PromptSHA256 != sha256Hex([]byte(call.Stdin)) || len(reply.Attempts) != 1 || *reply.Attempts[0].InputTokens != 4321 || *reply.Attempts[0].CachedInputTokens != 4000 || *reply.Attempts[0].OutputTokens != 12 || reply.Attempts[0].ReasoningTokens != nil || reply.Answers["P_goal"] != (ArbiterAnswer{Yes: false, Why: "No target is stated."}) {
		t.Fatalf("reply = %+v", reply)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("private directory left behind: %v", entries)
	}
}

func TestArbiterRetriesAMalformedAnswerOnceThenFails(t *testing.T) {
	t.Parallel()
	fake := &fakeCodex{answers: []string{`{"answers": {}}`, `{"answers": {"P_goal": {"yes": true, "why": "ok"}}}`}}
	reply, err := arbiterFor(t, fake, t.TempDir()).Arbitrate(context.Background(), "b", nil, testCases(t))
	if err != nil || len(reply.Attempts) != 2 || !reply.Answers["P_goal"].Yes || strings.Contains(fake.calls[0].Stdin, "<<<REQUESTER") {
		t.Fatalf("reply = %+v, err = %v", reply, err)
	}
	fake = &fakeCodex{answers: []string{`not json`, `{"answers": {"P_goal": {"why": "no verdict"}}}`}}
	reply, err = arbiterFor(t, fake, t.TempDir()).Arbitrate(context.Background(), "b", nil, testCases(t))
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Class != ClassMalformed || !strings.Contains(err.Error(), "no yes/no answer for P_goal") || len(reply.Attempts) != 2 {
		t.Fatalf("reply = %+v, err = %v", reply, err)
	}
}

func TestArbiterReportsEveryFailureWithoutLeavingItsDirectory(t *testing.T) {
	t.Parallel()
	failing := errors.New("disk full")
	cases := map[string]struct {
		mutate func(*ArbiterDeps)
		fake   *fakeCodex
		want   string
	}{
		"codex missing": {func(deps *ArbiterDeps) {
			deps.LookPath = func(string) (string, error) { return "", errors.New("not found") }
		}, &fakeCodex{}, "codex is not on PATH"},
		"temp directory": {func(deps *ArbiterDeps) {
			deps.files.mkdirTemp = func(string, string) (string, error) { return "", failing }
		}, &fakeCodex{}, "create private arbiter directory: disk full"},
		"work directory": {func(deps *ArbiterDeps) { deps.files.mkdir = func(string, os.FileMode) error { return failing } }, &fakeCodex{}, "create private arbiter directory: disk full"},
		"schema": {func(deps *ArbiterDeps) {
			deps.files.writeFile = func(string, []byte, os.FileMode) error { return failing }
		}, &fakeCodex{}, "write arbiter schema: disk full"},
		"no answer":       {func(*ArbiterDeps) {}, &fakeCodex{}, "codex wrote no answer"},
		"harness failure": {func(*ArbiterDeps) {}, &fakeCodex{err: &HarnessExitError{Code: 1}}, "codex exited with status 1"},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			deps := DefaultArbiterDeps()
			deps.LookPath = func(string) (string, error) { return "/fake/codex", nil }
			deps.Run = test.fake.run
			deps.TempRoot = root
			test.mutate(&deps)
			arbiter, _ := NewArbiter(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-6-luna"}, deps)
			if _, err := arbiter.Arbitrate(context.Background(), "b", nil, testCases(t)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
			if entries, _ := os.ReadDir(root); len(entries) != 0 {
				t.Fatalf("private directory left behind: %v", entries)
			}
		})
	}
}

// Ruling 6: the host arbiter is codex running an allowlisted model only.
func TestNewArbiterAcceptsOnlyCodexWithAnApprovedModel(t *testing.T) {
	t.Parallel()
	if _, err := NewArbiter(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderTypesafe}, DefaultArbiterDeps()); err == nil || !strings.Contains(err.Error(), "use codex") {
		t.Fatalf("err = %v", err)
	}
	if _, err := NewArbiter(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-5"}, DefaultArbiterDeps()); err == nil || !strings.Contains(err.Error(), `arbiter model "gpt-5" is not approved`) {
		t.Fatalf("err = %v", err)
	}
}

// Ruling 6: the arbiter's environment is an allowlist without the voters'
// keys, and the process never sees anything else.
func TestArbiterRunsWithAMinimalEnvironmentWithoutVoterKeys(t *testing.T) {
	t.Parallel()
	environ := []string{"PATH=/bin", "HOME=/h", "CODEX_HOME=/h/.codex", "TMPDIR=/t", "LANG=C", "LC_ALL=C", "HTTPS_PROXY=http://p", "no_proxy=x",
		"JEV_API_KEY=secret", "GEMINI_API_KEY=secret", "AWS_SECRET_ACCESS_KEY=s", "GITHUB_TOKEN=t", "SSH_AUTH_SOCK=/s", "HTTP_PROXY=http://voterkey", "NOEQUALS"}
	got := ArbiterEnvironment(environ, []string{"JEV_API_KEY", "HTTP_PROXY"})
	want := []string{"PATH=/bin", "HOME=/h", "CODEX_HOME=/h/.codex", "TMPDIR=/t", "LANG=C", "LC_ALL=C", "HTTPS_PROXY=http://p", "no_proxy=x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("environment = %q", got)
	}
	if empty := ArbiterEnvironment(nil, nil); empty == nil || len(empty) != 0 {
		t.Fatalf("empty environment = %#v", empty)
	}
	fake := &fakeCodex{answers: []string{`{"answers": {"P_goal": {"yes": true, "why": "ok"}}}`}}
	deps := DefaultArbiterDeps()
	deps.LookPath = func(string) (string, error) { return "/fake/codex", nil }
	deps.Run = fake.run
	deps.TempRoot = t.TempDir()
	deps.Environ = func() []string { return environ }
	deps.ExcludeEnv = []string{"JEV_API_KEY"}
	arbiter, _ := NewArbiter(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-6-luna"}, deps)
	if _, err := arbiter.Arbitrate(context.Background(), "b", nil, testCases(t)); err != nil {
		t.Fatal(err)
	}
	if env := strings.Join(fake.calls[0].Env, " "); strings.Contains(env, "secret") || strings.Contains(env, "GITHUB_TOKEN") || !strings.Contains(env, "CODEX_HOME=/h/.codex") {
		t.Fatalf("env = %q", env)
	}
}

func TestHarnessExitErrorWithoutDiagnosticsNamesTheStatus(t *testing.T) {
	t.Parallel()
	if got := (&HarnessExitError{Code: 3}).Error(); got != "codex exited with status 3" {
		t.Fatalf("message = %q", got)
	}
}

func TestTailBufferKeepsTheEnd(t *testing.T) {
	t.Parallel()
	buffer := &tailBuffer{limit: 4}
	_, _ = buffer.Write([]byte("abc"))
	if n, err := buffer.Write([]byte("defg")); n != 4 || err != nil || string(buffer.data) != "defg" {
		t.Fatalf("buffer = %q", buffer.data)
	}
}

// Ruling 7: votes on either side of one half reach the arbiter distinct.
func TestArbiterPromptCarriesEachVoteAndItsFullProbability(t *testing.T) {
	t.Parallel()
	cases := []ArbiterCase{{Question: Question{Key: "P_goal", Type: TypeNoul, Instructions: "Q?"}, Votes: []QuestionVote{{Model: "a", P: 0.499}, {Model: "b", P: 0.501}, {Model: "c", P: 0.123456}}}}
	prompt := ArbiterPrompt("brief", nil, cases)
	for _, fragment := range []string{"Reviewer a voted no, with probability 0.499 ", "Reviewer b voted yes, with probability 0.501 ", "Reviewer c voted no, with probability 0.123456 "} {
		if !strings.Contains(prompt, fragment) {
			t.Fatalf("prompt lacks %q:\n%s", fragment, prompt)
		}
	}
	if FormatProbability(0.5) != "0.500" || FormatProbability(1) != "1.000" {
		t.Fatal(FormatProbability(0.5), FormatProbability(1))
	}
}

// Ruling 8: a killed arbiter still records its attempt, with every token
// count unknown rather than zero.
func TestAKilledArbiterRecordsItsAttemptWithUnknownUsage(t *testing.T) {
	t.Parallel()
	deps := DefaultArbiterDeps()
	deps.LookPath = func(string) (string, error) { return "/fake/codex", nil }
	deps.Run = (&fakeCodex{err: context.DeadlineExceeded}).run
	deps.TempRoot = t.TempDir()
	arbiter, err := NewArbiter(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-6-luna"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := arbiter.Arbitrate(context.Background(), "b", nil, testCases(t))
	if !errors.Is(err, context.DeadlineExceeded) || len(reply.Attempts) != 1 || reply.Attempts[0].Usage != (Usage{}) {
		t.Fatalf("reply = %+v, err = %v", reply, err)
	}
	raw, _ := json.Marshal(reply.Attempts[0])
	if string(raw) != `{"input_tokens":null,"cached_input_tokens":null,"output_tokens":null,"reasoning_tokens":null}` {
		t.Fatalf("attempt = %s", raw)
	}
}
