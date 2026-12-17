package briefcheck

import (
	"testing"
	"time"
)

func boolPointer(value bool) *bool { return &value }

func intPointer(value int) *int { return &value }

func attempt(input, output int) Attempt {
	return Attempt{Usage: Usage{InputTokens: intPointer(input), OutputTokens: intPointer(output)}}
}

func inputOnly(input int) Attempt { return Attempt{Usage: Usage{InputTokens: intPointer(input)}} }

func jev(snapshot string, ok bool, latency int64, attempts ...Attempt) VoterResult {
	return VoterResult{Profile: "jev", Provider: "typesafe", Model: "jev-latest", Snapshot: snapshot, OK: ok, LatencyMS: latency, Attempts: attempts}
}

func d2(ok bool, latency int64, attempts ...Attempt) VoterResult {
	return VoterResult{Profile: "d2", Provider: "gemini-decisions", Model: "gemini-decision-2", OK: ok, LatencyMS: latency, Attempts: attempts}
}

// statsFixture is six checks:
//   - c1 an agreed READY;
//   - c2 a FIX whose disputed P_goal the arbiter settled no, d2 retried once;
//   - c3 a FIX from jev alone (min_responses 1) on a new snapshot, d2 timed out;
//   - c4 an error check (jev failed), whose answers never count;
//   - c5 a FIX with an agreed no, its dispute skipped as non-decisive;
//   - c6 a FIX whose arbiter was killed at its timeout.
//
// Labels include one superseded label and one on the error check.
func statsFixture() Records {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	c1 := CheckRecord{Kind: KindCheck, CheckID: "c1", Time: base, Brief: NewText("", "one"), Outcome: Outcome{
		Status: StatusReady,
		Voters: []VoterResult{jev("jev-1.14.0", true, 100, attempt(700, 20)), d2(true, 300, inputOnly(1500))},
		Questions: []QuestionOutcome{
			{Key: "P_goal", Type: TypeNoul, Version: "v1", VoterConsensus: ConsensusYes, Consensus: ConsensusYes, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.9}, {Profile: "d2", P: 0.8}}},
			{Key: "overall", Type: TypeScore, Scores: []ScoreVote{{Profile: "jev", Score: 3}}},
		},
	}}
	c2 := CheckRecord{Kind: KindCheck, CheckID: "c2", Time: base.Add(time.Hour), Brief: NewText("", "two"), Outcome: Outcome{
		Status: StatusFix,
		Voters: []VoterResult{jev("jev-1.14.0", true, 200, attempt(900, 25)), d2(true, 500, Attempt{HTTPStatus: 529}, inputOnly(1600))},
		Arbiter: &ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: true, LatencyMS: 9000, Questions: []string{"P_goal"},
			Attempts: []Attempt{{Usage: Usage{InputTokens: intPointer(18800), CachedInputTokens: intPointer(18000), OutputTokens: intPointer(50), ReasoningTokens: intPointer(30)}}}},
		Questions: []QuestionOutcome{
			{Key: "P_goal", Type: TypeNoul, Version: "v2", VoterConsensus: ConsensusDisputed, Consensus: ConsensusNo, ResolvedBy: ResolvedByArbiter,
				Votes: []QuestionVote{{Profile: "jev", Snapshot: "jev-1.14.0", P: 0.7}, {Profile: "d2", P: 0.2}}, ArbiterYes: boolPointer(false), ArbiterWhy: "the full reasoning, untruncated"},
			{Key: "P_ac", Type: TypeNoul, Version: "a1", VoterConsensus: ConsensusYes, Consensus: ConsensusYes, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.9}, {Profile: "d2", P: 0.9}}},
		},
	}}
	c3 := CheckRecord{Kind: KindCheck, CheckID: "c3", Time: base.Add(2 * time.Hour), Outcome: Outcome{
		Status: StatusFix, MinResponses: 1,
		Voters: []VoterResult{jev("jev-1.15.0", true, 150, attempt(600, 20)), d2(false, 0, Attempt{})},
		Questions: []QuestionOutcome{
			{Key: "P_goal", Type: TypeNoul, Version: "v2", VoterConsensus: ConsensusSingle, Consensus: ConsensusYes, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.6}, {Profile: "ghost", P: 0.1}}},
			{Key: "P_ac", Type: TypeNoul, Version: "a1", VoterConsensus: ConsensusSingle, Consensus: ConsensusNo, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.2}}},
		},
	}}
	c4 := CheckRecord{Kind: KindCheck, CheckID: "c4", Time: base.Add(3 * time.Hour), Outcome: Outcome{
		Status: StatusError,
		Voters: []VoterResult{jev("", false, 0, Attempt{}), d2(true, 400, inputOnly(1400))},
		Questions: []QuestionOutcome{{Key: "P_goal", Type: TypeNoul, Version: "v2", VoterConsensus: ConsensusSingle, Consensus: ConsensusYes,
			Votes: []QuestionVote{{Profile: "d2", P: 0.9}}}},
	}}
	c5 := CheckRecord{Kind: KindCheck, CheckID: "c5", Time: base.Add(4 * time.Hour), Outcome: Outcome{
		Status: StatusFix, ArbiterSkipped: SkippedNonDecisive,
		Voters: []VoterResult{jev("jev-1.14.0", true, 120, attempt(800, 22)), d2(true, 350, inputOnly(1300))},
		Questions: []QuestionOutcome{
			{Key: "P_goal", Type: TypeNoul, Version: "v2", VoterConsensus: ConsensusNo, Consensus: ConsensusNo, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.2}, {Profile: "d2", P: 0.2}}},
			{Key: "P_ac", Type: TypeNoul, Version: "a1", VoterConsensus: ConsensusDisputed, Consensus: ConsensusDisputed, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.9}, {Profile: "d2", P: 0.2}}},
		},
	}}
	c6 := CheckRecord{Kind: KindCheck, CheckID: "c6", Time: base.Add(5 * time.Hour), Outcome: Outcome{
		Status:  StatusFix,
		Voters:  []VoterResult{jev("jev-1.14.0", true, 250, attempt(850, 21)), d2(true, 450, inputOnly(1450))},
		Arbiter: &ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: false, LatencyMS: 120000, Error: "timed out after 2m", Questions: []string{"P_ac"}, Attempts: []Attempt{{}}},
		Questions: []QuestionOutcome{
			{Key: "P_ac", Type: TypeNoul, Version: "a1", VoterConsensus: ConsensusDisputed, Consensus: ConsensusDisputed, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.8}, {Profile: "d2", P: 0.3}}},
		},
	}}
	labels := []LabelRecord{
		{Kind: KindLabel, CheckID: "c2", Question: "P_goal", Yes: true},
		{Kind: KindLabel, CheckID: "c2", Question: "P_goal", Yes: false}, // supersedes
		{Kind: KindLabel, CheckID: "c1", Question: "P_goal", Yes: true},
		{Kind: KindLabel, CheckID: "c3", Question: "P_goal", Yes: true},
		{Kind: KindLabel, CheckID: "c4", Question: "P_goal", Yes: true}, // error check: ignored
	}
	return Records{Checks: []CheckRecord{c1, c2, c3, c4, c5, c6}, Labels: labels, Skipped: 1}
}

