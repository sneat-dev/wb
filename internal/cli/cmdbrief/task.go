package cmdbrief

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/cli/shared"
	"github.com/sneat-dev/wb/internal/taskcheck"
)

// TaskDependencies are the effects `wb task check` adds to a brief check's.
type TaskDependencies struct {
	Gather func(context.Context, taskcheck.Request) (taskcheck.Gathered, error)
	Getwd  func() (string, error)
	NewID  func() string
}

type taskOptions struct {
	checkOptions
	task   string
	head   string
	report string
}

// NewTaskCheck constructs `wb task check` (spec/features/task-check). deps
// are a brief check's dependencies, with an arbiter that judges work.
func NewTaskCheck(runtime shared.Runtime, deps Dependencies, task TaskDependencies) *cobra.Command {
	options := taskOptions{checkOptions: checkOptions{timeout: DefaultTimeout, consensus: briefcheck.RuleUnanimous}}
	command := &cobra.Command{
		Use:   "check",
		Short: "Check finished work against its brief's acceptance criteria with decision models: READY or FIX",
		Long: strings.TrimSpace(`
Validate an agent's finished work as the last step of the task. Run it in the
task's WB worktree, or name the task with --task and a commit with --head.

WB builds the context itself, deterministically: the brief archived for the
worktree, verified against its sha256 (a worktree without one is a finding);
the original prompt when it matches the claim's digest; the base and head
commits; the canonical diff from base to head (files sorted, 3 lines of
context, lockfiles by name only); and the exit code of
the latest wb run of each command at the head.

Mechanical checks run first: a configured API key in no input, a clean
tree, the head commit, every changed path inside the brief's Scope section,
and every command of its Checks section with a passing wb run at the head.
Any finding exits 1 and no model is asked.

Then the voters and arbiter of wb brief check are asked one question per
acceptance criterion of the brief, plus whether each new test exercises its
criterion. The agent's report never reaches those questions: --report adds
one separate request asking whether the report's claims match the diff. A
diff over a voter's decisions.profiles.<name>.max_input_bytes (default
32768) is sent to that voter as the diffstat, the hunks that fit and a note
per omitted hunk; one that would show under half the changed lines is a
finding (diff-too-large). The arbiter gets the diff bounded to the largest
voter limit.

Every check is recorded in the brief-check store as kind task, with the
sha256 of each input and request body and the inputs changed since the
previous check of the task; wb brief show <check> prints it.

Exit codes: 0 READY, 1 FIX, a mechanical finding, an error (too few voters),
a missing key or a store that cannot be opened, 2 usage.
`),
		Example: "  wb task check\n  wb task check --report report.md\n  wb task check --task fix-login --head 1a2b3c4 --format json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTaskCheck(cmd, runtime, deps, task, options)
		},
	}
	command.Flags().StringVar(&options.task, "task", "", "check the one active worktree of this WB task (default: the worktree containing the current directory)")
	command.Flags().StringVar(&options.head, "head", "", "commit to check (default: the worktree's HEAD)")
	command.Flags().StringVar(&options.report, "report", "", "file (or -) holding the agent's report, asked about in its own request")
	addDecisionFlags(command, &options.checkOptions)
	return command
}

