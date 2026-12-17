package orchestrate

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
)

// `wb history line` (spec/features/lane-cut, REQ history-line): blame one
// line on the target branch and name the lane, task and review that brought
// it in, read from the lane merge commit's Wb-Lane trailers.

// History line findings; both exit 1.
const (
	HistoryLineNoLane  = "history-line-no-lane"
	HistoryLineInvalid = "history-line-invalid"
)

// HistoryLineOptions configures `wb history line`.
type HistoryLineOptions struct {
	// Location is <path>:<line>, the path relative to the repository root.
	Location string
	// Ref is the target branch; "" means origin/HEAD's branch, else main.
	Ref string
	// Worktree is any checkout of the repository.
	Worktree string

	run runner.Runner
}

// HistoryLineResult is what `wb history line` prints.
type HistoryLineResult struct {
	SchemaVersion int         `json:"v"`
	Outcome       LandOutcome `json:"outcome"`
	Finding       string      `json:"finding,omitempty"`
	Reason        string      `json:"reason,omitempty"`
	Path          string      `json:"path"`
	Line          int         `json:"line"`
	Ref           string      `json:"ref"`
	Commit        string      `json:"commit,omitempty"`
	Lane          string      `json:"lane,omitempty"`
	Task          string      `json:"task,omitempty"`
	LaneSHA       string      `json:"lane_sha,omitempty"`
	Merge         string      `json:"merge,omitempty"`
	Review        string      `json:"review,omitempty"`
	Reviewer      string      `json:"reviewer,omitempty"`
}

// ExitCode is 0 when a lane was named and 1 for every finding.
func (result HistoryLineResult) ExitCode() int {
	if result.Outcome == LandSuccess {
		return 0
	}
	return 1
}

func (result HistoryLineResult) finding(code, reason string) HistoryLineResult {
	result.Outcome, result.Finding, result.Reason = LandFindings, code, reason
	return result
}

// MarshalHistoryLineResult renders the JSON object.
func MarshalHistoryLineResult(result HistoryLineResult) ([]byte, error) {
	return json.MarshalIndent(result, "", "  ")
}

// HistoryLineText renders the text form.
func HistoryLineText(result HistoryLineResult) string {
	if result.Outcome != LandSuccess {
		return fmt.Sprintf("%s: %s\nfinding: %s\n", result.Outcome, result.Reason, result.Finding)
	}
	return fmt.Sprintf("lane: %s\ntask: %s\nlane commit: %s\nmerge: %s\nreview: %s\nreviewer: %s\n",
		result.Lane, result.Task, result.LaneSHA, result.Merge, result.Review, result.Reviewer)
}

// HistoryLine is `wb history line`.
func HistoryLine(ctx context.Context, options HistoryLineOptions) (HistoryLineResult, error) {
	if options.run == nil {
		options.run = defaultRunner
	}
	git := batchGit{run: options.run, dir: options.Worktree}
	result := HistoryLineResult{SchemaVersion: 1, Ref: options.Ref}
	at := strings.LastIndex(options.Location, ":")
	line, err := strconv.Atoi(options.Location[at+1:])
	if at <= 0 || err != nil || line < 1 {
		return result.finding(HistoryLineInvalid, fmt.Sprintf("%q is not <path>:<line>", options.Location)), nil
	}
	result.Path, result.Line = options.Location[:at], line
	if result.Ref == "" {
		result.Ref = "main"
		if head, err := git.out(ctx, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil && strings.HasPrefix(head, "origin/") {
			result.Ref = strings.TrimPrefix(head, "origin/")
		}
	}
	if !validBranchName(result.Ref) {
		return result.finding(HistoryLineInvalid, fmt.Sprintf("--ref %q is not a branch name WB accepts", result.Ref)), nil
	}
	ref := "refs/remotes/origin/" + result.Ref
	if _, err := git.out(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+result.Ref+":"+ref); err != nil {
		return result, err
	}
	blame, err := git.exec(ctx, "blame", "--porcelain", "-l", "-L", fmt.Sprintf("%d,%d", line, line), ref, "--", result.Path)
	if err != nil {
		return result.finding(HistoryLineInvalid, fmt.Sprintf("%s has no line %d at origin/%s: %s", result.Path, line, result.Ref, strings.TrimSpace(blame.Stderr))), nil
	}
	result.Commit, _, _ = strings.Cut(blame.Stdout, " ")
	merge, record, err := laneMergeFor(ctx, git, result.Commit, ref)
	if err != nil {
		return result, err
	}
	if merge == "" {
		return result.finding(HistoryLineNoLane, fmt.Sprintf("no recorded lane merge on origin/%s brought in %s, which last changed %s:%d", result.Ref, shortMergeRevision(result.Commit), result.Path, line)), nil
	}
	result.Outcome, result.Merge, result.Lane, result.LaneSHA, result.Review, result.Reviewer = LandSuccess, merge, record.Branch, record.SHA, record.Review, record.Reviewer
	result.Task = record.Branch
	if parts := strings.Split(record.Branch, "/"); len(parts) == 3 && parts[0] == "lane" {
		result.Task = parts[1]
	}
	return result, nil
}

// laneMergeFor finds the lane merge commit on ref that brought commit in: the
// commit itself when it is a lane merge (a conflict resolution), else the
// merge descending from commit whose Wb-Lane trailer names its own second
// parent, a commit that contains commit while its first parent does not.
func laneMergeFor(ctx context.Context, git batchGit, commit, ref string) (string, laneRecord, error) {
	raw, err := git.out(ctx, "log", "-1", "--format=%H%x00%P%x00%B%x1e", commit)
	if err != nil {
		return "", laneRecord{}, err
	}
	if merge, record, ok := laneMergeEntry(raw); ok {
		return merge, record, nil
	}
	raw, err = git.out(ctx, "log", "--merges", "--ancestry-path", "--format=%H%x00%P%x00%B%x1e", commit+".."+ref)
	if err != nil {
		return "", laneRecord{}, err
	}
	for _, entry := range strings.Split(raw, "\x1e") {
		merge, record, ok := laneMergeEntry(entry)
		if !ok {
			continue
		}
		contains, err := git.test(ctx, "merge-base", "--is-ancestor", commit, record.SHA)
		if err != nil {
			return "", laneRecord{}, err
		}
		if !contains {
			continue
		}
		first, _, _ := strings.Cut(strings.SplitN(strings.TrimLeft(entry, "\n"), "\x00", 3)[1], " ")
		earlier, err := git.test(ctx, "merge-base", "--is-ancestor", commit, first)
		if err != nil {
			return "", laneRecord{}, err
		}
		if !earlier {
			return merge, record, nil
		}
	}
	return "", laneRecord{}, nil
}

// laneMergeEntry reads one "%H%x00%P%x00%B" log entry: ok when it is a merge
// whose Wb-Lane trailer names its own second parent.
func laneMergeEntry(entry string) (string, laneRecord, bool) {
	fields := strings.SplitN(strings.TrimLeft(entry, "\n"), "\x00", 3)
	if len(fields) != 3 {
		return "", laneRecord{}, false
	}
	parents := strings.Fields(fields[1])
	record, ok := parseLaneTrailers(fields[2])
	if !ok || len(parents) != 2 || parents[1] != record.SHA {
		return "", laneRecord{}, false
	}
	return fields[0], record, true
}
