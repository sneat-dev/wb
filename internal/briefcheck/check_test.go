package briefcheck

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/wbconfig"
)

// scriptedProvider answers with fixed probabilities, or fails.
type scriptedProvider struct {
	p        map[string]float64
	score    float64
	err      error
	block    bool
	partial  bool
	snapshot string
	attempts int
}

func (provider scriptedProvider) Ask(ctx context.Context, _ string, questions Questions) (Response, error) {
	response := Response{Snapshot: provider.snapshot, Attempts: provider.attempts, RequestSHA256: "req-sha", HTTPStatus: 200}
	if provider.block {
		<-ctx.Done()
		return response, ctx.Err()
	}
	if provider.err != nil {
		return response, provider.err
	}
	response.Answers = map[string]Answer{}
	for _, question := range questions.List {
		if provider.partial && question.Type == TypeNoul {
			continue
		}
		if question.Type == TypeScore {
			score := provider.score
			response.Answers[question.Key] = Answer{Type: TypeScore, Score: &score}
			continue
		}
		p := provider.p[question.Key]
		response.Answers[question.Key] = Answer{Type: TypeNoul, P: &p}
	}
	tokens := 100
	response.InputTokens = &tokens
	return response, nil
}

// recordingArbiter decides every case it is sent and remembers them.
type recordingArbiter struct {
	mu      sync.Mutex
	answers map[string]bool
	err     error
	block   bool
	cases   [][]ArbiterCase
}

func (arbiter *recordingArbiter) Arbitrate(ctx context.Context, _ string, _ *string, cases []ArbiterCase) (ArbiterReply, error) {
	arbiter.mu.Lock()
	arbiter.cases = append(arbiter.cases, cases)
	arbiter.mu.Unlock()
	reply := ArbiterReply{PromptSHA256: "prompt-sha", Attempts: 2}
	if arbiter.block {
		<-ctx.Done()
		return reply, ctx.Err()
	}
	if arbiter.err != nil {
		return reply, arbiter.err
	}
	reply.Answers = map[string]ArbiterAnswer{}
	for _, item := range cases {
		reply.Answers[item.Question.Key] = ArbiterAnswer{Yes: arbiter.answers[item.Question.Key], Why: "because " + item.Question.Key}
	}
	return reply, nil
}

func voter(name string, provider Provider) Voter {
	return Voter{Name: name, Profile: wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderTypesafe, Model: name + "-model"}, Provider: provider, Timeout: time.Second}
}