func runTaskCheck(cmd *cobra.Command, runtime shared.Runtime, deps Dependencies, task TaskDependencies, options taskOptions) error {
	usage := func(format string, values ...any) error {
		return runtime.ExitError(shared.ExitUsage, fmt.Sprintf(format, values...))
	}
	// The configuration names the keys, so it loads first; its path is the
	// one argument read before the scan.
	state, err := openSession(runtime, deps, options.configPath)
	if err != nil {
		return err
	}
	request := taskcheck.Request{ProjectsRoot: runtime.Flags().ProjectsRoot, Task: options.task, Head: options.head}
	if request.Dir, err = task.Getwd(); err != nil {
		return runtime.ExitError(shared.ExitFindings, "read the current directory: "+err.Error())
	}
	var secrets []string
	for _, name := range voterKeyNames(state.decisions) {
		secrets = append(secrets, deps.Getenv(name))
	}
	// Before anything can echo an argument: a key in a flag value or a path
	// would reach a usage error, a finding or the record.
	if taskcheck.HoldsSecret(argumentText(cmd, request.Dir, request.ProjectsRoot), secrets) {
		return runtime.ExitError(shared.ExitFindings, "task check: a configured API key value appears in the arguments or the current directory; nothing was sent or kept")
	}
	if err := validateDecisionOptions(cmd, options.checkOptions); err != nil {
		return usage("%v", err)
	}
	plan, err := buildDecisions(cmd, deps, state, options.checkOptions)
	if err != nil {
		return usage("%v", err)
	}
	if options.report != "" {
		raw, err := readInput(cmd.InOrStdin(), deps.ReadFile, options.report, "report")
		if err != nil {
			return usage("%v", err)
		}
		report := briefcheck.NewText(options.report, string(raw))
		request.Report = &report
	}
	gathered, err := task.Gather(cmd.Context(), request)
	if taskcheck.IsUsage(err) {
		return usage("%v", err)
	}
	if err != nil {
		return runtime.ExitError(shared.ExitFindings, "task check: "+err.Error())
	}
	if skipped := gathered.Inputs.SkippedTelemetry; skipped > 0 {
		// A skipped line can be the run a check needs: say so beside any
		// check-missing finding.
		_ = shared.WriteLine(cmd.ErrOrStderr(), fmt.Sprintf("wb task check: warning: %d malformed line(s) in the wb run telemetry were skipped", skipped))
	}
	records, err := state.store.Read()
	if err != nil {
		return runtime.ExitError(shared.ExitFindings, err.Error()+"; no model was asked")
	}
	record := newTaskRecord(deps, task, gathered)
	if previous, ok := records.LatestTask(record.Task, record.Repository); ok {
		record.PreviousCheck, record.ChangedInputs = previous.CheckID, briefcheck.ChangedInputs(previous.Inputs, record.Inputs)
	}
	record.Findings = append(record.Findings, taskcheck.TooLarge(gathered.Inputs.Diff, plan)...)
	if leaked := gathered.Inputs.SecretInputs(secrets); len(leaked) > 0 {
		record = withoutTexts(record, leaked)
	}
	if len(record.Findings) > 0 {
		record.Status, record.Verdict = briefcheck.StatusFix, briefcheck.VerdictFix
		return finishTask(cmd, runtime, state, options.jsonOut, record, fmt.Sprintf("task check: %d mechanical finding(s); no model was asked", len(record.Findings)))
	}
	// Nothing is paid for until every voter has its key and the store can
	// take the record.
	if err := payable(runtime, deps, state, plan); err != nil {
		return err
	}
	questions := []int{len(gathered.Inputs.Criteria) + 1}
	if record.Report != nil {
		questions = append(questions, 1)
	}
	if err := state.store.FitsTask(record, plan, questions); err != nil {
		return runtime.ExitError(shared.ExitFindings, "task check: "+err.Error()+"; no model was asked")
	}
	taskPlan, requests := taskcheck.Plan(gathered.Inputs, plan)
	outcome := briefcheck.RunTask(cmd.Context(), taskPlan, deps.Now)
	record.Status, record.Verdict = outcome.Status, outcome.Verdict
	record.Criteria, record.ReportCheck = &outcome.Criteria, outcome.Report
	record.Requests = taskcheck.RequestDigests(requests, outcome)
	failure := ""
	switch outcome.Status {
	case briefcheck.StatusFix:
		failure = "task check: FIX; see the report above"
	case briefcheck.StatusError:
		failure = "task check failed: too few voters answered"
	}
	return finishTask(cmd, runtime, state, options.jsonOut, record, failure)
}

func newTaskRecord(deps Dependencies, task TaskDependencies, gathered taskcheck.Gathered) briefcheck.TaskRecord {
	inputs := gathered.Inputs
	record := briefcheck.TaskRecord{
		Kind: briefcheck.KindTask, CheckID: task.NewID(), Time: deps.Now().UTC(), WBVersion: deps.Version,
		Task: inputs.Task, Repository: inputs.Repository, Base: inputs.Base, Head: inputs.Head,
		Brief: inputs.Brief, OriginalPrompt: inputs.OriginalPrompt, Report: inputs.Report,
		Telemetry: inputs.TelemetryText(), Inputs: inputs.Digests(),
		ChangedInputs: []string{}, Findings: gathered.Findings, Requests: []briefcheck.TaskRequest{},
	}
	if record.Findings == nil {
		record.Findings = []string{}
	}
	return record
}

// argumentText is every flag value the command was given, the working
// directory and the projects root.
func argumentText(cmd *cobra.Command, dir, projectsRoot string) string {
	var text strings.Builder
	visit := func(flag *pflag.Flag) { text.WriteString(flag.Value.String() + "\n") }
	cmd.Flags().Visit(visit)
	cmd.InheritedFlags().Visit(visit)
	text.WriteString(dir + "\n" + projectsRoot)
	return text.String()
}

// withoutTexts is record with no input text, task name or finding kept: a
// configured key value appeared in each input leaked names, so only digests
// and the names are recorded and printed, never the value.
func withoutTexts(record briefcheck.TaskRecord, leaked []string) briefcheck.TaskRecord {
	record.Task, record.Repository, record.Telemetry = "", "", ""
	record.PreviousCheck, record.ChangedInputs = "", []string{}
	record.Brief.Text, record.OriginalPrompt, record.Report = "", nil, nil
	record.Findings = make([]string, len(leaked))
	for index, name := range leaked {
		record.Findings[index] = "secret-in-input: a configured API key value appears in the " + name + "; nothing was sent or kept"
	}
	return record
}

// finishTask records the check, prints it, and exits 1 with failure unless
// it is empty.
func finishTask(cmd *cobra.Command, runtime shared.Runtime, state session, jsonOut bool, record briefcheck.TaskRecord, failure string) error {
	if err := state.store.Append(record); err != nil {
		// The verdict stands; only its record for later analysis is lost.
		_ = shared.WriteLine(cmd.ErrOrStderr(), "wb task check: warning: "+err.Error())
	}
	if err := writeTask(cmd.OutOrStdout(), jsonOut, record); err != nil {
		return err
	}
	if failure != "" {
		return runtime.ExitError(shared.ExitFindings, failure)
	}
	return nil
}

