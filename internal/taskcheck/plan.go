package taskcheck

import (
	"fmt"

	"github.com/sneat-dev/wb/internal/briefcheck"
)

// Plan turns the inputs into the requests of a task check on the voters,
// arbiter and thresholds of decisions: each voter is sent the context with
// the diff bounded to its own byte limit, the arbiter the diff bounded to the
// largest voter limit (ArbiterLimit). It returns, per voter and request, what
// the record keeps of it before the call; RequestDigests fills in the request
// digests after it.
func Plan(inputs Inputs, decisions briefcheck.Plan) (briefcheck.TaskPlan, []briefcheck.TaskRequest) {
	arbiterDiff := inputs.Diff.Render(ArbiterLimit(decisions)).Text
	plan := briefcheck.TaskPlan{Plan: decisions}
	var requests []briefcheck.TaskRequest
	build := func(kind string, questions briefcheck.Questions, withReport bool) briefcheck.TaskDocument {
		document := briefcheck.TaskDocument{Questions: questions, Voters: map[string]string{}, Arbiter: inputs.Document(arbiterDiff, withReport)}
		for _, voter := range decisions.Voters {
			bounded := inputs.Diff.Render(voter.Profile.InputLimit())
			text := inputs.Document(bounded.Text, withReport)
			document.Voters[voter.Name] = text
			requests = append(requests, briefcheck.TaskRequest{Profile: voter.Name, Kind: kind, DocumentSHA256: sha256Hex(text), Truncated: bounded.Truncated})
		}
		return document
	}
	plan.Criteria = build(briefcheck.RequestCriteria, CriteriaQuestions(inputs.Criteria), false)
	if inputs.Report != nil {
		report := build(briefcheck.RequestReport, ReportQuestions(), true)
		plan.Report = &report
	}
	return plan, requests
}

// ArbiterLimit is the byte limit of the arbiter's diff: the largest voter
// limit, so the arbiter sees at least what any voter saw.
func ArbiterLimit(decisions briefcheck.Plan) int {
	limit := 0
	for _, voter := range decisions.Voters {
		limit = max(limit, voter.Profile.InputLimit())
	}
	return limit
}

// TooLarge names each voter whose bounded diff would show less than half of
// the changed lines: a finding, so no model judges work it cannot see.
func TooLarge(diff Diff, decisions briefcheck.Plan) []string {
	var findings []string
	for _, voter := range decisions.Voters {
		limit := voter.Profile.InputLimit()
		if bounded := diff.Render(limit); bounded.Shown*2 < bounded.Changed {
			findings = append(findings, fmt.Sprintf("diff-too-large: %s would see %d of %d changed lines within its %d-byte limit (the diff is %d bytes); split the work or raise max_input_bytes", voter.Name, bounded.Shown, bounded.Changed, limit, len(diff.Text())))
		}
	}
	return findings
}

// RequestDigests copies, into each request, the sha256 of the body its voter
// sent, as the outcome of its request recorded it.
func RequestDigests(requests []briefcheck.TaskRequest, outcome briefcheck.TaskOutcome) []briefcheck.TaskRequest {
	sent := map[[2]string]string{}
	for kind, part := range map[string]*briefcheck.Outcome{briefcheck.RequestCriteria: &outcome.Criteria, briefcheck.RequestReport: outcome.Report} {
		if part == nil {
			continue
		}
		for _, voter := range part.Voters {
			sent[[2]string{kind, voter.Profile}] = voter.RequestSHA256
		}
	}
	filled := make([]briefcheck.TaskRequest, len(requests))
	for index, request := range requests {
		request.RequestSHA256 = sent[[2]string{request.Kind, request.Profile}]
		filled[index] = request
	}
	return filled
}
