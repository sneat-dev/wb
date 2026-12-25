package githubchecks

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sneat-dev/wb/internal/githubobserver"
)

const (
	workflowTestHead = "0123456789012345678901234567890123456789"
)

// fakeRepository answers the reads applicableWorkflows makes.
type fakeRepository struct {
	pull      string
	workflows string
	// head and defaultBranch map a workflow file name to its content.
	head, defaultBranch map[string]string
	files               string
	// answers overrides one endpoint by suffix.
	answers map[string]string
	failing string
	// failure is the error of the failing endpoint; empty means HTTP 500.
	failure string
}

// listed is GitHub's comparison of the head with the target.
func listed(names ...string) string {
	entries := make([]string, 0, len(names))
	for _, name := range names {
		entries = append(entries, fmt.Sprintf(`{"filename":%q}`, name))
	}
	return `{"files":[` + strings.Join(entries, ",") + "]}"
}

func (repository fakeRepository) context(t *testing.T) context.Context {
	t.Helper()
	return githubobserver.WithReader(t.Context(), githubobserver.Reader{Get: func(_ context.Context, request githubobserver.GetRequest) (githubobserver.Response, error) {
		endpoint := strings.TrimPrefix(request.Endpoint, "repos/acme/app/")
		if repository.failing != "" && strings.HasPrefix(endpoint, repository.failing) {
			return githubobserver.Response{}, errors.New(cmp.Or(repository.failure, "gh api: HTTP 500"))
		}
		if answer, ok := repository.answers[endpoint]; ok {
			return githubobserver.Response{Body: []byte(answer)}, nil
		}
		switch endpoint {
		case "pulls/17":
			if repository.pull != "" {
				return githubobserver.Response{Body: []byte(repository.pull)}, nil
			}
			return githubobserver.Response{Body: []byte(`{"number":17,"state":"open","changed_files":1,"head":{"ref":"feature/x","sha":"` + workflowTestHead + `","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`)}, nil
		case "compare/main..." + workflowTestHead:
			return githubobserver.Response{Body: []byte(repository.files)}, nil
		case "actions/workflows?per_page=100":
			if repository.workflows != "" {
				return githubobserver.Response{Body: []byte(repository.workflows)}, nil
			}
			return githubobserver.Response{Body: []byte(`{"workflows":[]}`)}, nil
		}
		content := repository.head
		if !strings.HasSuffix(endpoint, "?ref="+workflowTestHead) {
			content = repository.defaultBranch
		}
		name := strings.TrimPrefix(strings.SplitN(strings.TrimPrefix(endpoint, "contents/.github/workflows"), "?", 2)[0], "/")
		if name != "" {
			body, err := json.Marshal(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content[name])) + "\n"})
			return githubobserver.Response{Body: body}, err
		}
		if content == nil {
			return githubobserver.Response{}, errors.New("gh api: exit status 1: gh: Not Found (HTTP 404)")
		}
		entries := []map[string]string{{"path": ".github/workflows/README.md", "type": "file"}, {"path": ".github/workflows/old.yml", "type": "dir"}}
		for file := range content {
			entries = append(entries, map[string]string{"path": ".github/workflows/" + file, "type": "file"})
		}
		body, err := json.Marshal(entries)
		return githubobserver.Response{Body: body}, err
	}})
}

func workflowTestOptions() PullRequestWaitOptions {
	return PullRequestWaitOptions{Repository: "acme/app", PullRequest: "17", Target: "main", Head: workflowTestHead, AllowUnfenced: true,
		Slice: 300 * time.Millisecond, CheckPollInterval: 10 * time.Millisecond, StableRereadDelay: time.Millisecond}
}

