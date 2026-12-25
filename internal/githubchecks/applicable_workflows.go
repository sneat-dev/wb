package githubchecks

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sneat-dev/wb/internal/githubobserver"
)

// workflowsPath is the only directory GitHub Actions reads workflows from.
const workflowsPath = ".github/workflows"

// errNotServedYet marks an answer about another commit than the candidate:
// GitHub has not caught up with the push, so the wait stays pending and asks
// again instead of deciding from the previous head.
var errNotServedYet = errors.New("GitHub does not serve the exact head yet")

// needsWorkflowEvidence reports whether the observed checks could be mistaken
// for finished CI although no GitHub Actions check exists for the candidate.
// It applies only where nothing else would notice: an unfiltered pull-request
// wait under --allow-unfenced on a target that names no required check. A
// third-party check does not count, because a dropped pull_request trigger
// leaves those in place.
func needsWorkflowEvidence(options PullRequestWaitOptions, checks []RemoteCheck, required []RequiredRemoteCheck) bool {
	if options.PullRequest == "" || !options.AllowUnfenced || filterActive(options) || len(required) > 0 {
		return false
	}
	for _, check := range checks {
		if check.WorkflowID != 0 {
			return false
		}
	}
	return true
}

// unregisteredWorkflowsReason explains why an absent check is not a pass, and
// how to get one: waiting alone never recovers a trigger GitHub dropped.
func unregisteredWorkflowsReason(options PullRequestWaitOptions, workflows []string) string {
	return "no GitHub Actions check has registered for the exact head, but these workflows apply to the pull request: " +
		strings.Join(workflows, ", ") +
		"; GitHub may have delayed or dropped the trigger, or the head commit may skip CI. List the runs with gh api 'repos/" +
		options.Repository + "/actions/runs?head_sha=" + options.Head +
		"', then start the missing workflow on the pull request branch or push a new commit"
}

// applicableWorkflows lists the workflows GitHub should have run for the exact
// pull request head, as "path (event)". It reads the workflow files GitHub
// itself evaluates: the head's for pull_request and push, the default branch's
// for pull_request_target. The reason is non-empty when that cannot be
// established; the caller must not read a failed lookup as "no workflows".
func applicableWorkflows(ctx context.Context, options PullRequestWaitOptions) ([]string, string) {
	view, err := ReadPullRequest(ctx, options.Repository, options.PullRequest)
	if err != nil {
		return nil, err.Error()
	}
	if view.Head.SHA != options.Head {
		return nil, fmt.Sprintf("%v: the pull request is at %s", errNotServedYet, view.Head.SHA)
	}
	disabled, err := disabledWorkflows(ctx, options.Repository)
	if err != nil {
		return nil, err.Error()
	}
	headFiles, err := workflowTriggers(ctx, options.Repository, options.Head, disabled)
	if err != nil {
		return nil, err.Error()
	}
	defaultFiles, err := workflowTriggers(ctx, options.Repository, "", disabled)
	if err != nil {
		return nil, err.Error()
	}
	candidate := workflowCandidate{base: options.Target}
	if view.Head.Repo != nil && strings.EqualFold(view.Head.Repo.FullName, options.Repository) {
		candidate.pushedBranch = view.Head.Ref
	}
	if anyPathFilter(headFiles) || anyPathFilter(defaultFiles) {
		candidate.files, err = changedFileNames(ctx, options.Repository, view)
		if err != nil {
			return nil, err.Error()
		}
	}
	applicable := make([]string, 0)
	for _, file := range headFiles {
		for _, event := range []string{"pull_request", "push"} {
			if candidate.triggers(file.events, event) {
				applicable = append(applicable, file.path+" ("+event+")")
				break
			}
		}
	}
	for _, file := range defaultFiles {
		if candidate.triggers(file.events, "pull_request_target") {
			applicable = append(applicable, file.path+" (pull_request_target)")
		}
	}
	return applicable, ""
}

type workflowFile struct {
	path   string
	events map[string]workflowEventFilter
}

