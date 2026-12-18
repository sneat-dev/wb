package briefcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/wbconfig"
)

// documentRecorder wraps a provider and remembers the document it is sent.
type documentRecorder struct {
	inner Provider
	mu    *sync.Mutex
	seen  *[]string
}

func (recorder documentRecorder) Ask(ctx context.Context, document string, questions Questions) (Response, error) {
	recorder.mu.Lock()
	*recorder.seen = append(*recorder.seen, document)
	recorder.mu.Unlock()
	return recorder.inner.Ask(ctx, document, questions)
}

// subjectArbiter remembers the subject each arbitration is about.
type subjectArbiter struct {
	recordingArbiter
	subjects []string
	original []*string
}

func (arbiter *subjectArbiter) Arbitrate(ctx context.Context, subject string, original *string, cases []ArbiterCase) (ArbiterReply, error) {
	arbiter.mu.Lock()
	arbiter.subjects = append(arbiter.subjects, subject)
	arbiter.original = append(arbiter.original, original)
	arbiter.mu.Unlock()
	return arbiter.recordingArbiter.Arbitrate(ctx, subject, original, cases)
}

func taskPlanWith(t *testing.T, arbiter Arbiter, report bool, voters ...Voter) TaskPlan {
	t.Helper()
	documents := map[string]string{}
	for _, voter := range voters {
		documents[voter.Name] = "criteria for " + voter.Name
	}
	plan := TaskPlan{Plan: planWith(t, RuleUnanimous, arbiter, voters...)}
	plan.Criteria = TaskDocument{Questions: mustQuestions(t, testStandard), Voters: documents, Arbiter: "whole criteria"}
	if report {
		reportDocuments := map[string]string{}
		for _, voter := range voters {
			reportDocuments[voter.Name] = "report for " + voter.Name
		}
		plan.Report = &TaskDocument{Questions: mustQuestions(t, testStandard), Voters: reportDocuments, Arbiter: "whole report"}
	}
	return plan
}

func TestRunTaskSendsEachVoterItsOwnDocumentAndAgreesReady(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []string
	record := func(provider Provider) Provider { return documentRecorder{inner: provider, mu: &mu, seen: &seen} }
	arbiter := &subjectArbiter{}
	outcome := RunTask(context.Background(), taskPlanWith(t, arbiter, true,
		voter("jev", record(scriptedProvider{p: yes()})), voter("d2", record(scriptedProvider{p: yes()}))), time.Now)
	if outcome.Status != StatusReady || outcome.Verdict != VerdictReady || outcome.Criteria.Status != StatusReady || outcome.Report.Status != StatusReady || len(arbiter.subjects) != 0 {
		t.Fatalf("outcome = %+v", outcome)
	}
	got := append([]string{}, seen...)
	want := []string{"criteria for d2", "criteria for jev", "report for d2", "report for jev"}
	slices.Sort(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("documents = %q", got)
	}
}

func TestRunTaskSendsADisputeToTheArbiterWithTheWholeDocument(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	arbiter := &subjectArbiter{recordingArbiter: recordingArbiter{answers: map[string]bool{"P_ac": true}}}
	outcome := RunTask(context.Background(), taskPlanWith(t, arbiter, false,
		voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{p: split})), time.Now)
	if outcome.Status != StatusReady || outcome.Report != nil || outcome.Criteria.Arbiter == nil || !reflect.DeepEqual(arbiter.subjects, []string{"whole criteria"}) || arbiter.original[0] != nil {
		t.Fatalf("outcome = %+v, subjects %q", outcome, arbiter.subjects)
	}
	if ac := question(outcome.Criteria, "P_ac"); ac.ResolvedBy != "arbiter" || ac.Consensus != ConsensusYes {
		t.Fatalf("P_ac = %+v", ac)
	}

	disagreeing := &subjectArbiter{recordingArbiter: recordingArbiter{answers: map[string]bool{"P_ac": false}}}
	fixed := RunTask(context.Background(), taskPlanWith(t, disagreeing, true,
		voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{p: split})), time.Now)
	if fixed.Status != StatusFix || fixed.Verdict != VerdictFix || fixed.Report.Status != StatusFix {
		t.Fatalf("outcome = %+v", fixed)
	}
}

