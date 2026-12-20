package worktrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/filewrite"
	"github.com/sneat-dev/wb/internal/githubobserver"
	"github.com/sneat-dev/wb/internal/wbhome"
	"github.com/sneat-dev/wb/internal/worktreeretire"
)

// Founder discard is the supported way to delete unmerged work the founder
// has decided to drop (`wb worktree retire <task> --discard`). It prints the
// evidence it widens past, then reuses the audited discarded-abort
// transaction: a sealed "discarded" Work Log, the durable cleanup backlog, an
// exact-lease remote delete and a forced checkout removal. Nothing is archived
// unless --keep-tag asks for a retired/* pin (founder, 2026-12-18).

// DiscardReason is recorded with every founder discard.
const DiscardReason = "discarded by founder decision"

// discardDirtyNameCap bounds the dirty file names one repository prints.
const discardDirtyNameCap = 20

// DiscardOptions selects one task to discard in every repository it holds.
type DiscardOptions struct {
	ProjectsRoot string
	Task         string
	Apply        bool
	// KeepTag pushes refs/tags/retired/<yyyymmdd>-<task>-<sha12> at each head
	// before anything is deleted.
	KeepTag bool
	Now     func() time.Time
	// afterWorktreeRemoval and beforeRemoteDelete are test-only interruption
	// and race seams passed through to the discarded transaction.
	afterWorktreeRemoval func(string) error
	beforeRemoteDelete   func(string)
}

// DiscardEvidence is what a discard widens past in one repository.
type DiscardEvidence struct {
	Repository string `json:"repository"`
	Canonical  string `json:"canonical"`
	Worktree   string `json:"worktree"`
	Branch     string `json:"branch,omitempty"`
	Base       string `json:"base"`
	HeadSHA    string `json:"head_sha"`
	// BaseSHA is the freshly fetched origin/<base>; empty when origin has no
	// such branch.
	BaseSHA string `json:"base_sha,omitempty"`
	// UnmergedCommits counts head commits not in origin/<base>.
	UnmergedCommits int `json:"unmerged_commits"`
	// Containment is "contained" when merging the head into origin/<base>
	// adds nothing (a squash that carried the work landed), "not contained"
	// otherwise, or "unknown: ..." when origin/<base> is missing.
	Containment string `json:"containment,omitempty"`
	DirtyCount  int    `json:"dirty_count"`
	// DirtyFiles names at most discardDirtyNameCap dirty tracked or
	// untracked paths.
	DirtyFiles       []string `json:"dirty_files,omitempty"`
	RemoteSHA        string   `json:"remote_sha,omitempty"`
	OpenPullRequests []int    `json:"open_pull_requests,omitempty"`
	TagRef           string   `json:"tag_ref,omitempty"`
	TagPushed        bool     `json:"tag_pushed,omitempty"`
	// Resuming marks a repository whose checkout an interrupted discard
	// already removed; only its durable cleanup backlog remains.
	Resuming      bool   `json:"resuming,omitempty"`
	Refusal       string `json:"refusal,omitempty"`
	AuditPath     string `json:"audit_path,omitempty"`
	Applied       bool   `json:"applied"`
	WorktreeGone  bool   `json:"worktree_gone"`
	BranchDeleted bool   `json:"branch_deleted"`
	RemoteDeleted bool   `json:"remote_deleted"`
}

// DiscardOutcome is the plan, or the result, of one founder discard.
type DiscardOutcome struct {
	Task    string `json:"task"`
	Reason  string `json:"reason"`
	Applied bool   `json:"applied"`
	// AlreadyDiscarded reports a task with nothing left to remove whose
	// founder-discard audit records exist: an earlier run finished it.
	AlreadyDiscarded bool              `json:"already_discarded,omitempty"`
	Repositories     []DiscardEvidence `json:"repositories"`
	ReportPath       string            `json:"report_path,omitempty"`
}

// DiscardRefusedError lists every repository refusal. Nothing was deleted.
type DiscardRefusedError struct {
	Task     string
	Refusals []string
}

func (e *DiscardRefusedError) Error() string {
	return fmt.Sprintf("task %s cannot be discarded, so nothing was deleted: %s", e.Task, strings.Join(e.Refusals, "; "))
}

// discardAudit is the durable founder-decision record written before the
// first deletion in one repository.
type discardAudit struct {
	Task       string          `json:"task"`
	Reason     string          `json:"reason"`
	Evidence   DiscardEvidence `json:"evidence"`
	RecordedAt time.Time       `json:"recorded_at"`
}

