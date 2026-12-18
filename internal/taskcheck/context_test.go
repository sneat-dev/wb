package taskcheck

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/wbconfig"
)

func digestOf(text string) string { return sha256Hex(text) }

// sampleInputs are built afresh on every call, as two runs of the command
// build them.
func sampleInputs(t *testing.T, report string) Inputs {
	t.Helper()
	prompt := briefcheck.NewText("original-prompt", "please fix the login")
	inputs := Inputs{
		Task: "fix-login", Repository: "acme/app",
		Base: strings.Repeat("b", 40), Head: strings.Repeat("h", 40),
		Brief: briefcheck.NewText("worktree-brief", listBrief), OriginalPrompt: &prompt,
		Criteria: ParseBrief(listBrief).Criteria,
		Diff:     parsedDiff(t),
		Telemetry: []Run{
			{Command: "go test ./internal/login/", Kind: "go", ArgsSHA256: digestOf("test"), ExitCode: 0},
			{Kind: "gofmt", ArgsSHA256: digestOf("fmt"), Dir: ".", ExitCode: 1},
		},
	}
	if report != "" {
		text := briefcheck.NewText("report.md", report)
		inputs.Report = &text
	}
	return inputs
}

// samplePlan has a voter that takes the whole diff and one whose limit cuts
// it.
func samplePlan() briefcheck.Plan {
	return briefcheck.Plan{Voters: []briefcheck.Voter{
		{Name: "jev", Profile: wbconfig.DecisionProfile{Model: "jev-latest"}},
		{Name: "tiny", Profile: wbconfig.DecisionProfile{Model: "tiny", MaxInputBytes: 200}},
	}}
}

func TestRequestBodiesAreByteIdenticalAndAChangedReportChangesOnlyItsBody(t *testing.T) {
	t.Parallel()
	first, firstRequests := Plan(sampleInputs(t, "I fixed it."), samplePlan())
	second, secondRequests := Plan(sampleInputs(t, "I fixed it."), samplePlan())
	if !reflect.DeepEqual(first.Criteria.Voters, second.Criteria.Voters) || first.Criteria.Arbiter != second.Criteria.Arbiter ||
		!reflect.DeepEqual(first.Report.Voters, second.Report.Voters) || !reflect.DeepEqual(firstRequests, secondRequests) {
		t.Fatal("two builds over the same inputs differ")
	}
	for _, request := range firstRequests {
		body := first.Criteria.Voters[request.Profile]
		if request.Kind == briefcheck.RequestReport {
			body = first.Report.Voters[request.Profile]
		}
		if request.DocumentSHA256 != digestOf(body) {
			t.Fatalf("%s %s: recorded sha256 is not the body's", request.Kind, request.Profile)
		}
	}

	changed, changedRequests := Plan(sampleInputs(t, "I fixed it and added tests."), samplePlan())
	for index, request := range changedRequests {
		same := request.DocumentSHA256 == firstRequests[index].DocumentSHA256
		if same != (request.Kind == briefcheck.RequestCriteria) {
			t.Fatalf("%s %s: body unchanged = %t after only the report changed", request.Kind, request.Profile, same)
		}
	}
	if changed.Criteria.Arbiter != first.Criteria.Arbiter {
		t.Fatal("the criteria arbiter text changed with the report")
	}
	names := briefcheck.ChangedInputs(sampleInputs(t, "I fixed it.").Digests(), sampleInputs(t, "I fixed it and added tests.").Digests())
	if !reflect.DeepEqual(names, []string{"report"}) {
		t.Fatalf("changed inputs = %q", names)
	}
}

func TestEveryInputHasADigestAndAnAbsentOneIsEmpty(t *testing.T) {
	t.Parallel()
	inputs := sampleInputs(t, "")
	inputs.OriginalPrompt = nil
	digests := inputs.Digests()
	var names []string
	for _, digest := range digests {
		names = append(names, digest.Name)
		if (digest.SHA256 == "") != (digest.Name == "original_prompt" || digest.Name == "report") {
			t.Fatalf("%s: sha256 %q", digest.Name, digest.SHA256)
		}
	}
	if want := []string{"brief", "original_prompt", "base", "head", "diff", "telemetry", "report"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("names = %q", names)
	}
	for name, change := range map[string]func(*Inputs){
		"base":      func(in *Inputs) { in.Base = strings.Repeat("c", 40) },
		"head":      func(in *Inputs) { in.Head = strings.Repeat("d", 40) },
		"telemetry": func(in *Inputs) { in.Telemetry = nil },
		"diff":      func(in *Inputs) { in.Diff = Diff{} },
		"brief":     func(in *Inputs) { in.Brief = briefcheck.NewText("x", "other") },
	} {
		changed := sampleInputs(t, "")
		changed.OriginalPrompt = nil
		change(&changed)
		if got := briefcheck.ChangedInputs(digests, changed.Digests()); !reflect.DeepEqual(got, []string{name}) {
			t.Fatalf("changing %s names %q", name, got)
		}
	}
}

