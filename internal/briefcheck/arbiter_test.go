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
	got := CodexArbiterArgv("/tmp/x/work", "/tmp/x/schema.json", "/tmp/x/answer.json", "gpt-6-luna", "low", []string{"shell_tool", "apps"})
	want := []string{
		"exec", "--ephemeral", "--ignore-user-config", "--skip-git-repo-check",
		"-s", "read-only", "-C", "/tmp/x/work", "-m", "gpt-6-luna",
		"--disable", "shell_tool", "--disable", "apps",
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
	noEffort := CodexArbiterArgv("w", "s", "a", "m", "", nil)
	if strings.Contains(strings.Join(noEffort, " "), "model_reasoning_effort") {
		t.Fatalf("argv without effort = %q", noEffort)
	}
}

// fakeListing is a `codex features list` in its real shape.
const fakeListing = "shell_tool                 stable             true\nguardian_approval          stable             true\nchronicle                  under development  false\nguardianv2.thread_context  removed            false\n"

// fakeCodex stands in for the codex process: it answers `features list` and
// `--version`, records each decision call, checks the private directory it
// was given, and writes the next queued answer.
type fakeCodex struct {
	mu          sync.Mutex
	answers     []string
	stdout      string
	err         error
	listing     *string
	listingErr  error
	version     string
	versionErr  error
	calls       []Command
	inspections []Command
	workDir     []string
	checks      []string
}

