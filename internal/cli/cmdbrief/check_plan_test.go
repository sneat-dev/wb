package cmdbrief

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

// capturePlan records the plan the command hands to the check.
func capturePlan(h *harness) *briefcheck.Plan {
	captured := &briefcheck.Plan{}
	run := h.deps.Run
	h.deps.Run = func(ctx context.Context, plan briefcheck.Plan, now func() time.Time) briefcheck.Outcome {
		*captured = plan
		return run(ctx, plan, now)
	}
	return captured
}

// Ruling 1: only voters count toward min_responses, so a lone voter plus the
// arbiter is refused before any model is asked.
func TestCheckRefusesAQuorumOnlyTheArbiterCouldMeet(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, _, err := h.run("", "check", "/work/brief.md", "--profile", "jev")
	if exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), "min_responses 2 can never be met by 1 distinct voter(s); the arbiter never counts") {
		t.Fatalf("err = %v", err)
	}
}

// Ruling 2: two profiles naming one provider and model give one vote.
func TestCheckCountsAliasesOfOneModelAsOneVoter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.decision.Profiles["jev2"] = wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderTypesafe, Model: "jev-latest", APIKeyEnv: "OTHER_KEY"}
	h.decision.Profiles["sol"] = wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderGemini, Model: "sol-1", APIKeyEnv: "SOL_KEY"}
	h.answers["jev2"], h.answers["sol"] = yesTo("P_goal", "P_ac"), yesTo("P_goal", "P_ac")
	plan := capturePlan(h)
	stdout, stderr, err := h.run("", "check", "/work/brief.md", "--profile", "jev,jev2,sol")
	if exitCode(err) != 0 || len(plan.Voters) != 2 || plan.Voters[0].Name != "jev" || plan.Voters[1].Name != "sol" {
		t.Fatalf("err = %v, voters = %+v\n%s", err, plan.Voters, stdout)
	}
	if !strings.Contains(stderr, `profile "jev2" is the same model as "jev"; asked once`) || !strings.Contains(stdout, "READY  2 responses (minimum 2)") {
		t.Fatalf("stderr = %q\n%s", stderr, stdout)
	}
	_, _, err = h.run("", "check", "/work/brief.md", "--profile", "jev,jev2")
	if exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), "can never be met by 1 distinct voter(s)") {
		t.Fatalf("aliases alone: err = %v", err)
	}
}

// Ruling 1: an explicit minimum of one is allowed, with a warning.
func TestCheckWarnsWhenOneVoterMayDecide(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, stderr, err := h.run("", "check", "/work/brief.md", "--profile", "jev", "--min-responses", "1")
	if exitCode(err) != 0 || !strings.Contains(stderr, "warning: min_responses 1 lets one voter decide") {
		t.Fatalf("flag: err = %v, stderr = %q", err, stderr)
	}
	h.briefs.MinResponses, h.briefs.MinResponsesSet = 1, true
	_, stderr, err = h.run("", "check", "/work/brief.md", "--profile", "jev")
	if exitCode(err) != 0 || !strings.Contains(stderr, "warning: min_responses 1") {
		t.Fatalf("config: err = %v, stderr = %q", err, stderr)
	}
}

// Ruling 3: the arbitration mode comes from --arbitrate, else the config,
// and never drops the arbiter.
func TestCheckArbitrationModeComesFromTheFlagThenTheConfig(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	plan := capturePlan(h)
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != 0 || plan.Arbitrate != briefcheck.ArbitrateDecisive || plan.Arbiter == nil {
		t.Fatalf("default: err = %v, plan = %+v", err, plan)
	}
	h.briefs.Arbitrate = wbconfig.BriefArbitrateAlways
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != 0 || plan.Arbitrate != briefcheck.ArbitrateAlways {
		t.Fatalf("config: err = %v, plan = %+v", err, plan)
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--arbitrate", "never"); exitCode(err) != 0 || plan.Arbitrate != briefcheck.ArbitrateNever || plan.Arbiter != nil {
		t.Fatalf("never: err = %v, plan = %+v", err, plan)
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--arbitrate", "sometimes"); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), "--arbitrate must be one of decisive, always, never") {
		t.Fatalf("bad mode: err = %v", err)
	}
	// Round 2 ruling 11: an empty value is a usage error, not the default.
	if _, _, err := h.run("", "check", "/work/brief.md", "--arbitrate="); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), `--arbitrate must be one of decisive, always, never, got ""`) {
		t.Fatalf("empty mode: err = %v", err)
	}
}