func rateOf(t *testing.T, ratio Ratio) float64 {
	t.Helper()
	if ratio.Rate == nil {
		t.Fatalf("ratio %+v has no rate", ratio)
	}
	return *ratio.Rate
}

func ratioIs(ratio Ratio, hits, total int) bool { return ratio.Hits == hits && ratio.Total == total }

func TestAggregateReportsVerdictsQuestionsModelsAndLabels(t *testing.T) {
	t.Parallel()
	stats := Aggregate(statsFixture(), time.Time{})
	if stats.Checks != 6 || stats.Ready != 1 || stats.Fix != 4 || stats.Error != 1 || stats.Labels != 3 || stats.SkippedLines != 1 {
		t.Fatalf("counts = %+v", stats)
	}
	if stats.Arbitrations != 2 || stats.ArbitrationsSkipped != 1 {
		t.Fatalf("arbitrations = %d, skipped = %d", stats.Arbitrations, stats.ArbitrationsSkipped)
	}
	if len(stats.Questions) != 2 || stats.Questions[0].Key != "P_goal" || stats.Questions[1].Key != "P_ac" {
		t.Fatalf("questions = %+v", stats.Questions)
	}
	if stats.ConsensusAccuracy.Hits != 3 || stats.ConsensusAccuracy.Total != 3 {
		t.Fatalf("consensus accuracy = %+v", stats.ConsensusAccuracy)
	}
}

