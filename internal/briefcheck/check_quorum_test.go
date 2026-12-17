package briefcheck

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// Ruling 1: the arbiter never stands in for a missing voter.
func TestAMissingVoterIsAnErrorEvenWhenTheArbiterSaysYes(t *testing.T) {
	t.Parallel()
	arbiter := &recordingArbiter{answers: map[string]bool{"P_goal": true, "P_ac": true}}
	slow := voter("d2", scriptedProvider{block: true})
	slow.Timeout = 20 * time.Millisecond
	outcome := Run(context.Background(), planWith(t, RuleUnanimous, arbiter, voter("jev", scriptedProvider{p: yes()}), slow), time.Now)
	if outcome.Status != StatusError || outcome.Verdict != "" || outcome.Responses != 1 {
		t.Fatalf("outcome = %+v", outcome)
	}
	if len(arbiter.cases) != 0 || outcome.Arbiter != nil {
		t.Fatalf("a lone voter was arbitrated: %+v", arbiter.cases)
	}
}

// Ruling 1: with min_responses 1 a lone voter's answer stands unarbitrated,
// and a failed arbiter on a real dispute leaves FIX.
func TestAFailedArbiterIsFixEvenWithOneRequiredResponse(t *testing.T) {
	t.Parallel()
	split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
	arbiter := &recordingArbiter{err: &ProviderError{Class: ClassMalformed, Message: "malformed twice"}}
	plan := planWith(t, RuleUnanimous, arbiter, voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{p: split}))
	plan.MinResponses = 1
	outcome := Run(context.Background(), plan, time.Now)
	if outcome.Status != StatusFix || outcome.Arbiter == nil || outcome.Arbiter.OK || outcome.Responses != 2 {
		t.Fatalf("outcome = %+v", outcome)
	}
	lone := &recordingArbiter{answers: map[string]bool{"P_goal": false, "P_ac": false}}
	plan = planWith(t, RuleUnanimous, lone, voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{err: &ProviderError{Class: ClassNetwork, Message: "down"}}))
	plan.MinResponses = 1
	outcome = Run(context.Background(), plan, time.Now)
	if outcome.Status != StatusReady || len(lone.cases) != 0 || outcome.Arbiter != nil || question(outcome, "P_goal").VoterConsensus != ConsensusSingle {
		t.Fatalf("lone voter: outcome = %+v, cases = %+v", outcome, lone.cases)
	}
}

// Ruling 3: under decisive, an agreed no already forces FIX, so the arbiter
// is not paid for; always still asks it, and never does not.
func TestDecisiveArbitrationSkipsADisputeThatCannotChangeTheVerdict(t *testing.T) {
	t.Parallel()
	noAndSplit := map[string]float64{"P_goal": 0.2, "P_ac": 0.3}
	noAndYes := map[string]float64{"P_goal": 0.2, "P_ac": 0.9}
	voters := func() []Voter {
		return []Voter{voter("jev", scriptedProvider{p: noAndSplit}), voter("d2", scriptedProvider{p: noAndYes})}
	}
	decisive := &recordingArbiter{answers: map[string]bool{"P_ac": true}}
	outcome := Run(context.Background(), planWith(t, RuleUnanimous, decisive, voters()...), time.Now)
	if len(decisive.cases) != 0 || outcome.Arbiter != nil || outcome.ArbiterSkipped != SkippedNonDecisive || outcome.Arbitrate != ArbitrateDecisive {
		t.Fatalf("decisive: outcome = %+v", outcome)
	}
	if outcome.Status != StatusFix || !reflect.DeepEqual(outcome.AgreedNo, []string{"P_goal"}) || !reflect.DeepEqual(outcome.Disputed, []string{"P_ac"}) {
		t.Fatalf("decisive verdict = %+v", outcome)
	}
	always := &recordingArbiter{answers: map[string]bool{"P_ac": true}}
	plan := planWith(t, RuleUnanimous, always, voters()...)
	plan.Arbitrate = ArbitrateAlways
	outcome = Run(context.Background(), plan, time.Now)
	if len(always.cases) != 1 || outcome.Arbiter == nil || outcome.ArbiterSkipped != "" || outcome.Status != StatusFix || outcome.Arbitrate != ArbitrateAlways {
		t.Fatalf("always: outcome = %+v", outcome)
	}
	never := &recordingArbiter{}
	plan = planWith(t, RuleUnanimous, never, voter("jev", scriptedProvider{p: yes()}), voter("d2", scriptedProvider{p: noAndYes}))
	plan.Arbitrate = ArbitrateNever
	outcome = Run(context.Background(), plan, time.Now)
	if len(never.cases) != 0 || outcome.Arbiter != nil || outcome.ArbiterSkipped != "" || outcome.Status != StatusFix {
		t.Fatalf("never: outcome = %+v", outcome)
	}
}

// Ruling 3: under decisive, a dispute is skipped when the voter quorum is not
// met, because no arbiter answer could make it READY.
// Round 2 ruling 6: in every mode, always included, the arbiter is asked
// only once the voter quorum is met.
func TestArbitrationInEveryModeSkipsWhenTheQuorumIsUnmet(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{ArbitrateDecisive, ArbitrateAlways} {
		split := map[string]float64{"P_goal": 0.9, "P_ac": 0.3}
		arbiter := &recordingArbiter{answers: map[string]bool{"P_ac": true}}
		plan := planWith(t, RuleUnanimous, arbiter, voter("a", scriptedProvider{p: yes()}), voter("b", scriptedProvider{p: split}), voter("c", scriptedProvider{block: true}))
		plan.Voters[2].Timeout = 10 * time.Millisecond
		plan.MinResponses, plan.Arbitrate = 3, mode
		outcome := Run(context.Background(), plan, time.Now)
		if len(arbiter.cases) != 0 || outcome.Status != StatusError || outcome.ArbiterSkipped != SkippedNoQuorum {
			t.Fatalf("%s: outcome = %+v", mode, outcome)
		}
	}
}

// Round 2 ruling 11 (Opus R1): two profiles that reach one model snapshot
// are one vote, so they cannot make a quorum of two; voters that report no
// snapshot are never merged.
func TestVotersAnsweringWithOneSnapshotCountOnce(t *testing.T) {
	t.Parallel()
	arbiter := &recordingArbiter{}
	plan := planWith(t, RuleUnanimous, arbiter, voter("jev", scriptedProvider{p: yes(), snapshot: "jev-1.14.0"}), voter("jev-pinned", scriptedProvider{p: yes(), snapshot: "jev-1.14.0"}))
	outcome := Run(context.Background(), plan, time.Now)
	if outcome.Status != StatusError || outcome.Responses != 1 || outcome.Voters[1].ErrorClass != ClassDuplicate || outcome.Voters[1].Answers != nil || len(question(outcome, "P_goal").Votes) != 1 {
		t.Fatalf("outcome = %+v", outcome)
	}
	plan = planWith(t, RuleUnanimous, arbiter, voter("a", scriptedProvider{p: yes()}), voter("b", scriptedProvider{p: yes()}))
	if outcome := Run(context.Background(), plan, time.Now); outcome.Status != StatusReady || outcome.Responses != 2 {
		t.Fatalf("snapshotless voters: outcome = %+v", outcome)
	}
}