type discardPorts struct {
	home          func(string) (string, error)
	abort         func(context.Context, AbortOptions) ([]AbortResult, error)
	remoteHead    func(context.Context, string, string) (string, error)
	openPRs       func(context.Context, string, string, string) ([]int, error)
	fetchBase     func(context.Context, string, string) (string, error)
	git           func(context.Context, string, ...string) (string, error)
	gitRaw        func(context.Context, string, ...string) (string, error)
	pushTag       func(context.Context, string, string, string) error
	writeFile     func(string, string, []byte) error
	readDir       func(string) ([]os.DirEntry, error)
	missingTarget func(error) bool
}

func productionDiscardPorts() discardPorts {
	return discardPorts{
		home: wbhome.Root,
		abort: func(ctx context.Context, options AbortOptions) ([]AbortResult, error) {
			return abortWithPorts(ctx, options, productionAbortPorts())
		},
		remoteHead: remoteBranchHead, openPRs: discardOpenPullRequests, fetchBase: fetchRemoteTargetHead,
		git: git, gitRaw: retireGitRaw, pushTag: discardPushTag, writeFile: discardWriteFile,
		readDir: os.ReadDir, missingTarget: isMissingRemoteTargetError,
	}
}

// Discard plans, or with Apply performs, a founder discard of one task.
func Discard(ctx context.Context, options DiscardOptions) (DiscardOutcome, error) {
	return discardWithPorts(ctx, options, productionDiscardPorts())
}

