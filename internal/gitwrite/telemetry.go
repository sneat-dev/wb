package gitwrite

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/provenance"
	"github.com/sneat-dev/wb/internal/unixcompat"
	"github.com/sneat-dev/wb/internal/wbhome"
)

const (
	TelemetrySchemaVersion = 1

	EventTypeCommit = "commit"
	EventTypePush   = "push"
	EventTypeCI     = "ci"
	EventTypeLand   = "land"
)

// TelemetryEvent is one privacy-safe Git workflow event stored under
// <wb-home>/telemetry/git-events.jsonl. It links session -> effort/task ->
// commit SHA -> push -> CI -> PR -> merge without ever storing prompts,
// commit messages, diffs, or secrets.
type TelemetryEvent struct {
	SchemaVersion         int       `json:"schema_version"`
	Timestamp             time.Time `json:"timestamp"`
	OperationID           string    `json:"operation_id,omitempty"`
	EventType             string    `json:"event_type"`
	SessionID             string    `json:"session_id,omitempty"`
	HarnessSessionID      string    `json:"harness_session_id,omitempty"`
	Harness               string    `json:"harness,omitempty"`
	Model                 string    `json:"model,omitempty"`
	AgentID               string    `json:"agent_id,omitempty"`
	Repository            string    `json:"repository,omitempty"`
	EffortID              string    `json:"effort_id,omitempty"`
	Task                  string    `json:"task,omitempty"`
	RunID                 string    `json:"run_id,omitempty"`
	Branch                string    `json:"branch,omitempty"`
	CommitSHA             string    `json:"commit_sha,omitempty"`
	PreviousRemoteSHA     string    `json:"previous_remote_sha,omitempty"`
	PRNumber              int       `json:"pr_number,omitempty"`
	PRURL                 string    `json:"pr_url,omitempty"`
	MergeReceiptID        string    `json:"merge_receipt_id,omitempty"`
	Success               bool      `json:"success"`
	RefusalCode           string    `json:"refusal_code,omitempty"`
	AllowCanonical        bool      `json:"allow_canonical,omitempty"`
	HookBypassed          bool      `json:"hook_bypassed,omitempty"`
	HookRan               bool      `json:"hook_ran,omitempty"`
	HookPassed            bool      `json:"hook_passed,omitempty"`
	HookDurationMS        int64     `json:"hook_duration_ms,omitempty"`
	PreflightRan          bool      `json:"preflight_ran,omitempty"`
	PreflightSkipped      bool      `json:"preflight_skipped,omitempty"`
	PreflightPassed       bool      `json:"preflight_passed,omitempty"`
	PreflightDurationMS   int64     `json:"preflight_duration_ms,omitempty"`
	PreflightFailedChecks []string  `json:"preflight_failed_checks,omitempty"`
	QueueWaitMS           int64     `json:"queue_wait_ms,omitempty"`
	CPUUnits              int       `json:"cpu_units,omitempty"`
	ForceWithLease        bool      `json:"force_with_lease,omitempty"`
	CIOutcome             string    `json:"ci_outcome,omitempty"`
	CIDurationMS          int64     `json:"ci_duration_ms,omitempty"`
	DurationMS            int64     `json:"duration_ms,omitempty"`
	WBVersion             string    `json:"wb_version,omitempty"`
}

// PassRateBucket tracks observed vs passed first-push CI runs for one slice.
type PassRateBucket struct {
	Observed int     `json:"observed"`
	Passed   int     `json:"passed"`
	PassRate float64 `json:"pass_rate"`
}

// FirstPushCIMetrics reports first-push CI pass rate overall and broken down by
// repository, harness, and model.
type FirstPushCIMetrics struct {
	Observed  int                       `json:"observed"`
	Passed    int                       `json:"passed"`
	PassRate  float64                   `json:"pass_rate"`
	ByRepo    map[string]PassRateBucket `json:"by_repo,omitempty"`
	ByHarness map[string]PassRateBucket `json:"by_harness,omitempty"`
	ByModel   map[string]PassRateBucket `json:"by_model,omitempty"`
}

