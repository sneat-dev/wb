package cmdbrief

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
)

func pointerTo[T any](value T) *T { return &value }

// seedStore writes a READY check, a FIX check the arbiter settled no while
// d2 timed out on another, and an unreadable line.
func seedStore(t *testing.T, h *harness) {
	t.Helper()
	store := briefcheck.Store{Dir: h.store}
	now := h.deps.Now()
	voters := func(d2OK bool) []briefcheck.VoterResult {
		return []briefcheck.VoterResult{
			{Profile: "jev", Provider: "typesafe", Model: "jev-latest", OK: true, LatencyMS: 180, Attempts: []briefcheck.Attempt{{Usage: briefcheck.Usage{InputTokens: pointerTo(700)}}}},
			{Profile: "d2", Provider: "gemini-decisions", Model: "gemini-decision-2", OK: d2OK, LatencyMS: 260, ErrorClass: map[bool]string{false: "timeout"}[d2OK], Attempts: []briefcheck.Attempt{{}}},
		}
	}
	records := []briefcheck.CheckRecord{
		{Kind: briefcheck.KindCheck, CheckID: "brief-ready", Time: now.Add(-48 * time.Hour), Brief: briefcheck.NewText("a.md", "a"), Outcome: briefcheck.Outcome{
			Status: briefcheck.StatusReady, Voters: voters(true),
			Questions: []briefcheck.QuestionOutcome{{Key: "P_goal", Type: briefcheck.TypeNoul, Version: strings.Repeat("a", 64), VoterConsensus: "yes", Consensus: "yes",
				Votes: []briefcheck.QuestionVote{{Profile: "jev", P: 0.9}, {Profile: "d2", P: 0.8}}}},
		}},
		{Kind: briefcheck.KindCheck, CheckID: "brief-fix", Time: now.Add(-time.Hour), Brief: briefcheck.NewText("b.md", "b"), Outcome: briefcheck.Outcome{
			Status: briefcheck.StatusFix, Voters: voters(true),
			Arbiter: &briefcheck.ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: true, LatencyMS: 9000, Questions: []string{"P_goal"}},
			Questions: []briefcheck.QuestionOutcome{{Key: "P_goal", Type: briefcheck.TypeNoul, Version: strings.Repeat("b", 64), VoterConsensus: "disputed", Consensus: "no", ResolvedBy: "arbiter",
				Votes: []briefcheck.QuestionVote{{Profile: "jev", P: 0.7}, {Profile: "d2", P: 0.2}}, ArbiterYes: pointerTo(false), ArbiterWhy: "AC5 has no test"}},
		}},
		{Kind: briefcheck.KindCheck, CheckID: "brief-down", Time: now.Add(-30 * time.Minute), Brief: briefcheck.NewText("c.md", "c"), Outcome: briefcheck.Outcome{
			Status: briefcheck.StatusFix, Voters: voters(false),
			Arbiter: &briefcheck.ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: false, Error: "timed out after 2m", Questions: []string{"P_goal"}},
			Questions: []briefcheck.QuestionOutcome{{Key: "P_goal", Type: briefcheck.TypeNoul, Version: strings.Repeat("b", 64), VoterConsensus: "single", Consensus: "disputed",
				Votes: []briefcheck.QuestionVote{{Profile: "jev", P: 0.6}}}},
		}},
	}
	for _, record := range records {
		if err := store.Append(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Append(briefcheck.LabelRecord{Kind: briefcheck.KindLabel, CheckID: "brief-fix", Question: "P_goal", Yes: false}); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(h.store, "checks.jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString("{not json\n")
	_ = file.Close()
}

func TestStatsReportsVerdictsQuestionsModelsAndTheArbiter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedStore(t, h)
	stdout, _, err := h.run("", "stats")
	for _, want := range []string{
		"3 checks: 1 ready, 2 fix, 0 error; 1 labelled answers",
		"arbiter called in 2 check(s), skipped in 0",
		"1 unreadable store line(s) skipped",
		"QUESTION", "P_goal", "50% (1/2)",
		"MODEL", "typesafe/jev-latest (snapshot unknown)", "gemini-decisions/gemini-decision-2 (snapshot unknown)", "2100/0(+3?)/0(+3?)/0(+3?) over 3 attempt(s)", "0(+3?)/0(+3?)",
		"arbiter: failed 50% (1/2)", "tokens 0/0/0/0 over 0 attempt(s)",
		"sided with gemini-decisions/gemini-decision-2 (snapshot unknown): 100% (1/1)", "sided with typesafe/jev-latest (snapshot unknown): 0% (0/1)",
		"consensus accuracy: 100% (1/1)",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("stats lacks %q (err %v):\n%s", want, err, stdout)
		}
	}
	stdout, _, err = h.run("", "stats", "--since", "2h", "--json")
	var stats briefcheck.Stats
	if exitCode(err) != 0 || json.Unmarshal([]byte(stdout), &stats) != nil || stats.Checks != 2 {
		t.Fatalf("since: err = %v\n%s", err, stdout)
	}
	empty := newHarness(t)
	if stdout, _, err := empty.run("", "stats"); exitCode(err) != 0 || stdout != "0 checks: 0 ready, 0 fix, 0 error; 0 labelled answers\narbiter called in 0 check(s), skipped in 0\nconsensus accuracy: -\n" {
		t.Fatalf("empty stats: err = %v\n%q", err, stdout)
	}
}

func TestStatsDisputesListArbitratedCasesWithTheirReasoning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedStore(t, h)
	stdout, _, err := h.run("", "stats", "--disputes")
	for _, want := range []string{
		"QUESTION  VERSION", "P_goal    aaaaaaaaaaaa", "P_goal    bbbbbbbbbbbb  100% (1/1)", "gemini-decisions/gemini-decision-2 (snapshot unknown) 100% (1/1), typesafe/jev-latest (snapshot unknown) 0% (0/1)",
		"P_goal@bbbbbbbbbbbb  brief-fix", "voters: jev 0.70, d2 0.20", "arbiter gpt-6-luna: no. AC5 has no test",
		"brief-down", "arbiter gpt-6-luna failed: timed out after 2m",
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("disputes lack %q (err %v):\n%s", want, err, stdout)
		}
	}
	if strings.Index(stdout, "brief-down") > strings.Index(stdout, "brief-fix") {
		t.Fatalf("disputes are not newest first:\n%s", stdout)
	}
	stdout, _, err = h.run("", "stats", "--disputes", "--question", "P_other", "--format", "json")
	var report briefcheck.DisputeReport
	if exitCode(err) != 0 || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Cases) != 0 {
		t.Fatalf("filtered: err = %v\n%s", err, stdout)
	}
}