// Ruling 11: question rates leave out error checks; the yes rate counts only
// decided outcomes and the dispute rate only outcomes two voters answered.
func TestQuestionRatesCountOnlyComparableOutcomes(t *testing.T) {
	t.Parallel()
	stats := Aggregate(statsFixture(), time.Time{})
	goal, ac := stats.Questions[0], stats.Questions[1]
	if !ratioIs(goal.Yes, 2, 4) || !ratioIs(goal.Disputed, 1, 3) || !ratioIs(goal.Arbitrated, 1, 3) {
		t.Fatalf("P_goal = %+v", goal)
	}
	if !ratioIs(ac.Yes, 1, 2) || !ratioIs(ac.Disputed, 2, 3) || !ratioIs(ac.Arbitrated, 0, 3) {
		t.Fatalf("P_ac = %+v", ac)
	}
}

// Round 1 ruling 11 and round 2 ruling 4: models are grouped by provider and
// returned snapshot; a call that returned none is grouped under its
// requested model marked unknown, never under a snapshot seen elsewhere; and
// a lone voter never counts as agreeing with itself.
func TestModelStatsGroupBySnapshotAndNeverCountALoneVoterAsAgreeing(t *testing.T) {
	t.Parallel()
	stats := Aggregate(statsFixture(), time.Time{})
	if len(stats.Models) != 4 || stats.Models[0].Model != "gemini-decision-2 (snapshot unknown)" || stats.Models[1].Model != "jev-1.14.0" || stats.Models[2].Model != "jev-1.15.0" || stats.Models[3].Model != "jev-latest (snapshot unknown)" {
		t.Fatalf("models = %+v", stats.Models)
	}
	gemini, current, next, unknown := stats.Models[0], stats.Models[1], stats.Models[2], stats.Models[3]
	if !ratioIs(unknown.Failed, 1, 1) || unknown.Tokens.Attempts != 1 {
		t.Fatalf("jev-latest (snapshot unknown) = %+v", unknown)
	}
	if !ratioIs(gemini.Failed, 1, 6) || gemini.LatencyP50MS != 400 || gemini.LatencyP95MS != 500 || !ratioIs(gemini.Agreement, 4, 4) || !ratioIs(gemini.Accuracy, 2, 2) {
		t.Fatalf("gemini = %+v", gemini)
	}
	if !ratioIs(current.Failed, 0, 4) || current.LatencyP50MS != 120 || current.LatencyP95MS != 250 || !ratioIs(current.Agreement, 3, 4) || rateOf(t, current.Accuracy) != 0.5 || current.Provider != "typesafe" || current.Profiles[0] != "jev" {
		t.Fatalf("jev-1.14.0 = %+v", current)
	}
	if !ratioIs(next.Failed, 0, 1) || next.Agreement.Total != 0 || !ratioIs(next.Accuracy, 1, 1) {
		t.Fatalf("jev-1.15.0 = %+v", next)
	}
	arbiter := stats.Arbiter
	if arbiter == nil || !ratioIs(arbiter.Failed, 1, 2) || arbiter.LatencyP50MS != 9000 || !ratioIs(arbiter.Accuracy, 1, 1) {
		t.Fatalf("arbiter = %+v", arbiter)
	}
	if !ratioIs(arbiter.SidedWith["gemini-decisions/gemini-decision-2 (snapshot unknown)"], 1, 1) || !ratioIs(arbiter.SidedWith["typesafe/jev-1.14.0"], 0, 1) {
		t.Fatalf("sided with = %+v", arbiter.SidedWith)
	}
}

// Ruling 8: every attempt's tokens are totalled per model, the arbiter
// included, retries, failures and a killed arbiter counted as unknown.
func TestStatsTotalTheTokensOfEveryAttempt(t *testing.T) {
	t.Parallel()
	stats := Aggregate(statsFixture(), time.Time{})
	gemini, current := stats.Models[0].Tokens, stats.Models[1].Tokens
	if gemini.Attempts != 7 || gemini.Input != (TokenTotal{Known: 7250, Unknown: 2}) || gemini.Output != (TokenTotal{Known: 0, Unknown: 7}) {
		t.Fatalf("gemini tokens = %+v", gemini)
	}
	if current.Attempts != 4 || current.Input != (TokenTotal{Known: 3250, Unknown: 0}) || current.Output != (TokenTotal{Known: 88, Unknown: 0}) {
		t.Fatalf("jev tokens = %+v", current)
	}
	arbiter := stats.Arbiter.Tokens
	if arbiter.Attempts != 2 || arbiter.Input != (TokenTotal{Known: 18800, Unknown: 1}) || arbiter.CachedInput != (TokenTotal{Known: 18000, Unknown: 1}) || arbiter.Reasoning != (TokenTotal{Known: 30, Unknown: 1}) {
		t.Fatalf("arbiter tokens = %+v", arbiter)
	}
}

