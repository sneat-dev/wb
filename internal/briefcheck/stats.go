package briefcheck

import (
	"math"
	"slices"
	"sort"
	"time"
)

// Ratio is a count of hits out of a total, with the rate when total > 0.
type Ratio struct {
	Hits  int      `json:"hits"`
	Total int      `json:"total"`
	Rate  *float64 `json:"rate"`
}

func (ratio *Ratio) add(hit bool) {
	ratio.Total++
	if hit {
		ratio.Hits++
	}
	rate := float64(ratio.Hits) / float64(ratio.Total)
	ratio.Rate = &rate
}

// QuestionStats aggregates one question key across checks that reached a
// verdict; error checks never count.
type QuestionStats struct {
	Key string `json:"key"`
	// Yes is the share of decided (yes or no) outcomes that ended yes; an
	// unresolved dispute is not in the denominator.
	Yes Ratio `json:"yes"`
	// Disputed is the share where the voters disagreed, among outcomes at
	// least two voters answered.
	Disputed Ratio `json:"disputed"`
	// Arbitrated is the share the arbiter decided, among the same outcomes.
	Arbitrated Ratio `json:"arbitrated"`
}

// TokenTotal sums one token count over attempts: Known is the sum of the
// counts reported, Unknown the number of attempts that reported none.
type TokenTotal struct {
	Known   int `json:"known"`
	Unknown int `json:"unknown_attempts"`
}

func (total *TokenTotal) add(count *int) {
	if count == nil {
		total.Unknown++
		return
	}
	total.Known += *count
}

// TokenTotals is the spend of every attempt, retries and failures included.
type TokenTotals struct {
	Attempts    int        `json:"attempts"`
	Input       TokenTotal `json:"input_tokens"`
	CachedInput TokenTotal `json:"cached_input_tokens"`
	Output      TokenTotal `json:"output_tokens"`
	Reasoning   TokenTotal `json:"reasoning_tokens"`
}

func (totals *TokenTotals) add(attempts []Attempt) {
	for _, attempt := range attempts {
		totals.Attempts++
		totals.Input.add(attempt.InputTokens)
		totals.CachedInput.add(attempt.CachedInputTokens)
		totals.Output.add(attempt.OutputTokens)
		totals.Reasoning.add(attempt.ReasoningTokens)
	}
}

// ModelStats aggregates one voting model, identified by its provider and the
// snapshot the API reported (else the requested model), so a repointed
// profile or a new model version is never pooled with the old one.
type ModelStats struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Profiles are the profile names that asked this model.
	Profiles []string `json:"profiles"`
	// Failed is the share of calls to this model that failed.
	Failed Ratio `json:"failed"`
	// Agreement is how often its vote matched a final yes/no consensus that
	// at least one other voter took part in.
	Agreement    Ratio       `json:"agreement"`
	LatencyP50MS int64       `json:"latency_p50_ms"`
	LatencyP95MS int64       `json:"latency_p95_ms"`
	Tokens       TokenTotals `json:"tokens"`
	// Accuracy is agreement with human labels.
	Accuracy  Ratio   `json:"accuracy"`
	latencies []int64 // successful calls only
}

// ArbiterStats aggregates the arbiter calls.
type ArbiterStats struct {
	Failed       Ratio            `json:"failed"`
	LatencyP50MS int64            `json:"latency_p50_ms"`
	LatencyP95MS int64            `json:"latency_p95_ms"`
	Tokens       TokenTotals      `json:"tokens"`
	SidedWith    map[string]Ratio `json:"sided_with"`
	Accuracy     Ratio            `json:"accuracy"`
	latencies    []int64
}

// Stats is the report over a window of checks.
type Stats struct {
	Checks       int `json:"checks"`
	Ready        int `json:"ready"`
	Fix          int `json:"fix"`
	Error        int `json:"error"`
	Labels       int `json:"labels"`
	SkippedLines int `json:"skipped_lines,omitempty"`
	// Arbitrations counts checks that called the arbiter, and
	// ArbitrationsSkipped those whose disputes decisive mode did not pay for.
	Arbitrations        int             `json:"arbitrations"`
	ArbitrationsSkipped int             `json:"arbitrations_skipped"`
	Questions           []QuestionStats `json:"questions"`
	Models              []ModelStats    `json:"models"`
	Arbiter             *ArbiterStats   `json:"arbiter,omitempty"`
	ConsensusAccuracy   Ratio           `json:"consensus_accuracy"`
}

// labelKey names one labelled question of one check.
type labelKey struct{ check, question string }

// latestLabels keeps the newest label per check and question: a later label
// corrects an earlier one without rewriting it.
func latestLabels(labels []LabelRecord) map[labelKey]bool {
	latest := map[labelKey]bool{}
	for _, label := range labels {
		latest[labelKey{label.CheckID, label.Question}] = label.Yes
	}
	return latest
}

// inWindow returns the checks at or after since (all when since is zero).
func inWindow(checks []CheckRecord, since time.Time) []CheckRecord {
	var selected []CheckRecord
	for _, check := range checks {
		if since.IsZero() || !check.Time.Before(since) {
			selected = append(selected, check)
		}
	}
	return selected
}