func TestApplicableWorkflowsFollowTheTriggersGitHubEvaluates(t *testing.T) {
	t.Parallel()
	const fork = `{"number":17,"changed_files":1,"head":{"ref":"feature/x","sha":"` + workflowTestHead + `","repo":{"full_name":"someone/app"}},"base":{"ref":"main"}}`
	const large = `{"number":17,"changed_files":4000,"head":{"ref":"feature/x","sha":"` + workflowTestHead + `","repo":{"full_name":"acme/app"}},"base":{"ref":"main"}}`
	for _, test := range []struct {
		name  string
		on    string
		event string // "" when the workflow does not apply
		files string
		pull  string
	}{
		{name: "one event", on: "on: pull_request", event: "pull_request"},
		{name: "event list", on: "on: [workflow_dispatch, pull_request]", event: "pull_request"},
		{name: "event without filters", on: "on:\n  pull_request:\n  schedule:\n    - cron: '0 0 * * *'", event: "pull_request"},
		{name: "quoted key", on: "\"on\": pull_request", event: "pull_request"},
		{name: "every branch push", on: "on: push", event: "push"},
		{name: "push to a matching branch", on: "on:\n  push:\n    branches: 'feature/**'", event: "push"},
		{name: "push to the target only", on: "on:\n  push:\n    branches: [main]"},
		{name: "push from a fork", on: "on: push", pull: fork},
		{name: "tag push", on: "on:\n  push:\n    tags: ['v*']"},
		{name: "ignored tag push", on: "on:\n  push:\n    tags-ignore: ['v*']"},
		{name: "path-filtered push", on: "on:\n  push:\n    paths: ['**']"},
		{name: "path-ignoring push", on: "on:\n  push:\n    paths-ignore: ['docs/**']"},
		{name: "manual only", on: "on: workflow_dispatch"},
		{name: "matching target branch", on: "on:\n  pull_request:\n    branches: [main]", event: "pull_request"},
		{name: "other target branch", on: "on:\n  pull_request:\n    branches: ['release/**']"},
		{name: "excluded target branch", on: "on:\n  pull_request:\n    branches: ['**', '!main']"},
		{name: "ignored target branch", on: "on:\n  pull_request:\n    branches-ignore: [main]"},
		{name: "synchronize type", on: "on:\n  pull_request:\n    types: [opened, synchronize]", event: "pull_request"},
		{name: "label type", on: "on:\n  pull_request:\n    types: [labeled]"},
		{name: "matching path", on: "on:\n  pull_request:\n    paths: ['**.go']", files: listed("a/b.go"), event: "pull_request"},
		{name: "other path", on: "on:\n  pull_request:\n    paths: ['**.go']", files: listed("README.md")},
		{name: "every path ignored", on: "on:\n  pull_request:\n    paths-ignore: ['docs/**']", files: listed("docs/a/b.md")},
		{name: "one path not ignored", on: "on:\n  pull_request:\n    paths-ignore: ['docs/**']", files: listed("docs/a.md", "main.go"), event: "pull_request"},
		{name: "unreadable ignored path", on: "on:\n  pull_request:\n    paths-ignore: ['app/[user-id]/**']", files: listed("main.go"), event: "pull_request"},
		{name: "unreadable excluded path", on: "on:\n  pull_request:\n    paths: ['**', '!app/[user-id]/**']", files: listed("main.go"), event: "pull_request"},
		{name: "unreadable ignored branch", on: "on:\n  push:\n    branches-ignore: ['**+']", event: "push"},
		{name: "unreadable wanted path", on: "on:\n  pull_request:\n    paths: ['[z-a]/**']", files: listed("main.go"), event: "pull_request"},
		{name: "unreadable wanted branch", on: "on:\n  pull_request:\n    branches: ['[z-a]']", event: "pull_request"},
		{name: "diff larger than the listing", on: "on:\n  pull_request:\n    paths: ['**.go']", files: listed("README.md"), pull: large, event: "pull_request"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			repository := fakeRepository{head: map[string]string{"ci.yml": test.on + "\njobs: {}\n"}, files: test.files, pull: test.pull}
			var want []string
			if test.event != "" {
				want = []string{".github/workflows/ci.yml (" + test.event + ")"}
			}
			got, reason := applicableWorkflows(repository.context(t), workflowTestOptions())
			if reason != "" || !slices.Equal(got, want) {
				t.Fatalf("applicable = %q reason %q, want %q", got, reason, want)
			}
		})
	}
}

