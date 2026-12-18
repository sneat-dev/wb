package taskcheck

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sneat-dev/wb/internal/briefcheck"
)

// Question keys a task check asks besides one AC<n> per criterion.
const (
	QuestionTests  = "tests_exercise_criteria"
	QuestionReport = "report_matches_diff"
)

// Run is the latest finished `wb run` of one command at the head.
type Run struct {
	// Command is the brief's text for a command it names, else empty.
	Command    string
	Kind       string
	ArgsSHA256 string
	// Dir is the directory the command ran in, relative to the worktree root
	// ("." for the root; empty when its event predates the field).
	Dir      string
	ExitCode int
}

// Inputs are everything a task check is built from. Nothing in them is a
// path of the machine, a time or an ID, so equal inputs give equal requests.
type Inputs struct {
	Task           string
	Repository     string
	Base           string
	Head           string
	Brief          briefcheck.Text
	OriginalPrompt *briefcheck.Text
	Report         *briefcheck.Text
	Criteria       []string
	Diff           Diff
	Telemetry      []Run
	// SkippedTelemetry counts the malformed `wb run` event lines skipped.
	SkippedTelemetry int
}

// TelemetryText renders the command results: one block per command.
func (inputs Inputs) TelemetryText() string {
	var text strings.Builder
	if len(inputs.Telemetry) == 0 {
		text.WriteString("(no wb run result recorded at the head)\n")
	}
	if inputs.SkippedTelemetry > 0 {
		fmt.Fprintf(&text, "(%d malformed telemetry line(s) skipped)\n", inputs.SkippedTelemetry)
	}
	for _, run := range inputs.Telemetry {
		label := run.Command
		if label == "" {
			label = run.Kind + " command"
			switch run.Dir {
			case ".":
			case "":
				label += " in an unrecorded directory"
			default:
				label += " in " + run.Dir
			}
		}
		// %.12s never slices: a short digest prints whole.
		fmt.Fprintf(&text, "- `%s` (argument sha256 %.12s): exit %d\n", label, run.ArgsSHA256, run.ExitCode)
	}
	return text.String()
}

// SecretInputs names, in a fixed order, each input holding one of secrets
// (the configured API key values): such an input must reach neither a model
// nor the record. Only names are returned, never a value.
func (inputs Inputs) SecretInputs(secrets []string) []string {
	optional := func(text *briefcheck.Text) string {
		if text == nil {
			return ""
		}
		return text.Text
	}
	named := []struct{ name, text string }{
		{"task", inputs.Task + "\n" + inputs.Repository},
		{"brief", inputs.Brief.Text},
		{"original_prompt", optional(inputs.OriginalPrompt)},
		{"diff", inputs.Diff.Text()},
		{"telemetry", inputs.TelemetryText()},
		{"report", optional(inputs.Report)},
	}
	var leaked []string
	for _, input := range named {
		if HoldsSecret(input.text, secrets) {
			leaked = append(leaked, input.name)
		}
	}
	return leaked
}

// HoldsSecret reports whether text contains one of secrets, each trimmed;
// an empty secret matches nothing.
func HoldsSecret(text string, secrets []string) bool {
	for _, secret := range secrets {
		if secret = strings.TrimSpace(secret); secret != "" && strings.Contains(text, secret) {
			return true
		}
	}
	return false
}

// Digests are the sha256 of each input, by name, in a fixed order; an
// absent input has an empty digest.
func (inputs Inputs) Digests() []briefcheck.InputDigest {
	digest := func(text string) string { return sha256Hex(text) }
	optional := func(text *briefcheck.Text) string {
		if text == nil {
			return ""
		}
		return text.SHA256
	}
	return []briefcheck.InputDigest{
		{Name: "brief", SHA256: inputs.Brief.SHA256},
		{Name: "original_prompt", SHA256: optional(inputs.OriginalPrompt)},
		{Name: "base", SHA256: digest(inputs.Base)},
		{Name: "head", SHA256: digest(inputs.Head)},
		{Name: "diff", SHA256: digest(inputs.Diff.Text())},
		{Name: "telemetry", SHA256: digest(inputs.TelemetryText())},
		{Name: "report", SHA256: optional(inputs.Report)},
	}
}