func TestRunTaskLeavesFixWhenTheArbiterFails(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	arbiter := &subjectArbiter{recordingArbiter: recordingArbiter{err: errors.New("codex crashed")}}
	outcome := RunTask(context.Background(), taskPlanWith(t, arbiter, false,
		voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{p: split})), time.Now)
	if outcome.Status != StatusFix || outcome.Verdict != VerdictFix || outcome.Criteria.Arbiter == nil || outcome.Criteria.Arbiter.OK {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestRunTaskIsAnErrorWhenARequestLacksItsQuorum(t *testing.T) {
	t.Parallel()
	failing := scriptedProvider{err: errors.New("down")}
	outcome := RunTask(context.Background(), taskPlanWith(t, nil, true,
		voter("jev", scriptedProvider{p: yes()}), voter("d2", failing)), time.Now)
	if outcome.Status != StatusError || outcome.Verdict != "" || outcome.Criteria.Status != StatusError {
		t.Fatalf("outcome = %+v", outcome)
	}
}

// byDocument answers as the provider named by the start of its document.
type byDocument map[string]Provider

func (providers byDocument) Ask(ctx context.Context, document string, questions Questions) (Response, error) {
	kind, _, _ := strings.Cut(document, " ")
	return providers[kind].Ask(ctx, document, questions)
}

func TestRunTaskAsksNoArbiterOnceAnotherRequestMadeReadyImpossible(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	agreedNo := map[string]float64{"P_goal": 0.9, "P_ac": 0.1}
	// Criteria agreed no: the report's dispute is not worth paying for.
	arbiter := &subjectArbiter{recordingArbiter: recordingArbiter{answers: map[string]bool{"P_ac": true}}}
	outcome := RunTask(context.Background(), taskPlanWith(t, arbiter, true,
		voter("jev", byDocument{"criteria": scriptedProvider{p: agreedNo}, "report": scriptedProvider{p: yes()}}),
		voter("d2", byDocument{"criteria": scriptedProvider{p: agreedNo}, "report": scriptedProvider{p: split}})), time.Now)
	if outcome.Status != StatusFix || len(arbiter.subjects) != 0 || outcome.Report.ArbiterSkipped != SkippedNonDecisive || outcome.Report.Arbiter != nil {
		t.Fatalf("outcome = %+v, report %+v, arbitrated %q", outcome, outcome.Report, arbiter.subjects)
	}
	// The other way round: a report agreed no spares the criteria's arbiter.
	arbiter = &subjectArbiter{recordingArbiter: recordingArbiter{answers: map[string]bool{"P_ac": true}}}
	outcome = RunTask(context.Background(), taskPlanWith(t, arbiter, true,
		voter("jev", byDocument{"criteria": scriptedProvider{p: yes()}, "report": scriptedProvider{p: agreedNo}}),
		voter("d2", byDocument{"criteria": scriptedProvider{p: split}, "report": scriptedProvider{p: agreedNo}})), time.Now)
	if outcome.Status != StatusFix || len(arbiter.subjects) != 0 || outcome.Criteria.ArbiterSkipped != SkippedNonDecisive {
		t.Fatalf("outcome = %+v, arbitrated %q", outcome, arbiter.subjects)
	}
}

// With min_responses 1, a lone voter's no on the criteria stands, so the
// report's dispute cannot make the task READY and no arbiter is paid.
func TestRunTaskAsksNoArbiterOnceALoneVotersNoMadeReadyImpossible(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	arbiter := &subjectArbiter{recordingArbiter: recordingArbiter{answers: map[string]bool{"P_ac": true}}}
	plan := taskPlanWith(t, arbiter, true,
		voter("jev", byDocument{"criteria": scriptedProvider{err: errors.New("down")}, "report": scriptedProvider{p: yes()}}),
		voter("d2", byDocument{"criteria": scriptedProvider{p: split}, "report": scriptedProvider{p: split}}))
	plan.MinResponses = 1
	outcome := RunTask(context.Background(), plan, time.Now)
	if outcome.Status != StatusFix || len(arbiter.subjects) != 0 || outcome.Report.ArbiterSkipped != SkippedNonDecisive || outcome.Criteria.Questions[1].VoterConsensus != ConsensusSingle {
		t.Fatalf("outcome = %+v, report %+v, arbitrated %q", outcome, outcome.Report, arbiter.subjects)
	}
	// A lone yes keeps READY possible: the report's dispute is arbitrated.
	plan = taskPlanWith(t, arbiter, true,
		voter("jev", byDocument{"criteria": scriptedProvider{err: errors.New("down")}, "report": scriptedProvider{p: yes()}}),
		voter("d2", byDocument{"criteria": scriptedProvider{p: yes()}, "report": scriptedProvider{p: split}}))
	plan.MinResponses = 1
	if outcome = RunTask(context.Background(), plan, time.Now); len(arbiter.subjects) != 1 || outcome.Status != StatusReady {
		t.Fatalf("outcome = %+v, arbitrated %q", outcome, arbiter.subjects)
	}
}

func sampleTask(id, task string, at time.Time) TaskRecord {
	prompt := NewText("original-prompt", "please fix the 403")
	return TaskRecord{
		Kind: KindTask, CheckID: id, Time: at, WBVersion: "test", Task: task, Repository: "acme/app",
		Base: "base", Head: "head", Brief: NewText("worktree-brief", "the whole brief"), OriginalPrompt: &prompt,
		Telemetry: "(none)\n", Inputs: []InputDigest{{Name: "brief", SHA256: "b"}}, ChangedInputs: []string{},
		Findings: []string{}, Requests: []TaskRequest{{Profile: "jev", Kind: RequestCriteria, DocumentSHA256: "d", RequestSHA256: "r", Truncated: true}},
		Status: StatusReady, Verdict: VerdictReady,
		Criteria: &Outcome{Status: StatusReady, Verdict: VerdictReady, Voters: []VoterResult{{Profile: "jev", Model: "jev-latest", OK: true}}},
	}
}

func TestStoreRoundTripsATaskCheckApartFromBriefChecks(t *testing.T) {
	t.Parallel()
	store := Store{Dir: filepath.Join(t.TempDir(), "briefs")}
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	task := sampleTask(NewTaskCheckID(), "fix-login", at)
	check := sampleCheck("brief-1", at)
	check.Brief = task.Brief
	for _, record := range []any{task, check} {
		if err := store.Append(record); err != nil {
			t.Fatal(err)
		}
	}
	records, err := store.Read()
	if err != nil || len(records.Tasks) != 1 || len(records.Checks) != 1 || !reflect.DeepEqual(records.Tasks[0], task) {
		t.Fatalf("records = %#v, %v", records, err)
	}
	found, err := store.FindTask(task.CheckID)
	if err != nil || !reflect.DeepEqual(found, task) {
		t.Fatalf("found = %+v, %v", found, err)
	}
	if _, err := store.FindTask("task-missing"); !errors.Is(err, ErrCheckNotFound) {
		t.Fatalf("missing task error = %v", err)
	}
	if _, err := store.Find(task.CheckID); !errors.Is(err, ErrCheckNotFound) {
		t.Fatalf("a brief lookup found a task check: %v", err)
	}
	checks, err := store.ChecksForBrief(task.Brief.SHA256)
	if err != nil || len(checks) != 1 || checks[0].CheckID != "brief-1" {
		t.Fatalf("checks of the brief = %+v, %v", checks, err)
	}
	if _, err := (Store{Dir: filepath.Join(t.TempDir(), "file")}).FindTask("task-x"); !errors.Is(err, ErrCheckNotFound) {
		t.Fatalf("absent store error = %v", err)
	}
}

func TestStoreSkipsADamagedTaskLine(t *testing.T) {
	t.Parallel()
	var records Records
	records.add([]byte(`{"kind":"task","check_id":7}`))
	if records.Skipped != 1 || len(records.Tasks) != 0 {
		t.Fatalf("records = %+v", records)
	}
}

func TestFindTaskReportsAStoreItCannotRead(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	linked := Store{Dir: filepath.Join(root, "linked")}
	if err := os.Symlink(root, linked.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := linked.FindTask("task-1"); err == nil || errors.Is(err, ErrCheckNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestTaskCheckIDsAreFreshAndRecognisable(t *testing.T) {
	t.Parallel()
	first, second := NewTaskCheckID(), NewTaskCheckID()
	if first == second || !IsTaskCheckID(first) || len(first) != len("task-")+24 || IsTaskCheckID("brief-0123") {
		t.Fatalf("ids %q %q", first, second)
	}
}

func TestLatestTaskAndChangedInputsCompareWithThePreviousCheckOfTheTask(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	records := Records{Tasks: []TaskRecord{
		sampleTask("task-old", "fix-login", at),
		sampleTask("task-new", "fix-login", at.Add(time.Hour)),
		sampleTask("task-older", "fix-login", at.Add(-time.Hour)),
		sampleTask("task-other", "other", at.Add(2*time.Hour)),
		sampleTask("task-same-time", "fix-login", at.Add(time.Hour)),
	}}
	latest, ok := records.LatestTask("fix-login", "acme/app")
	if !ok || latest.CheckID != "task-same-time" {
		t.Fatalf("latest = %s, %t", latest.CheckID, ok)
	}
	if _, ok := records.LatestTask("fix-login", "acme/other"); ok {
		t.Fatal("found a check of another repository")
	}
	previous := []InputDigest{{Name: "brief", SHA256: "a"}, {Name: "diff", SHA256: "d"}, {Name: "gone", SHA256: "g"}}
	current := []InputDigest{{Name: "brief", SHA256: "a"}, {Name: "diff", SHA256: "e"}, {Name: "report", SHA256: "r"}}
	if got := ChangedInputs(previous, current); !reflect.DeepEqual(got, []string{"diff", "report"}) {
		t.Fatalf("changed = %q", got)
	}
	if got := ChangedInputs(current, current); got == nil || len(got) != 0 {
		t.Fatalf("unchanged = %#v", got)
	}
}

func TestStatsReportTaskChecksApartFromBriefChecks(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	arbitrated := sampleTask("task-2", "fix-login", at)
	arbitrated.Status, arbitrated.Verdict = StatusFix, VerdictFix
	arbitrated.Criteria = &Outcome{Voters: []VoterResult{{Profile: "jev", Model: "jev-latest", OK: true}}, Arbiter: &ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: true, LatencyMS: 100, Questions: []string{"AC1"}, Attempts: []Attempt{{}}}}
	arbitrated.ReportCheck = &Outcome{ArbiterSkipped: SkippedNonDecisive, Voters: []VoterResult{{Profile: "jev", Model: "jev-latest", OK: true}}, Arbiter: &ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: false, Error: "timed out", LatencyMS: 50, Questions: []string{"report_matches_diff"}, Attempts: []Attempt{{}}}}
	records := Records{Checks: []CheckRecord{sampleCheck("brief-1", at)}, Tasks: []TaskRecord{sampleTask("task-1", "fix-login", at), arbitrated}}
	stats := Aggregate(records, time.Time{})
	if stats.Checks != 1 || stats.Tasks == nil || stats.Tasks.Checks != 2 || stats.Tasks.Ready != 1 || stats.Tasks.Fix != 1 || stats.Tasks.Tasks != nil {
		t.Fatalf("stats = %+v, tasks = %+v", stats, stats.Tasks)
	}
	if arbiter := stats.Tasks.Arbiter; arbiter == nil || arbiter.Failed.Hits != 1 {
		t.Fatalf("task arbiter = %+v", stats.Tasks.Arbiter)
	}
	if Aggregate(Records{Checks: records.Checks}, time.Time{}).Tasks != nil {
		t.Fatal("task stats without task checks")
	}
}

func TestMergeArbiterCountsTwoCallsAsOneThatSucceedsOnlyWhenBothDo(t *testing.T) {
	t.Parallel()
	first := &ArbiterResult{OK: true, LatencyMS: 10, Retries: 1, Attempts: []Attempt{{}}, Questions: []string{"AC1"}}
	second := &ArbiterResult{OK: false, LatencyMS: 5, Error: "timed out", Attempts: []Attempt{{}, {}}, Questions: []string{"report_matches_diff"}}
	merged := mergeArbiter(first, second)
	if merged.OK || merged.LatencyMS != 15 || merged.Retries != 1 || len(merged.Attempts) != 3 || merged.Error != "timed out" || !reflect.DeepEqual(merged.Questions, []string{"AC1", "report_matches_diff"}) {
		t.Fatalf("merged = %+v", merged)
	}
	if len(first.Attempts) != 1 || mergeArbiter(nil, second) != second || mergeArbiter(first, nil) != first {
		t.Fatal("merging changed or replaced an input")
	}
}

func TestWorkArbiterPromptJudgesTheWorkThroughTheCodexArbiter(t *testing.T) {
	t.Parallel()
	fake := &fakeCodex{answers: []string{`{"answers": {"P_goal": {"yes": true, "why": "The diff fixes it."}}}`}}
	deps := DefaultArbiterDeps()
	deps.LookPath = func(string) (string, error) { return "/fake/codex", nil }
	deps.Run = fake.run
	deps.TempRoot = t.TempDir()
	deps.Prompt = WorkArbiterPrompt
	arbiter, err := NewArbiter(wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-6-luna", Effort: "low"}, deps)
	if err != nil {
		t.Fatal(err)
	}
	ignored := "not sent separately"
	reply, err := arbiter.Arbitrate(context.Background(), "  THE WORK: brief, diff, results  \n", &ignored, testCases(t))
	if err != nil || !reply.Answers["P_goal"].Yes {
		t.Fatalf("reply = %+v, %v", reply, err)
	}
	stdin := fake.calls[0].Stdin
	for _, fragment := range []string{"automated reviewers of an AI agent's finished work", "<<<WORK\nTHE WORK: brief, diff, results\nWORK>>>", "## P_goal", "Reviewer jev-1.14.0 voted yes"} {
		if !strings.Contains(stdin, fragment) {
			t.Fatalf("prompt lacks %q:\n%s", fragment, stdin)
		}
	}
	if strings.Contains(stdin, ignored) || strings.Contains(stdin, "<<<BRIEF") || reply.PromptSHA256 != sha256Hex([]byte(stdin)) {
		t.Fatalf("prompt:\n%s", stdin)
	}
}

// worstCaseOutcome is the largest outcome plan can record for keys: every
// voter answers with the longest snapshot after two attempts, every
// question is disputed and arbitrated, and the arbiter's answer file is
// full, all of it text JSON escapes six times over.
func worstCaseOutcome(plan Plan, keys []string) (*Outcome, []TaskRequest) {
	escaped := func(n int) string { return strings.Repeat("&", n) }
	p, yes, big := 0.5, true, 1<<40
	tokens := Usage{InputTokens: &big, CachedInputTokens: &big, OutputTokens: &big}
	outcome := &Outcome{Status: StatusFix, Verdict: VerdictFix, Rule: RuleUnanimous, MinResponses: len(plan.Voters), Responses: len(plan.Voters), Arbitrate: ArbitrateAlways}
	var requests []TaskRequest
	for _, voter := range plan.Voters {
		requests = append(requests, TaskRequest{Profile: voter.Name, Kind: "criteria", DocumentSHA256: escaped(64), RequestSHA256: escaped(64), Truncated: true})
		result := VoterResult{Profile: voter.Name, Provider: voter.Profile.Provider, Model: voter.Profile.Model, Snapshot: escaped(maxSnapshotBytes + 3),
			OK: true, LatencyMS: 1 << 40, HTTPStatus: 529, Retries: 1, RequestSHA256: escaped(64), ErrorDetail: escaped(203),
			Attempts: []Attempt{{HTTPStatus: 529, Usage: tokens}, {HTTPStatus: 200, Usage: tokens}}, Answers: map[string]Answer{}}
		for _, key := range keys {
			result.Answers[key] = Answer{Type: TypeNoul, P: &p}
		}
		outcome.Voters = append(outcome.Voters, result)
	}
	why := escaped(maxAnswerBytes / len(keys))
	arbiter := &ArbiterResult{Profile: plan.Arbiter.Name, Provider: plan.Arbiter.Profile.Provider, Model: plan.Arbiter.Profile.Model, OK: true, LatencyMS: 1 << 40,
		Attempts: []Attempt{{Usage: tokens}}, PromptSHA256: escaped(64), Questions: keys, Answers: map[string]ArbiterAnswer{}}
	for _, key := range keys {
		question := QuestionOutcome{Key: key, Type: TypeNoul, Version: "1", VoterConsensus: ConsensusDisputed, Consensus: ConsensusNo, ResolvedBy: ResolvedByArbiter, ArbiterYes: &yes, ArbiterWhy: why}
		for _, voter := range outcome.Voters {
			question.Votes = append(question.Votes, QuestionVote{Profile: voter.Profile, Model: voter.Model, Snapshot: voter.Snapshot, P: p})
		}
		outcome.Questions = append(outcome.Questions, question)
		arbiter.Answers[key] = ArbiterAnswer{Yes: true, Why: why}
		outcome.AgreedNo, outcome.Disputed = append(outcome.AgreedNo, key), append(outcome.Disputed, key)
	}
	outcome.Arbiter = arbiter
	return outcome, requests
}

func TestFitsTaskReservesRoomForTheLargestRecordItsPlanCanMake(t *testing.T) {
	t.Parallel()
	longest := strings.Repeat("&", wbconfig.MaxProfileText)
	voter := func(suffix string) Voter {
		return Voter{Name: longest[:len(longest)-1] + suffix, Profile: wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderTypesafe, Model: longest}}
	}
	plan := Plan{Voters: []Voter{voter("1"), voter("2"), voter("3")}, Arbiter: &ArbiterSpec{Name: longest, Profile: wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: longest}}}
	for _, count := range []int{1, 7, 400} {
		record := sampleTask("task-1", "ship-it", time.Now())
		var keys []string
		for index := range count {
			keys = append(keys, fmt.Sprintf("AC%d", index+1))
		}
		before, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		criteria, requests := worstCaseOutcome(plan, keys)
		report, reportRequests := worstCaseOutcome(plan, []string{"report"})
		record.Criteria, record.ReportCheck, record.Requests = criteria, report, append(requests, reportRequests...)
		after, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		store := Store{Dir: t.TempDir(), maxRecord: len(after)}
		if err := store.FitsTask(sampleTask("task-1", "ship-it", time.Now()), plan, []int{count, 1}); err == nil || !strings.Contains(err.Error(), "line limit") {
			t.Fatalf("%d questions: a record of %d bytes (%d before the answers) fits a store of exactly that size: %v", count, len(after), len(before), err)
		}
	}
}

func TestFitsTaskTakesARecordWithRoomForItsAnswers(t *testing.T) {
	t.Parallel()
	plan := Plan{Voters: []Voter{{Name: "jev", Profile: wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderTypesafe, Model: "jev-latest"}}}}
	if err := (Store{Dir: t.TempDir()}).FitsTask(sampleTask("task-1", "ship-it", time.Now()), plan, []int{3, 1}); err != nil {
		t.Fatalf("a small record: %v", err)
	}
}