func TestStatsRejectsUsageErrors(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, args := range [][]string{
		{"stats", "--since", "-1h"},
		{"stats", "--question", "P_goal"},
		{"stats", "--config", "/bad.yaml"},
	} {
		if _, _, err := h.run("", args...); exitCode(err) != shared.ExitUsage {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.store = blocker
	if _, _, err := h.run("", "stats"); exitCode(err) != shared.ExitFindings {
		t.Fatalf("an unreadable store: err = %v", err)
	}
}

func TestLabelAppendsWithoutRewritingPastRecords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedStore(t, h)
	before, _ := os.ReadFile(filepath.Join(h.store, "checks.jsonl"))
	stdout, _, err := h.run("", "label", "brief-fix", "P_goal", "YES", "--note", "the AC was tested after all")
	if exitCode(err) != 0 || stdout != "labelled brief-fix P_goal: yes\n" {
		t.Fatalf("err = %v, stdout = %q", err, stdout)
	}
	after, _ := os.ReadFile(filepath.Join(h.store, "checks.jsonl"))
	if !strings.HasPrefix(string(after), string(before)) {
		t.Fatal("labelling rewrote past records")
	}
	labels := h.records().Labels
	last := labels[len(labels)-1]
	if len(labels) != 2 || !last.Yes || last.Note != "the AC was tested after all" || last.WBVersion != "test" {
		t.Fatalf("labels = %+v", labels)
	}
}

func TestLabelRejectsUnknownChecksQuestionsAndAnswers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedStore(t, h)
	cases := map[string]struct {
		args []string
		want string
	}{
		"answer":   {[]string{"label", "brief-fix", "P_goal", "maybe"}, "must be yes or no"},
		"check":    {[]string{"label", "brief-none", "P_goal", "no"}, "no recorded check brief-none"},
		"question": {[]string{"label", "brief-fix", "P_other", "no"}, `asked no yes/no question "P_other"; its questions: P_goal`},
		"config":   {[]string{"label", "brief-fix", "P_goal", "no", "--config", "/bad.yaml"}, "unknown field"},
	}
	for name, test := range cases {
		if _, _, err := h.run("", test.args...); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
	scored := newHarness(t)
	if _, _, err := scored.run("", "check", "/work/brief.md"); exitCode(err) != 0 {
		t.Fatal(err)
	}
	if _, _, err := scored.run("", "label", "brief-000000000000000000000001", "overall", "yes"); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), "its questions: P_goal, P_ac") {
		t.Fatalf("score question: err = %v", err)
	}
}

func TestLabelReportsAStoreItCannotReadOrWrite(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.store = blocker
	if _, _, err := h.run("", "label", "brief-fix", "P_goal", "no"); err == nil {
		t.Fatal("an unreadable store accepted a label")
	}
	writable := newHarness(t)
	seedStore(t, writable)
	if err := os.Chmod(filepath.Join(writable.store, "checks.jsonl"), 0o400); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writable.run("", "label", "brief-fix", "P_goal", "no"); exitCode(err) != shared.ExitFindings {
		t.Fatalf("read-only store: err = %v", err)
	}
}

func TestRenderCellsMarkWhatIsMissing(t *testing.T) {
	t.Parallel()
	if cell(briefcheck.VoterResult{OK: false}, "P_goal") != "-" || cell(briefcheck.VoterResult{OK: true}, "P_goal") != "-" {
		t.Fatal("missing answers must render as -")
	}
	if consensusCell(briefcheck.QuestionOutcome{Type: briefcheck.TypeScore}) != "-" || consensusCell(briefcheck.QuestionOutcome{Type: briefcheck.TypeNoul}) != "-" {
		t.Fatal("missing consensus must render as -")
	}
	if yesNo(false) != "no" || describe([]string{"a", "b"}) != "a, b" || shortVersion("abc") != "abc" {
		t.Fatal("helpers")
	}
}
