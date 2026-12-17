package taskcheck

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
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
	ReadEvents    func(root string) ([]runlog.Event, error)
	ReadTail      func(root, argsSHA256, operationID string) (string, bool)
}

// DefaultDeps are the production effects.
func DefaultDeps() Deps {
	return Deps{
		Git:           runGit,
		LoadWorkLog:   worktrees.LoadWorkLogView,
		TaskWorktrees: worktrees.ActiveTaskWorktrees,
		ReadEvents:    func(root string) ([]runlog.Event, error) { return runlog.Read(runlog.EventsPath(root)) },
		ReadTail:      runlog.ReadOutputTail,
	}
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	output, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
	return string(output), err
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
	// Secrets are redacted from every output tail: the voters' key values.
	Secrets []string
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
	gathered := Gathered{Worktree: view.Worktree}
	inputs := Inputs{Task: view.Claim.Task, Repository: view.Claim.Repository, Report: request.Report}
	inputs.OriginalPrompt = verifiedPrompt(view.OriginalPrompt)
	brief, finding := chooseBrief(view, inputs.OriginalPrompt)
	var parsed Brief
	if finding != "" {
		gathered.Findings = append(gathered.Findings, finding)
	} else {
		inputs.Brief = brief
		parsed = ParseBrief(brief.Text)
		inputs.Criteria = parsed.Criteria
		if len(parsed.Criteria) == 0 {
			gathered.Findings = append(gathered.Findings, "no-criteria: the brief has no Acceptance criteria section with items")
		}
	}
	status, err := deps.Git(ctx, view.Worktree, "status", "--porcelain=v1", "-z", "--untracked-files=all")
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
	if inputs.Diff, err = canonicalDiff(ctx, deps, view.Worktree, inputs.Base, inputs.Head); err != nil {
		return Gathered{}, err
	}
	for _, file := range inputs.Diff.Paths() {
		if len(parsed.Scope) > 0 && !InScope(parsed.Scope, file) {
			gathered.Findings = append(gathered.Findings, "out-of-scope: "+file)
		}
	}
	events, err := deps.ReadEvents(view.Worktree)
	if err != nil {
		return Gathered{}, fmt.Errorf("read wb run telemetry: %w", err)
	}
	inputs.Telemetry = telemetry(deps, view.Worktree, inputs.Head, events, parsed.Checks, request.Secrets)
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

// verifiedPrompt is the recorded original prompt when its body matches its
// recorded sha256, else nil.
func verifiedPrompt(prompt *worktrees.OriginalPromptView) *briefcheck.Text {
	if prompt == nil || prompt.Body == "" || sha256Hex(prompt.Body) != prompt.SHA256 {
		return nil
	}
	text := briefcheck.NewText("original-prompt", prompt.Body)
	return &text
}

// chooseBrief is the creation brief, verified by the Work Log against its
// digest, else the verified original prompt; anything else is a finding.
func chooseBrief(view worktrees.WorkLogView, prompt *briefcheck.Text) (briefcheck.Text, string) {
	switch {
	case view.Brief != nil:
		return briefcheck.NewText("worktree-brief", view.Brief.Body), ""
	case view.Claim.BriefDigest != "":
		return briefcheck.Text{}, "no-brief: the archived brief " + view.Claim.BriefDigest + " is missing or does not match its digest"
	case prompt != nil:
		return *prompt, ""
	}
	return briefcheck.Text{}, "no-brief: the worktree recorded neither a brief nor an intact original prompt"
}

// canonicalDiff is the diff from base to head (spec/features/task-check#req:context).
func canonicalDiff(ctx context.Context, deps Deps, dir, base, head string) (Diff, error) {
	names, err := deps.Git(ctx, dir, "diff", "--name-only", "-z", "--no-renames", "--no-relative", base, head, "--")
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
	generated := map[string]bool{}
	if len(paths) > 0 {
		// git grep exits 1 when nothing matches; any failure means no file is
		// treated as generated.
		listed, _ := deps.Git(ctx, dir, append([]string{"grep", "-l", "-z", "-E", GeneratedPattern, head, "--"}, paths...)...)
		for _, entry := range strings.Split(listed, "\x00") {
			if name, ok := strings.CutPrefix(entry, head+":"); ok {
				generated[name] = true
			}
		}
	}
	return ParseDiff(raw, paths, generated)
}

// telemetry is, per command, its latest finished run at the head: the
// brief's named checks first, in the brief's order, then the rest by kind
// and digest.
func telemetry(deps Deps, root, head string, events []runlog.Event, checks [][]string, secrets []string) []Run {
	latest := map[string]runlog.Event{}
	for _, event := range events {
		if event.HeadSHA != head || event.ExitCode == nil || (event.State != "succeeded" && event.State != "failed") {
			continue
		}
		if previous, ok := latest[event.ArgsSHA256]; !ok || !event.Timestamp.Before(previous.Timestamp) {
			latest[event.ArgsSHA256] = event
		}
	}
	named := map[string]string{}
	var order []string
	for _, argv := range checks {
		digest := runlog.ArgsDigest(argv)
		if _, ok := named[digest]; !ok {
			named[digest] = strings.Join(argv, " ")
			order = append(order, digest)
		}
	}
	var rest []string
	for digest := range latest {
		if _, ok := named[digest]; !ok {
			rest = append(rest, digest)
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
	for _, digest := range append(order, rest...) {
		event, ok := latest[digest]
		if !ok {
			continue
		}
		tail, _ := deps.ReadTail(root, digest, event.OperationID)
		runs = append(runs, Run{Command: named[digest], Kind: event.Kind, ArgsSHA256: digest, ExitCode: *event.ExitCode, Tail: redactAll(tail, secrets)})
	}
	return runs
}

// redactAll removes every secret value from text.
func redactAll(text string, secrets []string) string {
	for _, secret := range secrets {
		if strings.TrimSpace(secret) != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	return text
}

// checkFindings names each check the brief names that did not pass at the
// head.
func checkFindings(runs []Run, checks [][]string) []string {
	results := map[string]Run{}
	for _, run := range runs {
		results[run.ArgsSHA256] = run
	}
	var findings []string
	for _, argv := range checks {
		command := strings.Join(argv, " ")
		run, ok := results[runlog.ArgsDigest(argv)]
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