func planWith(t *testing.T, rule string, arbiter Arbiter, voters ...Voter) Plan {
	t.Helper()
	plan := Plan{Brief: "b", Questions: mustQuestions(t, testStandard), Voters: voters, Rule: rule, MinResponses: 2}
	if arbiter != nil {
		plan.Arbiter = &ArbiterSpec{Name: "luna", Profile: wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-6-luna"}, Arbiter: arbiter, Timeout: time.Second}
	}
	return plan
}

func yes() map[string]float64 { return map[string]float64{"P_goal": 0.9, "P_ac": 0.8} }

func question(outcome Outcome, key string) QuestionOutcome {
	for _, question := range outcome.Questions {
		if question.Key == key {
			return question
		}
	}
	return QuestionOutcome{}
}

func TestAgreedYesIsReadyWithoutCallingTheArbiter(t *testing.T) {
	t.Parallel()
	arbiter := &recordingArbiter{}
	outcome := Run(context.Background(), planWith(t, RuleUnanimous, arbiter,
		voter("jev", scriptedProvider{p: yes(), score: 3, snapshot: "jev-1.14.0"}),
		voter("d2", scriptedProvider{p: yes(), score: 2})), time.Now)
	if outcome.Status != StatusReady || outcome.Verdict != VerdictReady || outcome.Responses != 2 || outcome.Arbiter != nil || len(arbiter.cases) != 0 {
		t.Fatalf("outcome = %+v", outcome)
	}
	goal := question(outcome, "P_goal")
	if goal.Consensus != ConsensusYes || goal.VoterConsensus != ConsensusYes || goal.ResolvedBy != ResolvedByVoters || len(goal.Votes) != 2 || goal.Votes[0].Snapshot != "jev-1.14.0" || goal.Version == "" {
		t.Fatalf("goal = %+v", goal)
	}
	if overall := question(outcome, "overall"); *overall.MeanScore != 2.5 || len(overall.Scores) != 2 || overall.Consensus != "" {
		t.Fatalf("overall = %+v", overall)
	}
	if voter := outcome.Voters[0]; !voter.OK || voter.RequestSHA256 != "req-sha" || *voter.InputTokens != 100 || voter.HTTPStatus != 200 {
		t.Fatalf("voter = %+v", voter)
	}
}

func TestAgreedNoIsFix(t *testing.T) {
	t.Parallel()
	no := map[string]float64{"P_goal": 0.9, "P_ac": 0.1}
	outcome := Run(context.Background(), planWith(t, RuleUnanimous, nil,
		voter("jev", scriptedProvider{p: no}), voter("d2", scriptedProvider{p: no})), time.Now)
	if outcome.Status != StatusFix || outcome.Verdict != VerdictFix || !reflect.DeepEqual(outcome.AgreedNo, []string{"P_ac"}) || len(outcome.Disputed) != 0 {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestUnanimousAndMajorityRulesSettleDisputesDifferently(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	three := []Voter{voter("a", scriptedProvider{p: yes()}), voter("b", scriptedProvider{p: yes()}), voter("c", scriptedProvider{p: split})}
	unanimous := Run(context.Background(), planWith(t, RuleUnanimous, nil, three...), time.Now)
	if question(unanimous, "P_ac").Consensus != ConsensusDisputed || unanimous.Status != StatusFix || !reflect.DeepEqual(unanimous.Disputed, []string{"P_ac"}) {
		t.Fatalf("unanimous = %+v", unanimous)
	}
	majority := Run(context.Background(), planWith(t, RuleMajority, nil, three...), time.Now)
	if question(majority, "P_ac").Consensus != ConsensusYes || majority.Status != StatusReady {
		t.Fatalf("majority = %+v", majority)
	}
	mostlyNo := []Voter{voter("a", scriptedProvider{p: split}), voter("b", scriptedProvider{p: split}), voter("c", scriptedProvider{p: yes()})}
	if outcome := Run(context.Background(), planWith(t, RuleMajority, nil, mostlyNo...), time.Now); question(outcome, "P_ac").Consensus != ConsensusNo {
		t.Fatalf("majority no = %+v", outcome)
	}
	tie := Run(context.Background(), planWith(t, RuleMajority, nil, voter("a", scriptedProvider{p: yes()}), voter("b", scriptedProvider{p: split})), time.Now)
	if question(tie, "P_ac").Consensus != ConsensusDisputed || tie.Status != StatusFix {
		t.Fatalf("tie = %+v", tie)
	}
}

func TestArbiterSettlesOnlyDisputedQuestions(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	for _, ruling := range []bool{true, false} {
		arbiter := &recordingArbiter{answers: map[string]bool{"P_ac": ruling}}
		outcome := Run(context.Background(), planWith(t, RuleUnanimous, arbiter,
			voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{p: split})), time.Now)
		if len(arbiter.cases) != 1 || len(arbiter.cases[0]) != 1 || arbiter.cases[0][0].Question.Key != "P_ac" || len(arbiter.cases[0][0].Votes) != 2 {
			t.Fatalf("cases = %+v", arbiter.cases)
		}
		ac := question(outcome, "P_ac")
		if ac.VoterConsensus != ConsensusDisputed || ac.ResolvedBy != ResolvedByArbiter || *ac.ArbiterYes != ruling || ac.ArbiterWhy != "because P_ac" {
			t.Fatalf("ac = %+v", ac)
		}
		if outcome.Arbiter.PromptSHA256 != "prompt-sha" || outcome.Arbiter.Retries != 1 || !reflect.DeepEqual(outcome.Arbiter.Questions, []string{"P_ac"}) || outcome.Responses != 3 {
			t.Fatalf("arbiter = %+v", outcome.Arbiter)
		}
		want := map[bool]string{true: StatusReady, false: StatusFix}[ruling]
		if outcome.Status != want || question(outcome, "P_goal").ResolvedBy != ResolvedByVoters {
			t.Fatalf("ruling %v: outcome = %+v", ruling, outcome)
		}
	}
}

func TestFailedArbiterLeavesDisputesDisputed(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	for name, arbiter := range map[string]*recordingArbiter{
		"error":   {err: &ProviderError{Class: ClassMalformed, Message: "malformed twice"}},
		"timeout": {block: true},
	} {
		plan := planWith(t, RuleUnanimous, arbiter, voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{p: split}))
		plan.Arbiter.Timeout = 20 * time.Millisecond
		outcome := Run(context.Background(), plan, time.Now)
		if outcome.Status != StatusFix || !reflect.DeepEqual(outcome.Disputed, []string{"P_ac"}) || outcome.Arbiter.OK || outcome.Responses != 2 {
			t.Fatalf("%s: outcome = %+v", name, outcome)
		}
		wantClass := map[string]string{"error": ClassMalformed, "timeout": ClassTimeout}[name]
		if outcome.Arbiter.ErrorClass != wantClass {
			t.Fatalf("%s: arbiter = %+v", name, outcome.Arbiter)
		}
	}
}

func TestArbiterBreaksTheTieWhenOneVoterIsDown(t *testing.T) {
	t.Parallel()
	arbiter := &recordingArbiter{answers: map[string]bool{"P_goal": true, "P_ac": false}}
	outcome := Run(context.Background(), planWith(t, RuleUnanimous, arbiter,
		voter("jev", scriptedProvider{p: yes()}),
		voter("d2", scriptedProvider{err: &ProviderError{Class: ClassHTTPStatus, Message: "HTTP 529"}, attempts: 2})), time.Now)
	if len(arbiter.cases) != 1 || len(arbiter.cases[0]) != 2 {
		t.Fatalf("cases = %+v", arbiter.cases)
	}
	if outcome.Status != StatusFix || outcome.Responses != 2 || !reflect.DeepEqual(outcome.AgreedNo, []string{"P_ac"}) || question(outcome, "P_goal").VoterConsensus != ConsensusSingle {
		t.Fatalf("outcome = %+v", outcome)
	}
	if failed := outcome.Voters[1]; failed.OK || failed.ErrorClass != ClassHTTPStatus || failed.Retries != 1 || failed.Error != "HTTP 529" {
		t.Fatalf("failed voter = %+v", failed)
	}
}

func TestTooFewResponsesIsAnErrorNeverReady(t *testing.T) {
	t.Parallel()
	down := scriptedProvider{err: errors.New("connection refused")}
	lone := Run(context.Background(), planWith(t, RuleUnanimous, nil, voter("jev", scriptedProvider{p: yes()}), voter("d2", down)), time.Now)
	if lone.Status != StatusError || lone.Verdict != "" || lone.Error == "" || lone.Voters[1].ErrorClass != "failed" {
		t.Fatalf("lone = %+v", lone)
	}
	arbiter := &recordingArbiter{}
	none := Run(context.Background(), planWith(t, RuleUnanimous, arbiter, voter("jev", down), voter("d2", down)), time.Now)
	if none.Status != StatusError || len(arbiter.cases) != 0 || none.Responses != 0 {
		t.Fatalf("none = %+v", none)
	}
	failedArbiter := Run(context.Background(), planWith(t, RuleUnanimous, &recordingArbiter{err: errors.New("quota")}, voter("jev", scriptedProvider{p: yes()}), voter("d2", down)), time.Now)
	if failedArbiter.Status != StatusError || failedArbiter.Arbiter.ErrorClass != "failed" {
		t.Fatalf("failed arbiter = %+v", failedArbiter)
	}
}

func TestALoneVoterStandsWhenOneResponseIsEnough(t *testing.T) {
	t.Parallel()
	plan := planWith(t, RuleUnanimous, nil, voter("jev", scriptedProvider{p: map[string]float64{"P_goal": 0.9, "P_ac": 0.2}}))
	plan.MinResponses = 1
	outcome := Run(context.Background(), plan, time.Now)
	if outcome.Status != StatusFix || question(outcome, "P_goal").Consensus != ConsensusYes || !reflect.DeepEqual(outcome.AgreedNo, []string{"P_ac"}) {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestVoterFailuresAreClassified(t *testing.T) {
	t.Parallel()
	slow := voter("slow", scriptedProvider{block: true})
	slow.Timeout = 20 * time.Millisecond
	outcome := Run(context.Background(), planWith(t, RuleUnanimous, nil, slow, voter("partial", scriptedProvider{partial: true})), time.Now)
	if outcome.Voters[0].ErrorClass != ClassTimeout || outcome.Voters[0].Error != "timed out after 20ms" {
		t.Fatalf("slow = %+v", outcome.Voters[0])
	}
	if outcome.Voters[1].ErrorClass != ClassMalformed || outcome.Voters[1].Error != "no answer for P_goal" {
		t.Fatalf("partial = %+v", outcome.Voters[1])
	}
}

func TestValidateAnswersRequiresEveryQuestionInRange(t *testing.T) {
	t.Parallel()
	questions := mustQuestions(t, testStandard)
	p, out, score := 0.5, 1.5, 2.0
	full := map[string]Answer{"P_goal": {P: &p}, "P_ac": {P: &p}, "overall": {Score: &score}}
	if err := validateAnswers(questions, full); err != nil {
		t.Fatal(err)
	}
	for name, answers := range map[string]map[string]Answer{
		"out of range": {"P_goal": {P: &out}, "P_ac": {P: &p}, "overall": {Score: &score}},
		"no score":     {"P_goal": {P: &p}, "P_ac": {P: &p}, "overall": {}},
	} {
		if err := validateAnswers(questions, answers); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestModelIDPrefersTheReportedSnapshot(t *testing.T) {
	t.Parallel()
	if (QuestionVote{Model: "m", Snapshot: "s"}).ModelID() != "s" || (QuestionVote{Model: "m"}).ModelID() != "m" {
		t.Fatal("model id")
	}
	if meanScore(nil) != nil {
		t.Fatal("mean of nothing")
	}
}
