package briefcheck

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sneat-dev/wb/internal/wbconfig"
)

// Statuses and verdicts of one brief check. Only StatusReady is success.
const (
	StatusReady = "ready"
	StatusFix   = "fix"
	StatusError = "error"

	VerdictReady = "READY"
	VerdictFix   = "FIX"
)

// Consensus rules and per-question consensus values.
const (
	RuleUnanimous = "unanimous"
	RuleMajority  = "majority"

	ConsensusYes      = "yes"
	ConsensusNo       = "no"
	ConsensusDisputed = "disputed"
	// ConsensusSingle is the voters' consensus when only one voter answered.
	ConsensusSingle = "single"

	ResolvedByVoters  = "voters"
	ResolvedByArbiter = "arbiter"
)

// Arbitration modes: when the arbiter is asked about disputed questions.
const (
	// ArbitrateDecisive asks it only when its answers could turn the verdict
	// into READY: no question is agreed no and the voter quorum is met.
	ArbitrateDecisive = wbconfig.BriefArbitrateDecisive
	// ArbitrateAlways asks it about every dispute, to collect its reasoning.
	ArbitrateAlways = wbconfig.BriefArbitrateAlways
	// ArbitrateNever never asks it.
	ArbitrateNever = wbconfig.BriefArbitrateNever

	// SkippedNonDecisive records a dispute decisive mode did not pay for.
	SkippedNonDecisive = "non-decisive"
	// SkippedNoQuorum records a dispute left because too few voters answered.
	SkippedNoQuorum = "no-quorum"
)

// Voter is one parallel decision call.
type Voter struct {
	Name     string
	Profile  wbconfig.DecisionProfile
	Provider Provider
	Timeout  time.Duration
}

// ArbiterSpec is the configured arbiter for disputed questions.
type ArbiterSpec struct {
	Name    string
	Profile wbconfig.DecisionProfile
	Arbiter Arbiter
	Timeout time.Duration
}

// Plan is one brief check.
type Plan struct {
	Brief          string
	OriginalPrompt *string
	Questions      Questions
	Voters         []Voter
	// Arbiter is nil when arbitration is disabled.
	Arbiter *ArbiterSpec
	// Arbitrate is the arbitration mode; empty means ArbitrateDecisive.
	Arbitrate string
	Rule      string
	// MinResponses is how many voters must answer; the arbiter never counts.
	MinResponses int
}

// VoterResult is one voter's call, success or failure.
type VoterResult struct {
	Profile       string            `json:"profile"`
	Provider      string            `json:"provider"`
	Model         string            `json:"model"`
	Snapshot      string            `json:"snapshot,omitempty"`
	OK            bool              `json:"ok"`
	LatencyMS     int64             `json:"latency_ms"`
	HTTPStatus    int               `json:"http_status,omitempty"`
	Retries       int               `json:"retries"`
	Attempts      []Attempt         `json:"attempts"`
	RequestSHA256 string            `json:"request_sha256,omitempty"`
	ErrorClass    string            `json:"error_class,omitempty"`
	Error         string            `json:"error,omitempty"`
	ErrorDetail   string            `json:"error_detail,omitempty"`
	Answers       map[string]Answer `json:"answers,omitempty"`
}

// ArbiterResult is the arbiter call, when one was made.
type ArbiterResult struct {
	Profile      string                   `json:"profile"`
	Provider     string                   `json:"provider"`
	Model        string                   `json:"model"`
	OK           bool                     `json:"ok"`
	LatencyMS    int64                    `json:"latency_ms"`
	Retries      int                      `json:"retries"`
	Attempts     []Attempt                `json:"attempts"`
	PromptSHA256 string                   `json:"prompt_sha256,omitempty"`
	Questions    []string                 `json:"questions"`
	ErrorClass   string                   `json:"error_class,omitempty"`
	Error        string                   `json:"error,omitempty"`
	ErrorDetail  string                   `json:"error_detail,omitempty"`
	Answers      map[string]ArbiterAnswer `json:"answers,omitempty"`
}

// QuestionVote is one responding voter's answer to one noul question.
type QuestionVote struct {
	Profile  string  `json:"profile"`
	Model    string  `json:"model"`
	Snapshot string  `json:"snapshot,omitempty"`
	P        float64 `json:"p"`
}