// modelIdentities names each voter's model: its provider and the snapshot it
// reported. A call that failed before reporting one is attributed to the
// latest snapshot that provider and requested model reported in the window,
// else to the requested model.
type modelIdentities map[[2]string]string

func newModelIdentities(checks []CheckRecord) modelIdentities {
	latest := modelIdentities{}
	for _, check := range checks {
		for _, voter := range check.Voters {
			if voter.Snapshot != "" {
				latest[[2]string{voter.Provider, voter.Model}] = voter.Snapshot
			}
		}
	}
	return latest
}

func (latest modelIdentities) of(voter VoterResult) (provider, model string) {
	if voter.Snapshot != "" {
		return voter.Provider, voter.Snapshot
	}
	if snapshot, ok := latest[[2]string{voter.Provider, voter.Model}]; ok {
		return voter.Provider, snapshot
	}
	return voter.Provider, voter.Model
}

// modelKey is the provider-qualified model identity used as a map key and in
// sided_with and arbiter_agreement.
func modelKey(provider, model string) string { return provider + "/" + model }

// voterKeys maps each voter profile of one check to its model key.
func (latest modelIdentities) voterKeys(check CheckRecord) map[string]string {
	keys := map[string]string{}
	for _, voter := range check.Voters {
		keys[voter.Profile] = modelKey(latest.of(voter))
	}
	return keys
}

// answering counts the votes of voters the check recorded; a vote naming no
// recorded voter exists only in a hand-edited record.
func answering(votes []QuestionVote, keys map[string]string) int {
	count := 0
	for _, vote := range votes {
		if _, known := keys[vote.Profile]; known {
			count++
		}
	}
	return count
}

// Aggregate computes Stats over the checks recorded at or after since.
func Aggregate(records Records, since time.Time) Stats {
	stats := Stats{Questions: []QuestionStats{}, Models: []ModelStats{}, SkippedLines: records.Skipped}
	labels := latestLabels(records.Labels)
	questions := map[string]*QuestionStats{}
	var questionOrder []string
	models := map[string]*ModelStats{}
	checks := inWindow(records.Checks, since)
	identities := newModelIdentities(checks)
	for _, check := range checks {
		stats.Checks++
		switch check.Status {
		case StatusReady:
			stats.Ready++
		case StatusFix:
			stats.Fix++
		default:
			stats.Error++
		}
		keys := identities.voterKeys(check)
		for _, voter := range check.Voters {
			key := keys[voter.Profile]
			model, ok := models[key]
			if !ok {
				provider, name := identities.of(voter)
				model = &ModelStats{Provider: provider, Model: name, Profiles: []string{}}
				models[key] = model
			}
			if !slices.Contains(model.Profiles, voter.Profile) {
				model.Profiles = append(model.Profiles, voter.Profile)
			}
			model.Failed.add(!voter.OK)
			model.Tokens.add(voter.Attempts)
			if voter.OK {
				model.latencies = append(model.latencies, voter.LatencyMS)
			}
		}
		if check.ArbiterSkipped != "" {
			stats.ArbitrationsSkipped++
		}
		if check.Arbiter != nil {
			stats.Arbitrations++
			if stats.Arbiter == nil {
				stats.Arbiter = &ArbiterStats{SidedWith: map[string]Ratio{}}
			}
			stats.Arbiter.Failed.add(!check.Arbiter.OK)
			stats.Arbiter.Tokens.add(check.Arbiter.Attempts)
			if check.Arbiter.OK {
				stats.Arbiter.latencies = append(stats.Arbiter.latencies, check.Arbiter.LatencyMS)
			}
		}
		if check.Status == StatusError {
			// Too few voters answered: no question outcome is a verdict.
			continue
		}
		for _, question := range check.Questions {
			if question.Type != TypeNoul || question.Consensus == "" {
				continue
			}
			entry, ok := questions[question.Key]
			if !ok {
				entry = &QuestionStats{Key: question.Key}
				questions[question.Key] = entry
				questionOrder = append(questionOrder, question.Key)
			}
			decided := question.Consensus != ConsensusDisputed
			shared := answering(question.Votes, keys) >= 2
			if decided {
				entry.Yes.add(question.Consensus == ConsensusYes)
			}
			if shared {
				entry.Disputed.add(question.VoterConsensus == ConsensusDisputed)
				entry.Arbitrated.add(question.ResolvedBy == ResolvedByArbiter)
			}
			label, labelled := labels[labelKey{check.CheckID, question.Key}]
			if labelled {
				stats.Labels++
				if decided {
					stats.ConsensusAccuracy.add((question.Consensus == ConsensusYes) == label)
				}
			}
			arbitrated := question.ArbiterYes != nil && stats.Arbiter != nil
			for _, vote := range question.Votes {
				key, known := keys[vote.Profile]
				if !known {
					// Only a hand-edited record names a vote without its voter.
					continue
				}
				model := models[key]
				// A lone voter never counts as agreeing with itself.
				if decided && shared {
					model.Agreement.add(vote.Yes() == (question.Consensus == ConsensusYes))
				}
				if labelled {
					model.Accuracy.add(vote.Yes() == label)
				}
				if arbitrated {
					sided := stats.Arbiter.SidedWith[key]
					sided.add(vote.Yes() == *question.ArbiterYes)
					stats.Arbiter.SidedWith[key] = sided
				}
			}
			if labelled && arbitrated {
				stats.Arbiter.Accuracy.add(*question.ArbiterYes == label)
			}
		}
	}
	for _, key := range questionOrder {
		stats.Questions = append(stats.Questions, *questions[key])
	}
	names := make([]string, 0, len(models))
	for name := range models {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		model := models[name]
		model.LatencyP50MS, model.LatencyP95MS = percentile(model.latencies, 50), percentile(model.latencies, 95)
		stats.Models = append(stats.Models, *model)
	}
	if stats.Arbiter != nil {
		stats.Arbiter.LatencyP50MS, stats.Arbiter.LatencyP95MS = percentile(stats.Arbiter.latencies, 50), percentile(stats.Arbiter.latencies, 95)
	}
	return stats
}