// workflowEventFilter holds the `on.<event>` filters that decide whether the
// event starts the workflow. A nil list means the filter is absent.
type workflowEventFilter struct {
	Types          workflowStrings `yaml:"types"`
	Branches       workflowStrings `yaml:"branches"`
	BranchesIgnore workflowStrings `yaml:"branches-ignore"`
	Tags           workflowStrings `yaml:"tags"`
	TagsIgnore     workflowStrings `yaml:"tags-ignore"`
	Paths          workflowStrings `yaml:"paths"`
	PathsIgnore    workflowStrings `yaml:"paths-ignore"`
}

// workflowStrings accepts both spellings GitHub does: one string or a list.
type workflowStrings []string

func (values *workflowStrings) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*values = workflowStrings{node.Value}
		return nil
	}
	var list []string
	if err := node.Decode(&list); err != nil {
		return err
	}
	*values = list
	return nil
}

// workflowCandidate is what the filters are evaluated against.
type workflowCandidate struct {
	base string
	// pushedBranch is empty for a fork: its pushes run in the fork.
	pushedBranch string
	// files is nil when GitHub's listing does not cover the whole diff. A path
	// filter then counts as matched, as GitHub does for a diff it cannot read.
	files []string
}

func (candidate workflowCandidate) triggers(events map[string]workflowEventFilter, event string) bool {
	filter, declared := events[event]
	if !declared {
		return false
	}
	if event == "push" {
		// A tags-only push workflow never runs for a branch. A path-filtered one
		// compares the pushed commits, not the pull request diff, so WB cannot
		// say that it applies.
		tagsOnly := (filter.Tags != nil || filter.TagsIgnore != nil) && filter.Branches == nil && filter.BranchesIgnore == nil
		return candidate.pushedBranch != "" && !tagsOnly && filter.Paths == nil && filter.PathsIgnore == nil &&
			filter.allowsBranch(candidate.pushedBranch)
	}
	return filter.runsForEveryHead() && filter.allowsBranch(candidate.base) && filter.allowsFiles(candidate.files)
}

// runsForEveryHead reports whether a new head starts the workflow. Without
// `types` GitHub runs it on synchronize; a list that omits synchronize ran, at
// most, for an earlier head: WB cannot tell whether this is the first one.
func (filter workflowEventFilter) runsForEveryHead() bool {
	return filter.Types == nil || containsExact(filter.Types, "synchronize")
}

func (filter workflowEventFilter) allowsBranch(branch string) bool {
	if !translatable(filter.Branches, filter.BranchesIgnore) {
		return true
	}
	if filter.Branches != nil {
		return matchesWorkflowPatterns(filter.Branches, branch)
	}
	return !matchesWorkflowPatterns(filter.BranchesIgnore, branch)
}

func (filter workflowEventFilter) allowsFiles(files []string) bool {
	if files == nil || filter.Paths == nil && filter.PathsIgnore == nil || !translatable(filter.Paths, filter.PathsIgnore) {
		return true
	}
	for _, file := range files {
		if filter.Paths != nil && matchesWorkflowPatterns(filter.Paths, file) ||
			filter.Paths == nil && !matchesWorkflowPatterns(filter.PathsIgnore, file) {
			return true
		}
	}
	return false
}

// matchesWorkflowPatterns applies GitHub's filter order: the last pattern that
// matches decides, and a leading "!" excludes.
func matchesWorkflowPatterns(patterns []string, value string) bool {
	matched := false
	for _, pattern := range patterns {
		negated := strings.HasPrefix(pattern, "!")
		if expression, err := workflowPattern(pattern); err == nil && expression.MatchString(value) {
			matched = !negated
		}
	}
	return matched
}

// translatable reports whether every pattern can be evaluated. When one cannot,
// the whole filter counts as satisfied, so WB asks for a check rather than
// assuming that none is due: matching everything instead would say the opposite
// in an ignore list or after a "!".
func translatable(lists ...workflowStrings) bool {
	for _, list := range lists {
		for _, pattern := range list {
			if _, err := workflowPattern(pattern); err != nil {
				return false
			}
		}
	}
	return true
}

