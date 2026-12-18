package briefcheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"
)

// KindTask marks a task check record (spec/features/task-check): finished
// work checked against its brief. It shares the store with brief checks but
// is never read as one.
const KindTask = "task"

// taskIDPrefix tells a task check ID from a brief check ID at a glance.
const taskIDPrefix = "task-"

// Request kinds of a task check: the acceptance criteria, which never see
// the agent's report, and the report itself.
const (
	RequestCriteria = "criteria"
	RequestReport   = "report"
)

// NewTaskCheckID returns a fresh task check ID.
func NewTaskCheckID() string {
	var random [12]byte
	// crypto/rand.Read fills the buffer or terminates the process.
	_, _ = rand.Read(random[:])
	return taskIDPrefix + hex.EncodeToString(random[:])
}

// IsTaskCheckID reports whether id names a task check.
func IsTaskCheckID(id string) bool { return strings.HasPrefix(id, taskIDPrefix) }

// TaskDocument is one request of a task check: its questions, the text each
// voter is sent (by voter name; each may be cut to its own byte limit) and
// the whole text the arbiter is sent.
type TaskDocument struct {
	Questions Questions
	Voters    map[string]string
	Arbiter   string
}

// TaskPlan is one task check: the voters, arbiter and thresholds of a brief
// check (Plan's Brief, OriginalPrompt and Questions are not used), the
// criteria request and, when the agent reported, the report request.
type TaskPlan struct {
	Plan
	Criteria TaskDocument
	Report   *TaskDocument
}

// TaskOutcome is a task check's verdict over its requests.
type TaskOutcome struct {
	Status   string
	Verdict  string
	Criteria Outcome
	Report   *Outcome
}

// RunTask decides each request exactly as Run decides a brief and reduces
// them: READY only when every request is READY, an error when any request
// lacks its quorum, else FIX. The requests' voters are asked in parallel and
// only then is any arbiter asked: in decisive mode none is asked once
// another request has made READY impossible.
func RunTask(ctx context.Context, plan TaskPlan, now func() time.Time) TaskOutcome {
	started := now()
	parts := []TaskDocument{plan.Criteria}
	if plan.Report != nil {
		parts = append(parts, *plan.Report)
	}
	plans := make([]Plan, len(parts))
	outcomes := make([]Outcome, len(parts))
	var group sync.WaitGroup
	for index, document := range parts {
		plans[index] = documentPlan(plan.Plan, document)
		group.Add(1)
		go func() {
			defer group.Done()
			outcomes[index] = vote(ctx, plans[index], now)
		}()
	}
	group.Wait()
	// Decided from the votes alone, before any arbiter changes an outcome.
	readyLost := make([]bool, len(outcomes))
	for index := range outcomes {
		for other, outcome := range outcomes {
			if other != index && (outcome.Responses < outcome.MinResponses || !decisive(outcome.Questions)) {
				readyLost[index] = true
			}
		}
	}
	for index := range outcomes {
		group.Add(1)
		go func() {
			defer group.Done()
			settle(ctx, plans[index], &outcomes[index], readyLost[index], now)
			outcomes[index].WallTimeMS = now().Sub(started).Milliseconds()
		}()
	}
	group.Wait()
	outcome := TaskOutcome{Status: StatusReady, Verdict: VerdictReady, Criteria: outcomes[0]}
	if len(outcomes) > 1 {
		outcome.Report = &outcomes[1]
	}
	for _, part := range outcomes {
		switch part.Status {
		case StatusError:
			outcome.Status, outcome.Verdict = StatusError, ""
			return outcome
		case StatusFix:
			outcome.Status, outcome.Verdict = StatusFix, VerdictFix
		}
	}
	return outcome
}

// documentPlan is the brief-check plan of one request: its questions, each
// voter asked about its own text, and the arbiter about the whole text.
func documentPlan(base Plan, document TaskDocument) Plan {
	plan := base
	plan.Brief, plan.OriginalPrompt, plan.Questions = document.Arbiter, nil, document.Questions
	plan.Voters = make([]Voter, len(base.Voters))
	for index, voter := range base.Voters {
		voter.Provider = documentProvider{inner: voter.Provider, document: document.Voters[voter.Name]}
		plan.Voters[index] = voter
	}
	return plan
}

// documentProvider sends its own document in place of the plan's.
type documentProvider struct {
	inner    Provider
	document string
}

func (provider documentProvider) Ask(ctx context.Context, _ string, questions Questions) (Response, error) {
	return provider.inner.Ask(ctx, provider.document, questions)
}