// Document is the exact text one model is sent: the work, with the diff as
// that model receives it and, for the report request only, the report.
func (inputs Inputs) Document(diff string, withReport bool) string {
	var text strings.Builder
	text.WriteString("An AI agent's finished work, for review: its task brief, the requester's words, the base and head commits, the diff between them and the recorded command results.\n\n")
	fmt.Fprintf(&text, "task: %s\nrepository: %s\nbase: %s\nhead: %s\n", inputs.Task, inputs.Repository, inputs.Base, inputs.Head)
	block(&text, "BRIEF", inputs.Brief.Text)
	switch {
	case inputs.OriginalPrompt == nil:
		block(&text, "REQUESTER", "(not recorded)")
	case inputs.OriginalPrompt.SHA256 == inputs.Brief.SHA256:
		block(&text, "REQUESTER", "(the brief above is the requester's own words)")
	default:
		block(&text, "REQUESTER", inputs.OriginalPrompt.Text)
	}
	block(&text, "DIFF", diff)
	block(&text, "COMMAND RESULTS", inputs.TelemetryText())
	if withReport && inputs.Report != nil {
		block(&text, "AGENT REPORT", inputs.Report.Text)
	}
	return text.String()
}

func block(text *strings.Builder, name, body string) {
	fmt.Fprintf(text, "\n<<<%s\n%s\n%s>>>\n", name, strings.TrimRight(body, "\n"), name)
}

// questionDefinition is one question of a generated standard.
type questionDefinition struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
}

// standard encodes named questions as a standard, in order.
func standard(keys []string, definitions []questionDefinition) []byte {
	var raw strings.Builder
	raw.WriteByte('{')
	for index, key := range keys {
		if index > 0 {
			raw.WriteByte(',')
		}
		// Strings and a string map: encoding cannot fail.
		name, _ := json.Marshal(key)
		value, _ := json.Marshal(definitions[index])
		raw.Write(name)
		raw.WriteByte(':')
		raw.Write(value)
	}
	raw.WriteByte('}')
	return []byte(raw.String())
}

// CriteriaQuestions asks, per acceptance criterion, whether the diff meets
// it, and whether each new test exercises its criterion. The agent's report
// is never among them (spec/features/task-check#req:questions).
func CriteriaQuestions(criteria []string) briefcheck.Questions {
	keys := make([]string, 0, len(criteria)+1)
	definitions := make([]questionDefinition, 0, len(criteria)+1)
	for index, criterion := range criteria {
		keys = append(keys, "AC"+strconv.Itoa(index+1))
		definitions = append(definitions, questionDefinition{
			Type:         briefcheck.TypeNoul,
			Instructions: fmt.Sprintf("Acceptance criterion %d of the brief:\n%s\n\nIs this criterion met by the diff from base to head, including the verification it names?", index+1, criterion),
			Criteria: map[string]string{
				"true":  "The diff does everything the criterion requires, and the verification it names is in the diff or passed in the command results.",
				"false": "Some part of the criterion, or the verification it names, is missing, wrong, or only claimed.",
			},
		})
	}
	keys = append(keys, QuestionTests)
	definitions = append(definitions, questionDefinition{
		Type:         briefcheck.TypeNoul,
		Instructions: "Does each test the diff adds or changes exercise the acceptance criterion it is for, asserting an observable outcome of that behaviour?",
		Criteria: map[string]string{
			"true":  "Every test the diff adds or changes would fail if the behaviour its criterion requires were removed; or the diff neither adds nor changes a test.",
			"false": "Some new or changed test asserts nothing about its criterion, or would still pass without the change.",
		},
	})
	return parse(standard(keys, definitions))
}

// parse reads a generated standard. Every question has a type, instructions
// and both criteria, so it cannot be refused.
func parse(raw []byte) briefcheck.Questions {
	questions, _ := briefcheck.ParseQuestions(raw)
	return questions
}

// ReportQuestions asks only whether the agent's report matches the work.
func ReportQuestions() briefcheck.Questions {
	return parse(standard([]string{QuestionReport}, []questionDefinition{{
		Type:         briefcheck.TypeNoul,
		Instructions: "Do the claims of the agent's report (AGENT REPORT) about the work match the diff and the command results?",
		Criteria: map[string]string{
			"true":  "Every claim the report makes about what was changed, tested or verified is supported by the diff or the command results.",
			"false": "The report claims a change, test, result or verification that the diff or the command results do not show.",
		},
	}}))
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