func TestApplicableWorkflowsReadPullRequestTargetFromTheDefaultBranch(t *testing.T) {
	t.Parallel()
	const trigger = "on:\n  pull_request_target:\n    paths: ['*.md']\njobs: {}\n"
	for _, test := range []struct {
		name       string
		repository fakeRepository
		want       []string
	}{
		{"declared on the default branch", fakeRepository{defaultBranch: map[string]string{"label.yaml": trigger}, files: listed("README.md")}, []string{".github/workflows/label.yaml (pull_request_target)"}},
		{"added by the candidate", fakeRepository{head: map[string]string{"label.yaml": trigger}, files: listed("README.md")}, nil},
		{"disabled", fakeRepository{
			defaultBranch: map[string]string{"label.yaml": trigger},
			workflows:     `{"workflows":[{"path":".github/workflows/label.yaml","state":"disabled_manually"}]}`,
		}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := workflowTestOptions()
			options.Target = "release/1"
			got, reason := applicableWorkflows(test.repository.context(t), options)
			if reason != "" || !slices.Equal(got, test.want) {
				t.Fatalf("applicable = %q reason %q, want %q", got, reason, test.want)
			}
		})
	}
}

func TestApplicableWorkflowsReportEveryReadTheyCannotTrust(t *testing.T) {
	t.Parallel()
	const headDirectory = "contents/.github/workflows?ref=" + workflowTestHead
	const headFile = "contents/.github/workflows/ci.yml?ref=" + workflowTestHead
	withPaths := map[string]string{"ci.yml": "on:\n  pull_request:\n    paths: ['*']\n"}
	encoded := func(content string) string {
		return fmt.Sprintf(`{"encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte(content)))
	}
	for name, repository := range map[string]fakeRepository{
		"pull request":          {failing: "pulls/17"},
		"workflow list":         {failing: "actions/workflows"},
		"workflow list body":    {answers: map[string]string{"actions/workflows?per_page=100": `[`}},
		"head directory":        {failing: headDirectory},
		"head directory body":   {answers: map[string]string{headDirectory: `{`}},
		"default branch":        {head: map[string]string{}, answers: map[string]string{"contents/.github/workflows": `{`}},
		"workflow file":         {head: map[string]string{"ci.yml": ""}, failing: headFile},
		"workflow file body":    {head: map[string]string{"ci.yml": ""}, answers: map[string]string{headFile: `[`}},
		"content encoding":      {head: map[string]string{"ci.yml": ""}, answers: map[string]string{headFile: `{"encoding":"none"}`}},
		"content bytes":         {head: map[string]string{"ci.yml": ""}, answers: map[string]string{headFile: `{"encoding":"base64","content":"%"}`}},
		"invalid YAML":          {head: map[string]string{"ci.yml": ""}, answers: map[string]string{headFile: encoded("on: [")}},
		"invalid trigger":       {head: map[string]string{"ci.yml": ""}, answers: map[string]string{headFile: encoded("on: [[push]]")}},
		"invalid event mapping": {head: map[string]string{"ci.yml": ""}, answers: map[string]string{headFile: encoded("on:\n  [a]: b\n")}},
		"invalid event filter":  {head: map[string]string{"ci.yml": ""}, answers: map[string]string{headFile: encoded("on:\n  push:\n    branches: {a: b}\n")}},
		"changed files":         {head: withPaths, failing: "compare/main..."},
		"changed files body":    {head: withPaths, files: `{`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, reason := applicableWorkflows(repository.context(t), workflowTestOptions()); reason == "" || got != nil {
				t.Fatalf("applicable = %q reason %q, want an explained failure", got, reason)
			}
		})
	}
}

func TestWorkflowPatternsFollowGitHubSyntax(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		pattern, value string
		want           bool
	}{
		{"*", "main", true},
		{"*", "feature/x", false},
		{"**", "feature/x", true},
		{"docs/**", "docs/a/b.md", true},
		{"docs/*", "docs/a/b.md", false},
		{"**/README.md", "README.md", true},
		{"**/README.md", "a/README.md", true},
		{"*.jsx?", "page.js", true},
		{"v[12].[0-9]+", "v2.10", true},
		{"v[12].[0-9]+", "v3.10", false},
		{"a.go", "abgo", false},
		{`a\*b`, "a*b", true},
		{`a\*b`, "axb", false},
		{"[z-a]", "z", false},
	} {
		if got := matchesWorkflowPatterns([]string{test.pattern}, test.value); got != test.want {
			t.Errorf("pattern %q on %q = %t, want %t", test.pattern, test.value, got, test.want)
		}
	}
	if !matchesWorkflowPatterns([]string{"**", "!docs/**", "docs/api.md"}, "docs/api.md") {
		t.Error("the last matching pattern must decide")
	}
}

// Just after a push GitHub can still answer for the previous head. Each answer
// below would otherwise read as "no workflow applies" and pass without CI.
func TestUnfencedCandidateStaysPendingWhileGitHubServesAnotherCommit(t *testing.T) {
	t.Parallel()
	const previous = "9999999999999999999999999999999999999999"
	goOnly := map[string]string{"ci.yml": "on:\n  pull_request:\n    paths: ['**.go']\n"}
	for name, repository := range map[string]fakeRepository{
		"unknown commit": {
			failing: "contents/.github/workflows?ref=" + workflowTestHead,
			failure: "gh api: exit status 1: gh: No commit found for the ref " + workflowTestHead + " (HTTP 404)",
		},
		"previous pull request": {head: goOnly, pull: `{"number":17,"changed_files":1,"head":{"sha":"` + previous + `"},"base":{"ref":"main"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options, ops := unfencedCandidateFixture()
			ctx := repository.context(t)
			ops.workflows = func(context.Context, PullRequestWaitOptions) ([]string, string) {
				return applicableWorkflows(ctx, workflowTestOptions())
			}
			result, err := waitForCommitChecksWith(t.Context(), options, ops)
			if err != nil || result.Status != PullRequestWaitPending || !strings.Contains(result.Reason, errNotServedYet.Error()) {
				t.Fatalf("result = %+v, %v", result, err)
			}
		})
	}
}

func TestUnfencedCandidatePassesOnceGitHubServesTheHead(t *testing.T) {
	t.Parallel()
	options, ops := unfencedCandidateFixture()
	options.Slice = 5 * time.Second
	reads := 0
	ops.workflows = func(context.Context, PullRequestWaitOptions) ([]string, string) {
		if reads++; reads < 3 {
			return nil, errNotServedYet.Error()
		}
		return nil, ""
	}
	result, err := waitForCommitChecksWith(t.Context(), options, ops)
	if err != nil || result.Status != PullRequestWaitPassed || reads != 3 {
		t.Fatalf("result after %d reads = %+v, %v", reads, result, err)
	}
}

func TestChangedFilesAreReadForATargetWithASlash(t *testing.T) {
	t.Parallel()
	repository := fakeRepository{
		pull:    `{"number":17,"changed_files":1,"head":{"ref":"x","sha":"` + workflowTestHead + `"},"base":{"ref":"release/1"}}`,
		head:    map[string]string{"ci.yml": "on:\n  pull_request:\n    paths: ['**.go']\n"},
		answers: map[string]string{"compare/release%2F1..." + workflowTestHead: listed("README.md")},
	}
	options := workflowTestOptions()
	options.Target = "release/1"
	if got, reason := applicableWorkflows(repository.context(t), options); reason != "" || len(got) != 0 {
		t.Fatalf("workflows = %v, %q", got, reason)
	}
}

func unfencedCandidateFixture() (PullRequestWaitOptions, commitChecksWaitOps) {
	options, ops := exactWaitFixture()
	options.PullRequest, options.AllowUnfenced, options.Slice = "17", true, 200*time.Millisecond
	ops.checks = func(context.Context, PullRequestWaitOptions) ([]RemoteCheck, bool, string) { return nil, false, "" }
	ops.required = func(context.Context, PullRequestWaitOptions, *requiredChecksCache) ([]RequiredRemoteCheck, string, string, string, string) {
		return nil, "enumerated", "", "", ""
	}
	return options, ops
}

// ingitdb-go#40 (backstage lesson l128): two stable observations of zero checks
// merged a pull request whose CI registered 39 seconds later.
func TestUnfencedCandidateWithoutActionsChecksStaysPendingWhileAWorkflowApplies(t *testing.T) {
	t.Parallel()
	for name, observed := range map[string][]RemoteCheck{
		"no check at all":          nil,
		"only a third-party check": {{Name: "status:preview", Bucket: "pass"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options, ops := unfencedCandidateFixture()
			reads := 0
			ops.checks = func(context.Context, PullRequestWaitOptions) ([]RemoteCheck, bool, string) {
				return observed, false, ""
			}
			ops.workflows = func(context.Context, PullRequestWaitOptions) ([]string, string) {
				reads++
				return []string{".github/workflows/ci.yml (pull_request)"}, ""
			}
			result, err := waitForCommitChecksWith(t.Context(), options, ops)
			if err != nil || result.Status != PullRequestWaitPending || !strings.Contains(result.Reason, ".github/workflows/ci.yml (pull_request)") || !strings.Contains(result.Reason, "actions/runs?head_sha=head") {
				t.Fatalf("result = %+v, %v", result, err)
			}
			if reads != 1 {
				t.Fatalf("workflow files were read %d times for one exact head, want once", reads)
			}
		})
	}
}

func TestUnfencedCandidatePassesOnceTheDelayedCheckRegisters(t *testing.T) {
	t.Parallel()
	options, ops := unfencedCandidateFixture()
	options.Slice = 5 * time.Second
	observations := 0
	ops.checks = func(context.Context, PullRequestWaitOptions) ([]RemoteCheck, bool, string) {
		if observations++; observations < 4 {
			return nil, false, ""
		}
		return []RemoteCheck{{Name: "check-run:build", Bucket: "pass", WorkflowID: 7}}, false, ""
	}
	ops.workflows = func(context.Context, PullRequestWaitOptions) ([]string, string) { return []string{"ci.yml"}, "" }
	result, err := waitForCommitChecksWith(t.Context(), options, ops)
	if err != nil || result.Status != PullRequestWaitPassed || len(result.Checks) != 1 || observations < 5 {
		t.Fatalf("result after %d observations = %+v, %v", observations, result, err)
	}
}

func TestUnfencedCandidateWithoutAnyWorkflowStillPasses(t *testing.T) {
	t.Parallel()
	options, ops := unfencedCandidateFixture()
	options.Slice = 5 * time.Second
	ops.workflows = func(context.Context, PullRequestWaitOptions) ([]string, string) { return nil, "" }
	result, err := waitForCommitChecksWith(t.Context(), options, ops)
	if err != nil || result.Status != PullRequestWaitPassed || !strings.Contains(result.Reason, "no-applicable-check receipt") {
		t.Fatalf("result = %+v, %v", result, err)
	}
}

func TestUnfencedCandidateNeverPassesOnAnUnreadableWorkflowSet(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]PullRequestWaitStatus{
		"decode workflows: invalid":                         PullRequestWaitFailed,
		githubobserver.ErrTransientRetriesExhausted.Error(): PullRequestWaitPending,
	} {
		options, ops := unfencedCandidateFixture()
		ops.workflows = func(context.Context, PullRequestWaitOptions) ([]string, string) { return nil, reason }
		result, err := waitForCommitChecksWith(t.Context(), options, ops)
		if err != nil || result.Status != want || !strings.Contains(result.Reason, reason) {
			t.Errorf("%s: result = %+v, %v, want %s", reason, result, err, want)
		}
	}
}

func TestWorkflowEvidenceIsNeededOnlyWhereNothingElseGuardsAnEmptySet(t *testing.T) {
	t.Parallel()
	base := workflowTestOptions()
	direct, fenced, filtered := base, base, base
	direct.PullRequest, fenced.AllowUnfenced, filtered.Check = "", false, []string{"build"}
	for name, test := range map[string]struct {
		options  PullRequestWaitOptions
		checks   []RemoteCheck
		required []RequiredRemoteCheck
		want     bool
	}{
		"empty unfenced candidate": {options: base, want: true},
		"direct target":            {options: direct},
		"fenced candidate":         {options: fenced},
		"filtered wait":            {options: filtered},
		"required check named":     {options: base, required: []RequiredRemoteCheck{{Name: "build"}}},
		"Actions check observed":   {options: base, checks: []RemoteCheck{{Name: "check-run:build", WorkflowID: 7}}},
	} {
		if got := needsWorkflowEvidence(test.options, test.checks, test.required); got != test.want {
			t.Errorf("%s: needs evidence = %t, want %t", name, got, test.want)
		}
	}
}