// workflowPattern translates GitHub's filter pattern syntax, without the
// leading "!": `*` stops at a slash, `**` does not, and `?`, `+` and `[...]`
// keep their regular-expression meaning.
func workflowPattern(pattern string) (*regexp.Regexp, error) {
	pattern = strings.TrimPrefix(pattern, "!")
	var expression strings.Builder
	expression.WriteString(`\A(?:`)
	for index := 0; index < len(pattern); index++ {
		switch rest := pattern[index:]; {
		case strings.HasPrefix(rest, "**/"):
			expression.WriteString(`(?:.*/)?`)
			index += 2
		case strings.HasPrefix(rest, "**"):
			expression.WriteString(`.*`)
			index++
		case rest[0] == '*':
			expression.WriteString(`[^/]*`)
		case strings.IndexByte(`?+[]-`, rest[0]) >= 0:
			expression.WriteByte(rest[0])
		case rest[0] == '\\' && len(rest) > 1:
			expression.WriteString(regexp.QuoteMeta(rest[1:2]))
			index++
		default:
			expression.WriteString(regexp.QuoteMeta(rest[:1]))
		}
	}
	expression.WriteString(`)\z`)
	return regexp.Compile(expression.String())
}

// anyPathFilter reports whether the changed files are needed. Path filters of
// other events never decide anything here.
func anyPathFilter(files []workflowFile) bool {
	for _, file := range files {
		for _, event := range []string{"pull_request", "pull_request_target"} {
			if filter := file.events[event]; filter.Paths != nil || filter.PathsIgnore != nil {
				return true
			}
		}
	}
	return false
}