func discardWithPorts(ctx context.Context, options DiscardOptions, ports discardPorts) (DiscardOutcome, error) {
	outcome := DiscardOutcome{Task: options.Task, Reason: DiscardReason, Repositories: []DiscardEvidence{}}
	if !validSafeSegment(options.Task) {
		return outcome, fmt.Errorf("invalid task %q", options.Task)
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	home, err := ports.home(options.ProjectsRoot)
	if err != nil {
		return outcome, err
	}
	founder := &founderDiscard{remoteHeads: map[string]string{}, beforeRemoteDelete: options.beforeRemoteDelete}
	abortOptions := AbortOptions{
		ProjectsRoot: options.ProjectsRoot, Task: options.Task, Base: "main",
		Disposition: AbortDiscarded, All: true, DeleteRemote: true,
		founder: founder, afterAbortWorktreeRemoval: options.afterWorktreeRemoval,
	}
	plan, err := ports.abort(ctx, abortOptions)
	var notFound *abortTaskNotFoundError
	if errors.As(err, &notFound) {
		// Nothing is left to remove. A founder-discard audit record proves an
		// earlier run finished the job; re-running is then a no-op success.
		if entries, readErr := ports.readDir(discardAuditDir(home, options.Task)); readErr == nil && len(entries) != 0 {
			outcome.AlreadyDiscarded = true
			return outcome, nil
		}
		return outcome, err
	}
	if err != nil {
		return outcome, err
	}
	var refusals []string
	for _, result := range plan {
		evidence, err := gatherDiscardEvidence(ctx, ports, options, result)
		if err != nil {
			return outcome, fmt.Errorf("gather discard evidence for %s: %w", result.Repository, err)
		}
		outcome.Repositories = append(outcome.Repositories, evidence)
		if evidence.Refusal != "" {
			refusals = append(refusals, evidence.Repository+": "+evidence.Refusal)
		}
		founder.remoteHeads[evidence.Repository] = evidence.RemoteSHA
	}
	if len(refusals) != 0 {
		return outcome, &DiscardRefusedError{Task: options.Task, Refusals: refusals}
	}
	if !options.Apply {
		return outcome, nil
	}
	now := options.Now().UTC()
	for index := range outcome.Repositories {
		evidence := &outcome.Repositories[index]
		if evidence.Resuming {
			continue
		}
		if err := writeDiscardAudit(ports, home, options.Task, evidence, now); err != nil {
			return outcome, err
		}
		if evidence.TagRef != "" && !evidence.TagPushed {
			if err := ports.pushTag(ctx, evidence.Canonical, evidence.TagRef, evidence.HeadSHA); err != nil {
				return outcome, fmt.Errorf("push %s for %s: %w", evidence.TagRef, evidence.Repository, err)
			}
			evidence.TagPushed = true
		}
	}
	abortOptions.Apply = true
	results, applyErr := ports.abort(ctx, abortOptions)
	mergeDiscardResults(&outcome, results)
	if applyErr != nil {
		return outcome, applyErr
	}
	outcome.Applied = true
	return outcome, writeDiscardReport(ports, home, &outcome, now)
}

// gatherDiscardEvidence reads, without mutating anything, what discarding
// one repository's checkout would delete.
func gatherDiscardEvidence(ctx context.Context, ports discardPorts, options DiscardOptions, result AbortResult) (DiscardEvidence, error) {
	evidence := DiscardEvidence{
		Repository: result.Repository, Canonical: result.CanonicalDir, Worktree: result.WorktreeDir,
		Branch: result.Branch, Base: result.Base, HeadSHA: result.HeadSHA,
	}
	if result.BacklogID != "" {
		evidence.Resuming, evidence.WorktreeGone = true, true
		return evidence, nil
	}
	if !result.Eligible {
		evidence.Refusal = result.Reason
		return evidence, nil
	}
	if result.Branch != "" {
		remote, err := ports.remoteHead(ctx, result.CanonicalDir, result.Branch)
		if err != nil {
			return evidence, fmt.Errorf("inspect origin/%s: %w", result.Branch, err)
		}
		evidence.RemoteSHA = remote
		pulls, err := ports.openPRs(ctx, result.WorktreeDir, result.Repository, result.Branch)
		if err != nil {
			return evidence, fmt.Errorf("inspect open pull requests: %w", err)
		}
		evidence.OpenPullRequests = pulls
		if len(pulls) != 0 {
			evidence.Refusal = fmt.Sprintf("branch %s has open pull request(s) %s; close them first, then rerun", result.Branch, formatPullRequestNumbers(pulls))
		}
	}
	base, err := ports.fetchBase(ctx, result.CanonicalDir, result.Base)
	switch {
	case err != nil && ports.missingTarget(err):
		evidence.Containment = "unknown: origin/" + result.Base + " does not exist"
	case err != nil:
		return evidence, fmt.Errorf("fetch origin/%s: %w", result.Base, err)
	default:
		evidence.BaseSHA = base
		count, err := ports.git(ctx, result.CanonicalDir, "rev-list", "--count", base+".."+result.HeadSHA)
		if err != nil {
			return evidence, fmt.Errorf("count commits not in origin/%s: %w", result.Base, err)
		}
		evidence.UnmergedCommits, _ = strconv.Atoi(count)
		evidence.Containment = discardContainment(ctx, ports, result.CanonicalDir, base, result.HeadSHA)
	}
	status, err := ports.gitRaw(ctx, result.WorktreeDir, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return evidence, fmt.Errorf("list dirty files: %w", err)
	}
	dirty := discardDirtyPaths(status)
	evidence.DirtyCount = len(dirty)
	evidence.DirtyFiles = dirty[:min(len(dirty), discardDirtyNameCap)]
	if options.KeepTag {
		if err := planDiscardTag(ctx, ports, options, &evidence); err != nil {
			return evidence, err
		}
	}
	return evidence, nil
}

// discardContainment proves squash containment by tree: merging the head
// into origin/<base> must produce origin/<base>'s own tree. A conflicted or
// failed merge proves nothing, so it reports "not contained".
func discardContainment(ctx context.Context, ports discardPorts, canonical, base, head string) string {
	merged, mergeErr := ports.git(ctx, canonical, "merge-tree", "--write-tree", "--no-messages", base, head)
	target, targetErr := ports.git(ctx, canonical, "rev-parse", base+"^{tree}")
	if mergeErr == nil && targetErr == nil && merged == target {
		return "contained"
	}
	return "not contained"
}

// discardDirtyPaths parses `git status --porcelain=v1 -z` and drops WB's own
// checkout metadata.
func discardDirtyPaths(status string) []string {
	var paths []string
	records := strings.Split(status, "\x00")
	for index := 0; index < len(records); index++ {
		record := records[index]
		if len(record) < 4 {
			continue
		}
		if record[0] == 'R' || record[0] == 'C' {
			index++ // the next record is the rename or copy source
		}
		if path := record[3:]; !retireSavedKnownLocalPath(path) {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths
}

var retiredTagDatePattern = regexp.MustCompile(`^[0-9]{8}$`)

// planDiscardTag names the retired/* pin. A pin an interrupted run already
// pushed for this exact head is reused, so a resume on a later day does not
// push a second one.
func planDiscardTag(ctx context.Context, ports discardPorts, options DiscardOptions, evidence *DiscardEvidence) error {
	listing, err := ports.git(ctx, evidence.Canonical, "ls-remote", "origin", "refs/tags/retired/*")
	if err != nil {
		return fmt.Errorf("list retired tags on origin: %w", err)
	}
	suffix := "-" + options.Task + "-" + shortSHA(evidence.HeadSHA)
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != evidence.HeadSHA {
			continue
		}
		stem := strings.TrimPrefix(fields[1], "refs/tags/retired/")
		if strings.HasSuffix(stem, suffix) && retiredTagDatePattern.MatchString(strings.TrimSuffix(stem, suffix)) {
			evidence.TagRef, evidence.TagPushed = fields[1], true
			return nil
		}
	}
	evidence.TagRef = "refs/tags/" + worktreeretire.SavedRetiredRef(options.Now(), options.Task, evidence.HeadSHA)
	return nil
}

func formatPullRequestNumbers(numbers []int) string {
	labels := make([]string, len(numbers))
	for index, number := range numbers {
		labels[index] = "#" + strconv.Itoa(number)
	}
	return strings.Join(labels, ", ")
}

func mergeDiscardResults(outcome *DiscardOutcome, results []AbortResult) {
	for _, result := range results {
		for index := range outcome.Repositories {
			evidence := &outcome.Repositories[index]
			if evidence.Repository != result.Repository || evidence.Worktree != result.WorktreeDir {
				continue
			}
			evidence.Applied = result.Applied
			evidence.WorktreeGone = evidence.WorktreeGone || result.WorktreeGone
			evidence.BranchDeleted = result.BranchDeleted
			evidence.RemoteDeleted = result.RemoteDeleted
		}
	}
}

func discardAuditDir(home, task string) string {
	return filepath.Join(home, "founder-discards", task)
}

func writeDiscardAudit(ports discardPorts, home, task string, evidence *DiscardEvidence, now time.Time) error {
	directory := discardAuditDir(home, task)
	name := strings.ReplaceAll(evidence.Repository, "/", "-") + "-" + evidence.HeadSHA + ".json"
	evidence.AuditPath = filepath.Join(directory, name)
	// The record holds only strings, integers, booleans and a timestamp:
	// encoding it cannot fail.
	content, _ := json.MarshalIndent(discardAudit{Task: task, Reason: DiscardReason, Evidence: *evidence, RecordedAt: now}, "", "  ")
	if err := ports.writeFile(directory, name, append(content, '\n')); err != nil {
		return fmt.Errorf("record founder discard for %s: %w", evidence.Repository, err)
	}
	return nil
}

func writeDiscardReport(ports discardPorts, home string, outcome *DiscardOutcome, now time.Time) error {
	directory := filepath.Join(home, "reports", "worktree-discard", outcome.Task)
	name := now.Format("20060102T150405.000000000Z") + ".json"
	outcome.ReportPath = filepath.Join(directory, name)
	content, _ := json.MarshalIndent(outcome, "", "  ")
	if err := ports.writeFile(directory, name, append(content, '\n')); err != nil {
		return fmt.Errorf("write discard report: %w", err)
	}
	return nil
}

func discardWriteFile(directory, name string, content []byte) error {
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	return filewrite.WriteBytesAtomic(directory, name, content, 0o600)
}

// discardPushTag pins the head under a tag that must not exist yet.
func discardPushTag(ctx context.Context, canonicalDir, ref, sha string) error {
	canonical, err := openCanonicalRepository(canonicalDir)
	if err != nil {
		return err
	}
	defer canonical.close()
	return runSecureCleanupGitHelper(ctx, canonical, nil, nil, "", "", "push", "--force-with-lease="+ref+":", "origin", sha+":"+ref)
}

// discardOpenPullRequests lists open pull requests with the branch as their
// head, then one with it as their base: either would be orphaned.
func discardOpenPullRequests(ctx context.Context, worktree, repository, branch string) ([]int, error) {
	owner, _, _ := strings.Cut(repository, "/")
	query := url.Values{"head": []string{owner + ":" + branch}, "state": []string{"open"}}.Encode()
	response := githubobserver.Execute(ctx, worktree, "api", "--paginate", "repos/"+repository+"/pulls?"+query)
	if response.Err != nil {
		return nil, fmt.Errorf("query open pull requests with head %s: %w", branch, response.Err)
	}
	var pulls []githubPullRequest
	if err := json.Unmarshal(response.Stdout, &pulls); err != nil {
		return nil, fmt.Errorf("decode open pull requests with head %s: %w", branch, err)
	}
	var numbers []int
	for _, pull := range pulls {
		if strings.EqualFold(pull.State, "open") {
			numbers = append(numbers, pull.Number)
		}
	}
	based, err := openPullRequestUsingBranchAsBase(ctx, worktree, repository, branch)
	if err != nil {
		return nil, err
	}
	if based != nil {
		numbers = append(numbers, based.Number)
	}
	return numbers, nil
}
