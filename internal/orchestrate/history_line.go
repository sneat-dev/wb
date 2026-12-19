package orchestrate

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sneat-dev/wb/internal/runner"
	"github.com/sneat-dev/wb/internal/worktrees"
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
	// Ref is the target branch; "" means origin's default branch.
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
	// The path is relative to the repository root, wherever the checkout
	// was named from: git blame reads it from the directory it runs in. Only
	// git's own newline ends the root; a path may end in a space.
	top, err := git.exec(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return result, fmt.Errorf("git rev-parse --show-toplevel: %w: %s", err, strings.TrimSpace(top.Stderr))
	}
	git.dir = strings.TrimSuffix(top.Stdout, "\n")
	if result.Ref == "" {
		if result.Ref, err = originDefaultBranch(ctx, git); err != nil {
			return result, err
		}
		if result.Ref == "" {
			return result.finding(HistoryLineInvalid, "origin names no default branch; pass --ref"), nil
		}
	}
	if !validBranchName(result.Ref) {
		return result.finding(HistoryLineInvalid, fmt.Sprintf("--ref %q is not a branch name WB accepts", result.Ref)), nil
	}
	ref := "refs/remotes/origin/" + result.Ref
	if _, err := git.mutate(ctx, "fetch", "--quiet", "origin", "+refs/heads/"+result.Ref+":"+ref); err != nil {
		return result, err
	}
	blame, err := git.exec(ctx, "blame", "--porcelain", "-l", "-L", fmt.Sprintf("%d,%d", line, line), ref, "--", result.Path)
	if err != nil {
		// The location is invalid only once it is shown absent; a blame cut
		// short, never started, or failing for any other reason (a broken
		// blame.ignoreRevsFile) on a line that is there is an error.
		if absent, absentErr := locationAbsent(ctx, git, ref, result.Path, line); absentErr != nil {
			return result, absentErr
		} else if absent != "" {
			return result.finding(HistoryLineInvalid, fmt.Sprintf("%s at origin/%s", absent, result.Ref)), nil
		}
		return result, fmt.Errorf("git blame %s:%d: %w: %s", result.Path, line, err, strings.TrimSpace(blame.Stderr))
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
	if task, _, ok := worktrees.ParseLaneBranch(record.Branch); ok {
		result.Task = task
	}
	return result, nil
}

// locationAbsent says why path has no line number line at ref -- no file at
// that path, or a file with fewer lines -- or "" when the line is there.
func locationAbsent(ctx context.Context, git batchGit, ref, path string, line int) (string, error) {
	listed, err := git.exec(ctx, "ls-tree", "-z", "--full-tree", ref, "--", path)
	if err != nil {
		return "", fmt.Errorf("git ls-tree %s -- %s: %w: %s", ref, path, err, strings.TrimSpace(listed.Stderr))
	}
	entries := strings.Split(strings.TrimSuffix(listed.Stdout, "\x00"), "\x00")
	meta, _, _ := strings.Cut(entries[0], "\t")
	fields := strings.Fields(meta)
	if len(entries) != 1 || len(fields) != 3 || fields[1] != "blob" {
		return fmt.Sprintf("%s is no file", path), nil
	}
	blob, err := git.exec(ctx, "cat-file", "blob", fields[2])
	if err != nil {
		return "", fmt.Errorf("git cat-file blob %s: %w: %s", fields[2], err, strings.TrimSpace(blob.Stderr))
	}
	lines := strings.Count(blob.Stdout, "\n")
	if blob.Stdout != "" && !strings.HasSuffix(blob.Stdout, "\n") {
		lines++
	}
	if line > lines {
		return fmt.Sprintf("%s has %d lines, not %d,", path, lines, line), nil
	}
	return "", nil
}

// laneMergeFor finds the lane merge commit on ref that brought commit in: the
// commit itself when it is a lane merge (a conflict resolution), else the
// merge descending from commit whose Wb-Lane trailer names its own second
// parent, a commit that contains commit while its first parent does not.
func laneMergeFor(ctx context.Context, git batchGit, commit, ref string) (string, laneRecord, error) {
	self, err := commitLog(ctx, git, "-1", commit)
	if err != nil {
		return "", laneRecord{}, err
	}
	if len(self) == 1 {
		if record, ok := laneMergeOf(self[0]); ok {
			return self[0].sha, record, nil
		}
	}
	entries, err := commitLog(ctx, git, "--merges", "--ancestry-path", commit+".."+ref)
	if err != nil {
		return "", laneRecord{}, err
	}
	for _, entry := range entries {
		record, ok := laneMergeOf(entry)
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
		earlier, err := git.test(ctx, "merge-base", "--is-ancestor", commit, entry.parents[0])
		if err != nil {
			return "", laneRecord{}, err
		}
		if !earlier {
			return entry.sha, record, nil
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
	record, ok := laneMergeOf(logEntry{sha: fields[0], parents: parents, message: fields[2]})
	return fields[0], record, ok
}

// laneMergeOf reads entry's Wb-Lane trailers: ok when it is a merge whose
// trailer names its own second parent.
func laneMergeOf(entry logEntry) (laneRecord, bool) {
	record, ok := parseLaneTrailers(entry.message)
	if !ok || len(entry.parents) != 2 || entry.parents[1] != record.SHA {
		return laneRecord{}, false
	}
	return record, true
}
