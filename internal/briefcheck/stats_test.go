package briefcheck

import (
	"testing"
	"time"
)

func boolPointer(value bool) *bool { return &value }

func intPointer(value int) *int { return &value }

// statsFixture is four checks: an agreed READY; a FIX whose disputed P_goal
// the arbiter settled no; a FIX where d2 timed out and the arbiter failed;
// and an error check. Labels include one superseded label.
func statsFixture() Records {
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	ready := CheckRecord{Kind: KindCheck, CheckID: "c1", Time: base, Brief: NewText("", "one"), Outcome: Outcome{
		Status: StatusReady,
		Voters: []VoterResult{
			{Profile: "jev", Provider: "typesafe", Model: "jev-latest", OK: true, LatencyMS: 100, InputTokens: intPointer(700)},
			{Profile: "d2", Provider: "gemini-decisions", Model: "gemini-decision-2", OK: true, LatencyMS: 300},
		},
		Questions: []QuestionOutcome{
			{Key: "P_goal", Type: TypeNoul, Version: "v1", VoterConsensus: ConsensusYes, Consensus: ConsensusYes, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.9}, {Profile: "d2", P: 0.8}}},
			{Key: "overall", Type: TypeScore, Scores: []ScoreVote{{Profile: "jev", Score: 3}}},
		},
	}}
	fix := CheckRecord{Kind: KindCheck, CheckID: "c2", Time: base.Add(time.Hour), Brief: NewText("", "two"), Outcome: Outcome{
		Status: StatusFix,
		Voters: []VoterResult{
			{Profile: "jev", Provider: "typesafe", Model: "jev-latest", OK: true, LatencyMS: 200, InputTokens: intPointer(900)},
			{Profile: "d2", Provider: "gemini-decisions", Model: "gemini-decision-2", OK: true, LatencyMS: 500},
		},
		Arbiter: &ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: true, LatencyMS: 9000, Questions: []string{"P_goal"}},
		Questions: []QuestionOutcome{
			{Key: "P_goal", Type: TypeNoul, Version: "v2", VoterConsensus: ConsensusDisputed, Consensus: ConsensusNo, ResolvedBy: ResolvedByArbiter,
				Votes: []QuestionVote{{Profile: "jev", Snapshot: "jev-1.14.0", P: 0.7}, {Profile: "d2", P: 0.2}}, ArbiterYes: boolPointer(false), ArbiterWhy: "the full reasoning, untruncated"},
			{Key: "P_ac", Type: TypeNoul, Version: "a1", VoterConsensus: ConsensusYes, Consensus: ConsensusYes, ResolvedBy: ResolvedByVoters},
		},
	}}
	failedArbiter := CheckRecord{Kind: KindCheck, CheckID: "c3", Time: base.Add(2 * time.Hour), Outcome: Outcome{
		Status: StatusFix,
		Voters: []VoterResult{
			{Profile: "jev", OK: true, LatencyMS: 150},
			{Profile: "d2", OK: false, ErrorClass: ClassTimeout},
		},
		Arbiter: &ArbiterResult{Profile: "luna", Model: "gpt-6-luna", OK: false, Error: "timed out after 2m", Questions: []string{"P_goal"}},
		Questions: []QuestionOutcome{
			{Key: "P_goal", Type: TypeNoul, Version: "v2", VoterConsensus: ConsensusSingle, Consensus: ConsensusDisputed, ResolvedBy: ResolvedByVoters,
				Votes: []QuestionVote{{Profile: "jev", P: 0.6}, {Profile: "ghost", P: 0.1}}, ArbiterYes: boolPointer(true)},
		},
	}}
	errored := CheckRecord{Kind: KindCheck, CheckID: "c4", Time: base.Add(3 * time.Hour), Outcome: Outcome{
		Status:    StatusError,
		Voters:    []VoterResult{{Profile: "jev", OK: false}, {Profile: "d2", OK: false}},
		Questions: []QuestionOutcome{{Key: "P_goal", Type: TypeNoul}},
	}}
	labels := []LabelRecord{
		{Kind: KindLabel, CheckID: "c2", Question: "P_goal", Yes: true},
		{Kind: KindLabel, CheckID: "c2", Question: "P_goal", Yes: false}, // supersedes
		{Kind: KindLabel, CheckID: "c1", Question: "P_goal", Yes: true},
		{Kind: KindLabel, CheckID: "c3", Question: "P_goal", Yes: true},
	}
	return Records{Checks: []CheckRecord{ready, fix, failedArbiter, errored}, Labels: labels, Skipped: 1}
}

func rateOf(t *testing.T, ratio Ratio) float64 {
	t.Helper()
	if ratio.Rate == nil {
		t.Fatalf("ratio %+v has no rate", ratio)
	}
	return *ratio.Rate
}