func (fake *fakeCodex) run(_ context.Context, command Command) ([]byte, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	switch command.Args[0] {
	case "features":
		fake.inspections = append(fake.inspections, command)
		if fake.listing == nil {
			return []byte(fakeListing), fake.listingErr
		}
		return []byte(*fake.listing), fake.listingErr
	case "--version":
		fake.inspections = append(fake.inspections, command)
		return []byte(fake.version), fake.versionErr
	}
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
	if disabled := strings.Join(call.Args, " "); !strings.Contains(disabled, "--disable shell_tool --disable chronicle --disable guardianv2.thread_context -c") || strings.Contains(disabled, "guardian_approval") || reply.Isolation != IsolationFeatureList {
		t.Fatalf("isolation %q, argv %q", reply.Isolation, call.Args)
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
	if !errors.As(err, &providerErr) || providerErr.Class != ClassMalformed || providerErr.Message != "malformed arbiter answer twice" || !strings.Contains(providerErr.Detail, "answer for P_goal: missing field") || len(reply.Attempts) != 2 {
		t.Fatalf("reply = %+v, err = %v", reply, err)
	}
}

func TestArbiterReportsEveryFailureWithoutLeavingItsDirectory(t *testing.T) {
	t.Parallel()
	failing := errors.New("disk full")
	huge := `{"answers": {"P_goal": {"yes": true, "why": "` + strings.Repeat("x", maxAnswerBytes) + `"}}}`
	cases := map[string]struct {
		mutate   func(*ArbiterDeps)
		fake     *fakeCodex
		want     string
		attempts int
	}{
		"codex missing": {func(deps *ArbiterDeps) {
			deps.LookPath = func(string) (string, error) { return "", errors.New("not found") }
		}, &fakeCodex{}, "codex is not on PATH", 0},
		"temp directory": {func(deps *ArbiterDeps) {
			deps.files.mkdirTemp = func(string, string) (string, error) { return "", failing }
		}, &fakeCodex{}, "arbiter preparation failed", 0},
		"work directory": {func(deps *ArbiterDeps) { deps.files.mkdir = func(string, os.FileMode) error { return failing } }, &fakeCodex{}, "arbiter preparation failed", 0},
		"schema": {func(deps *ArbiterDeps) {
			deps.files.writeFile = func(string, []byte, os.FileMode) error { return failing }
		}, &fakeCodex{}, "arbiter preparation failed", 0},
		"not started":     {func(*ArbiterDeps) {}, &fakeCodex{err: &HarnessStartError{Err: failing}}, "arbiter preparation failed", 0},
		"no answer":       {func(*ArbiterDeps) {}, &fakeCodex{}, "codex wrote no answer", 1},
		"answer too big":  {func(*ArbiterDeps) {}, &fakeCodex{answers: []string{huge}}, "arbiter answer larger than the limit", 1},
		"harness failure": {func(*ArbiterDeps) {}, &fakeCodex{err: &HarnessExitError{Code: 1}}, "codex exited 1; check `codex login status`", 1},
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
			// Round 2 rulings 8 and 9: a failure before the process started
			// is no attempt, and every message is fixed text.
			var providerErr *ProviderError
			reply, err := arbiter.Arbitrate(context.Background(), "b", nil, testCases(t))
			if !errors.As(err, &providerErr) || providerErr.Message != test.want || len(reply.Attempts) != test.attempts || strings.Contains(providerErr.Message, "disk full") {
				t.Fatalf("err = %v, attempts %d, want %q and %d", err, len(reply.Attempts), test.want, test.attempts)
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
		"OPENAI_API_KEY=o", "CODEX_API_KEY=c", "SSL_CERT_FILE=/ca.pem", "CODEX_CA_CERTIFICATE=/codex-ca.pem",
		"JEV_API_KEY=secret", "GEMINI_API_KEY=secret", "AWS_SECRET_ACCESS_KEY=s", "GITHUB_TOKEN=t", "SSH_AUTH_SOCK=/s", "HTTP_PROXY=http://voterkey", "NOEQUALS"}
	// Round 2 ruling 10: codex's own credentials and TLS trust pass; a voter
	// key variable stays out even when it is one of them.
	got := ArbiterEnvironment(environ, []string{"JEV_API_KEY", "HTTP_PROXY", "CODEX_API_KEY"})
	want := []string{"PATH=/bin", "HOME=/h", "CODEX_HOME=/h/.codex", "TMPDIR=/t", "LANG=C", "LC_ALL=C", "HTTPS_PROXY=http://p", "no_proxy=x",
		"OPENAI_API_KEY=o", "SSL_CERT_FILE=/ca.pem", "CODEX_CA_CERTIFICATE=/codex-ca.pem"}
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
	if got := (&HarnessExitError{Code: 3}).Error(); got != "codex exited 3; check `codex login status`" {
		t.Fatalf("message = %q", got)
	}
	start := &HarnessStartError{Err: os.ErrPermission}
	if !errors.Is(start, os.ErrPermission) || !strings.HasPrefix(start.Error(), "codex did not start: ") {
		t.Fatalf("start error = %v", start)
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

// Round 1 ruling 8: a killed arbiter still records its attempt, with every token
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

// Round 2 ruling 10: the arbiter disables every feature codex lists except
// the kept ones; a listing it cannot read fails arbitration before any model
// is asked; a codex that cannot list features gets the deny list only on a
// verified version.
func TestArbiterIsolationComesFromTheFeatureListOrFails(t *testing.T) {
	t.Parallel()
	listing := func(text string) *string { return &text }
	answer := []string{`{"answers": {"P_goal": {"yes": true, "why": "ok"}}}`}
	cases := map[string]struct {
		fake      *fakeCodex
		isolation string
	}{
		"listed":                 {&fakeCodex{answers: answer}, IsolationFeatureList},
		"empty listing":          {&fakeCodex{answers: answer, listing: listing("")}, ""},
		"only kept features":     {&fakeCodex{answers: answer, listing: listing("guardian_approval stable true\n")}, ""},
		"two fields":             {&fakeCodex{answers: answer, listing: listing("shell_tool true\n")}, ""},
		"five fields":            {&fakeCodex{answers: answer, listing: listing("shell_tool a b c true\n")}, ""},
		"option-like name":       {&fakeCodex{answers: answer, listing: listing("--yolo stable true\n")}, ""},
		"upper-case name":        {&fakeCodex{answers: answer, listing: listing("Shell stable true\n")}, ""},
		"unknown state":          {&fakeCodex{answers: answer, listing: listing("shell_tool stable on\n")}, ""},
		"listing killed":         {&fakeCodex{answers: answer, listingErr: context.Canceled}, ""},
		"no listing, known":      {&fakeCodex{answers: answer, listingErr: &HarnessExitError{Code: 2}, version: "codex-cli 0.177.4\n"}, IsolationDenyList},
		"no listing, unknown":    {&fakeCodex{answers: answer, listingErr: &HarnessExitError{Code: 2}, version: "codex-cli 0.150.0\n"}, ""},
		"no listing, no version": {&fakeCodex{answers: answer, listingErr: &HarnessExitError{Code: 2}, versionErr: &HarnessExitError{Code: 2}}, ""},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reply, err := arbiterFor(t, test.fake, t.TempDir()).Arbitrate(context.Background(), "b", nil, testCases(t))
			if test.isolation == "" {
				if err != errFeatures || len(test.fake.calls) != 0 || len(reply.Attempts) != 0 {
					t.Fatalf("err = %v, decision calls %d, attempts %d", err, len(test.fake.calls), len(reply.Attempts))
				}
				return
			}
			if err != nil || reply.Isolation != test.isolation {
				t.Fatalf("isolation %q, err %v", reply.Isolation, err)
			}
			for _, inspection := range test.fake.inspections {
				if !reflect.DeepEqual(inspection.Env, test.fake.calls[0].Env) || inspection.Stdin != "" {
					t.Fatalf("inspection %+v", inspection)
				}
			}
			if argv := strings.Join(test.fake.calls[0].Args, " "); test.isolation == IsolationDenyList && !strings.Contains(argv, "--disable multi_agent -c") {
				t.Fatalf("argv %q", argv)
			}
		})
	}
}