func TestAggregateHonoursTheWindow(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	stats := Aggregate(statsFixture(), since)
	if stats.Checks != 2 || stats.Ready != 0 {
		t.Fatalf("windowed = %+v", stats)
	}
	if empty := Aggregate(Records{}, time.Time{}); empty.Checks != 0 || empty.Arbiter != nil || len(empty.Models) != 0 || len(empty.Questions) != 0 {
		t.Fatalf("empty = %+v", empty)
	}
}

func TestDisputesListArbitratedCasesNewestFirstPerQuestionVersion(t *testing.T) {
	t.Parallel()
	report := Disputes(statsFixture(), time.Time{}, "")
	if len(report.Cases) != 2 || report.Cases[0].CheckID != "c6" || report.Cases[1].CheckID != "c2" {
		t.Fatalf("cases = %+v", report.Cases)
	}
	settled := report.Cases[1]
	if settled.Version != "v2" || settled.BriefSHA256 != NewText("", "two").SHA256 || *settled.ArbiterYes || settled.ArbiterWhy != "the full reasoning, untruncated" || settled.ArbiterModel != "gpt-6-luna" || settled.Votes[0].Snapshot != "jev-1.14.0" {
		t.Fatalf("settled = %+v", settled)
	}
	if report.Cases[0].ArbiterError != "timed out after 2m" || report.Cases[0].ArbiterYes != nil {
		t.Fatalf("failed case = %+v", report.Cases[0])
	}
	if len(report.Versions) != 3 || report.Versions[0].Version != "v1" || report.Versions[1].Version != "v2" || report.Versions[2].Question != "P_ac" {
		t.Fatalf("versions = %+v", report.Versions)
	}
	v2, a1 := report.Versions[1], report.Versions[2]
	if !ratioIs(v2.Disputed, 1, 2) || !ratioIs(v2.ArbiterAgreement["gemini-decisions/gemini-decision-2 (snapshot unknown)"], 1, 1) || !ratioIs(v2.ArbiterAgreement["typesafe/jev-1.14.0"], 0, 1) {
		t.Fatalf("v2 = %+v", v2)
	}
	if !ratioIs(a1.Disputed, 2, 3) {
		t.Fatalf("a1 = %+v", a1)
	}
	if filtered := Disputes(statsFixture(), time.Time{}, "P_other"); len(filtered.Cases) != 0 || len(filtered.Versions) != 0 {
		t.Fatalf("filtered = %+v", filtered)
	}
}

func TestPercentileUsesNearestRank(t *testing.T) {
	t.Parallel()
	if percentile(nil, 50) != 0 || percentile([]int64{5}, 95) != 5 || percentile([]int64{4, 1, 3, 2}, 50) != 2 || percentile([]int64{4, 1, 3, 2}, 95) != 4 {
		t.Fatal("percentile")
	}
}

// Round 2 ruling 11: a voter dropped as a duplicate snapshot did not fail.
func TestADuplicateSnapshotIsNotAFailure(t *testing.T) {
	t.Parallel()
	check := CheckRecord{Kind: KindCheck, CheckID: "d", Outcome: Outcome{Status: StatusError, Voters: []VoterResult{
		{Profile: "jev", Provider: "typesafe", Model: "jev-latest", Snapshot: "jev-1.14.0", OK: true},
		{Profile: "pinned", Provider: "typesafe", Model: "jev-1.14.0", Snapshot: "jev-1.14.0", ErrorClass: ClassDuplicate},
	}}}
	if models := Aggregate(Records{Checks: []CheckRecord{check}}, time.Time{}).Models; len(models) != 1 || !ratioIs(models[0].Failed, 0, 2) {
		t.Fatalf("models = %+v", models)
	}
}
