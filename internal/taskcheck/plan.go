package taskcheck

import (
	"github.com/sneat-dev/wb/internal/briefcheck"
)

// Plan turns the inputs into the requests of a task check on the voters,
// arbiter and thresholds of decisions: each voter is sent the context with
// the diff cut to its own byte limit, the arbiter the whole context. It
// returns, per voter and request, what the record keeps of it before the
// call; Record fills in the request digests after it.
func Plan(inputs Inputs, decisions briefcheck.Plan) (briefcheck.TaskPlan, []briefcheck.TaskRequest) {
	whole := inputs.Diff.Text()
	plan := briefcheck.TaskPlan{Plan: decisions}
	var requests []briefcheck.TaskRequest
	build := func(kind string, questions briefcheck.Questions, withReport bool) briefcheck.TaskDocument {
		document := briefcheck.TaskDocument{Questions: questions, Voters: map[string]string{}, Arbiter: inputs.Document(whole, withReport)}
		for _, voter := range decisions.Voters {
			diff, truncated := inputs.Diff.Render(voter.Profile.InputLimit())
			text := inputs.Document(diff, withReport)
			document.Voters[voter.Name] = text
			requests = append(requests, briefcheck.TaskRequest{Profile: voter.Name, Kind: kind, DocumentSHA256: sha256Hex(text), Truncated: truncated})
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
