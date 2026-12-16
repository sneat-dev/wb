package cmdbrief

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/sneat-dev/wb/internal/briefcheck"
)

// checkView is the JSON a check prints: the record without the brief and
// original prompt text, which stay in the private store.
type checkView struct {
	CheckID              string  `json:"check_id"`
	BriefSHA256          string  `json:"brief_sha256"`
	OriginalPromptSHA256 *string `json:"original_prompt_sha256"`
	StandardSHA256       string  `json:"standard_sha256"`
	briefcheck.Outcome
}

func writeCheck(out io.Writer, jsonOut bool, record briefcheck.CheckRecord) error {
	if jsonOut {
		view := checkView{CheckID: record.CheckID, BriefSHA256: record.Brief.SHA256, StandardSHA256: record.StandardSHA256, Outcome: record.Outcome}
		if record.OriginalPrompt != nil {
			view.OriginalPromptSHA256 = &record.OriginalPrompt.SHA256
		}
		return writeJSON(out, view)
	}
	_, err := io.WriteString(out, renderCheck(record))
	return err
}

// renderCheck is the text report: a table of questions by voters with the
// consensus column, then the verdict and what to fix.
func renderCheck(record briefcheck.CheckRecord) string {
	outcome := record.Outcome
	var text strings.Builder
	table := tabwriter.NewWriter(&text, 0, 0, 2, ' ', 0)
	header := []string{"QUESTION"}
	for _, voter := range outcome.Voters {
		header = append(header, voter.Profile)
	}
	fmt.Fprintln(table, strings.Join(append(header, "CONSENSUS"), "\t"))
	for _, question := range outcome.Questions {
		row := []string{question.Key}
		for _, voter := range outcome.Voters {
			row = append(row, cell(voter, question.Key))
		}
		fmt.Fprintln(table, strings.Join(append(row, consensusCell(question)), "\t"))
	}
	_ = table.Flush()
	verdict := strings.ToUpper(outcome.Status)
	if outcome.Verdict != "" {
		verdict = outcome.Verdict
	}
	fmt.Fprintf(&text, "\n%s  %d responses (minimum %d), %s, %.1fs\n", verdict, outcome.Responses, outcome.MinResponses, outcome.Rule, float64(outcome.WallTimeMS)/1000)
	for _, voter := range outcome.Voters {
		if !voter.OK {
			fmt.Fprintf(&text, "failed: %s (%s): %s\n", voter.Profile, voter.ErrorClass, voter.Error)
		}
	}
	if arbiter := outcome.Arbiter; arbiter != nil {
		if arbiter.OK {
			fmt.Fprintf(&text, "arbiter %s decided %s\n", arbiter.Profile, strings.Join(arbiter.Questions, ", "))
		} else {
			fmt.Fprintf(&text, "arbiter %s failed (%s): %s\n", arbiter.Profile, arbiter.ErrorClass, arbiter.Error)
		}
	}
	if outcome.Error != "" {
		fmt.Fprintf(&text, "error: %s\n", outcome.Error)
	}
	if len(outcome.AgreedNo) > 0 {
		fmt.Fprintf(&text, "Agreed no: %s\n", strings.Join(outcome.AgreedNo, ", "))
	}
	for _, question := range outcome.Questions {
		if question.Consensus == briefcheck.ConsensusDisputed {
			fmt.Fprintf(&text, "Disputed: %s (%s)\n", question.Key, votesText(question.Votes))
		}
	}
	for _, question := range outcome.Questions {
		if question.ArbiterYes != nil {
			fmt.Fprintf(&text, "Arbiter on %s: %s. %s\n", question.Key, yesNo(*question.ArbiterYes), question.ArbiterWhy)
		}
	}
	fmt.Fprintf(&text, "check: %s\n", record.CheckID)
	return text.String()
}

func cell(voter briefcheck.VoterResult, key string) string {
	answer, ok := voter.Answers[key]
	switch {
	case !voter.OK || !ok:
		return "-"
	case answer.Score != nil:
		return fmt.Sprintf("%.2f", *answer.Score)
	default:
		return fmt.Sprintf("%.2f", *answer.P)
	}
}

func consensusCell(question briefcheck.QuestionOutcome) string {
	if question.Type == briefcheck.TypeScore {
		if question.MeanScore == nil {
			return "-"
		}
		return fmt.Sprintf("mean %.2f", *question.MeanScore)
	}
	if question.Consensus == "" {
		return "-"
	}
	if question.ResolvedBy == briefcheck.ResolvedByArbiter {
		return question.Consensus + " (arbiter)"
	}
	return question.Consensus
}

func votesText(votes []briefcheck.QuestionVote) string {
	parts := make([]string, 0, len(votes))
	for _, vote := range votes {
		parts = append(parts, fmt.Sprintf("%s %.2f", vote.Profile, vote.P))
	}
	return strings.Join(parts, ", ")
}

func yesNo(yes bool) string {
	if yes {
		return "yes"
	}
	return "no"
}