func TestTheReportIsAskedAboutOnlyInItsOwnRequest(t *testing.T) {
	t.Parallel()
	inputs := sampleInputs(t, "REPORT-TEXT says all is done")
	plan, requests := Plan(inputs, samplePlan())
	var keys []string
	for _, question := range plan.Criteria.Questions.List {
		keys = append(keys, question.Key)
	}
	if want := []string{"AC1", "AC2", QuestionTests}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("criteria questions = %q", keys)
	}
	// A changed but ineffective test never satisfies the tests question.
	if tests := plan.Criteria.Questions.List[2]; !strings.HasSuffix(tests.WhenTrue, "or the diff neither adds nor changes a test.") {
		t.Fatalf("tests question true = %q", tests.WhenTrue)
	}
	if !strings.Contains(plan.Criteria.Questions.List[0].Instructions, "The 403 is gone.") {
		t.Fatalf("AC1 instructions = %q", plan.Criteria.Questions.List[0].Instructions)
	}
	for _, body := range append(mapValues(plan.Criteria.Voters), plan.Criteria.Arbiter) {
		if strings.Contains(body, "REPORT-TEXT") || strings.Contains(body, "AGENT REPORT") {
			t.Fatalf("a criteria request carries the report:\n%s", body)
		}
	}
	if len(plan.Report.Questions.List) != 1 || plan.Report.Questions.List[0].Key != QuestionReport {
		t.Fatalf("report questions = %+v", plan.Report.Questions.List)
	}
	for _, body := range append(mapValues(plan.Report.Voters), plan.Report.Arbiter) {
		if !strings.Contains(body, "<<<AGENT REPORT\nREPORT-TEXT says all is done\nAGENT REPORT>>>") {
			t.Fatalf("the report request lacks the report:\n%s", body)
		}
	}
	if len(requests) != 4 {
		t.Fatalf("requests = %+v", requests)
	}
	withoutReport, onlyCriteria := Plan(sampleInputs(t, ""), samplePlan())
	if withoutReport.Report != nil || len(onlyCriteria) != 2 {
		t.Fatalf("a check without a report asked %d requests", len(onlyCriteria))
	}
}

func TestEachModelGetsTheDiffBoundedToItsLimitAndTheArbiterToTheLargest(t *testing.T) {
	t.Parallel()
	inputs := sampleInputs(t, "")
	plan, requests := Plan(inputs, samplePlan())
	truncated := map[string]bool{}
	for _, request := range requests {
		truncated[request.Profile] = request.Truncated
	}
	if !reflect.DeepEqual(truncated, map[string]bool{"jev": false, "tiny": true}) {
		t.Fatalf("truncated = %v", truncated)
	}
	whole := inputs.Diff.Text()
	if !strings.Contains(plan.Criteria.Voters["jev"], whole) || !strings.Contains(plan.Criteria.Arbiter, whole) {
		t.Fatal("the whole diff is missing for the voter that fits or for the arbiter")
	}
	if strings.Contains(plan.Criteria.Voters["tiny"], whole) || !strings.Contains(plan.Criteria.Voters["tiny"], "[diff over 200 bytes") {
		t.Fatalf("tiny voter body:\n%s", plan.Criteria.Voters["tiny"])
	}
	// With every voter tiny, the arbiter is bounded too: no prompt is unbounded.
	tiny := briefcheck.Plan{Voters: samplePlan().Voters[1:]}
	if bounded, _ := Plan(inputs, tiny); strings.Contains(bounded.Criteria.Arbiter, whole) || !strings.Contains(bounded.Criteria.Arbiter, "[diff over 200 bytes") || ArbiterLimit(tiny) != 200 {
		t.Fatalf("arbiter body:\n%s", bounded.Criteria.Arbiter)
	}
}

func TestTooLargeNamesAVoterThatWouldSeeLessThanHalfTheChangedLines(t *testing.T) {
	t.Parallel()
	diff := sampleInputs(t, "").Diff
	if findings := TooLarge(diff, samplePlan()); len(findings) != 1 || !strings.HasPrefix(findings[0], "diff-too-large: tiny would see 0 of 3 changed lines within its 200-byte limit") {
		t.Fatalf("findings = %q", findings)
	}
	half := briefcheck.Plan{Voters: []briefcheck.Voter{{Name: "half", Profile: wbconfig.DecisionProfile{MaxInputBytes: len(diff.Text()) - 1}}}}
	if bounded := diff.Render(len(diff.Text()) - 1); bounded.Shown*2 < bounded.Changed {
		t.Fatalf("fixture shows too little: %+v", bounded)
	}
	if findings := TooLarge(diff, half); findings != nil {
		t.Fatalf("a voter seeing half the lines: %q", findings)
	}
}

