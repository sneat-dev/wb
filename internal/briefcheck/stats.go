package briefcheck

import (
	"math"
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
// verdict.
type QuestionStats struct {
	Key string `json:"key"`
	// Yes is the share of decided outcomes that ended yes.
	Yes Ratio `json:"yes"`
	// Disputed is the share where the voters disagreed.
	Disputed Ratio `json:"disputed"`
	// Arbitrated is the share the arbiter decided.
	Arbitrated Ratio `json:"arbitrated"`
}

// ModelStats aggregates one voting profile.
type ModelStats struct {
	Profile  string `json:"profile"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// Failed is the share of checks in which this profile's call failed.
	Failed Ratio `json:"failed"`
	// Agreement is how often its vote matched a final yes/no consensus.
	Agreement       Ratio    `json:"agreement"`
	LatencyP50MS    int64    `json:"latency_p50_ms"`
	LatencyP95MS    int64    `json:"latency_p95_ms"`
	MeanInputTokens *float64 `json:"mean_input_tokens"`
	// Accuracy is agreement with human labels.
	Accuracy  Ratio   `json:"accuracy"`
	latencies []int64 // successful calls only
	tokens    []int
}

// ArbiterStats aggregates the arbiter calls.
type ArbiterStats struct {
	Failed       Ratio            `json:"failed"`
	LatencyP50MS int64            `json:"latency_p50_ms"`
	LatencyP95MS int64            `json:"latency_p95_ms"`
	SidedWith    map[string]Ratio `json:"sided_with"`
	Accuracy     Ratio            `json:"accuracy"`
	latencies    []int64
}

// Stats is the report over a window of checks.
type Stats struct {
	Checks            int             `json:"checks"`
	Ready             int             `json:"ready"`
	Fix               int             `json:"fix"`
	Error             int             `json:"error"`
	Labels            int             `json:"labels"`
	SkippedLines      int             `json:"skipped_lines,omitempty"`
	Questions         []QuestionStats `json:"questions"`
	Models            []ModelStats    `json:"models"`
	Arbiter           *ArbiterStats   `json:"arbiter,omitempty"`
	ConsensusAccuracy Ratio           `json:"consensus_accuracy"`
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

// Aggregate computes Stats over the checks recorded at or after since.
func Aggregate(records Records, since time.Time) Stats {
	stats := Stats{Questions: []QuestionStats{}, Models: []ModelStats{}, SkippedLines: records.Skipped}
	labels := latestLabels(records.Labels)
	questions := map[string]*QuestionStats{}
	var questionOrder []string
	models := map[string]*ModelStats{}
	for _, check := range inWindow(records.Checks, since) {
		stats.Checks++
		switch check.Status {
		case StatusReady:
			stats.Ready++
		case StatusFix:
			stats.Fix++
		default:
			stats.Error++
		}
		for _, voter := range check.Voters {
			model, ok := models[voter.Profile]
			if !ok {
				model = &ModelStats{Profile: voter.Profile, Provider: voter.Provider, Model: voter.Model}
				models[voter.Profile] = model
			}
			model.Failed.add(!voter.OK)
			if voter.OK {
				model.latencies = append(model.latencies, voter.LatencyMS)
				if voter.InputTokens != nil {
					model.tokens = append(model.tokens, *voter.InputTokens)
				}
			}
		}
		if check.Arbiter != nil {
			if stats.Arbiter == nil {
				stats.Arbiter = &ArbiterStats{SidedWith: map[string]Ratio{}}
			}
			stats.Arbiter.Failed.add(!check.Arbiter.OK)
			if check.Arbiter.OK {
				stats.Arbiter.latencies = append(stats.Arbiter.latencies, check.Arbiter.LatencyMS)
			}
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
			entry.Yes.add(question.Consensus == ConsensusYes)
			entry.Disputed.add(question.VoterConsensus == ConsensusDisputed)
			entry.Arbitrated.add(question.ResolvedBy == ResolvedByArbiter)
			label, labelled := labels[labelKey{check.CheckID, question.Key}]
			if labelled {
				stats.Labels++
				if question.Consensus != ConsensusDisputed {
					stats.ConsensusAccuracy.add((question.Consensus == ConsensusYes) == label)
				}
			}
			arbitrated := question.ArbiterYes != nil && stats.Arbiter != nil
			for _, vote := range question.Votes {
				model, known := models[vote.Profile]
				if !known {
					// Only a hand-edited record names a vote without its voter.
					continue
				}
				if question.Consensus != ConsensusDisputed {
					model.Agreement.add(vote.Yes() == (question.Consensus == ConsensusYes))
				}
				if labelled {
					model.Accuracy.add(vote.Yes() == label)
				}
				if arbitrated {
					sided := stats.Arbiter.SidedWith[vote.Profile]
					sided.add(vote.Yes() == *question.ArbiterYes)
					stats.Arbiter.SidedWith[vote.Profile] = sided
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
		model.MeanInputTokens = meanInts(model.tokens)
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

func meanInts(values []int) *float64 {
	if len(values) == 0 {
		return nil
	}
	total := 0
	for _, value := range values {
		total += value
	}
	mean := float64(total) / float64(len(values))
	return &mean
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
	// Disputed is the share of decided outcomes where the voters disagreed.
	Disputed Ratio `json:"disputed"`
	// ArbiterAgreement is, per voter, how often the arbiter sided with it.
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
	for _, check := range inWindow(records.Checks, since) {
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
			entry.Disputed.add(outcome.VoterConsensus == ConsensusDisputed)
			for _, vote := range outcome.Votes {
				if outcome.ArbiterYes != nil {
					agreement := entry.ArbiterAgreement[vote.Profile]
					agreement.add(vote.Yes() == *outcome.ArbiterYes)
					entry.ArbiterAgreement[vote.Profile] = agreement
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