// disabledWorkflows returns the paths GitHub will not run although the file
// exists.
func disabledWorkflows(ctx context.Context, repository string) (map[string]bool, error) {
	responses, err := githubobserver.GetPages(ctx, githubobserver.GetRequest{
		Repository: repository, Endpoint: "repos/" + repository + "/actions/workflows?per_page=100",
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("list workflows of %s: %w", repository, err)
	}
	disabled := map[string]bool{}
	for _, response := range responses {
		var page struct {
			Workflows []struct {
				Path  string `json:"path"`
				State string `json:"state"`
			} `json:"workflows"`
		}
		if err := json.Unmarshal(response.Body, &page); err != nil {
			return nil, fmt.Errorf("decode workflows of %s: %w", repository, err)
		}
		for _, workflow := range page.Workflows {
			if strings.HasPrefix(workflow.State, "disabled") {
				disabled[workflow.Path] = true
			}
		}
	}
	return disabled, nil
}

// workflowTriggers reads the triggers of every enabled workflow at ref, or on
// the default branch when ref is empty. A missing workflow directory is an
// answer (no workflows); any other failure is an error, including the 404 for a
// ref GitHub does not know.
func workflowTriggers(ctx context.Context, repository, ref string, disabled map[string]bool) ([]workflowFile, error) {
	query := ""
	if ref != "" {
		query = "?ref=" + url.QueryEscape(ref)
	}
	listing, err := githubobserver.Get(ctx, githubobserver.GetRequest{
		Repository: repository, Endpoint: "repos/" + repository + "/contents/" + workflowsPath + query,
	})
	if err != nil {
		switch message := strings.ToLower(err.Error()); {
		case strings.Contains(message, "not found (http 404)"):
			return nil, nil
		case strings.Contains(message, "no commit found for the ref"):
			err = fmt.Errorf("%w: %w", errNotServedYet, err)
		}
		return nil, fmt.Errorf("list workflow files of %s at %s: %w", repository, ref, err)
	}
	var entries []struct {
		Path string `json:"path"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(listing.Body, &entries); err != nil {
		return nil, fmt.Errorf("decode workflow files of %s at %s: %w", repository, ref, err)
	}
	files := make([]workflowFile, 0, len(entries))
	for _, entry := range entries {
		if extension := path.Ext(entry.Path); entry.Type != "file" || extension != ".yml" && extension != ".yaml" || disabled[entry.Path] {
			continue
		}
		response, err := githubobserver.Get(ctx, githubobserver.GetRequest{
			Repository: repository, Endpoint: "repos/" + repository + "/contents/" + workflowsPath + "/" + url.PathEscape(path.Base(entry.Path)) + query,
		})
		if err != nil {
			return nil, fmt.Errorf("read workflow %s of %s at %s: %w", entry.Path, repository, ref, err)
		}
		events, err := decodeWorkflowEvents(response.Body)
		if err != nil {
			return nil, fmt.Errorf("read triggers of workflow %s of %s at %s: %w", entry.Path, repository, ref, err)
		}
		files = append(files, workflowFile{path: entry.Path, events: events})
	}
	return files, nil
}

func decodeWorkflowEvents(body []byte) (map[string]workflowEventFilter, error) {
	var blob struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &blob); err != nil {
		return nil, err
	}
	if blob.Encoding != "base64" {
		return nil, fmt.Errorf("unexpected content encoding %q", blob.Encoding)
	}
	content, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(blob.Content, "\n", ""))
	if err != nil {
		return nil, err
	}
	return parseWorkflowEvents(content)
}

// parseWorkflowEvents reads `on` in its three forms: one event, a list of
// events, or a mapping from event to filters.
func parseWorkflowEvents(content []byte) (map[string]workflowEventFilter, error) {
	var document struct {
		On yaml.Node `yaml:"on"`
	}
	if err := yaml.Unmarshal(content, &document); err != nil {
		return nil, err
	}
	events := map[string]workflowEventFilter{}
	if document.On.Kind == yaml.MappingNode {
		// Only these events carry the filters read here; schedule, for example,
		// is a list.
		var filtered map[string]yaml.Node
		if err := document.On.Decode(&filtered); err != nil {
			return nil, err
		}
		for _, event := range []string{"pull_request", "pull_request_target", "push"} {
			node, declared := filtered[event]
			if !declared {
				continue
			}
			var filter workflowEventFilter
			if err := node.Decode(&filter); err != nil {
				return nil, fmt.Errorf("decode on.%s: %w", event, err)
			}
			events[event] = filter
		}
		return events, nil
	}
	var names workflowStrings
	if err := names.UnmarshalYAML(&document.On); err != nil {
		return nil, fmt.Errorf("decode on: %w", err)
	}
	for _, name := range names {
		events[name] = workflowEventFilter{}
	}
	return events, nil
}

// changedFileNames lists the pull request's files, or nil when GitHub returned
// fewer than it counts.
func changedFileNames(ctx context.Context, repository string, view PullRequestView) ([]string, error) {
	responses, err := githubobserver.GetPages(ctx, githubobserver.GetRequest{
		Repository: repository, Endpoint: fmt.Sprintf("repos/%s/pulls/%d/files?per_page=100", repository, view.Number),
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("read changed files of %s#%d: %w", repository, view.Number, err)
	}
	names := make([]string, 0)
	for _, response := range responses {
		var page []struct {
			Filename    string `json:"filename"`
			ContentsURL string `json:"contents_url"`
		}
		if err := json.Unmarshal(response.Body, &page); err != nil {
			return nil, fmt.Errorf("decode changed files of %s#%d: %w", repository, view.Number, err)
		}
		for _, file := range page {
			// The listing names the commit it was made for; after a push it can
			// still be the previous one.
			if served, err := url.Parse(file.ContentsURL); err != nil || served.Query().Get("ref") != view.Head.SHA {
				return nil, fmt.Errorf("%w: %s of %s#%d is listed for another commit", errNotServedYet, file.Filename, repository, view.Number)
			}
			names = append(names, file.Filename)
		}
	}
	if len(names) < view.ChangedFiles {
		return nil, nil
	}
	return names, nil
}