// Round 2 ruling 5: a configuration whose own voter list cannot meet the
// quorum, or whose arbiter model is not approved, still serves every
// read-only verb and check --arbitrate never; check refuses it only after
// its flags are applied.
func TestOnlyCheckValidatesTheQuorumAndTheArbiterModel(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.briefs.CheckProfiles = []string{"jev"}
	h.decision.Profiles["luna"] = wbconfig.DecisionProfile{Provider: wbconfig.DecisionProviderCodex, Model: "gpt-5"}
	h.deps.NewArbiter = func(profile wbconfig.DecisionProfile, _ []string) (briefcheck.Arbiter, error) {
		return briefcheck.NewArbiter(profile, briefcheck.DefaultArbiterDeps())
	}
	for _, args := range [][]string{{"stats"}, {"stats", "--disputes"}, {"checks", "/work/brief.md"}} {
		if _, _, err := h.run("", args...); exitCode(err) != 0 {
			t.Fatalf("%v: err = %v", args, err)
		}
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--arbitrate", "never"); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), "min_responses 2 can never be met by 1 distinct voter(s)") {
		t.Fatalf("lone profile: err = %v", err)
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--profile", "jev,d2"); exitCode(err) != shared.ExitUsage || !strings.Contains(err.Error(), `arbiter model "gpt-5" is not approved`) {
		t.Fatalf("unapproved arbiter: err = %v", err)
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--profile", "jev,d2", "--arbitrate", "never"); exitCode(err) != 0 {
		t.Fatalf("never: err = %v", err)
	}
}

// Ruling 9: --timeout bounds voters only; the arbiter has --arbiter-timeout,
// defaulting to its profile's timeout.
func TestCheckTimeoutsBoundVotersAndTheArbiterSeparately(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	luna := h.decision.Profiles["luna"]
	luna.Timeout = 3 * time.Minute
	h.decision.Profiles["luna"] = luna
	plan := capturePlan(h)
	if _, _, err := h.run("", "check", "/work/brief.md", "--timeout", "5s"); exitCode(err) != 0 || plan.Voters[0].Timeout != 5*time.Second || plan.Arbiter.Timeout != 3*time.Minute {
		t.Fatalf("--timeout: err = %v, voter %s, arbiter %s", err, plan.Voters[0].Timeout, plan.Arbiter.Timeout)
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--arbiter-timeout", "30s"); exitCode(err) != 0 || plan.Arbiter.Timeout != 30*time.Second {
		t.Fatalf("--arbiter-timeout: err = %v, arbiter %s", err, plan.Arbiter.Timeout)
	}
	luna.Timeout = 0
	h.decision.Profiles["luna"] = luna
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != 0 || plan.Arbiter.Timeout != DefaultArbiterTimeout {
		t.Fatalf("default: err = %v, arbiter %s", err, plan.Arbiter.Timeout)
	}
	if _, _, err := h.run("", "check", "/work/brief.md", "--arbiter-timeout", "0s"); exitCode(err) != shared.ExitUsage {
		t.Fatalf("zero: err = %v", err)
	}
}

// Ruling 3: a dispute decisive mode did not pay for is reported as skipped.
func TestCheckReportsASkippedArbitration(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.answers["jev"], h.answers["d2"] = map[string]float64{"P_goal": 0.1, "P_ac": 0.9}, map[string]float64{"P_goal": 0.1, "P_ac": 0.2}
	stdout, _, err := h.run("", "check", "/work/brief.md")
	if exitCode(err) != shared.ExitFindings || !strings.Contains(stdout, "arbiter: skipped(non-decisive)") || len(h.arbiter.original) != 0 {
		t.Fatalf("err = %v\n%s", err, stdout)
	}
	if record := h.records().Checks[0]; record.ArbiterSkipped != briefcheck.SkippedNonDecisive || record.Arbitrate != briefcheck.ArbitrateDecisive {
		t.Fatalf("record = %+v", record.Outcome)
	}
}

// Ruling 6: the arbiter is told every configured voter's key variable, so it
// never receives one.
func TestCheckKeepsEveryVoterKeyFromTheArbiter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.answers["d2"] = yesTo("P_goal")
	if _, _, err := h.run("", "check", "/work/brief.md"); exitCode(err) != 0 || strings.Join(h.excluded, ",") != "GEMINI_API_KEY,JEV_API_KEY" {
		t.Fatalf("err = %v, excluded = %v", err, h.excluded)
	}
}