// taskView is the JSON a task check prints: the record without the brief,
// prompt, report and telemetry texts and without the arbiter's reasoning.
type taskView struct {
	CheckID       string                   `json:"check_id"`
	Task          string                   `json:"task"`
	Repository    string                   `json:"repository"`
	Base          string                   `json:"base"`
	Head          string                   `json:"head"`
	Status        string                   `json:"status"`
	Verdict       string                   `json:"verdict,omitempty"`
	Findings      []string                 `json:"findings"`
	Inputs        []briefcheck.InputDigest `json:"inputs"`
	PreviousCheck string                   `json:"previous_check,omitempty"`
	ChangedInputs []string                 `json:"changed_inputs"`
	Requests      []briefcheck.TaskRequest `json:"requests"`
	Criteria      *briefcheck.Outcome      `json:"criteria,omitempty"`
	Report        *briefcheck.Outcome      `json:"report_check,omitempty"`
}

func writeTask(out io.Writer, jsonOut bool, record briefcheck.TaskRecord) error {
	if jsonOut {
		view := taskView{
			CheckID: record.CheckID, Task: record.Task, Repository: record.Repository, Base: record.Base, Head: record.Head,
			Status: record.Status, Verdict: record.Verdict, Findings: record.Findings, Inputs: record.Inputs,
			PreviousCheck: record.PreviousCheck, ChangedInputs: record.ChangedInputs, Requests: record.Requests,
		}
		for _, part := range []struct {
			from *briefcheck.Outcome
			to   **briefcheck.Outcome
		}{{record.Criteria, &view.Criteria}, {record.ReportCheck, &view.Report}} {
			if part.from != nil {
				stripped := withoutReasoning(*part.from)
				*part.to = &stripped
			}
		}
		return writeJSON(out, view)
	}
	_, err := io.WriteString(out, renderTask(record, false))
	return err
}

// renderTask is the text report of a task check: what was checked, what
// changed since the previous check, the findings or each request's table,
// the verdict and the check ID.
func renderTask(record briefcheck.TaskRecord, withReasoning bool) string {
	var text strings.Builder
	fmt.Fprintf(&text, "task %s in %s: %s..%s\n", record.Task, record.Repository, short(record.Base), short(record.Head))
	switch {
	case record.PreviousCheck == "":
	case len(record.ChangedInputs) == 0:
		fmt.Fprintf(&text, "inputs unchanged since %s\n", record.PreviousCheck)
	default:
		fmt.Fprintf(&text, "changed since %s: %s\n", record.PreviousCheck, strings.Join(record.ChangedInputs, ", "))
	}
	if len(record.Findings) > 0 {
		text.WriteString("\nMechanical findings (no model was asked):\n")
		for _, finding := range record.Findings {
			fmt.Fprintf(&text, "  %s\n", finding)
		}
	}
	for _, part := range []struct {
		title   string
		outcome *briefcheck.Outcome
	}{{"Acceptance criteria", record.Criteria}, {"Report", record.ReportCheck}} {
		if part.outcome != nil {
			fmt.Fprintf(&text, "\n## %s\n", part.title)
			text.WriteString(renderOutcomeBody(*part.outcome, record.CheckID, withReasoning))
		}
	}
	for _, request := range record.Requests {
		if request.Truncated {
			fmt.Fprintf(&text, "diff truncated for %s (%s request)\n", request.Profile, request.Kind)
		}
	}
	verdict := strings.ToUpper(record.Status)
	if record.Verdict != "" {
		verdict = record.Verdict
	}
	fmt.Fprintf(&text, "\n%s\ncheck: %s\n", verdict, record.CheckID)
	return text.String()
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	if sha == "" {
		return "?"
	}
	return sha
}

// renderTaskRecord is the text form of a stored task check for wb brief show.
func renderTaskRecord(record briefcheck.TaskRecord) string {
	var text strings.Builder
	fmt.Fprintf(&text, "check_id: %s\ntime: %s\nwb_version: %s\nbase: %s\nhead: %s\n", record.CheckID, record.Time.Format("2006-01-02T15:04:05Z07:00"), record.WBVersion, record.Base, record.Head)
	for _, input := range record.Inputs {
		fmt.Fprintf(&text, "input %s: sha256 %s\n", input.Name, input.SHA256)
	}
	for _, request := range record.Requests {
		fmt.Fprintf(&text, "request %s %s: sha256 %s truncated=%t\n", request.Kind, request.Profile, request.RequestSHA256, request.Truncated)
	}
	writeText(&text, "Brief", &record.Brief)
	writeText(&text, "Original prompt", record.OriginalPrompt)
	writeText(&text, "Report", record.Report)
	fmt.Fprintf(&text, "\n## Command results\n%s", record.Telemetry)
	text.WriteString("\n## Check\n")
	text.WriteString(renderTask(record, true))
	return text.String()
}