// percentile is the nearest-rank percentile; zero for no samples.
func percentile(samples []int64, rank float64) int64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := append([]int64(nil), samples...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	index := int(math.Ceil(rank/100*float64(len(sorted)))) - 1
	return sorted[max(index, 0)]
}

// DisputeCase is one question the arbiter was asked to decide.
type DisputeCase struct {
	CheckID      string         `json:"check_id"`
	Time         time.Time      `json:"time"`
	BriefSHA256  string         `json:"brief_sha256"`
	Question     string         `json:"question"`
	Version      string         `json:"version"`
	Votes        []QuestionVote `json:"votes"`
	ArbiterModel string         `json:"arbiter_model"`
	ArbiterYes   *bool          `json:"arbiter_yes"`
	ArbiterWhy   string         `json:"arbiter_why,omitempty"`
	ArbiterError string         `json:"arbiter_error,omitempty"`
}

// VersionStats aggregates one version of one question.
type VersionStats struct {
	Question string `json:"question"`
	Version  string `json:"version"`
	// Disputed is the share of outcomes at least two voters answered where
	// they disagreed; error checks never count.
	Disputed Ratio `json:"disputed"`
	// ArbiterAgreement is, per voting model (provider/snapshot), how often
	// the arbiter sided with it.
	ArbiterAgreement map[string]Ratio `json:"arbiter_agreement"`
}

// DisputeReport lists arbitrated cases newest first, and dispute rates per
// question version: the evidence for which question to rewrite next.
type DisputeReport struct {
	Cases    []DisputeCase  `json:"cases"`
	Versions []VersionStats `json:"versions"`
}

// Disputes builds the dispute report, optionally for one question key.
func Disputes(records Records, since time.Time, question string) DisputeReport {
	report := DisputeReport{Cases: []DisputeCase{}, Versions: []VersionStats{}}
	versions := map[[2]string]*VersionStats{}
	var order [][2]string
	checks := inWindow(records.Checks, since)
	identities := newModelIdentities(checks)
	for _, check := range checks {
		keys := identities.voterKeys(check)
		for _, outcome := range check.Questions {
			if outcome.Type != TypeNoul || outcome.Consensus == "" || (question != "" && outcome.Key != question) {
				continue
			}
			id := [2]string{outcome.Key, outcome.Version}
			entry, ok := versions[id]
			if !ok {
				entry = &VersionStats{Question: outcome.Key, Version: outcome.Version, ArbiterAgreement: map[string]Ratio{}}
				versions[id] = entry
				order = append(order, id)
			}
			if check.Status != StatusError && answering(outcome.Votes, keys) >= 2 {
				entry.Disputed.add(outcome.VoterConsensus == ConsensusDisputed)
			}
			for _, vote := range outcome.Votes {
				key, known := keys[vote.Profile]
				if outcome.ArbiterYes != nil && known {
					agreement := entry.ArbiterAgreement[key]
					agreement.add(vote.Yes() == *outcome.ArbiterYes)
					entry.ArbiterAgreement[key] = agreement
				}
			}
			if check.Arbiter == nil || !contains(check.Arbiter.Questions, outcome.Key) {
				continue
			}
			report.Cases = append(report.Cases, DisputeCase{
				CheckID: check.CheckID, Time: check.Time, BriefSHA256: check.Brief.SHA256,
				Question: outcome.Key, Version: outcome.Version, Votes: outcome.Votes,
				ArbiterModel: check.Arbiter.Model, ArbiterYes: outcome.ArbiterYes, ArbiterWhy: outcome.ArbiterWhy,
				ArbiterError: check.Arbiter.Error,
			})
		}
	}
	sort.SliceStable(report.Cases, func(i, j int) bool { return report.Cases[i].Time.After(report.Cases[j].Time) })
	for _, id := range order {
		report.Versions = append(report.Versions, *versions[id])
	}
	return report
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