// DurationStats summarizes latency distributions in milliseconds.
type DurationStats struct {
	Count int   `json:"count"`
	P50MS int64 `json:"p50_ms"`
	P95MS int64 `json:"p95_ms"`
}

// LeadTimeMetrics tracks commit-to-push, push-to-green, and push-to-land lead times.
type LeadTimeMetrics struct {
	CommitToPush DurationStats `json:"commit_to_push"`
	PushToGreen  DurationStats `json:"push_to_green"`
	PushToLand   DurationStats `json:"push_to_land"`
}

// GateMetrics tracks local preflight or hook execution, catch rate, and latency.
type GateMetrics struct {
	Runs      int     `json:"runs"`
	Caught    int     `json:"caught"`
	Skipped   int     `json:"skipped,omitempty"`
	Bypassed  int     `json:"bypassed,omitempty"`
	CatchRate float64 `json:"catch_rate"`
	P50MS     int64   `json:"p50_ms"`
	P95MS     int64   `json:"p95_ms"`
}

// WorkflowMetrics aggregates Git write-boundary telemetry for Cockpit and agent
// workflow evaluation.
type WorkflowMetrics struct {
	SchemaVersion       int                `json:"schema_version"`
	Since               time.Time          `json:"since"`
	Commits             int                `json:"commits"`
	CommitsFailed       int                `json:"commits_failed"`
	Pushes              int                `json:"pushes"`
	PushesFailed        int                `json:"pushes_failed"`
	LandedPRs           int                `json:"landed_prs"`
	PushesForLandedPRs  int                `json:"pushes_for_landed_prs"`
	PushesPerLandedPR   float64            `json:"pushes_per_landed_pr"`
	FirstPushCI         FirstPushCIMetrics `json:"first_push_ci"`
	LeadTimes           LeadTimeMetrics    `json:"lead_times"`
	Preflight           GateMetrics        `json:"preflight"`
	Hooks               GateMetrics        `json:"hooks"`
	CIFailuresAfterPush int                `json:"ci_failures_after_push"`
	LocalCatchVsCIRatio float64            `json:"local_catch_vs_ci_ratio"`
}

// TelemetryPath returns the append-only Git workflow telemetry path under WB home.
func TelemetryPath(projectsRoot string) (string, error) {
	home, err := wbhome.Root(projectsRoot)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "telemetry", "git-events.jsonl"), nil
}

// AppendTelemetry appends one privacy-safe TelemetryEvent under an exclusive file lock.
func AppendTelemetry(path string, event TelemetryEvent) error {
	if event.SchemaVersion == 0 {
		event.SchemaVersion = TelemetrySchemaVersion
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now().UTC()
	} else {
		event.Timestamp = event.Timestamp.UTC()
	}
	envProv := provenance.FromEnv()
	if event.HarnessSessionID == "" {
		event.HarnessSessionID = envProv.HarnessSessionID
	}
	if event.Harness == "" {
		event.Harness = envProv.Harness
	}
	if event.AgentID == "" {
		event.AgentID = envProv.AgentID
	}
	if event.WBVersion == "" {
		event.WBVersion = envProv.WBVersion
	}
	line, _ := json.Marshal(event)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create git telemetry directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open git telemetry log: %w", err)
	}
	defer func() { _ = file.Close() }()
	_ = unix.Flock(int(file.Fd()), unix.LOCK_EX)
	defer func() { _ = unix.Flock(int(file.Fd()), unix.LOCK_UN) }()
	return filewrite.Write(file, append(line, '\n'), path, nil)
}

// ReadTelemetry parses the append-only Git workflow telemetry JSONL log.
// A missing file returns an empty slice and nil error.
func ReadTelemetry(path string) ([]TelemetryEvent, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var events []TelemetryEvent
	for idx, line := range strings.Split(string(contents), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event TelemetryEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return nil, fmt.Errorf("parse git telemetry line %d: %w", idx+1, err)
		}
		if event.SchemaVersion > TelemetrySchemaVersion {
			return nil, fmt.Errorf("git telemetry line %d uses schema version %d; this WB supports %d", idx+1, event.SchemaVersion, TelemetrySchemaVersion)
		}
		events = append(events, event)
	}
	return events, nil
}

