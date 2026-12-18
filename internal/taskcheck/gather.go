package taskcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/sneat-dev/wb/internal/briefcheck"
	"github.com/sneat-dev/wb/internal/runlog"
	"github.com/sneat-dev/wb/internal/worktrees"
)

// Deps are the effects a task check reads through; tests substitute them.
type Deps struct {
	// Git runs git in dir and returns its stdout; a non-zero exit is an error.
	Git           func(ctx context.Context, dir string, args ...string) (string, error)
	LoadWorkLog   func(context.Context, worktrees.LoadWorkLogOptions) (worktrees.WorkLogView, error)
	TaskWorktrees func(projectsRoot, task string) ([]string, error)
	// ReadEvents returns the worktree's `wb run` events and how many lines
	// it skipped as malformed.
	ReadEvents func(root string) ([]runlog.Event, int, error)
}

// DefaultDeps are the production effects.
func DefaultDeps() Deps {
	return Deps{
		Git: func(ctx context.Context, dir string, args ...string) (string, error) {
			return runGit(ctx, os.Environ(), dir, args...)
		},
		LoadWorkLog:   worktrees.LoadWorkLogView,
		TaskWorktrees: worktrees.ActiveTaskWorktrees,
		ReadEvents:    func(root string) ([]runlog.Event, int, error) { return ReadTelemetry(runlog.EventsPath(root)) },
	}
}

// ReadTelemetry reads a `wb run` event log, skipping and counting each line
// that is not an event this WB can read (malformed JSON or a newer schema):
// one bad line must not hide every other result. A missing log has no
// events.
func ReadTelemetry(path string) ([]runlog.Event, int, error) {
	contents, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var events []runlog.Event
	skipped := 0
	for _, line := range strings.Split(string(contents), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event runlog.Event
		if json.Unmarshal([]byte(line), &event) != nil || event.SchemaVersion > runlog.EventSchemaVersion {
			skipped++
			continue
		}
		events = append(events, event)
	}
	return events, skipped, nil
}

// runGit runs git with every environment variable that changes a diff or
// injects configuration removed, and the system configuration ignored
// (spec/features/task-check#req:context).
func runGit(ctx context.Context, environ []string, dir string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	command.Env = gitEnvironment(environ)
	output, err := command.Output()
	return string(output), err
}

// gitEnvironment is environ without the variables that change Git's diff
// output, add configuration or choose attributes, with the system
// configuration and attributes ignored.
func gitEnvironment(environ []string) []string {
	clean := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		switch {
		case name == "GIT_DIFF_OPTS", name == "GIT_EXTERNAL_DIFF", name == "GIT_CONFIG_PARAMETERS",
			name == "GIT_CONFIG_COUNT", name == "GIT_CONFIG_NOSYSTEM", name == "GIT_CONFIG_SYSTEM",
			name == "GIT_ATTR_NOSYSTEM", name == "GIT_ATTR_SOURCE",
			strings.HasPrefix(name, "GIT_CONFIG_KEY_"), strings.HasPrefix(name, "GIT_CONFIG_VALUE_"):
		default:
			clean = append(clean, entry)
		}
	}
	return append(clean, "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1")
}

// Request names what to check.
type Request struct {
	ProjectsRoot string
	// Dir is the directory the command runs in, used when Task is empty.
	Dir string
	// Task selects the one active worktree of a task instead of Dir.
	Task string
	// Head is the commit to check; empty means the worktree's HEAD.
	Head   string
	Report *briefcheck.Text
}

// UsageError is a request the command refuses as a usage error (exit 2).
type UsageError struct{ Message string }

func (err *UsageError) Error() string { return err.Message }

// Gathered is a task check's inputs, the worktree they came from and every
// mechanical finding (spec/features/task-check#req:mechanical). Any finding
// means no model is asked.
type Gathered struct {
	Inputs   Inputs
	Worktree string
	Findings []string
}

