package githubchecks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/sneat-dev/wb/internal/cockpitapproval"
	"github.com/sneat-dev/wb/internal/githubobserver"
)

// This file holds the GitHub reads the land and merge verbs used to make
// through `gh`'s own convenience commands, re-expressed as REST calls.
//
// The reason is measured rather than stylistic. The `gh` installed on this
// fleet is 2.45, which has neither `gh api --slurp` nor `gh pr checks --json`.
// Both were on the merge verb's critical path, so its checks stage failed on
// every run, operators fell back to raw `gh pr merge`, and the opt-in
// `--cleanup` that should have retired the worktree never ran. That is the
// whole causal chain behind 60 abandoned checkouts, and it started with a verb
// that depended on a newer client than the one installed.
//
// Everything here therefore uses only `gh api` with an endpoint — the one
// surface that has been stable across every `gh` this fleet has seen — and
// follows GitHub's own `link` header for pagination.

// PullRequestView is the pull-request state the land and merge verbs branch on.
// It is deliberately small: every field here is one a verb actually reads.
type PullRequestView struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	Locked  bool   `json:"locked"`
	Title   string `json:"title"`
	Commits int    `json:"commits"`
	// ChangedFiles is GitHub's count of the files the pull request changes at
	// Head.SHA, read in the same response: the total a complete diff listing
	// must match.
	ChangedFiles int `json:"changed_files"`
	User         struct {
		Login string `json:"login"`
	} `json:"user"`
	Body           string     `json:"body"`
	HTMLURL        string     `json:"html_url"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	// Mergeable is nil while GitHub is still computing the merge state. A nil
	// is not a "no": it is "ask again", and a verb must not read it as either
	// mergeable or conflicted.
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	// AutoMerge is GitHub's auto-merge request, nil when auto-merge is off. A
	// landing reads it to tell an auto-merge it armed itself from one that
	// was already on before it started.
	AutoMerge *PullRequestAutoMerge `json:"auto_merge"`
	Head      struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// PullRequestAutoMerge is the REST shape of an enabled auto-merge request.
type PullRequestAutoMerge struct {
	EnabledBy struct {
		Login string `json:"login"`
	} `json:"enabled_by"`
	MergeMethod   string `json:"merge_method"`
	CommitTitle   string `json:"commit_title"`
	CommitMessage string `json:"commit_message"`
}

// ReadPullRequest reads one pull request. It replaces `gh pr view --json`,
// which the installed client supports but which would still be a second
// dialect for the same fact.
func ReadPullRequest(ctx context.Context, repository, selector string) (PullRequestView, error) {
	number, err := PullRequestNumber(selector)
	if err != nil {
		return PullRequestView{}, err
	}
	if strings.TrimSpace(repository) == "" {
		return PullRequestView{}, fmt.Errorf("repository is required to read pull request %s", number)
	}
	bodyResponse, err := githubobserver.Get(ctx, githubobserver.GetRequest{Dir: "", Repository: strings.TrimSpace(repository), Target: strings.TrimSpace(""), Head: strings.TrimSpace(""), Endpoint: "repos/" + repository + "/pulls/" + url.PathEscape(number), FreshWindow: 0})
	body := bodyResponse.Body
	if err != nil {
		return PullRequestView{}, fmt.Errorf("read pull request %s#%s: %w", repository, number, err)
	}
	var view PullRequestView
	if err := json.Unmarshal(body, &view); err != nil {
		return PullRequestView{}, fmt.Errorf("decode pull request %s#%s: %w", repository, number, err)
	}
	if view.Number == 0 {
		return PullRequestView{}, fmt.Errorf("pull request %s#%s returned no identity", repository, number)
	}
	if err := cockpitapproval.PullRequest(repository, view.Number, view.Head.Ref, view.Head.SHA, view.Base.Ref+"@"+view.Base.SHA, view.Merged); err != nil {
		return PullRequestView{}, err
	}
	return view, nil
}

// activeBranchRules reads every active rule for one branch, following GitHub's
// link header. It returns one slice per page so callers keep the page-shaped
// reading `--slurp` used to give them, with none of its version dependency.
func ActiveRules(ctx context.Context, repository, target string) ([][]ActiveBranchRule, error) {
	endpoint := "repos/" + repository + "/rules/branches/" + url.PathEscape(target) + "?per_page=100"
	responses, err := githubobserver.GetPages(ctx, githubobserver.GetRequest{
		Repository: repository,
		Target:     target,
		Endpoint:   endpoint,
	}, 0)
	if err != nil {
		return nil, err
	}
	pages := make([][]ActiveBranchRule, 0, len(responses))
	for _, response := range responses {
		var rules []ActiveBranchRule
		if err := json.Unmarshal(response.Body, &rules); err != nil {
			return nil, fmt.Errorf("decode active branch rules for %s: %w", target, err)
		}
		pages = append(pages, rules)
	}
	return pages, nil
}

// PullRequestNumber accepts every spelling a caller already has in hand — a
// bare number, "#12", "owner/repo#12", or the pull request's own URL — and
// returns the number the API is addressed by. Callers hold whichever form their
// own source gave them, and making each one normalize it separately is how a
// URL reaches an endpoint path and produces a 404 that reads like a missing
// pull request.
func PullRequestNumber(selector string) (string, error) {
	value := strings.TrimSpace(selector)
	if value == "" {
		return "", fmt.Errorf("pull request selector is required")
	}
	if index := strings.LastIndex(value, "/pull/"); index >= 0 {
		value = value[index+len("/pull/"):]
		// A browser URL often carries a tab after the number — /files,
		// /commits, /checks — and it still names the same pull request.
		if slash := strings.IndexByte(value, '/'); slash >= 0 {
			value = value[:slash]
		}
	}
	if index := strings.LastIndex(value, "#"); index >= 0 {
		value = value[index+1:]
	}
	value = strings.Trim(strings.TrimSpace(value), "/")
	if value == "" {
		return "", fmt.Errorf("pull request selector %q carries no number", selector)
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return "", fmt.Errorf("pull request selector %q carries no number", selector)
		}
	}
	return value, nil
}

// HeadCheck is one observed check on a commit, in the shape a caller outside
// this package needs: a name and a normalized bucket.
type HeadCheck struct {
	Name   string
	Bucket string
}

// PullRequestHeadChecks reads every check GitHub has for a pull request's
// current head, and reports whether they have all passed.
//
// It exists so there is exactly one implementation of "are this pull request's
// checks green?" in WB, reachable from outside this package. The alternative —
// `gh pr checks --json` — is unavailable on the installed client, and even
// where it works it is a second dialect for a fact the API already answers.
func PullRequestHeadChecks(ctx context.Context, repository, selector string) ([]HeadCheck, bool, error) {
	view, err := ReadPullRequest(ctx, repository, selector)
	if err != nil {
		return nil, false, err
	}
	return PullRequestHeadChecksOf(ctx, repository, view)
}

// PullRequestHeadChecksOf is PullRequestHeadChecks for a caller that has just
// read the pull request itself: it does not read it a second time.
func PullRequestHeadChecksOf(ctx context.Context, repository string, view PullRequestView) ([]HeadCheck, bool, error) {
	observation, err := ObservePullRequestHead(ctx, repository, view)
	return observation.Checks, observation.Green, err
}

// HeadObservation is what one read of a pull request's head says: every check,
// whether they all passed under the target's required-check policy, and the
// required checks that no producer has passed on this head (the renamed-workflow
// trap: such a check is absent from the observed set, not pending in it).
type HeadObservation struct {
	Checks  []HeadCheck
	Green   bool
	Blocked []string
}

// ObservePullRequestHead reads a head's check runs, its workflow runs, its
// commit statuses and the target's branch policy and active rules, once each,
// and derives both the verdict and the missing required checks from those same
// reads: naming the gap costs no further read.
func ObservePullRequestHead(ctx context.Context, repository string, view PullRequestView) (HeadObservation, error) {
	return observePullRequestHeadWith(ctx, repository, view, productionPullRequestCheckOps())
}

func observePullRequestHeadWith(ctx context.Context, repository string, view PullRequestView, ops pullRequestCheckOps) (HeadObservation, error) {
	options := PullRequestWaitOptions{Repository: repository, Target: view.Base.Ref, Head: view.Head.SHA}
	runs, runsPending, reason := ops.runs(ctx, options)
	if reason != "" {
		return HeadObservation{}, fmt.Errorf("%s", reason)
	}
	statuses, statusesPending, reason := ops.statuses(ctx, options)
	if reason != "" {
		return HeadObservation{}, fmt.Errorf("%s", reason)
	}
	observed := append(append([]RemoteCheck{}, runs...), statuses...)
	sortRemoteChecks(observed)
	checks := make([]HeadCheck, 0, len(observed))
	green := !runsPending && !statusesPending
	for _, check := range observed {
		checks = append(checks, HeadCheck{Name: check.Name, Bucket: check.Bucket})
		if check.Bucket != "pass" && check.Bucket != "skipping" {
			green = false
		}
	}
	// An empty observation is not a pass. The `--required` path this replaced
	// asked GitHub which checks the target requires, and a head with none of
	// them reported is a head CI has not run on yet — reading that as green
	// would merge on the strength of nothing having happened.
	required, _, reason := ops.required(ctx, repository, view.Base.Ref, false)
	if reason != "" {
		return HeadObservation{Checks: checks}, fmt.Errorf("read required checks for %s: %s", view.Base.Ref, reason)
	}
	var gaps []string
	for _, expectation := range required {
		if !observedSatisfies(observed, expectation) {
			gaps = append(gaps, expectation.Name)
		}
	}
	if len(gaps) > 0 {
		sort.Strings(gaps)
		return HeadObservation{Checks: checks, Blocked: gaps}, nil
	}
	if len(observed) == 0 {
		green = len(required) == 0
	}
	return HeadObservation{Checks: checks, Green: green}, nil
}

// observedSatisfies reports whether one required expectation has a passing
// observation on this head.
func observedSatisfies(observed []RemoteCheck, expectation RequiredRemoteCheck) bool {
	for _, check := range observed {
		name := strings.TrimPrefix(strings.TrimPrefix(check.Name, "check-run:"), "status:")
		if name != expectation.Name {
			continue
		}
		if expectation.IntegrationID != 0 && check.AppID != expectation.IntegrationID {
			continue
		}
		return check.Bucket == "pass" || check.Bucket == "skipping"
	}
	return false
}

// RepositoryFromPullRequestURL extracts owner/repository from a pull request
// URL, so a caller holding only the URL can still address the API.
func RepositoryFromPullRequestURL(pullRequestURL string) (string, error) {
	value := strings.TrimSpace(pullRequestURL)
	index := strings.Index(value, "/pull/")
	if index < 0 {
		return "", fmt.Errorf("pull request URL %q has no /pull/ segment", pullRequestURL)
	}
	parts := strings.Split(strings.Trim(value[:index], "/"), "/")
	if len(parts) < 2 {
		return "", fmt.Errorf("pull request URL %q names no repository", pullRequestURL)
	}
	return parts[len(parts)-2] + "/" + parts[len(parts)-1], nil
}

// PullRequestFailureDetails reports why a pull request's head is red, in the
// form a machine can act on: the failing check, its job URL, GitHub's own
// deduplicated annotations (path, line, message), and a bounded log excerpt
// when no annotation exists.
//
// It exists so a caller that has just observed a red head does not have to
// download the Actions log and grep it. WB already extracts this for landing
// receipts; the only thing missing was a way to ask for it without asking to
// merge. The result is deliberately bounded — it is the failure, not a copy of
// the run's output.
func PullRequestFailureDetails(ctx context.Context, repository, selector string) ([]CIFailureDetail, error) {
	return pullRequestFailureDetailsWith(ctx, repository, selector, productionPullRequestCheckOps())
}

type pullRequestCheckOps struct {
	read     func(context.Context, string, string) (PullRequestView, error)
	runs     func(context.Context, PullRequestWaitOptions) ([]RemoteCheck, bool, string)
	statuses func(context.Context, PullRequestWaitOptions) ([]RemoteCheck, bool, string)
	required func(context.Context, string, string, bool) ([]RequiredRemoteCheck, string, string)
	details  func(context.Context, string, []RemoteCheck) []CIFailureDetail
}

func productionPullRequestCheckOps() pullRequestCheckOps {
	return pullRequestCheckOps{ReadPullRequest, commitCheckRuns, commitStatuses, RequiredChecks, failedCheckDetails}
}

func pullRequestFailureDetailsWith(ctx context.Context, repository, selector string, ops pullRequestCheckOps) ([]CIFailureDetail, error) {
	view, err := ops.read(ctx, repository, selector)
	if err != nil {
		return nil, err
	}
	options := PullRequestWaitOptions{Repository: repository, Target: view.Base.Ref, Head: view.Head.SHA}
	runs, _, reason := ops.runs(ctx, options)
	if reason != "" {
		return nil, fmt.Errorf("%s", reason)
	}
	statuses, _, reason := ops.statuses(ctx, options)
	if reason != "" {
		return nil, fmt.Errorf("%s", reason)
	}
	observed := append(append([]RemoteCheck{}, runs...), statuses...)
	sortRemoteChecks(observed)
	return ops.details(ctx, repository, observed), nil
}