// ReadTelemetryForProjectsRoot reads the machine-wide Git workflow telemetry log
// below projectsRoot's WB home.
func ReadTelemetryForProjectsRoot(projectsRoot string) ([]TelemetryEvent, error) {
	path, err := TelemetryPath(projectsRoot)
	if err != nil {
		return nil, err
	}
	return ReadTelemetry(path)
}

// RecordLandingTelemetry records a best-effort landing event linking a merged PR
// or branch back to its prior commits and pushes.
func RecordLandingTelemetry(projectsRoot, repository, branch, commitSHA, prURL string, prNumber int, mergeReceiptID string, now time.Time) error {
	path, err := TelemetryPath(projectsRoot)
	if err != nil {
		return err
	}
	return AppendTelemetry(path, TelemetryEvent{
		SchemaVersion:  TelemetrySchemaVersion,
		Timestamp:      now,
		EventType:      EventTypeLand,
		Repository:     strings.TrimSpace(repository),
		Branch:         strings.TrimSpace(branch),
		CommitSHA:      strings.TrimSpace(commitSHA),
		PRNumber:       prNumber,
		PRURL:          strings.TrimSpace(prURL),
		MergeReceiptID: strings.TrimSpace(mergeReceiptID),
		Success:        true,
	})
}

// SummarizeMetrics computes workflow metrics for events at or after since.
func SummarizeMetrics(events []TelemetryEvent, since time.Time) WorkflowMetrics {
	since = since.UTC()
	out := WorkflowMetrics{
		SchemaVersion: TelemetrySchemaVersion,
		Since:         since,
	}
	filtered := make([]TelemetryEvent, 0, len(events))
	for _, ev := range events {
		if !since.IsZero() && ev.Timestamp.Before(since) {
			continue
		}
		filtered = append(filtered, ev)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].Timestamp.Before(filtered[j].Timestamp)
	})

	commitTimes := make(map[string]time.Time)
	firstPushByCommit := make(map[string]TelemetryEvent)
	firstPushByBranch := make(map[string]TelemetryEvent)
	pushesByBranch := make(map[string]int)
	pushesByPR := make(map[string]int)
	firstPushByPR := make(map[string]TelemetryEvent)

	var preflightDurations []int64
	var hookDurations []int64
	var commitToPushMS []int64
	var pushToGreenMS []int64
	var pushToLandMS []int64

	type firstCIObs struct {
		repo    string
		harness string
		model   string
		passed  bool
	}
	firstCIRecorded := make(map[string]bool)
	var firstCIObservations []firstCIObs

	for _, ev := range filtered {
		if ev.PreflightSkipped {
			out.Preflight.Skipped++
		}
		if ev.PreflightRan {
			out.Preflight.Runs++
			preflightDurations = append(preflightDurations, ev.PreflightDurationMS)
			if !ev.PreflightPassed {
				out.Preflight.Caught++
			}
		}
		if ev.HookBypassed {
			out.Hooks.Bypassed++
		}
		if ev.HookRan {
			out.Hooks.Runs++
			hookDurations = append(hookDurations, ev.HookDurationMS)
			if !ev.HookPassed {
				out.Hooks.Caught++
			}
		}

		branchKey := workflowBranchKey(ev.Repository, ev.Branch)
		prKey := workflowPRKey(ev.Repository, ev.PRNumber, ev.PRURL)

		switch ev.EventType {
		case EventTypeCommit:
			out.Commits++
			if !ev.Success {
				out.CommitsFailed++
			} else if ev.CommitSHA != "" {
				if _, exists := commitTimes[ev.CommitSHA]; !exists {
					commitTimes[ev.CommitSHA] = ev.Timestamp
				}
			}

		case EventTypePush:
			out.Pushes++
			if !ev.Success {
				out.PushesFailed++
			}
			if ev.CommitSHA != "" && (ev.Success || ev.CIOutcome != "") {
				if _, seen := firstPushByCommit[ev.CommitSHA]; !seen {
					firstPushByCommit[ev.CommitSHA] = ev
					if ct, ok := commitTimes[ev.CommitSHA]; ok && !ev.Timestamp.Before(ct) {
						commitToPushMS = append(commitToPushMS, ev.Timestamp.Sub(ct).Milliseconds())
					}
				}
			}
			if branchKey != "" && (ev.Success || ev.CIOutcome != "") {
				pushesByBranch[branchKey]++
				if _, seen := firstPushByBranch[branchKey]; !seen {
					firstPushByBranch[branchKey] = ev
				}
			}
			if prKey != "" && (ev.Success || ev.CIOutcome != "") {
				pushesByPR[prKey]++
				if _, seen := firstPushByPR[prKey]; !seen {
					firstPushByPR[prKey] = ev
				}
			}
			if ev.CIOutcome == "failed" {
				out.CIFailuresAfterPush++
			}
			if ev.CIOutcome == "passed" || ev.CIOutcome == "failed" {
				if ev.CIOutcome == "passed" && ev.CIDurationMS > 0 {
					pushToGreenMS = append(pushToGreenMS, ev.CIDurationMS)
				}
				ciKey := prKey
				if ciKey == "" {
					ciKey = branchKey
				}
				if ciKey == "" {
					ciKey = ev.CommitSHA
				}
				if ciKey != "" && !firstCIRecorded[ciKey] {
					firstCIRecorded[ciKey] = true
					firstCIObservations = append(firstCIObservations, firstCIObs{
						repo:    ev.Repository,
						harness: ev.Harness,
						model:   ev.Model,
						passed:  ev.CIOutcome == "passed",
					})
				}
			}

		case EventTypeCI:
			if ev.CIOutcome == "failed" {
				out.CIFailuresAfterPush++
			}
			if ev.CIOutcome == "passed" {
				if ev.CIDurationMS > 0 {
					pushToGreenMS = append(pushToGreenMS, ev.CIDurationMS)
				} else if pushEv, ok := firstPushByCommit[ev.CommitSHA]; ok && !ev.Timestamp.Before(pushEv.Timestamp) {
					pushToGreenMS = append(pushToGreenMS, ev.Timestamp.Sub(pushEv.Timestamp).Milliseconds())
				}
			}
			if ev.CIOutcome == "passed" || ev.CIOutcome == "failed" {
				ciKey := prKey
				if ciKey == "" {
					ciKey = branchKey
				}
				if ciKey == "" {
					ciKey = ev.CommitSHA
				}
				if ciKey != "" && !firstCIRecorded[ciKey] {
					firstCIRecorded[ciKey] = true
					harness, model := ev.Harness, ev.Model
					if pushEv, ok := firstPushByCommit[ev.CommitSHA]; ok {
						if harness == "" {
							harness = pushEv.Harness
						}
						if model == "" {
							model = pushEv.Model
						}
					}
					firstCIObservations = append(firstCIObservations, firstCIObs{
						repo:    ev.Repository,
						harness: harness,
						model:   model,
						passed:  ev.CIOutcome == "passed",
					})
				}
			}

		case EventTypeLand:
			if !ev.Success {
				continue
			}
			out.LandedPRs++
			pushes := 0
			var firstPush TelemetryEvent
			hasFirstPush := false
			if prKey != "" && pushesByPR[prKey] > 0 {
				pushes = pushesByPR[prKey]
				firstPush, hasFirstPush = firstPushByPR[prKey]
			} else if branchKey != "" && pushesByBranch[branchKey] > 0 {
				pushes = pushesByBranch[branchKey]
				firstPush, hasFirstPush = firstPushByBranch[branchKey]
			}
			out.PushesForLandedPRs += pushes
			if hasFirstPush && !ev.Timestamp.Before(firstPush.Timestamp) {
				pushToLandMS = append(pushToLandMS, ev.Timestamp.Sub(firstPush.Timestamp).Milliseconds())
			}
		}
	}

	if out.LandedPRs > 0 {
		out.PushesPerLandedPR = roundRate(float64(out.PushesForLandedPRs) / float64(out.LandedPRs))
	}

	if len(firstCIObservations) > 0 {
		byRepo := make(map[string]PassRateBucket)
		byHarness := make(map[string]PassRateBucket)
		byModel := make(map[string]PassRateBucket)
		for _, obs := range firstCIObservations {
			out.FirstPushCI.Observed++
			if obs.passed {
				out.FirstPushCI.Passed++
			}
			if obs.repo != "" {
				b := byRepo[obs.repo]
				b.Observed++
				if obs.passed {
					b.Passed++
				}
				byRepo[obs.repo] = b
			}
			if obs.harness != "" {
				b := byHarness[obs.harness]
				b.Observed++
				if obs.passed {
					b.Passed++
				}
				byHarness[obs.harness] = b
			}
			if obs.model != "" {
				b := byModel[obs.model]
				b.Observed++
				if obs.passed {
					b.Passed++
				}
				byModel[obs.model] = b
			}
		}
		out.FirstPushCI.PassRate = roundRate(float64(out.FirstPushCI.Passed) / float64(out.FirstPushCI.Observed))
		out.FirstPushCI.ByRepo = finalizeBuckets(byRepo)
		out.FirstPushCI.ByHarness = finalizeBuckets(byHarness)
		out.FirstPushCI.ByModel = finalizeBuckets(byModel)
	}

	out.LeadTimes.CommitToPush = summarizeDurations(commitToPushMS)
	out.LeadTimes.PushToGreen = summarizeDurations(pushToGreenMS)
	out.LeadTimes.PushToLand = summarizeDurations(pushToLandMS)

	out.Preflight.P50MS, out.Preflight.P95MS = durationPercentiles(preflightDurations)
	if out.Preflight.Runs > 0 {
		out.Preflight.CatchRate = roundRate(float64(out.Preflight.Caught) / float64(out.Preflight.Runs))
	}
	out.Hooks.P50MS, out.Hooks.P95MS = durationPercentiles(hookDurations)
	if out.Hooks.Runs > 0 {
		out.Hooks.CatchRate = roundRate(float64(out.Hooks.Caught) / float64(out.Hooks.Runs))
	}
	localCatches := out.Preflight.Caught + out.Hooks.Caught
	if total := localCatches + out.CIFailuresAfterPush; total > 0 {
		out.LocalCatchVsCIRatio = roundRate(float64(localCatches) / float64(total))
	}
	return out
}