// Gather builds the inputs from the worktree's Work Log, Git and `wb run`
// telemetry, and runs the mechanical checks.
func Gather(ctx context.Context, deps Deps, request Request) (Gathered, error) {
	worktree, err := resolveWorktree(deps, request)
	if err != nil {
		return Gathered{}, err
	}
	view, err := deps.LoadWorkLog(ctx, worktrees.LoadWorkLogOptions{ProjectsRoot: request.ProjectsRoot, Worktree: worktree, IncludePromptBodies: true, IncludeBriefBody: true})
	if err != nil {
		return Gathered{}, &UsageError{Message: fmt.Sprintf("%s is not a WB worktree: %v", worktree, err)}
	}
	if view.Claim == nil {
		return Gathered{}, &UsageError{Message: fmt.Sprintf("%s has no Work Log claim; create it with wb worktree create", view.Worktree)}
	}
	if request.Task != "" && view.Claim.Task != request.Task {
		return Gathered{}, &UsageError{Message: fmt.Sprintf("%s belongs to task %q, not %q", view.Worktree, view.Claim.Task, request.Task)}
	}
	gathered := Gathered{Worktree: view.Worktree}
	inputs := Inputs{Task: view.Claim.Task, Repository: view.Claim.Repository, Report: request.Report}
	inputs.OriginalPrompt = verifiedPrompt(view.OriginalPrompt, view.Claim.PromptDigest)
	var parsed Brief
	if view.Brief == nil {
		gathered.Findings = append(gathered.Findings, missingBrief(view.Claim.BriefDigest))
	} else {
		inputs.Brief = briefcheck.NewText("worktree-brief", view.Brief.Body)
		parsed = ParseBrief(view.Brief.Body)
		inputs.Criteria = parsed.Criteria
		if len(parsed.Criteria) == 0 {
			gathered.Findings = append(gathered.Findings, "no-criteria: the brief has no Acceptance criteria section with items")
		}
		for _, name := range parsed.Empty {
			gathered.Findings = append(gathered.Findings, "brief-section-empty: the brief's "+name+" section names nothing; list each entry as a list item's first `code span`")
		}
	}
	status, err := deps.Git(ctx, view.Worktree, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil {
		return Gathered{}, fmt.Errorf("read the worktree status: %w", err)
	}
	if changed := strings.Count(status, "\x00"); changed > 0 {
		gathered.Findings = append(gathered.Findings, fmt.Sprintf("dirty-tree: %d uncommitted path(s); commit or remove them", changed))
	}
	head := request.Head
	if head == "" {
		head = "HEAD"
	}
	resolve := func(name, revision string) string {
		sha, err := deps.Git(ctx, view.Worktree, "rev-parse", "--verify", "--quiet", revision+"^{commit}")
		if err != nil {
			gathered.Findings = append(gathered.Findings, fmt.Sprintf("%s-missing: %s is not a commit here", name, revision))
			return ""
		}
		return strings.TrimSpace(sha)
	}
	inputs.Head, inputs.Base = resolve("head", head), resolve("base", view.Claim.BaseSHA)
	if inputs.Head == "" || inputs.Base == "" {
		gathered.Inputs = inputs
		return gathered, nil
	}
	// The work is what the head added since it forked from the base. The
	// claim's base is a fixed commit, so for a head that descends from it the
	// fork point is the base itself; it differs only when the head does not
	// (a rebase onto newer work, a reset, or --head naming another line), and
	// then the base's own later commits are not counted as the agent's.
	forkPoint, err := deps.Git(ctx, view.Worktree, "merge-base", inputs.Base, inputs.Head)
	if err != nil {
		gathered.Findings = append(gathered.Findings, fmt.Sprintf("base-unrelated: the base %s and the head %s share no history", inputs.Base, inputs.Head))
		gathered.Inputs = inputs
		return gathered, nil
	}
	inputs.Base = strings.TrimSpace(forkPoint)
	if inputs.Diff, err = canonicalDiff(ctx, deps, view.Worktree, inputs.Base, inputs.Head); err != nil {
		return Gathered{}, err
	}
	if len(inputs.Diff.Files) == 0 {
		gathered.Findings = append(gathered.Findings, fmt.Sprintf("empty-diff: the head %s changes nothing since the base %s", inputs.Head, inputs.Base))
	}
	for _, file := range inputs.Diff.Paths() {
		if len(parsed.Scope) > 0 && !InScope(parsed.Scope, file) {
			gathered.Findings = append(gathered.Findings, "out-of-scope: "+file)
		}
	}
	events, skipped, err := deps.ReadEvents(view.Worktree)
	if err != nil {
		return Gathered{}, fmt.Errorf("read wb run telemetry: %w", err)
	}
	inputs.SkippedTelemetry = skipped
	inputs.Telemetry = telemetry(inputs.Head, events, parsed.Checks)
	gathered.Findings = append(gathered.Findings, checkFindings(inputs.Telemetry, parsed.Checks)...)
	gathered.Inputs = inputs
	return gathered, nil
}

func resolveWorktree(deps Deps, request Request) (string, error) {
	if request.Task == "" {
		return request.Dir, nil
	}
	found, err := deps.TaskWorktrees(request.ProjectsRoot, request.Task)
	if err != nil {
		return "", fmt.Errorf("find the worktrees of task %s: %w", request.Task, err)
	}
	switch len(found) {
	case 0:
		return "", &UsageError{Message: fmt.Sprintf("task %s has no active worktree", request.Task)}
	case 1:
		return found[0], nil
	}
	return "", &UsageError{Message: fmt.Sprintf("task %s has active worktrees in more than one repository (%s); run wb task check inside the one to check", request.Task, strings.Join(found, ", "))}
}

// missingBrief is the finding for a worktree without a verified creation
// brief. The original prompt never stands in for it: only the brief archived
// on the immutable claim names the criteria, scope and checks.
func missingBrief(digest string) string {
	if digest != "" {
		return "no-brief: the archived brief " + digest + " is missing or does not match its digest"
	}
	return "no-brief: the worktree was created without --brief-file; task check needs its archived brief"
}

// verifiedPrompt is the recorded original prompt when it matches the
// immutable claim's prompt digest, else nil. The journal may have added a
// final newline to a prompt that had none, so the body without it is
// accepted too.
func verifiedPrompt(prompt *worktrees.OriginalPromptView, claimDigest string) *briefcheck.Text {
	if prompt == nil || claimDigest == "" {
		return nil
	}
	for _, body := range []string{prompt.Body, strings.TrimSuffix(prompt.Body, "\n")} {
		if body != "" && sha256Hex(body) == claimDigest {
			text := briefcheck.NewText("original-prompt", body)
			return &text
		}
	}
	return nil
}

// canonicalDiff is the diff from base to head (spec/features/task-check#req:context).
func canonicalDiff(ctx context.Context, deps Deps, dir, base, head string) (Diff, error) {
	names, err := deps.Git(ctx, dir, slices.Concat(diffConfig, []string{"diff", "--name-only", "-z"}, diffSelection, []string{base, head, "--"})...)
	if err != nil {
		return Diff{}, fmt.Errorf("list the changed files: %w", err)
	}
	paths := strings.Split(strings.TrimSuffix(names, "\x00"), "\x00")
	if names == "" {
		paths = nil
	}
	raw, err := deps.Git(ctx, dir, append(append([]string{}, DiffArgs...), base, head, "--")...)
	if err != nil {
		return Diff{}, fmt.Errorf("diff %s..%s: %w", base, head, err)
	}
	return ParseDiff(raw, paths)
}

// digestPattern is a well-formed argument digest; telemetry with any other
// value is ignored, never indexed.
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// telemetry is, per command, its latest finished run at the head: the
// brief's named checks first, in the brief's order, then the rest by kind
// and digest. Only exit codes are kept.
func telemetry(head string, events []runlog.Event, checks [][]string) []Run {
	latest := map[string]runlog.Event{}
	for _, event := range events {
		if event.HeadSHA != head || event.ExitCode == nil || (event.State != "succeeded" && event.State != "failed") || !digestPattern.MatchString(event.ArgsSHA256) {
			continue
		}
		key := runKey(event.ArgsSHA256, event.Cwd)
		if previous, ok := latest[key]; !ok || !event.Timestamp.Before(previous.Timestamp) {
			latest[key] = event
		}
	}
	named := map[string]string{}
	var order []string
	for _, argv := range checks {
		key := checkKey(argv)
		if _, ok := named[key]; !ok {
			named[key] = strings.Join(argv, " ")
			order = append(order, key)
		}
	}
	var rest []string
	for key := range latest {
		if _, ok := named[key]; !ok {
			rest = append(rest, key)
		}
	}
	sort.Slice(rest, func(i, j int) bool {
		first, second := latest[rest[i]], latest[rest[j]]
		if first.Kind != second.Kind {
			return first.Kind < second.Kind
		}
		return rest[i] < rest[j]
	})
	var runs []Run
	for _, key := range append(order, rest...) {
		if event, ok := latest[key]; ok {
			runs = append(runs, Run{Command: named[key], Kind: event.Kind, ArgsSHA256: event.ArgsSHA256, Dir: event.Cwd, ExitCode: *event.ExitCode})
		}
	}
	return runs
}

// runKey identifies a command by its argument digest and the directory,
// relative to the worktree root, it ran in.
func runKey(digest, dir string) string { return digest + " " + dir }

// checkKey is the runKey a brief's check must match. `cd DIR && cmd` names
// a run of cmd from DIR; any other check names a run from the worktree root,
// so the same command run from a subdirectory never stands in for it.
func checkKey(argv []string) string {
	if len(argv) >= 4 && argv[0] == "cd" && argv[2] == "&&" {
		return runKey(runlog.ArgsDigest(argv[3:]), path.Clean(argv[1]))
	}
	return runKey(runlog.ArgsDigest(argv), ".")
}

// checkFindings names each check the brief names that did not pass at the
// head.
func checkFindings(runs []Run, checks [][]string) []string {
	results := map[string]Run{}
	for _, run := range runs {
		results[runKey(run.ArgsSHA256, run.Dir)] = run
	}
	var findings []string
	for _, argv := range checks {
		command := strings.Join(argv, " ")
		run, ok := results[checkKey(argv)]
		switch {
		case !ok:
			findings = append(findings, fmt.Sprintf("check-missing: `%s` has no finished wb run at the head", command))
		case run.ExitCode != 0:
			findings = append(findings, fmt.Sprintf("check-failed: `%s` exited %d at the head", command, run.ExitCode))
		}
	}
	return findings
}

// IsUsage reports whether err is a usage error.
func IsUsage(err error) bool {
	var usage *UsageError
	return errors.As(err, &usage)
}