// ModelID is the most specific model identity known: the snapshot the API
// reported, else the requested model.
func (vote QuestionVote) ModelID() string {
	if vote.Snapshot != "" {
		return vote.Snapshot
	}
	return vote.Model
}

// Yes is the vote a probability makes: yes above one half.
func (vote QuestionVote) Yes() bool { return vote.P > 0.5 }

// ScoreVote is one responding voter's answer to one score question.
type ScoreVote struct {
	Profile       string             `json:"profile"`
	Score         float64            `json:"score"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
}

// QuestionOutcome is one question's result.
type QuestionOutcome struct {
	Key     string `json:"key"`
	Type    string `json:"type"`
	Version string `json:"version"`
	// VoterConsensus is what the voters alone reached: yes, no, disputed, or
	// single when only one voter answered.
	VoterConsensus string `json:"voter_consensus,omitempty"`
	// Consensus is the final answer: yes, no or disputed.
	Consensus  string         `json:"consensus,omitempty"`
	ResolvedBy string         `json:"resolved_by,omitempty"`
	Votes      []QuestionVote `json:"votes,omitempty"`
	ArbiterYes *bool          `json:"arbiter_yes,omitempty"`
	ArbiterWhy string         `json:"arbiter_why,omitempty"`
	Scores     []ScoreVote    `json:"scores,omitempty"`
	MeanScore  *float64       `json:"mean_score,omitempty"`
}

// Outcome is one whole check.
type Outcome struct {
	Status       string `json:"status"`
	Verdict      string `json:"verdict,omitempty"`
	Rule         string `json:"consensus_rule"`
	MinResponses int    `json:"min_responses"`
	// Responses counts the voters that answered; the arbiter never counts.
	Responses int           `json:"responses"`
	Voters    []VoterResult `json:"voters"`
	// Arbitrate is the arbitration mode the check ran with.
	Arbitrate string         `json:"arbitrate"`
	Arbiter   *ArbiterResult `json:"arbiter,omitempty"`
	// ArbiterSkipped is SkippedNonDecisive when a dispute was left to stand
	// because no arbiter answer could have made the brief READY.
	ArbiterSkipped string            `json:"arbiter_skipped,omitempty"`
	Questions      []QuestionOutcome `json:"questions"`
	AgreedNo       []string          `json:"agreed_no"`
	Disputed       []string          `json:"disputed"`
	WallTimeMS     int64             `json:"wall_time_ms"`
	Error          string            `json:"error,omitempty"`
}

// Run asks every voter in parallel, settles disputes with the arbiter, and
// reduces the answers to a verdict. It never returns StatusReady unless at
// least MinResponses voters answered and every noul question ended yes. The
// arbiter never stands in for a missing voter: a lone voter is never
// arbitrated, and a failed arbiter leaves the check FIX.
func Run(ctx context.Context, plan Plan, now func() time.Time) Outcome {
	started := now()
	outcome := vote(ctx, plan, now)
	settle(ctx, plan, &outcome, false, now)
	outcome.WallTimeMS = now().Sub(started).Milliseconds()
	return outcome
}

// vote asks every voter and forms each question's voter consensus.
func vote(ctx context.Context, plan Plan, now func() time.Time) Outcome {
	mode := plan.Arbitrate
	if mode == "" {
		mode = ArbitrateDecisive
	}
	outcome := Outcome{Rule: plan.Rule, MinResponses: plan.MinResponses, Arbitrate: mode, AgreedNo: []string{}, Disputed: []string{}}
	outcome.Voters = askVoters(ctx, plan, now)
	for _, voter := range outcome.Voters {
		if voter.OK {
			outcome.Responses++
		}
	}
	outcome.Questions = voterConsensus(plan, outcome.Voters)
	return outcome
}

// settle asks the arbiter when its answers could still matter, then sets
// the verdict. readyLost is true when READY is already impossible for
// reasons outside this outcome (another request of the same task check), so
// decisive mode skips the arbiter.
func settle(ctx context.Context, plan Plan, outcome *Outcome, readyLost bool, now func() time.Time) {
	// The arbiter is asked only once the voter quorum is met, in every mode.
	if cases := arbiterCases(plan, outcome.Questions); len(cases) > 0 && plan.Arbiter != nil && outcome.Arbitrate != ArbitrateNever {
		switch {
		case outcome.Responses < plan.MinResponses:
			outcome.ArbiterSkipped = SkippedNoQuorum
		case outcome.Arbitrate == ArbitrateDecisive && (readyLost || !decisive(outcome.Questions)):
			outcome.ArbiterSkipped = SkippedNonDecisive
		default:
			outcome.Arbiter = arbitrate(ctx, plan, cases, now)
			applyArbiter(outcome.Questions, outcome.Arbiter)
		}
	}
	finish(outcome)
}

// decisive reports whether arbiter answers could turn the verdict into READY:
// no question is already agreed no, and none has a lone voter's no (which
// stands when min_responses is 1, and is no verdict otherwise).
func decisive(outcomes []QuestionOutcome) bool {
	for _, outcome := range outcomes {
		if outcome.VoterConsensus == ConsensusNo || outcome.VoterConsensus == ConsensusSingle && !outcome.Votes[0].Yes() {
			return false
		}
	}
	return true
}

func askVoters(ctx context.Context, plan Plan, now func() time.Time) []VoterResult {
	results := make([]VoterResult, len(plan.Voters))
	var group sync.WaitGroup
	for index, voter := range plan.Voters {
		group.Add(1)
		go func() {
			defer group.Done()
			results[index] = askVoter(ctx, plan, voter, now)
		}()
	}
	group.Wait()
	return results
}

func askVoter(ctx context.Context, plan Plan, voter Voter, now func() time.Time) VoterResult {
	result := VoterResult{Profile: voter.Name, Provider: voter.Profile.Provider, Model: voter.Profile.Model}
	callCtx, cancel := context.WithTimeout(ctx, voter.Timeout)
	defer cancel()
	started := now()
	response, err := voter.Provider.Ask(callCtx, plan.Brief, plan.Questions)
	result.LatencyMS = now().Sub(started).Milliseconds()
	result.Snapshot = response.Snapshot
	result.Attempts = response.Attempts
	result.HTTPStatus = response.HTTPStatus
	result.RequestSHA256 = response.RequestSHA256
	result.Retries = retries(response.Attempts)
	if err == nil {
		// Every provider's reply is held to the same contract here, so a
		// partial reply is a failed voter, never a silent vote.
		if invalid := validateAnswers(plan.Questions, response.Answers); invalid != nil {
			err = &ProviderError{Class: ClassMalformed, Message: "malformed reply", Detail: invalid.Error()}
		}
	}
	if err != nil {
		result.ErrorClass, result.Error, result.ErrorDetail = classify(callCtx, err, voter.Timeout)
		return result
	}
	result.OK = true
	result.Answers = response.Answers
	return result
}

// classify gives a failure its stable class, the fixed message ordinary
// output shows, and the private detail only the store keeps; a call past its
// deadline is a timeout whatever the transport said.
func classify(ctx context.Context, err error, timeout time.Duration) (class, message, detail string) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ClassTimeout, fmt.Sprintf("timed out after %s", timeout), ""
	}
	var providerErr *ProviderError
	if errors.As(err, &providerErr) {
		return providerErr.Class, providerErr.Message, providerErr.Detail
	}
	return "failed", "failed", err.Error()
}

func voterConsensus(plan Plan, voters []VoterResult) []QuestionOutcome {
	outcomes := make([]QuestionOutcome, 0, len(plan.Questions.List))
	for _, question := range plan.Questions.List {
		outcome := QuestionOutcome{Key: question.Key, Type: question.Type, Version: question.Version}
		for _, voter := range voters {
			if !voter.OK {
				continue
			}
			answer := voter.Answers[question.Key]
			if question.Type == TypeScore {
				outcome.Scores = append(outcome.Scores, ScoreVote{Profile: voter.Profile, Score: *answer.Score, Probabilities: answer.Probabilities})
				continue
			}
			outcome.Votes = append(outcome.Votes, QuestionVote{Profile: voter.Profile, Model: voter.Model, Snapshot: voter.Snapshot, P: *answer.P})
		}
		if question.Type == TypeScore {
			outcome.MeanScore = meanScore(outcome.Scores)
		} else if len(outcome.Votes) > 0 {
			outcome.VoterConsensus = decide(plan.Rule, outcome.Votes)
			outcome.Consensus = outcome.VoterConsensus
			outcome.ResolvedBy = ResolvedByVoters
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes
}

// decide applies the rule to the votes of at least one responding voter. A
// single voter's vote is recorded as single: it is never arbitrated, and it
// counts as the answer only when min_responses allows one voter.
func decide(rule string, votes []QuestionVote) string {
	yes := 0
	for _, vote := range votes {
		if vote.Yes() {
			yes++
		}
	}
	no := len(votes) - yes
	switch {
	case len(votes) == 1:
		return ConsensusSingle
	case yes == len(votes):
		return ConsensusYes
	case no == len(votes):
		return ConsensusNo
	case rule == RuleMajority && yes > no:
		return ConsensusYes
	case rule == RuleMajority && no > yes:
		return ConsensusNo
	default:
		return ConsensusDisputed
	}
}

func meanScore(scores []ScoreVote) *float64 {
	if len(scores) == 0 {
		return nil
	}
	total := 0.0
	for _, score := range scores {
		total += score.Score
	}
	mean := total / float64(len(scores))
	return &mean
}

// arbiterCases are the questions the arbiter may decide: the disputed ones.
// A lone voter's answer is never arbitrated, so the arbiter can never stand in
// for a missing voter.
func arbiterCases(plan Plan, outcomes []QuestionOutcome) []ArbiterCase {
	var cases []ArbiterCase
	for index, outcome := range outcomes {
		if outcome.VoterConsensus == ConsensusDisputed {
			cases = append(cases, ArbiterCase{Question: plan.Questions.List[index], Votes: outcome.Votes})
		}
	}
	return cases
}

func arbitrate(ctx context.Context, plan Plan, cases []ArbiterCase, now func() time.Time) *ArbiterResult {
	spec := plan.Arbiter
	result := &ArbiterResult{Profile: spec.Name, Provider: spec.Profile.Provider, Model: spec.Profile.Model}
	for _, item := range cases {
		result.Questions = append(result.Questions, item.Question.Key)
	}
	callCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()
	started := now()
	reply, err := spec.Arbiter.Arbitrate(callCtx, plan.Brief, plan.OriginalPrompt, cases)
	result.LatencyMS = now().Sub(started).Milliseconds()
	result.Attempts = reply.Attempts
	result.PromptSHA256 = reply.PromptSHA256
	result.Retries = retries(reply.Attempts)
	if err != nil {
		result.ErrorClass, result.Error, result.ErrorDetail = classify(callCtx, err, spec.Timeout)
		return result
	}
	result.OK = true
	result.Answers = reply.Answers
	return result
}

func applyArbiter(outcomes []QuestionOutcome, arbiter *ArbiterResult) {
	for index := range outcomes {
		answer, ok := arbiter.Answers[outcomes[index].Key]
		if !ok {
			continue
		}
		yes := answer.Yes
		outcomes[index].ArbiterYes = &yes
		outcomes[index].ArbiterWhy = answer.Why
		outcomes[index].ResolvedBy = ResolvedByArbiter
		outcomes[index].Consensus = ConsensusNo
		if yes {
			outcomes[index].Consensus = ConsensusYes
		}
	}
}

// finish sets status, verdict and the FIX lists.
func finish(outcome *Outcome) {
	for index, question := range outcome.Questions {
		if question.Consensus == ConsensusSingle {
			// A lone voter's answer stands; it is reachable only when
			// min_responses is explicitly 1.
			outcome.Questions[index].Consensus = ConsensusNo
			if question.Votes[0].Yes() {
				outcome.Questions[index].Consensus = ConsensusYes
			}
		}
		switch outcome.Questions[index].Consensus {
		case ConsensusNo:
			outcome.AgreedNo = append(outcome.AgreedNo, question.Key)
		case ConsensusDisputed:
			outcome.Disputed = append(outcome.Disputed, question.Key)
		}
	}
	if outcome.Responses < outcome.MinResponses {
		outcome.Status = StatusError
		outcome.Error = fmt.Sprintf("%d of the required %d voters answered; no verdict", outcome.Responses, outcome.MinResponses)
		return
	}
	outcome.Status, outcome.Verdict = StatusReady, VerdictReady
	// A failed arbiter leaves its disputes disputed; the explicit check keeps
	// that true whatever the lists say.
	failedArbiter := outcome.Arbiter != nil && !outcome.Arbiter.OK
	if failedArbiter || len(outcome.AgreedNo)+len(outcome.Disputed) > 0 {
		outcome.Status, outcome.Verdict = StatusFix, VerdictFix
	}
}