func workflowBranchKey(repo, branch string) string {
	repo = strings.TrimSpace(repo)
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return ""
	}
	return repo + ":" + branch
}

func workflowPRKey(repo string, prNumber int, prURL string) string {
	if prNumber > 0 {
		return fmt.Sprintf("%s#%d", strings.TrimSpace(repo), prNumber)
	}
	return strings.TrimSpace(prURL)
}

func finalizeBuckets(in map[string]PassRateBucket) map[string]PassRateBucket {
	if len(in) == 0 {
		return nil
	}
	for k, b := range in {
		b.PassRate = roundRate(float64(b.Passed) / float64(b.Observed))
		in[k] = b
	}
	return in
}

func summarizeDurations(values []int64) DurationStats {
	if len(values) == 0 {
		return DurationStats{}
	}
	p50, p95 := durationPercentiles(values)
	return DurationStats{Count: len(values), P50MS: p50, P95MS: p95}
}

func durationPercentiles(values []int64) (int64, int64) {
	if len(values) == 0 {
		return 0, 0
	}
	sorted := append([]int64(nil), values...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return nearestRank(sorted, 0.50), nearestRank(sorted, 0.95)
}

func nearestRank(sorted []int64, q float64) int64 {
	return sorted[max(0, int(math.Ceil(float64(len(sorted))*q))-1)]
}

func roundRate(v float64) float64 {
	return math.Round(v*10000) / 10000
}