func TestAggregateReportsVerdictsQuestionsModelsAndLabels(t *testing.T) {
	t.Parallel()
	stats := Aggregate(statsFixture(), time.Time{})
	if stats.Checks != 4 || stats.Ready != 1 || stats.Fix != 2 || stats.Error != 1 || stats.Labels != 3 || stats.SkippedLines != 1 {
		t.Fatalf("counts = %+v", stats)
	}
	if len(stats.Questions) != 2 || stats.Questions[1].Key != "P_ac" {
		t.Fatalf("questions = %+v", stats.Questions)
	}
	goal := stats.Questions[0]
	if goal.Yes.Hits != 1 || goal.Yes.Total != 3 || goal.Disputed.Hits != 1 || goal.Arbitrated.Hits != 1 {
		t.Fatalf("goal = %+v", goal)
	}
	if len(stats.Models) != 2 || stats.Models[0].Profile != "d2" || stats.Models[1].Profile != "jev" {
		t.Fatalf("models = %+v", stats.Models)
	}
	d2, jev := stats.Models[0], stats.Models[1]
	if d2.Failed.Hits != 2 || d2.Failed.Total != 4 || d2.MeanInputTokens != nil || d2.LatencyP50MS != 300 || d2.LatencyP95MS != 500 {
		t.Fatalf("d2 = %+v", d2)
	}
	if *jev.MeanInputTokens != 800 || jev.LatencyP50MS != 150 || jev.LatencyP95MS != 200 {
		t.Fatalf("jev latency/tokens = %+v", jev)
	}
	// jev agreed on c1 (yes) and disagreed on c2 (arbiter no); c3 is disputed.
	if jev.Agreement.Hits != 1 || jev.Agreement.Total != 2 || rateOf(t, jev.Accuracy) != 2.0/3 {
		t.Fatalf("jev agreement/accuracy = %+v %+v", jev.Agreement, jev.Accuracy)
	}
	if d2.Agreement.Hits != 2 || d2.Accuracy.Hits != 2 || d2.Accuracy.Total != 2 {
		t.Fatalf("d2 agreement/accuracy = %+v %+v", d2.Agreement, d2.Accuracy)
	}
	arbiter := stats.Arbiter
	if arbiter == nil || arbiter.Failed.Hits != 1 || arbiter.Failed.Total != 2 || arbiter.LatencyP50MS != 9000 {
		t.Fatalf("arbiter = %+v", arbiter)
	}
	if sided := arbiter.SidedWith["d2"]; sided.Hits != 1 || sided.Total != 1 {
		t.Fatalf("sided with d2 = %+v", sided)
	}
	if sided := arbiter.SidedWith["jev"]; sided.Hits != 1 || sided.Total != 2 {
		t.Fatalf("sided with jev = %+v", sided)
	}
	if arbiter.Accuracy.Hits != 2 || arbiter.Accuracy.Total != 2 {
		t.Fatalf("arbiter accuracy = %+v", arbiter.Accuracy)
	}
	if stats.ConsensusAccuracy.Hits != 2 || stats.ConsensusAccuracy.Total != 2 {
		t.Fatalf("consensus accuracy = %+v", stats.ConsensusAccuracy)
	}
}

func TestAggregateHonoursTheWindow(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 10, 13, 30, 0, 0, time.UTC)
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
	if len(report.Cases) != 2 || report.Cases[0].CheckID != "c3" || report.Cases[1].CheckID != "c2" {
		t.Fatalf("cases = %+v", report.Cases)
	}
	settled := report.Cases[1]
	if settled.Version != "v2" || settled.BriefSHA256 != NewText("", "two").SHA256 || *settled.ArbiterYes || settled.ArbiterWhy != "the full reasoning, untruncated" || settled.ArbiterModel != "gpt-6-luna" || settled.Votes[0].Snapshot != "jev-1.14.0" {
		t.Fatalf("settled = %+v", settled)
	}
	if report.Cases[0].ArbiterError != "timed out after 2m" {
		t.Fatalf("failed case = %+v", report.Cases[0])
	}
	if len(report.Versions) != 3 || report.Versions[0].Version != "v1" || report.Versions[1].Version != "v2" || report.Versions[2].Question != "P_ac" {
		t.Fatalf("versions = %+v", report.Versions)
	}
	v2 := report.Versions[1]
	if v2.Disputed.Hits != 1 || v2.Disputed.Total != 2 || v2.ArbiterAgreement["d2"].Hits != 1 || v2.ArbiterAgreement["jev"].Total != 2 {
		t.Fatalf("v2 = %+v", v2)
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