// InputDigest is one input of a task check and its sha256; comparing two
// records' inputs names what changed between them.
type InputDigest struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// TaskRequest is one voter request of a task check.
type TaskRequest struct {
	Profile        string `json:"profile"`
	Kind           string `json:"kind"`
	DocumentSHA256 string `json:"document_sha256"`
	RequestSHA256  string `json:"request_sha256,omitempty"`
	// Truncated is true when the diff was cut to the voter's byte limit.
	Truncated bool `json:"truncated"`
}

// TaskRecord is one task check as the store keeps it.
type TaskRecord struct {
	Kind           string        `json:"kind"`
	CheckID        string        `json:"check_id"`
	Time           time.Time     `json:"time"`
	WBVersion      string        `json:"wb_version"`
	Task           string        `json:"task"`
	Repository     string        `json:"repository"`
	Base           string        `json:"base"`
	Head           string        `json:"head"`
	Brief          Text          `json:"brief"`
	OriginalPrompt *Text         `json:"original_prompt"`
	Report         *Text         `json:"report"`
	Telemetry      string        `json:"telemetry"`
	Inputs         []InputDigest `json:"inputs"`
	// PreviousCheck is the latest earlier task check of the same task and
	// repository; ChangedInputs names the inputs whose digest differs from
	// it.
	PreviousCheck string        `json:"previous_check,omitempty"`
	ChangedInputs []string      `json:"changed_inputs"`
	Findings      []string      `json:"findings"`
	Requests      []TaskRequest `json:"requests"`
	Status        string        `json:"status"`
	Verdict       string        `json:"verdict,omitempty"`
	Criteria      *Outcome      `json:"criteria,omitempty"`
	ReportCheck   *Outcome      `json:"report_check,omitempty"`
}

// ChangedInputs names, in order, the inputs of current whose digest is not
// the one previous recorded under the same name.
func ChangedInputs(previous, current []InputDigest) []string {
	before := map[string]string{}
	for _, input := range previous {
		before[input.Name] = input.SHA256
	}
	changed := []string{}
	for _, input := range current {
		if digest, ok := before[input.Name]; !ok || digest != input.SHA256 {
			changed = append(changed, input.Name)
		}
	}
	return changed
}

// LatestTask returns the newest recorded task check of task in repository;
// of two recorded at the same time, the later appended.
func (records Records) LatestTask(task, repository string) (TaskRecord, bool) {
	var latest TaskRecord
	found := false
	for _, record := range records.Tasks {
		if record.Task == task && record.Repository == repository && (!found || !record.Time.Before(latest.Time)) {
			latest, found = record, true
		}
	}
	return latest, found
}

// FindTask returns the recorded task check with this ID.
func (store Store) FindTask(checkID string) (TaskRecord, error) {
	records, err := store.Read()
	if err != nil {
		return TaskRecord{}, err
	}
	for _, record := range records.Tasks {
		if record.CheckID == checkID {
			return record, nil
		}
	}
	return TaskRecord{}, fmt.Errorf("%w %s", ErrCheckNotFound, checkID)
}

// asCheck folds a task check into the shape the statistics read: its two
// requests' voters, questions and arbiter calls as one check.
func (record TaskRecord) asCheck() CheckRecord {
	check := CheckRecord{Kind: KindTask, CheckID: record.CheckID, Time: record.Time, Brief: record.Brief}
	check.Status, check.Verdict = record.Status, record.Verdict
	for _, part := range []*Outcome{record.Criteria, record.ReportCheck} {
		if part == nil {
			continue
		}
		check.Voters = append(check.Voters, part.Voters...)
		check.Questions = append(check.Questions, part.Questions...)
		if check.ArbiterSkipped == "" {
			check.ArbiterSkipped = part.ArbiterSkipped
		}
		check.Arbiter = mergeArbiter(check.Arbiter, part.Arbiter)
	}
	return check
}

// mergeArbiter combines the arbiter calls of two requests: both must succeed
// for the merged call to count as a success.
func mergeArbiter(first, second *ArbiterResult) *ArbiterResult {
	if first == nil {
		return second
	}
	if second == nil {
		return first
	}
	merged := *first
	merged.OK = first.OK && second.OK
	merged.LatencyMS += second.LatencyMS
	merged.Retries += second.Retries
	merged.Attempts = append(append([]Attempt{}, first.Attempts...), second.Attempts...)
	merged.Questions = append(append([]string{}, first.Questions...), second.Questions...)
	if merged.Error == "" {
		merged.Error = second.Error
	}
	return &merged
}