func TestDocumentNamesWhereTheRequesterWordsCameFrom(t *testing.T) {
	t.Parallel()
	inputs := sampleInputs(t, "")
	if body := inputs.Document("", false); !strings.Contains(body, "<<<REQUESTER\nplease fix the login\nREQUESTER>>>") ||
		!strings.Contains(body, "task: fix-login\nrepository: acme/app\n") {
		t.Fatalf("body:\n%s", body)
	}
	same := inputs.Brief
	inputs.OriginalPrompt = &same
	if body := inputs.Document("", false); !strings.Contains(body, "(the brief above is the requester's own words)") {
		t.Fatalf("body:\n%s", body)
	}
	inputs.OriginalPrompt = nil
	if body := inputs.Document("", true); !strings.Contains(body, "<<<REQUESTER\n(not recorded)\nREQUESTER>>>") || strings.Contains(body, "AGENT REPORT") {
		t.Fatalf("body:\n%s", body)
	}
}

func TestTelemetryTextListsEachCommandWithItsExit(t *testing.T) {
	t.Parallel()
	inputs := sampleInputs(t, "")
	want := "- `go test ./internal/login/` (argument sha256 " + digestOf("test")[:12] + "): exit 0\n" +
		"- `gofmt command` (argument sha256 " + digestOf("fmt")[:12] + "): exit 1\n"
	if got := inputs.TelemetryText(); got != want {
		t.Fatalf("telemetry =\n%s\nwant =\n%s", got, want)
	}
	if got := (Inputs{}).TelemetryText(); got != "(no wb run result recorded at the head)\n" {
		t.Fatalf("empty telemetry = %q", got)
	}
	inputs.SkippedTelemetry = 2
	if got := inputs.TelemetryText(); got != "(2 malformed telemetry line(s) skipped)\n"+want {
		t.Fatalf("telemetry with skipped lines =\n%s", got)
	}
}

func TestRequestDigestsCopyEachSentBodyDigest(t *testing.T) {
	t.Parallel()
	requests := []briefcheck.TaskRequest{
		{Profile: "jev", Kind: briefcheck.RequestCriteria},
		{Profile: "jev", Kind: briefcheck.RequestReport},
		{Profile: "d2", Kind: briefcheck.RequestCriteria},
	}
	outcome := briefcheck.TaskOutcome{
		Criteria: briefcheck.Outcome{Voters: []briefcheck.VoterResult{{Profile: "jev", RequestSHA256: "c-jev"}}},
		Report:   &briefcheck.Outcome{Voters: []briefcheck.VoterResult{{Profile: "jev", RequestSHA256: "r-jev"}}},
	}
	got := RequestDigests(requests, outcome)
	if got[0].RequestSHA256 != "c-jev" || got[1].RequestSHA256 != "r-jev" || got[2].RequestSHA256 != "" || requests[0].RequestSHA256 != "" {
		t.Fatalf("requests = %+v", got)
	}
	if got := RequestDigests(requests[:1], briefcheck.TaskOutcome{Criteria: outcome.Criteria}); got[0].RequestSHA256 != "c-jev" {
		t.Fatalf("without a report request: %+v", got)
	}
}

func mapValues(values map[string]string) []string {
	var list []string
	for _, value := range values {
		list = append(list, value)
	}
	return list
}

func TestSecretInputsNamesEachInputHoldingAKeyValue(t *testing.T) {
	t.Parallel()
	inputs := sampleInputs(t, "I fixed it with sk-live-123.")
	inputs.Brief = briefcheck.NewText("worktree-brief", listBrief+"\nkey: sk-live-123\n")
	if got := inputs.SecretInputs([]string{"", "  ", "sk-live-123\n"}); !reflect.DeepEqual(got, []string{"brief", "report"}) {
		t.Fatalf("leaked = %q", got)
	}
	inputs.Report, inputs.OriginalPrompt = nil, nil
	if got := sampleInputs(t, "").SecretInputs([]string{"absent-key"}); got != nil {
		t.Fatalf("leaked = %q", got)
	}
	if got := sampleInputs(t, "").SecretInputs([]string{"fix-login"}); !reflect.DeepEqual(got, []string{"task"}) {
		t.Fatalf("leaked = %q", got)
	}
	if got := inputs.SecretInputs([]string{"zz.bin"}); !reflect.DeepEqual(got, []string{"diff"}) {
		t.Fatalf("leaked = %q", got)
	}
}
